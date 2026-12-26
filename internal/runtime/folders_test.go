package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/shirou/gopsutil/v4/disk"

	"github.com/boracomet/gocker/internal/core"
)

func codeOf(err error) string {
	var e *core.Error
	if errors.As(err, &e) {
		return e.Code
	}
	return ""
}

func TestFolderOfTheMachine(t *testing.T) {
	f := newFakeEngine(t)
	d := f.driver(t.TempDir())
	f.images[appImage] = ownImage(panelOf(t, d), "app_1")
	there := core.SeenFolder{Real: "/mnt/nas/photos", Disk: "/mnt/nas", Host: "one"}
	now, missing := there, false
	d.opts.Look = func(context.Context, string) (core.SeenFolder, error) {
		if missing {
			return core.SeenFolder{}, fs.ErrNotExist
		}
		return now, nil
	}
	s := dockerSpec()
	s.Folders = []core.HostFolder{{Folder: "/photos", Path: "/pictures", ReadOnly: true, SeenFolder: there}}
	in, err := d.Start(bg, s)
	if err != nil {
		t.Fatal(err)
	}
	r := f.containers[in.ID].req
	m := r.HostConfig.Mounts[len(r.HostConfig.Mounts)-1]
	if m.Type != "bind" || m.Source != "/mnt/nas/photos" || m.Target != "/pictures" || !m.ReadOnly || m.VolumeOptions != nil || m.BindOptions.Propagation != "rprivate" {
		t.Errorf("mount %+v", m)
	}
	if r.HostConfig.RestartPolicy != nil {
		t.Error("the engine would start it without looking")
	}
	for name, c := range map[string]struct {
		change func()
		code   string
	}{
		"not connected":    {func() { now.Disk = "/" }, "folder_changed"},
		"another computer": {func() { now.Host = "two" }, "folder_changed"},
		"another link":     {func() { now.Real = "/mnt/nas/other" }, "folder_changed"},
		"link to a secret": {func() { now.Real = "/etc" }, "folder_closed"},
		"gone":             {func() { missing = true }, "folder_missing"},
	} {
		now, missing = there, false
		c.change()
		f.forget()
		if _, err := d.Start(bg, s); codeOf(err) != c.code {
			t.Errorf("%s: %v", name, err)
		}
		if _, err := d.StartExisting(bg, in.ID); codeOf(err) != c.code {
			t.Errorf("%s, a container that exists: %v", name, err)
		}
		if f.did("POST /containers") {
			t.Errorf("%s: %v", name, f.calls)
		}
	}
	now, missing = there, false
	if _, err := d.StartExisting(bg, in.ID); err != nil {
		t.Error(err)
	}
	now.Host = "" // nobody can tell
	if _, err := d.StartExisting(bg, in.ID); err != nil {
		t.Error(err)
	}
	now.Disk = "" // the storage may be away
	if _, err := d.StartExisting(bg, in.ID); codeOf(err) != "folder_silent" {
		t.Error(err)
	}
	s.App.ServerID = "srv_2"
	if _, err := d.Start(bg, s); err == nil {
		t.Error("a folder of another machine")
	}
}

func TestClosedFoldersOfTheEngine(t *testing.T) {
	f, dir := newFakeEngine(t), t.TempDir()
	d := f.driver(dir)
	if _, err := d.LookFolder(bg, "/mnt/nas"); codeOf(err) != "folder_not_visible" {
		t.Errorf("an engine elsewhere: %v", err)
	}
	for _, p := range []string{dir, filepath.Join(dir, "keys"), filepath.Dir(dir), "/var/lib/docker", "/var/run/docker.sock", "/"} {
		if _, err := d.LookFolder(bg, p); codeOf(err) != "folder_closed" {
			t.Errorf("%s: %v", p, err)
		}
	}
}

func TestLookHere(t *testing.T) {
	dir := t.TempDir()
	real, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "file"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	seen, err := lookHere(bg, dir)
	if err != nil || seen.Real != real || seen.Disk == "" {
		t.Errorf("%+v %v", seen, err)
	}
	for _, p := range []string{"nothing", "file"} {
		if _, err := lookHere(bg, filepath.Join(dir, p)); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("%s: %v", p, err)
		}
	}
	hanging.Store(dir, true)
	defer hanging.Delete(dir)
	if _, err := lookHere(bg, dir); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("asked again while the first question waits: %v", err)
	}
}

func TestDiskOf(t *testing.T) {
	parts := []disk.PartitionStat{{Mountpoint: "/", Fstype: "ext4"}, {Mountpoint: "/mnt/nas", Fstype: "autofs"}, {Mountpoint: "/mnt/nas", Fstype: "nfs4"}, {Mountpoint: "/mnt/late", Fstype: "autofs"}}
	for p, want := range map[string]string{"/mnt/nas/photos": "/mnt/nas", "/mnt/nas": "/mnt/nas", "/mnt/nasty": "/", "/srv": "/"} {
		if at, err := diskOf(p, parts); at != want || err != nil {
			t.Errorf("%s: %q %v", p, at, err)
		}
	}
	if _, err := diskOf("/mnt/late/x", parts); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("a storage that did not come: %v", err)
	}
}

func TestFoldersStayOutOfTheAPI(t *testing.T) {
	b, _ := json.Marshal(core.HostFolder{Folder: "/a", Path: "/b", SeenFolder: core.SeenFolder{Real: "/c", Host: "x"}})
	if string(b) != `{"folder":"/a","path":"/b","readOnly":false}` {
		t.Error(string(b))
	}
}
