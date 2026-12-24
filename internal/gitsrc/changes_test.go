package gitsrc

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/boracomet/gocker/internal/core"
)

func pull(n int, state, branch string, from any) gin.H {
	return gin.H{"number": n, "title": fmt.Sprintf("Change %d\nmore", n), "html_url": fmt.Sprintf("https://github.com/acme/blog/pull/%d", n), "state": state,
		"head": gin.H{"ref": branch, "repo": from}, "base": gin.H{"ref": "main", "repo": gin.H{"id": 101}}}
}

func TestPullRequestsOnGitHub(t *testing.T) {
	b, ctx := newBench(t), context.Background()
	repo := b.connect()
	here, base, status := gin.H{"id": 101}, 101, 200
	b.gh.set(func() {
		b.gh.override = func(w http.ResponseWriter, r *http.Request) bool {
			var out any
			switch {
			case r.URL.Path == "/repos/acme/blog/pulls" && r.URL.Query().Get("page") == "1":
				w.Header().Set("Link", `<https://api.github.com/x?page=2>; rel="next"`)
				evil := pull(8, "open", "main", here)
				evil["html_url"] = "javascript:alert(1)"
				out = []any{pull(9, "open", "door", here), evil, pull(7, "open", "main", gin.H{"id": 555}), pull(6, "open", "gone", nil), pull(5, "open", "-x..y", here)}
			case r.URL.Path == "/repos/acme/blog/pulls":
				last := pull(3, "open", "old", here)
				last["base"] = gin.H{"ref": "main", "repo": gin.H{"id": base}}
				out = []any{pull(9, "open", "door", here), last}
			case r.URL.Path == "/repos/acme/blog/pulls/9":
				out = pull(9, "open", "door", here)
			case r.URL.Path == "/repos/acme/blog/pulls/4":
				out = pull(4, "closed", "x", here)
			default:
				return false
			}
			if status != 200 {
				w.WriteHeader(status)
				out = gin.H{"message": "Resource not accessible by personal access token"}
			}
			_ = json.NewEncoder(w).Encode(out)
			return true
		}
	})
	got, err := b.s.ChangeRequests(ctx, repo)
	want := []core.ChangeRequest{
		{Number: 9, Title: "Change 9", URL: "https://github.com/acme/blog/pull/9", Branch: "door", Into: "main"},
		{Number: 8, Title: "Change 8", Branch: "main", Into: "main"},
		{Number: 3, Title: "Change 3", URL: "https://github.com/acme/blog/pull/3", Branch: "old", Into: "main"},
	}
	if err != nil || got.Foreign != 2 || !slices.Equal(got.Open, want) {
		t.Errorf("%+v %v", got, err)
	}
	for n, want := range map[int]bool{9: true, 4: false, 77: false} {
		if open, err := b.s.ChangeOpen(ctx, repo, n); err != nil || open != want {
			t.Errorf("%d: %v %v", n, open, err)
		}
	}
	b.gh.set(func() { base = 202 }) // the name belongs to somebody else now
	if _, err := b.s.ChangeRequests(ctx, repo); code(err) != "repo_replaced" {
		t.Error(err)
	}
	b.gh.set(func() { base, status = 101, 403 })
	if _, err := b.s.ChangeRequests(ctx, repo); code(err) != "github_permission" {
		t.Error(err)
	}
	b.exec(`UPDATE repos SET account_id = NULL WHERE id = ?`, repo)
	if _, err := b.s.ChangeRequests(ctx, repo); code(err) != "no_change_requests" {
		t.Error(err)
	}
}

func TestRequestsOnOtherServers(t *testing.T) {
	for _, kind := range []string{providerGitLab, providerGitea, providerGHE} {
		t.Run(kind, func(t *testing.T) {
			b, ctx := newBench(t), context.Background()
			s := newSite(t, b, kind)
			path, one, elsewhere := "/repos/acme/blog/pulls", pull(9, "open", "door", gin.H{"id": 7}), pull(8, "open", "main", gin.H{"id": 9})
			one["base"], elsewhere["base"] = gin.H{"ref": "main", "repo": gin.H{"id": 7}}, gin.H{"ref": "main", "repo": gin.H{"id": 7}}
			if kind == providerGitLab {
				path = "/projects/7/merge_requests"
				one = gin.H{"id": 900, "iid": 9, "title": "Change 9", "web_url": "https://github.com/acme/blog/pull/9", "state": "opened", "source_branch": "door", "target_branch": "main", "source_project_id": 7, "target_project_id": 7}
				elsewhere = gin.H{"id": 800, "iid": 8, "state": "opened", "source_branch": "main", "target_branch": "main", "source_project_id": 9, "target_project_id": 7}
			}
			s.more = map[string]any{path: []any{one, elsewhere}, path + "/9": one, path + "/8": elsewhere}
			var acc struct{ Item account }
			b.call("POST", "/git/accounts", fmt.Sprintf(`{"provider":%q,"baseUrl":%q,"token":"tok-1"}`, kind, s.url), &acc)
			var repo struct{ Item repoView }
			if c := b.call("POST", "/repos", `{"accountId":"`+acc.Item.ID+`","fullName":"acme/blog"}`, &repo); c != 200 {
				t.Fatal(c)
			}
			got, err := b.s.ChangeRequests(ctx, repo.Item.ID)
			if err != nil || got.Foreign != 1 || len(got.Open) != 1 || got.Open[0] != (core.ChangeRequest{Number: 9, Title: "Change 9", URL: "https://github.com/acme/blog/pull/9", Branch: "door", Into: "main"}) {
				t.Errorf("%+v %v", got, err)
			}
			for n, want := range map[int]bool{9: true, 8: false, 77: false} { // 8 is from elsewhere, 77 was deleted
				if open, err := b.s.ChangeOpen(ctx, repo.Item.ID, n); err != nil || open != want {
					t.Errorf("%d: %v %v", n, open, err)
				}
			}
		})
	}
}

// When a request is closed, its branch often goes at once. That is no problem of the repository.
func TestBranchOfAPreviewIsGone(t *testing.T) {
	b := newBench(t)
	repo := b.connect()
	b.app("app_live", repo, "main", true, core.StateRunning)
	b.app("app_view", repo, "door", true, core.StateRunning)
	problem := func() (s string) {
		b.rounds(1)
		b.scan(&s, `SELECT last_error FROM repos WHERE id = ?`, repo)
		return s
	}
	if problem() == "" {
		t.Error("an app without its branch is a problem")
	}
	b.exec(`UPDATE apps SET preview = '{"of":"app_live","number":9}' WHERE id = 'app_view'`)
	if p := problem(); p != "" {
		t.Error(p)
	}
}
