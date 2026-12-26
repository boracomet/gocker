package servers

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/deploy"
	"github.com/boracomet/gocker/internal/events"
	"github.com/boracomet/gocker/internal/runtime"
)

type table struct {
	mu     sync.Mutex
	routes []core.Route
}

func (r *table) Apply(all []core.Route)      { r.mu.Lock(); defer r.mu.Unlock(); r.routes = all }
func (r *table) LocalURL(slug string) string { return "http://" + slug + ".localhost" }
func (r *table) target(app string) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, x := range r.routes {
		if x.AppID == app {
			return x.Target
		}
	}
	return ""
}

type quietProxy struct{}

func (quietProxy) Retry(string)                             {}
func (quietProxy) Yield(bool)                               {}
func (quietProxy) Listening() bool                          { return true }
func (quietProxy) TakeCerts(map[string][]byte) (int, error) { return 0, nil }
func (quietProxy) Status() deploy.ProxyStatus               { return deploy.ProxyStatus{HTTP: ":80", HTTPS: ":443"} }

// TestRealServer moves a real app with its data between two real machines and back. It runs in CI only; the second
// machine is a container with its own Docker and SSH server:
//
//	GOCKER_SERVER_TEST=<address> GOCKER_SERVER_PASSWORD=<of root> go test -run TestRealServer ./internal/servers/
func TestRealServer(t *testing.T) {
	host := os.Getenv("GOCKER_SERVER_TEST")
	if host == "" {
		t.Skip("set GOCKER_SERVER_TEST to the address of a machine with Docker and SSH")
	}
	w := newWorld(t)
	local := runtime.NewDocker(runtime.DockerOptions{Dir: w.dir})
	drivers := core.NewDrivers(map[string]core.Driver{core.DriverDocker: local})
	w.s.o.Drivers, w.s.o.Local = drivers, local

	seen := w.ok("POST", "/servers/look", map[string]any{"host": host})
	r := w.ok("POST", "/servers", map[string]any{"name": "Far", "host": host, "user": "root", "hostKey": seen["hostKey"], "password": os.Getenv("GOCKER_SERVER_PASSWORD")})
	v := w.s.get(r["item"].(map[string]any)["id"].(string))
	id := v.row.ID
	w.s.check(t.Context(), v)
	if got := v.view(0); got.State != "ready" || got.Engine == "" || got.Arch == "" || !got.MemKnown {
		t.Fatalf("%+v", got)
	}

	routes := &table{}
	apps := deploy.New(deploy.Options{Store: w.st, Drivers: drivers, Fronts: w.s, Router: routes, Proxy: quietProxy{}, Bus: events.New(), Notify: w.notes, Audit: w.st, DataDir: w.dir,
		PublicIPs: func(context.Context) []string { return nil }})
	w.s.Changed = apps.Reroute
	shield := &fakeShield{shut: core.Shut{Watch: true}}
	visits := &fakeVisits{}
	w.s.Shelter, w.s.Visits = shield, visits
	ctx, cancel := context.WithCancel(t.Context())
	var wg sync.WaitGroup
	wg.Go(func() { w.s.Run(ctx) })
	wg.Go(func() { apps.Run(ctx) })
	t.Cleanup(func() {
		cancel()
		wg.Wait()
	})

	app := core.App{ID: core.NewID("app"), Slug: "blog", Name: "Blog", Source: core.SourceImage, Driver: core.DriverDocker, Image: "nginx:alpine", Port: 80, Web: true, Desired: core.StateRunning, CreatedBy: "u", CreatedAt: core.Now(), UpdatedAt: core.Now()}
	must(t, w.st.CreateApp(t.Context(), app, nil, []core.Volume{{Name: "pages", Path: "/usr/share/nginx/html"}}))
	for _, d := range []struct {
		host  string
		https bool
	}{{"blog.example.com", false}, {"safe.localhost", true}} {
		_, err := w.st.DB.Exec(`INSERT INTO domains (id, app_id, host, https, created_at) VALUES (?, ?, ?, ?, 1)`, core.NewID("dom"), app.ID, d.host, d.https)
		must(t, err)
	}
	wait := func(d *core.Deployment, err error) core.Deployment {
		t.Helper()
		must(t, err)
		for end := time.Now().Add(4 * time.Minute); time.Now().Before(end); time.Sleep(200 * time.Millisecond) {
			got, err := w.st.Deployment(t.Context(), d.ID)
			must(t, err)
			if got.Status == core.DeployLive {
				return got
			}
			if got.FinishedAt != 0 {
				t.Fatalf("%s: %s", got.Status, got.Error.EN)
			}
		}
		t.Fatal("it takes too long")
		return core.Deployment{}
	}
	inside := func(place, instance, script string) string {
		t.Helper()
		var out bytes.Buffer
		code, err := drivers.Get(place).(core.Execer).Exec(t.Context(), instance, core.ExecSpec{Cmd: []string{"sh", "-c", script}, Stdout: &out, Stderr: &out})
		if err != nil || code != 0 {
			t.Fatalf("%s: %d %v %s", script, code, err, &out)
		}
		return out.String()
	}
	instance := func(place string) string {
		t.Helper()
		list, err := drivers.Get(place).List(t.Context())
		must(t, err)
		for _, in := range list {
			if in.AppID == app.ID && in.Running {
				return in.ID
			}
		}
		return ""
	}
	// Dials the server whatever name is asked for.
	browser := &http.Client{Timeout: 10 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		Transport: &http.Transport{DisableKeepAlives: true, TLSClientConfig: &tls.Config{InsecureSkipVerify: true}, DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			_, port, _ := net.SplitHostPort(addr)
			return (&net.Dialer{}).DialContext(ctx, network, net.JoinHostPort(host, port))
		}}}
	visit := func(url string) (int, string, string) {
		res, err := browser.Get(url)
		if err != nil {
			return 0, err.Error(), ""
		}
		defer res.Body.Close()
		raw, _ := io.ReadAll(res.Body)
		return res.StatusCode, string(raw), res.Header.Get("Location")
	}
	until := func(what string, ok func() bool) {
		t.Helper()
		for end := time.Now().Add(2 * time.Minute); !ok(); time.Sleep(300 * time.Millisecond) {
			if time.Now().After(end) {
				t.Fatalf("waited too long for %s: %+v", what, v.view(0))
			}
		}
	}

	here, there := core.DriverDocker, core.Place(core.DriverDocker, id)
	wait(apps.Deploy(t.Context(), core.DeployRequest{AppID: app.ID, Trigger: core.TriggerManual}))
	inside(here, instance(here), `cd /usr/share/nginx/html && echo "written here" > x.txt && ln -s x.txt link && mkdir -p deep && head -c 3000000 /dev/urandom > deep/big && chown 101:101 deep/big && chmod 600 deep/big && chmod 755 . `)
	sums := inside(here, instance(here), `cd /usr/share/nginx/html && find . | sort | xargs ls -ldn | awk '{print $1,$3,$4,$5,$9}' && sha256sum deep/big`)

	d := wait(apps.Move(t.Context(), app.ID, id, "u"))
	if d.ServerID != id || instance(here) != "" {
		t.Fatalf("%+v, still here: %q", d, instance(here))
	}
	if got := inside(there, instance(there), `cd /usr/share/nginx/html && find . | sort | xargs ls -ldn | awk '{print $1,$3,$4,$5,$9}' && sha256sum deep/big`); got != sums {
		t.Fatalf("the data differs:\n%s\n%s", sums, got)
	}
	// The panel reaches it through the SSH connection.
	res, err := http.Get("http://" + routes.target(app.ID) + "/x.txt")
	must(t, err)
	raw, _ := io.ReadAll(res.Body)
	_ = res.Body.Close()
	if string(raw) != "written here\n" {
		t.Errorf("through the panel: %q", raw)
	}
	// Visitors reach it at the server.
	until("the site on the server", func() bool {
		code, body, _ := visit("http://blog.example.com/x.txt")
		return code == 200 && body == "written here\n"
	})
	if code, _, to := visit("http://safe.localhost/x.txt?a=1"); code != 308 || to != "https://safe.localhost/x.txt?a=1" {
		t.Errorf("http: %d %q", code, to)
	}
	until("https on the server", func() bool {
		code, body, _ := visit("https://safe.localhost/x.txt")
		return code == 200 && body == "written here\n"
	})
	if code, _, _ := visit("http://nobody.example.com/"); code != 404 {
		t.Errorf("an unknown name: %d", code)
	}
	// The log there tells who came, a ban keeps him out, and its end lets him in again. The same for his country.
	if got := w.s.Sheltered(); len(got) != 1 {
		t.Fatalf("%+v", got)
	}
	page := func() int { code, _, _ := visit("http://blog.example.com/x.txt"); return code }
	var me netip.Prefix
	until("the visit in the log: "+w.s.Sheltered()[0].Problem.EN, func() bool {
		page()
		shield.mu.Lock()
		defer shield.mu.Unlock()
		for _, x := range shield.seen {
			if x.AppID == app.ID && x.URI == "/x.txt" && x.Status == 200 {
				me = homeOf(x.Addr)
			}
		}
		return me.IsValid()
	})
	rule := func(rules bool, change func()) {
		shield.mu.Lock()
		change()
		shield.mu.Unlock()
		w.s.Spread(rules)
	}
	rule(false, func() { shield.out.Banned = []core.Ending{{Home: me, Until: time.Now().Add(time.Hour)}} })
	until("the ban on the server", func() bool { return page() == 403 })
	rule(false, func() { shield.out.Banned = nil })
	until("the end of the ban on the server", func() bool { return page() == 200 })
	rule(true, func() { shield.shut.Lands = []core.Lands{{Apps: []string{app.ID}, Nets: []netip.Prefix{me}}} })
	until("the closed country on the server", func() bool { return page() == 403 })
	rule(true, func() { shield.shut.Lands = nil })
	until("the open country on the server", func() bool { return page() == 200 })
	until("the panel to know that all of it is there", func() bool { got := w.s.Sheltered()[0]; return got.On && got.Watching })
	// The web server there counts every visit once, and stops whoever sends too much.
	for range 25 {
		visit("http://blog.example.com/nothing-here")
	}
	until("the visits of the app", func() bool { return visits.refused(app.ID) == 25 })
	must(t, w.st.SetGuard(t.Context(), app.ID, core.Guard{PerMinute: 10}))
	apps.Reroute(t.Context())
	until("the limit for one visitor", func() bool { return page() == 429 })
	// The worst moment: the broom begins anew with each minute, while the configuration and the cut of the line come.
	time.Sleep(time.Until(time.Now().Truncate(time.Minute).Add(time.Minute - 100*time.Millisecond)))
	must(t, w.st.SetGuard(t.Context(), app.ID, core.Guard{}))
	apps.Reroute(t.Context())
	until("the end of the limit", func() bool { return page() == 200 })
	// The panel's connection is no part of that way.
	v.link.mu.Lock()
	line := v.link.client
	v.link.mu.Unlock()
	if line != nil {
		_ = line.Close() // it is cut, and the panel comes back by itself
	}
	for range 5 {
		if code, _, _ := visit("http://blog.example.com/nothing-here"); code != 404 {
			t.Errorf("without the panel's line: %d", code)
		}
	}
	looked := time.Time{}
	for end := time.Now().Add(150 * time.Second); visits.refused(app.ID) < 30 && time.Now().Before(end); time.Sleep(300 * time.Millisecond) {
		if time.Since(looked) > 4*time.Second {
			looked = time.Now()
			said, err := exec.Command("docker", "exec", "far", "sh", "-c", `f=$(docker ps -q --filter label=dev.gocker.front); docker exec $f sh -c 'date +%s; cd /dev/shm/gocker; echo "eye $(cat eye) last $(cat last)"; ls /config/visits | tail -n 3; wc -c /dev/shm/gocker-visits; cat /dev/shm/gocker-visits | cut -c1-500 | tail -n 3; grep -c gocker-visits /config/gocker.json; ps -o pid,etime,args | cut -c1-60; tail -n 6 /config/visits/$(ls /config/visits | tail -n 1)' 2>&1`).CombinedOutput()
			t.Logf("%s refused %d, %v\n%s", looked.Format(time.TimeOnly), visits.refused(app.ID), err, said)
		}
	}
	until("what was counted without the panel", func() bool { return visits.refused(app.ID) >= 30 })
	if got := w.s.Sheltered()[0]; !got.On {
		t.Errorf("the cut line cost the server its protection: %+v", got)
	}
	if got := visits.refused(app.ID); got != 30 {
		t.Errorf("%d visits, 30 came", got)
	}
	v.link.close()
	if code, _, _ := visit("http://blog.example.com/x.txt"); code != 200 {
		t.Errorf("without the panel: %d", code)
	}
	cancel()
	wg.Wait()

	// The panel starts again, finds everything, and the app comes home with what changed meanwhile.
	w.s, err = New(w.s.o)
	must(t, err)
	v = w.s.get(id)
	apps = deploy.New(deploy.Options{Store: w.st, Drivers: drivers, Fronts: w.s, Router: routes, Proxy: quietProxy{}, Bus: events.New(), Notify: w.notes, Audit: w.st, DataDir: w.dir,
		PublicIPs: func(context.Context) []string { return nil }})
	w.s.Changed = apps.Reroute
	again, stop := context.WithCancel(t.Context())
	var wg2 sync.WaitGroup
	wg2.Go(func() { w.s.Run(again) })
	wg2.Go(func() { apps.Run(again) })
	t.Cleanup(func() { stop(); wg2.Wait() })
	until("the app after a restart of the panel", func() bool { return routes.target(app.ID) != "" })
	inside(there, instance(there), `echo "written there" > /usr/share/nginx/html/x.txt`)
	wait(apps.Move(t.Context(), app.ID, "", "u"))
	if got := inside(here, instance(here), `cat /usr/share/nginx/html/link`); got != "written there\n" || instance(there) != "" {
		t.Errorf("back home: %q", got)
	}
	until("the end of the site there", func() bool { code, _, _ := visit("http://blog.example.com/x.txt"); return code == 0 })

	must(t, drivers.Get(here).Remove(context.Background(), instance(here)))
	for _, place := range []string{here, there} {
		if err := drivers.Get(place).RemoveVolume(context.Background(), app.ID, "pages"); err != nil && !errors.Is(err, core.ErrNotFound) {
			t.Error(place, err)
		}
	}
	_, err = w.st.DB.Exec(`DELETE FROM apps`)
	must(t, err)
	w.open()
	w.s.o.Drivers = drivers
	v = w.s.get(id)
	w.s.check(t.Context(), v)
	w.ok("DELETE", "/servers/"+id, nil)
	if _, err := open(t.Context(), v.row.target()); err == nil || !strings.Contains(err.Error(), "unable to authenticate") {
		t.Errorf("the server without the panel's key: %v", err)
	}
}
