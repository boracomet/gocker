package main

import (
	"bytes"
	"database/sql"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/boracomet/gocker/internal/config"
)

// TestRealFromOlder lets the version that people have work for a while and then puts this one in its place, with the
// same data: accounts, roles, keys, secrets, apps with what they stored and the history are there, and what was running
// goes on. GOCKER_FROM_TEST names the program of that version. Its apps need Docker; without it the rest is tested.
func TestRealFromOlder(t *testing.T) {
	older := os.Getenv("GOCKER_FROM_TEST")
	if older == "" {
		t.Skip("needs GOCKER_FROM_TEST, the program of a published version")
	}
	withApps := exec.Command("docker", "info").Run() == nil
	if !withApps && os.Getenv("GOCKER_DOCKER_TEST") != "" {
		t.Fatal("Docker does not answer")
	}
	dir := t.TempDir()
	newer := filepath.Join(dir, "gocker")
	if runtime.GOOS == "windows" {
		newer += ".exe"
	}
	if out, err := exec.Command("go", "build", "-o", newer, "-ldflags", "-X main.version=v9.0.0", ".").CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	cfg := config.Config{DataDir: filepath.Join(dir, "data"), PanelAddr: freeAddr(t), HTTPAddr: freeAddr(t), HTTPSAddr: "off"}
	in := func(data, exe string, args ...string) *exec.Cmd {
		c := exec.Command(exe, args...)
		c.Env = append(os.Environ(), "GOCKER_DATA="+data, "GOCKER_ADDR="+cfg.PanelAddr, "GOCKER_HTTP="+cfg.HTTPAddr, "GOCKER_HTTPS=off", "GOCKER_DB=", "GOCKER_SECRET=")
		return c
	}
	// run starts the panel and returns what ends it.
	run := func(exe string) (stop func()) {
		t.Helper()
		var said bytes.Buffer
		p := in(cfg.DataDir, exe, "serve")
		p.Stdout, p.Stderr = &said, &said
		if err := p.Start(); err != nil {
			t.Fatal(err)
		}
		ended := make(chan error, 1)
		go func() { ended <- p.Wait() }()
		over := false
		stop = func() {
			if over {
				return
			}
			over = true
			if runtime.GOOS == "windows" {
				_ = p.Process.Kill()
			} else {
				_ = p.Process.Signal(os.Interrupt)
			}
			select {
			case <-ended:
			case <-time.After(30 * time.Second):
				_ = p.Process.Kill()
				<-ended
				t.Errorf("%s does not stop", filepath.Base(exe))
			}
			if t.Failed() {
				t.Logf("%s said:\n%s", filepath.Base(exe), said.String())
			}
		}
		t.Cleanup(stop)
		eventually(t, "the panel to answer", time.Minute, func() bool {
			select {
			case err := <-ended:
				ended <- err
				over = true
				t.Fatalf("%s ended: %v\n%s", filepath.Base(exe), err, said.String())
			default:
			}
			res, err := http.Get("http://" + cfg.PanelAddr + "/healthz")
			return err == nil && res.Body.Close() == nil && res.StatusCode == 200
		})
		return stop
	}
	docker := func(args ...string) string {
		t.Helper()
		out, err := exec.Command("docker", args...).CombinedOutput()
		if err != nil {
			t.Fatalf("docker %v: %v: %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	container := func(app string) string { return docker("ps", "-q", "--filter", "label=dev.gocker.app="+app) }

	// The version from before.
	said, _ := exec.Command(older, "version").Output()
	hasTasks := !strings.Contains(string(said), "0.2.") // scheduled ones came with 0.3
	stop := run(older)
	out, err := in(cfg.DataDir, older, "setup-token").CombinedOutput()
	_, token, found := strings.Cut(string(out), "token=")
	if err != nil || !found {
		t.Fatalf("%v: %s", err, out)
	}
	owner := newBrowser(t, cfg.PanelAddr)
	owner.call("POST", "/setup", m{"token": strings.Fields(token)[0], "name": "Bora", "email": "owner@example.com", "password": e2ePassword, "locale": "tr"}, nil, 200)
	owner.call("PUT", "/settings/security", m{"requireTwoFactor": "off", "checkBreaches": false, "sessionDays": 7}, nil, 200)
	var key struct{ Token string }
	owner.call("POST", "/me/tokens", m{"name": "CI", "readOnly": false, "days": 0}, &key, 200)

	var page, base appAnswer
	const kept, secret, name = "written with the version from before", "s3cret-of-the-shop", "shop.example.test"
	grants := []m{}
	var rows func(sql string) string
	if withApps {
		owner.call("POST", "/apps", m{"name": "Page", "source": "image", "driver": "docker", "image": "nginx:alpine", "port": 80, "web": true, "memoryMb": 96,
			"env":     []m{{"key": "PLAIN", "value": "seen"}, {"key": "HIDDEN", "value": secret, "secret": true}},
			"volumes": []m{{"name": "data", "path": "/usr/share/nginx/html"}}}, &page, 200)
		owner.call("POST", "/apps", m{"name": "Base", "source": "template", "templateId": "postgresql"}, &base, 200)
		s := site{t, owner, cfg, page.Item.ID, page.Item.Slug}
		s.waitLive(1)
		site{t, owner, cfg, base.Item.ID, base.Item.Slug}.waitLive(1)
		docker("exec", container(page.Item.ID), "sh", "-c", "echo '"+kept+"' > /usr/share/nginx/html/index.html")
		rows = func(sql string) string {
			t.Helper()
			return docker("exec", container(base.Item.ID), "sh", "-c", `psql -tA -U "${POSTGRES_USER:-postgres}" "${POSTGRES_DB:-postgres}" -c "`+sql+`"`)
		}
		eventually(t, "the database", time.Minute, func() bool {
			return exec.Command("docker", "exec", container(base.Item.ID), "pg_isready").Run() == nil
		})
		rows("CREATE TABLE orders (what text)")
		rows("INSERT INTO orders VALUES ('" + kept + "')")
		owner.call("POST", "/apps/"+page.Item.ID+"/domains", m{"host": name, "https": false}, nil, 200)
		owner.call("POST", "/apps/"+page.Item.ID+"/deploy", m{}, nil, 200)
		s.waitLive(2)
		if hasTasks {
			owner.call("POST", "/apps/"+page.Item.ID+"/tasks", m{"name": "Every night", "command": "echo " + secret, "schedule": "30 3 * * *", "timeout": 60, "enabled": true}, nil, 200)
		}
		grants = append(grants, m{"kind": "app", "targetId": page.Item.ID, "level": "use"})
		t.Cleanup(func() {
			for _, a := range []appAnswer{page, base} {
				if ids := strings.Fields(docker("ps", "-aq", "--filter", "label=dev.gocker.app="+a.Item.ID)); len(ids) > 0 {
					docker(append([]string{"rm", "-fv"}, ids...)...)
				}
			}
		})
	}
	owner.call("POST", "/roles", m{"name": "Shop", "description": "one app", "caps": []string{"monitoring.view"}, "grants": grants}, nil, 200)
	type roles struct {
		Items []struct {
			ID, Name string
			Caps     []string
			Grants   []struct{ Kind, TargetID, Level string }
		}
	}
	shopRole := func(b *browser) string {
		t.Helper()
		var all roles
		b.call("GET", "/roles", nil, &all, 200)
		i := slices.IndexFunc(all.Items, func(r struct {
			ID, Name string
			Caps     []string
			Grants   []struct{ Kind, TargetID, Level string }
		}) bool {
			return r.Name == "Shop"
		})
		if i < 0 {
			t.Fatalf("the role is not there: %+v", all)
		}
		r := all.Items[i]
		if !slices.Equal(r.Caps, []string{"monitoring.view"}) || len(r.Grants) != len(grants) || len(grants) == 1 && (r.Grants[0].TargetID != page.Item.ID || r.Grants[0].Level != "use") {
			t.Errorf("the role changed: %+v", r)
		}
		return r.ID
	}
	var invite struct{ Link string }
	owner.call("POST", "/invites", m{"email": "helper@example.com", "roleId": shopRole(owner)}, &invite, 200)
	helper := newBrowser(t, cfg.PanelAddr)
	helper.call("POST", "/auth/invite/"+invite.Link[strings.LastIndex(invite.Link, "/")+1:], m{"name": "Ada", "password": "another-long-password-77", "locale": "en"}, nil, 200)
	var before struct{ Items []struct{ ID, Action string } }
	owner.call("GET", "/audit?limit=100", nil, &before, 200)
	running := []string{}
	if withApps {
		running = append(running, container(page.Item.ID), container(base.Item.ID))
	}
	copied := filepath.Join(dir, "copy")
	if out, err := in(cfg.DataDir, older, "backup", copied).CombinedOutput(); err != nil {
		t.Fatalf("backup: %v: %s", err, out)
	}
	stop()
	untouched := func(when string) {
		t.Helper()
		if withApps {
			if now := []string{container(page.Item.ID), container(base.Item.ID)}; !slices.Equal(now, running) {
				t.Errorf("%s the apps were started again: %v, before %v", when, now, running)
			}
		}
	}

	// The way back, step by step as in the installer: this one has opened the data, the version from before does not
	// touch it any more, and works again once its copy is back.
	was := schema(t, cfg)
	run(newer)()
	if schema(t, cfg) != was { // otherwise the version from before may go on with it, and would run without an end here
		if out, err := in(cfg.DataDir, older, "serve").CombinedOutput(); err == nil || !strings.Contains(string(out), "newer Gocker") {
			t.Fatalf("the version from before opened newer data: %v: %s", err, out)
		}
	}
	if out, err := in(cfg.DataDir, older, "restore", copied).CombinedOutput(); err != nil {
		t.Fatalf("restore: %v: %s", err, out)
	}
	stop = run(older)
	// A copy holds no sessions, so everybody signs in again.
	owner.call("GET", "/me", nil, nil, 401)
	owner.call("POST", "/auth/login", m{"email": "owner@example.com", "password": e2ePassword}, nil, 200)
	helper.call("POST", "/auth/login", m{"email": "helper@example.com", "password": "another-long-password-77"}, nil, 200)
	shopRole(owner)
	if withApps {
		s := site{t, owner, cfg, page.Item.ID, page.Item.Slug}
		eventually(t, "the page after going back", time.Minute, func() bool { code, body := s.visit(); return code == 200 && strings.Contains(body, kept) })
	}
	untouched("after going back")
	stop()

	// This one, with the same data, to stay.
	stop = run(newer)
	untouched("after the update")
	var me struct {
		User    struct{ Email string }
		Version string
	}
	owner.call("GET", "/me", nil, &me, 200) // still signed in
	if me.User.Email != "owner@example.com" || me.Version != "v9.0.0" {
		t.Errorf("%+v", me)
	}
	again := newBrowser(t, cfg.PanelAddr)
	again.call("POST", "/auth/login", m{"email": "owner@example.com", "password": e2ePassword}, nil, 200)
	newBrowser(t, cfg.PanelAddr).call("POST", "/auth/login", m{"email": "helper@example.com", "password": "another-long-password-77"}, nil, 200)
	shopRole(again)
	var security struct{ SessionDays int }
	again.call("GET", "/settings/security", nil, &security, 200)
	if security.SessionDays != 7 {
		t.Errorf("sessions last %d days", security.SessionDays)
	}
	var after struct{ Items []struct{ ID, Action string } }
	again.call("GET", "/audit?limit=100", nil, &after, 200)
	for _, a := range before.Items {
		if !slices.Contains(after.Items, a) {
			t.Errorf("gone from the history: %+v", a)
		}
	}
	for _, p := range []string{"/apps", "/deployments", "/repos", "/git/accounts", "/drivers", "/catalog", "/proxy", "/system", "/metrics?range=1h", "/metrics/apps", "/alerts", "/security", "/users", "/invites",
		"/roles/options", "/me/sessions", "/me/tokens", "/mail/settings", "/channels", "/access", "/tunnel", "/backups", "/scans", "/scan/settings",
		"/projects", "/servers", "/variables", "/registries", "/update", "/terminal", "/files/machine", "/files/transfers"} { // the last line came with this version
		again.call("GET", p, nil, nil, 200)
	}
	byKey := func(method, path string, want int) (body []byte) {
		t.Helper()
		req, _ := http.NewRequest(method, again.base+path, strings.NewReader("{}"))
		req.Header.Set("Authorization", "Bearer "+key.Token)
		req.Header.Set("Content-Type", "application/json")
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		body, _ = io.ReadAll(res.Body)
		if res.StatusCode != want {
			t.Errorf("%s %s with the key: status %d, want %d: %s", method, path, res.StatusCode, want, body)
		}
		return body
	}
	byKey("GET", "/apps", 200)
	byKey("GET", "/files?place=&path=/", 403) // a key from before does not see what came with the update and is only for people
	byKey("POST", "/terminal/tickets", 403)

	if withApps {
		s := site{t, again, cfg, page.Item.ID, page.Item.Slug}
		seen := func(when string) {
			t.Helper()
			eventually(t, "the page "+when, time.Minute, func() bool { code, body := s.visit(); return code == 200 && strings.Contains(body, kept) })
			req, _ := http.NewRequest("GET", "http://"+cfg.HTTPAddr+"/", nil)
			req.Host = name
			res, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			body, _ := io.ReadAll(res.Body)
			res.Body.Close()
			if res.StatusCode != 200 || !strings.Contains(string(body), kept) {
				t.Errorf("%s under its own name: %d %.100s", when, res.StatusCode, body)
			}
			if got := docker("exec", container(page.Item.ID), "sh", "-c", `echo "$PLAIN $HIDDEN"`); got != "seen "+secret {
				t.Errorf("%s the app gets %q", when, got)
			}
			if got := docker("inspect", "-f", "{{.HostConfig.Memory}}", container(page.Item.ID)); got != fmt.Sprint(96<<20) {
				t.Errorf("%s the app may use %s bytes", when, got)
			}
		}
		seen("after the update")
		if hasTasks {
			var tasks struct {
				Items []struct{ ID, Name, Command, Schedule, Service string }
			}
			again.call("GET", "/apps/"+page.Item.ID+"/tasks", nil, &tasks, 200)
			if len(tasks.Items) != 1 || tasks.Items[0].Command != "echo "+secret || tasks.Items[0].Schedule != "30 3 * * *" || tasks.Items[0].Service != "" {
				t.Fatalf("the scheduled tasks: %+v", tasks)
			}
			again.call("POST", "/apps/"+page.Item.ID+"/tasks/"+tasks.Items[0].ID+"/run", m{}, nil, 200)
			eventually(t, "the task to run", time.Minute, func() bool {
				var its struct{ Runs []struct{ Status string } }
				again.call("GET", "/apps/"+page.Item.ID+"/tasks/"+tasks.Items[0].ID+"/runs", nil, &its, 200)
				return len(its.Runs) == 1 && its.Runs[0].Status == "ok"
			})
		}
		var theirs struct{ Items []struct{ ID string } }
		helper.call("GET", "/apps", nil, &theirs, 200)
		if len(theirs.Items) != 1 || theirs.Items[0].ID != page.Item.ID {
			t.Errorf("the helper sees %+v", theirs)
		}
		helper.call("PATCH", "/apps/"+page.Item.ID, m{"name": "Mine"}, nil, 403)

		byKey("POST", "/apps/"+page.Item.ID+"/deploy", 200)
		s.waitLive(3)
		seen("after a new version")
		var list struct {
			Items []struct {
				ID          string
				Number      int
				CanRollback bool
			}
		}
		again.call("GET", "/apps/"+page.Item.ID+"/deployments", nil, &list, 200)
		var first string
		for _, d := range list.Items {
			if d.Number == 1 && d.CanRollback {
				first = d.ID
			}
		}
		if len(list.Items) != 3 || first == "" {
			t.Fatalf("the versions: %+v", list)
		}
		var back struct{ Deployment struct{ Number int } }
		again.call("POST", "/apps/"+page.Item.ID+"/rollback", m{"deploymentId": first}, &back, 200)
		s.waitLive(back.Deployment.Number)
		seen("after going back")

		if got := rows("SELECT what FROM orders"); got != kept {
			t.Errorf("the database holds %q", got)
		}
		again.call("POST", "/apps/"+base.Item.ID+"/deploy", m{}, nil, 200)
		site{t, again, cfg, base.Item.ID, base.Item.Slug}.waitLive(2)
		eventually(t, "the database", time.Minute, func() bool {
			return exec.Command("docker", "exec", container(base.Item.ID), "pg_isready").Run() == nil
		})
		if got := rows("SELECT what FROM orders"); got != kept {
			t.Errorf("after a new version the database holds %q", got)
		}
	}
	stop()

	// A copy that the version from before made opens here, too.
	other := filepath.Join(dir, "other")
	if out, err := in(other, newer, "restore", copied).CombinedOutput(); err != nil {
		t.Fatalf("restore: %v: %s", err, out)
	}
	cfg.DataDir = other
	stop = run(newer)
	newBrowser(t, cfg.PanelAddr).call("POST", "/auth/login", m{"email": "owner@example.com", "password": e2ePassword}, nil, 200)
	stop()
}

// schema is how far the database of a panel that is stopped has been brought up to date.
func schema(t *testing.T, cfg config.Config) (n int) {
	t.Helper()
	db, err := sql.Open("sqlite", cfg.Path(config.DatabaseFile))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.QueryRow(`PRAGMA user_version`).Scan(&n); err != nil || n == 0 {
		t.Fatalf("version of the data: %d, %v", n, err)
	}
	return n
}
