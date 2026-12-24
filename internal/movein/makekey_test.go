package movein

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/boracomet/gocker/internal/core"
)

// oldServer is an engine with another panel on it.
type oldServer struct {
	all      []core.Neighbor
	services []core.NeighborService
	files    map[string]string // by container and path
	answer   func(id, stdin string, cmd []string) (string, error)
	asked    []string
}

func (o *oldServer) Neighbors(context.Context) ([]core.Neighbor, error) { return o.all, nil }

func (o *oldServer) NeighborServices(context.Context) ([]core.NeighborService, error) {
	return o.services, nil
}

func (o *oldServer) AskNeighbor(_ context.Context, id string, stdin io.Reader, cmd ...string) (string, error) {
	in := ""
	if stdin != nil {
		raw, _ := io.ReadAll(stdin)
		in = string(raw)
	}
	o.asked = append(o.asked, strings.Join(cmd, " ")+"\n"+in)
	return o.answer(id, in, cmd)
}

func (o *oldServer) ReadNeighborFile(_ context.Context, id, path string) ([]byte, error) {
	if s, ok := o.files[id+":"+path]; ok {
		return []byte(s), nil
	}
	return nil, core.ErrNotFound
}

func box(name, image string, more ...func(*core.Neighbor)) core.Neighbor {
	n := core.Neighbor{ID: "id-" + name, Name: name, Image: image, Labels: map[string]string{}, Running: true, Restart: "unless-stopped", Env: map[string]string{}, OwnEnv: map[string]string{}, Networks: map[string]string{}}
	for _, f := range more {
		f(&n)
	}
	return n
}

func stopped(n *core.Neighbor) { n.Running = false }

func port(host string, outside, inside int) func(*core.Neighbor) {
	return func(n *core.Neighbor) {
		n.Ports = append(n.Ports, core.NeighborPort{HostIP: host, HostPort: outside, Port: inside, Protocol: "tcp"})
	}
}

func labels(kv ...string) func(*core.Neighbor) {
	return func(n *core.Neighbor) {
		for i := 0; i < len(kv); i += 2 {
			n.Labels[kv[i]] = kv[i+1]
		}
	}
}

func own(kv ...string) func(*core.Neighbor) {
	return func(n *core.Neighbor) {
		for i := 0; i < len(kv); i += 2 {
			n.Env[kv[i]], n.OwnEnv[kv[i]] = kv[i+1], kv[i+1]
		}
	}
}

func volume(name, path string) func(*core.Neighbor) {
	return func(n *core.Neighbor) {
		n.Mounts = append(n.Mounts, core.NeighborMount{Kind: core.MountVolume, Name: name, Source: "/var/lib/docker/volumes/" + name + "/_data", Path: path})
	}
}

func bind(from, path string) func(*core.Neighbor) {
	return func(n *core.Neighbor) {
		n.Mounts = append(n.Mounts, core.NeighborMount{Kind: core.MountBind, Source: from, Path: path})
	}
}

func started(cmd ...string) func(*core.Neighbor) {
	return func(n *core.Neighbor) { n.Command = cmd }
}

func inService(name string) func(*core.Neighbor) {
	return func(n *core.Neighbor) { n.Service = name }
}

func coolifyServer() *oldServer {
	return &oldServer{all: []core.Neighbor{
		box("coolify", "ghcr.io/coollabsio/coolify:4.0.1", port("0.0.0.0", 8000, 8080), port("::", 8000, 8080)),
		box("coolify-db", "postgres:15-alpine"), box("coolify-redis", "redis:7-alpine"), box("coolify-realtime", "ghcr.io/coollabsio/coolify-realtime:1.0.10"),
		box("coolify-sentinel", "ghcr.io/coollabsio/sentinel:0.0.18"),
		box("coolify-proxy", "traefik:v3.6", bind("/data/coolify/proxy", "/traefik"), port("0.0.0.0", 80, 80)),
		box("somebody", "nginx"),
	}}
}

func dokployServer() *oldServer {
	return &oldServer{
		all: []core.Neighbor{
			box("dokploy.1.abc", "dokploy/dokploy:latest", inService("dokploy"), port("0.0.0.0", 3000, 3000)),
			box("dokploy-postgres.1.old", "postgres:16", inService("dokploy-postgres"), stopped),
			box("dokploy-postgres.1.abc", "postgres:16", inService("dokploy-postgres"), own("POSTGRES_USER", "dokploy", "POSTGRES_DB", "dokploy")),
			box("dokploy-traefik", "traefik:v3.6.1", bind("/etc/dokploy/traefik/traefik.yml", "/etc/traefik/traefik.yml"), bind("/etc/dokploy/traefik/dynamic", "/etc/dokploy/traefik/dynamic")),
		},
		services: []core.NeighborService{{Name: "dokploy", Replicas: 1}, {Name: "dokploy-postgres", Replicas: 1}, {Name: "shop-web-abc123", Replicas: 1}},
		files:    map[string]string{"id-dokploy.1.abc:/app/package.json": `{"name":"dokploy","version":"v0.26.5"}`},
	}
}

func TestFind(t *testing.T) {
	c, d := coolifyServer(), dokployServer()
	got, err := Find(t.Context(), &oldServer{all: append(c.all, d.all...), services: d.services, files: d.files})
	if err != nil || len(got) != 2 {
		t.Fatalf("%v, %v", got, err)
	}
	a, b := got[0], got[1]
	if a.Panel != Coolify || a.Version != "4.0.1" || a.Address != "http://127.0.0.1:8000" || !a.Problem.IsZero() ||
		strings.Join(a.Own, " ") != "coolify coolify-realtime coolify-sentinel coolify-redis coolify-db" || strings.Join(a.Proxy, " ") != "coolify-proxy" ||
		a.Certs != (CertPlace{"coolify-proxy", "/traefik/acme.json"}) || len(a.OwnServices)+len(a.ProxyServices) > 0 {
		t.Errorf("Coolify: %+v", a)
	}
	if b.Panel != Dokploy || b.Version != "0.26.5" || b.Address != "http://127.0.0.1:3000" || !b.Problem.IsZero() || len(b.Own) > 0 ||
		strings.Join(b.OwnServices, " ") != "dokploy dokploy-postgres" || strings.Join(b.Proxy, " ") != "dokploy-traefik" ||
		b.Certs != (CertPlace{"dokploy-traefik", "/etc/dokploy/traefik/dynamic/acme.json"}) || b.database != "id-dokploy-postgres.1.abc" {
		t.Errorf("Dokploy: %+v", b)
	}
}

func TestFindSaysWhatIsWrong(t *testing.T) {
	c := coolifyServer()
	c.all[1].Running = false
	c.all[5].Image = "lucaslorentz/caddy-docker-proxy:2.9-alpine"
	got, _ := Find(t.Context(), c)
	if len(got) != 1 || got[0].Problem.IsZero() || got[0].Certs.Container != "" {
		t.Errorf("stopped Coolify: %+v", got)
	}
	d := dokployServer()
	d.services = nil
	if got, _ = Find(t.Context(), d); len(got) != 1 || got[0].Problem.IsZero() {
		t.Errorf("a helper in a group: %+v", got)
	}
	if got, err := Find(t.Context(), &oldServer{all: []core.Neighbor{box("coolify", "nginx"), box("web", "nginx")}}); err != nil || len(got) != 0 {
		t.Errorf("nothing there: %+v, %v", got, err)
	}
}

func TestAddress(t *testing.T) {
	for _, c := range []struct {
		n    core.Neighbor
		want string
	}{
		{box("a", "x", port("127.0.0.1", 9000, 8080)), "http://127.0.0.1:9000"},
		{box("a", "x", port("10.0.0.5", 9000, 8080)), "http://10.0.0.5:9000"},
		{box("a", "x", port("0.0.0.0", 6001, 6001), func(n *core.Neighbor) { n.Networks["coolify"] = "10.0.1.4" }), "http://10.0.1.4:8080"},
		{box("a", "x"), "http://127.0.0.1:8000"},
	} {
		if got := address(c.n, 8080, 8000); got != c.want {
			t.Errorf("got %s, want %s", got, c.want)
		}
	}
}

func code(err error) string {
	var known *core.Error
	if errors.As(err, &known) {
		return known.Code
	}
	return ""
}

func TestMakeKeyCoolify(t *testing.T) {
	var hash string
	on, only := false, ""
	s := coolifyServer()
	s.answer = func(id, _ string, cmd []string) (string, error) {
		php := cmd[len(cmd)-1]
		if id != "id-coolify" || cmd[2] != "tinker" {
			t.Errorf("asked %s for %v", id, cmd)
		}
		switch {
		case strings.Contains(php, "findOrFail"):
			_, rest, _ := strings.Cut(php, `"token" => "`)
			hash, _, _ = strings.Cut(rest, `"`)
			return "   WARN  something\nGOCKER<{\"id\":\"12\"}>\n", nil
		case strings.Contains(php, "delete()"):
			return "", nil
		}
		return `GOCKER<{"user":"0","team":"0","on":` + map[bool]string{true: "true", false: "false"}[on] + `,"only":"` + only + `"}>`, nil
	}
	all, _ := Find(t.Context(), s)
	key, undo, err := MakeKey(t.Context(), s, all[0])
	if err != nil {
		t.Fatal(err)
	}
	id, secret, _ := strings.Cut(key, "|")
	sum := sha256.Sum256([]byte(secret))
	if id != "12" || len(secret) != 48 || hash != hex.EncodeToString(sum[:]) {
		t.Errorf("the key and what Coolify knows do not fit")
	}
	if err := undo(t.Context()); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(strings.Join(s.asked, "\n"), secret) {
		t.Error("the key was part of a command")
	}
	if last := s.asked[len(s.asked)-1]; !strings.Contains(last, hash) || !strings.Contains(last, `"is_api_enabled" => false`) {
		t.Errorf("undo: %s", last)
	}
	if !strings.Contains(s.asked[len(s.asked)-2], `"is_api_enabled" => true`) {
		t.Error("the API was not switched on")
	}

	on, s.asked = true, nil // it stays on
	if _, undo, err = MakeKey(t.Context(), s, all[0]); err != nil {
		t.Fatal(err)
	}
	_ = undo(t.Context())
	if strings.Contains(strings.Join(s.asked, "\n"), `"is_api_enabled" =>`) {
		t.Error("it changed a switch that was fine")
	}

	// Coolify only lets some addresses in.
	status := http.StatusForbidden
	web := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(status) }))
	defer web.Close()
	only, all[0].Address, s.asked = "203.0.113.7", web.URL, nil
	if _, _, err = MakeKey(t.Context(), s, all[0]); code(err) != "needs_key" || !strings.Contains(s.asked[len(s.asked)-1], "delete()") {
		t.Errorf("shut out: %v", err)
	}
	status = http.StatusOK
	if _, _, err = MakeKey(t.Context(), s, all[0]); err != nil {
		t.Errorf("let in: %v", err)
	}
}

func TestMakeKeyCoolifyFails(t *testing.T) {
	s := coolifyServer()
	all, _ := Find(t.Context(), s)
	for name, answer := range map[string]string{"no answer": "PHP Fatal error", "nobody": `GOCKER<{"user":"","team":"0","on":true,"only":""}>`} {
		s.asked, s.answer = nil, func(string, string, []string) (string, error) { return answer, nil }
		if _, undo, err := MakeKey(t.Context(), s, all[0]); code(err) != "needs_key" || undo != nil || len(s.asked) != 1 {
			t.Errorf("%s: %v", name, err)
		}
	}
	s.asked, s.answer = nil, func(_, _ string, cmd []string) (string, error) {
		if strings.Contains(cmd[4], "findOrFail") {
			return "", errors.New("no column")
		}
		return `GOCKER<{"user":"1","team":"0","on":false,"only":""}>`, nil
	}
	if _, _, err := MakeKey(t.Context(), s, all[0]); code(err) != "needs_key" || !strings.Contains(s.asked[len(s.asked)-1], "delete()") {
		t.Errorf("half done: %v, %d", err, len(s.asked))
	}
}

func TestMakeKeyDokploy(t *testing.T) {
	newer := []string{"id", "name", "start", "prefix", "key", "config_id", "reference_id", "enabled", "rate_limit_enabled", "rate_limit_time_window", "rate_limit_max", "request_count", "remaining", "expires_at", "created_at", "updated_at", "permissions", "metadata", "access"}
	older := []string{"id", "name", "key", "user_id", "enabled", "rate_limit_enabled", "expires_at", "created_at", "updated_at", "metadata"}
	for _, columns := range [][]string{newer, older} {
		s := dokployServer()
		groups := "group|org1|user1|3|Mine\ngroup|org2|user2|0|Empty\n"
		s.answer = func(id, stdin string, cmd []string) (string, error) {
			if id != "id-dokploy-postgres.1.abc" || cmd[0] != "psql" || !strings.HasSuffix(strings.Join(cmd, " "), "-U dokploy -d dokploy") {
				t.Errorf("asked %s for %v", id, cmd)
			}
			if !strings.HasPrefix(stdin, "select") {
				return "", nil
			}
			return "column|" + strings.Join(columns, "||\ncolumn|") + "||\n" + groups, nil
		}
		all, _ := Find(t.Context(), s)
		key, undo, err := MakeKey(t.Context(), s, all[0])
		if err != nil {
			t.Fatal(err)
		}
		insert := s.asked[1]
		sum := sha256.Sum256([]byte(key))
		for _, want := range []string{base64.RawURLEncoding.EncodeToString(sum[:]), `{"organizationId":"org1"}`, "'user1'", "interval '1 hour'"} {
			if !strings.Contains(insert, want) {
				t.Errorf("%s is missing in %s", want, insert)
			}
		}
		names, _, _ := strings.Cut(insert[strings.Index(insert, "(")+1:], ")")
		for _, n := range strings.Split(names, ", ") {
			if !slices.Contains(columns, n) {
				t.Errorf("column %s does not exist there", n)
			}
		}
		if len(key) != 64 || strings.Contains(strings.Join(s.asked, "\n"), key) {
			t.Error("the key was part of a statement")
		}
		if err := undo(t.Context()); err != nil || !strings.Contains(s.asked[2], "delete from apikey where id = 'gocker") {
			t.Errorf("undo: %v", err)
		}
		groups = "group|org1|user1|3|Mine\ngroup|org2|user2|2|Yours\n"
		if _, _, err := MakeKey(t.Context(), s, all[0]); code(err) != "several_teams" {
			t.Errorf("two groups: %v", err)
		}
		groups = ""
		if _, _, err := MakeKey(t.Context(), s, all[0]); code(err) != "needs_key" {
			t.Errorf("no group: %v", err)
		}
		all[0].database = ""
		if _, _, err := MakeKey(t.Context(), s, all[0]); code(err) != "needs_key" {
			t.Errorf("no database: %v", err)
		}
	}
}
