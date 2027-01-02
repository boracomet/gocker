package catalog

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/goccy/go-yaml"

	"github.com/boracomet/gocker/internal/compose"
	"github.com/boracomet/gocker/internal/core"
)

// examples fills in the fields that have neither a default nor a generated value.
var examples = map[string]string{
	"host": "mariadb", "server": "postgresql", "password": "p@ss word", "title": "Opening soon", "text": "Come back in May.",
	"address": "https://blog.example.com", "email": "you@example.com",
}

func required(t Template) map[string]string {
	v := map[string]string{}
	for _, f := range t.Fields {
		if f.Default == "" && !f.Generated {
			v[f.Key] = examples[f.Key]
		}
	}
	return v
}

func value(env []core.EnvVar, key string) string {
	for _, e := range env {
		if e.Key == key {
			return e.Value
		}
	}
	return ""
}

func TestEveryTemplate(t *testing.T) {
	icons := []string{"database", "globe", "chart", "lock", "cloud", "note", "code", "rss", "flow", "pulse", "mail", "photo", "archive", "bell", "check", "play", "stack", "search"}
	image := regexp.MustCompile(`^((ghcr\.io|codeberg\.org)/)?[a-z0-9-]+(/[a-z0-9-]+)?:v?[0-9]+[a-z0-9.-]*$`) // a version, not "latest" ...
	newest := []string{"vaultwarden/server:latest-alpine", "listmonk/listmonk:latest", "deluan/navidrome:latest", "actualbudget/actual-server:latest",
		"stirlingtools/stirling-pdf:latest", "sissbruecker/linkding:latest-alpine", "ghcr.io/open-webui/open-webui:main",
		"linuxserver/bookstack:latest", "jvmilazz0/kavita:latest", "corentinth/it-tools:latest", "excalidraw/excalidraw:latest", "kanboard/kanboard:latest",
		"triliumnext/trilium:stable", "searxng/searxng:latest", "nocodb/nocodb:latest", "privatebin/nginx-fpm-alpine:latest", "docuseal/docuseal:latest",
		"codercom/code-server:latest", "fireflyiii/core:version-6", "miniflux/miniflux:latest", "ghcr.io/homarr-labs/homarr:latest", "ghcr.io/karakeep-app/karakeep:release"} // ... except where an exact version would never get a security fix
	good := func(s string) bool { return image.MatchString(s) || slices.Contains(newest, s) }
	volumeName, envName := regexp.MustCompile(`^[a-z][a-z0-9_-]{0,31}$`), regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	ids := map[string]bool{}
	for _, tpl := range All() {
		t.Run(tpl.ID, func(t *testing.T) {
			if ids[tpl.ID] || !regexp.MustCompile(`^[a-z0-9-]+$`).MatchString(tpl.ID) || tpl.Name == "" {
				t.Error("bad or repeated ID, or no name")
			}
			ids[tpl.ID] = true
			if got, ok := Get(tpl.ID); !ok || got.Name != tpl.Name {
				t.Error("Get does not find it")
			}
			if tpl.Compose != "" {
				composeFits(t, tpl, good)
			} else if !good(tpl.Image) || tpl.Service != "" {
				t.Errorf("image %q, service %q", tpl.Image, tpl.Service)
			}
			if tpl.Port < 1 || tpl.Port > 65535 || tpl.MemoryMB < 64 || !slices.Contains(icons, tpl.Icon) {
				t.Errorf("port %d, memory %d, icon %q", tpl.Port, tpl.MemoryMB, tpl.Icon)
			}
			if (tpl.Category == categoryDatabase) == tpl.Web || (tpl.HealthPath != "" && (!tpl.Web || tpl.HealthPath[0] != '/')) {
				t.Errorf("category %q, web %v, health %q", tpl.Category, tpl.Web, tpl.HealthPath)
			}
			if len(tpl.Command) > 1000 || strings.ContainsAny(tpl.Command, "\n\t") {
				t.Error("the command does not fit into the app's settings")
			}
			texts := []core.Text{tpl.Description}
			for _, f := range tpl.Fields {
				texts = append(texts, f.Label, f.Help)
				if f.rule != nil {
					texts = append(texts, f.rule.hint)
				}
				if f.Generated && !f.Secret {
					t.Errorf("%s: a generated value must be secret", f.Key)
				}
			}
			for _, c := range tpl.Connection {
				if texts = append(texts, c.Label); (strings.Contains(c.Value, "PASS") || strings.Contains(c.Value, "KEY")) != c.Secret && !strings.Contains(c.Value, "TOKEN") {
					t.Errorf("connection line %s: secret is %v", c.Label.EN, c.Secret)
				}
			}
			for _, x := range texts {
				// "Port" and the like may be the same word in both languages, whole sentences may not.
				if x.EN == "" || x.TR == "" || (x.EN == x.TR && strings.Contains(x.EN, " ")) {
					t.Errorf("text is not complete: %+v", x)
				}
			}
			paths := map[string]bool{}
			for _, v := range tpl.Volumes {
				if !volumeName.MatchString(v.Name) || !strings.HasPrefix(v.Path, "/") || paths[v.Path] || paths[v.Name] {
					t.Errorf("volume %+v", v)
				}
				paths[v.Path], paths[v.Name] = true, true
			}

			env, err := tpl.Render("my-app", required(tpl))
			if err != nil {
				t.Fatal(err)
			}
			seen, all := map[string]bool{}, tpl.Command
			for i, e := range env {
				if !envName.MatchString(e.Key) || seen[e.Key] || e.Key == "PORT" || e.Value == "" || strings.Contains(e.Value, "{{") {
					t.Errorf("variable %+v", e)
				}
				seen[e.Key] = true
				all += tpl.Env[i].Value
				for _, f := range tpl.Fields {
					if f.Secret && strings.Contains(tpl.Env[i].Value, "{{"+f.Key+"}}") && !e.Secret {
						t.Errorf("%s holds the secret %s but is not secret", e.Key, f.Key)
					}
				}
			}
			for _, f := range tpl.Fields {
				if !strings.Contains(all, "{{"+f.Key+"}}") {
					t.Errorf("the field %s is not used", f.Key)
				}
			}
			lines := tpl.Connect("my-app", env)
			if len(lines) != len(tpl.Connection) {
				t.Errorf("%d of %d connection lines", len(lines), len(tpl.Connection))
			}
			for _, l := range lines {
				if l.Value == "" || strings.Contains(l.Value, "{{") {
					t.Errorf("connection line %+v", l)
				}
			}
			if tpl.Category == categoryDatabase && (len(tpl.Volumes) == 0 || lines[0].Value != "my-app" || !strings.Contains(lines[len(lines)-1].Value+lines[len(lines)-2].Value, "@my-app:")) {
				t.Errorf("a database needs storage and a way to connect: %+v", lines)
			}
		})
	}
	if len(ids) < 30 {
		t.Errorf("only %d templates", len(ids))
	}
}

func TestRender(t *testing.T) {
	pg, _ := Get("postgresql")
	env, err := pg.Render("shop-db", nil)
	if err != nil {
		t.Fatal(err)
	}
	other, _ := pg.Render("shop-db", nil)
	password := value(env, "POSTGRES_PASSWORD")
	if len(password) < 30 || password == value(other, "POSTGRES_PASSWORD") {
		t.Error("every app needs its own long password")
	}
	lines := pg.Connect("shop-db", env)
	if got := lines[len(lines)-1]; got.Value != "postgresql://app:"+password+"@shop-db:5432/app" || !got.Secret {
		t.Errorf("full address: %+v", got)
	}
	if n := len(pg.Connect("shop-db", env[:2])); n >= len(lines) || n == 0 {
		t.Errorf("%d lines after a variable was removed", n)
	}

	adminer, _ := Get("adminer")
	page, _ := Get("static")
	directus, _ := Get("directus")
	for _, c := range []struct {
		tpl    Template
		values map[string]string
		field  string
		code   string
	}{
		{page, map[string]string{"title": "Soon"}, "text", "missing_field"},
		{adminer, map[string]string{"server": "http://mariadb/"}, "server", "bad_field"},
		{directus, map[string]string{"email": "me@home"}, "email", "bad_field"},
		{pg, map[string]string{"nope": "x"}, "nope", "unknown_field"},
		{pg, map[string]string{"password": "short"}, "password", "bad_field"},
		{pg, map[string]string{"password": "with@sign/in-it"}, "password", "bad_field"}, // would break the address
		{pg, map[string]string{"user": "my user"}, "user", "bad_field"},
		{pg, map[string]string{"database": "a\nb"}, "database", "bad_field"},
	} {
		_, err := c.tpl.Render("x", c.values)
		var e *core.Error
		if !errors.As(err, &e) || e.Field != c.field || e.Code != c.code || e.Status != 400 {
			t.Errorf("%v: %v", c.values, err)
		} else if v := c.values[c.field]; len(v) > 3 && strings.Contains(e.Error(), v) {
			t.Errorf("the message repeats what was typed: %v", e)
		}
	}
	// A value is text, never a placeholder of its own.
	env, err = page.Render("x", map[string]string{"title": "Soon", "text": "{{slug}}"})
	if err != nil || value(env, "PAGE_TEXT") != "{{slug}}" {
		t.Errorf("%v %v", env, err)
	}
	if _, ok := Get("nope"); ok {
		t.Error("found a template that does not exist")
	}
}

// ntfy refuses to start when its address ends with a slash.
func TestAddressWithoutSlash(t *testing.T) {
	ntfy, _ := Get("ntfy")
	env, err := ntfy.Render("x", map[string]string{"address": "https://ntfy.example.com/"})
	if err != nil || value(env, "NTFY_BASE_URL") != "https://ntfy.example.com" {
		t.Errorf("%v %v", env, err)
	}
}

// Runs the real command with another file and without nginx.
func TestSimplePageShowsTextAsTyped(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the command runs inside a container; here there is no sh to try it")
	}
	page, _ := Get("static")
	file := filepath.Join(t.TempDir(), "index.html")
	cmd := strings.ReplaceAll(page.Command, "/usr/share/nginx/html/index.html", file)
	cmd = strings.ReplaceAll(cmd, "exec nginx -g 'daemon off;'", "true")
	c := exec.Command("sh", "-c", cmd)
	c.Env = append(os.Environ(), `PAGE_TITLE=Çay & <b>"Kahve"</b> 100% $(id) \n`, "PAGE_TEXT=it's `soon`")
	if out, err := c.CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	b, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`<h1>Çay &amp; &lt;b&gt;"Kahve"&lt;/b&gt; 100% $(id) \n</h1>`, "<p>it's `soon`</p>", "<title>Çay &amp;"} {
		if !strings.Contains(string(b), want) {
			t.Errorf("%q is missing in %s", want, b)
		}
	}
}

func TestListRoute(t *testing.T) {
	p := newPanel(t)
	var body struct{ Items []map[string]any }
	if code, _ := p.call("GET", "/catalog", "", &body); code != 200 || len(body.Items) != len(All())+len(elsewhere) {
		t.Fatalf("%d with %d items", code, len(body.Items))
	}
	keys := func(m map[string]any) []string {
		var out []string
		for k := range m {
			out = append(out, k)
		}
		slices.Sort(out)
		return out
	}
	for _, item := range body.Items[:len(body.Items)-len(elsewhere)] {
		if got := keys(item); !reflect.DeepEqual(got, []string{"beta", "category", "description", "fields", "from", "icon", "id", "logo", "memoryMb", "name", "pick", "site", "tags", "top", "web", "words"}) {
			t.Fatalf("keys %v", got)
		}
		fields, ok := item["fields"].([]any)
		if !ok {
			t.Fatalf("%v: fields must be a list, never null", item["id"])
		}
		for _, f := range fields {
			if got := keys(f.(map[string]any)); !reflect.DeepEqual(got, []string{"default", "generated", "help", "key", "label", "lines", "secret"}) {
				t.Fatalf("field keys %v", got)
			}
		}
	}
}

// People find an app by its tags and by other words for it, and see whose it is.
func TestEveryAppCanBeFound(t *testing.T) {
	page, err := os.ReadFile("../../web/static/assets/js/shelf.js")
	if err != nil {
		t.Fatal(err)
	}
	logos, top := map[string]bool{}, 0
	for _, tpl := range slices.Concat(all, elsewhere) {
		if _, ok := abouts[tpl.ID]; !ok {
			t.Errorf("%s: about.go says nothing of it", tpl.ID)
		}
		if tpl.ID != "static" && !strings.HasPrefix(tpl.Site, "https://") {
			t.Errorf("%s: site %q", tpl.ID, tpl.Site)
		}
		if (tpl.Category == categoryApp) != (len(tpl.Tags) > 0) || tpl.Words == "" {
			t.Errorf("%s: tags %v, words %q", tpl.ID, tpl.Tags, tpl.Words)
		}
		for _, tag := range tpl.Tags {
			if !strings.Contains(string(page), "['"+tag+"',") {
				t.Errorf("%s: the page does not know the tag %q", tpl.ID, tag)
			}
		}
		if tpl.Top {
			top++
		}
		logos[tpl.ID+".svg"] = tpl.Logo
	}
	if top < 9 {
		t.Errorf("only %d stand out, so they would always be the same ones", top)
	}
	files, err := os.ReadDir("../../web/static/assets/logos")
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		if !logos[f.Name()] {
			t.Errorf("the logo %s belongs to no app", f.Name())
		}
		delete(logos, f.Name())
		// They come from strangers and are only ever shown as pictures. Nothing in them may do more than draw.
		b, err := os.ReadFile("../../web/static/assets/logos/" + f.Name())
		if err != nil {
			t.Fatal(err)
		}
		if bad := regexp.MustCompile(`(?i)<script|<foreignObject|<image|<style|<!|\son[a-z]+\s*=|href\s*=\s*["'][^#]|url\(\s*["']?[^#"')]`).Find(b); bad != nil || !bytes.Contains(b, []byte("viewBox")) || len(b) > 32<<10 {
			t.Errorf("%s: %s, %d bytes", f.Name(), bad, len(b))
		}
	}
	for name, wanted := range logos {
		if wanted {
			t.Errorf("no logo %s", name)
		}
	}
	if n := len(all) + len(elsewhere); len(abouts) != n {
		t.Errorf("about.go knows %d apps, there are %d", len(abouts), n)
	}
}

// What needs a whole server is shown, but nobody can start it as an app.
func TestElsewhere(t *testing.T) {
	for _, tpl := range elsewhere {
		if _, ok := Get(tpl.ID); ok || tpl.Elsewhere == nil || tpl.Image+tpl.Compose != "" {
			t.Errorf("%s can be started", tpl.ID)
		}
		if e := tpl.Elsewhere; e.Needs.EN == "" || e.Needs.TR == "" || len(e.Commands) == 0 || !strings.HasPrefix(e.Guide, "https://") {
			t.Errorf("%s: %+v", tpl.ID, e)
		}
		if !tpl.Beta || !strings.Contains(tpl.Description.EN, "the maker of Gocker") {
			t.Errorf("%s does not say what it is", tpl.ID)
		}
	}
	for _, tpl := range all {
		if tpl.Elsewhere != nil || tpl.Pick != (tpl.ID == "pursae") || tpl.Pick && !strings.Contains(tpl.Description.EN, "the maker of Gocker") {
			t.Errorf("%s: recommended %v", tpl.ID, tpl.Pick)
		}
	}
}

// composeFits checks a template of several containers the way the panel will: it reads every variable we give it and
// no other, and reaches nothing outside of its own containers.
func composeFits(t *testing.T, tpl Template, image func(string) bool) {
	t.Helper()
	if tpl.Image != "" || tpl.Command != "" || tpl.Before != "" || len(tpl.Volumes) > 0 {
		t.Error("an app of several containers has its image, command and storage in the compose file")
	}
	o, err := compose.Peek([]byte(tpl.Compose))
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(o.Services, func(p compose.Part) bool { return p.Name == tpl.Service }) {
		t.Errorf("no service %q", tpl.Service)
	}
	for _, p := range o.Services {
		if !image(p.Image) {
			t.Errorf("%s: image %q", p.Name, p.Image)
		}
	}
	var given []string
	for _, e := range tpl.Env {
		given = append(given, e.Key)
	}
	slices.Sort(given)
	slices.Sort(o.Variables)
	if !slices.Equal(given, o.Variables) {
		t.Errorf("the file asks for %v and gets %v", o.Variables, given)
	}

	var doc map[string]any
	if err := yaml.Unmarshal([]byte(tpl.Compose), &doc); err != nil {
		t.Fatal(err)
	}
	stores := doc["volumes"].(map[string]any)
	used := map[string]bool{}
	for name, s := range doc["services"].(map[string]any) {
		service := s.(map[string]any)
		list, _ := service["volumes"].([]any)
		for i, v := range list { // Compose turns the short form into this one
			from, to, _ := strings.Cut(v.(string), ":")
			if _, ok := stores[from]; !ok || used[from] || !strings.HasPrefix(to, "/") {
				t.Errorf("%s: storage %v", name, v)
			}
			used[from] = true
			list[i] = map[string]any{"type": "volume", "source": from, "target": to}
		}
		if service["restart"] != "unless-stopped" {
			t.Errorf("%s does not come back by itself", name)
		}
	}
	if len(used) != len(stores) {
		t.Errorf("storage %v, used %v", stores, used)
	}
	raw, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	f, err := compose.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	if out := f.Reaches("/nowhere"); len(out) > 0 {
		t.Errorf("it would not start: %v", out)
	}
}
