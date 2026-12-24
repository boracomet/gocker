package gitsrc

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// TestRealForge fills a real Gitea or GitLab with requests and reads them as the previews do. The token belongs to an
// administrator who may act for others:
//
//	GOCKER_FORGE_TEST=gitea GOCKER_FORGE_URL=http://127.0.0.1:3000 GOCKER_FORGE_TOKEN=… go test -run TestRealForge ./internal/gitsrc/
func TestRealForge(t *testing.T) {
	kind, base, token := os.Getenv("GOCKER_FORGE_TEST"), os.Getenv("GOCKER_FORGE_URL"), os.Getenv("GOCKER_FORGE_TOKEN")
	if kind == "" {
		t.Skip("set GOCKER_FORGE_TEST, GOCKER_FORGE_URL and GOCKER_FORGE_TOKEN to use a server for tests")
	}
	to, err := url.Parse(base)
	if err != nil {
		t.Fatal(err)
	}
	type m = map[string]any
	try := func(as, method, path string, body any) (out m, code int, text string) {
		t.Helper()
		raw, _ := json.Marshal(body)
		req, err := http.NewRequest(method, base+path, bytes.NewReader(raw))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+token)
		if as != "" {
			req.Header.Set("Sudo", as)
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		answer, _ := io.ReadAll(res.Body)
		_ = json.Unmarshal(answer, &out)
		return out, res.StatusCode, string(answer)
	}
	do := func(as, method, path string, body any) m {
		t.Helper()
		out, code, text := try(as, method, path, body)
		if code >= 300 {
			t.Fatalf("%s %s: %d %.300s", method, path, code, text)
		}
		return out
	}
	num := func(v any) int { f, _ := v.(float64); return int(f) }

	const name = "gocker-shop"
	guest := m{"username": "gocker-guest", "name": "Guest", "email": "guest@example.com", "password": fmt.Sprintf("Kx-%d-vR", time.Now().UnixNano())}
	var owner string
	var request func(as, branch, into string) int // makes a branch with one page, and a request for it
	var shut, erase func(n int)
	switch kind {
	case providerGitea:
		owner, _ = do("", "GET", "/api/v1/user", nil)["login"].(string)
		guest["must_change_password"] = false
		do("", "POST", "/api/v1/admin/users", guest)
		do("", "POST", "/api/v1/user/repos", m{"name": name, "auto_init": true, "default_branch": "main"})
		repo := "/api/v1/repos/" + owner + "/" + name
		do("", "POST", repo+"/branches", m{"new_branch_name": "other", "old_branch_name": "main"})
		request = func(as, branch, into string) int {
			at, head := repo, branch
			if as != "" {
				do(as, "POST", repo+"/forks", m{})
				at, head = "/api/v1/repos/"+as+"/"+name, as+":"+branch
				for range 50 {
					if _, code, _ := try(as, "GET", at+"/branches/main", nil); code == 200 {
						break
					}
					time.Sleep(200 * time.Millisecond)
				}
			}
			do(as, "POST", at+"/contents/"+branch+".html", m{"content": base64.StdEncoding.EncodeToString([]byte(branch)), "message": branch, "new_branch": branch, "branch": "main"})
			return num(do(as, "POST", repo+"/pulls", m{"title": "Page " + branch, "head": head, "base": into})["number"])
		}
		shut = func(n int) { do("", "PATCH", fmt.Sprintf("%s/pulls/%d", repo, n), m{"state": "closed"}) }
		erase = func(n int) { do("", "DELETE", fmt.Sprintf("%s/issues/%d", repo, n), nil) }
	case providerGitLab:
		owner, _ = do("", "GET", "/api/v4/user", nil)["username"].(string)
		guest["skip_confirmation"] = true
		do("", "POST", "/api/v4/users", guest)
		id := num(do("", "POST", "/api/v4/projects", m{"name": name, "initialize_with_readme": true, "default_branch": "main", "visibility": "public"})["id"])
		repo := fmt.Sprintf("/api/v4/projects/%d", id)
		do("", "POST", repo+"/repository/branches?branch=other&ref=main", nil)
		request = func(as, branch, into string) int {
			at := repo
			if as != "" {
				at = fmt.Sprintf("/api/v4/projects/%d", num(do(as, "POST", repo+"/fork", m{})["id"]))
				for range 120 {
					if _, code, _ := try(as, "GET", at+"/repository/branches/main", nil); code == 200 {
						break
					}
					time.Sleep(500 * time.Millisecond)
				}
			}
			do(as, "POST", at+"/repository/commits", m{"branch": branch, "start_branch": "main", "commit_message": branch, "actions": []m{{"action": "create", "file_path": branch + ".html", "content": branch}}})
			return num(do(as, "POST", at+"/merge_requests", m{"title": "Page " + branch, "source_branch": branch, "target_branch": into, "target_project_id": id})["iid"])
		}
		shut = func(n int) {
			do("", "PUT", fmt.Sprintf("%s/merge_requests/%d", repo, n), m{"state_event": "close"})
		}
		erase = func(n int) { do("", "DELETE", fmt.Sprintf("%s/merge_requests/%d", repo, n), nil) }
	default:
		t.Fatalf("%q is no server for this test", kind)
	}
	blue, green := request("", "blue", "main"), request("", "green", "other")
	fork, closed, gone := request("gocker-guest", "evil", "main"), request("", "old", "main"), request("", "gone", "main")
	shut(closed)
	erase(gone)

	b, ctx := newBench(t), context.Background()
	srv := httptest.NewTLSServer(httputil.NewSingleHostReverseProxy(to)) // accounts are only for encrypted addresses
	defer srv.Close()
	ca := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}), 0o600); err != nil {
		t.Fatal(err)
	}
	b.s.git = newGitHost(srv.Client().Transport, true, nil)
	b.s.git.env = []string{"GIT_SSL_CAINFO=" + ca}
	var acc struct{ Item account }
	if c := b.call("POST", "/git/accounts", fmt.Sprintf(`{"provider":%q,"baseUrl":%q,"token":%q}`, kind, srv.URL, token), &acc); c != 200 || acc.Item.Login != owner {
		t.Fatalf("%d %+v", c, acc.Item)
	}
	var list struct{ Items []remoteRepo }
	if b.call("GET", "/git/accounts/"+acc.Item.ID+"/repos", "", &list); !slices.ContainsFunc(list.Items, func(r remoteRepo) bool { return r.FullName == owner+"/"+name }) {
		t.Errorf("the list of repositories: %+v", list.Items)
	}
	var repo struct{ Item repoView }
	if c := b.call("POST", "/repos", `{"accountId":"`+acc.Item.ID+`","fullName":"`+owner+"/"+name+`"}`, &repo); c != 200 || repo.Item.DefaultBranch != "main" {
		t.Fatalf("%d %+v", c, repo.Item)
	}
	got, err := b.s.ChangeRequests(ctx, repo.Item.ID)
	if err != nil || got.Foreign != 1 || len(got.Open) != 2 {
		t.Fatalf("%+v %v", got, err)
	}
	if one := got.Open[0]; one.Number != green || one.Branch != "green" || one.Into != "other" || one.Title != "Page green" {
		t.Errorf("%+v", one)
	}
	if one := got.Open[1]; one.Number != blue || one.Branch != "blue" || one.Into != "main" || !strings.HasSuffix(one.URL, fmt.Sprint("/", blue)) {
		t.Errorf("%+v", one)
	}
	for n, want := range map[int]bool{blue: true, green: true, fork: false, closed: false, gone: false, gone + 100: false} {
		if open, err := b.s.ChangeOpen(ctx, repo.Item.ID, n); err != nil || open != want {
			t.Errorf("request %d: %v %v", n, open, err)
		}
	}
	dir := t.TempDir()
	c, err := b.s.Checkout(ctx, repo.Item.ID, "blue", "", dir, io.Discard)
	if text, _ := os.ReadFile(filepath.Join(dir, "blue.html")); err != nil || string(text) != "blue" || c.Message != "blue" {
		t.Errorf("%+v %q %v", c, text, err)
	}
}

// TestRealGitHub reads the pull requests of a busy public repository. The token may be one that can only read:
//
//	GOCKER_GITHUB_TEST=$GITHUB_TOKEN go test -run TestRealGitHub ./internal/gitsrc/
func TestRealGitHub(t *testing.T) {
	token := os.Getenv("GOCKER_GITHUB_TEST")
	if token == "" {
		t.Skip("set GOCKER_GITHUB_TEST to a token for GitHub")
	}
	const name = "actions/checkout"
	ask := func(path string, out any) {
		t.Helper()
		req, _ := http.NewRequest("GET", "https://api.github.com"+path, nil)
		req.Header.Set("Authorization", "Bearer "+token)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		if err := json.NewDecoder(res.Body).Decode(out); err != nil || res.StatusCode != 200 {
			t.Fatalf("%s: %s %v", path, res.Status, err)
		}
	}
	var there struct{ ID int64 }
	ask("/repos/"+name, &there)
	var first []struct{ Number int }
	ask("/repos/"+name+"/pulls?state=closed&per_page=1", &first)
	var open []struct{ Number int }
	for page := 1; page <= maxChangePages; page++ {
		var more []struct{ Number int }
		ask(fmt.Sprintf("/repos/%s/pulls?state=open&per_page=100&page=%d", name, page), &more)
		if open = append(open, more...); len(more) < 100 {
			break
		}
	}

	b, ctx := newBench(t), context.Background()
	repo := b.connect() // with the pretended GitHub: the token of a workflow belongs to nobody, so it cannot be an account
	b.exec("UPDATE repos SET full_name = ?, remote_id = ? WHERE id = ?", name, fmt.Sprint(there.ID), repo)
	b.s.gh = newGitHub("https://api.github.com", roundTrip(func(r *http.Request) (*http.Response, error) {
		r = r.Clone(r.Context())
		r.Header.Set("Authorization", "Bearer "+token)
		return http.DefaultTransport.RoundTrip(r)
	}), time.Now)
	got, err := b.s.ChangeRequests(ctx, repo)
	if sum := got.Foreign + len(got.Open); err != nil || sum < len(open)-3 || sum > len(open)+3 || sum == 0 { // somebody may open or close one meanwhile
		t.Fatalf("%d and %d of %d, %v", len(got.Open), got.Foreign, len(open), err)
	}
	t.Logf("%d from the repository itself, %d from copies", len(got.Open), got.Foreign)
	for _, one := range got.Open {
		if one.Number == 0 || one.Title == "" || one.Branch == "" || one.Into == "" || !strings.HasPrefix(one.URL, "https://github.com/"+name+"/pull/") {
			t.Errorf("%+v", one)
		}
	}
	if len(got.Open) > 0 {
		if is, err := b.s.ChangeOpen(ctx, repo, got.Open[len(got.Open)-1].Number); err != nil || !is {
			t.Errorf("an open one: %v %v", is, err)
		}
	}
	for _, n := range []int{first[0].Number, 99999999} {
		if is, err := b.s.ChangeOpen(ctx, repo, n); err != nil || is {
			t.Errorf("%d: %v %v", n, is, err)
		}
	}
}

// TestRealParts downloads public repositories with submodules or large files and looks whether everything came along:
//
//	GOCKER_PARTS_TEST="https://github.com/owner/name https://gitlab.com/owner/name" go test -v -run TestRealParts ./internal/gitsrc/
func TestRealParts(t *testing.T) {
	list := strings.Fields(os.Getenv("GOCKER_PARTS_TEST"))
	if len(list) == 0 {
		t.Skip("set GOCKER_PARTS_TEST to the addresses of public repositories")
	}
	b := newBench(t)
	real := New(Options{Store: b.db, Audit: b.db})
	b.s.gh, b.s.git, b.s.largeDir = real.gh, real.git, t.TempDir()
	for _, address := range list {
		var out struct{ Item repoView }
		if c := b.call("POST", "/repos", fmt.Sprintf(`{"cloneUrl":%q}`, address), &out); c != 200 {
			t.Errorf("%s: %d", address, c)
			continue
		}
		var log bytes.Buffer
		dir := t.TempDir()
		if _, err := b.s.Checkout(t.Context(), out.Item.ID, "", "", dir, &log); err != nil {
			t.Errorf("%s: %v\n%s", address, err, &log)
			continue
		}
		files, size := 0, int64(0)
		var names []string
		_ = filepath.WalkDir(dir, func(p string, d os.DirEntry, _ error) error {
			if fi, err := d.Info(); err == nil && fi.Mode().IsRegular() {
				rel, _ := filepath.Rel(dir, p)
				files, size, names = files+1, size+fi.Size(), append(names, filepath.ToSlash(rel))
			}
			return nil
		})
		if left := pointersIn(dir, names); len(left) > 0 || strings.Contains(log.String(), "Note:") {
			t.Errorf("%s: %d placeholders are left", address, len(left))
		}
		t.Logf("%s: %d files, %d bytes\n%s", address, files, size, &log)
	}
}
