package main

import (
	"context"
	"net"
	"net/http"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/boracomet/gocker/internal/config"
)

// TestRealStandby freezes the machine of a panel, waits until the Gocker on another one has taken its place, and lets
// the first one come back. GOCKER_STANDBY_TEST names two containers with a comma between them. Each is a machine with
// an engine and an SSH server of its own (GOCKER_SERVER_PASSWORD is that of root) and a new Gocker with its data in
// /data on 127.0.0.1:7878 and :8080, both also reachable from here at :17878 and :18080.
func TestRealStandby(t *testing.T) {
	one, two, ok := strings.Cut(os.Getenv("GOCKER_STANDBY_TEST"), ",")
	if !ok {
		t.Skip("needs GOCKER_STANDBY_TEST")
	}
	run := func(args ...string) (string, error) {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		out, err := exec.CommandContext(ctx, "docker", args...).CombinedOutput()
		return strings.TrimSpace(string(out)), err
	}
	docker := func(args ...string) string {
		t.Helper()
		out, err := run(args...)
		if err != nil {
			t.Fatalf("docker %v: %v: %s", args, err, out)
		}
		return out
	}
	address := func(name string) string {
		return docker("inspect", "-f", "{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}", name)
	}
	panel := func(ip string) *browser {
		b := newBrowser(t, "127.0.0.1:7878")
		b.c.Transport = &http.Transport{DisableKeepAlives: true, DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return new(net.Dialer).DialContext(ctx, network, net.JoinHostPort(ip, "17878"))
		}}
		return b
	}
	code := func(name string) string {
		t.Helper()
		found := regexp.MustCompile(`setup\?token=(\S+)`).FindStringSubmatch(docker("exec", "-e", "GOCKER_DATA=/data", name, "gocker", "setup-token"))
		if found == nil {
			t.Fatal(name, "shows no setup code")
		}
		return found[1]
	}
	ip1, ip2 := address(one), address(two)
	first, second := panel(ip1), panel(ip2)

	first.call("POST", "/setup", m{"token": code(one), "name": "Owner", "email": "owner@example.com", "password": e2ePassword, "locale": "en"}, nil, 200)
	var app appAnswer
	first.call("POST", "/apps", m{"name": "Who", "source": "image", "driver": "docker", "image": "traefik/whoami:v1.11.0", "port": 80, "web": true}, &app, 200)
	before := site{t, first, config.Config{HTTPAddr: net.JoinHostPort(ip1, "18080")}, app.Item.ID, app.Item.Slug}
	before.waitLive(1)
	hostname := regexp.MustCompile(`(?m)^Hostname: \S+`)
	var container string
	eventually(t, "the app to answer", time.Minute, func() bool {
		_, body := before.visit()
		container = hostname.FindString(body)
		return container != ""
	})

	var look struct{ HostKey string }
	first.call("POST", "/servers/look", m{"host": ip2}, &look, 200)
	var server struct{ Item struct{ ID string } }
	first.call("POST", "/servers", m{"name": "Two", "host": ip2, "user": "root", "hostKey": look.HostKey, "password": os.Getenv("GOCKER_SERVER_PASSWORD")}, &server, 200)
	var way struct{ Command string }
	first.call("GET", "/backups/standby/look", nil, &way, 200)
	docker("exec", one, "sh", "-c", way.Command)
	first.call("POST", "/backups/standby", m{"server": server.Item.ID, "token": code(two), "host": ip1, "port": 22, "user": "root", "after": 2}, nil, 200)
	var state struct {
		On      bool
		Copied  int64
		Problem string
	}
	eventually(t, "a copy on the second machine", 3*time.Minute, func() bool {
		first.call("GET", "/backups/standby", nil, &state, 200)
		return state.On && state.Copied > 0 && state.Problem == ""
	})

	// The first machine is gone, with everything on it.
	docker("pause", one)
	frozen := true
	thaw := func() {
		if frozen {
			frozen = false
			if out, err := run("unpause", one); err != nil {
				t.Error(out, err)
			}
		}
	}
	defer thaw()
	eventually(t, "the second machine to be the panel, with the same people", 8*time.Minute, func() bool {
		time.Sleep(time.Second)
		req, _ := http.NewRequest("POST", second.base+"/auth/login", strings.NewReader(`{"email":"owner@example.com","password":"`+e2ePassword+`"}`))
		req.Header.Set("X-Gocker", "1")
		req.Header.Set("Content-Type", "application/json")
		res, err := second.c.Do(req)
		if err != nil {
			return false
		}
		res.Body.Close()
		return res.StatusCode == 200
	})
	var servers struct {
		Items []struct{ ID, Host, State string }
	}
	second.call("GET", "/servers", nil, &servers, 200)
	if len(servers.Items) != 1 || servers.Items[0].Host != ip1 {
		t.Fatalf("the machine that failed is not in the list: %+v", servers.Items)
	}
	var there struct{ Item struct{ ServerID string } }
	if second.call("GET", "/apps/"+app.Item.ID, nil, &there, 200); there.Item.ServerID != servers.Items[0].ID {
		t.Errorf("the app belongs to %q, not to the machine that has it", there.Item.ServerID)
	}

	// It comes back: its panel rests, and the app that waited there is looked after from the new one, as it was.
	thaw()
	eventually(t, "the old panel to rest", 3*time.Minute, func() bool {
		_, err := run("exec", one, "test", "-f", "/data/moved.json")
		return err == nil
	})
	eventually(t, "the old machine to be a server", 3*time.Minute, func() bool {
		second.call("GET", "/servers", nil, &servers, 200)
		return servers.Items[0].State == "ready"
	})
	after := site{t, second, config.Config{HTTPAddr: net.JoinHostPort(ip2, "18080")}, app.Item.ID, app.Item.Slug}
	eventually(t, "the app through the new panel", 3*time.Minute, func() bool {
		_, body := after.visit()
		if got := hostname.FindString(body); got != "" && got != container {
			t.Fatalf("another container answers: %s, before %s", got, container)
		} else {
			return got != ""
		}
		return false
	})
}
