package shield

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/proxy"
	"github.com/boracomet/gocker/internal/store"
	"github.com/boracomet/gocker/internal/store/storetest"
)

type told struct{ events []core.Event }

func (n *told) Notify(_ context.Context, e core.Event) { n.events = append(n.events, e) }

type clock struct{ t time.Time }

func (c *clock) add(d time.Duration) { c.t = c.t.Add(d) }

func service(t *testing.T) (*Service, *clock, *told) {
	t.Helper()
	st, err := store.Open(storetest.Source(t, filepath.Join(t.TempDir(), "gocker.db")), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	for _, id := range []string{"app_1", "app_2"} {
		if _, err := st.DB.Exec(`INSERT INTO apps (id, slug, name, driver, source, created_by, created_at, updated_at) VALUES (?,?,?,'docker','image','u',1,1)`, id, id, "Shop "+id); err != nil {
			t.Fatal(err)
		}
	}
	n, c := &told{}, &clock{time.Unix(1_800_000_000, 0)}
	s, err := New(Options{Store: st, Audit: st, Notify: n, Dir: t.TempDir(), Machine: Machine{GOOS: "darwin"}})
	if err != nil {
		t.Fatal(err)
	}
	s.now = func() time.Time { return c.t }
	return s, c, n
}

func from(addr, app, method, target string) proxy.Caller {
	a := netip.MustParseAddr(addr)
	home := a
	if a.Is6() {
		home = netip.PrefixFrom(a, 64).Masked().Addr()
	}
	return proxy.Caller{Addr: a, Home: home, AppID: app, Request: httptest.NewRequest(method, target, nil)}
}

// visit is one whole request.
func visit(s *Service, c proxy.Caller, status int) proxy.Stop {
	stop := s.Admit(c)
	if stop == proxy.Pass {
		s.Seen(c, status)
	}
	return stop
}

func TestBans(t *testing.T) {
	for _, x := range []struct {
		name   string
		calls  int // until the ban
		make   func(i int) proxy.Caller
		status int
		reason string
	}{
		{"holes", 8, func(i int) proxy.Caller {
			return from("203.0.113.1", "app_1", "GET", []string{"/.env", "/.git/config", "/phpmyadmin/", "/wp-login.php"}[i%4])
		}, 404, "probe"},
		{"injections", 8, func(int) proxy.Caller { return from("203.0.113.1", "app_1", "GET", "/item?id=1+union+select+1") }, 400, "probe"},
		{"holes under a name nobody has", 8, func(int) proxy.Caller { return from("203.0.113.1", "", "GET", "/.env") }, 404, "probe"},
		{"passwords", 30, func(int) proxy.Caller { return from("203.0.113.1", "app_1", "POST", "/api/login") }, 401, "login"},
		{"addresses", 200, func(i int) proxy.Caller { return from("203.0.113.1", "app_1", "GET", fmt.Sprint("/x", i)) }, 404, "misses"},
	} {
		s, c, _ := service(t)
		n := 0
		for ; n < 1000; n++ {
			if n%20 == 0 {
				c.add(time.Second)
			}
			if visit(s, x.make(n), x.status) == proxy.Banned {
				break
			}
		}
		b := s.bans[netip.MustParsePrefix("203.0.113.1/32")]
		if n != x.calls || b == nil || b.Reason != x.reason {
			t.Errorf("%s: banned after %d calls, %+v", x.name, n, b)
			continue
		}
		if visit(s, from("203.0.113.1", "app_2", "GET", "/"), 200) != proxy.Banned || visit(s, from("203.0.113.2", "app_1", "GET", "/"), 200) != proxy.Pass {
			t.Errorf("%s: the wrong ones are shut out", x.name)
		}
		c.add(firstBan)
		if visit(s, from("203.0.113.1", "app_1", "GET", "/"), 200) != proxy.Pass {
			t.Errorf("%s: the ban does not end", x.name)
		}
	}
}

// People who only look like attackers must get through.
func TestNoBans(t *testing.T) {
	s, c, _ := service(t)
	many := func(name string, n int, call func(i int) proxy.Caller, status int) {
		t.Helper()
		for i := range n {
			if i%5 == 0 {
				c.add(time.Second)
			}
			if stop := visit(s, call(i), status); stop != proxy.Pass {
				t.Errorf("%s: stopped (%d) after %d", name, stop, i)
				return
			}
		}
	}
	many("a reader with a broken picture", 900, func(i int) proxy.Caller { return from("203.0.113.1", "app_1", "GET", fmt.Sprint("/p", i)) }, 200)
	many("a program that signs in and is right", 300, func(int) proxy.Caller { return from("203.0.113.2", "app_1", "POST", "/oauth/token") }, 200)
	many("a WordPress author", 300, func(int) proxy.Caller { return from("203.0.113.3", "app_1", "POST", "/wp-admin/admin-ajax.php") }, 200)
	many("a WordPress site's plug-in that is missing", 100, func(int) proxy.Caller { return from("203.0.113.3", "app_1", "GET", "/wp-json/x") }, 404)
	many("the local network", 1000, func(int) proxy.Caller { return from("192.168.1.9", "app_1", "GET", "/.env") }, 404)
	many("Cloudflare", 1000, func(int) proxy.Caller { return from("104.16.0.1", "app_1", "GET", "/.env") }, 404)
	s.owners[netip.MustParseAddr("203.0.113.9")] = true
	many("somebody who is signed in to the panel", 1000, func(int) proxy.Caller { return from("203.0.113.9", "app_1", "GET", "/.env") }, 404)
	if _, err := s.change(t.Context(), func(n *Settings) error { n.Always = []string{" 198.51.100.7/24"}; return nil }); err != nil {
		t.Fatal(err)
	}
	many("who is always let in", 1000, func(int) proxy.Caller { return from("198.51.100.200", "app_1", "GET", "/.env") }, 404)
	if s.behind == 0 {
		t.Error("nobody notices that Cloudflare stands in front")
	}
	// A wrong password at WordPress is answered with 200.
	n := 0
	for ; n < 100 && visit(s, from("203.0.113.4", "app_1", "POST", "/wp-login.php"), 200) == proxy.Pass; n++ {
	}
	if n != 30 {
		t.Errorf("guessing WordPress passwords ends after %d", n)
	}
	if _, err := s.change(t.Context(), func(n *Settings) error { n.Auto = false; return nil }); err != nil {
		t.Fatal(err)
	}
	many("everybody, when it is switched off", 1000, func(int) proxy.Caller { return from("203.0.113.5", "app_1", "GET", "/.env") }, 404)
}

func TestLongerBans(t *testing.T) {
	s, c, _ := service(t)
	home := netip.MustParseAddr("2001:db8:1:2::")
	for _, want := range []time.Duration{15 * time.Minute, time.Hour, 4 * time.Hour, 16 * time.Hour, 24 * time.Hour, 24 * time.Hour} {
		s.ban(home, "probe", "app_1", c.t)
		b := s.bans[netip.MustParsePrefix("2001:db8:1:2::/64")]
		if got := time.Duration(b.Until-b.Since) * time.Millisecond; got != want {
			t.Errorf("%s instead of %s", got, want)
		}
		c.add(want)
	}
	s.save(t.Context())
	// After a restart the earlier ones still count, and one that goes on does too.
	s.ban(home, "probe", "app_1", c.t)
	s.save(t.Context())
	again, err := New(s.o)
	if err != nil {
		t.Fatal(err)
	}
	again.now = s.now
	again.bans, again.times = map[netip.Prefix]*ban{}, map[netip.Prefix]past{}
	if err := again.loadBans(t.Context()); err != nil {
		t.Fatal(err)
	}
	if visit(again, from("2001:db8:1:2:3:4:5:6", "app_1", "GET", "/"), 200) != proxy.Banned || again.times[homeOf(home)].n != 7 {
		t.Errorf("%v %v", again.bans, again.times)
	}
}

func TestFast(t *testing.T) {
	s, c, _ := service(t)
	c.t = c.t.Truncate(window)
	passed, slowed, n := 0, 0, 0
	for ; n < 10000; n++ {
		stop := visit(s, from("203.0.113.1", "app_1", "GET", "/"), 200)
		if stop == proxy.Banned {
			break
		}
		if stop == proxy.Pass {
			passed++
		} else {
			slowed++
		}
	}
	if passed != 600 || slowed != 2401 {
		t.Errorf("%d passed, %d were too fast, then banned after %d", passed, slowed, n)
	}
	// Somewhat too fast is only slowed down, unless it does not stop.
	turns := 0
	for ; turns < 10; turns++ {
		banned := false
		for range 700 {
			banned = visit(s, from("203.0.113.2", "app_1", "GET", "/"), 200) == proxy.Banned || banned
		}
		if banned {
			break
		}
		c.add(window)
	}
	if turns != 2 {
		t.Errorf("banned in window %d", turns)
	}
}

// rush sends n requests of new addresses within one window and returns how many got through.
func rush(s *Service, app string, first, n int, cookie func(proxy.Caller) string) (passed int) {
	for i := range n {
		c := from(fmt.Sprintf("100.%d.%d.%d", 1+(first+i)/65536, (first+i)/256%256, (first+i)%256), app, "GET", "/")
		stop := visit(s, c, 200)
		if stop == proxy.Prove && cookie != nil {
			c.Request.Header.Set("Cookie", proxy.HumanCookie+"="+cookie(c))
			stop = visit(s, c, 200)
		}
		if stop == proxy.Pass {
			passed++
		}
	}
	return passed
}

// solve does what the script on the page does.
func solve(q string) string {
	text := []byte(q + ".")
	for n, start := int64(0), len(text); ; n++ {
		if text = strconv.AppendInt(text[:start], n, 10); checksum(string(text))&0xffff == 0 {
			return string(text)
		}
	}
}

func windows(s *Service, c *clock, n int, each func(i int)) {
	for i := range n {
		if each != nil {
			each(i)
		}
		c.add(window)
		began, ended := s.tick(c.t)
		s.tell(context.Background(), began, ended)
	}
}

func TestAttack(t *testing.T) {
	s, c, n := service(t)
	regular := from("203.0.113.50", "app_1", "GET", "/")
	windows(s, c, 60, func(i int) {
		rush(s, "app_1", i*100, 100, nil) // an ordinary day
		visit(s, regular, 200)
	})
	if len(n.events) != 0 {
		t.Fatalf("an ordinary day: %v", n.events)
	}
	at := 100000
	flood := func(int) { rush(s, "app_1", at, 3000, nil); at += 3000 }
	windows(s, c, 1, flood)
	if len(n.events) != 0 {
		t.Error("one burst is no attack")
	}
	windows(s, c, 1, flood)
	if len(n.events) != 1 || n.events[0].Kind != core.EventAttack || n.events[0].AppID != "app_1" || !strings.Contains(n.events[0].Title.TR, "Shop app_1") {
		t.Fatalf("%+v", n.events)
	}
	if got := rush(s, "app_1", at, 500, nil); got != 0 {
		t.Errorf("%d programs got through", got)
	}
	if visit(s, regular, 200) != proxy.Pass {
		t.Error("a regular visitor has to prove himself")
	}
	if got := rush(s, "app_2", at, 50, nil); got != 50 {
		t.Errorf("another app is closed too: %d", got)
	}
	// A browser solves the riddle once and then gets through; its answer is worth nothing to others.
	b := from("203.0.113.60", "app_1", "GET", "/")
	if s.Admit(b) != proxy.Prove {
		t.Fatal("no riddle")
	}
	answer := solve(s.Riddle(b))
	b.Request.Header.Set("Cookie", proxy.HumanCookie+"="+answer)
	if visit(s, b, 200) != proxy.Pass {
		t.Error("the right answer does not count")
	}
	thief := from("203.0.113.61", "app_1", "GET", "/")
	thief.Request.Header.Set("Cookie", proxy.HumanCookie+"="+answer)
	lazy := from("203.0.113.62", "app_1", "GET", "/")
	lazy.Request.Header.Set("Cookie", proxy.HumanCookie+"="+s.Riddle(lazy)+".1")
	if s.Admit(thief) != proxy.Prove || checksum(s.Riddle(lazy)+".1")&0xffff != 0 && s.Admit(lazy) != proxy.Prove {
		t.Error("a wrong answer counts")
	}
	windows(s, c, 5, flood)
	windows(s, c, quietFor-1, func(int) { rush(s, "app_1", at, 100, nil); at += 100 })
	if len(n.events) != 1 {
		t.Error("over too early")
	}
	windows(s, c, 2, nil)
	if len(n.events) != 2 || !strings.Contains(n.events[1].Title.EN, "is over") || n.events[1].Severity != core.SeverityInfo {
		t.Fatalf("%+v", n.events)
	}
	if got := rush(s, "app_1", at, 100, nil); got != 100 {
		t.Errorf("still closed: %d", got)
	}
	list, err := s.attacks(t.Context(), nil)
	if err != nil || len(list) != 1 || list[0].Verdict != "attack" || list[0].Peak < 18000 || list[0].Passed != 1 || list[0].EndedAt == 0 {
		t.Errorf("%+v %v", list, err)
	}
}

// Many people at once are not an attack: when their browsers show it, the check ends.
func TestManyVisitors(t *testing.T) {
	s, c, n := service(t)
	windows(s, c, 60, func(i int) { rush(s, "app_1", i*100, 100, nil) })
	at := 100000
	people := func(int) {
		rush(s, "app_1", at, 2000, func(c proxy.Caller) string { return "" })
		at += 2000
	}
	windows(s, c, 2, people)
	if len(n.events) != 1 {
		t.Fatalf("%+v", n.events)
	}
	known := map[string]string{}
	windows(s, c, judgeFrom+1, func(int) {
		rush(s, "app_1", at, 60, func(c proxy.Caller) string {
			q := s.Riddle(c)
			if known[q] == "" {
				known[q] = solve(q)
			}
			return known[q]
		})
		at += 60
	})
	if len(n.events) != 2 || !strings.Contains(n.events[1].Title.EN, "many visitors") {
		t.Fatalf("%+v", n.events)
	}
	windows(s, c, 5, people)
	if len(n.events) != 2 {
		t.Error("the same number of visitors is an attack again")
	}
}

func TestRules(t *testing.T) {
	s, _, _ := service(t)
	s.useGeo(tinyGeo(t))
	set := func(n Settings) {
		t.Helper()
		if _, err := s.change(t.Context(), func(x *Settings) error { n.Auto, n.Strength = true, "normal"; *x = n; return nil }); err != nil {
			t.Fatal(err)
		}
	}
	ask := func(addr, app string) proxy.Stop { return s.Admit(from(addr, app, "GET", "/")) }
	set(Settings{Countries: Countries{Mode: countriesBlock, List: []string{"CN"}}, Apps: map[string]AppRule{"app_2": {Countries: &Countries{Mode: countriesOnly, List: []string{"TR"}}}}})
	for _, x := range []struct {
		addr, app string
		want      proxy.Stop
	}{
		{"2.0.0.1", "app_1", proxy.Abroad}, {"1.0.0.1", "app_1", proxy.Pass}, {"9.9.9.9", "app_1", proxy.Pass}, {"2001:db8:2::1", "app_1", proxy.Abroad},
		{"2.0.0.1", "app_2", proxy.Abroad}, {"1.0.0.1", "app_2", proxy.Pass}, {"9.9.9.9", "app_2", proxy.Abroad}, {"10.0.0.1", "app_2", proxy.Pass},
	} {
		if got := ask(x.addr, x.app); got != x.want {
			t.Errorf("%s at %s: %d, want %d", x.addr, x.app, got, x.want)
		}
	}
	s.geo = nil // the list is not here yet: nobody is shut out by mistake
	if ask("9.9.9.9", "app_2") != proxy.Pass {
		t.Error("everybody is shut out while the list is missing")
	}
	set(Settings{Apps: map[string]AppRule{"app_1": {Check: checkAlways}, "app_2": {Check: checkNever}}})
	if ask("1.0.0.9", "app_1") != proxy.Prove || ask("1.0.0.9", "app_2") != proxy.Pass {
		t.Error("the check of one app does not follow its rule")
	}
	for _, bad := range []Settings{{Strength: "x"}, {Strength: "calm", Countries: Countries{Mode: countriesOnly}}, {Strength: "calm", Countries: Countries{Mode: countriesBlock, List: []string{"tr"}}},
		{Strength: "calm", Always: []string{"1.2.3"}}, {Strength: "calm", Apps: map[string]AppRule{"a": {Check: "x"}}}} {
		if bad.check() == nil {
			t.Errorf("%+v is accepted", bad)
		}
	}
}

func TestProbing(t *testing.T) {
	for target, want := range map[string]bool{
		"/": false, "/environment": false, "/blog/how-to-use-git": false, "/search?q=select+a+union": false, "/shellfish": false, "/cmdline": false, "/info": false, "/users/session": false,
		"/.env": true, "//.env.bak": true, "/app/.env": true, "/x?file=../../etc/passwd": true, "/?a=%3Cscript%3E": true, "/%2e%2e/%2e%2e/x": true, "/index.php?x=${jndi:ldap://x}": true,
	} {
		u, err := url.Parse(target)
		if strings.HasPrefix(target, "//") {
			u, err = &url.URL{Path: target}, nil
		}
		if err != nil {
			t.Fatal(err)
		}
		if got := probing(&http.Request{URL: u}) != ""; got != want {
			t.Errorf("%s: %v", target, got)
		}
	}
}

func BenchmarkAdmit(b *testing.B) {
	s := &Service{now: time.Now, set: usual(), known: map[netip.Addr]*one{}, regulars: map[netip.Addr]int64{}, crowds: map[string]*crowd{}, bans: map[netip.Prefix]*ban{}, times: map[netip.Prefix]past{}, wake: make(chan struct{}, 1), counts: map[string]int64{}}
	s.set.Strength = "huge"
	strengths["huge"] = limits{1 << 60, 1 << 60, 1 << 60, 1 << 60, 1 << 60}
	b.Cleanup(func() { delete(strengths, "huge") })
	c := from("203.0.113.1", "app_1", "GET", "/some/page?with=query")
	for b.Loop() {
		s.Admit(c)
		s.Seen(c, 200)
	}
}

// What Gocker itself answers at the door of an app counts only when somebody tries passwords there.
func TestAtTheDoor(t *testing.T) {
	s, _, _ := service(t)
	at := func(addr, path string, wrong bool) proxy.Caller {
		c := from(addr, "app_1", "GET", path)
		c.Door, c.Wrong = true, wrong
		return c
	}
	for i := range 2 * strengths["normal"].misses { // an open page whose password has run out asks every second
		if stop := visit(s, at("203.0.113.1", "/api/orders", false), http.StatusUnauthorized); stop != proxy.Pass {
			t.Fatalf("somebody who waits at the door is shut out after %d requests: %d", i, stop)
		}
	}
	for range strengths["normal"].logins {
		if stop := visit(s, at("203.0.113.2", "/", true), http.StatusUnauthorized); stop != proxy.Pass {
			t.Fatal("too early")
		}
	}
	if stop := s.Admit(at("203.0.113.2", "/", true)); stop != proxy.Banned {
		t.Errorf("somebody who tries passwords gets on: %d", stop)
	}
	for range strengths["normal"].probes {
		visit(s, at("203.0.113.3", "/.env", false), http.StatusUnauthorized)
	}
	if stop := s.Admit(at("203.0.113.3", "/.env", false)); stop != proxy.Banned {
		t.Errorf("somebody who looks for holes gets on: %d", stop)
	}
}

// Scanners come from ever new addresses and previews come and go: neither may stay in memory for good.
func TestWhatIsOverIsForgotten(t *testing.T) {
	s, c, _ := service(t)
	home := netip.MustParseAddr("203.0.113.7")
	s.ban(home, "probe", "preview", c.t)
	s.crowds["preview"], s.crowds["attacked"] = &crowd{}, &crowd{attack: &attack{}}
	c.add(time.Hour)
	s.save(t.Context())
	if len(s.times) != 1 { // the next ban is still a longer one
		t.Errorf("%v", s.times)
	}
	if s.crowds["preview"] != nil || s.crowds["attacked"] == nil {
		t.Errorf("%v", s.crowds)
	}
	c.add(remember)
	s.save(t.Context())
	if len(s.times) != 0 {
		t.Errorf("%v", s.times)
	}
}
