package runtime

import (
	"io"
	"os"
	"strings"
	"testing"

	"github.com/boracomet/gocker/internal/core"
)

// TestRealUpload adds files to a running container on a real engine, with the small programs of busybox.
func TestRealUpload(t *testing.T) {
	if os.Getenv("GOCKER_DOCKER_TEST") != "1" {
		t.Skip("set GOCKER_DOCKER_TEST=1 to use the real engine of this machine")
	}
	d := NewDocker(DockerOptions{Dir: t.TempDir()})
	image, err := d.Pull(bg, "busybox:1.36", io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	app := core.App{ID: core.NewID("app"), Slug: "gocker-test-upload", RunCmd: "sleep 600"}
	in, err := d.Start(bg, core.InstanceSpec{App: app, DeploymentID: "dep_1", Artifact: image, Volumes: []core.Volume{{Name: "data", Path: "/data"}}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Remove(bg, in.ID); _ = d.RemoveData(bg, app.ID) })
	const name = "ş 'odd' $(x).bin"
	size := int64(20 << 20)
	kept, err := d.PutFile(bg, in.ID, "/data", name, size, false, io.LimitReader(zeros{}, size))
	if err != nil || !kept {
		t.Fatalf("%v %v", kept, err)
	}
	if _, err := d.PutFile(bg, in.ID, "/data", name, 3, true, strings.NewReader("ab")); codeOf(err) != "upload_broken" {
		t.Errorf("a broken upload: %v", err)
	}
	if _, err := d.PutFile(bg, in.ID, "/data", name, 3, false, strings.NewReader("abc")); codeOf(err) != "exists" {
		t.Errorf("replaced without a question: %v", err)
	}
	if list, _, err := d.Files(bg, in.ID, "/data"); err != nil || len(list) != 1 || list[0].Name != name || list[0].Size != size {
		t.Errorf("%+v %v", list, err)
	}
	if kept, err := d.MakeFolder(bg, in.ID, "/srv-new", "x"); codeOf(err) != "not_a_folder" || kept {
		t.Errorf("%v %v", kept, err)
	}
	if err := d.DeleteFile(bg, in.ID, "/data"); codeOf(err) != "storage_folder" {
		t.Errorf("the storage itself: %v", err)
	}
	if err := d.DeleteFile(bg, in.ID, "/data/"+name); err != nil {
		t.Error(err)
	}
}

type zeros struct{}

func (zeros) Read(p []byte) (int, error) { clear(p); return len(p), nil }
