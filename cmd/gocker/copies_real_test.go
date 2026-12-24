package main

import (
	"fmt"
	"maps"
	"net/http"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// TestCopies runs an app three times in real containers and takes one after the other away, publishes a new version
// and goes back to one copy, while somebody visits all the time. Nobody may see an error.
func TestCopies(t *testing.T) {
	if os.Getenv("GOCKER_DOCKER_TEST") != "1" {
		t.Skip("set GOCKER_DOCKER_TEST=1 to use the container engine on this machine")
	}
	cfg, b := startGocker(t)
	var a appAnswer
	b.call("POST", "/apps", m{"name": "Copies e2e", "source": "image", "driver": "docker", "image": "traefik/whoami:v1.11.0", "port": 80, "web": true}, &a, 200)
	s := site{t, b, cfg, a.Item.ID, a.Item.Slug}
	defer func() {
		b.call("POST", "/auth/confirm", m{"password": e2ePassword}, nil, 200)
		b.call("DELETE", "/apps/"+s.id+"?data=1", nil, nil, 200)
	}()
	s.waitLive(1)

	up := func() int {
		var v struct{ Item struct{ CopiesUp int } }
		b.call("GET", "/apps/"+s.id, nil, &v, 200)
		return v.Item.CopiesUp
	}
	who := func() []string { // the containers that answer visitors
		seen := map[string]bool{}
		for n := range 30 {
			code, body := s.visitWith(fmt.Sprint("Browser ", n))
			_, name, _ := strings.Cut(body, "Hostname: ")
			name, _, _ = strings.Cut(name, "\n")
			if code != http.StatusOK || name == "" {
				t.Fatalf("a visitor sees %d %q", code, body)
			}
			seen[name] = true
		}
		return slices.Sorted(maps.Keys(seen))
	}
	three := func(what string) []string {
		t.Helper()
		var names []string
		eventually(t, what, 2*time.Minute, func() bool {
			if up() != 3 {
				return false
			}
			names = who()
			return len(names) == 3
		})
		if again := who(); !slices.Equal(again, names) {
			t.Errorf("the same visitors came to %v and then to %v", names, again)
		}
		return names
	}
	b.call("PATCH", "/apps/"+s.id, m{"copies": 3}, nil, 200)
	first := three("three copies to answer")

	var visits, errors atomic.Int64
	var example, step atomic.Value
	step.Store("nothing yet")
	stop, stopped := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(stopped)
		for {
			select {
			case <-stop:
				return
			case <-time.After(20 * time.Millisecond):
			}
			if code, body := s.visitWith(fmt.Sprint("Browser ", visits.Add(1)%50)); code != http.StatusOK {
				errors.Add(1)
				example.Store(fmt.Sprintf("during %q: %d %s", step.Load(), code, body))
			}
		}
	}()

	for n, name := range first { // one of them is the instance that everything else works with
		step.Store(fmt.Sprintf("kill %d of 3", n+1))
		if out, err := exec.Command("docker", "kill", name).CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
		three("three copies after " + name + " was killed") // the instance itself starts again, a copy beside it is replaced
	}
	step.Store("a new version")
	before := who()
	b.call("POST", "/apps/"+s.id+"/deploy", nil, nil, 200)
	s.waitLive(2)
	for _, name := range three("three copies of the new version") {
		if slices.Contains(before, name) {
			t.Errorf("%s of the old version still gets visitors", name)
		}
	}
	step.Store("back to one copy")
	b.call("PATCH", "/apps/"+s.id, m{"copies": 1}, nil, 200)
	eventually(t, "one copy to be left", time.Minute, func() bool { return up() == 1 && len(who()) == 1 })

	close(stop)
	<-stopped
	if visits.Load() < 100 || errors.Load() > 0 {
		t.Errorf("%d of %d visits failed, for example with %v", errors.Load(), visits.Load(), example.Load())
	}
	t.Logf("%d visits", visits.Load())
}
