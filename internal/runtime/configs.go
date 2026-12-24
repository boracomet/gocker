package runtime

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/boracomet/gocker/internal/core"
)

// Files that people wrote in the panel are put into a version before it starts.

func errFolderInWay(name string) *core.Error {
	return core.Conflict("folder_in_way", core.Tf(
		"The app already has a folder at %s, so the file from the settings cannot go there. Write the name of the file too.",
		"Uygulamada %s adında bir klasör zaten var, bu yüzden ayarlardaki dosya oraya konamıyor. Dosyanın adını da yazın.", name))
}

// goodConfig is the last look at a path before something is written there; the panel explains mistakes earlier.
func goodConfig(name string) bool {
	return name != "" && name == path.Clean(name) && name != "/" && name != "." && !strings.ContainsAny(name, "\\:\x00") &&
		name != ".." && !strings.HasPrefix(name, "../")
}

// configMode lets everybody inside the container read a file, because nobody knows as whom the app runs there. What
// begins like a script can be run.
func configMode(f core.ConfigFile, private bool) fs.FileMode {
	mode := fs.FileMode(0o644)
	if strings.HasPrefix(f.Content, "#!") {
		mode = 0o755
	}
	if private {
		mode &= 0o700
	}
	return mode
}

// putConfigs writes the files into a container that has not started yet. home is the folder the image runs in.
func (e *engine) putConfigs(ctx context.Context, id, home string, files []core.ConfigFile) error {
	for _, f := range files { // one by one, so that a mistake can be named
		name := f.Path
		if !path.IsAbs(name) {
			name = path.Join("/", home, name)
		}
		var b bytes.Buffer
		tw := tar.NewWriter(&b)
		head := &tar.Header{Typeflag: tar.TypeReg, Name: strings.TrimPrefix(name, "/"), Mode: int64(configMode(f, false)), Size: int64(len(f.Content)), ModTime: time.Now()}
		if err := tw.WriteHeader(head); err != nil {
			return err
		}
		if _, err := tw.Write([]byte(f.Content)); err != nil {
			return err
		}
		if err := tw.Close(); err != nil {
			return err
		}
		q := url.Values{"path": {"/"}, "noOverwriteDirNonDir": {"1"}}
		res, err := e.do(ctx, http.MethodPut, "/containers/"+id+"/archive", q, &b, "application/x-tar")
		var a *apiError
		if errors.As(err, &a) && strings.Contains(strings.ToLower(a.Message), "directory") {
			return errFolderInWay(name).With(err)
		}
		if err != nil {
			return err
		}
		if err := res.Body.Close(); err != nil {
			return err
		}
	}
	return nil
}

// putConfigs writes the files into the folder home of a release. Copies of the app that are running may be reading them,
// so a file only changes when its content does, and then in one step. Links in the code do not lead out of the folder.
func putConfigs(dir, home string, files []core.ConfigFile) error {
	if len(files) == 0 {
		return nil
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	for _, f := range files {
		name := filepath.FromSlash(path.Join(home, f.Path))
		mode := configMode(f, true)
		if i, err := root.Lstat(name); err == nil {
			if i.IsDir() {
				return errFolderInWay(f.Path)
			}
			if now, err := root.ReadFile(name); err == nil && i.Mode() == mode && string(now) == f.Content {
				continue
			}
		}
		if err := root.MkdirAll(filepath.Dir(name), 0o755); err != nil {
			return err
		}
		tmp := name + ".gocker-" + core.NewSecret(5)
		if err := errors.Join(root.WriteFile(tmp, []byte(f.Content), mode), root.Chmod(tmp, mode)); err != nil {
			_ = root.Remove(tmp)
			return err
		}
		if err := root.Rename(tmp, name); err != nil {
			_ = root.Remove(tmp)
			return err
		}
	}
	return nil
}
