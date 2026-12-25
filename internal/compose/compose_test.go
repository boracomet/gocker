package compose

import (
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/boracomet/gocker/internal/core"
)

func TestPeek(t *testing.T) {
	o, err := Peek([]byte(`
x-common: &common
  restart: always
services:
  db:
    <<: *common
    image: postgres:17
    ports: ["127.0.0.1:5432:5432"]
  web:
    <<: *common
    build: .
    ports:
      - "${PORT:-8080}:${INNER:-3000}"
      - target: 9000
        published: "9000"
        protocol: udp
      - "4000-4002:4000-4002/tcp"
    expose: [3000, "3001"]
  cache:
    image: ${CACHE:-redis:8}
`))
	if err != nil {
		t.Fatal(err)
	}
	want := Outline{Service: "web", Port: 3000, Variables: []string{}, Services: []Part{
		{"cache", "redis:8", []int{}}, {"db", "postgres:17", []int{5432}}, {"web", "", []int{3000, 4000, 3001}}}}
	if !reflect.DeepEqual(o, want) {
		t.Errorf("got  %+v\nwant %+v", o, want)
	}
	o, err = Peek([]byte("services:\n  web:\n    image: x\n    environment:\n      A: ${ONE}\n      B: \"$TWO ${THREE:?why} ${FOUR:-4} $$FIVE ${ONE}\"\n      # C: ${SIX}\n"))
	if err != nil || !slices.Equal(o.Variables, []string{"ONE", "TWO", "THREE"}) {
		t.Errorf("asks for %q, %v", o.Variables, err)
	}
	for text, code := range map[string]string{
		"services:\n\tweb: {}":                  "bad_compose",
		"services: {}":                          "no_services",
		"just a text":                           "bad_compose",
		"":                                      "no_services",
		"services: {'a b': {}}":                 "bad_service",
		"#" + strings.Repeat("x", MaxText):      "compose_too_long",
		"services: {web: {image: a}}\nfoo: [1,": "bad_compose",
	} {
		_, err := Peek([]byte(text))
		var e *core.Error
		if !errors.As(err, &e) || e.Code != code {
			t.Errorf("%.30q: got %v, want %s", text, err, code)
		}
	}
}

func parse(t *testing.T, raw string) *File {
	t.Helper()
	f, err := Parse([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	return f
}

// harmless is what most projects look like.
const harmless = `{"name":"shop","services":{
 "db":{"image":"postgres:17","command":null,"entrypoint":null,"environment":{"POSTGRES_PASSWORD":"a$$b"},"networks":{"default":null},
   "restart":"always","volumes":[{"type":"volume","source":"data","target":"/var/lib/postgresql/data","volume":{}}],
   "healthcheck":{"test":["CMD","pg_isready"]},"cap_add":["CHOWN","CAP_SETUID"]},
 "web":{"build":{"context":"/p","dockerfile":"Dockerfile","args":{"A":"1"},"tags":["other:latest"]},"container_name":"web","profiles":["x"],
   "depends_on":{"db":{"condition":"service_healthy","required":true}},"networks":{"default":null},"x-note":"y",
   "ports":[{"mode":"ingress","target":3000,"published":"80","protocol":"tcp"},{"mode":"ingress","target":53,"published":"53","protocol":"udp"}],
   "labels":{"mine":"1","dev.gocker.app":"stolen"},"env_file":[{"path":"/p/.env"}],
   "volumes":[{"type":"bind","source":"/p/conf","target":"/conf","read_only":true,"bind":{"create_host_path":true}}],
   "secrets":[{"source":"key","target":"/run/secrets/key"}]},
 "tools":{"image":"alpine","network_mode":"service:web","deploy":{"resources":{"limits":{"cpus":1,"memory":"104857600"}}}}},
 "networks":{"default":{"name":"shop_default","ipam":{}}},"volumes":{"data":{"name":"shop_data"},"My cache":null},
 "secrets":{"key":{"name":"shop_key","file":"/p/key.txt"},"late":{"environment":"LATE_KEY"}}}`

func TestHarmless(t *testing.T) {
	f := parse(t, harmless)
	if got := f.Reaches("/p"); len(got) != 0 {
		t.Errorf("refused: %v", got)
	}
	if got := f.Needs(); !slices.Equal(got, []string{"LATE_KEY"}) {
		t.Errorf("needs %v", got)
	}
}

func TestReaches(t *testing.T) {
	const secret = `"secrets":{"k":{"file":"/etc/shadow"}}`
	for what, raw := range map[string]string{
		"privileged":       `{"services":{"a":{"image":"x","privileged":true}}}`,
		"cap":              `{"services":{"a":{"image":"x","cap_add":["SYS_ADMIN"]}}}`,
		"dropped cap":      `{"services":{"a":{"image":"x","cap_add":["NET_RAW"]}}}`,
		"all caps":         `{"services":{"a":{"image":"x","cap_add":["ALL"]}}}`,
		"devices":          `{"services":{"a":{"image":"x","devices":[{"source":"/dev/sda"}]}}}`,
		"gpus":             `{"services":{"a":{"image":"x","gpus":"all"}}}`,
		"deploy devices":   `{"services":{"a":{"image":"x","deploy":{"resources":{"reservations":{"devices":[{"capabilities":["gpu"]}]}}}}}}`,
		"host network":     `{"services":{"a":{"image":"x","network_mode":"host"}}}`,
		"container net":    `{"services":{"a":{"image":"x","network_mode":"container:other"}}}`,
		"named net":        `{"services":{"a":{"image":"x","network_mode":"gocker"}}}`,
		"missing service":  `{"services":{"a":{"image":"x","network_mode":"service:b"}}}`,
		"pid":              `{"services":{"a":{"image":"x","pid":"host"}}}`,
		"ipc":              `{"services":{"a":{"image":"x","ipc":"host"}}}`,
		"uts":              `{"services":{"a":{"image":"x","uts":"host"}}}`,
		"userns":           `{"services":{"a":{"image":"x","userns_mode":"host"}}}`,
		"cgroup":           `{"services":{"a":{"image":"x","cgroup_parent":"/"}}}`,
		"runtime":          `{"services":{"a":{"image":"x","runtime":"nvidia"}}}`,
		"oom":              `{"services":{"a":{"image":"x","oom_score_adj":-1000}}}`,
		"socket":           `{"services":{"a":{"image":"x","volumes":[{"type":"bind","source":"/var/run/docker.sock","target":"/s"}]}}}`,
		"root":             `{"services":{"a":{"image":"x","volumes":[{"type":"bind","source":"/","target":"/s"}]}}}`,
		"neighbour folder": `{"services":{"a":{"image":"x","volumes":[{"type":"bind","source":"/project/x","target":"/s"}]}}}`,
		"way out":          `{"services":{"a":{"image":"x","volumes":[{"type":"bind","source":"/p/../etc","target":"/s"}]}}}`,
		"propagation":      `{"services":{"a":{"image":"x","volumes":[{"type":"bind","source":"/p/x","target":"/s","bind":{"propagation":"rshared"}}]}}}`,
		"pipe":             `{"services":{"a":{"image":"x","volumes":[{"type":"npipe","source":"x","target":"/s"}]}}}`,
		"foreign volume":   `{"services":{"a":{"image":"x","volumes":[{"type":"volume","source":"other","target":"/s"}]}}}`,
		"external volume":  `{"services":{"a":{"image":"x"}},"volumes":{"v":{"external":true,"name":"other"}}}`,
		"volume options":   `{"services":{"a":{"image":"x"}},"volumes":{"v":{"driver":"local","driver_opts":{"type":"none","device":"/","o":"bind"}}}}`,
		"external network": `{"services":{"a":{"image":"x"}},"networks":{"n":{"external":true,"name":"other"}}}`,
		"host driver":      `{"services":{"a":{"image":"x"}},"networks":{"n":{"driver":"macvlan"}}}`,
		"secret":           `{"services":{"a":{"image":"x"}},` + secret + `}`,
		"api socket":       `{"services":{"a":{"image":"x","use_api_socket":true}}}`,
		"provider":         `{"services":{"a":{"provider":{"type":"x"}}}}`,
		"models":           `{"services":{"a":{"image":"x"}},"models":{"m":{"model":"ai/x"}}}`,
		"something new":    `{"services":{"a":{"image":"x","brand_new":"yes"}}}`,
		"sysctl":           `{"services":{"a":{"image":"x","sysctls":{"kernel.shmmax":"1"}}}}`,
		"seccomp":          `{"services":{"a":{"image":"x","security_opt":["seccomp=unconfined"]}}}`,
		"new rights":       `{"services":{"a":{"image":"x","security_opt":["no-new-privileges:false"]}}}`,
		"logging":          `{"services":{"a":{"image":"x","logging":{"driver":"syslog"}}}}`,
		"hook":             `{"services":{"a":{"image":"x","post_start":[{"command":["x"],"privileged":true}]}}}`,
		"volumes_from":     `{"services":{"a":{"image":"x","volumes_from":["container:other"]}}}`,
		"build context":    `{"services":{"a":{"build":{"context":"/etc"}}}}`,
		"build file":       `{"services":{"a":{"build":{"context":"/p","dockerfile":"../x"}}}}`,
		"build more":       `{"services":{"a":{"build":{"context":"/p","additional_contexts":{"x":"/etc"}}}}}`,
		"build host":       `{"services":{"a":{"build":{"context":"/p","network":"host"}}}}`,
		"build rights":     `{"services":{"a":{"build":{"context":"/p","entitlements":["security.insecure"]}}}}`,
		"build privileged": `{"services":{"a":{"build":{"context":"/p","privileged":true}}}}`,
		"build ssh":        `{"services":{"a":{"build":{"context":"/p","ssh":["default"]}}}}`,
		"part of a folder": `{"services":{"a":{"image":"x","volumes":[{"type":"bind","source":"/p/d","target":"/s"}]},
			"b":{"image":"x","volumes":[{"type":"bind","source":"/p/d/x","target":"/s","read_only":true}]}}}`,
	} {
		if len(parse(t, raw).Reaches("/p")) == 0 {
			t.Errorf("%s: allowed", what)
		}
	}
	f := parse(t, `{"services":{"b":{"image":"x","volumes":[{"type":"bind","source":"/p/d/x","target":"/s","read_only":true}]}}}`)
	if len(f.Reaches("/p")) != 0 || len(f.Reaches("/p", "/p/d")) == 0 || len(f.Reaches("/p", "/p/d/x")) != 0 {
		t.Error("folders of running containers are not looked at properly")
	}
}

func wired(t *testing.T, raw string, s Setup) map[string]any {
	t.Helper()
	f := parse(t, raw)
	s.Service, s.FileKey = "dev.gocker.service", "dev.gocker.files"
	if s.Store == nil {
		s.Store = func(n string) string { return "gocker_app_x_" + n }
	}
	if err := f.Wire(s); err != nil {
		t.Fatal(err)
	}
	out, err := f.JSON()
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(out, &doc); err != nil {
		t.Fatal(err)
	}
	return doc
}

func at(doc any, keys ...string) any {
	for _, k := range keys {
		m, _ := doc.(map[string]any)
		doc = m[k]
	}
	return doc
}

func asJSON(v any) string { b, _ := json.Marshal(v); return string(b) }

func TestWire(t *testing.T) {
	doc := wired(t, harmless, Setup{
		Labels: map[string]string{"dev.gocker.app": "app_x"}, BuildLabels: map[string]string{"dev.gocker.image.app": "app_x"},
		Serve: map[string][]int{"web": {3000}, "tools": {7000}}, Images: map[string]string{"web": "gocker/shop-web:1", "db": "postgres@sha256:1"},
		Files: func(s string) string { return map[string]string{"web": "sum"}[s] },
	})
	for _, x := range []struct {
		want string
		path []string
	}{
		{`"gocker/shop-web:1"`, []string{"services", "web", "image"}},
		{`"alpine"`, []string{"services", "tools", "image"}},
		{`{"dev.gocker.app":"app_x","dev.gocker.files":"sum","dev.gocker.service":"web","mine":"1"}`, []string{"services", "web", "labels"}},
		{`{"dev.gocker.app":"app_x","dev.gocker.service":"db"}`, []string{"services", "db", "labels"}},
		// The port that others reach, only on this machine, and that of the service that shares its network.
		{`[{"host_ip":"127.0.0.1","mode":"ingress","protocol":"tcp","target":7000},{"host_ip":"127.0.0.1","mode":"ingress","protocol":"tcp","target":3000}]`, []string{"services", "web", "ports"}},
		{`null`, []string{"services", "tools", "ports"}},
		{`null`, []string{"services", "db", "ports"}},
		{`null`, []string{"services", "web", "container_name"}},
		{`null`, []string{"services", "web", "profiles"}},
		{`null`, []string{"services", "web", "env_file"}},
		{`null`, []string{"services", "web", "build", "tags"}},
		{`{"dev.gocker.image.app":"app_x"}`, []string{"services", "web", "build", "labels"}},
		{`["MKNOD","NET_RAW","AUDIT_WRITE","SETFCAP"]`, []string{"services", "db", "cap_drop"}},
		{`["no-new-privileges:true"]`, []string{"services", "db", "security_opt"}},
		{`512`, []string{"services", "db", "pids_limit"}},
		{`"a$$b"`, []string{"services", "db", "environment", "POSTGRES_PASSWORD"}}, // compose reads it once more
		{`{"external":true,"name":"gocker_app_x_data"}`, []string{"volumes", "data"}},
		{`null`, []string{"networks", "default", "name"}},
		{`null`, []string{"name"}},
	} {
		if got := asJSON(at(doc, x.path...)); got != x.want {
			t.Errorf("%s: got %s, want %s", strings.Join(x.path, "."), got, x.want)
		}
	}
	if err := parse(t, harmless).Wire(Setup{Serve: map[string][]int{"gone": {1}}, Store: func(s string) string { return s }}); !errors.Is(err, ErrNoService) {
		t.Errorf("a service that does not exist: %v", err)
	}
}

func TestWireTrusted(t *testing.T) {
	s := Setup{Literal: true, Serve: map[string][]int{"web": {3000}, "db": {5432}}}
	doc := wired(t, harmless, s)
	if got := asJSON(at(doc, "services", "web", "ports")); strings.Count(got, `"target":3000`) != 1 || !strings.Contains(got, `"published":"80"`) || !strings.Contains(got, `"udp"`) {
		t.Errorf("the ports of the file: %s", got)
	}
	if got := asJSON(at(doc, "services", "db", "ports")); !strings.Contains(got, `"target":5432`) {
		t.Errorf("a port somebody needs: %s", got)
	}
	if at(doc, "services", "db", "cap_drop") != nil || at(doc, "services", "web", "container_name") != "web" {
		t.Error("a trusted project was changed")
	}
	s.Kept = true // it keeps its storage and networks, too
	doc = wired(t, harmless, s)
	if at(doc, "volumes", "data", "name") != "shop_data" || at(doc, "networks", "default", "name") != "shop_default" {
		t.Errorf("an existing project lost its names: %s", asJSON(doc["volumes"]))
	}
}

func TestStoreNames(t *testing.T) {
	seen := map[string]bool{}
	for _, k := range []string{"data", "Data", "a b", "a-b", "a.b", FilesStore, strings.Repeat("x", 60), strings.Repeat("x", 61), "çok"} {
		n := StoreName(k)
		if !plainName.MatchString(n) || seen[n] || n == FilesStore {
			t.Errorf("%q becomes %q", k, n)
		}
		seen[n] = true
	}
	if StoreName("data") != "data" {
		t.Error("a plain name was changed")
	}
	got := parse(t, `{"services":{"a":{"image":"x"}},"volumes":{"v":null,"w":{"external":true},"z":{"driver_opts":{"o":"x"}}}}`).Stores()
	if !reflect.DeepEqual(got, []Store{{"v", "v"}}) {
		t.Errorf("stores: %v", got)
	}
}

func TestOverride(t *testing.T) {
	done := parse(t, `{"services":{"a":{"image":"x","environment":{"FROM_FILE":"old","FIXED":"file"}},"b":{"image":"x"},"c":{"image":"x","environment":{"FIXED":"file","FROM_FILE":"old"}}}}`)
	raw := parse(t, `{"services":{"a":{"image":"x","environment":{"FIXED":"file"},"env_file":[{"path":"/p/.env","required":true}]},"b":{"image":"x"},"c":{"image":"x","environment":["FIXED=${X}"],"env_file":[{"path":"/p/.env"}]}}}`)
	done.Override(raw, "/p/.env", map[string]string{"FROM_FILE": "n$w", "FIXED": "panel"})
	if got := asJSON(done.service("a")["environment"]); got != `{"FIXED":"file","FROM_FILE":"n$$w"}` {
		t.Errorf("a: %s", got)
	}
	if got := asJSON(done.service("c")["environment"]); got != `{"FIXED":"file","FROM_FILE":"n$$w"}` {
		t.Errorf("c, which has a list: %s", got)
	}
	if done.service("b")["environment"] != nil {
		t.Error("b does not read the file")
	}
}

func TestWithin(t *testing.T) {
	for _, x := range []struct {
		dir, p, rel string
		ok          bool
	}{{"/p", "/p/a/b", "a/b", true}, {"/p", "/p", ".", true}, {"/p", "/pq", "", false}, {"/p", "/p/../q", "", false}, {"/", "/etc", "etc", true}} {
		if rel, ok := Within(x.dir, x.p); ok != x.ok || (ok && rel != x.rel) {
			t.Errorf("%s in %s: %q %v", x.p, x.dir, rel, ok)
		}
	}
}

// A few lines of aliases stand for gigabytes of text. Nobody may fill the memory of the panel with them.
func TestPeekDoesNotGrow(t *testing.T) {
	text := "x0: &x0 [a, a, a, a, a, a, a, a, a, a]\n"
	for i := range 12 {
		one := fmt.Sprintf("*x%d", i)
		text += fmt.Sprintf("x%d: &x%d [%s]\n", i+1, i+1, strings.Join(slices.Repeat([]string{one}, 10), ", "))
	}
	if o, err := Peek([]byte(text + "services:\n  web: {image: *x12}\n")); !errors.Is(err, errGrows) {
		t.Errorf("%+v %v", o, err)
	}
	if text := "x: &x {restart: always}\nservices:\n" + strings.Repeat("  a: {<<: *x}\n", 200); Grows([]byte(text)) {
		t.Error("a normal file is refused")
	}
}
