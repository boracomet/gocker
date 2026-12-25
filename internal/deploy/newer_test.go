package deploy

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/store"
)

// shelf is a registry with one content behind every name.
type shelf struct {
	*bench
	digest string
	away   error
	asked  []string
	saved  []string // apps that were backed up
	broken error    // why no backup works
	at     time.Time
	set    func(time.Time)
}

func newShelf(t *testing.T) *shelf {
	f := &shelf{bench: newBench(t), digest: "pinned", at: time.Date(2026, 3, 2, 12, 0, 0, 0, time.Local)}
	f.set = f.clock(f.at)
	f.o.Newest = func(_ context.Context, image string) (string, error) {
		f.asked = append(f.asked, image)
		return f.digest, f.away
	}
	f.o.Backup = func(_ context.Context, app string) error {
		f.saved = append(f.saved, app)
		return f.broken
	}
	return f
}

// push gives the names new content.
func (f *shelf) push(digest string) {
	f.digest = digest
	f.drv.with(func() { f.drv.content = digest })
}

// round looks for newer images after some time has passed, and waits for what that begins.
func (f *shelf) round(later time.Duration) {
	f.t.Helper()
	f.at = f.at.Add(later)
	f.set(f.at)
	f.lookAtImages()
	f.until("the new versions", func() bool { return !f.Busy() })
}

func (f *shelf) newest(app core.App) core.Deployment {
	f.t.Helper()
	d, err := f.latest(context.Background(), app.ID)
	f.must(err)
	return *d
}

func (f *shelf) news(app core.App) newsView {
	f.t.Helper()
	v, err := f.view(context.Background(), &core.Principal{UserID: "user_1", RoleID: core.RoleOwner}, f.app(app))
	f.must(err)
	return *v.News
}

func (f *shelf) app(app core.App) core.App {
	f.t.Helper()
	a, err := f.st.App(context.Background(), app.ID)
	f.must(err)
	return a
}

func (f *shelf) told() (n int) {
	for _, k := range f.notes.kinds() {
		if k == core.EventNewerImage {
			n++
		}
	}
	return n
}

const day = 24 * time.Hour

func TestNewerImageIsToldOnce(t *testing.T) {
	f := newShelf(t)
	one, two := f.addApp(nil, nil, nil), f.addApp(nil, nil, nil)
	pinned := f.addApp(func(a *core.App) { a.Image = "nginx@sha256:" + strings.Repeat("0", 64) }, nil, nil)
	stopped := f.addApp(func(a *core.App) { a.Image = "redis:8" }, nil, nil)
	for _, a := range []core.App{one, two, pinned, stopped} {
		f.live(a.ID)
	}
	f.must(f.Stop(context.Background(), stopped.ID))

	f.round(0)
	if !slices.Equal(f.asked, []string{"nginx:1"}) {
		t.Fatalf("asked %q: one question for both apps, and none for the others", f.asked)
	}
	if v := f.news(one); v.Newer || v.CheckedAt == 0 || f.told() != 0 {
		t.Fatalf("nothing is new: %+v, %d messages", v, f.told())
	}
	f.push("second")
	f.round(time.Hour)
	if len(f.asked) != 1 {
		t.Fatal("the registry was asked again within the hour")
	}
	f.round(day)
	if v := f.news(one); !v.Newer || f.told() != 1 || f.newest(one).Trigger != core.TriggerManual {
		t.Fatalf("%+v, %d messages for two apps, last version: %s", v, f.told(), f.newest(one).Trigger)
	}
	f.round(day)
	f.push("third")
	f.round(day)
	if f.told() != 1 {
		t.Errorf("told %d times about an app that people know is behind", f.told())
	}
	f.live(one.ID)
	if f.news(one).Newer {
		t.Error("the newest one runs, and still a newer one is offered")
	}
	f.round(day)
	f.push("fourth")
	f.round(day)
	if f.told() != 2 || !f.news(one).Newer {
		t.Errorf("the next one after an update: %d messages", f.told())
	}
}

func TestSilentRegistryIsNobodysProblem(t *testing.T) {
	f := newShelf(t)
	app := f.addApp(nil, nil, nil)
	f.live(app.ID)
	f.away = errors.New("no route")
	f.round(0)
	f.round(time.Hour)
	if len(f.asked) != 1 || f.told() != 0 {
		t.Fatalf("asked %d times, told %d", len(f.asked), f.told())
	}
	if v := f.news(app); v.CheckedAt != 0 || v.Newer {
		t.Errorf("claims to know something: %+v", v)
	}
	f.away = nil
	f.round(day)
	if f.news(app).CheckedAt == 0 {
		t.Error("not asked again the next night")
	}
}

func TestImageUpdatesItself(t *testing.T) {
	f := newShelf(t)
	ctx := context.Background()
	app := f.addApp(func(a *core.App) { a.AutoDeploy = true }, nil, nil)
	first := f.live(app.ID)
	f.round(0)
	f.push("second")
	f.round(day)
	d := f.newest(app)
	if d.Status != core.DeployLive || d.Trigger != core.TriggerImage || d.Artifact != "nginx:1@second" || f.told() != 0 || len(f.saved) != 0 {
		t.Fatalf("%s %s %s, %d messages, backups %v", d.Status, d.Trigger, d.Artifact, f.told(), f.saved)
	}
	// Somebody goes back. The same content must not come again, only the next one.
	back, err := f.Rollback(ctx, app.ID, first.ID, "user_1")
	f.must(err)
	f.wait(back.ID)
	f.round(day)
	if d := f.newest(app); d.ID != back.ID {
		t.Fatalf("version %d undid what a person decided", d.Number)
	}
	f.push("third")
	f.drv.with(func() { f.drv.behave = func(core.InstanceSpec, *core.Instance) error { return errDown } })
	f.round(day)
	bad := f.newest(app)
	if bad.Status != core.DeployFailed || f.app(app).CurrentID != back.ID || !f.news(app).Newer {
		t.Fatalf("a version that does not work: %s", bad.Status)
	}
	f.round(day)
	if d := f.newest(app); d.ID != bad.ID {
		t.Error("what did not work is tried every night")
	}
}

func TestDataIsCopiedBeforeAnUpdate(t *testing.T) {
	f := newShelf(t)
	app := f.addApp(func(a *core.App) { a.AutoDeploy = true }, nil, []core.Volume{{Name: "data", Path: "/data"}})
	live := f.live(app.ID)
	f.push("second")
	f.broken = errors.New("disk full")
	f.round(0)
	f.round(time.Hour)
	if len(f.saved) != 1 || f.newest(app).ID != live.ID {
		t.Fatalf("no backup, but the version changed; %d tries", len(f.saved))
	}
	f.broken = nil
	f.round(day)
	if d := f.newest(app); len(f.saved) != 2 || d.Trigger != core.TriggerImage || d.Status != core.DeployLive {
		t.Fatalf("%d backups, %s %s", len(f.saved), d.Trigger, d.Status)
	}
}

func TestUpdateWaitsForQuietTimes(t *testing.T) {
	f := newShelf(t)
	app := f.addApp(func(a *core.App) { a.AutoDeploy = true }, nil, []core.Volume{{Name: "data", Path: "/data"}})
	live := f.live(app.ID)
	f.must(f.st.SetRelease(context.Background(), app.ID, core.Release{First: "2026-03-01", Last: "2026-03-03"}))
	f.push("second")
	f.round(0)
	f.round(day) // still quiet
	if f.newest(app).ID != live.ID || len(f.saved) != 0 {
		t.Fatal("something happened in a time in which nothing should")
	}
	f.round(13 * time.Hour) // 4 March, one o'clock
	if d := f.newest(app); d.Status != core.DeployLive || d.Trigger != core.TriggerImage || len(f.saved) != 1 {
		t.Fatalf("%s %s, %d backups", d.Status, d.Trigger, len(f.saved))
	}
}

func TestSwitchTakesUpWhatPeopleWereToldAbout(t *testing.T) {
	f := newShelf(t)
	app := f.addApp(nil, nil, nil)
	f.live(app.ID)
	f.push("second")
	f.round(0)
	yes := true
	if _, _, err := f.saveApp(context.Background(), &core.Principal{UserID: "user_1", RoleID: core.RoleOwner}, app.ID, patchBody{AutoDeploy: &yes}); err != nil {
		t.Fatal(err)
	}
	f.round(imageRound)
	if d := f.newest(app); d.Trigger != core.TriggerImage || d.Status != core.DeployLive {
		t.Fatalf("%s %s", d.Trigger, d.Status)
	}
}

func TestDatabasesStayInTheirMainVersion(t *testing.T) {
	f := newShelf(t)
	for image, fine := range map[string]bool{
		"postgres:18-alpine": true, "postgres:latest": false, "postgres": false, "postgres:alpine3.20": false, "docker.io/library/mysql:lts": false,
		"pgvector/pgvector:pg17": true, "timescale/timescaledb:latest-pg17": true, "ghcr.io/me/redis:v8": true, "nginx:latest": true, "n8nio/n8n": true,
		"nginx@sha256:" + strings.Repeat("0", 64): false,
	} {
		app := core.App{Source: core.SourceImage, Driver: core.DriverDocker, Image: image}
		if got := checkSelfUpdate(app, f.isDatabase(app)) == nil; got != fine {
			t.Errorf("%s: %v", image, got)
		}
	}
	app := f.addApp(func(a *core.App) { a.Image = "postgres:latest" }, nil, nil)
	yes := true
	_, _, err := f.saveApp(context.Background(), &core.Principal{UserID: "user_1", RoleID: core.RoleOwner}, app.ID, patchBody{AutoDeploy: &yes})
	if e := (*core.Error)(nil); !errors.As(err, &e) || e.Code != "no_main_version" {
		t.Errorf("%v", err)
	}
	// Even when the switch got there in another way, people decide.
	old := f.addApp(func(a *core.App) { a.Image, a.AutoDeploy = "postgres:latest", true }, nil, nil)
	live := f.live(old.ID)
	f.push("second")
	f.round(0)
	if f.newest(old).ID != live.ID || f.told() != 1 {
		t.Errorf("a database went on by itself, or nobody heard of it")
	}
}

func TestOfferOfTheCatalogue(t *testing.T) {
	for _, c := range []struct {
		have, offer  string
		database, is bool
	}{
		{"wordpress:7.1-php8.4-apache", "wordpress:7.2-php8.4-apache", false, true},
		{"wordpress:7.1-php8.3-apache", "wordpress:7.2-php8.4-apache", false, true},
		{"wordpress:7.1-php8.4-fpm", "wordpress:7.2-php8.4-apache", false, false},
		{"wordpress:7.2-php8.4-apache", "wordpress:7.2-php8.4-apache", false, false},
		{"wordpress:7.10-apache", "wordpress:7.2-apache", false, false},
		{"mine/wordpress:7.1", "wordpress:7.2", false, false},
		{"n8nio/n8n:2.4", "n8nio/n8n:2", false, false}, // 2 may be older or newer
		{"nextcloud:34-apache", "nextcloud:35-apache", false, true},
		{"nextcloud:33-apache", "nextcloud:35-apache", false, false},
		{"metabase/metabase:v0.63.x", "metabase/metabase:v0.64.x", false, true},
		{"vaultwarden/server:latest-alpine", "vaultwarden/server:latest-alpine", false, false},
		{"postgres:17-alpine", "postgres:18-alpine", true, false},
		{"mysql:8.0", "mysql:8.4", true, true},
	} {
		if got := isNewerTag(c.have, c.offer, c.database); got != c.is {
			t.Errorf("%s → %s: %v", c.have, c.offer, got)
		}
	}
}

func TestNextNight(t *testing.T) {
	for _, c := range []struct{ now, day int }{{0, 3}, {3, 3}, {12, 3}, {21, 3}, {23, 4}} {
		now := time.Date(2026, 3, 2, c.now, 0, 0, 0, time.Local)
		if at := nextNight(now); at.Hour() != imageHour || at.Day() != c.day {
			t.Errorf("at %d o'clock: %v", c.now, at)
		}
	}
}

func TestImageNewsOfAnotherImageDoNotCount(t *testing.T) {
	f := newShelf(t)
	app := f.addApp(nil, nil, nil)
	f.live(app.ID)
	app = f.app(app)
	if v := f.newsView(app, store.ImageNews{Image: "nginx:0", AnsweredAt: 5, NewerThan: app.CurrentID}); v.Newer || v.CheckedAt != 0 {
		t.Errorf("%+v", v)
	}
}

// Weeks without new versions must not mean weeks of questions every ten minutes.
func TestLongQuietTimeAsksOnceANight(t *testing.T) {
	f := newShelf(t)
	app := f.addApp(func(a *core.App) { a.AutoDeploy = true }, nil, nil)
	f.live(app.ID)
	f.must(f.st.SetRelease(context.Background(), app.ID, core.Release{First: "2026-03-01", Last: "2026-03-20"}))
	f.push("second")
	for range 4 {
		f.round(imageRound)
	}
	if len(f.asked) != 1 {
		t.Fatalf("the registry was asked %d times within the hour", len(f.asked))
	}
	f.round(20 * day)
	if d := f.newest(app); d.Trigger != core.TriggerImage || d.Status != core.DeployLive {
		t.Errorf("%s %s", d.Trigger, d.Status)
	}
}

// An engine that may download nothing more today goes on with the copy it has. That is no newer version.
func TestNothingRestartsForTheSameContent(t *testing.T) {
	f := newShelf(t)
	app := f.addApp(func(a *core.App) { a.AutoDeploy = true }, nil, nil)
	live := f.live(app.ID)
	f.digest = "second" // the download still brings the first
	f.round(0)
	d := f.newest(app)
	if d.Status != core.DeployFailed || f.app(app).CurrentID != live.ID || !f.news(app).Newer {
		t.Fatalf("%s, live: %v, %+v", d.Status, f.app(app).CurrentID == live.ID, f.news(app))
	}
	f.until("the message", func() bool { return slices.Contains(f.notes.kinds(), core.EventDeployFailed) }) // it goes out after the state is saved

	f.digest = "third" // another name for the same content
	f.drv.with(func() { f.drv.renamed = "third" })
	f.round(day)
	if d := f.newest(app); d.Status != core.DeploySkipped || f.app(app).CurrentID != live.ID {
		t.Fatalf("%s", d.Status)
	}
	f.round(day)
	if f.news(app).Newer {
		t.Error("the same content counts as newer")
	}
}

// While one app is copied, people go on working with the others.
func TestARoundSeesWhatChangedMeanwhile(t *testing.T) {
	f := newShelf(t)
	first := f.addApp(func(a *core.App) { a.AutoDeploy, a.CreatedAt = true, 1 }, nil, []core.Volume{{Name: "data", Path: "/data"}})
	second := f.addApp(func(a *core.App) { a.AutoDeploy, a.CreatedAt = true, 2 }, nil, nil)
	f.live(first.ID)
	live := f.live(second.ID)
	f.o.Backup = func(ctx context.Context, _ string) error {
		a := f.app(second)
		a.AutoDeploy = false
		return f.st.UpdateApp(ctx, a)
	}
	f.push("second")
	f.round(0)
	if d := f.newest(first); d.Trigger != core.TriggerImage {
		t.Fatalf("the first one: %s", d.Trigger)
	}
	if d := f.newest(second); d.ID != live.ID || f.told() != 1 {
		t.Errorf("switched off, and still version %d came by itself; %d messages", d.Number, f.told())
	}
}

// Every copy pushes an older one out, so a version that cannot begin must not cost one every hour.
func TestOneCopyANight(t *testing.T) {
	f := newShelf(t)
	app := f.addApp(func(a *core.App) { a.AutoDeploy = true }, nil, []core.Volume{{Name: "data", Path: "/data"}})
	f.live(app.ID)
	defer f.Hold(app.ID)()
	f.push("second")
	for range 5 {
		f.round(time.Hour)
	}
	if len(f.saved) != 1 {
		t.Errorf("%d copies in five hours", len(f.saved))
	}
}

func TestPinnedImageHasNoNews(t *testing.T) {
	f := newShelf(t)
	if v := f.newsView(core.App{Source: core.SourceImage, Driver: core.DriverDocker, Image: "nginx@sha256:" + strings.Repeat("0", 64)}, store.ImageNews{}); v != nil {
		t.Errorf("it can never be newer: %+v", v)
	}
}
