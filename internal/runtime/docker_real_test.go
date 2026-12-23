package runtime

import (
	"bytes"
	"io"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/boracomet/gocker/internal/core"
)

// TestRealDocker runs one app through its whole life on a real engine. It runs in CI only:
//
//	GOCKER_DOCKER_TEST=1 go test -run TestRealDocker ./internal/runtime/
func TestRealDocker(t *testing.T) {
	if os.Getenv("GOCKER_DOCKER_TEST") != "1" {
		t.Skip("set GOCKER_DOCKER_TEST=1 to use the real engine of this machine")
	}
	d := NewDocker(DockerOptions{Dir: t.TempDir()})
	if s := d.Status(bg); !s.Available {
		t.Fatalf("no engine: %+v", s)
	}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	id := core.NewID("app")
	app := core.App{ID: id, Slug: "gocker-test-" + strings.ToLower(id[4:12]), Port: 8090, MemoryMB: 64, CPUMilli: 500,
		// The image does not run as root, so this also proves that new storage can be written to.
		RunCmd: "echo hello > /srv/data/greeting && exec nginx -g 'daemon off;'"}
	e, panel, err := d.connect(bg)
	must(err)
	artifact := ""
	t.Cleanup(func() {
		all, _ := d.List(bg)
		for _, in := range all {
			_ = d.Remove(bg, in.ID)
		}
		_ = d.RemoveVolume(bg, id, "data")
		_ = d.RemoveData(bg, id)
		_ = d.RemoveArtifact(bg, artifact)
		_ = e.call(bg, "DELETE", "/networks/"+networkFor(panel), nil, nil, nil)
	})

	src := writeFiles(t, t.TempDir(), map[string]string{"index.html": "<h1>it works</h1>", ".env": "SECRET=1"})
	var log bytes.Buffer
	artifact, err = d.Build(bg, core.BuildRequest{App: core.App{ID: id, Slug: app.Slug, Port: app.Port}, DeploymentID: "dep_1", Number: 1, Dir: src}, &log)
	if err != nil {
		t.Fatalf("%v\n%s", err, log.String())
	}
	in, err := d.Start(bg, core.InstanceSpec{App: app, DeploymentID: "dep_1", Artifact: artifact, Volumes: []core.Volume{{Name: "data", Path: "/srv/data"}}})
	must(err)
	answers := func(addr string) {
		t.Helper()
		eventually(t, "the page answers", func() bool { _, body := get(t, "http://"+addr); return strings.Contains(body, "it works") })
	}
	answers(in.Addr)
	if code, _ := get(t, "http://"+in.Addr+"/.env"); code != 404 {
		t.Errorf("a hidden file answered with %d", code)
	}

	logs, err := d.Logs(bg, in.ID, core.LogOptions{Tail: 20})
	must(err)
	text, err := io.ReadAll(logs)
	must(err)
	logs.Close()
	if !strings.Contains(string(text), "GET / HTTP") {
		t.Errorf("log: %s", text)
	}
	list, more, err := d.Files(bg, in.ID, "/srv/data")
	must(err)
	if len(list) != 1 || more || list[0].Name != "greeting" || list[0].Kind != core.FileFile || list[0].Size != 6 {
		t.Errorf("files %+v", list)
	}
	f, r, err := d.ReadFile(bg, in.ID, "/srv/data/greeting")
	must(err)
	if text, err := io.ReadAll(r); err != nil || string(text) != "hello\n" || f.Size != 6 {
		t.Errorf("file %q %+v %v", text, f, err)
	}
	r.Close()
	_, _, err = d.Files(bg, in.ID, "/none")
	wantCode(t, err, "not_a_folder")
	_, _, err = d.ReadFile(bg, in.ID, "/none")
	wantCode(t, err, "no_file")
	st, err := d.Stats(bg, in.ID)
	must(err)
	if st.MemoryBytes == 0 || st.MemoryBytes > 64<<20 || st.MemoryLimit != 64<<20 || st.CPUPercent < 0 || st.CPUPercent > 200 {
		t.Errorf("stats %+v", st)
	}

	content := func() []string {
		t.Helper()
		r, err := d.ReadVolume(bg, id, "data")
		must(err)
		defer r.Close()
		return listTar(t, r)
	}
	if got := content(); !slices.Equal(got, []string{"./", "greeting=hello\n"}) {
		t.Errorf("storage holds %q", got)
	}
	must(d.Stop(bg, in.ID, 5*time.Second))
	must(d.WriteVolume(bg, id, "data", bytes.NewReader(makeTar(t, entry{name: "sub/a", body: "1"}, entry{name: ".hidden", body: "2"}))))
	if got := content(); !slices.Contains(got, "sub/a=1") || !slices.Contains(got, ".hidden=2") || slices.Contains(got, "greeting=hello\n") || len(got) > 4 {
		t.Errorf("after restoring, storage holds %q", got)
	}
	wantCode(t, d.WriteVolume(bg, id, "data", strings.NewReader(strings.Repeat("no archive ", 100))), "bad_archive")
	if got := content(); !slices.Contains(got, "sub/a=1") || len(got) > 4 {
		t.Errorf("a broken archive changed the storage: %q", got)
	}

	must(d.Remove(bg, in.ID))
	app.RunCmd = "" // the image's own command
	in, err = d.Start(bg, core.InstanceSpec{App: app, DeploymentID: "dep_2", Artifact: artifact, Volumes: []core.Volume{{Name: "data", Path: "/srv/data"}}})
	must(err)
	answers(in.Addr)
	must(d.Stop(bg, in.ID, 5*time.Second))
	in, err = d.StartExisting(bg, in.ID)
	must(err)
	answers(in.Addr)
	wantCode(t, d.RemoveVolume(bg, id, "data"), "volume_in_use")
	must(d.Remove(bg, in.ID))
	if all, err := d.List(bg); err != nil || len(all) != 0 {
		t.Errorf("still there: %+v %v", all, err)
	}
	must(d.RemoveVolume(bg, id, "data"))
	must(d.RemoveArtifact(bg, artifact))
	if _, err := e.image(bg, artifact); !hasStatus(err, 404) {
		t.Errorf("the image is still there: %v", err)
	}

	pinned, err := d.Pull(bg, "busybox:1.37", io.Discard)
	must(err)
	if !strings.Contains(pinned, "@sha256:") {
		t.Errorf("not pinned: %s", pinned)
	}
}
