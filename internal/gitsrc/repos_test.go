package gitsrc

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/boracomet/gocker/internal/core"
)

func TestAccessLevels(t *testing.T) {
	b := newBench(t)
	id := b.connect()
	b.s.detect = func(context.Context, string, string) (Detected, error) { return Detected{}, nil }
	b.gh.tarball = archive(t, file{name: "r/a", body: "x"})
	routes := []struct {
		method, path, body string
		need               core.Level
	}{
		{"GET", "", "", core.LevelView},
		{"GET", "/branches", "", core.LevelView},
		{"GET", "/inspect", "", core.LevelUse},
		{"POST", "/check", "", core.LevelUse},
		{"PATCH", "", `{"pollSeconds":300}`, core.LevelManage},
		{"POST", "/webhook", "", core.LevelManage},
		{"DELETE", "/webhook", "", core.LevelManage},
		{"DELETE", "", "", core.LevelManage},
	}
	for _, have := range []core.Level{core.LevelNone, core.LevelView, core.LevelUse, core.LevelManage} {
		b.user = &core.Principal{UserID: "u", RoleID: "role_x", Grants: []core.Grant{{Kind: core.GrantRepo, TargetID: "repo_other", Level: core.LevelManage}}}
		if have > core.LevelNone {
			b.user.Grants = append(b.user.Grants, core.Grant{Kind: core.GrantRepo, TargetID: id, Level: have})
		}
		var list struct{ Items []repoView }
		if b.call("GET", "/repos", "", &list); list.Items == nil || (len(list.Items) == 1) != (have >= core.LevelView) {
			t.Errorf("%v: list %+v", have, list.Items)
		}
		for _, r := range routes {
			want := 200
			switch {
			case have < core.LevelView:
				want = 404
			case have < r.need:
				want = 403
			}
			if got := b.call(r.method, "/repos/"+id+r.path, r.body, nil); got != want {
				t.Errorf("%v: %s %s = %d, want %d", have, r.method, r.path, got, want)
			}
		}
		for _, r := range [][2]string{{"GET", "/git/accounts"}, {"POST", "/git/accounts"}, {"DELETE", "/git/accounts/x"}, {"GET", "/git/accounts/x/repos"}, {"POST", "/repos"}} {
			if got := b.call(r[0], r[1], "{}", nil); got != 403 {
				t.Errorf("without repos.manage: %s %s = %d", r[0], r[1], got)
			}
		}
	}
	b.user = owner
	b.wantFail("GET", "/repos/"+id, "", 404, "not_found") // deleted in the last round
}

func TestConnectAndDelete(t *testing.T) {
	b := newBench(t)
	id := b.connect()
	b.app("app_1", id, "main", true, core.StateRunning)
	var one struct {
		Item    repoView
		Webhook webhookInfo
	}
	if b.call("GET", "/repos/"+id, "", &one); one.Item.Apps != 1 || one.Item.Level != core.LevelManage || !one.Item.Private || one.Item.DefaultBranch != "main" || one.Item.PollSeconds != 60 || one.Item.CloneURL != "https://github.com/acme/blog.git" {
		t.Errorf("%+v", one.Item)
	}
	if !one.Webhook.Reachable || one.Webhook.URL != "https://hooks.example.com/hooks/git/"+id {
		t.Errorf("%+v", one.Webhook)
	}
	var acc string
	b.scan(&acc, `SELECT id FROM git_accounts`)
	b.wantFail("POST", "/repos", `{"accountId":"`+acc+`","fullName":"../user"}`, 400, "repo_name_invalid")
	b.wantFail("POST", "/repos", `{"accountId":"`+acc+`","fullName":"acme/other"}`, 409, "github_not_found")
	b.wantFail("POST", "/repos", `{"accountId":"`+acc+`","fullName":"acme/blog"}`, 409, "repo_exists")
	b.wantFail("PATCH", "/repos/"+id, `{"pollSeconds":5}`, 400, "poll_invalid")
	b.wantFail("PATCH", "/repos/"+id, `{}`, 400, "poll_invalid")
	b.wantFail("DELETE", "/repos/"+id, "", 409, "repo_in_use")

	// Without its account a private repository explains itself, in the language of the reader.
	if c := b.call("DELETE", "/git/accounts/"+acc, "", nil); c != 200 {
		t.Fatal(c)
	}
	b.user = &core.Principal{RoleID: core.RoleOwner, Caps: owner.Caps, Locale: "tr"}
	if b.call("GET", "/repos/"+id, "", &one); one.Item.AccountID != "" || one.Item.LastError != errAccountGone.Message.TR {
		t.Errorf("%+v", one.Item)
	}
	b.wantFail("GET", "/repos/"+id+"/branches", "", 409, "git_account_missing")
	b.user = owner

	// Connecting the account and the repository again repairs it in place: the app stays.
	b.call("POST", "/git/accounts", `{"provider":"github","token":"`+testToken+`"}`, nil)
	b.scan(&acc, `SELECT id FROM git_accounts`)
	var back struct{ Item repoView }
	if c := b.call("POST", "/repos", `{"accountId":"`+acc+`","fullName":"acme/blog"}`, &back); c != 200 || back.Item.ID != id || back.Item.AccountID != acc || back.Item.LastError != "" {
		t.Errorf("%d %+v", c, back.Item)
	}

	b.exec(`DELETE FROM apps`)
	b.exec(`INSERT INTO roles (id, name, created_at) VALUES ('role_x','x',1)`)
	b.exec(`INSERT INTO role_grants VALUES ('role_x','repo',?,1)`, id)
	if c := b.call("DELETE", "/repos/"+id, "", nil); c != 200 {
		t.Fatal(c)
	}
	var n int
	if b.scan(&n, `SELECT COUNT(*) FROM role_grants WHERE target_id=?`, id); n != 0 {
		t.Error("a grant on the deleted repository is left")
	}
}

func TestConnectingGivesTheRoleAccess(t *testing.T) {
	b := newBench(t)
	b.exec(`INSERT INTO roles (id, name, created_at) VALUES ('role_x','x',1)`)
	b.user = &core.Principal{UserID: "u2", RoleID: "role_x", Caps: []core.Cap{core.CapReposManage}}
	id := b.connect()
	var level int
	b.scan(&level, `SELECT level FROM role_grants WHERE role_id='role_x' AND kind='repo' AND target_id=?`, id)
	if core.Level(level) != core.LevelManage {
		t.Errorf("level %d", level)
	}
	var n int
	b.user = owner
	b.call("DELETE", "/repos/"+id, "", nil)
	b.connect()
	if b.scan(&n, `SELECT COUNT(*) FROM role_grants WHERE kind='repo' AND target_id<>'*'`); n != 0 {
		t.Error("an owner does not need a grant")
	}
}

func TestMissingContentsPermissionIsFoundWhenConnecting(t *testing.T) {
	b := newBench(t)
	b.gh.override = forbidPath("/commits/heads/", `{"message":"Resource not accessible by personal access token"}`)
	b.call("POST", "/git/accounts", `{"provider":"github","token":"`+testToken+`"}`, nil)
	var acc string
	b.scan(&acc, `SELECT id FROM git_accounts`)
	msg := b.wantFail("POST", "/repos", `{"accountId":"`+acc+`","fullName":"acme/blog"}`, 409, "github_permission")
	if !strings.Contains(msg.EN, "Contents") || !strings.Contains(msg.TR, "Contents") {
		t.Errorf("%+v", msg)
	}
}

func TestCheckoutFromGitHub(t *testing.T) {
	b := newBench(t)
	id := b.connect()
	b.gh.tarball = archive(t, file{name: "acme-blog/main.go", body: "package main"}, file{name: "acme-blog/.gitmodules", body: "x"})
	ctx := context.Background()
	var log strings.Builder
	dir := filepath.Join(t.TempDir(), "work", "dep_1")
	c, err := b.s.Checkout(ctx, id, "", "", dir, &log)
	if err != nil || c.SHA != shaA || c.Message != "Fix the door" || c.Author != "Ada" || c.At == 0 || c.Parent != shaB {
		t.Fatalf("%+v, %v", c, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "main.go")); err != nil {
		t.Error(err)
	}
	if !strings.Contains(log.String(), "Got version") || strings.Contains(log.String(), "Note") || strings.Contains(log.String(), "shortlived") {
		t.Errorf("log: %s", &log)
	}
	// The branch is known now, so a push before the first check counts as a change.
	if h, _ := b.s.heads(ctx, id); h["main"] != shaA {
		t.Errorf("heads %v", h)
	}
	if _, err := b.s.Checkout(ctx, id, "main", "", dir, nil); err == nil {
		t.Error("a folder with files in it was used")
	}
	b.gh.set(func() { b.gh.heads["main"] = shaC })
	if c, err := b.s.Checkout(ctx, id, "main", shaB, t.TempDir(), nil); err != nil || c.SHA != shaB {
		t.Errorf("older version of the branch: %+v, %v", c, err)
	}
	for _, x := range []struct{ branch, sha, want string }{
		{"main", strings.Repeat("d", 40), "commit_not_on_branch"}, // for example from a fork
		{"main", "--upload-pack=x", "commit_invalid"},
		{"gone", "", "branch_not_found"},
		{"-x", "", "branch_invalid"},
	} {
		if _, err := b.s.Checkout(ctx, id, x.branch, x.sha, t.TempDir(), nil); code(err) != x.want {
			t.Errorf("%+v: %v", x, err)
		}
	}
	if _, err := b.s.Checkout(ctx, "repo_none", "main", "", t.TempDir(), nil); code(err) != "not_found" {
		t.Errorf("unknown repository: %v", err)
	}
}

func TestInspect(t *testing.T) {
	b := newBench(t)
	id := b.connect()
	b.wantFail("GET", "/repos/"+id+"/inspect", "", 503, "inspect_unavailable")
	seen := ""
	b.s.detect = func(ctx context.Context, dir, sub string) (Detected, error) {
		if _, ok := ctx.Deadline(); !ok {
			t.Error("repository detection did not receive the inspection deadline")
		}
		seen = dir
		dir = filepath.Join(dir, filepath.FromSlash(sub))
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err != nil {
			return Detected{}, err
		}
		return Detected{Language: "go", Label: "Go", Port: 8080}, nil
	}
	b.gh.tarball = archive(t, file{name: "r/apps/web/go.mod", body: "module x"})
	var d Detected
	if c := b.call("GET", "/repos/"+id+"/inspect?branch=main&dir=apps/web/", "", &d); c != 200 || d.Language != "go" || d.Notes == nil {
		t.Errorf("%d %+v", c, d)
	}
	if _, err := os.Stat(seen); !os.IsNotExist(err) {
		t.Errorf("the temporary folder is still there: %v", err)
	}
	b.wantFail("GET", "/repos/"+id+"/inspect?dir=none", "", 400, "dir_not_found")
	b.wantFail("GET", "/repos/"+id+"/inspect?dir=../..", "", 400, "dir_invalid")
	b.wantFail("GET", "/repos/"+id+"/inspect?branch=-x", "", 400, "branch_invalid")
}

func TestInspectLeavesNothingBehind(t *testing.T) {
	data := t.TempDir()
	old := filepath.Join(data, "inspect", "123")
	if err := os.MkdirAll(old, 0o700); err != nil { // a Gocker that was killed left it
		t.Fatal(err)
	}
	s := New(Options{DataDir: data})
	for range 2 {
		tmp, err := s.tempFolder()
		if err != nil || filepath.Dir(tmp) != filepath.Join(data, "inspect") {
			t.Fatalf("%q, %v", tmp, err)
		}
		if _, err := os.Stat(old); !os.IsNotExist(err) {
			t.Errorf("the old folder is still there: %v", err)
		}
	}
	// Only leftovers are removed, never the folder of an inspection that runs now.
	if list, _ := os.ReadDir(filepath.Join(data, "inspect")); len(list) != 2 {
		t.Errorf("%d folders", len(list))
	}
	if _, err := os.Stat(data); err != nil {
		t.Error(err)
	}
}
