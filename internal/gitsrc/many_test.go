package gitsrc

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"github.com/gin-gonic/gin"
)

// shelf lets the pretend GitHub show these repositories, two on each page. The number is the place in the list.
func (b *bench) shelf(names ...string) {
	b.gh.set(func() {
		b.gh.override = func(w http.ResponseWriter, r *http.Request) bool {
			if r.URL.Path != "/user/repos" {
				return false
			}
			from := 0
			if r.URL.Query().Get("page") == "2" {
				from = 2
			}
			to := min(from+2, len(names))
			if to < len(names) {
				w.Header().Set("Link", `<https://api.github.com/user/repos?page=2>; rel="next"`)
			}
			out := []gin.H{}
			for i := from; i < to; i++ {
				out = append(out, gin.H{"id": 101 + i, "full_name": names[i], "private": true, "default_branch": "main"})
			}
			_ = json.NewEncoder(w).Encode(out)
			return true
		}
	})
}

func (b *bench) connected() []string {
	b.t.Helper()
	var out struct{ Items []repoView }
	b.call("GET", "/repos", "", &out)
	names := []string{}
	for _, r := range out.Items {
		names = append(names, r.FullName)
	}
	slices.Sort(names)
	return names
}

func TestAddManyRepositories(t *testing.T) {
	b := newBench(t)
	b.connect() // acme/blog is there already
	b.shelf("acme/blog", "acme/shop", "acme/api")
	var acc string
	b.scan(&acc, `SELECT id FROM git_accounts`)
	var out struct {
		Added  int
		Failed []notAdded
	}
	if code := b.call("POST", "/repos/many", `{"accountId":"`+acc+`","fullNames":["acme/api","acme/gone"]}`, &out); code != 200 || out.Added != 1 || len(out.Failed) != 1 || out.Failed[0].FullName != "acme/gone" || out.Failed[0].Error == "" {
		t.Fatalf("some: %d %+v", code, out)
	}
	if got := b.connected(); !slices.Equal(got, []string{"acme/api", "acme/blog"}) {
		t.Fatalf("after some: %v", got)
	}
	out.Failed = nil
	if code := b.call("POST", "/repos/many", `{"accountId":"`+acc+`","all":true}`, &out); code != 200 || out.Added != 1 || len(out.Failed) != 0 {
		t.Fatalf("all: %d %+v", code, out)
	}
	if got := b.connected(); !slices.Equal(got, []string{"acme/api", "acme/blog", "acme/shop"}) {
		t.Fatalf("after all: %v", got)
	}
	b.wantFail("POST", "/repos/many", `{"accountId":"`+acc+`"}`, 400, "repos_missing")
	b.wantFail("POST", "/repos/many", `{"accountId":"`+acc+`","all":true,"fullNames":["acme/api"]}`, 400, "repos_missing")
	b.wantFail("POST", "/repos/many", `{"accountId":"none","all":true}`, 404, "not_found")
}

func TestNewRepositoriesComeByThemselves(t *testing.T) {
	b := newBench(t)
	b.connect()
	b.shelf("acme/blog", "acme/old")
	var acc string
	b.scan(&acc, `SELECT id FROM git_accounts`)
	if code := b.call("PUT", "/git/accounts/"+acc+"/follow", `{"on":true}`, nil); code != 200 {
		t.Fatalf("follow: %d", code)
	}
	var list struct{ Items []account }
	if b.call("GET", "/git/accounts", "", &list); len(list.Items) != 1 || !list.Items[0].Follow {
		t.Errorf("accounts: %+v", list.Items)
	}
	b.s.follow(t.Context())
	if got := b.connected(); !slices.Equal(got, []string{"acme/blog"}) {
		t.Fatalf("one that was there before came by itself: %v", got)
	}
	b.shelf("acme/blog", "acme/old", "acme/new")
	b.s.follow(t.Context())
	if got := b.connected(); !slices.Equal(got, []string{"acme/blog", "acme/new"}) {
		t.Fatalf("after a new one: %v", got)
	}
	// What a person took out of the list stays out.
	b.exec(`DELETE FROM repos WHERE full_name = 'acme/new'`)
	b.s.follow(t.Context())
	if got := b.connected(); !slices.Equal(got, []string{"acme/blog"}) {
		t.Fatalf("a removed one came back: %v", got)
	}
	b.call("PUT", "/git/accounts/"+acc+"/follow", `{"on":false}`, nil)
	b.shelf("acme/blog", "acme/old", "acme/new", "acme/newer")
	b.s.follow(t.Context())
	if got := b.connected(); !slices.Equal(got, []string{"acme/blog"}) {
		t.Fatalf("turned off, and still: %v", got)
	}
}
