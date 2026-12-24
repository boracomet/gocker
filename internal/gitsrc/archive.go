package gitsrc

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"github.com/boracomet/gocker/internal/core"
)

const (
	maxTreeBytes   = 1 << 30
	maxTreeEntries = 200_000
	maxTreeNames   = 32 << 20 // length of all paths together
	maxPath        = 4096     // the longest path Linux takes
	peekDepth      = 4
	peekFileBytes  = 1 << 20
)

// treeOptions limits what is written to disk.
type treeOptions struct {
	bytes   int64
	entries int
	// peek keeps only what is needed to recognise a project: the upper folders below
	// under, and the first part of big files.
	peek  bool
	under string
}

var fullTree = treeOptions{bytes: maxTreeBytes, entries: maxTreeEntries}

// treeNotes tells what a download did not bring, and how much it brought.
type treeNotes struct {
	from     string            // the address it came from in the end
	modules  map[string]string // folder → commit of the submodules; an archive of GitHub does not tell them
	pointers []pointer         // files that only say which large file belongs in their place
	hidden   bool              // GitHub left files out of the download, as .gitattributes says

	bytes   int64
	entries int
}

var (
	errTreeTooBig = core.Conflict("repo_too_big", core.T(
		"This repository is too big. Gocker accepts up to 1 GB and 200,000 files. Move large files out of the repository and try again.",
		"Bu depo çok büyük. Gocker en fazla 1 GB ve 200.000 dosya kabul eder. Büyük dosyaları depodan çıkarıp tekrar deneyin."))
	errTreeDamaged = core.Unavailable("download_failed", core.T(
		"The download of the code stopped before it was complete. Please try again.",
		"Kodun indirilmesi tamamlanmadan durdu. Lütfen tekrar deneyin."))
	errDiskWrite = core.Unavailable("disk_write_failed", core.T(
		"Gocker could not save the code on this machine. Check that the disk is not full.",
		"Gocker kodu bu makineye kaydedemedi. Diskin dolu olmadığını kontrol edin."))
)

func errUnsafe(name, why string) error {
	name = oneLine(name, 120)
	return core.Conflict("repo_unsafe_file", core.Tf(
		"Gocker did not use this code: “%s” would reach files outside the project. Remove it from the repository and try again.",
		"Gocker bu kodu kullanmadı: “%s” proje dışındaki dosyalara ulaşırdı. Onu depodan kaldırıp tekrar deneyin.", name)).With(fmt.Errorf("%s: %q", why, name))
}

func errBadName(name string) error {
	return core.Conflict("repo_bad_file_name", core.Tf(
		"This machine cannot store a file called “%s”. Rename it in the repository and try again.",
		"Bu makine “%s” adında bir dosyayı saklayamıyor. Depoda adını değiştirip tekrar deneyin.", oneLine(name, 120)))
}

// extractor writes one archive below root. os.Root is the second wall: even a mistake
// in the checks below could not write outside the folder.
type extractor struct {
	root *os.Root
	o    treeOptions
	dirs map[string]bool // real folders made so far
	buf  []byte
	note treeNotes
}

// extract unpacks a .tar.gz whose content sits in one top folder, which is dropped.
func extract(r io.Reader, dir string, o treeOptions) (treeNotes, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return treeNotes{}, errDiskWrite.With(err)
	}
	defer root.Close()
	zr, err := gzip.NewReader(r)
	if err != nil {
		return treeNotes{}, errTreeDamaged.With(err)
	}
	x := &extractor{root: root, o: o, dirs: map[string]bool{".": true}, buf: make([]byte, 32<<10)}
	tr := tar.NewReader(zr)
	files, names := 0, 0
	for n := 0; ; n++ {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if errors.Is(err, tar.ErrInsecurePath) {
			return x.note, errUnsafe(h.Name, "insecure path")
		}
		if err != nil {
			return x.note, errTreeDamaged.With(err)
		}
		if names += len(h.Name); n >= o.entries || names > maxTreeNames {
			return x.note, errTreeTooBig
		}
		if h.Typeflag == tar.TypeXGlobalHeader {
			continue
		}
		if x.note.bytes += max(h.Size, 0); x.note.bytes > o.bytes {
			return x.note, errTreeTooBig
		}
		x.note.entries++
		if err := x.entry(h, tr); err != nil {
			return x.note, err
		}
		if h.Typeflag == tar.TypeReg {
			files++
		}
	}
	if files == 0 {
		return x.note, errRepoEmpty
	}
	return x.note, nil
}

func (x *extractor) entry(h *tar.Header, r io.Reader) error {
	name, err := entryName(h.Name)
	if err != nil || name == "" {
		return err
	}
	if x.o.peek && !nearTop(name, x.o.under) {
		return nil
	}
	switch h.Typeflag {
	case tar.TypeDir:
		return x.folder(name)
	case tar.TypeReg:
		return x.file(name, h, r)
	case tar.TypeSymlink:
		if len(h.Linkname) > maxPath {
			return errBadName(name)
		}
		if !linkStaysInside(name, h.Linkname) {
			return errUnsafe(name, "symlink leaves the folder")
		}
		return x.symlink(name, h.Linkname)
	case tar.TypeLink:
		old, err := entryName(h.Linkname)
		if err != nil || old == "" {
			return errUnsafe(name, "hard link leaves the folder")
		}
		return x.hardlink(name, old)
	}
	return errUnsafe(name, "special file")
}

// entryName drops the top folder of an archive path and refuses names that could lead somewhere else.
func entryName(raw string) (string, error) {
	parts := strings.Split(strings.TrimSuffix(raw, "/"), "/")
	for _, p := range parts {
		if p == "" || p == "." || p == ".." || strings.EqualFold(p, ".git") {
			return "", errUnsafe(raw, "bad path")
		}
	}
	name := strings.Join(parts[1:], "/")
	if name == "" {
		return "", nil
	}
	if len(name) > maxPath || strings.ContainsRune(name, 0) || !filepath.IsLocal(filepath.FromSlash(name)) || (runtime.GOOS == "windows" && strings.Contains(name, `\`)) {
		return "", errBadName(name)
	}
	return name, nil
}

// linkStaysInside checks a symlink by its text alone. ".." may only come first: after a
// folder that is itself a link, ".." would not go where the text says.
func linkStaysInside(name, target string) bool {
	if target == "" || path.IsAbs(target) || strings.Contains(target, `\`) || strings.ContainsRune(target, 0) || filepath.VolumeName(target) != "" {
		return false
	}
	depth, down := strings.Count(name, "/"), false
	for p := range strings.SplitSeq(target, "/") {
		switch p {
		case "", ".":
		case "..":
			if depth--; depth < 0 || down {
				return false
			}
		default:
			down = true
		}
	}
	return true
}

// workspaceFiles above the chosen folder tell how a JavaScript workspace installs its packages.
var workspaceFiles = []string{"package.json", "pnpm-workspace.yaml", "package-lock.json", "npm-shrinkwrap.json", "yarn.lock", "pnpm-lock.yaml",
	"bun.lock", "bun.lockb", ".yarnrc.yml", ".npmrc", ".nvmrc", ".node-version"}

// nearTop reports whether name is one of the upper files below the folder under, or leads to it.
func nearTop(name, under string) bool {
	if under != "" {
		rest, ok := strings.CutPrefix(name, under+"/")
		if !ok {
			dir, file := path.Split(name)
			return name == under || strings.HasPrefix(under, name+"/") || strings.HasPrefix(under, dir) && slices.Contains(workspaceFiles, file)
		}
		name = rest
	}
	return strings.Count(name, "/") < peekDepth
}

// folder makes name and its parents. A parent that is a link is refused: no Git tree can hold
// something below a link, only a prepared archive can.
func (x *extractor) folder(name string) error {
	if x.dirs[name] {
		return nil
	}
	if err := x.folder(path.Dir(name)); err != nil {
		return err
	}
	if len(x.dirs) > x.o.entries { // an archive need not list the folders above a file
		return errTreeTooBig
	}
	if err := x.root.Mkdir(filepath.FromSlash(name), 0o755); errors.Is(err, fs.ErrExist) {
		if fi, err := x.root.Lstat(filepath.FromSlash(name)); err != nil || !fi.IsDir() {
			return errUnsafe(name, "a parent is not a folder")
		}
	} else if err != nil {
		return errDiskWrite.With(err)
	}
	x.dirs[name] = true
	return nil
}

// place runs create for name. When something is there already the later entry wins, as in Git
// on disks that do not tell upper and lower case apart; folders are never replaced.
func (x *extractor) place(name string, create func(native string) error) error {
	if err := x.folder(path.Dir(name)); err != nil {
		return err
	}
	native := filepath.FromSlash(name)
	err := create(native)
	if err != nil { // for a folder Windows does not say "exists"
		if fi, lerr := x.root.Lstat(native); lerr == nil && fi.IsDir() {
			return errUnsafe(name, "a folder has the same name")
		}
	}
	if errors.Is(err, fs.ErrExist) {
		if err = x.root.Remove(native); err == nil {
			err = create(native)
		}
	}
	if err != nil {
		return errDiskWrite.With(err)
	}
	return nil
}

func (x *extractor) file(name string, h *tar.Header, r io.Reader) error {
	perm := fs.FileMode(0o644)
	if h.Mode&0o111 != 0 {
		perm = 0o755
	}
	if x.o.peek {
		r = io.LimitReader(r, peekFileBytes)
	}
	if attributes := path.Base(name) == ".gitattributes" && h.Size < 64<<10; attributes || h.Size < 1024 {
		small, err := io.ReadAll(r)
		if err != nil {
			return errTreeDamaged.With(err)
		}
		if oid, size, ok := parsePointer(small); ok && len(x.note.pointers) < maxPointers {
			x.note.pointers = append(x.note.pointers, pointer{name: name, oid: oid, size: size})
		}
		x.note.hidden = x.note.hidden || (attributes && (bytes.Contains(small, []byte("export-ignore")) || bytes.Contains(small, []byte("export-subst"))))
		r = bytes.NewReader(small)
	}
	var f *os.File
	if err := x.place(name, func(native string) (err error) {
		f, err = x.root.OpenFile(native, os.O_WRONLY|os.O_CREATE|os.O_EXCL, perm)
		return err
	}); err != nil {
		return err
	}
	src := &readErr{r: r}
	// The plain wrappers make CopyBuffer use our buffer instead of allocating one per file.
	_, err := io.CopyBuffer(struct{ io.Writer }{f}, src, x.buf)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	switch {
	case src.err != nil:
		return errTreeDamaged.With(src.err)
	case err != nil:
		return errDiskWrite.With(err)
	}
	return nil
}

// readErr remembers whether a copy failed while reading, so the network is not blamed for a full disk.
type readErr struct {
	r   io.Reader
	err error
}

func (e *readErr) Read(p []byte) (int, error) {
	n, err := e.r.Read(p)
	if err != nil && err != io.EOF {
		e.err = err
	}
	return n, err
}

func (x *extractor) symlink(name, target string) error {
	return x.place(name, func(native string) error {
		if runtime.GOOS != "windows" {
			return x.root.Symlink(target, native)
		}
		// Windows needs special rights for links. Git writes the target into a plain file there; so do we.
		f, err := x.root.OpenFile(native, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
		if err != nil {
			return err
		}
		_, err = io.WriteString(f, target)
		return errors.Join(err, f.Close())
	})
}

func (x *extractor) hardlink(name, old string) error {
	fi, err := x.root.Lstat(filepath.FromSlash(old))
	if err != nil || !fi.Mode().IsRegular() {
		if x.o.peek {
			return nil // the file was left out on purpose
		}
		return errUnsafe(name, "hard link to something that is not a file here")
	}
	return x.place(name, func(native string) error { return x.root.Link(filepath.FromSlash(old), native) })
}
