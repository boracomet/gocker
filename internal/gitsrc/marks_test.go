package gitsrc

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/boracomet/gocker/internal/core"
)

// heard collects what a Git server is told about commits.
type heard struct {
	path   string
	body   map[string]any
	status int // what it answers
	list   []string
}

func (h *heard) take(w http.ResponseWriter, r *http.Request) {
	h.path, h.body = r.URL.EscapedPath(), nil
	_ = json.NewDecoder(r.Body).Decode(&h.body)
	h.list = append(h.list, fmt.Sprint(h.body["state"]))
	w.WriteHeader(h.status)
	_, _ = io.WriteString(w, `{"message":"no"}`)
}

func (h *heard) onGitHub(b *bench) {
	old := b.gh.override
	b.gh.set(func() {
		b.gh.override = func(w http.ResponseWriter, r *http.Request) bool {
			if r.Method == http.MethodPost && strings.Contains(r.URL.Path, "/statuses/") {
				h.take(w, r)
				return true
			}
			return old != nil && old(w, r)
		}
	})
}

func (b *bench) markRepo(id string) (m marksInfo) {
	b.t.Helper()
	var out struct{ Marks marksInfo }
	if c := b.call("GET", "/repos/"+id, "", &out); c != 200 {
		b.t.Fatal(c)
	}
	return out.Marks
}

func (b *bench) waitingRows() (n int) { b.scan(&n, `SELECT COUNT(*) FROM commit_marks`); return n }

func TestMarksOnCommits(t *testing.T) {
	b, ctx, h := newBench(t), t.Context(), &heard{status: 201}
	repo := b.connect()
	h.onGitHub(b)
	m := core.CommitMark{SHA: shaA, Name: "gocker/blog", State: core.MarkPending, Note: "Version #1 is on its way"}
	if b.s.MarkCommit(ctx, repo, m); b.waitingRows() != 0 {
		t.Fatal("nobody turned it on")
	}
	if c := b.call("PATCH", "/repos/"+repo, `{"marks":true}`, nil); c != 200 {
		t.Fatal(c)
	}
	if i := b.markRepo(repo); !i.On || !i.Possible || i.AllowURL != "" || i.Need == "" {
		t.Errorf("%+v", i)
	}

	// GitHub is away. The newest word is told when it is back, and only that one.
	h.status = 502
	b.s.MarkCommit(ctx, repo, m)
	if wait := b.s.sendMarks(ctx); wait <= 0 || wait > markPause || b.waitingRows() != 1 || b.markRepo(repo).Problem.IsZero() {
		t.Fatalf("%v, %d rows", wait, b.waitingRows())
	}
	if b.s.sendMarks(ctx); len(h.list) != 1 {
		t.Errorf("asked again at once: %v", h.list)
	}
	m.State, m.URL = core.MarkGood, "https://blog.example.com"
	b.s.MarkCommit(ctx, repo, m)
	h.status = 201
	if wait := b.s.sendMarks(ctx); wait != 0 || b.waitingRows() != 0 || !b.markRepo(repo).Problem.IsZero() {
		t.Fatalf("%v, %d rows", wait, b.waitingRows())
	}
	if fmt.Sprint(h.list) != "[pending success]" || h.path != "/repos/acme/blog/statuses/"+shaA || h.body["context"] != "gocker/blog" || h.body["target_url"] != m.URL || h.body["description"] != m.Note {
		t.Errorf("%v %s %v", h.list, h.path, h.body)
	}

	// A refusal is shown and not repeated.
	h.status = 403
	b.s.MarkCommit(ctx, repo, m)
	if wait := b.s.sendMarks(ctx); wait != 0 || b.waitingRows() != 0 || !strings.Contains(b.markRepo(repo).Problem.EN, "Commit statuses") {
		t.Errorf("%v %+v", wait, b.markRepo(repo))
	}

	// What nobody could be told for a day is forgotten, and so is everything when it is turned off.
	h.status, h.list = 502, nil
	b.s.MarkCommit(ctx, repo, m)
	b.sleep(markAge + time.Minute)
	if wait := b.s.sendMarks(ctx); wait != 0 || len(h.list) != 0 {
		t.Errorf("%v %v", wait, h.list)
	}
	b.s.MarkCommit(ctx, repo, m)
	if c := b.call("PATCH", "/repos/"+repo, `{"marks":false}`, nil); c != 200 || b.waitingRows() != 0 || b.markRepo(repo).On {
		t.Error(c, b.waitingRows())
	}
}

func TestMarksNeedAnAccount(t *testing.T) {
	b := newBench(t)
	b.exec(`INSERT INTO repos (id, provider, full_name, clone_url, default_branch, created_at) VALUES ('repo_x','git','ada/x','https://example.com/x','main',1)`)
	b.wantFail("PATCH", "/repos/repo_x", `{"marks":true}`, 409, "no_commit_marks")
	if b.markRepo("repo_x").Possible {
		t.Error("possible without an account")
	}
}

func TestMarksWithTheGitHubApp(t *testing.T) {
	b, f := withApp(t)
	a, h := f.approve(), &heard{status: 201}
	h.onGitHub(b)
	var repo struct{ Item repoView }
	if c := b.call("POST", "/repos", `{"accountId":"`+a.ID+`","fullName":"acme/blog"}`, &repo); c != 200 {
		t.Fatal(c)
	}
	id := repo.Item.ID
	b.wantFail("PATCH", "/repos/"+id, `{"marks":true}`, 409, "github_status_right")
	if i := b.markRepo(id); i.On || i.Need != "" || i.AllowURL != "https://github.com/settings/apps/gocker-abc/permissions" || i.AgreeURL != "https://github.com/settings/installations/77" {
		t.Errorf("%+v", i)
	}
	made := f.made
	b.gh.set(func() {
		with := installation(77, "acme")
		with["permissions"] = gin.H{"contents": "read", "statuses": "write"}
		f.list = []any{with}
	})
	if c := b.call("PATCH", "/repos/"+id, `{"marks":true}`, nil); c != 200 {
		t.Fatal(c)
	}
	b.s.MarkCommit(t.Context(), id, core.CommitMark{SHA: shaA, Name: "gocker/blog", State: core.MarkBad})
	if b.s.sendMarks(t.Context()); fmt.Sprint(h.list) != "[failure]" || h.body["target_url"] != nil || f.made != made+1 {
		t.Errorf("%v %v; the access from before has no right to it (%d, %d)", h.list, h.body, made, f.made)
	}
}

func TestMarksOnOtherServers(t *testing.T) {
	for kind, want := range map[string]string{
		providerGitLab: "/api/v4/projects/7/statuses/" + shaA + " failed", providerGitea: "/api/v1/repos/acme/blog/statuses/" + shaA + " failure", providerGHE: "/api/v3/repos/acme/blog/statuses/" + shaA + " failure",
	} {
		t.Run(kind, func(t *testing.T) {
			b, h := newBench(t), &heard{status: 201}
			srv := httptest.NewTLSServer(http.HandlerFunc(h.take))
			t.Cleanup(srv.Close)
			b.s.git = newGitHost(srv.Client().Transport, true, nil)
			b.exec(`INSERT INTO git_accounts (id, provider, base_url, name, login, token_enc, created_at) VALUES ('git_x',?,?,'Ada','ada',?,1)`, kind, srv.URL, b.db.Box.Seal(tokenScope("git_x"), "tok"))
			b.exec(`INSERT INTO repos (id, account_id, provider, full_name, clone_url, default_branch, remote_id, created_at, marks) VALUES ('repo_x','git_x',?,'acme/blog',?,'main','7',1,1)`, kind, srv.URL+"/acme/blog.git")
			b.s.MarkCommit(t.Context(), "repo_x", core.CommitMark{SHA: shaA, Name: "gocker/blog", State: core.MarkBad})
			b.s.sendMarks(t.Context())
			if got := h.path + " " + fmt.Sprint(h.body["state"]); got != want || (h.body["name"] == nil) != (kind != providerGitLab) || b.waitingRows() != 0 {
				t.Errorf("%s %v", got, h.body)
			}
			h.status = 403
			b.s.MarkCommit(t.Context(), "repo_x", core.CommitMark{SHA: shaA, Name: "gocker/blog", State: core.MarkGood})
			b.s.sendMarks(t.Context())
			if p := b.markRepo("repo_x").Problem.EN; !strings.Contains(p, forges[kind].marks) || b.waitingRows() != 0 {
				t.Error(p)
			}
		})
	}
}
