package main

import (
	"bytes"
	"context"
	"io"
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

// TestRealMove takes the panel and two apps in real containers, one of them with data, to another machine, and wakes
// the old panel at the end. GOCKER_MOVE_TEST names a container that is the other machine: an engine of its own, a new
// Gocker on 127.0.0.1:7878 and :8080, and both also reachable from here at :17878 and :18080.
func TestRealMove(t *testing.T) {
	far := os.Getenv("GOCKER_MOVE_TEST")
	if far == "" {
		t.Skip("needs GOCKER_MOVE_TEST")
	}
	docker := func(args ...string) string {
		t.Helper()
		out, err := exec.CommandContext(t.Context(), "docker", args...).CombinedOutput()
		if err != nil {
			t.Fatalf("docker %v: %v: %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	cfg, b := startGocker(t)
	var page, plain appAnswer
	b.call("POST", "/apps", m{"name": "Page", "source": "image", "driver": "docker", "image": "nginx:alpine", "port": 80, "web": true,
		"volumes": []m{{"name": "data", "path": "/usr/share/nginx/html"}}}, &page, 200)
	b.call("POST", "/apps", m{"name": "Plain", "source": "image", "driver": "docker", "image": "traefik/whoami:v1.11.0", "port": 80, "web": true}, &plain, 200)
	old := site{t, b, cfg, page.Item.ID, page.Item.Slug}
	old.waitLive(1)
	site{t, b, cfg, plain.Item.ID, plain.Item.Slug}.waitLive(1)
	const kept = "written here, read there"
	label := "label=dev.gocker.app=" + page.Item.ID
	docker("exec", docker("ps", "-q", "--filter", label), "sh", "-c", "echo '"+kept+"' > /usr/share/nginx/html/index.html")
	if code, body := old.visit(); code != 200 || !strings.Contains(body, kept) {
		t.Fatalf("before the move: %d %q", code, body)
	}

	b.call("POST", "/backups/move", m{"passphrase": "a password for the move"}, nil, 200)
	eventually(t, "the file of the move", 3*time.Minute, func() bool {
		var v struct{ Step, Problem string }
		b.call("GET", "/backups/move", nil, &v, 200)
		if v.Problem != "" {
			t.Fatal(v.Problem)
		}
		return v.Step == "ready"
	})
	if left := docker("ps", "-q", "--filter", label); left != "" {
		t.Errorf("the app still runs after its data was copied: %s", left)
	}
	res := b.send("GET", "/backups/move/file", nil)
	file, err := io.ReadAll(res.Body)
	res.Body.Close()
	if err != nil || res.StatusCode != 200 || bytes.Contains(file, []byte(kept)) {
		t.Fatalf("status %d, %d bytes, %v", res.StatusCode, len(file), err)
	}
	b.call("POST", "/backups/move/rest", m{}, nil, 200)

	ip := docker("inspect", "-f", "{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}", far)
	n := newBrowser(t, "127.0.0.1:7878")
	n.c.Transport = &http.Transport{DisableKeepAlives: true, DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
		return new(net.Dialer).DialContext(ctx, network, net.JoinHostPort(ip, "17878"))
	}}
	m1 := regexp.MustCompile(`setup\?token=(\S+)`).FindStringSubmatch(docker("exec", far, "gocker", "setup-token"))
	if m1 == nil {
		t.Fatal("the new panel shows no setup code")
	}
	req, _ := http.NewRequest("POST", n.base+"/setup/move", bytes.NewReader(file))
	req.Header.Set("X-Gocker", "1")
	req.Header.Set("X-Setup-Token", m1[1])
	if res, err = n.c.Do(req); err != nil {
		t.Fatal(err)
	}
	n.read("POST", "/setup/move", res, nil, 200)
	var came struct{ Apps int }
	n.call("POST", "/setup/move/open", m{"token": m1[1], "passphrase": "a password for the move"}, &came, 200)
	if came.Apps != 2 {
		t.Errorf("%d apps came along", came.Apps)
	}
	eventually(t, "the panel in its new place", time.Minute, func() bool {
		req, _ := http.NewRequest("POST", n.base+"/auth/login", strings.NewReader(`{"email":"owner@example.com","password":"`+e2ePassword+`"}`))
		req.Header.Set("X-Gocker", "1")
		req.Header.Set("Content-Type", "application/json")
		res, err := n.c.Do(req)
		if err != nil {
			return false // it starts again
		}
		res.Body.Close()
		return res.StatusCode == 200
	})
	type arrived struct {
		Arrival *struct {
			Done bool
			Apps []struct{ Name, State, Error string }
		}
	}
	var v arrived
	eventually(t, "both apps to run on the other machine", 4*time.Minute, func() bool {
		v = arrived{}
		n.call("GET", "/backups/move", nil, &v, 200)
		if v.Arrival != nil {
			for _, a := range v.Arrival.Apps {
				if a.Error != "" {
					t.Fatalf("%s: %s", a.Name, a.Error)
				}
			}
		}
		return v.Arrival != nil && v.Arrival.Done
	})
	there := config.Config{HTTPAddr: net.JoinHostPort(ip, "18080")}
	eventually(t, "the data on the other machine", time.Minute, func() bool {
		code, body := site{t, n, there, page.Item.ID, page.Item.Slug}.visit()
		return code == 200 && strings.Contains(body, kept)
	})
	eventually(t, "the other app on the other machine", time.Minute, func() bool {
		code, body := site{t, n, there, plain.Item.ID, plain.Item.Slug}.visit()
		return code == 200 && strings.Contains(body, "Hostname: ")
	})
	if on := docker("exec", far, "docker", "ps", "-q", "--filter", label); on == "" {
		t.Error("the app does not run in the engine of the other machine")
	}
	if left := docker("ps", "-q", "--filter", label); left != "" {
		t.Errorf("the app runs in both places: %s", left)
	}

	// Somebody changes their mind: the old panel has everything it had.
	if err := wake(t.Context(), cfg); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the old panel to go on", time.Minute, func() bool {
		code, body := old.visit()
		return code == 200 && strings.Contains(body, kept)
	})
	b.call("POST", "/auth/confirm", m{"password": e2ePassword}, nil, 200)
	for _, a := range []appAnswer{page, plain} {
		b.call("DELETE", "/apps/"+a.Item.ID+"?data=1", nil, nil, 200)
	}
}
