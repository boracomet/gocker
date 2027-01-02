package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"net/http/cookiejar"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/boracomet/gocker/internal/config"
	gruntime "github.com/boracomet/gocker/internal/runtime"
)

// The test program doubles as the app that Gocker puts online, so the whole path runs on every system
// without anything else installed.
func TestMain(m *testing.M) {
	if gruntime.RunHelper() {
		return
	}
	if v := os.Getenv("GOCKER_E2E_APP"); v != "" {
		err := http.ListenAndServe(net.JoinHostPort(os.Getenv("HOST"), os.Getenv("PORT")), http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, v) }))
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	os.Exit(m.Run())
}

type browser struct {
	t    *testing.T
	base string
	c    *http.Client
}

func newBrowser(t *testing.T, panel string) *browser {
	jar, _ := cookiejar.New(nil)
	return &browser{t: t, base: "http://" + panel + "/api/v1", c: &http.Client{Jar: jar, Timeout: 30 * time.Second}}
}

// call sends one request and checks the status. The answer is decoded into out when that is not nil.
func (b *browser) call(method, path string, in, out any, want int) {
	b.t.Helper()
	b.read(method, path, b.send(method, path, in), out, want)
}

// callNet is call for what needs another machine on the internet, which is not always there.
func (b *browser) callNet(method, path string, in, out any, want int) {
	b.t.Helper()
	res := b.send(method, path, in)
	for try := 0; res.StatusCode == http.StatusServiceUnavailable && try < 6; try++ {
		res.Body.Close()
		time.Sleep(10 * time.Second)
		res = b.send(method, path, in)
	}
	b.read(method, path, res, out, want)
}

func (b *browser) send(method, path string, in any) *http.Response {
	b.t.Helper()
	var body io.Reader
	if in != nil {
		j, err := json.Marshal(in)
		if err != nil {
			b.t.Fatal(err)
		}
		body = bytes.NewReader(j)
	}
	req, err := http.NewRequest(method, b.base+path, body)
	if err != nil {
		b.t.Fatal(err)
	}
	req.Header.Set("X-Gocker", "1")
	res, err := b.c.Do(req)
	if err != nil {
		b.t.Fatal(err)
	}
	return res
}

func (b *browser) read(method, path string, res *http.Response, out any, want int) {
	b.t.Helper()
	defer res.Body.Close()
	raw, _ := io.ReadAll(res.Body)
	if res.StatusCode != want {
		b.t.Fatalf("%s %s: status %d, want %d: %s", method, path, res.StatusCode, want, raw)
	}
	if out != nil {
		if err := json.Unmarshal(raw, out); err != nil {
			b.t.Fatalf("%s %s: %v: %s", method, path, err, raw)
		}
	}
}

func eventually(t *testing.T, what string, limit time.Duration, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(limit); ; time.Sleep(100 * time.Millisecond) {
		if ok() {
			return
		}
		if time.Now().After(end) {
			t.Fatalf("waited %v for: %s", limit, what)
		}
	}
}

// freeAddr is an address that stays free until the panel of the test takes it, also when that one ends and another
// follows. No system gives a port below 10000 to somebody who asks for any, as the tests beside this one do.
func freeAddr(t *testing.T) string {
	t.Helper()
	for range 200 {
		addr := fmt.Sprintf("127.0.0.1:%d", 5100+rand.IntN(4800))
		if _, given := givenAddrs.LoadOrStore(addr, true); given {
			continue
		}
		if l, err := net.Listen("tcp", addr); err == nil {
			_ = l.Close()
			return addr
		}
	}
	t.Fatal("no free port")
	return ""
}

var givenAddrs sync.Map

type m = map[string]any

const e2ePassword = "correct-horse-battery-staple-42"

// startGocker runs the whole program with its own data folder and signs in the owner.
func startGocker(t *testing.T) (config.Config, *browser) {
	cfg := newConfig(t)
	runGocker(t, cfg)
	return cfg, signIn(t, cfg)
}

func newConfig(t *testing.T) config.Config {
	return config.Config{DataDir: t.TempDir(), PanelAddr: freeAddr(t), HTTPAddr: freeAddr(t), HTTPSAddr: "off"}
}

// runGocker returns when the panel answers. stop ends it, also when the test forgets to.
func runGocker(t *testing.T, cfg config.Config) (stop func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- serve(ctx, cfg) }()
	stop = sync.OnceFunc(func() {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("serve: %v", err)
			}
		case <-time.After(30 * time.Second):
			t.Error("Gocker did not stop within 30 seconds")
		}
	})
	t.Cleanup(stop)
	eventually(t, "the panel to answer", 20*time.Second, func() bool {
		select {
		case err := <-done:
			done <- err
			t.Fatalf("serve ended: %v", err)
		default:
		}
		return healthcheck(ctx, cfg) == nil
	})
	return stop
}

// signIn signs in the owner of a new panel.
func signIn(t *testing.T, cfg config.Config) *browser {
	b := newBrowser(t, cfg.PanelAddr)
	var setup struct{ Needed bool }
	b.call("GET", "/setup", nil, &setup, 200)
	if !setup.Needed {
		t.Fatal("a new panel must ask for the first account")
	}
	s, end, err := people(cfg)
	if err != nil {
		t.Fatal(err)
	}
	token, _, err := s.SetupToken(t.Context())
	end()
	if err != nil {
		t.Fatal(err)
	}
	owner := m{"token": token + "x", "name": "Bora", "email": "owner@example.com", "password": e2ePassword, "locale": "tr"}
	if res, err := http.Post(b.base+"/setup", "application/json", strings.NewReader("{}")); err != nil || res.StatusCode != 403 {
		t.Fatalf("a change without the panel's header: %v, %v", res, err)
	}
	b.call("GET", "/apps", nil, nil, 401)
	var refused m
	func() { // the wrong code must not create the owner
		req, _ := http.NewRequest("POST", b.base+"/setup", strings.NewReader(string(must(json.Marshal(owner)))))
		req.Header.Set("X-Gocker", "1")
		res, err := b.c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		_ = json.NewDecoder(res.Body).Decode(&refused)
		if res.StatusCode < 400 || res.StatusCode >= 500 {
			t.Fatalf("a wrong setup code: status %d, %v", res.StatusCode, refused)
		}
	}()
	owner["token"] = token
	b.call("POST", "/setup", owner, nil, 200)
	owner["email"] = "second@example.com"
	b.call("POST", "/setup", owner, nil, 409)
	return b
}

func must(b []byte, err error) []byte {
	if err != nil {
		panic(err)
	}
	return b
}

// nulls names everything in an answer that is null.
func nulls(v any, at string) (out []string) {
	switch v := v.(type) {
	case nil:
		return []string{strings.TrimPrefix(at, ".")}
	case []any:
		for _, x := range v {
			out = append(out, nulls(x, at+"[]")...)
		}
	case map[string]any:
		for k, x := range v {
			out = append(out, nulls(x, at+"."+k)...)
		}
	}
	return out
}

func TestPanelStarts(t *testing.T) {
	cfg, b := startGocker(t)
	var me struct {
		User          struct{ Email, RoleID string }
		Version, OS   string
		CanCreateFrom map[string]bool
	}
	b.call("GET", "/me", nil, &me, 200)
	if me.User.Email != "owner@example.com" || me.Version == "" || me.OS == "" || !me.CanCreateFrom["git"] {
		t.Fatalf("GET /me: %+v", me)
	}
	// Every page a new owner can open must have its data. The pages count what is in a list, so one that is null keeps
	// the whole page from opening.
	mayBeNull := []string{"/takeover state", "/update last", "/update latest", "/alerts rules[].value", "/catalog/list problem"}
	for _, p := range []string{"/apps", "/deployments", "/repos", "/git/accounts", "/drivers", "/catalog", "/proxy", "/certificates", "/system", "/metrics?range=1h", "/metrics/apps", "/alerts", "/security",
		"/users", "/invites", "/roles", "/roles/options", "/audit", "/settings/security", "/me/sessions", "/me/tokens", "/mail/settings", "/mail/presets", "/mail/outbox", "/channels",
		"/access", "/tunnel", "/tunnel/servers", "/tunnel/guide?method=ssh&os=macos", "/backups", "/backups/moments", "/backups/remote", "/backups/move", "/backups/standby", "/scans", "/scan/settings",
		"/address", "/rent", "/cloudflare", "/servers", "/projects", "/variables", "/registries", "/vault", "/log-targets", "/checks", "/status-page", "/redirects", "/heartbeat", "/firewall", "/firewall/ports",
		"/settings/oidc", "/me/oidc", "/me/passkeys", "/auth/oidc", "/catalog/list", "/builds", "/terminal", "/files/machine", "/takeover", "/startup", "/update"} {
		var got any
		b.call("GET", p, nil, &got, 200)
		for _, at := range nulls(got, "") {
			if !slices.Contains(mayBeNull, p+" "+at) {
				t.Errorf("GET %s: %s is null", p, at)
			}
		}
	}
	if err := serve(t.Context(), cfg); err == nil {
		t.Fatal("a second Gocker must not start on the same data folder")
	}
	// Another web site that resolves to this machine must not reach the panel.
	req, _ := http.NewRequest("GET", b.base+"/setup", nil)
	req.Host = "evil.example"
	res, err := b.c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusMisdirectedRequest {
		t.Fatalf("foreign host name: status %d", res.StatusCode)
	}
}

type appAnswer struct {
	Item struct {
		ID, Slug, State string
		Health          struct{ En string }
		Current         *struct {
			ID     string
			Number int
			Status string
		}
	}
}

// site is one app as its visitors see it.
type site struct {
	t        *testing.T
	b        *browser
	cfg      config.Config
	id, slug string
}

func (s site) view() (a appAnswer) { s.b.call("GET", "/apps/"+s.id, nil, &a, 200); return a }

// visit opens the first page. It follows an app that sends visitors to another page of its own, by hand, because
// the address in such an answer has no port and the proxy of a test does not listen on port 80.
func (s site) visit() (int, string) { return s.visitAt("/", "") }

// visitWith comes with a certain browser. Gocker takes the same one to the same copy of an app every time.
func (s site) visitWith(browser string) (int, string) { return s.visitAt("/", browser) }

func (s site) visitAt(path, browser string) (int, string) {
	host := s.slug + ".localhost"
	jar, _ := cookiejar.New(nil) // a page may give a cookie and send the visitor on
	client := http.Client{Jar: jar, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	for hop := 0; ; hop++ {
		req, _ := http.NewRequest("GET", "http://"+s.cfg.HTTPAddr+path, nil)
		req.Host = host
		if browser != "" {
			req.Header.Set("User-Agent", browser)
		}
		res, err := client.Do(req)
		if err != nil {
			return 0, err.Error()
		}
		body, _ := io.ReadAll(res.Body)
		res.Body.Close()
		to, err := res.Location()
		if err != nil || hop == 5 {
			return res.StatusCode, string(body)
		}
		if name := to.Hostname(); name != host && to.Host != s.cfg.HTTPAddr {
			return 0, "sends visitors away to " + to.String()
		}
		path = to.RequestURI()
	}
}

func (s site) waitLive(number int) { s.t.Helper(); s.waitLiveWithin(number, 3*time.Minute) }

func (s site) waitLiveWithin(number int, limit time.Duration) {
	s.t.Helper()
	var last appAnswer
	defer func() {
		if s.t.Failed() {
			var log struct{ Items []struct{ ID string } }
			s.b.call("GET", "/apps/"+s.id+"/deployments", nil, &log, 200)
			for _, d := range log.Items {
				var one struct{ Log string }
				s.b.call("GET", "/deployments/"+d.ID, nil, &one, 200)
				s.t.Logf("deployment %s:\n%s", d.ID, one.Log)
			}
			s.t.Logf("last state: %+v", last)
		}
	}()
	eventually(s.t, fmt.Sprintf("version %d to be live", number), limit, func() bool {
		last = s.view()
		if last.Item.State == "failed" && strings.Contains(last.Item.Health.En, "allows only a few requests per hour") {
			s.t.Skip("others with the address of this machine have used up what GitHub allows without an account")
		}
		if last.Item.State == "failed" && strings.Contains(last.Item.Health.En, "could not reach GitHub") {
			c, err := net.DialTimeout("tcp", "api.github.com:443", 10*time.Second) // without any code of Gocker
			if err != nil {
				s.t.Skip("this machine does not reach GitHub: ", err)
			}
			c.Close()
		}
		return last.Item.State == "running" && last.Item.Current != nil && last.Item.Current.Number == number
	})
}

// TestDeploy goes the whole way: a repository, an app without a container, a new version without a gap,
// back to the old one, and a colleague who may only look. It needs GitHub.
func TestDeploy(t *testing.T) {
	if os.Getenv("GOCKER_NET_TEST") != "1" {
		t.Skip("set GOCKER_NET_TEST=1 to fetch a small public repository")
	}
	cfg, b := startGocker(t)
	var repo struct {
		Item struct{ ID, DefaultBranch string }
	}
	b.callNet("POST", "/repos", m{"cloneUrl": "https://github.com/octocat/Hello-World.git"}, &repo, 200)
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	env := func(v string) []m { return []m{{"key": "GOCKER_E2E_APP", "value": v, "secret": false}} }
	create := func(name string) site {
		var a appAnswer
		b.call("POST", "/apps", m{"name": name, "source": "git", "driver": "process", "repoId": repo.Item.ID, "branch": repo.Item.DefaultBranch, "runCmd": `"` + self + `"`, "web": true, "port": 3000, "env": env(name + " v1")}, &a, 200)
		return site{t, b, cfg, a.Item.ID, a.Item.Slug}
	}
	blog, shop := create("Blog"), create("Shop")
	blog.waitLive(1)
	shop.waitLive(1)
	if code, body := blog.visit(); code != 200 || body != "Blog v1" {
		t.Fatalf("visitor sees %d %q", code, body)
	}

	// A new version while visitors keep coming: every answer must be good.
	stop, bad := make(chan struct{}), make(chan string, 1)
	visits := make(chan int, 1)
	go func() {
		n := 0
		for {
			select {
			case <-stop:
				visits <- n
				return
			case <-time.After(5 * time.Millisecond):
				n++
				if code, body := blog.visit(); code != 200 {
					select {
					case bad <- fmt.Sprintf("visit %d: %d %s", n, code, body):
					default:
					}
				}
			}
		}
	}()
	b.call("PUT", "/apps/"+blog.id+"/env", m{"items": env("Blog v2")}, nil, 200)
	first := blog.view().Item.Current.ID
	b.call("POST", "/apps/"+blog.id+"/deploy", m{}, nil, 200)
	blog.waitLive(2)
	eventually(t, "visitors to see version 2", 10*time.Second, func() bool { _, body := blog.visit(); return body == "Blog v2" })
	time.Sleep(300 * time.Millisecond)
	close(stop)
	t.Logf("%d visits during the update", <-visits)
	select {
	case s := <-bad:
		t.Fatalf("a visitor saw an error during the update: %s", s)
	default:
	}
	b.call("POST", "/apps/"+blog.id+"/rollback", m{"deploymentId": first}, nil, 200)
	blog.waitLive(3)
	if code, _ := blog.visit(); code != 200 {
		t.Fatalf("after going back: status %d", code)
	}

	// A colleague whose role only includes the blog.
	var role struct{ Item struct{ ID string } }
	b.call("POST", "/roles", m{"name": "Blog readers", "description": "", "caps": []string{}, "grants": []m{{"kind": "app", "targetId": blog.id, "level": "view"}}}, &role, 200)
	if role.Item.ID == "" {
		var all struct{ Items []struct{ ID, Name string } }
		b.call("GET", "/roles", nil, &all, 200)
		for _, r := range all.Items {
			if r.Name == "Blog readers" {
				role.Item.ID = r.ID
			}
		}
	}
	var invite struct{ Link string }
	b.call("POST", "/invites", m{"email": "reader@example.com", "roleId": role.Item.ID}, &invite, 200)
	reader := newBrowser(t, cfg.PanelAddr)
	reader.call("POST", "/auth/invite/"+invite.Link[strings.LastIndex(invite.Link, "/")+1:], m{"name": "Reader", "password": e2ePassword + "!", "locale": "en"}, nil, 200)
	var seen struct{ Items []struct{ ID string } }
	reader.call("GET", "/apps", nil, &seen, 200)
	if len(seen.Items) != 1 || seen.Items[0].ID != blog.id {
		t.Fatalf("the reader sees %+v", seen.Items)
	}
	reader.call("GET", "/apps/"+blog.id, nil, nil, 200)
	reader.call("POST", "/apps/"+blog.id+"/deploy", m{}, nil, 403)
	reader.call("GET", "/apps/"+blog.id+"/env", nil, nil, 403)
	reader.call("GET", "/apps/"+shop.id, nil, nil, 404)
	reader.call("GET", "/repos/"+repo.Item.ID, nil, nil, 404)
	reader.call("GET", "/users", nil, nil, 403)

	// An API key may publish, but deleting needs somebody who typed the password a moment ago.
	var key struct{ Token string }
	b.call("POST", "/me/tokens", m{"name": "ci", "readOnly": false, "days": 1}, &key, 200)
	del, _ := http.NewRequest("DELETE", b.base+"/apps/"+blog.id+"?data=1", nil)
	del.Header.Set("Authorization", "Bearer "+key.Token)
	res, err := http.DefaultClient.Do(del)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if key.Token == "" || res.StatusCode != 403 {
		t.Fatalf("an API key deletes an app: status %d", res.StatusCode)
	}
	b.call("DELETE", "/apps/"+blog.id+"?data=1", nil, nil, 200)
	b.call("DELETE", "/apps/"+shop.id+"?data=1", nil, nil, 200)
	eventually(t, "the app to be gone for visitors", 10*time.Second, func() bool { code, _ := blog.visit(); return code != 200 })
}

// TestDeployImage does the same with a real container engine.
func TestDeployImage(t *testing.T) {
	if os.Getenv("GOCKER_DOCKER_TEST") != "1" {
		t.Skip("set GOCKER_DOCKER_TEST=1 to use the container engine on this machine")
	}
	cfg, b := startGocker(t)
	var a appAnswer
	b.call("POST", "/apps", m{"name": "Web e2e", "source": "image", "driver": "docker", "image": "nginx:alpine", "port": 80, "web": true}, &a, 200)
	s := site{t, b, cfg, a.Item.ID, a.Item.Slug}
	s.waitLive(1)
	if code, body := s.visit(); code != 200 || !strings.Contains(body, "nginx") {
		t.Errorf("visitor sees %d %q", code, body)
	}
	b.call("POST", "/auth/confirm", m{"password": e2ePassword}, nil, 200)
	b.call("DELETE", "/apps/"+s.id+"?data=1", nil, nil, 200)
}
