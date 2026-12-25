package gitsrc

import (
	"context"
	"errors"
	"io"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/boracomet/gocker/internal/core"
)

func TestNewestTag(t *testing.T) {
	for _, x := range []struct{ pattern, tags, want string }{
		{"v*", "v1.9.0 v1.10.0 v1.2.0 latest version", "v1.10.0"},
		{"v*", "v1.10.0 v2.0.0-rc1 v2.0.0-beta.2", "v1.10.0"},
		{"v*-rc*", "v1.10.0 v2.0.0-rc9 v2.0.0-rc10", "v2.0.0-rc10"},
		{"*", "release-3 release-12 nightly", "release-12"},
		{"*", "2026-05-01 2026-04-30 2025-12-31", "2026-05-01"},
		{"v1.*", "v1.4.1 v2.0.0 v1.12", "v1.12"},
		{"shop@*", "shop@1.2.0 blog@9.0.0 shop@1.3.0+build7", "shop@1.3.0+build7"},
		{"v*", "v1.0 v1.0.1 v1", "v1.0.1"},
		{"live", "live v2", "live"},
		{"v2.0.0", "v2.0.0 v3.0.0", "v2.0.0"},
		{"v*", "1.0.0 vnext v99999999999999999999999", ""},
		{"v*", "", ""},
	} {
		tags := map[string]string{}
		for tag := range strings.FieldsSeq(x.tags) {
			tags[tag] = shaA
		}
		if got := newestTag(x.pattern, tags); got != x.want {
			t.Errorf("%s of %q: %q, want %q", x.pattern, x.tags, got, x.want)
		}
	}
}

// Gocker may end at any moment: a tag counts as known only once its version is in the list, and is not published twice.
func TestATagAndARestart(t *testing.T) {
	b, commits, tag := tagBench(t)
	tag("v1.0.0", commits[0])
	b.look()
	var before string
	b.scan(&before, `SELECT tag_seen FROM apps WHERE id='app_a'`)
	tag("v1.1.0", commits[1])
	b.dep.saw = func() (seen string) { b.scan(&seen, `SELECT tag_seen FROM apps WHERE id='app_a'`); return seen }
	b.look()
	if len(b.told()) != 1 || b.dep.seen != before {
		t.Fatalf("%v; while it was asked for: %q, want %q", b.told(), b.dep.seen, before)
	}
	b.exec(`UPDATE apps SET tag_seen=? WHERE id='app_a'`, before) // it ended right after that
	if b.look(); len(b.told()) != 1 {
		t.Errorf("published twice: %v", b.told())
	}
}

// Somebody types v20.0.0 for v2.0.0 and deletes it again.
func TestATagWithAWrongNumber(t *testing.T) {
	b, commits, tag := tagBench(t)
	tag("v1.0.0", commits[0])
	b.look()
	tag("v20.0.0", commits[1])
	b.look()
	tag("-d", "v20.0.0")
	b.look()
	tag("v2.1.0", commits[2])
	b.look()
	if want := []string{"v20.0.0 " + commits[1], "v2.1.0 " + commits[2]}; !slices.Equal(b.told(), want) {
		t.Errorf("%v, want %v", b.told(), want)
	}
}

// tagBench is a repository on a real Git server with an app that follows its tags.
func tagBench(t *testing.T) (b *bench, commits []string, tag func(args ...string)) {
	g, addr, root, commits, run := gitServer(t)
	b = newBench(t)
	b.s.git = g
	b.exec(`INSERT INTO repos (id, provider, full_name, clone_url, default_branch, created_at) VALUES ('repo_x','git','acme/blog',?,'main',1)`, addr)
	b.app("app_a", "repo_x", "main", true, core.StateRunning)
	b.exec(`UPDATE apps SET tag_pattern='v*' WHERE id='app_a'`)
	repo := filepath.Join(root, "acme", "blog.git")
	return b, commits, func(args ...string) {
		t.Helper()
		run(append([]string{"-C", repo, "tag"}, args...)...)
	}
}

func (b *bench) look() {
	b.t.Helper()
	if c := b.call("POST", "/repos/repo_x/check", "", nil); c != 200 {
		b.t.Fatal(c)
	}
}

func (b *bench) told() (out []string) {
	for _, r := range b.dep.list() {
		out = append(out, r.Tag+" "+r.CommitSHA)
	}
	return out
}

func TestAppsFollowTags(t *testing.T) {
	b, commits, tag := tagBench(t)
	expect := func(when string, want ...string) {
		t.Helper()
		if got := b.told(); !slices.Equal(got, want) {
			t.Fatalf("%s: %v, want %v", when, got, want)
		}
	}
	tag("v1.0.0", commits[0])
	b.look()
	expect("what was there before is only noted")
	b.look()
	expect("nothing new")

	tag("-a", "-m", "signed", "v1.1.0", commits[1])
	b.look()
	first := "v1.1.0 " + commits[1]
	expect("a tag with a note leads to its commit", first)
	tag("v1.0.1", commits[2])
	tag("nightly", commits[2])
	b.look()
	expect("a correction of an older line, and a name that does not fit", first)

	// When it cannot be published now, the next look finds it again.
	tag("v1.2.0", commits[1])
	b.dep.fail = errors.New("no")
	b.look()
	b.dep.fail = nil
	expect("refused", first)
	b.look()
	second := "v1.2.0 " + commits[1]
	expect("tried again", first, second)

	tag("-f", "v1.2.0", commits[2])
	b.look()
	third := "v1.2.0 " + commits[2]
	expect("the same name for another commit", first, second, third)
	tag("-d", "v1.2.0")
	b.look()
	expect("a deleted tag takes nothing back", first, second, third)

	// Publishing by hand takes the newest one, also when it is older than what was live.
	app, _ := b.db.App(t.Context(), "app_a")
	if name, sha, err := b.s.NewestTag(t.Context(), app); err != nil || name != "v1.1.0" || sha != commits[1] {
		t.Error(name, sha, err)
	}
	app.TagPattern = "x*"
	b.exec(`UPDATE apps SET tag_pattern='x*' WHERE id='app_a'`)
	if _, _, err := b.s.NewestTag(t.Context(), app); !errors.Is(err, errNoTag) {
		t.Error(err)
	}
	tag("x1", commits[0])
	b.look()
	expect("the first tag of all counts as new", first, second, third, "x1 "+commits[0])
}

func TestCheckoutOfATag(t *testing.T) {
	b, commits, tag := tagBench(t)
	tag("-a", "-m", "signed", "v1.0.0", commits[0])
	get := func(branch, sha string) (core.Commit, string, error) {
		dir := filepath.Join(t.TempDir(), "src")
		c, err := b.s.Checkout(context.Background(), "repo_x", branch, sha, dir, io.Discard)
		text, _ := os.ReadFile(filepath.Join(dir, "file.txt"))
		return c, string(text), err
	}
	for _, sha := range []string{"", commits[0]} {
		if c, text, err := get(core.TagRef+"v1.0.0", sha); err != nil || c.SHA != commits[0] || text != "one" {
			t.Errorf("%q: %+v %q %v", sha, c, text, err)
		}
	}
	var e *core.Error
	if _, _, err := get(core.TagRef+"v9", ""); !errors.As(err, &e) || e.Code != "tag_not_found" {
		t.Error(err)
	}
	if _, _, err := get(core.TagRef+"v1.0.0", commits[2]); !errors.As(err, &e) || e.Code != "commit_not_on_branch" || !strings.Contains(e.Message.EN, "tag") {
		t.Error(err)
	}
	if m, _ := b.s.heads(t.Context(), "repo_x"); len(m) != 0 {
		t.Errorf("a tag is no branch: %v", m)
	}
}

func TestTagsOfOlderServers(t *testing.T) {
	l := refList{Branches: map[string]string{}}
	want := []string{core.TagRef + "v*"}
	for _, x := range [][2]string{{shaA, core.TagRef + "v1"}, {shaB, core.TagRef + "v1^{}"}, {shaA, core.TagRef + "w1"}, {shaA, "refs/heads/v1"}} {
		if err := l.add(x[0], x[1], want); err != nil {
			t.Fatal(err)
		}
	}
	if !maps.Equal(l.Branches, map[string]string{core.TagRef + "v1": shaB}) {
		t.Error(l.Branches)
	}
}

func TestPushOfATag(t *testing.T) {
	b, commits, tag := tagBench(t)
	tag("v1.0.0", commits[0])
	send := func(name, after string) {
		t.Helper()
		if err := b.s.receivePush("repo_x", []byte(push(core.TagRef+name, strings.Repeat("0", 40), after))); err != nil {
			t.Fatal(err)
		}
		b.work()
	}
	if send("v1.0.0", commits[0]); !slices.Equal(b.told(), []string{"v1.0.0 " + commits[0]}) {
		t.Errorf("told of the newest tag before the first look: %v", b.told())
	}
	send("v1.0.0", commits[0])
	send("other", commits[1])
	send("v1.0.0", strings.Repeat("0", 40))
	if len(b.told()) != 1 {
		t.Error(b.told())
	}
}

// With an account on GitHub the names of the tags come over Git, shown the token, and the code over the API.
func TestTagsOfAGitHubAccount(t *testing.T) {
	shown := ""
	g, addr, root, commits, run := gitServerBehind(t, func(w http.ResponseWriter, r *http.Request) bool {
		user, secret, _ := r.BasicAuth()
		shown = user + ":" + secret
		return false
	})
	run("-C", filepath.Join(root, "acme", "blog.git"), "tag", "v2.0.0", commits[1])
	b := newBench(t)
	repo := b.connect()
	b.s.git = g
	b.exec(`UPDATE repos SET clone_url=?`, addr)
	tag, sha, err := b.s.NewestTag(t.Context(), core.App{RepoID: repo, TagPattern: "v*"})
	if err != nil || tag != "v2.0.0" || sha != commits[1] || shown != "x-access-token:"+testToken {
		t.Errorf("%s %s %v; shown %q", tag, sha, err, shown)
	}

	b.gh.set(func() {
		b.gh.tarball = archive(t, file{name: "r/a", body: "x"})
		b.gh.override = func(w http.ResponseWriter, r *http.Request) bool {
			if !strings.HasSuffix(r.URL.Path, "/commits/tags/v2.0.0") {
				return false
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"sha":"`+commits[1]+`","commit":{"message":"two"}}`)
			return true
		}
	})
	if c, err := b.s.Checkout(t.Context(), repo, core.TagRef+tag, sha, filepath.Join(t.TempDir(), "a"), io.Discard); err != nil || c.SHA != sha {
		t.Errorf("%+v %v", c, err)
	}
	if _, err := b.s.Checkout(t.Context(), repo, core.TagRef+tag, commits[0], filepath.Join(t.TempDir(), "b"), io.Discard); !errors.Is(err, errCommitGone(commits[0], core.TagRef+tag)) {
		t.Error("the tag names another commit now:", err)
	}
	var e *core.Error
	if _, err := b.s.Checkout(t.Context(), repo, core.TagRef+"v9", sha, filepath.Join(t.TempDir(), "c"), io.Discard); !errors.As(err, &e) || e.Code != "tag_not_found" {
		t.Error(err)
	}
}
