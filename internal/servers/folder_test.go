package servers

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestLookFolder(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("servers have Linux, and the paths of this machine look different")
	}
	w, d := newWorld(t), newSSHD(t)
	v := w.join(d)
	dir := filepath.Join(t.TempDir(), "it's a $(photo) folder")
	must(t, os.Mkdir(dir, 0o700))
	link := filepath.Join(t.TempDir(), "link")
	must(t, os.Symlink(dir, link))
	real, err := filepath.EvalSymlinks(dir)
	must(t, err)
	seen, err := v.link.lookFolder(t.Context(), link)
	if err != nil || seen.Real != real || seen.Disk == "" || seen.Disk[0] != '/' {
		t.Errorf("%+v %v", seen, err)
	}
	if _, err := v.link.lookFolder(t.Context(), dir+"/nothing/here"); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("%v", err)
	}
}
