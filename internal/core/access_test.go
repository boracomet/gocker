package core

import (
	"encoding/json"
	"errors"
	"fmt"
	"testing"
)

func TestAppLevelUsesRepoGrant(t *testing.T) {
	p := &Principal{RoleID: "role_x", Grants: []Grant{
		{Kind: GrantRepo, TargetID: "repo_1", Level: LevelUse},
		{Kind: GrantApp, TargetID: "app_9", Level: LevelView},
	}}
	cases := []struct {
		app, repo string
		want      Level
	}{
		{"app_1", "repo_1", LevelUse},  // through its repository
		{"app_9", "", LevelView},       // direct
		{"app_9", "repo_1", LevelUse},  // the better one wins
		{"app_1", "repo_2", LevelNone}, // someone else's
		{"app_1", "", LevelNone},
	}
	for _, c := range cases {
		if got := p.AppLevel(c.app, c.repo); got != c.want {
			t.Errorf("AppLevel(%q,%q) = %v, want %v", c.app, c.repo, got, c.want)
		}
	}
	if p.Can(CapUsersManage) {
		t.Error("a role without capabilities can manage users")
	}
	var none *Principal
	if none.Can(CapMail) || none.AppLevel("app_1", "") != LevelNone || none.IsOwner() {
		t.Error("a missing principal has access")
	}
}

func TestEmptyIDNeverMatchesWildcard(t *testing.T) {
	p := &Principal{Grants: []Grant{{Kind: GrantRepo, TargetID: GrantAny, Level: LevelManage}}}
	if got := p.AppLevel("app_1", ""); got != LevelNone {
		t.Errorf("an app without a repository got %v from a repository grant", got)
	}
}

func TestLevelJSON(t *testing.T) {
	var g Grant
	if err := json.Unmarshal([]byte(`{"kind":"app","targetId":"*","level":"use"}`), &g); err != nil || g.Level != LevelUse {
		t.Fatalf("got %v, %v", g, err)
	}
	if err := json.Unmarshal([]byte(`{"level":"root"}`), &g); err == nil {
		t.Error("an unknown level was accepted")
	}
}

func TestErrorIs(t *testing.T) {
	err := fmt.Errorf("load app: %w", ErrNotFound.With(errors.New("no rows")))
	if !errors.Is(err, ErrNotFound) || errors.Is(err, ErrForbidden) {
		t.Error("errors.Is does not match by code")
	}
}

func TestLevelOnOwnApp(t *testing.T) {
	seesAll := []Grant{{Kind: GrantApp, TargetID: GrantAny, Level: LevelView}}
	web := App{ID: "a1", Driver: DriverDocker, CreatedBy: "u1"}
	host := App{ID: "a2", Driver: DriverProcess, CreatedBy: "u1"}
	for _, c := range []struct {
		name string
		p    *Principal
		app  App
		want Level
	}{
		{"may still create apps", &Principal{UserID: "u1", Caps: []Cap{CapAppsCreate}, Grants: seesAll}, web, LevelManage},
		{"moved to a smaller role", &Principal{UserID: "u1", Grants: seesAll}, web, LevelView},
		{"moved to a role without grants", &Principal{UserID: "u1"}, web, LevelNone},
		{"may no longer run programs on the machine", &Principal{UserID: "u1", Caps: []Cap{CapAppsCreate}, Grants: seesAll}, host, LevelView},
		{"may run programs on the machine", &Principal{UserID: "u1", Caps: []Cap{CapAppsCreate, CapHostRun}}, host, LevelManage},
		{"somebody else's app", &Principal{UserID: "u2", Caps: []Cap{CapAppsCreate}}, web, LevelNone},
		{"an app without a creator", &Principal{Caps: []Cap{CapAppsCreate}}, App{ID: "a3"}, LevelNone},
		{"nobody", nil, web, LevelNone},
	} {
		if got := c.p.LevelOn(c.app); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}
