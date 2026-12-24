package rent

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/boracomet/gocker/internal/core"
)

func init() { pause = time.Millisecond }

// trial is what every company has to be able to do, against a copy of its API that its test brings along. The copy
// answers as the public documentation of the company says, word for word where the documentation shows an answer.
type trial struct {
	kind  *kind
	good  key // the copy accepts it
	wrong key // the copy refuses it, as the documentation says
	serve func(t *testing.T) replica
}

// replica is a copy of an API.
type replica interface {
	http.Handler
	// orders tells whether a request is the one that makes the company create the server.
	orders(r *http.Request) bool
	// got checks that the server the company made has everything from the wish.
	got(t *testing.T, w wish)
	// costs names everything in the account that costs money, such as "server 12" or "disk 9".
	costs() []string
}

var ordered = wish{
	Mark: "gocker-k3v9x2m7q4", Name: "shop-1",
	Key:    "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIJx1v8b0m3o0m8wq0Q7m5m1fJ8o0H0oR1o6m5m1fJ8o0 gocker",
	Script: "#!/bin/sh\nset -e\necho \"hello 'you' & <me> $HOME\" > /root/hello\n",
}

func (x trial) open(t *testing.T, k key, front func(http.Handler) http.Handler) (company, replica) {
	t.Helper()
	r := x.serve(t)
	var h http.Handler = r
	if front != nil {
		h = front(r)
	}
	s := httptest.NewServer(h)
	t.Cleanup(s.Close)
	c, err := x.kind.open(k, s.URL, client())
	if err != nil {
		t.Fatal(err)
	}
	return c, r
}

func (x trial) run(t *testing.T) {
	t.Run("Kind", func(t *testing.T) {
		k := x.kind
		if k.ID == "" || k.Name == "" || !strings.HasPrefix(k.Base, "https://") || strings.HasSuffix(k.Base, "/") || !strings.HasPrefix(k.Make, "https://") || len(k.Fields) == 0 || len(k.Steps) == 0 {
			t.Errorf("something is missing: %+v", k)
		}
		for _, f := range k.Fields {
			if f.ID == "" || f.Label.IsZero() || x.good[f.ID] == "" {
				t.Errorf("field %+v", f)
			}
		}
	})
	t.Run("WrongKey", func(t *testing.T) {
		c, r := x.open(t, x.wrong, nil)
		err := c.check(t.Context())
		var told *core.Error
		if !errors.As(err, &told) || told.Code != "bad_key" {
			t.Errorf("want bad_key, got %v", err)
		}
		for _, f := range x.kind.Fields {
			if f.Secret && err != nil && strings.Contains(err.Error(), x.wrong[f.ID]) {
				t.Errorf("the error holds the key: %v", err)
			}
		}
		if len(r.costs()) > 0 {
			t.Error("a wrong key bought something")
		}
	})
	t.Run("Life", func(t *testing.T) {
		c, r := x.open(t, x.good, nil)
		ctx := t.Context()
		if err := c.check(ctx); err != nil {
			t.Fatal(err)
		}
		if had := r.costs(); len(had) > 0 {
			t.Fatalf("check bought %v", had)
		}
		w := x.wish(t, c)
		m, err := c.create(ctx, w)
		if err != nil || m.ID == "" {
			t.Fatalf("%+v %v", m, err)
		}
		r.got(t, w)
		all, err := c.find(ctx, w.Mark)
		if err != nil || len(all) != 1 || all[0].ID != m.ID {
			t.Fatalf("find: %+v %v, want %s", all, err, m.ID)
		}
		if all, err := c.find(ctx, "gocker-another"); err != nil || len(all) != 0 {
			t.Fatalf("find of another mark: %+v %v", all, err)
		}
		for n := 0; !m.Running || m.Address == ""; n++ {
			if n > 50 {
				t.Fatalf("it never runs: %+v", m)
			}
			id := m.ID
			if m, err = c.look(ctx, id); err != nil || m.ID != id {
				t.Fatalf("look: %+v %v", m, err)
			}
		}
		if err := c.remove(ctx, m.ID); err != nil {
			t.Fatal(err)
		}
		if left := r.costs(); len(left) > 0 {
			t.Errorf("still costs money: %v", left)
		}
		if _, err := c.look(ctx, m.ID); !errors.Is(err, errGone) {
			t.Errorf("look after the end: %v", err)
		}
		if all, err := c.find(ctx, w.Mark); err != nil || len(all) != 0 {
			t.Errorf("find after the end: %+v %v", all, err)
		}
		if err := c.remove(ctx, m.ID); err != nil {
			t.Errorf("removing it twice: %v", err)
		}
	})
	t.Run("LostAnswer", func(t *testing.T) {
		// The company creates the server, and its answer never arrives.
		c, r := x.open(t, x.good, func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
				if !next.(replica).orders(q) {
					next.ServeHTTP(w, q)
					return
				}
				next.ServeHTTP(httptest.NewRecorder(), q)
				panic(http.ErrAbortHandler)
			})
		})
		w := x.wish(t, c)
		if m, err := c.create(t.Context(), w); err == nil {
			t.Fatalf("create does not say that the answer was lost: %+v", m)
		}
		all, err := c.find(t.Context(), w.Mark)
		if err != nil || len(all) != 1 {
			t.Fatalf("the server is forgotten: %+v %v", all, err)
		}
		if err := c.remove(t.Context(), all[0].ID); err != nil {
			t.Fatal(err)
		}
		if left := r.costs(); len(left) > 0 {
			t.Errorf("still costs money: %v", left)
		}
	})
	t.Run("Away", func(t *testing.T) {
		c, _ := x.open(t, x.good, func(http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { http.Error(w, "<html>maintenance</html>", 503) })
		})
		for what, err := range map[string]error{
			"check":  c.check(t.Context()),
			"offers": func() error { _, err := c.offers(t.Context()); return err }(),
			"find":   func() error { _, err := c.find(t.Context(), "gocker-x"); return err }(),
			"remove": c.remove(t.Context(), x.someID(t)),
		} {
			var told *core.Error
			if !errors.As(err, &told) || told.Code != "company_away" {
				t.Errorf("%s while the company is away: %v", what, err)
			}
		}
	})
}

// wish orders the cheapest size with the newest Ubuntu, after a look at what the company offers.
func (x trial) wish(t *testing.T, c company) wish {
	t.Helper()
	o, err := c.offers(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	o.tidy()
	if len(o.Currency) != 3 || len(o.Places) == 0 || len(o.Sizes) == 0 || len(o.Systems) == 0 {
		raw, _ := json.MarshalIndent(o, "", "  ")
		t.Fatalf("offers: %s", raw)
	}
	places := map[string]bool{}
	for _, p := range o.Places {
		if places[p.ID] || p.ID == "" || p.Name == "" || len(p.Country) != 2 && p.Country != "" {
			t.Errorf("place %+v", p)
		}
		places[p.ID] = true
	}
	for _, s := range o.Sizes {
		if s.ID == "" || s.Name == "" || s.Cores < 1 || s.Arch != "amd64" && s.Arch != "arm64" {
			t.Errorf("size %+v", s)
		}
		for at, p := range s.Prices {
			month, err := strconv.ParseFloat(p.Month, 64)
			if err != nil || month < 0 || !places[at] {
				t.Errorf("size %s at %s: %+v %v", s.ID, at, p, err)
			}
			if p.Hour == "" {
				continue
			}
			if hour, err := strconv.ParseFloat(p.Hour, 64); err != nil || hour < 0 || hour > month {
				t.Errorf("size %s at %s: %+v %v", s.ID, at, p, err)
			}
		}
	}
	for _, s := range o.Systems {
		if systemName(s.ID) != s.Name {
			t.Errorf("system %+v", s)
		}
	}
	w := ordered
	w.Size, w.System = o.Sizes[0].ID, o.Systems[0].ID
	for _, p := range o.Places {
		if _, ok := o.Sizes[0].Prices[p.ID]; ok {
			w.Place = p.ID
			break
		}
	}
	return w
}

// someID is the ID of a server as this company writes it.
func (x trial) someID(t *testing.T) string {
	t.Helper()
	c, _ := x.open(t, x.good, nil)
	m, err := c.create(t.Context(), x.wish(t, c))
	if err != nil {
		t.Fatal(err)
	}
	return m.ID
}

func TestSystemID(t *testing.T) {
	for _, x := range [][3]string{
		{"Ubuntu", "24.04", "ubuntu-24.04"}, {"ubuntu", "26.04", "ubuntu-26.04"}, {"ubuntu", "24.04.3", "ubuntu-24.04"}, {"Debian", "13", "debian-13"}, {"debian", "12.9", "debian-12"},
		{"ubuntu", "25.10", ""}, {"ubuntu", "25.04", ""}, {"ubuntu", "20.04", ""}, {"debian", "11", ""}, {"fedora", "42", ""}, {"debian", "", ""}, {"ubuntu", "24", ""},
	} {
		if got := systemID(x[0], x[1]); got != x[2] {
			t.Errorf("%s %s: %q, want %q", x[0], x[1], got, x[2])
		}
	}
	if systemName("ubuntu-24.04") != "Ubuntu 24.04" || systemName("debian-13") != "Debian 13" {
		t.Error("names")
	}
}

func TestUntil(t *testing.T) {
	n := 0
	if err := until(t.Context(), func() (bool, error) { n++; return n == 3, nil }); err != nil || n != 3 {
		t.Errorf("%d %v", n, err)
	}
	wrong := errors.New("no")
	if err := until(t.Context(), func() (bool, error) { return false, wrong }); !errors.Is(err, wrong) {
		t.Error(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := until(ctx, func() (bool, error) { return false, nil }); !errors.Is(err, context.Canceled) {
		t.Error(err)
	}
}
