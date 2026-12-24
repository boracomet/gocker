package scan

import (
	"archive/tar"
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/boracomet/gocker/internal/core"
)

// KindImage is a hole in what an image brings along: the system in it and its packages.
const KindImage = "image"

// Image is what we found out about one image of an app.
type Image struct {
	File     string    `json:"file"`    // the same as in its findings: the name, with the service in front of it
	Name     string    `json:"name"`    // "" when Gocker built it
	Service  string    `json:"service"` // of an app of several containers
	System   string    `json:"system"`  // e.g. "Debian GNU/Linux 12 (bookworm)", "" when the image does not say
	Packages int       `json:"packages"`
	Unfixed  Counts    `json:"unfixed"` // holes that nobody has repaired yet, so there is nothing to do about them
	Over     bool      `json:"over"`    // nobody repairs this system any more
	Note     core.Text `json:"note"`    // why its packages were not compared
}

const (
	maxRelease  = 64 << 10
	maxPkgList  = 64 << 20
	maxRPMStore = 512 << 20
)

var (
	errListTooLong = errors.New("the list of packages is longer than we read")
	errNoListKnown = errors.New("no list of packages")
)

// reader opens files in one container.
type reader func(ctx context.Context, name string) (core.File, io.ReadCloser, error)

// readImage finds the system of an image and its packages. dir is a folder of ours for a file that has to be on the
// disk. What cannot be known is said in Image.Note; an error means that the container itself could not be read.
func readImage(ctx context.Context, open reader, dir string, im *Image) ([]pkg, error) {
	var sys system
	for _, name := range []string{"/etc/os-release", "/usr/lib/os-release"} {
		text, err := readAll(ctx, open, name, maxRelease)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if sys = readSystem(string(text)); sys.id != "" {
			break
		}
	}
	im.System, im.Over = sys.name, sys.over(time.Now())
	set := newPkgSet(defaultLimits.packages)
	err := systemPackages(ctx, open, dir, sys, im.File, set)
	im.Packages = len(set.list) / max(1, len(sys.ecosystems()))
	switch {
	case errors.Is(err, errNoListKnown):
		im.Note = core.T(
			"This image holds no list of its packages, as very small images do. There was nothing to compare.",
			"Çok küçük imajlarda olduğu gibi bu imajda da paketlerinin listesi yok. Karşılaştırılacak bir şey bulunmadı.")
	case errors.Is(err, errOldStore):
		im.Note = core.T(
			"This image keeps its list of packages in an old form that we cannot read. Its packages were not compared.",
			"Bu imaj paket listesini okuyamadığımız eski bir biçimde tutuyor. Paketleri karşılaştırılmadı.")
	case err != nil:
		return nil, err
	case set.full:
		im.Note = core.T(
			"This image has more packages than we look at. Some of them were not compared.",
			"Bu imajda baktığımızdan fazla paket var. Bir kısmı karşılaştırılmadı.")
	case len(sys.ecosystems()) == 0:
		im.Note = core.T(
			"The public list of known holes has nothing about this system, so its packages were not compared.",
			"Bilinen açıkların herkese açık listesinde bu sistem hakkında bir şey yok, bu yüzden paketleri karşılaştırılmadı.")
		return nil, nil
	}
	return set.list, nil
}

// systemPackages reads the list that the package manager of the system keeps.
func systemPackages(ctx context.Context, open reader, dir string, sys system, mark string, set *pkgSet) error {
	ecos := sys.ecosystems()
	if len(ecos) == 0 {
		ecos = []string{sys.id} // only to count them
	}
	found := false
	add := func(name, version string) {
		if name == "" || version == "" || kernel(name) {
			return
		}
		for _, eco := range ecos {
			set.add(pkg{Eco: eco, Name: name, Version: version, File: mark})
		}
	}
	each := func(name string, read func(r io.Reader) error) error {
		f, body, err := openFile(ctx, open, name)
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		defer body.Close()
		found = true
		r := &shortened{r: body, left: maxPkgList}
		if f.Kind != core.FileFolder {
			return read(r)
		}
		for t := tar.NewReader(r); ; {
			h, err := t.Next()
			if err == io.EOF {
				return nil
			}
			if err != nil {
				return err
			}
			if h.Typeflag == tar.TypeReg && !strings.HasSuffix(h.Name, ".md5sums") {
				if err := read(t); err != nil {
					return err
				}
			}
		}
	}
	rpm := func() error {
		return readRPM(ctx, open, dir, func(name, source, version string) {
			if strings.HasPrefix(ecos[0], ecoRocky) { // its list names the source package, the other ones each part of it
				name = source
			}
			add(name, version)
		})
	}
	// Somebody may have put a list of another system into the image as well, so the own one goes first.
	first := strings.HasPrefix(ecos[0], ecoRocky) || strings.HasPrefix(ecos[0], ecoAlma) || strings.HasPrefix(ecos[0], ecoRedHat)
	if first {
		if err := rpm(); !errors.Is(err, errNoListKnown) {
			return err
		}
	}
	for _, name := range []string{"/lib/apk/db/installed", "/usr/lib/apk/db/installed"} {
		if err := each(name, func(r io.Reader) error { return readApk(r, add) }); err != nil {
			return err
		}
		if found {
			return nil
		}
	}
	// Images without a package manager still name their packages, one file for each.
	for _, name := range []string{"/var/lib/dpkg/status", "/var/lib/dpkg/status.d"} {
		if err := each(name, func(r io.Reader) error { return readDeb(r, add) }); err != nil {
			return err
		}
	}
	if found {
		return nil
	}
	if first {
		return errNoListKnown
	}
	return rpm()
}

// kernel tells whether a package belongs to the kernel. A container runs on the one of its machine, and what an image
// brings of it are descriptions for compilers, with thousands of holes that are not there.
func kernel(name string) bool {
	switch name {
	case "linux", "linux-headers", "linux-lts", "linux-signed", "kernel", "kernel-headers":
		return true
	}
	return strings.HasPrefix(name, "linux-hwe") || strings.HasPrefix(name, "linux-signed-")
}

// readDeb reads the list of dpkg. A hole is known under the name of the source, which several packages share.
func readDeb(r io.Reader, add func(name, version string)) error {
	var name, source, version string
	installed := true // the small images do not write a status
	end := func() {
		if installed && name != "" {
			from, own, has := strings.Cut(source, " (")
			if from == "" {
				from = name
			}
			if has {
				version = strings.TrimSuffix(own, ")")
			}
			add(from, version)
		}
		name, source, version, installed = "", "", "", true
	}
	err := eachLine(r, func(line string) {
		if line == "" {
			end()
			return
		}
		key, value, _ := strings.Cut(line, ":")
		value = strings.TrimSpace(value)
		switch key {
		case "Package":
			name = value
		case "Source":
			source = value
		case "Version":
			version = value
		case "Status":
			installed = strings.HasSuffix(value, " installed")
		}
	})
	end()
	return err
}

// readApk reads the list of apk, see apk-installed(5).
func readApk(r io.Reader, add func(name, version string)) error {
	var name, origin, version string
	end := func() {
		if origin == "" {
			origin = name
		}
		add(origin, version)
		name, origin, version = "", "", ""
	}
	err := eachLine(r, func(line string) {
		switch {
		case line == "":
			end()
		case strings.HasPrefix(line, "P:"):
			name = line[2:]
		case strings.HasPrefix(line, "o:"):
			origin = line[2:]
		case strings.HasPrefix(line, "V:"):
			version = line[2:]
		}
	})
	end()
	return err
}

// eachLine hands on the beginning of every line. What we look for stands in short ones.
func eachLine(r io.Reader, do func(line string)) error {
	in := bufio.NewReaderSize(r, 4096)
	for {
		part, more, err := in.ReadLine()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		line := string(part)
		for more && err == nil {
			_, more, err = in.ReadLine()
		}
		if err != nil && err != io.EOF {
			return err
		}
		do(line)
	}
}

// openFile answers os.ErrNotExist when the container does not have the file.
func openFile(ctx context.Context, open reader, name string) (core.File, io.ReadCloser, error) {
	f, body, err := open(ctx, name)
	var known *core.Error
	if errors.As(err, &known) && (known.Code == "no_file" || known.Code == "not_a_file") {
		err = fmt.Errorf("%s: %w", name, os.ErrNotExist)
	}
	return f, body, err
}

func readAll(ctx context.Context, open reader, name string, most int64) ([]byte, error) {
	f, body, err := openFile(ctx, open, name)
	if err != nil {
		return nil, err
	}
	defer body.Close()
	if f.Kind != core.FileFile {
		return nil, fmt.Errorf("%s: %w", name, os.ErrNotExist)
	}
	return io.ReadAll(&shortened{r: body, left: most})
}

// save copies a file out of the container.
func save(ctx context.Context, open reader, name, dir string, most int64) (string, error) {
	f, body, err := openFile(ctx, open, name)
	if err != nil {
		return "", err
	}
	defer body.Close()
	if f.Kind != core.FileFile {
		return "", fmt.Errorf("%s: %w", name, os.ErrNotExist)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	to := filepath.Join(dir, path.Base(name))
	out, err := os.OpenFile(to, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0o600)
	if err != nil {
		return "", err
	}
	_, err = io.Copy(out, &shortened{r: body, left: most})
	return to, errors.Join(err, out.Close())
}

// shortened fails when there is more than expected, instead of taking a part for the whole.
type shortened struct {
	r    io.Reader
	left int64
}

func (s *shortened) Read(p []byte) (int, error) {
	n, err := s.r.Read(p)
	if s.left -= int64(n); s.left < 0 {
		return 0, errListTooLong
	}
	return n, err
}
