package share

import (
	"context"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	goruntime "runtime"
	"strings"
	"testing"
	"time"
)

// These two talk to GitHub and Cloudflare, so they only run when asked for (.github/workflows/real.yml).
func onlyWhenAsked(t *testing.T) {
	if os.Getenv("GOCKER_SHARE_TEST") == "" {
		t.Skip("set GOCKER_SHARE_TEST=1 to use the internet")
	}
}

func fetchReal(t *testing.T) string {
	t.Helper()
	d, ok := downloads[goruntime.GOOS+"/"+goruntime.GOARCH]
	if !ok {
		t.Skip("Cloudflare offers nothing for this system")
	}
	exe := filepath.Join(t.TempDir(), "cloudflared-"+version)
	if goruntime.GOOS == "windows" {
		exe += ".exe"
	}
	if err := fetch(t.Context(), http.DefaultClient, source+d.file, d, exe); err != nil {
		t.Fatal(err)
	}
	return exe
}

func TestRealProgram(t *testing.T) {
	onlyWhenAsked(t)
	out, err := exec.Command(fetchReal(t), "--version").CombinedOutput()
	if err != nil || !strings.Contains(string(out), version) {
		t.Errorf("%v\n%s", err, out)
	}
}

func TestRealAddress(t *testing.T) {
	onlyWhenAsked(t)
	exe := fetchReal(t)
	s := New(Options{Dir: t.TempDir(), Handler: func(id string) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "app "+id) })
	}})
	s.program = func(context.Context) (string, error) { return exe, nil }
	s.tm.reach = 45 * time.Minute // Cloudflare is slow with new addresses at busy times
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { defer close(done); s.Run(ctx) }()
	defer func() { cancel(); <-done }()
	if err := s.Open("app_a"); err != nil {
		t.Fatal(err)
	}
	start, last := time.Now(), ""
	for {
		st := s.State("app_a")
		if st.Status != last {
			last = st.Status
			t.Logf("%s after %s %s", last, time.Since(start).Round(time.Second), st.Problem.EN)
		}
		if st.Status == Failed {
			t.Fatal("no address")
		}
		if st.Status == Open {
			break
		}
		time.Sleep(200 * time.Millisecond)
	}
	host := strings.TrimPrefix(s.State("app_a").URL, "https://")
	// Cloudflare has many entrances, and a new address does not work at all of them in the same second.
	for since := time.Now(); !reachedFromOutside(t.Context(), host, "/", "app app_a"); time.Sleep(3 * time.Second) {
		if time.Since(since) > 2*time.Minute {
			t.Error("a visitor does not get the app")
			break
		}
		t.Logf("a visitor did not get the app %s after it was open", time.Since(since).Round(time.Second))
	}
	s.Close("app_a")
	if reachedFromOutside(t.Context(), host, "/", "app app_a") {
		t.Error("a visitor still gets the app after closing")
	}
}
