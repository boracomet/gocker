package main

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/boracomet/gocker/internal/core"
)

type fakeKeeper struct {
	name  string
	zones []string
	said  *[]string
}

func (f fakeKeeper) say(what, host string) { *f.said = append(*f.said, f.name+" "+what+" "+host) }

func (f fakeKeeper) Zones() []string         { return f.zones }
func (f fakeKeeper) Covers(host string) bool { return core.DomainOf(host, f.zones) != "" }
func (f fakeKeeper) Lead(_ context.Context, host string, _ []string, _ bool) error {
	f.say("leads", host)
	return nil
}
func (f fakeKeeper) Through(_ context.Context, host string, _ bool) error {
	f.say("tunnels", host)
	return nil
}
func (f fakeKeeper) Forget(_ context.Context, host string) error { f.say("forgets", host); return nil }
func (f fakeKeeper) Tunnel(string) (bool, core.Text)             { return false, core.Text{} }
func (f fakeKeeper) Prove(_ context.Context, host, _ string) (func(), error) {
	f.say("proves", host)
	return func() {}, nil
}
func (f fakeKeeper) Wake() { f.say("wakes", "") }

type fakeCloudflare struct {
	fakeKeeper
	open bool
}

func (f fakeCloudflare) Everyone() bool { return f.open }

type fakeOthers struct {
	fakeKeeper
	open []string
}

func (f fakeOthers) Everyone() []string { return f.open }

func TestWhoLooksAfterAName(t *testing.T) {
	var said []string
	cf := fakeCloudflare{fakeKeeper: fakeKeeper{"cloudflare", []string{"example.com", "both.example"}, &said}}
	d := domains{cf, fakeOthers{fakeKeeper{"others", []string{"both.example", "example.org", "shop.example.com"}, &said}, []string{"both.example", "example.org"}}}
	if got := strings.Join(d.Zones(), " "); got != "both.example example.com example.org shop.example.com" {
		t.Error(got)
	}
	if got := strings.Join(d.Everyone(), " "); got != "example.org" { // Cloudflare looks after both.example, and it is not for everybody there
		t.Error(got)
	}
	cf.open = true
	d.cloudflare = cf
	if got := strings.Join(d.Everyone(), " "); got != "both.example example.com example.org" {
		t.Error(got)
	}
	for host, want := range map[string]string{
		"a.example.com": "cloudflare", "example.com": "cloudflare", "*.example.com": "cloudflare", "a.both.example": "cloudflare",
		"shop.example.com": "others", "a.shop.example.com": "others", "*.shop.example.com": "others", "a.example.org": "others", "a.example.net": "others",
	} {
		said = nil
		_ = d.Lead(t.Context(), host, nil, false)
		_ = d.Through(t.Context(), host, false)
		_, _ = d.Prove(t.Context(), host, "text")
		if !slices.Equal(said, []string{want + " leads " + host, want + " tunnels " + host, want + " proves " + host}) {
			t.Error(said)
		}
	}
	if d.Covers("a.example.net") || d.Covers("notexample.org") || !d.Covers("*.example.org") || !d.Covers("a.example.com") {
		t.Error("covers the wrong names")
	}
	said = nil
	_ = d.Forget(t.Context(), "a.example.org")
	d.Wake()
	if got := strings.Join(said, ", "); got != "cloudflare forgets a.example.org, others forgets a.example.org, cloudflare wakes , others wakes " {
		t.Error(got)
	}
}
