package gitsrc

import (
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/boracomet/gocker/internal/core"
)

// fakeApp is the part of GitHub that deals with apps. It lives in the override of fakeGitHub, under its lock.
type fakeApp struct {
	t       *testing.T
	b       *bench
	key     *rsa.PrivateKey
	pem     string
	code    string
	list    []any
	deleted bool // the app
	made    int
	dropped []string
}

var appKey = func() *rsa.PrivateKey {
	k, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		panic(err)
	}
	return k
}()

func installation(id int, login string) gin.H {
	return gin.H{"id": id, "html_url": fmt.Sprintf("https://github.com/settings/installations/%d", id), "account": gin.H{"login": login}, "suspended_at": nil}
}

func withApp(t *testing.T) (*bench, *fakeApp) {
	b := newBench(t)
	f := &fakeApp{t: t, b: b, key: appKey, code: "goodcode123"}
	f.pem = string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(appKey)}))
	b.gh.access = map[string]bool{}
	b.gh.override = f.answer
	return b, f
}

func (f *fakeApp) answer(w http.ResponseWriter, r *http.Request) bool {
	reply := func(status int, v any) bool {
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(v)
		return true
	}
	p := r.URL.Path
	if p == "/installation/repositories" {
		if !f.b.gh.access[strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")] {
			return reply(401, gin.H{"message": "Bad credentials"})
		}
		return reply(200, gin.H{"total_count": 2, "repositories": []any{
			gin.H{"full_name": "acme/old", "private": true, "default_branch": "main", "pushed_at": "2025-01-02T03:04:05Z"},
			gin.H{"full_name": "acme/blog", "private": true, "default_branch": "main", "pushed_at": "2026-01-02T03:04:05Z"}}})
	}
	if code, ok := strings.CutPrefix(p, "/app-manifests/"); ok {
		if r.Header.Get("Authorization") != "" || code != f.code+"/conversions" {
			return reply(404, gin.H{"message": "Not Found"})
		}
		f.code = "used"
		return reply(201, gin.H{"id": 4242, "slug": "gocker-abc", "name": "Gocker abc", "pem": f.pem, "client_id": "Iv1", "client_secret": "secret-1", "webhook_secret": nil, "owner": gin.H{"login": "acme"}})
	}
	if !strings.HasPrefix(p, "/app") {
		return false
	}
	if f.deleted || !f.signed(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")) {
		return reply(401, gin.H{"message": "A JSON web token could not be decoded"})
	}
	switch {
	case p == "/app/installations":
		return reply(200, append([]any{}, f.list...))
	case len(f.list) > 0 && p == "/app/installations/77/access_tokens" && r.Method == http.MethodPost:
		f.made++
		token := fmt.Sprintf("ghs_4242_access%d", f.made)
		f.b.gh.access = map[string]bool{token: true}
		return reply(201, gin.H{"token": token, "expires_at": f.b.now().Add(time.Hour)})
	case r.Method == http.MethodDelete:
		f.dropped = append(f.dropped, p)
		w.WriteHeader(202)
		return true
	}
	return reply(404, gin.H{"message": "Not Found"})
}

// signed checks a JWT as GitHub does.
func (f *fakeApp) signed(jwt string) bool {
	parts := strings.Split(jwt, ".")
	if len(parts) != 3 {
		return false
	}
	raw, _ := base64.RawURLEncoding.DecodeString(parts[1])
	sig, _ := base64.RawURLEncoding.DecodeString(parts[2])
	sum := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	var c struct {
		Iat, Exp int64
		Iss      string
	}
	now := f.b.now().Unix()
	return json.Unmarshal(raw, &c) == nil && rsa.VerifyPKCS1v15(&f.key.PublicKey, crypto.SHA256, sum[:], sig) == nil &&
		c.Iss == "4242" && c.Iat <= now && c.Exp > now && c.Exp-c.Iat <= 600
}

// start sets out for GitHub and returns the random word and the description of the app.
func (b *bench) start(body, origin string) (action string, state string, manifest map[string]any) {
	b.t.Helper()
	r := httptest.NewRequest("POST", "/api/v1/git/github/start", strings.NewReader(body))
	r.Header.Set("X-Gocker", "1")
	if origin != "" {
		r.Header.Set("Origin", origin)
		r.Host = strings.SplitN(origin, "://", 2)[1]
	}
	w := httptest.NewRecorder()
	b.h.ServeHTTP(w, r)
	var out struct{ Action, Manifest string }
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil || w.Code != 200 {
		b.t.Fatalf("start: %d %s", w.Code, w.Body)
	}
	if err := json.Unmarshal([]byte(out.Manifest), &manifest); err != nil {
		b.t.Fatal(err)
	}
	u, err := url.Parse(out.Action)
	if err != nil {
		b.t.Fatal(err)
	}
	state = u.Query().Get("state")
	u.RawQuery = ""
	return u.String(), state, manifest
}

func (b *bench) accounts() []account {
	b.t.Helper()
	var out struct{ Items []account }
	if c := b.call("GET", "/git/accounts", "", &out); c != 200 {
		b.t.Fatal(c)
	}
	return out.Items
}

func (b *bench) refreshed(installation string) string {
	b.t.Helper()
	var out struct{ Connected string }
	if c := b.call("POST", "/git/github/refresh", `{"installationId":"`+installation+`"}`, &out); c != 200 {
		b.t.Fatal(c)
	}
	return out.Connected
}

// approve goes the whole way and returns the account.
func (f *fakeApp) approve() account {
	f.t.Helper()
	_, state, _ := f.b.start(`{}`, "http://localhost:7878")
	var out struct{ Item account }
	if c := f.b.call("POST", "/git/github/finish", `{"code":"goodcode123","state":"`+state+`"}`, &out); c != 200 {
		f.t.Fatal(c)
	}
	f.b.gh.set(func() { f.list = []any{installation(77, "acme")} })
	if got := f.b.refreshed("77"); got != out.Item.ID {
		f.t.Fatalf("connected %q", got)
	}
	return f.b.accounts()[0]
}

func TestConnectOnGitHub(t *testing.T) {
	b, f := withApp(t)
	action, state, m := b.start(`{}`, "http://localhost:7878")
	rights, _ := m["default_permissions"].(map[string]any)
	hook, _ := m["hook_attributes"].(map[string]any)
	if action != "https://github.com/settings/apps/new" || len(state) < 20 || m["redirect_url"] != "http://localhost:7878/" || m["setup_url"] != "http://localhost:7878/" || m["public"] != false || hook["active"] != false {
		t.Fatalf("%s %q %v", action, state, m)
	}
	if name := m["name"].(string); !strings.HasPrefix(name, "Gocker ") || len(name) > 34 {
		t.Errorf("name %q", name)
	}
	if rights["contents"] != "read" || rights["metadata"] != "read" || rights["repository_hooks"] != "write" || rights["pull_requests"] != "read" || len(rights) != 4 {
		t.Errorf("rights %v", rights)
	}
	b.base = "" // GitHub cannot reach this panel
	action, _, m = b.start(`{"organisation":" Acme-Corp "}`, "https://panel.example.com")
	if rights = m["default_permissions"].(map[string]any); len(rights) != 3 || action != "https://github.com/organizations/Acme-Corp/settings/apps/new" || m["redirect_url"] != "https://panel.example.com/" {
		t.Errorf("%s %v", action, m)
	}
	b.wantFail("POST", "/git/github/start", `{"organisation":"a/../b"}`, 400, "organisation_invalid")

	var out struct{ Item account }
	if c := b.call("POST", "/git/github/finish", `{"code":"goodcode123","state":"`+state+`"}`, &out); c != 200 {
		t.Fatal(c)
	}
	a := out.Item
	if !a.App || a.Installed || a.Login != "acme" || a.ManageURL != "https://github.com/apps/gocker-abc/installations/new" {
		t.Fatalf("%+v", a)
	}
	var sealed string
	if b.scan(&sealed, `SELECT token_enc FROM git_accounts`); strings.Contains(sealed, "PRIVATE") || sealed == "" {
		t.Error("the key is not sealed")
	}
	b.wantFail("GET", "/git/accounts/"+a.ID+"/repos", "", 409, "github_unfinished")
	if got := b.refreshed(""); got != "" || b.accounts()[0].Installed {
		t.Errorf("finished without an installation: %q", got)
	}
	b.gh.set(func() { f.list = []any{installation(77, "acme")} })
	if got := b.refreshed("99"); got != "" { // somebody else's number opens nothing
		t.Errorf("connected %q", got)
	}
	if got := b.refreshed("77"); got != a.ID {
		t.Errorf("connected %q", got)
	}
	if a = b.accounts()[0]; !a.Installed || a.ManageURL != "https://github.com/settings/installations/77" || a.LastError != "" {
		t.Fatalf("%+v", a)
	}
	var repos struct{ Items []remoteRepo }
	if c := b.call("GET", "/git/accounts/"+a.ID+"/repos", "", &repos); c != 200 || len(repos.Items) != 2 || repos.Items[0].FullName != "acme/blog" {
		t.Fatalf("%d %+v", c, repos)
	}
	if c := b.call("POST", "/repos", `{"accountId":"`+a.ID+`","fullName":"acme/blog"}`, nil); c != 200 {
		t.Fatal(c)
	}
	if f.made != 1 {
		t.Errorf("asked for access %d times", f.made)
	}
	b.sleep(56 * time.Minute)
	if c := b.call("GET", "/git/accounts/"+a.ID+"/repos", "", nil); c != 200 || f.made != 2 {
		t.Errorf("after an hour: %d, asked %d times", c, f.made)
	}
}

func TestConnectOnGitHubRefusals(t *testing.T) {
	b, f := withApp(t)
	_, state, _ := b.start(`{}`, "")
	finish := func(code, state string) string { return `{"code":"` + code + `","state":"` + state + `"}` }
	b.wantFail("POST", "/git/github/finish", finish("goodcode123", "made-up"), 400, "github_start_unknown")
	b.wantFail("POST", "/git/github/finish", finish("../../user", state), 400, "github_start_unknown")
	_, state, _ = b.start(`{}`, "")
	b.user = &core.Principal{UserID: "user_2", RoleID: core.RoleAdmin, Caps: []core.Cap{core.CapAll}}
	b.wantFail("POST", "/git/github/finish", finish("goodcode123", state), 400, "github_start_unknown") // prepared by somebody else
	b.user = owner
	b.sleep(61 * time.Minute)
	b.wantFail("POST", "/git/github/finish", finish("goodcode123", state), 400, "github_start_unknown")
	_, state, _ = b.start(`{}`, "")
	b.wantFail("POST", "/git/github/finish", finish("wrongcode123", state), 400, "github_start_unknown")
	b.wantFail("POST", "/git/github/finish", finish("goodcode123", state), 400, "github_start_unknown") // the word works once
	_, state, _ = b.start(`{}`, "")
	b.gh.set(func() { f.pem = "nonsense" })
	b.wantFail("POST", "/git/github/finish", finish("goodcode123", state), 503, "github_unexpected")
	if n := len(b.accounts()); n != 0 {
		t.Errorf("%d accounts", n)
	}
	b.user = &core.Principal{UserID: "user_3", RoleID: core.RoleViewer}
	for _, p := range []string{"start", "finish", "refresh"} {
		b.wantFail("POST", "/git/github/"+p, `{}`, 403, "forbidden")
	}
}

func TestAccessTakenAway(t *testing.T) {
	b, f := withApp(t)
	a := f.approve()
	list := "/git/accounts/" + a.ID + "/repos"
	if c := b.call("GET", list, "", nil); c != 200 {
		t.Fatal(c)
	}
	// GitHub ends the access early: the next request gets a new one.
	b.gh.set(func() { b.gh.access = map[string]bool{} })
	b.wantFail("GET", list, "", 409, "github_token_rejected")
	if c := b.call("GET", list, "", nil); c != 200 || b.accounts()[0].LastError != "" {
		t.Errorf("%d %+v", c, b.accounts())
	}
	// A repository that was not chosen.
	if text := b.wantFail("POST", "/repos", `{"accountId":"`+a.ID+`","fullName":"acme/other"}`, 409, "github_not_found"); strings.Contains(text.EN, "token") {
		t.Errorf("speaks of a token: %s", text.EN)
	}
	// Uninstalled on GitHub.
	b.gh.set(func() { f.list, b.gh.access = nil, map[string]bool{} })
	b.wantFail("GET", list, "", 409, "github_token_rejected")
	b.wantFail("GET", list, "", 409, "github_removed")
	b.refreshed("")
	if got := b.accounts()[0]; got.Installed || got.LastError == "" || got.ManageURL != "https://github.com/apps/gocker-abc/installations/new" {
		t.Errorf("%+v", got)
	}
	// Chosen again.
	b.gh.set(func() { f.list = []any{installation(77, "acme")} })
	b.refreshed("77")
	if c := b.call("GET", list, "", nil); c != 200 || b.accounts()[0].LastError != "" {
		t.Errorf("%d %+v", c, b.accounts())
	}
	// The app itself was deleted.
	b.gh.set(func() { f.deleted, b.gh.access = true, map[string]bool{} })
	b.wantFail("GET", list, "", 409, "github_token_rejected")
	b.wantFail("GET", list, "", 409, "github_removed")
}

func TestDisconnectApp(t *testing.T) {
	b, f := withApp(t)
	a := f.approve()
	// A token never takes the place of an app, not even for the same login.
	b.exec(`UPDATE git_accounts SET last_error='broken'`)
	b.wantFail("POST", "/git/accounts", `{"provider":"github","token":"`+testToken+`","accountId":"`+a.ID+`"}`, 404, "not_found")
	if c := b.call("POST", "/git/accounts", `{"provider":"github","token":"`+testToken+`"}`, nil); c != 200 || len(b.accounts()) != 2 {
		t.Fatalf("%d %+v", c, b.accounts())
	}
	var out struct{ Left string }
	if c := b.call("DELETE", "/git/accounts/"+a.ID, "", &out); c != 200 || out.Left != "https://github.com/settings/apps/gocker-abc/advanced" {
		t.Errorf("%d %q", c, out.Left)
	}
	if len(f.dropped) != 1 || f.dropped[0] != "/app/installations/77" || len(b.accounts()) != 1 {
		t.Errorf("%v %+v", f.dropped, b.accounts())
	}
	s, app := b.s, ghApp{}
	if got := s.removeApp(t.Context(), app, "gocker-abc", "https://github.com/organizations/acme/settings/installations/77"); got != "https://github.com/organizations/acme/settings/apps/gocker-abc/advanced" {
		t.Error(got)
	}
	if got := s.removeApp(t.Context(), app, "gocker-abc", ""); got != "https://github.com/apps/gocker-abc" {
		t.Error(got)
	}
}
