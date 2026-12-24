package main

import (
	"io"
	"os"
	"strings"
	"testing"
	"time"
)

// TestReadyMadeApps starts every ready-made app for real, the way somebody would who only presses "Publish",
// visits it, and looks whether it also comes back after a restart. It loads several gigabytes of images,
// so it runs only on GitHub's machines (.github/workflows/real.yml).
func TestReadyMadeApps(t *testing.T) {
	if os.Getenv("GOCKER_TEMPLATE_TEST") != "1" {
		t.Skip("set GOCKER_TEMPLATE_TEST=1 to start all ready-made apps in the container engine of this machine")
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
	create := func(t *testing.T, id, name string, env []m) site {
		var a appAnswer
		here := *b
		here.t = t
		here.call("POST", "/apps", m{"name": name, "source": "template", "templateId": id, "env": env}, &a, 200)
		return site{t, &here, cfg, a.Item.ID, a.Item.Slug}
	}
	remove := func(s site) { // the password again: this test takes longer than one confirmation lasts
		s.b.call("POST", "/auth/confirm", m{"password": e2ePassword}, nil, 200)
		s.b.call("DELETE", "/apps/"+s.id+"?data=1", nil, nil, 200)
	}

	db := create(t, "postgresql", "Shared database", []m{})
	defer remove(db)
	db.waitLiveWithin(1, 5*time.Minute)
	var info struct{ Connection []struct{ Value string } }
	b.call("GET", "/apps/"+db.id, nil, &info, 200)
	address := ""
	for _, c := range info.Connection {
		if strings.HasPrefix(c.Value, "postgresql://") {
			address = c.Value
		}
	}
	if address == "" {
		t.Fatalf("the database does not tell its address: %+v", info)
	}

	const password = "only-for-this-test-1"
	shop := create(t, "mariadb", "Shop database", []m{{"key": "password", "value": password, "secret": true}})
	defer remove(shop)
	shop.waitLiveWithin(1, 5*time.Minute)
	news := create(t, "mysql", "News database", []m{{"key": "password", "value": password, "secret": true}})
	defer remove(news)
	news.waitLiveWithin(1, 5*time.Minute)
	// What a person has to fill in, because Gocker cannot know it.
	fields := map[string][]m{
		"umami":     {{"key": "databaseUrl", "value": address, "secret": true}},
		"wordpress": {{"key": "host", "value": shop.slug}, {"key": "password", "value": password, "secret": true}},
		"adminer":   {{"key": "server", "value": shop.slug}},
		"ghost":     {{"key": "address", "value": "http://news.example.com"}, {"key": "host", "value": news.slug}, {"key": "password", "value": password, "secret": true}},
		"directus":  {{"key": "email", "value": "owner@example.com"}},
		"static":    {{"key": "title", "value": "Opening soon"}, {"key": "text", "value": "Come back on Monday."}},
	}

	for _, x := range list.Items {
		t.Run(x.ID, func(t *testing.T) {
			env := fields[x.ID]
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
			s.answers(x.Web)
			s.b.call("POST", "/apps/"+s.id+"/restart", m{}, nil, 200)
			s.answers(x.Web)
		})
	}
}

// answers waits until the app runs and, for a web app, sends its visitors a page and not an error.
func (s site) answers(web bool) {
	s.t.Helper()
	code, body := 0, ""
	eventually(s.t, "the app to answer", 5*time.Minute, func() bool {
		if s.view().Item.State != "running" {
			return false
		}
		if !web {
			return true
		}
		code, body = s.visit()
		return code >= 200 && code < 400
	})
	if web {
		s.t.Logf("a visitor gets %d with %d bytes", code, len(body))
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
