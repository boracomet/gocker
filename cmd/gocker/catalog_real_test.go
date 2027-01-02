package main

import (
	"bytes"
	"cmp"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/boracomet/gocker/internal/catalog"
	"github.com/boracomet/gocker/internal/config"
	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/s3"
)

// templateFields is what a person has to fill in, because Gocker cannot know it.
var templateFields = map[string][]m{
	"ghost":      {{"key": "address", "value": "http://news.example.com"}},
	"bookstack":  {{"key": "address", "value": "http://try-bookstack.localhost"}},
	"wikijs":     {{"key": "email", "value": "owner@example.com"}},
	"directus":   {{"key": "email", "value": "owner@example.com"}},
	"joomla":     {{"key": "email", "value": "owner@example.com"}},
	"pgadmin":    {{"key": "email", "value": "owner@example.com"}},
	"open-webui": {{"key": "email", "value": "owner@example.com"}},
	"adminer":    {{"key": "server", "value": "shop-database"}},
	"pursae":     {{"key": "setupCode", "value": "only-for-this-test"}},
	"pocket-id":  {{"key": "address", "value": "https://id.example.com"}},
	"static":     {{"key": "title", "value": "Opening soon"}, {"key": "text", "value": "Come back on Monday."}},
}

// firstPage is what a visitor opens of an app that has nothing at its main address.
var firstPage = map[string]string{"typesense": "/health", "mailpit": "/livez", "pursae": "/wp-admin/install?token=only-for-this-test"}

// The real test takes long, so a field that it does not fill in must be noticed before.
func TestReadyMadeAppsAreFilledIn(t *testing.T) {
	for _, x := range catalog.All() {
		values := map[string]string{}
		for _, f := range templateFields[x.ID] {
			values[f["key"].(string)] = f["value"].(string)
		}
		if _, err := x.Render("try", values); err != nil {
			t.Errorf("%s: %v", x.ID, err)
		}
	}
}

// TestReadyMadeApps starts every ready-made app for real, the way somebody would who only presses "Publish",
// visits it, and looks whether it also comes back after a restart. It loads several gigabytes of images,
// so it runs only on GitHub's machines (.github/workflows/real.yml), each of which takes a part of them.
func TestReadyMadeApps(t *testing.T) {
	if os.Getenv("GOCKER_TEMPLATE_TEST") != "1" {
		t.Skip("set GOCKER_TEMPLATE_TEST=1 to start all ready-made apps in the container engine of this machine")
	}
	part, parts := 0, 1
	if s := os.Getenv("GOCKER_TEMPLATE_PART"); s != "" { // such as 2/4
		if _, err := fmt.Sscanf(s, "%d/%d", &part, &parts); err != nil || part < 1 || part > parts {
			t.Fatalf("GOCKER_TEMPLATE_PART=%s", s)
		}
		part--
	}
	cfg, b := startGocker(t)
	var list struct {
		Items []struct {
			ID, Name, Category string
			Web                bool
		}
	}
	b.call("GET", "/catalog", nil, &list, 200)
	if len(list.Items) == 0 {
		t.Fatal("no ready-made apps")
	}
	if only := strings.Fields(os.Getenv("GOCKER_TEMPLATE_APPS")); len(only) > 0 {
		kept := list.Items[:0]
		for _, x := range list.Items {
			if slices.Contains(only, x.ID) {
				kept = append(kept, x)
			}
		}
		if list.Items = kept; len(kept) != len(only) {
			t.Fatalf("of %q there are only %v", only, kept)
		}
	}
	create := func(t *testing.T, id, name string, env []m) site {
		var a appAnswer
		here := *b
		here.t = t
		here.call("POST", "/apps", m{"name": name, "source": "template", "templateId": id, "env": env}, &a, 200)
		return site{t, &here, cfg, a.Item.ID, a.Item.Slug}
	}
	remove := func(s site) { // the password again: this test takes longer than one confirmation lasts
		s.b.call("POST", "/auth/confirm", m{"password": e2ePassword}, nil, 200)
		slow, c := *s.b, *s.b.c // an app may take its time to end
		c.Timeout, slow.c = 2*time.Minute, &c
		slow.call("DELETE", "/apps/"+s.id+"?data=1", nil, nil, 200)
	}

	for i, x := range list.Items {
		if i%parts != part {
			continue
		}
		t.Run(x.ID, func(t *testing.T) {
			env := templateFields[x.ID]
			if env == nil {
				env = []m{}
			}
			s := create(t, x.ID, "Try "+x.ID, env)
			defer func() {
				if t.Failed() { // what the app itself said is the first thing one wants to know
					t.Log(s.lastLines())
				}
				remove(s)
			}()
			start := time.Now()
			s.waitLiveWithin(1, 12*time.Minute)
			t.Logf("live after %s", time.Since(start).Round(time.Second))
			answers := func() { s.answers(x.Web, cmp.Or(firstPage[x.ID], "/")) }
			if x.ID == "garage" { // it has no page: what counts is a file that stays
				again := false
				answers = func() { s.keepsFiles(again); again = true }
			}
			answers()
			if x.ID == "pursae" { // without the code nobody can make the website theirs
				if code, _ := s.visitAt("/", ""); code != http.StatusForbidden {
					t.Errorf("its first page is open to everybody: %d", code)
				}
			}
			s.b.call("POST", "/apps/"+s.id+"/restart", m{}, nil, 200)
			answers()
		})
	}
}

// answers waits until the app runs and, for a web app, sends its visitors a page and not an error.
func (s site) answers(web bool, path string) {
	s.t.Helper()
	code, body := 0, ""
	eventually(s.t, "the app to answer", 5*time.Minute, func() bool {
		if s.view().Item.State != "running" {
			return false
		}
		if !web {
			return true
		}
		code, body = s.visitAt(path, "")
		return code >= 200 && code < 400
	})
	if web {
		s.t.Logf("a visitor gets %d with %d bytes", code, len(body))
	}
}

// keepsFiles uses a storage with what stands on the app's page, the way another app does.
func (s site) keepsFiles(again bool) {
	s.t.Helper()
	var v struct {
		Connection []struct {
			Label core.Text
			Value string
		}
	}
	s.b.call("GET", "/apps/"+s.id, nil, &v, 200)
	have := map[string]string{}
	for _, c := range v.Connection {
		have[c.Label.EN] = c.Value
	}
	_, port, _ := strings.Cut(s.cfg.HTTPAddr, ":")
	b := s3.Bucket{Endpoint: "http://" + s.slug + ".localhost:" + port, Region: have["Region"], Name: have["Bucket"], AccessKey: have["Access key"], Secret: have["Secret access key"]}
	ctx, before := s.t.Context(), ""
	eventually(s.t, "the storage to take a file", 5*time.Minute, func() bool {
		if f, _, err := b.Get(ctx, "kept.txt"); err == nil {
			out, _ := io.ReadAll(f)
			f.Close()
			before = string(out)
		}
		err := b.Put(ctx, "kept.txt", 5, func(off, n int64) io.Reader { return strings.NewReader("hello"[off : off+n]) })
		if err != nil {
			s.t.Log(err)
		}
		return err == nil
	})
	s.t.Logf("the storage held %q and took a file", before)
	if again != (before == "hello") {
		s.t.Errorf("after a restart: %v, and there was %q", again, before)
	}
	b.Secret = strings.Repeat("0", 64)
	if _, _, err := b.Get(ctx, "kept.txt"); err == nil {
		s.t.Error("a wrong key opens it")
	}
}

// lastLines reads the beginning of the app's live log.
func (s site) lastLines() string {
	c := *s.b.c
	c.Timeout = 3 * time.Second // the log is live and never ends by itself
	res, err := c.Get(s.b.base + "/apps/" + s.id + "/logs?tail=60")
	if err != nil {
		return err.Error()
	}
	defer res.Body.Close()
	out, _ := io.ReadAll(res.Body)
	return string(out)
}

// TestReadyMadeAppsMoveOn starts search engines in the version before ours, puts something in and updates them the way
// the button on their page does. What was in there must still be found: the files of one version of Meilisearch are
// nothing to the next by themselves. Without the setting that changes them, the new version ends, and all must be as before.
func TestReadyMadeAppsMoveOn(t *testing.T) {
	if os.Getenv("GOCKER_TEMPLATE_TEST") != "1" || !strings.HasPrefix(cmp.Or(os.Getenv("GOCKER_TEMPLATE_PART"), "1/"), "1/") {
		t.Skip("set GOCKER_TEMPLATE_TEST=1 to start search engines in the container engine of this machine")
	}
	cfg, b := startGocker(t)
	for _, x := range []struct {
		id, before, key, needs string
		fill                   [][2]string // where to, and what
		find                   string
	}{
		{"meilisearch", "getmeili/meilisearch:v1.58", "MEILI_MASTER_KEY", "MEILI_UPGRADE_DB", [][2]string{{"/indexes/shoes/documents", `[{"id":1,"name":"red sneaker"}]`}}, "/indexes/shoes/search?q=snaeker"},
		{"typesense", "typesense/typesense:29.1", "TYPESENSE_API_KEY", "", [][2]string{
			{"/collections", `{"name":"shoes","fields":[{"name":"name","type":"string"}]}`},
			{"/collections/shoes/documents", `{"id":"1","name":"red sneaker"}`},
		}, "/collections/shoes/documents/search?q=snaeker&query_by=name"},
	} {
		t.Run(x.id, func(t *testing.T) {
			tpl, _ := catalog.Get(x.id)
			env, err := tpl.Render("moves-on", nil)
			if err != nil {
				t.Fatal(err)
			}
			key := env[slices.IndexFunc(env, func(e core.EnvVar) bool { return e.Key == x.key })].Value
			var a appAnswer
			here := *b
			here.t = t
			here.call("POST", "/apps", m{"name": "Moves on " + x.id, "source": "image", "driver": "docker", "image": x.before, "port": tpl.Port, "web": true,
				"healthPath": tpl.HealthPath, "memoryMb": tpl.MemoryMB, "env": env, "volumes": tpl.Volumes}, &a, 200)
			s := site{t, &here, cfg, a.Item.ID, a.Item.Slug}
			defer func() {
				if t.Failed() {
					t.Log(s.lastLines())
				}
			}()
			ask := func(method, path, body string) (int, string) {
				req, _ := http.NewRequest(method, "http://"+cfg.HTTPAddr+path, bytes.NewBufferString(body))
				req.Host = s.slug + ".localhost"
				req.Header.Set("Content-Type", "application/json")
				req.Header.Set("Authorization", "Bearer "+key)
				req.Header.Set("X-TYPESENSE-API-KEY", key)
				res, err := http.DefaultClient.Do(req)
				if err != nil {
					return 0, err.Error()
				}
				defer res.Body.Close()
				out, _ := io.ReadAll(res.Body)
				return res.StatusCode, string(out)
			}
			found := func(when string) {
				t.Helper()
				last := ""
				defer func() {
					if t.Failed() {
						t.Log(when, last)
					}
				}()
				eventually(t, when, 3*time.Minute, func() bool {
					var code int
					code, last = ask("GET", x.find, "")
					return code == 200 && json.Valid([]byte(last)) && strings.Contains(last, "red sneaker")
				})
			}
			s.waitLiveWithin(1, 6*time.Minute)
			for _, f := range x.fill {
				if code, out := ask("POST", f[0], f[1]); code < 200 || code > 299 {
					t.Fatalf("%s: %d %s", f[0], code, out)
				}
			}
			found("a search in the version before")
			db, err := sql.Open("sqlite", cfg.Path(config.DatabaseFile))
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			if _, err := db.Exec(`UPDATE apps SET template_id=? WHERE id=?`, x.id, s.id); err != nil { // as if it had come from an older Gocker
				t.Fatal(err)
			}
			update := func() { s.b.call("POST", "/apps/"+s.id+"/deploy", m{"renew": true}, nil, 200) }
			number := 2
			if x.needs != "" {
				without := slices.DeleteFunc(slices.Clone(env), func(e core.EnvVar) bool { return e.Key == x.needs })
				s.b.call("PUT", "/apps/"+s.id+"/env", m{"items": without}, nil, 200)
				update()
				var now struct{ Item struct{ Image string } }
				eventually(t, "the version from before to come back", 6*time.Minute, func() bool {
					var notes int
					_ = db.QueryRow(`SELECT COUNT(*) FROM settings WHERE key='renewal:' || ?`, s.id).Scan(&notes)
					s.b.call("GET", "/apps/"+s.id, nil, &now, 200)
					return notes == 0 && now.Item.Image == x.before && s.view().Item.State == "running"
				})
				if v := s.view().Item.Current; v == nil || v.Number != 1 {
					t.Fatalf("live is %+v", v)
				}
				found("the same search after the update was taken back")
				s.b.call("PUT", "/apps/"+s.id+"/env", m{"items": env}, nil, 200)
				number++
			}
			update()
			s.waitLiveWithin(number, 6*time.Minute)
			found("the same search in ours")
			if code, _ := func() (int, string) { key = "wrong"; return ask("GET", x.find, "") }(); code != 401 && code != 403 {
				t.Errorf("a wrong key gets %d", code)
			}
		})
	}
}
