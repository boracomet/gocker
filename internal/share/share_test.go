package share

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// The test program doubles as cloudflared. The file "mode" in its home folder tells how it behaves.
func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == "tunnel" {
		pretend(os.Args[2:])
		return
	}
	os.Exit(m.Run())
}

const fakeHost = "quiet-whale-carries-boxes.trycloudflare.com"

func pretend(args []string) {
	value := func(name string) string { return args[slices.Index(args, name)+1] }
	mode := func() string { b, _ := os.ReadFile("mode"); return string(b) }
	raw, err := os.ReadFile(value("--config"))
	if args[len(args)-1] == "run" { // a permanent tunnel
		var rules struct{ Ingress []map[string]string }
		if token := os.Getenv("TUNNEL_TOKEN"); err != nil || json.Unmarshal(raw, &rules) != nil || len(rules.Ingress) != 1 || token != "the-token" || slices.Contains(args, token) {
			fmt.Println("wrong config")
			os.Exit(3)
		}
		if mode() == "deleted" {
			fmt.Fprintln(os.Stderr, `ERR Register tunnel error from server side error="Unauthorized: Tunnel not found"`)
			os.Exit(1)
		}
		args = append(args, "--url", rules.Ingress[0]["service"])
	} else if err != nil || strings.TrimSpace(string(raw)) != "{}" {
		fmt.Println("wrong config")
		os.Exit(3)
	}
	_ = os.WriteFile("url", []byte(value("--url")), 0o600)
	switch mode() {
	case "limit":
		fmt.Fprintln(os.Stderr, `ERR Error unmarshaling QuickTunnel response: error code: 1015 status_code="429 Too Many Requests"`)
		os.Exit(1)
	case "broken":
		fmt.Fprintln(os.Stderr, "exec format error")
		os.Exit(1)
	}
	err = http.ListenAndServe(value("--metrics"), http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch now := mode(); {
		case now == "die":
			os.Exit(0)
		case r.URL.Path == "/quicktunnel" && now == "strange":
			_, _ = io.WriteString(w, `{"hostname":"evil.example"}`)
		case r.URL.Path == "/quicktunnel" && now == "nothing":
			_, _ = io.WriteString(w, `{"hostname":""}`)
		case r.URL.Path == "/quicktunnel":
			_, _ = io.WriteString(w, `{"hostname":"`+fakeHost+`"}`)
		case now == "offline":
			w.WriteHeader(http.StatusServiceUnavailable)
		}
	}))
	fmt.Fprintln(os.Stderr, err)
	os.Exit(1)
}

type bench struct {
	*Service
	t       *testing.T
	home    string
	mu      sync.Mutex
	changes int
	inside  bool // the address works from the internet
	stop    func()
}

func newBench(t *testing.T) *bench {
	b := &bench{t: t, inside: true}
	dir := t.TempDir()
	b.home = filepath.Join(dir, "home")
	b.Service = New(Options{
		Dir: dir,
		Handler: func(id string) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "app "+id) })
		},
		Names:   http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(w, "name "+r.Host) }),
		Changed: func(string) { b.mu.Lock(); b.changes++; b.mu.Unlock() },
	})
	b.tm = timing{tick: 10 * time.Millisecond, connect: 10 * time.Second, reach: 10 * time.Second, try: 10 * time.Millisecond, watch: 20 * time.Millisecond, lost: 10 * time.Second, grace: 5 * time.Second}
	b.program = func(context.Context) (string, error) { return os.Args[0], nil }
	b.reached = func(ctx context.Context, host, path, want string) bool {
		b.mu.Lock()
		inside := b.inside
		b.mu.Unlock()
		return inside && host == fakeHost && b.visit(path) == want
	}
	b.mode("")
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); b.Run(ctx) }()
	b.stop = sync.OnceFunc(func() { cancel(); <-done })
	t.Cleanup(b.stop)
	return b
}

func (b *bench) mode(m string) {
	b.t.Helper()
	if err := errors.Join(os.MkdirAll(b.home, 0o700), os.WriteFile(filepath.Join(b.home, "mode"), []byte(m), 0o600)); err != nil {
		b.t.Fatal(err)
	}
}

// visit opens a page the way cloudflared does; "" when nobody answers.
func (b *bench) visit(path string) string {
	url, _ := os.ReadFile(filepath.Join(b.home, "url"))
	res, err := http.Get(string(url) + path)
	if err != nil {
		return ""
	}
	defer res.Body.Close()
	body, _ := io.ReadAll(res.Body)
	return string(body)
}

func (b *bench) wait(id, status string) State {
	b.t.Helper()
	for end := time.Now().Add(15 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		st := b.State(id)
		if st != nil && st.Status == status {
			return *st
		}
		if time.Now().After(end) {
			b.t.Fatalf("waited for %q, it is %+v", status, st)
		}
	}
}

func (b *bench) notes() int {
	files, _ := filepath.Glob(filepath.Join(b.o.Dir, "run_*.json"))
	return len(files)
}

func TestOpenAndClose(t *testing.T) {
	b := newBench(t)
	if b.State("app_a") != nil || b.Close("app_a") {
		t.Fatal("an address nobody asked for")
	}
	if err := b.Open("app_a"); err != nil {
		t.Fatal(err)
	}
	st := b.wait("app_a", Open)
	if st.URL != "https://"+fakeHost || !st.Problem.IsZero() || st.Since == 0 {
		t.Errorf("state: %+v", st)
	}
	if got := b.visit("/x"); got != "app app_a" {
		t.Errorf("a visitor gets %q", got)
	}
	if got := b.visit(proofPath + "guess"); got != "app app_a" {
		t.Errorf("a wrong proof must be the app's business, got %q", got)
	}
	if err := b.Open("app_a"); err != nil || b.State("app_a").Status != Open {
		t.Errorf("asking twice must keep the address: %v, %+v", err, b.State("app_a"))
	}
	b.mu.Lock()
	changes := b.changes
	b.mu.Unlock()
	if changes != 2 || b.notes() != 1 { // connecting, open
		t.Errorf("%d changes told, %d notes", changes, b.notes())
	}
	if !b.Close("app_a") || b.State("app_a") != nil {
		t.Error("not closed")
	}
	if got := b.visit("/x"); got != "" || b.notes() != 0 {
		t.Errorf("after closing a visitor still gets %q, %d notes", got, b.notes())
	}
}

func TestStopEndsEverything(t *testing.T) {
	b := newBench(t)
	if err := b.Open("app_a"); err != nil {
		t.Fatal(err)
	}
	b.wait("app_a", Open)
	b.stop()
	if got := b.visit("/"); got != "" || b.notes() != 0 {
		t.Errorf("after the end a visitor still gets %q, %d notes", got, b.notes())
	}
	if b.Open("app_b") == nil {
		t.Error("opened while Gocker stops")
	}
}

func TestNoAddress(t *testing.T) {
	for mode, want := range map[string]error{"limit": errTooOften, "broken": errNotStarted, "nothing": errNoAddress, "strange": errNoAddress, "offline": errNoConnection, "die": nil} {
		t.Run(mode, func(t *testing.T) {
			b := newBench(t)
			b.tm.connect = 1500 * time.Millisecond
			if mode == "limit" || mode == "broken" || mode == "die" {
				b.tm.connect = 10 * time.Second // it must notice the end by itself
			}
			b.mode(mode)
			if err := b.Open("app_a"); err != nil {
				t.Fatal(err)
			}
			st := b.wait("app_a", Failed)
			if st.URL != "" || st.Problem.IsZero() || (want != nil && st.Problem.EN != reason(want).EN) {
				t.Errorf("state: %+v", st)
			}
			b.mode("")
			if err := b.Open("app_a"); err != nil { // a second try starts over
				t.Fatal(err)
			}
			b.wait("app_a", Open)
		})
	}
}

// An address that Cloudflare gave out but does not serve must never be shown as working.
func TestNeverReached(t *testing.T) {
	b := newBench(t)
	b.inside, b.tm.reach = false, 300*time.Millisecond
	if err := b.Open("app_a"); err != nil {
		t.Fatal(err)
	}
	if st := b.wait("app_a", Failed); st.URL != "" || st.Problem.EN != errNotReachable.Message.EN {
		t.Errorf("state: %+v", st)
	}
	if b.notes() != 0 {
		t.Error("the program still runs")
	}
}

func TestConnectionComesAndGoes(t *testing.T) {
	b := newBench(t)
	if err := b.Open("app_a"); err != nil {
		t.Fatal(err)
	}
	b.wait("app_a", Open)
	b.mode("offline")
	if st := b.wait("app_a", Connecting); st.URL == "" {
		t.Error("the address is forgotten although it may come back")
	}
	b.mode("")
	b.wait("app_a", Open)
	b.mode("die")
	if st := b.wait("app_a", Failed); st.Problem.EN != errEnded.Message.EN || st.URL != "" {
		t.Errorf("state: %+v", st)
	}
	if !b.Close("app_a") || b.State("app_a") != nil {
		t.Error("a failed address cannot be put away")
	}
}

func TestLost(t *testing.T) {
	b := newBench(t)
	b.tm.lost = 200 * time.Millisecond
	if err := b.Open("app_a"); err != nil {
		t.Fatal(err)
	}
	b.wait("app_a", Open)
	b.mode("offline")
	if st := b.wait("app_a", Failed); st.Problem.EN != errLost.Message.EN {
		t.Errorf("state: %+v", st)
	}
}

// Cloudflare may need long to switch an address on, but without a connection there is nothing to wait for.
func TestLostWhileWaiting(t *testing.T) {
	b := newBench(t)
	b.mu.Lock()
	b.inside = false
	b.mu.Unlock()
	b.tm.reach, b.tm.lost = time.Hour, 200*time.Millisecond
	if err := b.Open("app_a"); err != nil {
		t.Fatal(err)
	}
	for end := time.Now().Add(10 * time.Second); b.visit("/x") != "app app_a"; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("the program does not run")
		}
	}
	time.Sleep(400 * time.Millisecond) // longer than lost: with a connection it must go on waiting
	if st := b.State("app_a"); st.Status != Connecting || st.URL != "" {
		t.Fatalf("it gave up too early: %+v", st)
	}
	b.mode("offline")
	if st := b.wait("app_a", Failed); st.Problem.EN != errLost.Message.EN {
		t.Errorf("state: %+v", st)
	}
}

func TestLimit(t *testing.T) {
	b := newBench(t)
	b.program = func(ctx context.Context) (string, error) { <-ctx.Done(); return "", ctx.Err() }
	for i := range maxOpen {
		if err := b.Open(fmt.Sprint("app_", i)); err != nil {
			t.Fatal(err)
		}
	}
	if err := b.Open("app_more"); !errors.Is(err, errTooMany) {
		t.Errorf("one more: %v", err)
	}
	b.Close("app_3")
	if err := b.Open("app_more"); err != nil {
		t.Errorf("after closing one: %v", err)
	}
}

func sumOf(b []byte) string { s := sha256.Sum256(b); return hex.EncodeToString(s[:]) }

func TestFetch(t *testing.T) {
	var pack bytes.Buffer
	gz := gzip.NewWriter(&pack)
	tw := tar.NewWriter(gz)
	for _, f := range []struct{ name, text string }{{"README", "read me"}, {"cloudflared", "the program"}} {
		_ = tw.WriteHeader(&tar.Header{Name: f.name, Mode: 0o644, Size: int64(len(f.text)), Typeflag: tar.TypeReg})
		_, _ = io.WriteString(tw, f.text)
	}
	_ = tw.Close()
	_ = gz.Close()
	files := map[string][]byte{"/plain": []byte("the program"), "/pack.tgz": pack.Bytes(), "/junk.tgz": []byte("no archive")}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if files[r.URL.Path] == nil {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write(files[r.URL.Path])
	}))
	defer srv.Close()
	for _, c := range []struct {
		name string
		file string
		bend func(*download)
		want string
	}{
		{"a program", "/plain", nil, ""},
		{"an archive", "/pack.tgz", nil, ""},
		{"other content", "/plain", func(d *download) { d.sum = sumOf([]byte("something else")) }, "altered"},
		{"too long", "/plain", func(d *download) { d.size-- }, "altered"},
		{"too short", "/plain", func(d *download) { d.size++ }, "altered"},
		{"not there", "/gone", nil, "not_fetched"},
		{"not an archive", "/junk.tgz", nil, "not_stored"},
	} {
		t.Run(c.name, func(t *testing.T) {
			exe := filepath.Join(t.TempDir(), "cloudflared-1")
			d := download{strings.TrimPrefix(c.file, "/"), sumOf(files[c.file]), int64(len(files[c.file]))}
			if c.bend != nil {
				c.bend(&d)
			}
			err := fetch(t.Context(), srv.Client(), srv.URL+c.file, d, exe)
			got, _ := os.ReadFile(exe)
			if c.want == "" && (err != nil || string(got) != "the program") {
				t.Errorf("%v, %q", err, got)
			}
			if c.want != "" && (err == nil || got != nil || !strings.Contains(fmt.Sprintf("%#v", err), c.want)) {
				t.Errorf("want %s: %v, %q", c.want, err, got)
			}
			if rest, _ := filepath.Glob(filepath.Join(filepath.Dir(exe), "part-*")); len(rest) > 0 {
				t.Errorf("left behind: %v", rest)
			}
		})
	}
}

// The table must name a file for every system Gocker is built for, except FreeBSD.
func TestDownloads(t *testing.T) {
	for _, system := range []string{"linux", "darwin", "windows"} {
		for _, arch := range []string{"amd64", "arm64"} {
			if d := downloads[system+"/"+arch]; len(d.sum) != 64 || d.size < 10<<20 || !strings.HasPrefix(d.file, "cloudflared-"+system) {
				t.Errorf("%s/%s: %+v", system, arch, d)
			}
		}
	}
}
