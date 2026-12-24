package runtime

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	goruntime "runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/boracomet/gocker/internal/core"
)

func TestDockerPrepare(t *testing.T) {
	f := newFakeEngine(t)
	d := f.driver(t.TempDir())
	f.images[appImage] = ownImage(panelOf(t, d), "app_1")
	f.waitCode = 4
	var seen createRequest
	f.logs = func(w http.ResponseWriter, r *http.Request) {
		if q := r.URL.Query(); q.Get("follow") != "1" || q.Get("tail") != "all" {
			t.Errorf("asked for %v", q)
		}
		f.mu.Lock()
		for id, c := range f.containers {
			seen = c.req
			if !d.helping(id) {
				t.Error("a check in between would remove the container")
			}
		}
		f.mu.Unlock()
		line := "2 changes applied\n"
		head := make([]byte, 8)
		head[0] = 1
		binary.BigEndian.PutUint32(head[4:], uint32(len(line)))
		_, _ = w.Write(append(head, line...))
	}
	var out strings.Builder
	s := dockerSpec()
	code, err := d.Prepare(bg, s, "npm run migrate", &out)
	if err != nil || code != 4 || out.String() != "2 changes applied\n" {
		t.Fatalf("%d %v %q", code, err, out.String())
	}
	if !slices.Equal(seen.Entrypoint, []string{"sh", "-c"}) || !slices.Equal(seen.Cmd, []string{"npm run migrate"}) {
		t.Errorf("runs %q %q", seen.Entrypoint, seen.Cmd)
	}
	if h := seen.HostConfig; h.RestartPolicy != nil || h.PortBindings != nil || seen.NetworkingConfig != nil || !strings.HasPrefix(h.NetworkMode, "gocker") || len(h.Mounts) != len(s.Volumes) || h.Memory == 0 {
		t.Errorf("%+v", seen)
	}
	if seen.Labels[labelApp] != "" || seen.Labels[labelHelper] == "" { // or it would be taken for a version of the app
		t.Errorf("labels %v", seen.Labels)
	}
	if len(f.containers) != 0 || len(f.volumes) != len(s.Volumes) || len(d.helpers) != 0 {
		t.Errorf("left: %d containers, %d volumes, %d notes", len(f.containers), len(f.volumes), len(d.helpers))
	}

	// An image without a shell.
	f.startError = `exec: "sh": executable file not found in $PATH`
	if _, err := d.Prepare(bg, s, "npm run migrate", io.Discard); !errors.Is(err, errNoShell) || len(f.containers) != 0 {
		t.Errorf("%v, %d containers left", err, len(f.containers))
	}
}

func TestDockerPrepareCanceled(t *testing.T) {
	f := newFakeEngine(t)
	d := f.driver(t.TempDir())
	f.images[appImage] = ownImage(panelOf(t, d), "app_1")
	ctx, cancel := context.WithCancel(bg)
	f.logs = func(_ http.ResponseWriter, r *http.Request) { cancel(); <-r.Context().Done() }
	if _, err := d.Prepare(ctx, dockerSpec(), "sleep 1000", io.Discard); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if !f.did("POST /containers/") || len(f.containers) != 0 {
		t.Errorf("%d containers left", len(f.containers))
	}
	stop := slices.IndexFunc(f.calls, func(c string) bool { return strings.HasSuffix(c, "/stop") })
	gone := slices.IndexFunc(f.calls, func(c string) bool { return strings.HasPrefix(c, "DELETE /containers/") })
	if stop < 0 || gone < stop {
		t.Errorf("the command got no time to end: %v", f.calls)
	}
}

func TestProcessPrepare(t *testing.T) {
	if goruntime.GOOS == "windows" {
		t.Skip("the commands here are for a Unix shell")
	}
	p := newTestProcess(t, t.TempDir())
	src := t.TempDir()
	if err := os.WriteFile(filepath.Join(src, "changes.sql"), []byte("add a table\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	app := testApp("sleep 100")
	artifact, err := p.Build(bg, core.BuildRequest{App: app, DeploymentID: "dep_1", Number: 1, Dir: src}, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	s := core.InstanceSpec{App: app, DeploymentID: "dep_1", Artifact: artifact, Env: []core.EnvVar{{Key: "COLOR", Value: "blue"}}, Volumes: []core.Volume{{Name: "data", Path: "/data"}}}
	var out strings.Builder
	code, err := p.Prepare(bg, s, `cat changes.sql && echo $COLOR && cp changes.sql "$GOCKER_VOLUME_DATA/"`, &out)
	if err != nil || code != 0 || out.String() != "add a table\nblue\n" {
		t.Fatalf("%d %v %q", code, err, out.String())
	}
	if _, err := os.Stat(filepath.Join(p.dir, "volumes", "app_1", "data", "changes.sql")); err != nil {
		t.Error(err)
	}
	for cmd, want := range map[string]int{"exit 3": 3, "no-such-program-here": 127} {
		if code, err := p.Prepare(bg, s, cmd, io.Discard); err != nil || code != want {
			t.Errorf("%s: %d %v", cmd, code, err)
		}
	}
	ctx, cancel := context.WithTimeout(bg, 50*time.Millisecond)
	defer cancel()
	begun := time.Now()
	if _, err := p.Prepare(ctx, s, "sleep 100", io.Discard); !errors.Is(err, context.DeadlineExceeded) || time.Since(begun) > 20*time.Second {
		t.Errorf("%v after %s", err, time.Since(begun))
	}
	if all, _ := p.List(bg); len(all) != 0 {
		t.Errorf("%d instances", len(all))
	}
}
