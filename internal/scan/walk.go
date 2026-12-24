package scan

import (
	"bytes"
	"cmp"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf16"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/ignore"
)

const (
	headSize = 8000 // a file with a zero byte this early is binary; Git decides the same way
	nameSize = 400  // longest file name shown
)

var errFolder = core.Bad("folder", "folder_not_readable", core.T(
	"We could not open this folder. Check its name and that you may read it.",
	"Bu klasörü açamadık. Adını ve okuma izninizin olduğunu kontrol edin."))

// skipDirs hold other people's code, Git's own data or files a build made.
var skipDirs = map[string]bool{
	".git": true, ".hg": true, ".svn": true,
	"node_modules": true, "bower_components": true, ".pnpm-store": true, ".yarn": true, "vendor": true, "pods": true,
	".venv": true, "venv": true, "__pycache__": true, ".tox": true, ".bundle": true, ".gradle": true, ".terraform": true,
	"dist": true, "build": true, "out": true, "target": true, "obj": true, "coverage": true,
	".next": true, ".nuxt": true, ".output": true, ".svelte-kit": true, ".turbo": true, ".cache": true, ".parcel-cache": true,
}

// scanner reads one folder.
type scanner struct {
	o     options
	root  *os.Root
	buf   []byte // one file at a time
	found *collection
	pkgs  *pkgSet

	seen, files int
	bytes       int64
	cut         bool
	ignoring    bool            // honour .gitignore
	tracked     map[string]bool // what Git has already, whatever .gitignore says
	rules       int             // lines of .gitignore files kept so far

	bigText, unreadable, loose, ignored int
	manyRules                           int      // .gitignore files with too many lines
	broken                              []string // lock files we could not read to the end
}

func openScanner(dir string, o options) (*scanner, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, errFolder.With(err)
	}
	s := &scanner{o: o, root: root, found: newCollection(), pkgs: newPkgSet(o.lim.packages)}
	if !o.committed {
		s.tracked, err = s.readTracked()
		s.ignoring = err == nil // without the list we cannot tell what is committed, so everything is looked at
	}
	return s, nil
}

type folder struct {
	path  string
	rules ignore.Rules // from the .gitignore files above it
	out   bool         // .gitignore leaves it out, but Git has some of its files
}

// walk goes through the folders level by level, so the files that matter most are read before a limit is reached.
func (s *scanner) walk(ctx context.Context) error {
	queue := []folder{{path: "."}}
	for dirs := 0; len(queue) > 0; dirs++ {
		if dirs == s.o.lim.dirs {
			s.cut = true
			return nil
		}
		at := queue[0]
		queue = queue[1:]
		entries, err := s.list(at.path)
		if err != nil && at.path == "." {
			return errFolder.With(err)
		}
		if s.ignoring && slices.ContainsFunc(entries, func(e fs.DirEntry) bool { return e.Name() == ".gitignore" }) {
			at.rules = s.readIgnore(at)
		}
		for _, e := range entries {
			if err := ctx.Err(); err != nil {
				return err
			}
			name := path.Join(at.path, e.Name())
			out := s.ignoring && (at.out || at.rules.Match(name, e.IsDir()))
			if out && !s.tracked[name] {
				s.ignored++
				continue
			}
			switch {
			case e.IsDir():
				if !skipDirs[strings.ToLower(e.Name())] {
					queue = append(queue, folder{name, at.rules, out})
				}
			case e.Type().IsRegular(): // links, sockets and devices are never opened
				if s.seen == s.o.lim.files || s.bytes >= s.o.lim.total {
					s.cut = true
					return nil
				}
				s.seen++
				s.file(name)
			}
		}
	}
	return nil
}

func (s *scanner) list(dir string) ([]fs.DirEntry, error) {
	f, err := s.root.Open(filepath.FromSlash(dir))
	if err != nil {
		s.unreadable++
		return nil, err
	}
	defer f.Close()
	entries, err := f.ReadDir(s.o.lim.entries + 1)
	if err != nil && !errors.Is(err, io.EOF) {
		s.unreadable++
		return entries, err
	}
	if len(entries) > s.o.lim.entries {
		s.cut = true
		entries = entries[:s.o.lim.entries]
	}
	slices.SortFunc(entries, func(a, b fs.DirEntry) int { return cmp.Compare(a.Name(), b.Name()) })
	return entries, nil
}

// file reads one file and looks for everything we know in it.
func (s *scanner) file(name string) {
	f, err := s.root.Open(filepath.FromSlash(name))
	if err != nil {
		s.unreadable++
		return
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		s.unreadable++
		return
	}
	if !st.Mode().IsRegular() {
		return // exchanged a moment ago
	}
	shown := clean(path.Join(s.o.prefix, name), nameSize)
	lock := lockFormatOf(name)
	if lock != nil && st.Size() > s.o.lim.file {
		if st.Size() > s.o.lim.lock || s.bytes+st.Size() > s.o.lim.total {
			s.cut = true
			s.broken = append(s.broken, shown)
			return
		}
		s.files++
		in := &counter{r: io.LimitReader(f, s.o.lim.lock)}
		s.packages(lock, shown, in)
		s.bytes += in.n
		return
	}
	text, err := s.read(f, st.Size())
	if err != nil {
		s.unreadable++
		return
	}
	if text == nil {
		return
	}
	s.files++
	taken := s.secrets(shown, text)
	if isEnvFile(name) {
		s.envFile(shown, text)
	}
	if lock != nil {
		s.packages(lock, shown, bytes.NewReader(text))
	}
	if isDockerfile(name) {
		s.dockerfile(shown, text, taken)
	}
}

// read returns the text of a small file, or nil when it is binary or too large.
// The text is only valid until the next call.
func (s *scanner) read(f io.Reader, size int64) ([]byte, error) {
	if s.buf == nil {
		s.buf = make([]byte, s.o.lim.file+1)
	}
	n, err := io.ReadFull(f, s.buf[:min(headSize, len(s.buf))])
	s.bytes += int64(n)
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
		return nil, err
	}
	wide := n >= 2 && (s.buf[0] == 0xff && s.buf[1] == 0xfe || s.buf[0] == 0xfe && s.buf[1] == 0xff)
	if !wide && bytes.IndexByte(s.buf[:n], 0) >= 0 {
		return nil, nil
	}
	if size > s.o.lim.file {
		s.bigText++
		return nil, nil
	}
	if err == nil {
		more, err := io.ReadFull(f, s.buf[n:])
		s.bytes += int64(more)
		n += more
		if err == nil { // it grew past the limit while we were reading
			s.bigText++
			return nil, nil
		}
		if !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
			return nil, err
		}
	}
	if wide {
		return fromUTF16(s.buf[:n]), nil
	}
	return bytes.TrimPrefix(s.buf[:n], []byte("\xef\xbb\xbf")), nil
}

// fromUTF16 converts what "command > file" writes in Windows PowerShell.
func fromUTF16(b []byte) []byte {
	var order binary.ByteOrder = binary.LittleEndian
	if b[0] == 0xfe {
		order = binary.BigEndian
	}
	units := make([]uint16, 0, len(b)/2)
	for i := 2; i+1 < len(b); i += 2 {
		units = append(units, order.Uint16(b[i:]))
	}
	return []byte(string(utf16.Decode(units)))
}

// counter counts the bytes that pass through it.
type counter struct {
	r io.Reader
	n int64
}

func (c *counter) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	return n, err
}

// notes says what was left out.
func (s *scanner) notes() []core.Text {
	out := []core.Text{}
	if s.cut {
		out = append(out, core.T(
			"This project is larger than what we scan at once, so a part of it was not looked at. Something may be left that is not listed here.",
			"Bu proje tek seferde taradığımızdan büyük, bu yüzden bir bölümüne bakılmadı. Burada listelenmeyen bir şey kalmış olabilir."))
	}
	if s.pkgs.full {
		out = append(out, core.Tf(
			"This project uses more than %d packages. Only the first ones were looked at.",
			"Bu proje %d paketten fazlasını kullanıyor. Yalnızca ilklerine bakıldı.", s.pkgs.max))
	}
	if n := len(s.broken); n > 0 {
		files := strings.Join(s.broken[:min(n, 3)], ", ")
		if n > 3 {
			files += ", …"
		}
		out = append(out, core.Tf(
			"We could not read the package list completely in: %s. Packages from there may be missing.",
			"Şu dosyalardaki paket listesini tam okuyamadık: %s. Oradaki paketler eksik olabilir.", files))
	}
	add := func(n int, one core.Text, many func(n int) core.Text) {
		if n == 1 {
			out = append(out, one)
		} else if n > 1 {
			out = append(out, many(n))
		}
	}
	add(s.loose, core.T(
		"One package in a requirements file has no exact version (name==1.2.3), so it cannot be compared with known problems.",
		"Bir requirements dosyasındaki bir paketin kesin sürümü yazılmamış (ad==1.2.3), bu yüzden bilinen sorunlarla karşılaştırılamıyor."), func(n int) core.Text {
		return core.Tf(
			"%d packages in requirements files have no exact version (name==1.2.3), so they cannot be compared with known problems.",
			"requirements dosyalarındaki %d paketin kesin sürümü yazılmamış (ad==1.2.3), bu yüzden bilinen sorunlarla karşılaştırılamıyor.", n)
	})
	add(s.bigText, core.T("One very large text file was skipped.", "Çok büyük bir metin dosyası atlandı."),
		func(n int) core.Text {
			return core.Tf("%d very large text files were skipped.", "Çok büyük %d metin dosyası atlandı.", n)
		})
	add(s.unreadable, core.T("One file or folder could not be read.", "Bir dosya ya da klasör okunamadı."),
		func(n int) core.Text {
			return core.Tf("%d files or folders could not be read.", "%d dosya ya da klasör okunamadı.", n)
		})
	add(s.manyRules, core.T(
		"One .gitignore file has very many lines, so we did not follow it and looked at everything in its folder.",
		"Bir .gitignore dosyasında çok fazla satır var; bu yüzden ona uymadık ve klasöründeki her şeye baktık."), func(n int) core.Text {
		return core.Tf(
			"%d .gitignore files have very many lines, so we did not follow them and looked at everything in their folders.",
			"%d .gitignore dosyasında çok fazla satır var; bu yüzden onlara uymadık ve klasörlerindeki her şeye baktık.", n)
	})
	add(s.ignored, core.T(
		"One file or folder that .gitignore keeps out of Git was not looked at.",
		".gitignore'un Git'e girmesini engellediği bir dosya ya da klasöre bakılmadı."), func(n int) core.Text {
		return core.Tf(
			"%d files or folders that .gitignore keeps out of Git were not looked at.",
			".gitignore'un Git'e girmesini engellediği %d dosya ya da klasöre bakılmadı.", n)
	})
	return out
}
