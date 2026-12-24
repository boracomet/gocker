package servers

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"slices"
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

func (quietProxy) Retry(string)               {}
func (quietProxy) Status() deploy.ProxyStatus { return deploy.ProxyStatus{HTTP: ":80", HTTPS: ":443"} }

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
	// The panel's connection is no part of that way.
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
	apps = deploy.New(deploy.Options{Store: w.st, Drivers: drivers, Fronts: w.s, Bridges: w.s, Router: routes, Proxy: quietProxy{}, Bus: events.New(), Notify: w.notes, Audit: w.st, DataDir: w.dir,
		PublicIPs: func(context.Context) []string { return nil }})
	w.s.Changed, w.s.Where = apps.Reroute, apps.Where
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
	// An app that keeps nothing runs on both machines, and apps find each other by name from one to the other.
	add := func(slug, server, also string, env ...core.EnvVar) core.App {
		a := core.App{ID: core.NewID("app"), Slug: slug, Name: slug, Source: core.SourceImage, Driver: core.DriverDocker, Image: "nginx:alpine", Port: 80, Web: true, Desired: core.StateRunning,
			ServerID: server, AlsoOn: core.Tags(also), CreatedBy: "u", CreatedAt: core.Now(), UpdatedAt: core.Now()}
		must(t, w.st.CreateApp(t.Context(), a, env, nil))
		wait(apps.Deploy(t.Context(), core.DeployRequest{AppID: a.ID, Trigger: core.TriggerManual}))
		return a
	}
	running := func(place, appID string) string {
		t.Helper()
		list, err := drivers.Get(place).List(t.Context())
		must(t, err)
		for _, in := range list {
			if in.AppID == appID && in.Running {
				return in.ID
			}
		}
		return ""
	}
	both := add("both", "", id)
	until("a copy on each machine", func() bool { return running(here, both.ID) != "" && running(there, both.ID) != "" })
	for place, says := range map[string]string{here: "here", there: "there"} {
		inside(place, running(place, both.ID), "echo "+says+" > /usr/share/nginx/html/index.html")
	}
	answers := func() string {
		routes.mu.Lock()
		var at []string
		for _, r := range routes.routes {
			if r.AppID == both.ID && r.Target != "" {
				at = append([]string{r.Target}, r.Also...)
			}
		}
		routes.mu.Unlock()
		quick, said := http.Client{Timeout: 5 * time.Second}, []string{}
		for _, a := range at {
			if res, err := quick.Get("http://" + a + "/"); err == nil {
				raw, _ := io.ReadAll(res.Body)
				_ = res.Body.Close()
				said = append(said, strings.TrimSpace(string(raw)))
			}
		}
		slices.Sort(said)
		return strings.Join(said, " ")
	}
	until("both to answer", func() bool { return answers() == "here there" })

	near := add("near", "", "")
	far := add("far", id, "", core.EnvVar{Key: "NEAR", Value: "http://near:80"})
	asks := add("asks", "", "", core.EnvVar{Key: "FAR", Value: "http://far:80"})
	inside(here, running(here, near.ID), `echo "I am near" > /usr/share/nginx/html/index.html`)
	inside(there, running(there, far.ID), `echo "I am far" > /usr/share/nginx/html/index.html`)
	if got := inside(here, running(here, asks.ID), `wget -T 20 -qO- "$FAR"`); got != "I am far\n" {
		t.Errorf("from the panel's machine to the server: %q", got)
	}
	if got := inside(there, running(there, far.ID), `wget -T 20 -qO- "$NEAR"`); got != "I am near\n" {
		t.Errorf("from the server to the panel's machine: %q", got)
	}

	// The other machine freezes: its connections do not break, they only say nothing any more.
	if box := os.Getenv("GOCKER_SERVER_CONTAINER"); box != "" {
		docker := func(what string) {
			t.Helper()
			if out, err := exec.Command("docker", what, box).CombinedOutput(); err != nil {
				t.Fatalf("%v %s", err, out)
			}
		}
		docker("pause")
		thaw := sync.OnceFunc(func() { docker("unpause") })
		defer thaw()
		began := time.Now()
		until("visitors to be kept from the frozen machine", func() bool {
			routes.mu.Lock()
			defer routes.mu.Unlock()
			return slices.ContainsFunc(routes.routes, func(r core.Route) bool { return r.AppID == both.ID && r.Target != "" && len(r.Also) == 0 })
		})
		t.Logf("nobody is sent to the frozen machine after %s", time.Since(began).Round(time.Second))
		if got := answers(); got != "here" {
			t.Errorf("while the other machine is frozen: %q", got)
		}
		thaw()
		until("the frozen machine to be back", func() bool { return answers() == "here there" })
		until("the way there to be back", func() bool {
			var out bytes.Buffer
			code, err := drivers.Get(here).(core.Execer).Exec(t.Context(), running(here, asks.ID), core.ExecSpec{Cmd: []string{"sh", "-c", `wget -T 5 -qO- "$FAR"`}, Stdout: &out, Stderr: io.Discard})
			return err == nil && code == 0 && out.String() == "I am far\n"
		})
	}
	for _, a := range []core.App{both, near, far, asks} {
		a, err := w.st.App(t.Context(), a.ID)
		must(t, err)
		must(t, apps.Delete(t.Context(), a, true))
	}
	if left := running(there, both.ID); left != "" {
		t.Errorf("a deleted app still runs on the server: %s", left)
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
