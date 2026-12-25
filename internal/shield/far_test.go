package shield

import (
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/proxy"
)

func watched(addr, app, method, uri string, status int) core.Watched {
	return core.Watched{AppID: app, Addr: netip.MustParseAddr(addr), Method: method, URI: uri, Status: status}
}

// What is seen on another server counts by the same rules as here.
func TestWatched(t *testing.T) {
	for _, x := range []struct {
		name   string
		calls  int
		reason string
		make   func(i int) core.Watched
	}{
		{"holes", 8, "probe", func(i int) core.Watched { return watched("203.0.113.1", "app_1", "GET", "/.env", 404) }},
		{"holes at a name nobody has", 8, "probe", func(i int) core.Watched { return watched("203.0.113.1", "", "GET", "/phpmyadmin/", 404) }},
		{"a flood", 3001, "flood", func(i int) core.Watched { return watched("203.0.113.1", "app_1", "GET", "/", 200) }},
		{"passwords of the app", 30, "login", func(i int) core.Watched { return watched("203.0.113.1", "app_1", "POST", "/login", 401) }},
		{"the password at the door", 30, "login", func(i int) core.Watched {
			w := watched("203.0.113.1", "app_1", "GET", "/", 401)
			w.Door, w.Wrong = true, true
			return w
		}},
		{"addresses that do not exist", 200, "misses", func(i int) core.Watched { return watched("203.0.113.1", "app_1", "GET", fmt.Sprint("/", i), 404) }},
	} {
		s, _, _ := service(t)
		for i := range x.calls - 1 {
			s.Watched(x.make(i))
		}
		if len(s.bans) != 0 {
			t.Errorf("%s: too early", x.name)
		}
		s.Watched(x.make(0))
		b := s.bans[netip.MustParsePrefix("203.0.113.1/32")]
		if b == nil || b.Reason != x.reason {
			t.Errorf("%s: %+v", x.name, b)
		}
	}
	s, c, _ := service(t)
	for i := range 5000 {
		s.Watched(watched("172.18.0.1", "app_1", "GET", "/.env", 404)) // the gate of a container network, everybody may be behind it
		s.Watched(watched("104.16.0.1", "app_1", "GET", "/.env", 404)) // Cloudflare
		s.Watched(watched("203.0.113.5", "app_1", "GET", "%zz/.env"+strings.Repeat("x", i%3), 200))
		if i%100 == 0 {
			c.add(window)
		}
	}
	if len(s.bans) != 0 {
		t.Errorf("%+v", s.bans)
	}
	if began, _ := s.tick(c.t); len(began) != 0 || s.crowds["app_1"].n != 0 {
		t.Error("a rush elsewhere is none here: nobody checks browsers there")
	}
	s.set.Auto = false
	for range 10 {
		s.Watched(watched("203.0.113.6", "app_1", "GET", "/.env", 404))
	}
	if len(s.bans) != 0 || s.known[netip.MustParseAddr("203.0.113.6")] != nil {
		t.Error("nobody is watched when that is off")
	}
}

func TestShelter(t *testing.T) {
	s, c, _ := service(t)
	g, err := readGeo(strings.NewReader("1.0.0.0\t1.0.1.255\tTR\n1.0.2.0\t1.0.3.255\tCN\n2.0.0.0\t2.0.0.255\tTR\n"), strings.NewReader("2001:db8::\t2001:db8:ffff:ffff:ffff:ffff:ffff:ffff\tCN\n"))
	if err != nil {
		t.Fatal(err)
	}
	set := usual()
	set.Countries = Countries{Mode: countriesBlock, List: []string{"CN", "TR"}}
	set.Apps = map[string]AppRule{"app_2": {Countries: &Countries{Mode: countriesOnly, List: []string{"TR"}}, Check: checkAuto}, "app_3": {Countries: &Countries{Mode: countriesOff, List: []string{}}, Check: checkAuto}}
	if err := set.check(); err != nil {
		t.Fatal(err)
	}
	s.set = set
	apps := []string{"app_1", "app_2", "app_3", "app_4"}
	if x := s.Shelter(apps); len(x.Lands) != 0 || !x.Watch {
		t.Errorf("the list is not here yet: %+v", x)
	}
	s.geo = g
	x := s.Shelter(apps)
	if len(x.Lands) != 2 || !slices.Equal(x.Lands[0].Apps, []string{"app_1", "app_4"}) || x.Lands[0].Only || !x.Lands[1].Only {
		t.Fatalf("%+v", x)
	}
	if got := fmt.Sprint(x.Lands[0].Nets); got != "[1.0.0.0/22 2.0.0.0/24 2001:db8::/32]" {
		t.Errorf("neighbours become one, whatever country they are: %s", got)
	}
	if got := fmt.Sprint(x.Lands[1].Nets); got != "[1.0.0.0/23 2.0.0.0/24]" {
		t.Error(got)
	}

	now := c.t
	put := func(net, reason string, since, until time.Time) {
		p := netip.MustParsePrefix(net)
		b := &ban{net: p, Reason: reason, Since: since.UnixMilli()}
		if !until.IsZero() {
			b.Until = until.UnixMilli()
		}
		if single(p) {
			s.bans[p] = b
		} else {
			s.wide = append(s.wide, b)
		}
	}
	put("203.0.113.1/32", "probe", now.Add(-time.Hour), now.Add(time.Hour))
	put("203.0.113.2/32", "probe", now, now.Add(time.Hour))
	put("203.0.113.3/32", "hand", now.Add(-24*time.Hour), time.Time{})
	put("203.0.113.4/32", "probe", now.Add(-time.Hour), now)
	put("192.168.1.7/32", "hand", now, time.Time{})
	put("198.51.100.0/24", "hand", now, time.Time{})
	put("198.51.100.128/25", "hand", now, time.Time{}) // lies in the one above
	put("10.0.0.0/8", "hand", now, time.Time{})
	s.owners = map[netip.Addr]bool{netip.MustParseAddr("2001:db8::7"): true, netip.MustParseAddr("127.0.0.1"): true}
	out := s.Out()
	var got []string
	for _, b := range out.Banned {
		got = append(got, b.Home.Addr().String())
	}
	if fmt.Sprint(got) != "[203.0.113.3 203.0.113.2 203.0.113.1]" || !out.Banned[0].Until.IsZero() || !out.Banned[1].Until.Equal(now.Add(time.Hour)) {
		t.Errorf("%v %+v", got, out)
	}
	if fmt.Sprint(out.Known) != "[2001:db8::/64]" {
		t.Errorf("%v", out.Known)
	}
	if nets := s.Shelter(nil).Nets; fmt.Sprint(nets) != "[198.51.100.0/24]" {
		t.Errorf("a network at home is another one there: %v", nets)
	}
}

// After a restart a closed country is closed from the first moment, here and in what other servers are told.
func TestCountriesAfterRestart(t *testing.T) {
	s, _, _ := service(t)
	if _, err := s.change(t.Context(), func(n *Settings) error {
		n.Countries = Countries{Mode: countriesBlock, List: []string{"TR"}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	var v4, v6 strings.Builder
	for i := range 2 * fewRanges {
		code := "TR"
		if i%2 == 1 {
			code = string([]byte{'A' + byte(i/2%200/26), 'A' + byte(i/2%200%26)})
		}
		fmt.Fprintf(&v4, "%d.%d.%d.0\t%d.%d.%d.255\t%s\n", 1+i>>16, i>>8&255, i&255, 1+i>>16, i>>8&255, i&255, code)
		fmt.Fprintf(&v6, "2001:%x::\t2001:%x:ffff:ffff:ffff:ffff:ffff:ffff\t%s\n", i, i, code)
	}
	for i, all := range []string{v4.String(), v6.String()} {
		if err := os.WriteFile(filepath.Join(s.o.Dir, geoFiles[i]), []byte(all), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	again, err := New(s.o)
	if err != nil {
		t.Fatal(err)
	}
	if got := again.Shelter([]string{"app_1"}); len(got.Lands) != 1 || len(got.Lands[0].Nets) == 0 {
		t.Errorf("%d rules", len(got.Lands))
	}
	if again.Admit(from("1.0.2.1", "app_1", "GET", "/")) != proxy.Abroad {
		t.Error("the country is open")
	}
}

// Every change reaches the others, and nobody holds the lock then.
func TestSpread(t *testing.T) {
	s, c, _ := service(t)
	var told []bool
	s.Spread = func(rules bool) { s.Out(); s.Shelter([]string{"app_1"}); told = append(told, rules) }
	want := func(what string, all ...bool) {
		t.Helper()
		if !slices.Equal(told, all) {
			t.Errorf("%s: %v, want %v", what, told, all)
		}
		told = nil
	}
	for range 8 {
		s.Watched(watched("203.0.113.1", "app_1", "GET", "/.env", 404))
	}
	s.saveBans(t.Context())
	want("a ban", false)
	s.saveBans(t.Context())
	want("nothing new")
	if _, err := s.change(t.Context(), func(n *Settings) error { n.Strength = "strict"; return nil }); err != nil {
		t.Fatal(err)
	}
	want("settings", true)
	s.wide = []*ban{{net: netip.MustParsePrefix("198.51.100.0/24"), Until: c.t.Add(time.Minute).UnixMilli()}}
	s.save(t.Context())
	want("nothing over yet")
	c.add(time.Hour)
	s.save(t.Context())
	want("a network whose ban is over", true)
}
