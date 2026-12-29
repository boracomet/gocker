package build

import (
	"errors"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/boracomet/gocker/internal/core"
)

const (
	maxFile    = 512 << 10 // manifests and entry files are small; anything larger is not read
	maxEntries = 2000      // directory entries looked at in one folder
	maxFolders = 2000      // folders looked at when a whole project is searched
)

// SourceDir returns the folder rootDir inside dir. It refuses anything that would leave dir,
// also through symbolic links.
func SourceDir(dir, rootDir string) (string, error) {
	bad := core.Bad("rootDir", "bad_root_dir", core.T(
		"The folder inside the repository is not valid. Use a path like apps/web.",
		"Depo içindeki klasör geçerli değil. apps/web gibi bir yol yazın."))
	base, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return "", err
	}
	rel := strings.Trim(strings.ReplaceAll(rootDir, "\\", "/"), "/")
	if rel == "" || rel == "." {
		return base, nil
	}
	rel = filepath.FromSlash(path.Clean(rel))
	if !filepath.IsLocal(rel) || strings.ContainsRune(rel, 0) {
		return "", bad
	}
	full, err := filepath.EvalSymlinks(filepath.Join(base, rel))
	if errors.Is(err, fs.ErrNotExist) {
		return "", core.Bad("rootDir", "root_dir_missing", core.Tf(
			"The repository has no folder named %s. Check the folder in the app's settings.",
			"Depoda %s adlı bir klasör yok. Uygulamanın ayarlarındaki klasörü kontrol edin.", filepath.ToSlash(rel)))
	}
	if err != nil {
		return "", bad.With(err)
	}
	if back, err := filepath.Rel(base, full); err != nil || !filepath.IsLocal(back) {
		return "", bad
	}
	if st, err := os.Stat(full); err != nil || !st.IsDir() {
		return "", bad
	}
	return full, nil
}

// source reads a project without ever leaving its folder: os.Root refuses links that point outside.
type source struct {
	root      *os.Root
	workspace *workspaceSearch
	// top holds the exact file names at the top. A disk that ignores case would also find "Dockerfile" when
	// the file is called "dockerfile", but the Linux container that builds the project would not.
	top []string

	// Only for a member of a workspace: the workspace around it, and the way from there to this folder.
	above *source
	sub   string
}

func newSource(root *os.Root) source {
	s := source{root: root}
	s.top, _ = s.list(".")
	return s
}

func (s source) stat(name string) fs.FileInfo {
	st, err := s.root.Stat(filepath.FromSlash(name))
	if err != nil {
		return nil
	}
	return st
}

func (s source) isFile(name string) bool {
	if !strings.Contains(name, "/") {
		return slices.Contains(s.top, name)
	}
	st := s.stat(name)
	return st != nil && st.Mode().IsRegular()
}

func (s source) isDir(name string) bool { st := s.stat(name); return st != nil && st.IsDir() }

// first returns the first of names that is a file, or "".
func (s source) first(names ...string) string {
	for _, n := range names {
		if s.isFile(n) {
			return n
		}
	}
	return ""
}

// existing returns those of names that are files.
func (s source) existing(names ...string) []string {
	return slices.DeleteFunc(slices.Clone(names), func(n string) bool { return !s.isFile(n) })
}

// read returns a file's text, or "" when it is missing, not a regular file or too large.
func (s source) read(name string) string {
	if st := s.stat(name); st == nil || st.Size() > maxFile {
		return ""
	}
	return s.head(name)
}

// head returns the beginning of a file of any size, or "" when it cannot be read.
func (s source) head(name string) string {
	if st := s.stat(name); st == nil || !st.Mode().IsRegular() {
		return ""
	}
	f, err := s.root.Open(filepath.FromSlash(name))
	if err != nil {
		return ""
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, maxFile))
	if err != nil {
		return ""
	}
	return string(b)
}

// list returns the names of the files and folders directly inside dir, sorted.
func (s source) list(dir string) (files, dirs []string) {
	f, err := s.root.Open(filepath.FromSlash(dir))
	if err != nil {
		return nil, nil
	}
	defer f.Close()
	entries, _ := f.ReadDir(maxEntries) // what could be read is enough
	for _, e := range entries {
		mode := e.Type()
		if mode&fs.ModeSymlink != 0 { // counts when it stays inside the project
			st := s.stat(path.Join(filepath.ToSlash(dir), e.Name()))
			if st == nil {
				continue
			}
			mode = st.Mode().Type()
		}
		switch {
		case mode.IsRegular():
			files = append(files, e.Name())
		case mode.IsDir() && !strings.HasPrefix(e.Name(), "."):
			dirs = append(dirs, e.Name())
		}
	}
	slices.Sort(files)
	slices.Sort(dirs)
	return files, dirs
}

// withSuffix returns the files directly inside dir that end in suffix.
func (s source) withSuffix(dir, suffix string) []string {
	files, _ := s.list(dir)
	var out []string
	for _, f := range files {
		if strings.HasSuffix(f, suffix) {
			out = append(out, path.Join(dir, f))
		}
	}
	return out
}

// ReadDockerfile returns the Dockerfile at name inside dir ("" means "Dockerfile").
func ReadDockerfile(dir, name string) (string, error) {
	if name == "" {
		name = "Dockerfile"
	}
	missing := core.Bad("dockerfile", "dockerfile_missing", core.T(
		"We could not find the Dockerfile. Check its path in the app's settings.",
		"Dockerfile bulunamadı. Uygulamanın ayarlarındaki yolunu kontrol edin."))
	root, err := os.OpenRoot(dir)
	if err != nil {
		return "", err
	}
	defer root.Close()
	name = path.Clean(strings.TrimPrefix(strings.ReplaceAll(name, "\\", "/"), "/"))
	if text := newSource(root).read(name); strings.TrimSpace(text) != "" {
		return text, nil
	}
	return "", missing
}
