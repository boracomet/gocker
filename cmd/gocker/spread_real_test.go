package main

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"testing"
	"time"
)

// TestRealSpread runs one app on two real machines, freezes the second one and lets it come back, and lets apps on
// different machines call each other by name. GOCKER_SPREAD_TEST names a container that is the other machine, with an
// engine of its own and an SSH server that takes GOCKER_SERVER_PASSWORD for root.
func TestRealSpread(t *testing.T) {
	far := os.Getenv("GOCKER_SPREAD_TEST")
	if far == "" {
		t.Skip("needs GOCKER_SPREAD_TEST")
	}
	docker := func(args ...string) (string, error) {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		out, err := exec.CommandContext(ctx, "docker", args...).CombinedOutput()
		return strings.TrimSpace(string(out)), err
	}
	ip, err := docker("inspect", "-f", "{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}", far)
	if err != nil {
		t.Fatal(ip, err)
	}
	cfg, b := startGocker(t)
	var look struct{ HostKey string }
	b.call("POST", "/servers/look", m{"host": ip}, &look, 200)
	var server struct{ Item struct{ ID, State string } }
	b.call("POST", "/servers", m{"name": "Far", "host": ip, "user": "root", "hostKey": look.HostKey, "password": os.Getenv("GOCKER_SERVER_PASSWORD"), "direct": false}, &server, 200)
	id := server.Item.ID
	eventually(t, "the other machine to be ready", time.Minute, func() bool {
		b.call("POST", "/servers/"+id+"/check", m{}, &server, 200)
		return server.Item.State == "ready"
	})
	create := func(in m) site {
		t.Helper()
		in["source"], in["driver"], in["port"], in["web"] = "image", "docker", 80, true
		var a appAnswer
		b.call("POST", "/apps", in, &a, 200)
		s := site{t, b, cfg, a.Item.ID, a.Item.Slug}
		s.waitLive(1)
		return s
	}

	// One app on both. A visitor stays with one copy, so many of them come.
	who := create(m{"name": "Who", "image": "traefik/whoami:v1.11.0"})
	b.call("PATCH", "/apps/"+who.id, m{"alsoOn": []string{id}}, nil, 200)
	hostname := regexp.MustCompile(`(?m)^Hostname: (\S+)`)
	visitors := func() (names map[string]bool, refused int) {
		names = map[string]bool{}
		for i := range 30 {
			code, body := who.visitWith(fmt.Sprint("visitor ", i))
			if found := hostname.FindStringSubmatch(body); code == 200 && found != nil {
				names[found[1]] = true
			} else {
				refused++
			}
		}
		return names, refused
	}
	both := func() bool { names, refused := visitors(); return len(names) == 2 && refused == 0 }
	eventually(t, "both machines to answer", 4*time.Minute, both)
	label := "label=dev.gocker.app=" + who.id
	if on, err := docker("exec", far, "docker", "ps", "-q", "--filter", label); err != nil || on == "" {
		t.Errorf("no copy in the engine of the other machine: %s %v", on, err)
	}

	// The other machine stops answering in the middle of everything.
	if out, err := docker("pause", far); err != nil {
		t.Fatal(out, err)
	}
	frozen := true
	thaw := func() {
		if frozen {
			frozen = false
			if out, err := docker("unpause", far); err != nil {
				t.Error(out, err)
			}
		}
	}
	defer thaw()
	eventually(t, "everybody to come to the machine that is left", 2*time.Minute, func() bool {
		names, refused := visitors()
		return len(names) == 1 && refused == 0
	})
	thaw()
	eventually(t, "both machines to answer again", 3*time.Minute, both)

	// Apps on different machines find each other by name, in both directions.
	left := create(m{"name": "Left", "image": "nginx:alpine", "env": []m{{"key": "OTHER", "value": "http://right", "secret": false}}})
	right := create(m{"name": "Right", "image": "nginx:alpine", "serverId": id, "env": []m{{"key": "OTHER", "value": "http://left", "secret": false}}})
	if left.slug != "left" || right.slug != "right" {
		t.Fatal(left.slug, right.slug)
	}
	for _, c := range []struct {
		from site
		on   []string // how to reach its engine
	}{{left, nil}, {right, []string{"exec", far, "docker"}}} {
		var last string
		eventually(t, c.from.slug+" to reach the other one", 4*time.Minute, func() bool {
			in, err := docker(append(c.on[:len(c.on):len(c.on)], "ps", "-q", "--filter", "label=dev.gocker.app="+c.from.id)...)
			if err != nil || in == "" {
				last = in
				return false
			}
			last, err = docker(append(c.on[:len(c.on):len(c.on)], "exec", strings.Fields(in)[0], "sh", "-c", `wget -T 5 -qO- "$OTHER"`)...)
			if err != nil {
				t.Logf("%s: %s", c.from.slug, last)
				time.Sleep(3 * time.Second)
			}
			return err == nil && strings.Contains(last, "Welcome to nginx")
		})
	}

	b.call("POST", "/auth/confirm", m{"password": e2ePassword}, nil, 200)
	for _, s := range []site{who, left, right} {
		b.call("DELETE", "/apps/"+s.id+"?data=1", nil, nil, 200)
	}
	eventually(t, "nothing to be left over there", 2*time.Minute, func() bool {
		rest, err := docker("exec", far, "docker", "ps", "-aq", "--filter", label)
		return err == nil && rest == ""
	})
	b.call("DELETE", "/servers/"+id, nil, nil, 200)
}
