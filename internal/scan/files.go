package scan

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/boracomet/gocker/internal/core"
)

const maxFiles = 200_000 // that Files lists; the panel accepts no more

var errManyFiles = core.Bad("folder", "too_many_files", core.Tf(
	"There are more than %d files in this folder. Name the folder of one project.",
	"Bu klasörde %d dosyadan fazlası var. Tek bir projenin klasörünü yazın.", maxFiles))

// Files lists what belongs to the project in dir, as Git sees it: files and links, but nothing .gitignore names, unless
// Git has it in spite of that. The rules of the repository around dir count too. leave names what is left out besides.
func Files(ctx context.Context, dir string, leave func(base string) bool) ([]string, error) {
	top, at := repository(dir)
	root, err := os.OpenRoot(top)
	if err != nil {
		return nil, errFolder.With(err)
	}
	defer root.Close()
	s := &scanner{root: root, ignoring: true}
	// Without Git's list only .gitignore decides, as it does for files Git has not seen yet.
	s.tracked, _ = s.readTracked()

	// The rules on the way down. A folder that is ignored itself was named on purpose, so nothing above it counts.
	start := folder{path: "."}
	for _, name := range strings.Split(at, "/") {
		if at == "." {
			break
		}
		start.rules = s.readIgnore(start)
		start.path = path.Join(start.path, name)
		if start.rules.Match(start.path, true) && !s.tracked[start.path] {
			start.rules = nil
		}
	}

	var out []string
	queue := []folder{start}
	for len(queue) > 0 {
		in := queue[0]
		queue = queue[1:]
		entries, err := fs.ReadDir(root.FS(), in.path)
		if err != nil {
			if in.path == start.path {
				return nil, errFolder.With(err)
			}
			return nil, notReadable(in.path, err)
		}
		if slices.ContainsFunc(entries, func(e fs.DirEntry) bool { return e.Name() == ".gitignore" }) {
			in.rules = s.readIgnore(in)
		}
		for _, e := range entries {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			name := path.Join(in.path, e.Name())
			ignored := in.out || in.rules.Match(name, e.IsDir())
			if leave(e.Name()) || (ignored && !s.tracked[name]) {
				continue
			}
			switch {
			case e.IsDir():
				queue = append(queue, folder{name, in.rules, ignored})
			case e.Type().IsRegular() || e.Type()&fs.ModeSymlink != 0: // sockets and devices are no code
				if len(out) == maxFiles {
					return nil, errManyFiles
				}
				out = append(out, strings.TrimPrefix(name, start.path+"/"))
			}
		}
	}
	slices.Sort(out)
	return out, nil
}

func notReadable(name string, err error) error {
	return core.Bad("folder", "folder_not_readable", core.Tf(
		"We may not read %s. Nothing was sent.", "%s okunamıyor. Hiçbir şey gönderilmedi.", clean(name, nameSize))).With(err)
}

// repository finds the Git repository around dir and where dir lies in it. Without one it is dir itself.
func repository(dir string) (top, at string) {
	abs, err := filepath.Abs(dir)
	if err == nil {
		abs, err = filepath.EvalSymlinks(abs)
	}
	if err != nil {
		return dir, "."
	}
	for up := abs; ; up = filepath.Dir(up) {
		if _, err := os.Lstat(filepath.Join(up, ".git")); err == nil {
			if rel, err := filepath.Rel(up, abs); err == nil {
				return up, filepath.ToSlash(rel)
			}
		} else if !errors.Is(err, fs.ErrNotExist) || filepath.Dir(up) == up {
			return abs, "."
		}
	}
}
