package rent

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/boracomet/gocker/internal/core"
)

// namesTrial is what every company that keeps names has to be able to do, against a copy of its API that its test
// brings along. The copy answers as the public documentation of the company says. It begins with the domains
// example.com and example.org and, in example.com, with these records of somebody else:
//
//	example.com       MX    10 mail.example.com
//	example.com       TXT   v=spf1 mx -all
//	www.example.com   A     203.0.113.9
type namesTrial struct {
	kind  *kind
	good  key
	wrong key
	serve func(t *testing.T) namesReplica
}

// namesReplica is a copy of an API.
type namesReplica interface {
	http.Handler
	// lines returns everything that stands in a domain, as "name TYPE value": full names in small letters without a
	// point at the end, texts without quotation marks, in any order.
	lines(zone string) []string
}

var before = []string{"example.com MX 10 mail.example.com", "example.com TXT v=spf1 mx -all", "www.example.com A 203.0.113.9"}

func (x namesTrial) open(t *testing.T, k key, front func(http.Handler) http.Handler) (book, namesReplica) {
	t.Helper()
	r := x.serve(t)
	var h http.Handler = r
	if front != nil {
		h = front(r)
	}
	s := httptest.NewServer(h)
	t.Cleanup(s.Close)
	b, err := x.kind.names(k, s.URL, client())
	if err != nil {
		t.Fatal(err)
	}
	return b, r
}

func (x namesTrial) run(t *testing.T) {
	stands := func(t *testing.T, r namesReplica, more ...string) {
		t.Helper()
		got, want := r.lines("example.com"), append(slices.Clone(before), more...)
		slices.Sort(got)
		slices.Sort(want)
		if !slices.Equal(got, want) {
			t.Errorf("there stands\n  %s\nwant\n  %s", strings.Join(got, "\n  "), strings.Join(want, "\n  "))
		}
	}
	t.Run("WrongKey", func(t *testing.T) {
		b, r := x.open(t, x.wrong, nil)
		err := b.try(t.Context())
		var told *core.Error
		if !errors.As(err, &told) || told.Code != "bad_key" {
			t.Errorf("want bad_key, got %v", err)
		}
		for _, f := range x.kind.Fields {
			if f.Secret && err != nil && strings.Contains(err.Error(), x.wrong[f.ID]) {
				t.Errorf("the error holds the key: %v", err)
			}
		}
		stands(t, r)
	})
	t.Run("Zones", func(t *testing.T) {
		b, r := x.open(t, x.good, nil)
		if err := b.try(t.Context()); err != nil {
			t.Fatal(err)
		}
		all, err := b.zones(t.Context())
		if err != nil || !slices.Contains(all, "example.com") || !slices.Contains(all, "example.org") {
			t.Errorf("%v %v", all, err)
		}
		stands(t, r)
	})
	t.Run("Records", func(t *testing.T) {
		b, r := x.open(t, x.good, nil)
		ctx, zone := t.Context(), "example.com"
		must := func(err error) {
			t.Helper()
			if err != nil {
				t.Fatal(err)
			}
		}
		read := func(name string, want ...record) {
			t.Helper()
			got, err := b.records(ctx, zone, name)
			must(err)
			ok := len(got) == len(want)
			for _, w := range want {
				ok = ok && slices.ContainsFunc(got, w.same)
			}
			if !ok {
				t.Errorf("%s: %+v, want %+v", name, got, want)
			}
		}
		read("shop.example.com")
		read("www.example.com", record{Type: "A", Name: "www.example.com", Value: "203.0.113.9"})
		read("example.com", record{Type: "TXT", Name: "example.com", Value: "v=spf1 mx -all"})

		one := record{Type: "A", Name: "shop.example.com", Value: "198.51.100.7", TTL: 300}
		two := record{Type: "AAAA", Name: "shop.example.com", Value: "2001:db8::7", TTL: 300}
		must(b.add(ctx, zone, one))
		must(b.add(ctx, zone, two))
		read("shop.example.com", one, two)
		star := record{Type: "A", Name: "*.example.com", Value: "198.51.100.7", TTL: 300}
		apex := record{Type: "A", Name: "example.com", Value: "198.51.100.7", TTL: 300}
		alias := record{Type: "CNAME", Name: "blog.example.com", Value: "shop.example.com", TTL: 300}
		must(b.add(ctx, zone, star))
		must(b.add(ctx, zone, apex))
		must(b.add(ctx, zone, alias))
		read("*.example.com", star)
		read("blog.example.com", alias)
		stands(t, r, "shop.example.com A 198.51.100.7", "shop.example.com AAAA 2001:db8::7", "*.example.com A 198.51.100.7", "example.com A 198.51.100.7", "blog.example.com CNAME shop.example.com")

		// A certificate for example.com and one for *.example.com are proven at the same time, under one name.
		p := record{Type: "TXT", Name: "_acme-challenge.example.com", Value: "Kx3-9_aZ", TTL: 60}
		q := record{Type: "TXT", Name: "_acme-challenge.example.com", Value: "b7Q_-Lm2", TTL: 60}
		must(b.add(ctx, zone, p))
		must(b.add(ctx, zone, q))
		read(p.Name, p, q)
		must(b.drop(ctx, zone, p))
		read(p.Name, q)
		must(b.drop(ctx, zone, p)) // it is gone already
		must(b.drop(ctx, zone, q))
		read(p.Name)

		// What we read can be given back for deleting, and nothing else goes with it.
		got, err := b.records(ctx, zone, "shop.example.com")
		must(err)
		for _, x := range got {
			must(b.drop(ctx, zone, x))
		}
		for _, x := range []record{star, apex, alias} {
			must(b.drop(ctx, zone, x))
		}
		stands(t, r)
	})
	t.Run("Away", func(t *testing.T) {
		b, _ := x.open(t, x.good, func(http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { http.Error(w, "<html>maintenance</html>", 503) })
		})
		rec := record{Type: "A", Name: "shop.example.com", Value: "198.51.100.7", TTL: 300}
		for what, ask := range map[string]func(context.Context) error{
			"try":   b.try,
			"zones": func(ctx context.Context) error { _, err := b.zones(ctx); return err },
			"records": func(ctx context.Context) error {
				_, err := b.records(ctx, "example.com", "shop.example.com")
				return err
			},
			"add":  func(ctx context.Context) error { return b.add(ctx, "example.com", rec) },
			"drop": func(ctx context.Context) error { return b.drop(ctx, "example.com", rec) },
		} {
			var told *core.Error
			if err := ask(t.Context()); !errors.As(err, &told) || told.Code != "company_away" {
				t.Errorf("%s while the company is away: %v", what, err)
			}
		}
	})
}

func TestNamesInADomain(t *testing.T) {
	for _, x := range [][3]string{{"shop.example.com", "shop", ""}, {"example.com", "@", ""}, {"a.b.example.com", "a.b", ""}, {"*.example.com", "*", ""}} {
		if got := under("example.com", x[0], "@"); got != x[1] {
			t.Errorf("%s: %s", x[0], got)
		}
		if got := full("example.com", x[1]); got != x[0] {
			t.Errorf("%s: %s", x[1], got)
		}
	}
	for _, x := range []string{"", "@", "example.com", "example.com.", "Example.com"} {
		if got := full("example.com", x); got != "example.com" {
			t.Errorf("%q: %s", x, got)
		}
	}
	for in, want := range map[string]string{`"v=spf1 -all"`: "v=spf1 -all", `"one" "two"`: "onetwo", "plain": "plain", `"say \"hi\""`: `say "hi"`, `"`: `"`} {
		if got := unquoted(in); got != want {
			t.Errorf("%s: %s", in, got)
		}
	}
}
