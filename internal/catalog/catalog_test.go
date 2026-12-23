package catalog

import (
	"encoding/json"
	"errors"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/boracomet/gocker/internal/core"
)

// examples fills in the fields that have neither a default nor a generated value.
var examples = map[string]string{
	"host": "mariadb", "server": "postgresql", "password": "p@ss word", "title": "Opening soon", "text": "Come back in May.",
	"databaseUrl": "postgresql://app:abcdefghjkmn@postgresql:5432/app", "address": "https://blog.example.com", "email": "you@example.com",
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
	icons := []string{"database", "globe", "chart", "lock", "cloud", "note", "code", "rss", "flow", "pulse", "mail", "photo"}
	image := regexp.MustCompile(`^[a-z0-9]+(/[a-z0-9-]+)?:v?[0-9]+[a-z0-9.-]*$`) // a version, not "latest" ...
	const newest = "vaultwarden/server:latest-alpine"                            // ... except where an exact version would never get a security fix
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
			if (!image.MatchString(tpl.Image) && tpl.Image != newest) || tpl.Port < 1 || tpl.Port > 65535 || tpl.MemoryMB < 64 || !slices.Contains(icons, tpl.Icon) {
				t.Errorf("image %q, port %d, memory %d, icon %q", tpl.Image, tpl.Port, tpl.MemoryMB, tpl.Icon)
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
				if texts = append(texts, c.Label); strings.Contains(c.Value, "PASSWORD") != c.Secret && !strings.Contains(c.Value, "TOKEN") {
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
	if len(ids) < 15 {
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

	wp, _ := Get("wordpress")
	directus, _ := Get("directus")
	for _, c := range []struct {
		tpl    Template
		values map[string]string
		field  string
		code   string
	}{
		{wp, map[string]string{"host": "mariadb"}, "password", "missing_field"},
		{wp, map[string]string{"host": "http://mariadb/", "password": "x"}, "host", "bad_field"},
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
	env, err = wp.Render("x", map[string]string{"host": "mariadb", "password": "{{slug}}"})
	if err != nil || value(env, "WORDPRESS_DB_PASSWORD") != "{{slug}}" {
		t.Errorf("%v %v", env, err)
	}
	if _, ok := Get("nope"); ok {
		t.Error("found a template that does not exist")
	}
}

// The full address on PostgreSQL's page is what Umami asks for.
func TestUmamiTakesTheAddressOfPostgreSQL(t *testing.T) {
	pg, _ := Get("postgresql")
	umami, _ := Get("umami")
	env, _ := pg.Render("db", nil)
	lines := pg.Connect("db", env)
	if _, err := umami.Render("umami", map[string]string{"databaseUrl": lines[len(lines)-1].Value}); err != nil {
		t.Error(err)
	}
	for _, bad := range []string{"db", "mysql://a:b@c/d", "postgresql://db:5432/app", "postgresql://app:x@db:5432"} {
		if _, err := umami.Render("umami", map[string]string{"databaseUrl": bad}); err == nil {
			t.Errorf("%q was accepted", bad)
		}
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
	gin.SetMode(gin.TestMode)
	r := gin.New()
	New().Routes(r.Group("/open"), r.Group("/api"))
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest("GET", "/api/catalog", nil))
	var body struct{ Items []map[string]any }
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil || w.Code != 200 || len(body.Items) != len(All()) {
		t.Fatalf("%d %v %d items", w.Code, err, len(body.Items))
	}
	keys := func(m map[string]any) []string {
		var out []string
		for k := range m {
			out = append(out, k)
		}
		slices.Sort(out)
		return out
	}
	for _, item := range body.Items {
		if got := keys(item); !reflect.DeepEqual(got, []string{"category", "description", "fields", "icon", "id", "memoryMb", "name", "web"}) {
			t.Fatalf("keys %v", got)
		}
		fields, ok := item["fields"].([]any)
		if !ok {
			t.Fatalf("%v: fields must be a list, never null", item["id"])
		}
		for _, f := range fields {
			if got := keys(f.(map[string]any)); !reflect.DeepEqual(got, []string{"default", "generated", "help", "key", "label", "secret"}) {
				t.Fatalf("field keys %v", got)
			}
		}
	}
}
