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
		name, path, _ := strings.Cut(host, "/")
		for _, status := range []int{401, 403, 500, 503} {
			if got := b.Refuses(ctx, name, "/"+path, status); got != slices.Contains(want, status) {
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
	api := b.addApp(func(a *core.App) { a.ServerID = "srv_far" }, nil, nil)
	b.must(b.st.AddPath(ctx, "d1", core.Domain{ID: "p1", AppID: api.ID, Path: "/api"}))
	refuses("far.example.com/apis", 401, 503)
	refuses("far.example.com/api/users") // that is the other app, which is open
	if server, _ := b.Aside(ctx, api); server != "Far" {
		t.Error("visitors of a path go there too", server)
	}
	if host := b.hostOf(ctx, api); host != "far.example.com" {
		t.Error("a new version is asked for", host)
	}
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

	b.setDown(far.Place(), core.T("Away.", "Yok."))
	look(0, core.EventServerDown, core.EventServerUp) // Docker is silent a moment before the server is
	online = false                                    // that the server is away is told by somebody else
	look(time.Hour, core.EventServerDown, core.EventServerUp)
	look(time.Hour, core.EventServerDown, core.EventServerUp)

	online = true // back again, but Docker there is only starting
	look(time.Minute, core.EventServerDown, core.EventServerUp)
	b.setDown(far.Place(), core.Text{})
	look(time.Minute, core.EventServerDown, core.EventServerUp)

	b.setDown(here.Place(), core.T("Away.", "Yok."))
	here.Desired = core.StateStopped // nobody misses it
	look(time.Hour, core.EventServerDown, core.EventServerUp)
	look(time.Hour, core.EventServerDown, core.EventServerUp)
}

// Docker is still gone when the last app there is stopped, so nobody hears that all is well. A machine that holds only
// a second copy of an app counts too.
func TestSilentEngineOfACopy(t *testing.T) {
	b, _, _, _ := twoMachines(t)
	notes := &fakeNotifier{}
	b.o.Notify = notes
	app := core.App{ID: "a", Name: "Shop", Driver: core.DriverDocker, AlsoOn: "srv_far", CurrentID: "v", Desired: core.StateRunning}
	now := time.Now()
	b.setDown(core.Place(core.DriverDocker, "srv_far"), core.T("Docker is asleep.", "Docker uyuyor."))
	b.tellSilence(context.Background(), []core.App{app}, now)
	b.tellSilence(context.Background(), []core.App{app}, now.Add(silentFor))
	app.Desired = core.StateStopped
	b.tellSilence(context.Background(), []core.App{app}, now.Add(2*silentFor))
	if got := notes.kinds(); !slices.Equal(got, []string{core.EventServerDown}) || !strings.Contains(notes.list[0].Title.EN, "Far") {
		t.Errorf("%v", got)
	}
}
