package deploy

import (
	"context"
	"net/netip"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/boracomet/gocker/internal/core"
)

func TestVisitorsWhoPassBy(t *testing.T) {
	b, _, _, _ := twoMachines(t)
	ctx := context.Background()
	far := b.addApp(func(a *core.App) { a.ServerID = "srv_far" }, nil, nil)
	here := b.addApp(nil, nil, nil)
	exec := func(q string, args ...any) {
		t.Helper()
		_, err := b.st.DB.Exec(q, args...)
		b.must(err)
	}
	if server, all := b.Aside(ctx, far); server != "" || all {
		t.Error("nobody goes to an app without a name", server, all)
	}
	exec(`INSERT INTO domains (id, app_id, host, https, created_at) VALUES ('d1', ?, 'far.example.com', ?, 1)`, far.ID, true)
	exec(`INSERT INTO domains (id, app_id, host, https, created_at) VALUES ('d2', ?, 'here.example.com', ?, 2)`, here.ID, true)
	if server, all := b.Aside(ctx, far); server != "Far" || !all {
		t.Error(server, all)
	}
	if server, _ := b.Aside(ctx, here); server != "" {
		t.Error(server)
	}
	refuses := func(host string, want ...int) {
		t.Helper()
		for _, status := range []int{401, 403, 500, 503} {
			if got := b.Refuses(ctx, host, status); got != slices.Contains(want, status) {
				t.Errorf("%s %d: %v", host, status, got)
			}
		}
	}
	refuses("far.example.com")
	for _, id := range []string{far.ID, here.ID} {
		exec(`INSERT INTO app_notices (app_id, active) VALUES (?, ?)`, id, true)
	}
	refuses("FAR.example.com", 503)
	refuses("here.example.com") // the panel gets through there and sees the app itself
	b.must(b.st.SetGuard(ctx, far.ID, core.Guard{From: []netip.Prefix{netip.MustParsePrefix("192.0.2.0/24")}}))
	refuses("far.example.com", 403, 503)
	b.must(b.st.SetGuard(ctx, far.ID, core.Guard{Lock: core.NewLock("a password")}))
	refuses("far.example.com", 401, 503)
	refuses("unknown.example.com")
	exec(`INSERT INTO domains (id, app_id, host, https, via, created_at) VALUES ('d3', ?, 'tunnel.example.com', ?, ?, 3)`, far.ID, true, core.ViaTunnel)
	if server, all := b.Aside(ctx, far); server != "Far" || all {
		t.Error("the tunnel leads here", server, all)
	}
	refuses("tunnel.example.com")
}

// People hear once that the apps of a machine cannot be looked after, and once when that is over.
func TestSilentEngine(t *testing.T) {
	b, _, _, _ := twoMachines(t)
	ctx, now := context.Background(), time.Now()
	far := core.App{ID: "far", Name: "Blog", ServerID: "srv_far", Driver: core.DriverDocker, CurrentID: "v", Desired: core.StateRunning}
	here := core.App{ID: "here", Name: "Shop", Driver: core.DriverDocker, CurrentID: "v", Desired: core.StateRunning}
	online := true
	b.o.Online = func(string) bool { return online }
	notes := &fakeNotifier{}
	b.o.Notify = notes
	look := func(after time.Duration, want ...string) {
		t.Helper()
		now = now.Add(after)
		b.tellSilence(ctx, []core.App{far, here}, now)
		if got := notes.kinds(); !slices.Equal(got, want) {
			t.Fatalf("%v, want %v", got, want)
		}
	}
	b.setDown(far.Place(), core.T("Docker is asleep.", "Docker uyuyor."))
	look(0)
	look(4 * time.Minute)
	look(2*time.Minute, core.EventServerDown)
	if e := notes.list[0]; !strings.Contains(e.Title.EN, "Far") || !strings.Contains(e.Body.EN, "Docker is asleep") || !strings.Contains(e.Body.EN, "Blog") || strings.Contains(e.Body.EN, "Shop") {
		t.Errorf("%+v", e)
	}
	look(time.Hour, core.EventServerDown)
	b.setDown(far.Place(), core.Text{})
	look(0, core.EventServerDown, core.EventServerUp)

	online = false // that the server is away is told by somebody else
	b.setDown(far.Place(), core.T("Away.", "Yok."))
	look(time.Hour, core.EventServerDown, core.EventServerUp)
	look(time.Hour, core.EventServerDown, core.EventServerUp)

	b.setDown(here.Place(), core.T("Away.", "Yok."))
	here.Desired = core.StateStopped // nobody misses it
	look(time.Hour, core.EventServerDown, core.EventServerUp)
	look(time.Hour, core.EventServerDown, core.EventServerUp)
}
