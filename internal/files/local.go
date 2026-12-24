package files

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/user"
	"path"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/lazyre"
)

// local is the disk of the machine the panel runs on. The panel's own folder stays closed: with what is in it somebody
// could sign in as anybody, and changing it would break the panel.
type local struct{ closed string }

var _ core.Disk = local{}

var errClosed = core.Conflict("panel_folder", core.T(
	"The panel's own folder stays closed here: it holds the keys and passwords of everything. Use the page Backups to save it.",
	"Panelin kendi klasörü burada kapalı kalır: içinde her şeyin anahtarları ve parolaları durur. Kopyasını almak için Yedekler sayfasını kullanın."))

var errView = core.Conflict("not_files", core.T(
	"What is in /proc are not files but a view into the running programs. It stays closed here.",
	"/proc içindekiler dosya değil, çalışan programlara açılan bir penceredir. Burada kapalı kalır."))

var (
	drive   = lazyre.New(`^/[A-Za-z]:(/|$)`)
	badName = lazyre.New(`[\\:*?"<>|\x00-\x1f]|[. ](/|$)`) // on Windows; "a:b" would be a hidden part of a
)

// native turns a path of the panel into one of the system.
func native(p string) (string, error) {
	if !path.IsAbs(p) || strings.ContainsRune(p, 0) {
		return "", fs.ErrInvalid
	}
	p = path.Clean(p)
	if runtime.GOOS != "windows" {
		return p, nil
	}
	if !drive.MatchString(p) || badName.MatchString(p[3:]) {
		return "", fs.ErrInvalid
	}
	return filepath.FromSlash(p[1:3] + "/" + strings.TrimPrefix(p[3:], "/")), nil
}

func fromNative(p string) string {
	if p = filepath.ToSlash(p); !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	return path.Clean(p)
}

// within tells whether a path is a folder or lies in it. It compares the folders themselves: names may differ in upper
// and lower case, or lead there in another way.
func within(p string, folder os.FileInfo) bool {
	for {
		if i, err := os.Stat(p); err == nil && os.SameFile(i, folder) {
			return true
		}
		up := filepath.Dir(p)
		if up == p {
			return false
		}
		p = up
	}
}

// way checks a path before it is used. Without follow the last part is meant itself, also when it is a link.
func (d local) way(p string, follow bool) (string, error) {
	n, err := native(p)
	if err != nil || d.closed == "" {
		return n, err
	}
	own, err := os.Stat(d.closed)
	if err != nil {
		return "", errClosed.With(err) // better nothing than the wrong thing
	}
	full := n
	up, upErr := filepath.EvalSymlinks(filepath.Dir(n))
	if upErr == nil {
		full = filepath.Join(up, filepath.Base(n))
	}
	i, err := os.Lstat(n)
	link := err == nil && i.Mode()&fs.ModeSymlink != 0
	if real, err := filepath.EvalSymlinks(n); err == nil && (follow || !link) {
		full = real
	} else if link && upErr == nil {
		full = up // the link itself may go, wherever it leads
	}
	if within(full, own) {
		return "", errClosed
	}
	if runtime.GOOS == "linux" && strings.HasPrefix(full, "/proc/") {
		return "", errView // the panel's own keys are in its memory
	}
	return n, nil
}

// whole refuses what would take the panel's folder along: a folder above it.
func (d local) whole(p string) (string, error) {
	n, err := d.way(p, false)
	if err != nil || d.closed == "" {
		return n, err
	}
	i, err := os.Lstat(n)
	if err != nil {
		return "", err
	}
	own, err := filepath.EvalSymlinks(d.closed)
	if err != nil {
		return "", err
	}
	if within(own, i) {
		return "", errClosed
	}
	return n, nil
}

func describe(name string, i fs.FileInfo) core.File {
	f := core.File{Name: name, Kind: core.FileOther, ChangedAt: i.ModTime().UnixMilli(), Mode: i.Mode().Perm()}
	switch {
	case i.IsDir():
		f.Kind = core.FileFolder
	case i.Mode().IsRegular():
		f.Kind, f.Size = core.FileFile, i.Size()
	case i.Mode()&fs.ModeSymlink != 0:
		f.Kind = core.FileLink
	}
	if runtime.GOOS == "windows" { // it has other rules; on another machine these are the usual ones
		if f.Mode = 0o644; i.IsDir() {
			f.Mode = 0o755
		}
	}
	return f
}

func (d local) Home(context.Context) (string, error) {
	home, err := os.UserHomeDir()
	if err != nil { // a service of the system is not told
		if u, err := user.Current(); err == nil {
			home = u.HomeDir
		}
	}
	return fromNative(home), nil
}

func (d local) Real(_ context.Context, p string) (string, error) {
	n, err := d.way(p, true)
	if err != nil {
		return "", err
	}
	n, err = filepath.EvalSymlinks(n)
	return fromNative(n), err
}

func (d local) List(ctx context.Context, dir string, limit int) ([]core.File, bool, error) {
	if runtime.GOOS == "windows" && path.Clean(dir) == "/" {
		return drives(), false, nil
	}
	n, err := d.way(dir, true)
	if err != nil {
		return nil, false, err
	}
	f, err := os.Open(n)
	if err != nil {
		return nil, false, err
	}
	defer f.Close()
	list := []core.File{}
	for {
		part, err := f.ReadDir(256)
		for _, e := range part {
			if len(list) == limit {
				return list, true, nil
			}
			if i, err := e.Info(); err == nil { // else it has gone in the meantime
				list = append(list, describe(e.Name(), i))
			}
		}
		if errors.Is(err, io.EOF) {
			return list, false, nil
		} else if err != nil {
			return nil, false, err
		} else if ctx.Err() != nil {
			return nil, false, context.Cause(ctx)
		}
	}
}

func drives() []core.File {
	list := []core.File{}
	for c := 'A'; c <= 'Z'; c++ {
		if i, err := os.Stat(string(c) + `:\`); err == nil {
			list = append(list, describe(string(c)+":", i))
		}
	}
	return list
}

func (d local) Look(_ context.Context, p string, follow bool) (core.File, error) {
	if runtime.GOOS == "windows" && path.Clean(p) == "/" {
		return core.File{Name: "/", Kind: core.FileFolder, Mode: 0o755}, nil
	}
	n, err := d.way(p, follow)
	if err != nil {
		return core.File{}, err
	}
	look := os.Lstat
	if follow {
		look = os.Stat
	}
	i, err := look(n)
	if err != nil {
		return core.File{}, err
	}
	return describe(path.Base(path.Clean(p)), i), nil
}

func (d local) Open(_ context.Context, p string) (io.ReadCloser, error) {
	n, err := d.way(p, true)
	if err != nil {
		return nil, err
	}
	i, err := os.Stat(n)
	if err != nil {
		return nil, err
	}
	if !i.Mode().IsRegular() { // reading a pipe or a device could wait for good
		return nil, fmt.Errorf("%s is not a file: %w", n, fs.ErrInvalid)
	}
	return os.Open(n)
}

func (d local) Create(_ context.Context, p string) (io.WriteCloser, error) {
	n, err := d.way(p, false)
	if err != nil {
		return nil, err
	}
	return os.OpenFile(n, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
}

func (d local) Mkdir(_ context.Context, p string) error {
	n, err := d.way(p, false)
	if err != nil {
		return err
	}
	return os.Mkdir(n, 0o700)
}

func (d local) Rename(_ context.Context, from, to string, replace bool) error {
	a, err := d.whole(from)
	if err != nil {
		return err
	}
	b, err := d.way(to, false)
	if err != nil {
		return err
	}
	if there, err := os.Lstat(b); err == nil && !replace {
		// Only another spelling of the same name is fine: "a" to "A" on a disk that does not tell them apart.
		if i, err := os.Lstat(a); err != nil || !os.SameFile(i, there) || !strings.EqualFold(a, b) {
			return fs.ErrExist
		}
	}
	return os.Rename(a, b)
}

func (d local) Remove(_ context.Context, p string) error {
	n, err := d.way(p, false)
	if err != nil {
		return err
	}
	return os.Remove(n)
}

func (d local) ReadLink(_ context.Context, p string) (string, error) {
	n, err := d.way(p, false)
	if err != nil {
		return "", err
	}
	to, err := os.Readlink(n)
	return filepath.ToSlash(to), err
}

func (d local) Link(_ context.Context, to, p string) error {
	n, err := d.way(p, false)
	if err != nil {
		return err
	}
	return os.Symlink(filepath.FromSlash(to), n)
}

func (d local) Dress(_ context.Context, p string, mode fs.FileMode, changedAt int64) error {
	n, err := d.way(p, true)
	if err != nil {
		return err
	}
	if runtime.GOOS != "windows" {
		if err := os.Chmod(n, mode.Perm()); err != nil {
			return err
		}
	}
	if changedAt <= 0 {
		return nil
	}
	at := time.UnixMilli(changedAt)
	return os.Chtimes(n, at, at)
}
