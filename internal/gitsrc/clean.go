package gitsrc

import (
	"archive/tar"
	"archive/zip"
	"bufio"
	"bytes"
	"cmp"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/ignore"
)

const (
	maxSmallFile  = 64 << 10 // of a .env or .gitignore file that is read
	maxIgnoreRows = 1000     // of all .gitignore files together
	maxUnpacked   = 8 << 30  // read from a compressed file, with everything that is left out
	keptTop       = "code"   // the one folder at the top of the files we keep, as extract expects
)

var (
	errUploadKind = core.Bad("file", "upload_unknown_kind", core.T(
		"This is not a zip or tar file. Choose a folder, or pack it as .zip or .tar.gz first.",
		"Bu bir zip ya da tar dosyası değil. Bir klasör seçin ya da önce .zip veya .tar.gz olarak paketleyin."))
	errUploadDamaged = core.Bad("file", "upload_damaged", core.T(
		"The file is damaged or did not arrive completely. Pack it again and send it once more.",
		"Dosya bozuk ya da eksik ulaştı. Yeniden paketleyip tekrar gönderin."))
	errUploadLocked = core.Bad("file", "upload_locked", core.T(
		"This zip file is protected with a password. Pack the folder again without one.",
		"Bu zip dosyası parolayla korunuyor. Klasörü parolasız olarak yeniden paketleyin."))
	errUploadMethod = core.Bad("file", "upload_unknown_method", core.T(
		"This zip file was packed in an unusual way that we cannot read. Pack the folder again with the zip program of your system.",
		"Bu zip dosyası okuyamadığımız, alışılmadık bir yöntemle paketlenmiş. Klasörü sisteminizin kendi zip programıyla yeniden paketleyin."))
	errUploadEmpty = core.Bad("file", "upload_empty", core.T(
		"There are no files in it that an app could be made from.",
		"İçinde uygulama oluşturulabilecek bir dosya yok."))
	errUploadBig = core.Bad("file", "upload_too_big", core.T(
		"This is too big. Gocker accepts up to 1 GB and 200,000 files. Leave out videos, databases and other large files.",
		"Bu çok büyük. Gocker en fazla 1 GB ve 200.000 dosya kabul eder. Videoları, veritabanlarını ve diğer büyük dosyaları dışarıda bırakın."))
)

func errUploadUnsafe(name string) error {
	return core.Bad("file", "upload_unsafe_file", core.Tf(
		"“%s” leads out of the folder or is not a normal file. Remove it and send the folder again.",
		"“%s” klasörün dışına çıkıyor ya da olağan bir dosya değil. Onu kaldırıp klasörü yeniden gönderin.", oneLine(name, 120)))
}

// leftOut are folders and files that tools make on somebody's own computer. In an app they are useless or, made for
// another system, harmful.
var leftOut = map[string]bool{
	".git": true, ".hg": true, ".svn": true, "node_modules": true, ".venv": true, "venv": true, "__pycache__": true,
	".next": true, ".nuxt": true, ".svelte-kit": true, ".turbo": true, ".parcel-cache": true, ".gradle": true, ".terraform": true,
	"__macosx": true, ".ds_store": true, "thumbs.db": true, "desktop.ini": true, ".idea": true, ".vs": true,
}

// LeftOut tells whether a file or folder with this name never belongs to code that is sent.
func LeftOut(base string) bool {
	return leftOut[strings.ToLower(base)] || strings.HasPrefix(base, "._")
}

// OwnEnv: files with the variables of somebody's own computer. Git projects leave the same ones out.
func OwnEnv(base string) bool {
	return base == ".env" || base == ".env.local" || (strings.HasPrefix(base, ".env.") && strings.HasSuffix(base, ".local"))
}

// sending is what the sender said about the files.
type sending struct {
	asIs bool   // .gitignore was followed already, by a sender who knows what Git holds, and nothing lies around the code
	root string // the folder the app is in
}

// cleaned tells what became of the files somebody sent.
type cleaned struct {
	files    int
	env      string // the content of the .env file at the top, which itself is left out
	envFile  bool   // there was one, anywhere
	ignored  int    // files a .gitignore names
	packages bool   // installed packages were left out
}

// sentEntry is one line of a sent archive.
type sentEntry struct {
	name string // as written there
	kind byte   // tar.TypeReg, tar.TypeDir, tar.TypeSymlink, or 0 for anything else
	exec bool
	size int64
	link string
	open func() (io.ReadCloser, error)
}

// cleanUp reads a zip or tar file and writes the code in it to w, as the .tar.gz that extract understands. Folders
// around the code are dropped, and so is everything that does not belong into an app.
func cleanUp(f io.ReaderAt, size int64, w io.Writer, how sending) (cleaned, error) {
	each, err := openSent(f, size)
	if err != nil {
		return cleaned{}, err
	}
	p, err := planOf(each, how)
	if err != nil {
		return cleaned{}, err
	}
	zw, _ := gzip.NewWriterLevel(w, gzip.BestSpeed) // the level is valid
	tw := tar.NewWriter(zw)
	n := -1
	err = each(func(e sentEntry) error {
		if n++; n >= len(p.names) || p.names[n] == "" {
			return nil
		}
		return writeEntry(tw, keptTop+"/"+p.names[n], e)
	})
	if err == nil {
		err = errors.Join(tw.Close(), zw.Close())
	}
	return p.cleaned, uploadError(err)
}

// uploadError gives every failure of reading a sent file its sentence. What is left is a problem with our own disk.
func uploadError(err error) error {
	var known *core.Error
	switch {
	case err == nil || errors.As(err, &known):
		return err
	case errors.Is(err, zip.ErrAlgorithm):
		return errUploadMethod.With(err)
	}
	return errDiskWrite.With(err)
}

type plan struct {
	cleaned
	names []string // of every entry in its new place, "" = left out
}

// planOf looks through the names first: only then is it known which folders lie around everything.
func planOf(each func(func(sentEntry) error) error, how sending) (plan, error) {
	var p plan
	type ignoreFile struct{ dir, text string }
	var ignores []ignoreFile
	envs := map[string]string{} // by folder
	var kinds []byte
	total, letters := int64(0), 0
	err := each(func(e sentEntry) error {
		if letters += len(e.name); len(p.names) >= maxTreeEntries || letters > maxTreeNames {
			return errUploadBig
		}
		name, ok := sentName(e.name)
		base := path.Base(name)
		keep := false
		switch {
		case !ok:
			return errUploadUnsafe(e.name)
		case name == "":
		case slices.ContainsFunc(strings.Split(name, "/"), LeftOut):
			p.packages = p.packages || strings.Contains("/"+name+"/", "/node_modules/")
		case OwnEnv(base) && e.kind == tar.TypeReg:
			p.envFile = true
			if base == ".env" && e.size <= maxSmallFile && len(envs) < 100 {
				text, err := readSmall(e)
				if err != nil {
					return err
				}
				envs[path.Dir(name)] = text
			}
		case e.kind == 0:
			return errUploadUnsafe(e.name)
		default:
			keep = true
			if total += e.size; e.size < 0 || total > maxTreeBytes || total < 0 {
				return errUploadBig
			}
			if base == ".gitignore" && !how.asIs && e.kind == tar.TypeReg && e.size <= maxSmallFile {
				text, err := readSmall(e)
				if err != nil {
					return err
				}
				ignores = append(ignores, ignoreFile{path.Dir(name), text})
			}
		}
		if !keep {
			name = ""
		}
		p.names, kinds = append(p.names, name), append(kinds, e.kind)
		return nil
	})
	if err != nil {
		return p, uploadError(err)
	}

	// The rules of lower folders come last, because the last one that matches decides.
	slices.SortStableFunc(ignores, func(a, b ignoreFile) int { return cmp.Compare(depth(a.dir), depth(b.dir)) })
	var rules ignore.Rules
	for _, f := range ignores {
		for line := range strings.Lines(f.text) {
			if r, ok := ignore.Parse(f.dir, strings.TrimRight(line, "\r\n")); ok && len(rules) < maxIgnoreRows {
				rules = append(rules, r)
			}
		}
	}
	if len(rules) > 0 {
		out := outside{rules: rules, dirs: map[string]bool{".": false}}
		for i, name := range p.names {
			if name != "" && out.has(name, kinds[i] == tar.TypeDir) {
				p.names[i] = ""
				if kinds[i] != tar.TypeDir {
					p.ignored++
				}
			}
		}
	}

	top := ""
	if !how.asIs {
		top = around(commonTop(p.names, kinds), how.root)
	}
	for i, name := range p.names {
		rest, ok := strings.CutPrefix(name, top)
		if !ok {
			rest = "" // a folder around the code
		}
		if p.names[i] = rest; rest != "" && kinds[i] != tar.TypeDir {
			p.files++
		}
	}
	if p.files == 0 {
		return p, errUploadEmpty
	}
	p.env = envs[path.Clean("./"+top)]
	return p, nil
}

func depth(dir string) int {
	if dir == "." {
		return 0
	}
	return 1 + strings.Count(dir, "/")
}

// outside answers what .gitignore files leave out: also everything below a folder they name.
type outside struct {
	rules ignore.Rules
	dirs  map[string]bool
}

func (o outside) has(name string, dir bool) bool {
	return o.folder(path.Dir(name)) || o.rules.Match(name, dir)
}

func (o outside) folder(dir string) bool {
	out, known := o.dirs[dir]
	if !known {
		out = o.has(dir, true)
		o.dirs[dir] = out
	}
	return out
}

// commonTop finds the folders that lie around all files, "" or with a slash at the end. Packing a folder puts one
// around its files, and unpacking and packing again another one.
func commonTop(names []string, kinds []byte) string {
	top := ""
	for {
		next := ""
		for i, name := range names {
			if name == "" || kinds[i] == tar.TypeDir {
				continue
			}
			dir, _, ok := strings.Cut(name[len(top):], "/")
			if !ok || (next != "" && dir != next) {
				return top
			}
			next = dir
		}
		if next == "" {
			return top
		}
		top += next + "/"
	}
}

// around leaves the app's own folder out of those that lie around the code: when apps/web is all there is, an app in the
// folder apps/web must still find it.
func around(top, root string) string {
	root = strings.Trim(path.Clean("/"+root), "/") + "/"
	for i := range len(top) {
		if (i == 0 || top[i-1] == '/') && strings.HasPrefix(root, top[i:]) {
			return top[:i]
		}
	}
	return top
}

// sentName makes a name from an archive plain: slashes only, no "." and nothing before the first folder. It refuses
// "..", which no program writes when it packs a folder.
func sentName(raw string) (string, bool) {
	var parts []string
	for p := range strings.SplitSeq(strings.ToValidUTF8(raw, "_"), "/") {
		switch p {
		case "", ".":
		case "..":
			return "", false
		default:
			parts = append(parts, p)
		}
	}
	name := strings.Join(parts, "/")
	return name, len(name) <= maxPath && !strings.ContainsRune(name, 0)
}

func readSmall(e sentEntry) (string, error) {
	r, err := e.open()
	if err != nil {
		return "", err
	}
	defer r.Close()
	b, err := io.ReadAll(io.LimitReader(r, maxSmallFile))
	if err != nil {
		return "", errUploadDamaged.With(err)
	}
	b = bytes.TrimPrefix(b, []byte("\ufeff"))
	if !utf8.Valid(b) || bytes.IndexByte(b, 0) >= 0 {
		return "", nil
	}
	return string(b), nil
}

func writeEntry(tw *tar.Writer, name string, e sentEntry) error {
	h := &tar.Header{Name: name, Typeflag: e.kind, Mode: 0o644}
	switch e.kind {
	case tar.TypeDir:
		h.Name, h.Mode = name+"/", 0o755
		return tw.WriteHeader(h)
	case tar.TypeSymlink:
		target := e.link
		if e.open != nil { // a zip file keeps it as the content
			var err error
			if target, err = readSmall(e); err != nil {
				return err
			}
		}
		if len(target) > maxPath || !linkStaysInside(strings.TrimPrefix(name, keptTop+"/"), target) {
			return errUploadUnsafe(e.name)
		}
		h.Linkname = target
		return tw.WriteHeader(h)
	}
	body, err := e.open()
	if err != nil {
		return err
	}
	defer body.Close()
	src := &readErr{r: body}
	r := bufio.NewReader(src)
	// Browsers and Windows do not know which files are programs. A script says so in its first line.
	if start, _ := r.Peek(2); e.exec || string(start) == "#!" {
		h.Mode = 0o755
	}
	h.Size = e.size
	if err := tw.WriteHeader(h); err != nil {
		return err
	}
	n, err := io.Copy(tw, r)
	switch {
	case src.err != nil:
		return sentReadError(src.err)
	case errors.Is(err, tar.ErrWriteTooLong) || (err == nil && n != e.size):
		return errUploadDamaged.With(fmt.Errorf("%q has %d bytes instead of %d", e.name, n, e.size))
	}
	return err
}

// sentReadError: reading what somebody sent failed, so it is not our disk.
func sentReadError(err error) error {
	var known *core.Error
	if errors.As(err, &known) || errors.Is(err, zip.ErrAlgorithm) {
		return err
	}
	return errUploadDamaged.With(err)
}

// openSent recognises the kind of file by its first bytes. The function it returns goes through all entries, as often as needed.
func openSent(f io.ReaderAt, size int64) (func(func(sentEntry) error) error, error) {
	head := make([]byte, 512)
	n, err := f.ReadAt(head, 0)
	if err != nil && err != io.EOF {
		return nil, errDiskWrite.With(err)
	}
	head = head[:n]
	switch {
	case bytes.HasPrefix(head, []byte("PK\x03\x04")) || bytes.HasPrefix(head, []byte("PK\x05\x06")):
		z, err := zip.NewReader(f, size)
		if err != nil {
			return nil, errUploadDamaged.With(err)
		}
		return func(do func(sentEntry) error) error { return eachZip(z, do) }, nil
	case bytes.HasPrefix(head, []byte{0x1f, 0x8b}):
		return func(do func(sentEntry) error) error {
			z, err := gzip.NewReader(io.NewSectionReader(f, 0, size))
			if err != nil {
				return errUploadDamaged.With(err)
			}
			return eachTar(&endless{r: z, left: maxUnpacked}, do)
		}, nil
	case len(head) == 512 && string(head[257:262]) == "ustar":
		return func(do func(sentEntry) error) error { return eachTar(io.NewSectionReader(f, 0, size), do) }, nil
	}
	return nil, errUploadKind
}

// endless is what a small file unpacks to when it was made to fill a disk; reading it ends after left bytes.
type endless struct {
	r    io.Reader
	left int64
}

func (c *endless) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	if c.left -= int64(n); c.left < 0 {
		return 0, errUploadBig
	}
	return n, err
}

func eachZip(z *zip.Reader, do func(sentEntry) error) error {
	for _, f := range z.File {
		mode := f.Mode()
		e := sentEntry{name: strings.ReplaceAll(f.Name, `\`, "/"), exec: mode&0o111 != 0, size: int64(f.UncompressedSize64), open: f.Open}
		switch {
		case mode.IsDir() || strings.HasSuffix(e.name, "/"):
			e.kind, e.size = tar.TypeDir, 0
		case mode.IsRegular():
			e.kind = tar.TypeReg
		case mode&fs.ModeSymlink != 0:
			e.kind = tar.TypeSymlink
		}
		if f.Flags&1 != 0 && e.kind == tar.TypeReg {
			return errUploadLocked
		}
		if err := do(e); err != nil {
			return err
		}
	}
	return nil
}

func eachTar(r io.Reader, do func(sentEntry) error) error {
	tr := tar.NewReader(r)
	for n := 0; ; n++ {
		h, err := tr.Next()
		if err == io.EOF {
			if n == 0 {
				return errUploadKind
			}
			return nil
		}
		if err != nil && !errors.Is(err, tar.ErrInsecurePath) { // names are checked by us
			if n == 0 && (errors.Is(err, tar.ErrHeader) || errors.Is(err, io.ErrUnexpectedEOF)) { // something else in a .gz file
				return errUploadKind.With(err)
			}
			return sentReadError(err)
		}
		if h.Typeflag == tar.TypeXGlobalHeader {
			continue
		}
		e := sentEntry{name: h.Name, exec: h.Mode&0o111 != 0, size: h.Size, link: h.Linkname}
		switch h.Typeflag {
		case tar.TypeDir, tar.TypeReg, tar.TypeSymlink:
			e.kind = h.Typeflag
		}
		if e.kind == tar.TypeReg {
			e.open = func() (io.ReadCloser, error) { return io.NopCloser(tr), nil }
		}
		if err := do(e); err != nil {
			return err
		}
	}
}

// openFile is the file of an upload with its size.
func openFile(name string) (*os.File, int64, error) {
	f, err := os.Open(name)
	if err != nil {
		return nil, 0, err
	}
	fi, err := f.Stat()
	if err != nil {
		return nil, 0, errors.Join(err, f.Close())
	}
	return f, fi.Size(), nil
}
