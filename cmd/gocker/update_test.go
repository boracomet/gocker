package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/boracomet/gocker/internal/backup"
)

// publish answers like GitHub. now holds the version and the file of the newest release.
func publish(t *testing.T, now *atomic.Value) string {
	asset := "gocker-" + runtime.GOOS + "-" + runtime.GOARCH
	if runtime.GOOS == "windows" {
		asset += ".exe"
	}
	var hub *httptest.Server
	hub = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		now := now.Load().([2]string)
		program, err := os.ReadFile(now[1])
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		switch r.URL.Path {
		case "/releases/latest":
			_ = json.NewEncoder(w).Encode(map[string]any{"tag_name": now[0], "published_at": "2026-12-24T10:00:00Z", "assets": []map[string]any{
				{"name": asset, "url": hub.URL + "/program", "size": len(program)}, {"name": "checksums.txt", "url": hub.URL + "/sums"}}})
		case "/program":
			_, _ = w.Write(program)
		case "/sums":
			sum := sha256.Sum256(program)
			_, _ = io.WriteString(w, hex.EncodeToString(sum[:])+"  "+asset+"\n")
		}
	}))
	t.Cleanup(hub.Close)
	return hub.URL
}

// A real panel replaces itself by a newer one while somebody keeps asking it, and comes back from one that is broken.
// GOCKER_UPDATE_TEST=1 go test -run TestRealUpdate ./cmd/gocker
func TestRealUpdate(t *testing.T) {
	if os.Getenv("GOCKER_UPDATE_TEST") != "1" {
		t.Skip("set GOCKER_UPDATE_TEST=1")
	}
	dir, ext := t.TempDir(), ""
	if runtime.GOOS == "windows" {
		ext = ".exe"
	}
	build := func(name, pkg string, args ...string) string {
		out := filepath.Join(dir, name+ext)
		if b, err := exec.Command("go", append(append([]string{"build", "-o", out}, args...), pkg)...).CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, b)
		}
		return out
	}
	exe := build("gocker", ".", "-ldflags", "-X main.version=v9.0.0")
	good := build("good", ".", "-ldflags", "-X main.version=v9.0.1")
	broken := build("broken", "./testdata/broken")
	older := build("older", "./testdata/older")

	var out atomic.Value // the release that is published
	out.Store([2]string{"v9.0.1", good})
	hub := publish(t, &out)

	free := func() string {
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer l.Close()
		return l.Addr().String()
	}
	addr, front, data := free(), free(), filepath.Join(dir, "data")
	env := append(os.Environ(), "GOCKER_DATA="+data, "GOCKER_ADDR="+addr, "GOCKER_HTTP="+front, "GOCKER_HTTPS=off", "GOCKER_UPDATE_API="+hub, "GOCKER_DB=", "GOCKER_SECRET=")
	log, err := os.Create(filepath.Join(dir, "log"))
	if err != nil {
		t.Fatal(err)
	}
	defer log.Close()
	said := func() string { b, _ := os.ReadFile(log.Name()); return string(b) }
	defer func() {
		if t.Failed() {
			t.Log(said())
		}
	}()
	panel := exec.Command(exe, "serve")
	panel.Env, panel.Stdout, panel.Stderr = env, log, log
	if err := panel.Start(); err != nil {
		t.Fatal(err)
	}
	ended := make(chan error, 1)
	go func() { ended <- panel.Wait() }()
	defer func() {
		if runtime.GOOS == "windows" { // the panel is a child of the program that we started
			_ = exec.Command("taskkill", "/T", "/F", "/PID", fmt.Sprint(panel.Process.Pid)).Run()
		} else {
			_ = panel.Process.Signal(os.Interrupt)
		}
		select {
		case <-ended:
		case <-time.After(20 * time.Second):
			_ = panel.Process.Kill()
			t.Error("the panel does not stop")
		}
	}()

	jar, _ := cookiejar.New(nil)
	client := &http.Client{Jar: jar, Timeout: 30 * time.Second}
	call := func(method, path string, in, into any) error {
		b, _ := json.Marshal(in)
		req, err := http.NewRequest(method, "http://"+addr+"/api/v1"+path, bytes.NewReader(b))
		if err != nil {
			return err
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Gocker", "1")
		req.Header.Set("Origin", "http://"+addr)
		res, err := client.Do(req)
		if err != nil {
			return err
		}
		defer res.Body.Close()
		answer, err := io.ReadAll(res.Body)
		if err == nil && res.StatusCode >= 300 {
			err = fmt.Errorf("%s: %.300s", res.Status, answer)
		}
		if err == nil && into != nil {
			err = json.Unmarshal(answer, into)
		}
		return err
	}
	wait := func(what string, ok func() bool) {
		t.Helper()
		for end := time.Now().Add(90 * time.Second); time.Now().Before(end); time.Sleep(200 * time.Millisecond) {
			if ok() {
				return
			}
			select {
			case err := <-ended:
				ended <- err
				t.Fatal("the panel ended:", err)
			default:
			}
		}
		t.Fatal("waited in vain until", what)
	}
	type state struct {
		Version string `json:"version"`
		Newer   bool   `json:"newer"`
		Failed  struct {
			EN string `json:"en"`
		} `json:"failed"`
		Last *struct {
			To string `json:"to"`
			OK bool   `json:"ok"`
		} `json:"last"`
	}
	look := func() (s state) { _ = call("GET", "/update", nil, &s); return s }

	wait("it answers", func() bool {
		r, err := http.Get("http://" + addr + "/healthz")
		return err == nil && r.Body.Close() == nil
	})
	setup := exec.Command(exe, "setup-token")
	setup.Env = env
	b, err := setup.CombinedOutput()
	_, token, found := strings.Cut(string(b), "token=")
	if err != nil || !found {
		t.Fatalf("%v: %s", err, b)
	}
	token = strings.Fields(token)[0]
	if err := call("POST", "/setup", map[string]string{"token": token, "name": "Test", "email": "test@example.com", "password": "only-for-this-test-" + token[:8], "locale": "en"}, nil); err != nil {
		t.Fatal(err)
	}

	// Somebody who opens the panel all the time notices a pause, but no error (Windows cannot do that).
	var asked, refused atomic.Int64
	var why atomic.Value
	stop := make(chan struct{})
	defer close(stop)
	go func() {
		once := &http.Client{Transport: &http.Transport{DisableKeepAlives: true}, Timeout: time.Minute}
		for {
			select {
			case <-stop:
				return
			case <-time.After(20 * time.Millisecond):
			}
			asked.Add(1)
			if r, err := once.Get("http://" + addr + "/healthz"); err != nil {
				refused.Add(1)
				why.Store(time.Now().UTC().Format("15:04:05.000 ") + err.Error())
			} else {
				_ = r.Body.Close()
			}
		}
	}()
	if err := call("POST", "/update/install", nil, nil); err != nil {
		t.Fatal(err)
	}
	wait("the new version is there to stay", func() bool { s := look(); return s.Version == "v9.0.1" && s.Last != nil && s.Last.OK })
	if n := refused.Load(); n > 0 && runtime.GOOS != "windows" {
		t.Errorf("%d of %d visitors were turned away, the last one at %v", n, asked.Load(), why.Load())
	}
	if b, err := exec.Command(exe, "version").Output(); err != nil || !strings.Contains(string(b), "v9.0.1") {
		t.Errorf("%s %v", b, err)
	}

	// A release from before Gocker could replace itself never takes the place of this one.
	out.Store([2]string{"v9.0.3", older})
	if err := call("POST", "/update/install", nil, nil); err != nil {
		t.Fatal(err)
	}
	wait("it says why not", func() bool { return strings.Contains(look().Failed.EN, "cannot read the data") })

	out.Store([2]string{"v9.0.2", broken})
	if err := call("POST", "/update/install", nil, nil); err != nil {
		t.Fatal(err)
	}
	wait("the version from before is back", func() bool {
		s := look()
		return s.Version == "v9.0.1" && s.Last != nil && s.Last.To == "v9.0.2" && !s.Last.OK
	})
	if !strings.Contains(said(), "the broken version was started") {
		t.Error("it was never started")
	}
	if b, err := exec.Command(exe, "version").Output(); err != nil || !strings.Contains(string(b), "v9.0.1") {
		t.Errorf("%s %v", b, err)
	}
}

// A real standby installs the newest version when its panel has one, and goes on standing by.
// GOCKER_UPDATE_TEST=1 go test -run TestRealFollow ./cmd/gocker
func TestRealFollow(t *testing.T) {
	if os.Getenv("GOCKER_UPDATE_TEST") != "1" {
		t.Skip("set GOCKER_UPDATE_TEST=1")
	}
	dir, ext := t.TempDir(), ""
	if runtime.GOOS == "windows" {
		ext = ".exe"
	}
	build := func(name, version string) string {
		out := filepath.Join(dir, name+ext)
		if b, err := exec.Command("go", "build", "-o", out, "-ldflags", "-X main.version="+version, ".").CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, b)
		}
		return out
	}
	exe := build("gocker", "v9.0.0")
	var out atomic.Value
	out.Store([2]string{"v9.0.1", build("good", "v9.0.1")})
	addr := freeAddr(t)
	env := append(os.Environ(), "GOCKER_DATA="+filepath.Join(dir, "data"), "GOCKER_ADDR="+addr, "GOCKER_HTTP="+freeAddr(t), "GOCKER_HTTPS=off", "GOCKER_UPDATE_API="+publish(t, &out), "GOCKER_DB=", "GOCKER_SECRET=")
	log, err := os.Create(filepath.Join(dir, "log"))
	if err != nil {
		t.Fatal(err)
	}
	defer log.Close()
	defer func() {
		if t.Failed() {
			b, _ := os.ReadFile(log.Name())
			t.Logf("%s", b)
		}
	}()
	p := exec.Command(exe, "serve")
	p.Env, p.Stdout, p.Stderr = env, log, log
	if err := p.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if runtime.GOOS == "windows" { // the new version is a child of the program that we started
			_ = exec.Command("taskkill", "/T", "/F", "/PID", fmt.Sprint(p.Process.Pid)).Run()
		} else {
			_ = p.Process.Signal(os.Interrupt)
		}
		_ = p.Wait()
	}()
	call := func(path string, in map[string]any, into any) error {
		b, _ := json.Marshal(in)
		req, err := http.NewRequest("POST", "http://"+addr+"/api/v1"+path, bytes.NewReader(b))
		if err != nil {
			return err
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Gocker", "1")
		res, err := (&http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{DisableKeepAlives: true}}).Do(req)
		if err != nil {
			return err
		}
		defer res.Body.Close()
		if res.StatusCode != http.StatusOK {
			text, _ := io.ReadAll(res.Body)
			return fmt.Errorf("%s: %.300s", res.Status, text)
		}
		return json.NewDecoder(res.Body).Decode(into)
	}
	eventually(t, "it answers", 30*time.Second, func() bool {
		r, err := http.Get("http://" + addr + "/healthz")
		return err == nil && r.Body.Close() == nil
	})
	setup := exec.Command(exe, "setup-token")
	setup.Env = env
	b, err := setup.CombinedOutput()
	_, token, found := strings.Cut(string(b), "token=")
	if err != nil || !found {
		t.Fatalf("%v: %s", err, b)
	}
	news := map[string]any{"token": strings.Fields(token)[0], "secret": strings.Repeat("s", 40), "from": "old-box", "runs": "v9.0.1", "after": 5, "signs": []string{"203.0.113.9:443"}, "others": []string{}}
	var got struct {
		Version string `json:"version"`
	}
	if err := call("/setup/standby", news, &got); err != nil {
		t.Fatal(err)
	}
	delete(news, "token")
	eventually(t, "the standby to have the version of the panel", 90*time.Second, func() bool {
		time.Sleep(300 * time.Millisecond)
		return call("/standby/news", news, &got) == nil && got.Version == "v9.0.1"
	})
	eventually(t, "the new version to be final", 60*time.Second, func() bool {
		b, _ := os.ReadFile(filepath.Join(dir, "data", "update", "state.json"))
		return strings.Contains(string(b), `"phase":"done"`)
	})
	if err := call("/standby/news", news, &got); err != nil || !backup.StandsBy(filepath.Join(dir, "data")) {
		t.Error("it does not stand by any more:", err)
	}
}
