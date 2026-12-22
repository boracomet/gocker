package gitsrc

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/boracomet/gocker/internal/core"
)

// renamed lets the fake GitHub lead every request for the old name to a new one, like the real one does.
func (f *fakeGitHub) renamed(to string) {
	f.override = func(w http.ResponseWriter, r *http.Request) bool {
		if rest, old := strings.CutPrefix(r.URL.Path, "/repos/acme/blog"); old {
			http.Redirect(w, r, f.srv.URL+"/repos/"+to+rest, http.StatusMovedPermanently)
			return true
		}
		rest, ok := strings.CutPrefix(r.URL.Path, "/repos/"+to)
		if ok && rest == "" {
			_ = json.NewEncoder(w).Encode(gin.H{"id": 101, "full_name": to, "private": true, "default_branch": "main"})
			return true
		}
		r.URL.Path = strings.Replace(r.URL.Path, "/repos/"+to, "/repos/acme/blog", 1)
		return false
	}
}

func TestRenamedRepositoryKeepsItsNewName(t *testing.T) {
	b := newBench(t)
	id := b.connect()
	b.app("app_1", id, "main", true, core.StateRunning)
	b.round()
	b.gh.set(func() { b.gh.renamed("acme-new/site") })
	b.rounds(1) // nothing new in it, the name alone has changed
	var name, address string
	b.scan(&name, `SELECT full_name FROM repos`)
	b.scan(&address, `SELECT clone_url FROM repos`)
	if name != "acme-new/site" || address != "https://github.com/acme-new/site.git" {
		t.Errorf("%s, %s", name, address)
	}
}

// Whoever takes a name that became free must not get their code published here.
func TestAnotherRepositoryUnderTheSameName(t *testing.T) {
	b := newBench(t)
	id := b.connect()
	b.app("app_1", id, "main", true, core.StateRunning)
	b.round()
	b.gh.set(func() {
		b.gh.heads["main"] = shaB
		b.gh.override = func(w http.ResponseWriter, r *http.Request) bool {
			if r.URL.Path != "/repos/acme/blog" {
				return false
			}
			_ = json.NewEncoder(w).Encode(gin.H{"id": 666, "full_name": "acme/blog", "private": false, "default_branch": "main"})
			return true
		}
	})
	b.rounds(2)
	if got := b.dep.list(); len(got) != 0 {
		t.Fatalf("published %+v", got)
	}
	var out struct{ Item repoView }
	if b.call("GET", "/repos/"+id, "", &out); out.Item.LastError != errOtherRepo.Message.EN {
		t.Errorf("lastError %q", out.Item.LastError)
	}
	if _, err := b.s.Checkout(context.Background(), id, "main", "", t.TempDir(), nil); !strings.Contains(err.Error(), errOtherRepo.Code) {
		t.Errorf("a person can still publish it: %v", err)
	}
}

// GitHub limits a token to one owner, so one person may need several.
func TestTwoTokensOfOnePerson(t *testing.T) {
	b := newBench(t)
	b.connect()
	var first string
	b.scan(&first, `SELECT id FROM git_accounts`)
	var out struct{ Item account }
	if b.call("POST", "/git/accounts", `{"provider":"github","token":"`+testToken+`"}`, &out); out.Item.ID == first {
		t.Fatal("the second token replaced the first")
	}
	// The repository works through the first account, so the second cannot take it over …
	b.wantFail("POST", "/repos", `{"accountId":"`+out.Item.ID+`","fullName":"acme/blog"}`, 409, "repo_exists")
	list := func() string {
		var l struct{ Items []remoteRepo }
		b.call("GET", "/git/accounts/"+out.Item.ID+"/repos", "", &l)
		return l.Items[0].ConnectedID
	}
	if list() == "" {
		t.Error("shown as not connected")
	}
	// … until it stops working there.
	b.exec(`UPDATE repos SET last_error='{"en":"x","tr":"y"}'`)
	if list() != "" {
		t.Error("cannot be moved in the panel")
	}
	var moved struct{ Item repoView }
	if c := b.call("POST", "/repos", `{"accountId":"`+out.Item.ID+`","fullName":"acme/blog"}`, &moved); c != 200 || moved.Item.AccountID != out.Item.ID {
		t.Errorf("%d %+v", c, moved.Item)
	}
	b.exec(`UPDATE git_accounts SET login='somebody' WHERE id=?`, first)
	b.wantFail("POST", "/git/accounts", `{"provider":"github","token":"`+testToken+`","accountId":"`+first+`"}`, 400, "token_other_account")
	b.wantFail("POST", "/git/accounts", `{"provider":"github","token":"`+testToken+`","accountId":"git_none"}`, 404, "not_found")
}

func TestFirstPushToAnEmptyRepository(t *testing.T) {
	b := newBench(t)
	id := b.connect()
	b.gh.set(func() { delete(b.gh.heads, "main") })
	b.app("app_1", id, "main", true, core.StateRunning)
	if _, err := b.s.Checkout(context.Background(), id, "main", "", t.TempDir(), nil); err == nil {
		t.Fatal("published nothing")
	}
	b.rounds(1)
	b.gh.set(func() { b.gh.heads["main"] = shaA })
	b.rounds(1)
	if got := b.dep.list(); len(got) != 1 || got[0].CommitSHA != shaA {
		t.Errorf("%+v", got)
	}
}

// One "please wait" from GitHub is for the person, so it stops the questions about all repositories.
func TestWaitCountsForTheWholeAccount(t *testing.T) {
	b := newBench(t)
	id := b.connect()
	b.gh.set(func() {
		b.gh.override = func(w http.ResponseWriter, _ *http.Request) bool {
			w.Header().Set("Retry-After", "600")
			w.WriteHeader(403)
			return true
		}
	})
	b.wantFail("GET", "/repos/"+id+"/branches", "", 429, "github_rate_limited")
	n := len(b.gh.calls)
	b.wantFail("POST", "/repos/"+id+"/check", "", 429, "github_rate_limited")
	if len(b.gh.calls) != n {
		t.Error("asked again at once")
	}
	b.gh.set(func() { b.gh.override = nil })
	b.sleep(11 * time.Minute)
	if c := b.call("GET", "/repos/"+id+"/branches", "", nil); c != 200 {
		t.Errorf("still waiting: %d", c)
	}
}

func TestMainBranchWasRenamed(t *testing.T) {
	b := newBench(t)
	id := b.connect()
	b.exec(`UPDATE repos SET default_branch='master'`)
	b.gh.set(func() { b.gh.heads["a-branch"] = shaB })
	var out struct {
		Items         []branchView
		DefaultBranch string
	}
	if b.call("GET", "/repos/"+id+"/branches", "", &out); out.DefaultBranch != "main" || out.Items[0].Name != "main" {
		t.Errorf("%+v", out)
	}
}

func TestPanelMovedAfterTheWebhook(t *testing.T) {
	b := newBench(t)
	id := b.connect()
	b.turnOnHook(id)
	b.base = "https://panel.example.net"
	var out struct{ Webhook webhookInfo }
	if b.call("GET", "/repos/"+id, "", &out); !strings.Contains(out.Webhook.Help.EN, "has changed") {
		t.Errorf("%+v", out.Webhook)
	}
	b.call("POST", "/repos/"+id+"/webhook", "", nil)
	if b.call("GET", "/repos/"+id, "", &out); !strings.Contains(out.Webhook.Help.EN, "within seconds") {
		t.Errorf("%+v", out.Webhook)
	}
}

func TestHiddenFilesAreMentioned(t *testing.T) {
	b := newBench(t)
	id := b.connect()
	b.gh.tarball = archive(t, file{name: "r/.gitattributes", body: "/Dockerfile export-ignore\n"}, file{name: "r/main.go", body: "package main"})
	var log bytes.Buffer
	if _, err := b.s.Checkout(context.Background(), id, "main", "", t.TempDir(), &log); err != nil || !strings.Contains(log.String(), "export-ignore") {
		t.Errorf("%v\n%s", err, log.String())
	}
}

func TestGitKnowsResolve(t *testing.T) {
	for answer, want := range map[string]bool{"git version 2.39.5 (Apple Git-154)": true, "git version 2.37.0": true, "git version 2.36.6": false, "git version 3.0.0": true, "git version 1.99": false, "": false} {
		if gitKnowsResolve(answer) != want {
			t.Errorf("%q", answer)
		}
	}
}
