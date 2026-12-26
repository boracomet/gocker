package main

import (
	"context"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// countingNginx writes down every request with its body, and answers slowly after its start, as real apps do.
const countingNginx = `echo 'log_format got "$request_method $request_uri [$request_body]"; ` +
	`server { listen 80; access_log /dev/stdout got; location / { proxy_pass http://127.0.0.1:81; } } ` +
	`server { listen 81; access_log off; return 200 "I am awake"; }' > /etc/nginx/conf.d/default.conf && sleep 2 && exec nginx -g 'daemon off;'`

// realBox is a container as the engine describes it.
type realBox struct {
	id, started, pid string
	running          bool
	addrs            []string
}

// TestRealResting lets apps sleep and wakes them, runs a worker three times and keeps a project apart, with one restart
// of Gocker in the middle for all of them. It needs a container engine that it has for itself.
func TestRealResting(t *testing.T) {
	if os.Getenv("GOCKER_RESTING_TEST") != "1" {
		t.Skip("needs GOCKER_RESTING_TEST=1 and a container engine for itself")
	}
	docker := func(args ...string) (string, error) {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		out, err := exec.CommandContext(ctx, "docker", args...).CombinedOutput()
		return strings.TrimSpace(string(out)), err
	}
	must := func(t *testing.T, args ...string) string {
		t.Helper()
		out, err := docker(args...)
		if err != nil {
			t.Fatal(args, out, err)
		}
		return out
	}
	boxes := func(t *testing.T, s site) (out []realBox) {
		t.Helper()
		ids := strings.Fields(must(t, "ps", "-aq", "--no-trunc", "--filter", "label=dev.gocker.app="+s.id))
		if len(ids) == 0 {
			return nil
		}
		format := "{{.Id}} {{.State.StartedAt}} {{.State.Pid}} {{.State.Running}}{{range .NetworkSettings.Networks}} {{.IPAddress}}{{end}}"
		text, _ := docker(append([]string{"inspect", "-f", format}, ids...)...) // one may be gone by now
		for line := range strings.Lines(text) {
			if f := strings.Fields(line); len(f) >= 4 && slices.Contains(ids, f[0]) {
				out = append(out, realBox{id: f[0], started: f[1], pid: f[2], running: f[3] == "true", addrs: f[4:]})
			}
		}
		return out
	}
	only := func(t *testing.T, s site) realBox {
		t.Helper()
		all := boxes(t, s)
		if len(all) != 1 {
			t.Fatalf("%s has %d containers instead of one: %+v", s.slug, len(all), all)
		}
		return all[0]
	}

	cfg := newConfig(t)
	stop := runGocker(t, cfg)
	b := signIn(t, cfg)
	in := func(t *testing.T, s site) site { // the same app in a part of the test
		s.t, s.b = t, &browser{t, b.base, b.c}
		return s
	}
	var apps []site
	defer func() {
		b.call("POST", "/auth/confirm", m{"password": e2ePassword}, nil, 200)
		for _, s := range apps {
			b.call("DELETE", "/apps/"+s.id+"?data=1", nil, nil, 200)
		}
	}()
	create := func(name string, more m) site {
		t.Helper()
		body := m{"name": name, "source": "image", "driver": "docker", "image": "nginx:alpine", "port": 80, "web": true}
		maps.Copy(body, more)
		if body["source"] == "compose" {
			delete(body, "image")
			delete(body, "driver")
		}
		var a appAnswer
		b.call("POST", "/apps", body, &a, 200)
		s := site{t, b, cfg, a.Item.ID, a.Item.Slug}
		apps = append(apps, s)
		s.waitLive(1)
		return s
	}
	says := func(what string) m {
		return m{"runCmd": "echo 'this is " + what + "' > /usr/share/nginx/html/index.html && exec nginx -g 'daemon off;'"}
	}

	// The shortest time a person can choose is five minutes. One minute in the database saves the test the rest.
	drowsy := func(s site) {
		t.Helper()
		b.call("PATCH", "/apps/"+s.id, m{"sleepAfter": 5}, nil, 200)
		st, err := openStore(cfg)
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close()
		if _, err := st.DB.ExecContext(t.Context(), "UPDATE apps SET sleep_after=1 WHERE id=?", s.id); err != nil {
			t.Fatal(err)
		}
	}
	doze := create("Doze", m{"runCmd": countingNginx})
	stack := create("Stack", m{"source": "compose", "compose": m{"service": "web", "text": "services:\n  web:\n    image: traefik/whoami:v1.11.0\n  side:\n    image: nginx:alpine\n"}})
	dozeBox := only(t, doze)
	if _, err := os.Stat("/proc/" + dozeBox.pid); err != nil {
		t.Fatal("this test has to see the processes of the containers: ", err)
	}
	drowsy(doze)
	drowsy(stack)
	fallAsleep := func(t *testing.T, s site) {
		t.Helper()
		eventually(t, s.slug+" to fall asleep", 3*time.Minute, func() bool {
			return in(t, s).view().Item.State == "sleeping" && !slices.ContainsFunc(boxes(t, s), func(b realBox) bool { return b.running })
		})
	}
	starts := func(t *testing.T, s site, since time.Time) int {
		t.Helper()
		return len(strings.Fields(must(t, "events", "--since", fmt.Sprint(since.Unix()), "--until", fmt.Sprint(time.Now().Unix()+1),
			"--filter", "type=container", "--filter", "event=start", "--filter", "label=dev.gocker.app="+s.id, "--format", "{{.Actor.ID}}")))
	}

	// A project of its own, still open to the others.
	var project struct {
		Item struct {
			ID           string
			Environments []struct{ ID string }
		}
	}
	b.call("POST", "/projects", m{"name": "Shop", "environments": []string{"Live"}}, &project, 200)
	inside := func(in m) m { in["environmentId"] = project.Item.Environments[0].ID; return in }
	shop, stock := create("Shop", inside(says("shop"))), create("Stock", inside(says("stock")))
	tools := create("Tools", inside(m{"source": "compose", "compose": m{"service": "web", "text": "services:\n  web:\n    image: nginx:alpine\n    command: [\"sh\", \"-c\", \"echo 'this is tools' > /usr/share/nginx/html/index.html && exec nginx -g 'daemon off;'\"]\n"}}))
	blog := create("Blog", says("blog"))
	world := []site{shop, stock, tools, blog}
	opens := func(t *testing.T, from site, host, what string) bool {
		t.Helper()
		begun := time.Now()
		defer func() {
			if d := time.Since(begun); d > 3*time.Second {
				t.Logf("%s asked for %s for %v", from.slug, host, d.Round(time.Millisecond))
			}
		}()
		out, _ := docker("exec", only(t, from).id, "wget", "-q", "-T", "2", "-O", "-", "http://"+host+"/")
		return strings.Contains(out, "this is "+what)
	}
	// wrong tells who reaches whom against the rules.
	wrong := func(t *testing.T, apart bool) (out []string) {
		t.Helper()
		for _, from := range world {
			for _, to := range world {
				if from.id == to.id {
					continue
				}
				want := !apart || (from.id == blog.id) == (to.id == blog.id)
				if opens(t, from, to.slug, to.slug) != want {
					out = append(out, fmt.Sprintf("%s to %s by name should be %v", from.slug, to.slug, want))
				}
				for _, ip := range only(t, to).addrs {
					if !want && opens(t, from, ip, to.slug) {
						out = append(out, fmt.Sprintf("%s reaches %s at %s", from.slug, to.slug, ip))
					}
				}
			}
			if code, body := in(t, from).visit(); code != 200 || !strings.Contains(body, "this is "+from.slug) {
				out = append(out, fmt.Sprintf("a visitor of %s sees %d %s", from.slug, code, body))
			}
		}
		return out
	}
	become := func(t *testing.T, apart bool, when string) {
		t.Helper()
		var last []string
		defer func() {
			if len(last) > 0 {
				t.Logf("%s: %s", when, strings.Join(last, "\n"))
			}
		}()
		begun := time.Now()
		eventually(t, "the project to be as it should "+when, 90*time.Second, func() bool {
			look := time.Now()
			last = wrong(t, apart)
			t.Logf("%s: %d wrong after %v, looking took %v", when, len(last), look.Sub(begun).Round(time.Millisecond), time.Since(look).Round(time.Millisecond))
			return len(last) == 0
		})
	}
	turn := func(t *testing.T, apart bool, when string) {
		t.Helper()
		before := map[string]realBox{}
		for _, s := range world {
			before[s.id] = only(t, s)
		}
		(&browser{t, b.base, b.c}).call("PUT", "/projects/"+project.Item.ID+"/apart", m{"apart": apart}, nil, 200)
		become(t, apart, when)
		for _, s := range world {
			if now := only(t, s); now.id != before[s.id].id || now.started != before[s.id].started {
				t.Errorf("%s: %s was started again: %+v, before %+v", when, s.slug, now, before[s.id])
			}
		}
	}

	worker := create("Worker", m{"port": 0, "web": false, "runCmd": "exec sleep 100000"})
	running := func(t *testing.T) (ids []string) {
		t.Helper()
		for _, b := range boxes(t, worker) {
			if b.running {
				ids = append(ids, b.id)
			}
		}
		slices.Sort(ids)
		return ids
	}
	workers := func(t *testing.T, n int, what string) (ids []string) {
		t.Helper()
		eventually(t, what, 2*time.Minute, func() bool { ids = running(t); return len(ids) == n })
		return ids
	}

	t.Run("a worker in three copies", func(t *testing.T) {
		b := in(t, worker).b
		b.call("PATCH", "/apps/"+worker.id, m{"copies": 3}, nil, 200)
		for _, id := range workers(t, 3, "three workers") {
			must(t, "kill", id)
			workers(t, 3, "three workers after "+id[:12]+" was killed")
		}
	})
	t.Run("a project is kept apart while its apps run", func(t *testing.T) {
		if last := wrong(t, false); len(last) > 0 {
			t.Fatal("before it is kept apart: ", strings.Join(last, "\n"))
		}
		turn(t, true, "after switching it on")
	})
	t.Run("an app falls asleep and what is sent wakes it", func(t *testing.T) {
		fallAsleep(t, doze)
		if now := only(t, doze); now.id != dozeBox.id {
			t.Errorf("another container: %+v, before %+v", now, dozeBox)
		}
		if _, err := os.Stat("/proc/" + dozeBox.pid); !os.IsNotExist(err) {
			t.Errorf("its process is still there: %v", err)
		}
		req, _ := http.NewRequest("POST", "http://"+cfg.HTTPAddr+"/order", strings.NewReader("one-coffee"))
		req.Host = doze.slug + ".localhost"
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(res.Body)
		res.Body.Close()
		if res.StatusCode != 200 || string(body) != "I am awake" {
			t.Errorf("the answer to what was sent: %d %s", res.StatusCode, body)
		}
		if log := must(t, "logs", dozeBox.id); strings.Count(log, "POST /order [one-coffee]") != 1 || strings.Count(log, "/order") != 1 {
			t.Errorf("it has to arrive once:\n%s", log)
		}
		if now := only(t, doze); now.id != dozeBox.id || !now.running {
			t.Errorf("it is not the same container: %+v, before %+v", now, dozeBox)
		}
	})
	t.Run("a check of Gocker does not wake an app", func(t *testing.T) {
		fallAsleep(t, doze)
		b := in(t, doze).b
		_, port, _ := strings.Cut(cfg.HTTPAddr, ":")
		b.call("POST", "/checks", m{"name": "Doze", "url": "http://" + doze.slug + ".localhost:" + port + "/", "every": 30}, nil, 200)
		var list struct{ Items []struct{ Asleep bool } }
		eventually(t, "the check to find it asleep", time.Minute, func() bool {
			b.call("GET", "/checks", nil, &list, 200)
			return len(list.Items) == 1 && list.Items[0].Asleep
		})
		if only(t, doze).running {
			t.Error("the check woke it")
		}
	})
	fallAsleep(t, stack)
	threeWorkers := running(t)

	stop()
	runGocker(t, cfg)

	t.Run("it sleeps on after a restart and wakes once for everybody", func(t *testing.T) {
		for range 3 { // Gocker looks at everything every 15 seconds, and the check comes every 30
			time.Sleep(12 * time.Second)
			for _, s := range []site{doze, stack} {
				if state := in(t, s).view().Item.State; state != "sleeping" || slices.ContainsFunc(boxes(t, s), func(b realBox) bool { return b.running }) {
					t.Fatalf("%s is %s, %+v", s.slug, state, boxes(t, s))
				}
			}
		}
		for _, x := range []struct {
			site
			answer string
		}{{doze, "I am awake"}, {stack, "Hostname: "}} {
			s, answer := x.site, x.answer
			parts := len(boxes(t, s))
			begun := time.Now()
			var all sync.WaitGroup
			for n := range 20 {
				all.Go(func() {
					if code, body := in(t, s).visitWith(fmt.Sprint("visitor ", n)); code != 200 || !strings.Contains(body, answer) {
						t.Errorf("visitor %d of %s sees %d %s", n, s.slug, code, body)
					}
				})
			}
			all.Wait()
			if n := starts(t, s, begun); n != parts {
				t.Errorf("%s has %d containers and %d starts", s.slug, parts, n)
			}
			if state := in(t, s).view().Item.State; state != "running" {
				t.Errorf("%s is %s", s.slug, state)
			}
		}
	})
	t.Run("the workers after a restart", func(t *testing.T) {
		if now := workers(t, 3, "three workers"); !slices.Equal(now, threeWorkers) {
			t.Errorf("others run now: %v, before %v", now, threeWorkers)
		}
		in(t, worker).b.call("PATCH", "/apps/"+worker.id, m{"copies": 1}, nil, 200)
		workers(t, 1, "one worker to be left")
		time.Sleep(20 * time.Second) // one more look
		if now := running(t); len(now) != 1 {
			t.Errorf("%d workers run", len(now))
		}
	})
	t.Run("the project after a restart", func(t *testing.T) {
		become(t, true, "after a restart")
		in(t, shop).b.call("POST", "/apps/"+shop.id+"/deploy", nil, nil, 200)
		in(t, shop).waitLive(2)
		eventually(t, "the old version to be gone", time.Minute, func() bool { return len(boxes(t, shop)) == 1 })
		become(t, true, "after a new version")
		turn(t, false, "after switching it off")
	})
}
