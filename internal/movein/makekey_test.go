package movein

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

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

// coolifyBox answers our commands as a Coolify would, with what they say about the key and the switch.
type coolifyBox struct {
	on, broken bool
	only       string
	keys       []string
	asked      []string
	needed     bool // a person made a key there, or uses one
}

func (c *coolifyBox) answer(php string) (string, error) {
	_, rest, _ := strings.Cut(php, `"token" => "`)
	mark, _, _ := strings.Cut(rest, `"`)
	switch {
	case strings.Contains(php, "findOrFail"):
		if c.broken {
			return "", errors.New("no column")
		}
		c.keys, c.on = append(c.keys, mark), c.on || strings.Contains(php, `"is_api_enabled" => true`)
		return "   WARN  something\nGOCKER<{\"id\":\"12\"}>\n", nil
	case strings.Contains(php, "delete()"):
		_, rest, _ = strings.Cut(php, `where("token", "`)
		mark, _, _ = strings.Cut(rest, `"`)
		was := len(c.keys)
		c.keys = slices.DeleteFunc(c.keys, func(k string) bool { return k == mark })
		if (was > len(c.keys) || strings.Contains(php, "|| true)")) && strings.Contains(php, `"is_api_enabled" => false`) && !c.needed {
			c.on = false
		}
		return fmt.Sprintf(`GOCKER<{"gone":%d}>`, was-len(c.keys)), nil
	}
	return fmt.Sprintf(`GOCKER<{"user":"0","team":"0","on":%t,"only":"%s"}>`, c.on, c.only), nil
}

func (c *coolifyBox) server(t *testing.T) (*oldServer, Found) {
	s := coolifyServer()
	s.answer = func(id, _ string, cmd []string) (string, error) {
		if id != "id-coolify" || cmd[2] != "tinker" {
			t.Errorf("asked %s for %v", id, cmd)
		}
		return c.answer(cmd[len(cmd)-1])
	}
	all, err := Find(t.Context(), s)
	if err != nil {
		t.Fatal(err)
	}
	return s, all[0]
}

// kept is where a test writes traces down.
type kept struct{ all []Trace }

func (k *kept) note(t Trace) error { k.all = append(k.all, t); return nil }

func (k *kept) last() Trace { return k.all[len(k.all)-1] }

func TestMakeKeyCoolify(t *testing.T) {
	c, k := &coolifyBox{}, &kept{}
	s, f := c.server(t)
	key, err := MakeKey(t.Context(), s, f, k.note)
	if err != nil {
		t.Fatal(err)
	}
	id, secret, _ := strings.Cut(key, "|")
	sum := sha256.Sum256([]byte(secret))
	mark := hex.EncodeToString(sum[:])
	if id != "12" || len(secret) != 48 || !slices.Equal(c.keys, []string{mark}) {
		t.Errorf("the key and what Coolify knows do not fit")
	}
	if len(k.all) != 2 || k.all[0].Mark != mark || !k.all[0].Closed || k.all[0].Opened || !k.last().Opened {
		t.Errorf("written down: %+v", k.all)
	}
	if !c.on {
		t.Error("the API was not switched on")
	}
	if done, err := TakeBack(t.Context(), s, f, k.last()); err != nil || !done || c.on || len(c.keys) > 0 {
		t.Errorf("taken back: %v, %v, %+v", done, err, c)
	}
	if strings.Contains(strings.Join(s.asked, "\n")+fmt.Sprint(k.all), secret) {
		t.Error("the key was part of a command or written down")
	}

	c.on, s.asked = true, nil // it stays on
	if _, err = MakeKey(t.Context(), s, f, k.note); err != nil {
		t.Fatal(err)
	}
	if done, err := TakeBack(t.Context(), s, f, k.last()); err != nil || !done || !c.on || strings.Contains(strings.Join(s.asked, "\n"), `"is_api_enabled" =>`) {
		t.Errorf("it changed a switch that was fine: %v, %v", done, err)
	}

	// Coolify only lets some addresses in.
	status := http.StatusForbidden
	web := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(status) }))
	defer web.Close()
	c.only, f.Address = "203.0.113.7", web.URL
	if _, err = MakeKey(t.Context(), s, f, k.note); code(err) != "needs_key" {
		t.Errorf("shut out: %v", err)
	}
	status = http.StatusOK
	if _, err = MakeKey(t.Context(), s, f, k.note); err != nil {
		t.Errorf("let in: %v", err)
	}
}

// Nothing is changed over there before it is written down here.
func TestMakeKeyWritesDownFirst(t *testing.T) {
	full := errors.New("the disk is full")
	c := &coolifyBox{}
	s, f := c.server(t)
	if _, err := MakeKey(t.Context(), s, f, func(Trace) error { return full }); !errors.Is(err, full) || c.on || len(c.keys) > 0 {
		t.Errorf("Coolify: %v, %+v", err, c)
	}
	d := dokployServer()
	d.answer = func(string, string, []string) (string, error) {
		return "column|id||\ncolumn|key||\ngroup|org1|user1|3|Mine\n", nil
	}
	all, _ := Find(t.Context(), d)
	if _, err := MakeKey(t.Context(), d, all[0], func(Trace) error { return full }); !errors.Is(err, full) || len(d.asked) != 1 {
		t.Errorf("Dokploy: %v, %q", err, d.asked)
	}
}

func TestTakeBackCoolify(t *testing.T) {
	now := time.Now().Unix()
	for name, x := range map[string]struct {
		t      Trace
		there  bool // our key
		needed bool
		done   bool
		on     bool // afterwards; it is on before
	}{
		"killed after the command":             {Trace{Closed: true, At: now}, true, false, true, false},
		"killed while the key was used":        {Trace{Closed: true, Opened: true, At: now}, true, false, true, false},
		"killed before the command got there":  {Trace{Closed: true, At: now}, false, false, false, true},
		"it never got there":                   {Trace{Closed: true, At: now - 600}, false, false, true, true},
		"the key is cleared away":              {Trace{Closed: true, Opened: true, At: now - 9000}, false, false, true, false},
		"the clock was wrong when it was made": {Trace{Closed: true, At: now + 86400}, false, false, true, true},
		"nobody can tell after a day":          {Trace{Closed: true, At: now - 86400}, false, false, true, false},
		"somebody needs it now":                {Trace{Closed: true, Opened: true, At: now - 600}, true, true, true, true},
		"it was on before":                     {Trace{At: now}, true, false, true, true},
	} {
		c := &coolifyBox{on: true, needed: x.needed}
		s, f := c.server(t)
		if x.t.Mark = "abc"; x.there {
			c.keys = []string{"abc"}
		}
		done, err := TakeBack(t.Context(), s, f, x.t)
		if err != nil || done != x.done || c.on != x.on || len(c.keys) > 0 {
			t.Errorf("%s: done %v, on %v, %v", name, done, c.on, err)
		}
	}
	s := coolifyServer()
	s.answer = func(string, string, []string) (string, error) { return "PHP Fatal error", nil }
	all, _ := Find(t.Context(), s)
	if done, err := TakeBack(t.Context(), s, all[0], Trace{Mark: "abc", Opened: true}); done || err == nil {
		t.Errorf("without an answer nothing is taken back: %v, %v", done, err)
	}
}

// What a person does in Coolify in the meantime decides whether its API stays on.
func TestTakeBackCoolifyAsksForSignsOfAPerson(t *testing.T) {
	c := &coolifyBox{}
	s, f := c.server(t)
	_, _ = TakeBack(t.Context(), s, f, Trace{Mark: "abc", Closed: true, Opened: true, At: 1000})
	for _, want := range []string{`$q("created_at", 1000) ||`, `getRawOriginal("updated_at")) > 1090 && $q("last_used_at", 1090)`, "if ($s->is_api_enabled && !$kept)"} {
		if !strings.Contains(s.asked[0], want) {
			t.Errorf("%s is missing in %s", want, s.asked[0])
		}
	}
	if strings.Contains(s.asked[0], "%!") {
		t.Error(s.asked[0])
	}
}

func TestGone(t *testing.T) {
	c, d := coolifyServer(), dokployServer()
	away := &oldServer{all: slices.DeleteFunc(slices.Clone(c.all), func(n core.Neighbor) bool { return n.Name == "coolify" })}
	for _, x := range []struct {
		s     *oldServer
		panel string
		want  bool
	}{{c, Coolify, false}, {away, Coolify, false}, {d, Coolify, true}, {c, Dokploy, true}, {d, Dokploy, false}, {&oldServer{services: d.services}, Dokploy, false}} {
		if got, err := Gone(t.Context(), x.s, x.panel); err != nil || got != x.want {
			t.Errorf("%s: %v, %v", x.panel, got, err)
		}
	}
}

func TestMakeKeyCoolifyFails(t *testing.T) {
	s := coolifyServer()
	all, _ := Find(t.Context(), s)
	for name, answer := range map[string]string{"no answer": "PHP Fatal error", "nobody": `GOCKER<{"user":"","team":"0","on":true,"only":""}>`} {
		k := &kept{}
		s.asked, s.answer = nil, func(string, string, []string) (string, error) { return answer, nil }
		if _, err := MakeKey(t.Context(), s, all[0], k.note); code(err) != "needs_key" || len(k.all) > 0 || len(s.asked) != 1 {
			t.Errorf("%s: %v", name, err)
		}
	}
	c, k := &coolifyBox{broken: true}, &kept{}
	s, f := c.server(t)
	if _, err := MakeKey(t.Context(), s, f, k.note); code(err) != "needs_key" || len(k.all) != 1 || k.last().Opened {
		t.Errorf("half done: %v, %+v", err, k.all)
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
			switch {
			case strings.HasPrefix(stdin, "insert"):
				return regexp.MustCompile(`gocker\w+`).FindString(stdin) + "\n", nil
			case strings.HasPrefix(stdin, "with gone"):
				return "1\n", nil
			}
			return "column|" + strings.Join(columns, "||\ncolumn|") + "||\n" + groups, nil
		}
		all, _ := Find(t.Context(), s)
		k := &kept{}
		key, err := MakeKey(t.Context(), s, all[0], k.note)
		if err != nil {
			t.Fatal(err)
		}
		insert := s.asked[1]
		sum := sha256.Sum256([]byte(key))
		for _, want := range []string{base64.RawURLEncoding.EncodeToString(sum[:]), `{"organizationId":"org1"}`, "'user1'", "interval '1 hour'", k.last().Mark, "where now() <= to_timestamp("} {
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
		if len(key) != 64 || strings.Contains(strings.Join(s.asked, "\n")+fmt.Sprint(k.all), key) {
			t.Error("the key was part of a statement or written down")
		}
		if done, err := TakeBack(t.Context(), s, all[0], k.last()); err != nil || !done || !strings.Contains(s.asked[2], "delete from apikey where id = '"+k.last().Mark+"'") {
			t.Errorf("taken back: %v, %v", done, err)
		}
		if _, err := TakeBack(t.Context(), s, all[0], Trace{Mark: "x' or 'a' = 'a"}); err == nil {
			t.Error("this is no number of a key")
		}
		groups = "group|org1|user1|3|Mine\ngroup|org2|user2|2|Yours\n"
		if _, err := MakeKey(t.Context(), s, all[0], k.note); code(err) != "several_teams" {
			t.Errorf("two groups: %v", err)
		}
		groups = ""
		if _, err := MakeKey(t.Context(), s, all[0], k.note); code(err) != "needs_key" {
			t.Errorf("no group: %v", err)
		}
		all[0].database = ""
		if _, err := MakeKey(t.Context(), s, all[0], k.note); code(err) != "needs_key" {
			t.Errorf("no database: %v", err)
		}
	}
}
