package core

import (
	"slices"
	"testing"
)

func TestWhatPreviewsGet(t *testing.T) {
	all := []EnvVar{
		{Key: "MODE", Value: "live"},
		{Key: "KEY", Value: "s3cret", Secret: true, Build: true},
		{Key: "DATABASE_URL", Value: "postgres://u:p@shop-db:5432/x", Secret: true},
		{Key: "CACHE", Value: "redis://cache:6379"},
		{Key: "ELSEWHERE", Value: "https://u:pass@db.example.com/x"},
		{Key: "SITE", Value: "https://shop-db.example.com/"}, // only looks like the other app
	}
	others := map[string]string{"shop-db": "Shop DB", "cache": "Cache"}
	value := func(env []EnvVar, key string) *EnvVar {
		if i := slices.IndexFunc(env, func(v EnvVar) bool { return v.Key == key }); i >= 0 {
			return &env[i]
		}
		return nil
	}

	given, left := PreviewRules{}.Env(all, others)
	if len(given) != 2 || value(given, "MODE") == nil || value(given, "SITE") == nil {
		t.Errorf("%+v", given)
	}
	want := []LeftOut{{"KEY", LeftSecret, ""}, {"DATABASE_URL", LeftLeads, "Shop DB"}, {"CACHE", LeftLeads, "Cache"}, {"ELSEWHERE", LeftSecret, ""}}
	if !slices.Equal(left, want) {
		t.Errorf("%+v", left)
	}

	r := PreviewRules{Values: []PreviewValue{{Key: "KEY", Same: true}, {Key: "DATABASE_URL", Value: "postgres://t:t@test-db/x"}, {Key: "MODE", Value: "test"}, {Key: "ONLY_HERE", Value: "1"}, {Key: "GONE", Same: true}}}
	given, left = r.Env(all, others)
	if len(left) != len(want) || len(given) != 5 {
		t.Errorf("%+v %+v", given, left)
	}
	if v := value(given, "KEY"); v == nil || v.Value != "s3cret" || !v.Secret || !v.Build {
		t.Errorf("%+v", v)
	}
	if v := value(given, "DATABASE_URL"); v == nil || v.Value != "postgres://t:t@test-db/x" || !v.Secret {
		t.Errorf("%+v", v)
	}
	if v := value(given, "MODE"); v == nil || v.Value != "test" || v.Secret {
		t.Errorf("%+v", v)
	}
	if v := value(given, "ONLY_HERE"); v == nil || !v.Secret || !v.Build {
		t.Errorf("%+v", v)
	}
	if all[0].Value != "live" {
		t.Error("the variables of the app itself were changed")
	}
}

func TestWhoHasAPreview(t *testing.T) {
	p := &Principal{Grants: []Grant{{Kind: GrantApp, TargetID: "app_shop", Level: LevelUse}}}
	if l := p.LevelOn(App{ID: "app_new", Preview: Preview{Of: "app_shop"}}); l != LevelUse {
		t.Errorf("a preview of an app they have: %d", l)
	}
	if l := p.LevelOn(App{ID: "app_new", Preview: Preview{Of: "app_other"}}); l != LevelNone {
		t.Errorf("a preview of another one: %d", l)
	}
}
