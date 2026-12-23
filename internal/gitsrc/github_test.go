package gitsrc

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/boracomet/gocker/internal/core"
)

func TestGitHubErrors(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	h := func(kv ...string) http.Header {
		out := http.Header{}
		for i := 0; i < len(kv); i += 2 {
			out.Set(kv[i], kv[i+1])
		}
		return out
	}
	cases := []struct {
		name   string
		status int
		h      http.Header
		body   string
		need   need
		want   string
		says   string
		until  time.Duration
	}{
		{"expired token", 401, h(), `{"message":"Bad credentials"}`, needMetadata, "github_token_rejected", "expired", 0},
		{"no contents permission", 403, h(), `{"message":"Resource not accessible by personal access token"}`, needContents, "github_permission", "Contents", 0},
		{"no webhook permission", 403, h(), ``, needWebhooks, "github_permission", "Webhooks", 0},
		{"sso", 403, h("X-GitHub-SSO", "required; url=https://x"), ``, needContents, "github_sso", "SSO", 0},
		{"primary limit", 403, h("X-RateLimit-Remaining", "0", "X-RateLimit-Reset", "1800000600"), ``, needContents, "github_rate_limited", "10 minutes", 10 * time.Minute},
		{"secondary limit", 429, h("Retry-After", "120"), ``, needContents, "github_rate_limited", "2 minutes", 2 * time.Minute},
		{"limit without headers", 403, h(), `{"message":"You have exceeded a secondary rate limit"}`, needContents, "github_rate_limited", "in a minute", time.Minute},
		{"absurd reset", 429, h("X-RateLimit-Remaining", "0", "X-RateLimit-Reset", "99999999999"), ``, needContents, "github_rate_limited", "", 24 * time.Hour},
		{"missing", 404, h(), `{}`, needContents, "github_not_found", "", 0},
		{"empty", 409, h(), `{"message":"Git Repository is empty."}`, needContents, "repo_empty", "", 0},
		{"down", 502, h(), `<html>`, needContents, "github_unreachable", "", 0},
	}
	for _, c := range cases {
		err := githubError(c.status, c.h, []byte(c.body), c.need, testToken, now)
		text := asText(err)
		if code(err) != c.want || !strings.Contains(text.EN, c.says) || text.TR == "" || apiStatus(err) != c.status {
			t.Errorf("%s: %v", c.name, err)
		}
		if u := retryAfter(err); (c.until == 0) != u.IsZero() || (c.until > 0 && !u.Equal(now.Add(c.until))) {
			t.Errorf("%s: retry at %v", c.name, u)
		}
		// 401 and 403 mean "sign in" and "your role" to the panel's pages; GitHub's must not be passed on.
		if s := err.(*core.Error).Status; s == 401 || s == 403 {
			t.Errorf("%s: answers %d", c.name, s)
		}
	}
}

func TestTokenStaysOnGitHub(t *testing.T) {
	b := newBench(t)
	leaked := false
	other := func(w http.ResponseWriter, r *http.Request) bool {
		http.Redirect(w, r, b.gh.files.URL+"/steal", http.StatusFound)
		return true
	}
	b.gh.set(func() { b.gh.override = other })
	if _, _, err := b.s.gh.user(context.Background(), testToken); code(err) != "github_unreachable" {
		t.Errorf("an API answer led to another host: %v", err)
	}
	b.gh.set(func() { b.gh.override = nil; b.gh.tarball = []byte("data") })
	body, err := b.s.gh.archive(context.Background(), testToken, "acme/blog", shaA)
	if err != nil {
		t.Fatal(err)
	}
	_ = body.Close()
	b.gh.set(func() {
		for _, a := range b.gh.fileAuth {
			leaked = leaked || a != ""
		}
		if len(b.gh.fileAuth) != 1 {
			t.Errorf("download host saw %d requests", len(b.gh.fileAuth))
		}
	})
	if leaked {
		t.Error("the token was sent to the download host")
	}
}

func TestAccounts(t *testing.T) {
	b := newBench(t)
	b.wantFail("POST", "/git/accounts", `{"provider":"gitlab","token":"`+testToken+`"}`, 400, "provider_unknown")
	b.wantFail("POST", "/git/accounts", `{"provider":"github","token":"short"}`, 400, "token_invalid")
	b.wantFail("POST", "/git/accounts", `{"provider":"github","token":"ghp_wrongwrongwrongwrong"}`, 400, "token_rejected")

	var out struct {
		Item     account
		Warnings []core.Text
	}
	if c := b.call("POST", "/git/accounts", `{"provider":"github","token":"`+testToken+`"}`, &out); c != 200 || out.Item.Login != "acme" || out.Item.Name != "Acme Ltd" || out.Warnings == nil || len(out.Warnings) != 0 {
		t.Fatalf("%d %+v", c, out)
	}
	first := out.Item.ID
	var sealed string
	b.scan(&sealed, `SELECT token_enc FROM git_accounts`)
	if strings.Contains(sealed, "TESTTOKEN") {
		t.Fatal("the token is stored in plain text")
	}
	if got, err := b.s.accountToken(context.Background(), first); err != nil || got != testToken {
		t.Fatalf("token %q, %v", got, err)
	}
	// A new token for the same person replaces the old one and keeps the ID, so repositories stay connected.
	b.exec(`UPDATE git_accounts SET last_error='{"en":"x","tr":"y"}'`)
	if b.call("POST", "/git/accounts", `{"provider":"github","token":"`+testToken+`"}`, &out); out.Item.ID != first {
		t.Error("the same account was added twice")
	}
	var list struct{ Items []account }
	if b.call("GET", "/git/accounts", "", &list); len(list.Items) != 1 || list.Items[0].LastError != "" || list.Items[0].LastOKAt == 0 {
		t.Errorf("%+v", list)
	}
	b.wantFail("DELETE", "/git/accounts/git_none", "", 404, "not_found")
	var n int
	if b.scan(&n, `SELECT COUNT(*) FROM audit_log WHERE action LIKE 'git.account.%' AND detail NOT LIKE '%TOKEN%'`); n != 2 {
		t.Errorf("%d audit entries", n)
	}
}

func TestTokenWarnings(t *testing.T) {
	now := time.Date(2026, 5, 1, 0, 0, 0, 0, time.UTC)
	cases := []struct {
		name string
		h    http.Header
		says []string
	}{
		{"fine-grained", http.Header{}, nil},
		{"fine-grained, ends soon", http.Header{"Github-Authentication-Token-Expiration": {"2026-05-20 10:00:00 UTC"}}, []string{"2026-05-20"}},
		{"ends later", http.Header{"Github-Authentication-Token-Expiration": {"2027-05-20 10:00:00 +0000"}}, nil},
		{"classic wide", http.Header{"X-Oauth-Scopes": {"repo, admin:org"}}, []string{"repo, admin:org"}},
		{"classic without scopes", http.Header{"X-Oauth-Scopes": {""}}, []string{"private"}},
	}
	for _, c := range cases {
		got := tokenWarnings(c.h, now)
		if len(got) != len(c.says) {
			t.Errorf("%s: %v", c.name, got)
			continue
		}
		for i, s := range c.says {
			if !strings.Contains(got[i].EN, s) || got[i].TR == "" {
				t.Errorf("%s: %v", c.name, got[i])
			}
		}
	}
}

func TestAccountRepos(t *testing.T) {
	b := newBench(t)
	id := b.connect()
	b.gh.set(func() { b.gh.repos = []string{"acme/blog", "acme/shop", "acme/blog-api"} })
	var acc string
	b.scan(&acc, `SELECT id FROM git_accounts`)
	var out struct {
		Items    []remoteRepo
		NextPage int
	}
	if b.call("GET", "/git/accounts/"+acc+"/repos", "", &out); len(out.Items) != 1 || out.NextPage != 2 || out.Items[0].ConnectedID != id || out.Items[0].PushedAt == 0 {
		t.Errorf("first page: %+v", out)
	}
	if b.call("GET", "/git/accounts/"+acc+"/repos?q=BLOG", "", &out); len(out.Items) != 2 || out.NextPage != 0 || out.Items[1].ConnectedID != "" {
		t.Errorf("search: %+v", out)
	}
	// Someone who may connect repositories but not see this one does not learn its ID.
	b.user = &core.Principal{UserID: "u2", RoleID: "role_x", Caps: []core.Cap{core.CapReposManage}}
	if b.call("GET", "/git/accounts/"+acc+"/repos", "", &out); out.Items[0].ConnectedID != "" {
		t.Error("a hidden repository's ID was shown")
	}
	b.wantFail("GET", "/git/accounts/"+acc+"/repos?page=-1", "", 400, "page_invalid")
	b.wantFail("GET", "/git/accounts/none/repos", "", 404, "not_found")
}
