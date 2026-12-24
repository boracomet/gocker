package runtime

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/boracomet/gocker/internal/core"
)

// An engine can hang although its socket still takes requests. Nobody may wait for it without end.
func TestSilentEngine(t *testing.T) {
	f := newFakeEngine(t)
	d := f.driver("")
	f.images[appImage] = ownImage(sharedPanel, "app_1")
	id := f.add(panelLabels(sharedPanel, nil))
	e, _, err := d.connect(bg)
	if err != nil {
		t.Fatal(err)
	}
	e.quick, e.slow = 50*time.Millisecond, 50*time.Millisecond
	f.volumes["gocker_app_1_data"] = panelLabels(sharedPanel, nil)
	for hang, call := range map[string]func() error{
		"GET /containers/json":       func() error { _, err := d.List(bg); return err },
		"GET /networks":              func() error { _, err := d.Start(bg, dockerSpec()); return err },
		"POST /containers/create":    func() error { _, err := d.Start(bg, dockerSpec()); return err },
		"DELETE /containers":         func() error { return d.Remove(bg, id) },
		"DELETE /volumes":            func() error { return d.RemoveVolume(bg, "app_1", "data") },
		"GET /containers/" + id:      func() error { _, err := d.StartExisting(bg, id); return err },
		"DELETE /images/" + appImage: func() error { return d.RemoveArtifact(bg, appImage) },
	} {
		f.mu.Lock()
		f.hang = hang
		f.mu.Unlock()
		done := make(chan error, 1)
		go func() { done <- call() }()
		select {
		case err := <-done:
			wantCode(t, err, "containers_unavailable")
		case <-time.After(5 * time.Second):
			t.Fatalf("%s: still waiting", hang)
		}
	}

	// Somebody who waits for the network can give up.
	d.netLock <- struct{}{}
	ctx, cancel := context.WithTimeout(bg, 20*time.Millisecond)
	defer cancel()
	if err := d.ensureNetwork(ctx, e, sharedPanel, networkFor(sharedPanel)); !errors.Is(err, context.DeadlineExceeded) {
		t.Error(err)
	}
}

// Windows reports a missing pipe as a path error, which looked like any other failure.
func TestEngineThatIsGone(t *testing.T) {
	f := newFakeEngine(t)
	d := f.driver("")
	e, _, err := d.connect(bg)
	if err != nil {
		t.Fatal(err)
	}
	e.http.Transport = roundTrip(func(*http.Request) (*http.Response, error) {
		return nil, &dialError{&os.PathError{Op: "open", Path: `\\.\pipe\docker_engine`, Err: fs.ErrNotExist}}
	})
	err = e.call(bg, http.MethodGet, "/info", nil, nil, nil)
	wantCode(t, d.engineError(err), "containers_unavailable")
	if d.eng != nil {
		t.Error("the driver holds on to an engine that is gone")
	}
	if e, err = newEngine("unix:///does/not/exist.sock"); err != nil {
		t.Fatal(err)
	}
	wantCode(t, d.engineError(e.call(bg, http.MethodGet, "/info", nil, nil, nil)), "containers_unavailable")
}

type roundTrip func(*http.Request) (*http.Response, error)

func (r roundTrip) RoundTrip(q *http.Request) (*http.Response, error) { return r(q) }

// The engine reports its own trouble with a log as a stream of its own.
func TestLogsWithEngineError(t *testing.T) {
	f := newFakeEngine(t)
	d := f.driver("")
	id := f.add(panelLabels(sharedPanel, nil))
	f.logs = func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, frame(1, "one\n")+frame(3, "error from daemon in stream: bad log\n"))
	}
	r, err := d.Logs(bg, id, core.LogOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	text, err := io.ReadAll(r)
	if string(text) != "one\n[engine] error from daemon in stream: bad log\n" || err == nil || !strings.Contains(err.Error(), "could not read the log") {
		t.Errorf("%q %v", text, err)
	}
}
