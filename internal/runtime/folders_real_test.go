package runtime

import (
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/boracomet/gocker/internal/core"
)

// TestRealFolder gives an app a folder of the machine on a real engine. It runs in CI only, like TestRealDocker.
func TestRealFolder(t *testing.T) {
	if os.Getenv("GOCKER_DOCKER_TEST") != "1" {
		t.Skip("set GOCKER_DOCKER_TEST=1 to use the real engine of this machine")
	}
	d, dir := NewDocker(DockerOptions{Dir: t.TempDir()}), filepath.Join(t.TempDir(), "photos")
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(os.MkdirAll(dir, 0o777))
	must(os.WriteFile(filepath.Join(dir, "one.txt"), []byte("photo"), 0o644))
	image, err := d.Pull(bg, "busybox:1.36", io.Discard)
	must(err)
	seen, err := d.LookFolder(bg, dir)
	must(err)
	app := core.App{ID: core.NewID("app"), Slug: "gocker-test-folder", RunCmd: "cat /photos/one.txt && ! touch /photos/two.txt && sleep 600"}
	in, err := d.Start(bg, core.InstanceSpec{App: app, DeploymentID: "dep_1", Artifact: image, Folders: []core.HostFolder{{Folder: dir, Path: "/photos", ReadOnly: true, SeenFolder: seen}}})
	must(err)
	t.Cleanup(func() { _ = d.Remove(bg, in.ID) })
	if _, err := os.Stat(filepath.Join(dir, "two.txt")); err == nil {
		t.Error("the app wrote to a folder that it may only read")
	}
	must(d.Stop(bg, in.ID, 0))
	must(os.Rename(dir, dir+"-away"))
	if _, err := d.StartExisting(bg, in.ID); codeOf(err) != "folder_missing" {
		t.Errorf("without its folder: %v", err)
	}
	if _, err := os.Stat(dir); err == nil {
		t.Error("the engine made the folder")
	}
	must(os.Rename(dir+"-away", dir))
	_, err = d.StartExisting(bg, in.ID)
	must(err)
}
