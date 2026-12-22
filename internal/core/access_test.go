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
