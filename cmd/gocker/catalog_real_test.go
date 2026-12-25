package main

import (
	"fmt"
	"io"
	"os"
	"testing"
	"time"

	"github.com/boracomet/gocker/internal/catalog"
)

// templateFields is what a person has to fill in, because Gocker cannot know it.
var templateFields = map[string][]m{
	"ghost":      {{"key": "address", "value": "http://news.example.com"}},
	"wikijs":     {{"key": "email", "value": "owner@example.com"}},
	"directus":   {{"key": "email", "value": "owner@example.com"}},
	"open-webui": {{"key": "email", "value": "owner@example.com"}},
	"adminer":    {{"key": "server", "value": "shop-database"}},
	"static":     {{"key": "title", "value": "Opening soon"}, {"key": "text", "value": "Come back on Monday."}},
}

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
