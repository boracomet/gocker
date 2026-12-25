package shield

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/httpx"
	"github.com/boracomet/gocker/internal/security"
)

// kernel is a Linux whose firewall remembers what it was told.
type kernel struct {
	stands  bool
	script  string   // the table that stands
	added   []string // what was added to it since
	refuse  error    // of every call
	bad     bool     // does not like the next rules
	packets int
}

func (k *kernel) run(_ context.Context, in, name string, args ...string) (string, error) {
	if k.refuse != nil {
		return "", k.refuse
	}
	switch strings.Join(append([]string{name}, args...), " ") {
	case "nft list tables":
		if k.stands {
			return "table ip nat\ntable inet gocker\n", nil
		}
		return "table ip nat\n", nil
	case "nft -j reset counters table inet gocker":
		n := k.packets
		k.packets = 0
		return fmt.Sprintf(`{"nftables":[{"metainfo":{}},{"counter":{"name":"flood","packets":%d}}]}`, n), nil
	case "nft -f -":
		if k.bad {
			return "", errors.New("syntax error")
		}
		switch {
		case strings.HasPrefix(in, "add element "):
			k.added = append(k.added, in)
		case strings.Contains(in, "table inet gocker {"):
			k.stands, k.script, k.added = true, in, nil
		default:
			k.stands, k.script, k.added = false, "", nil
		}
		return "", nil
	}
	return "", fmt.Errorf("unexpected: %s %v", name, args)
}

func linux(t *testing.T) (*Service, *clock, *kernel) {
	t.Helper()
	s, c, _ := service(t)
	k := &kernel{}
	s.o.Machine = Machine{GOOS: "linux", Run: k.run, Web: []int{80, 443}, Tunnel: func() int { return 51820 },
		SSH: func(context.Context) ([]int, bool) { return []int{2222}, true },
		Programs: func(context.Context) ([]security.Program, error) {
			return []security.Program{{Name: "postgres", Port: 5432}}, nil
		}}
	return s, c, k
}

func has(t *testing.T, text string, parts ...string) {
	t.Helper()
	for _, p := range parts {
		if !strings.Contains(text, p) {
			t.Errorf("missing: %s\nin:\n%s", p, text)
		}
	}
}

func lacks(t *testing.T, text string, parts ...string) {
	t.Helper()
	for _, p := range parts {
		if strings.Contains(text, p) {
			t.Errorf("not expected: %s\nin:\n%s", p, text)
		}
	}
}

func TestScript(t *testing.T) {
	s, _, k := linux(t)
	ctx := context.Background()
	for _, p := range s.presets(ctx) {
		if err := p.Wall.check(); err != nil {
			t.Fatalf("%s: %v", p.ID, err)
		}
		text, err := s.script(p.Wall)
		if err != nil {
			t.Fatal(err)
		}
		has(t, text, "add table inet gocker\ndelete table inet gocker\ntable inet gocker {", "tcp dport { 80, 443 } ct state new add @rush4", "tcp dport { 2222 } ct state new add @knock4", "ip saddr { 10.0.0.0/8,",
			"iifname \"lo\" accept\n\t\tip daddr { 169.254.0.0/16, 100.100.100.200/32, 168.63.129.16/32 } fib daddr type != local tcp dport != 53 drop\n\t\tip6 daddr { fd00:ec2::254/128,")
		switch p.ID {
		case "server":
			has(t, text, "\t\ttcp dport { 2222 } accept\n\t\tudp dport { 51820 } accept\n\t\ttcp dport { 80, 443 } accept\n\t\tcounter name closed drop\n")
		case "cloudflare":
			has(t, text, "ip saddr { "+cloudflare[0].String(), "ip6 saddr { ", "\t\tcounter name closed drop\n\t}")
			lacks(t, text, "\t\ttcp dport { 80, 443 } accept")
		case "open":
			lacks(t, text, "\t\tcounter name closed drop\n\t}", "dport { 2222 } accept", "dport { 80, 443 } accept")
		}
	}

	// Nobody knows of an SSH server: its usual port is watched all the same.
	s.o.Machine.SSH = func(context.Context) ([]int, bool) { return nil, false }
	text, err := s.script(Wall{On: true, Rest: restOpen, Flood: true})
	if err != nil {
		t.Fatal(err)
	}
	has(t, text, "tcp dport { 22 } ct state new add @knock4")
	lacks(t, text, "169.254.0.0/16 } fib", "168.63.129.16") // rules from before this choice stay as they were

	// Without the extras nothing of them is left, and the order of the rules is kept.
	w := Wall{On: true, Rest: restClosed, Rules: []Rule{
		{Ports: "5432", Proto: "tcp", From: []string{"203.0.113.9", "2001:db8::/32"}},
		{Ports: "8000-8010, 9000", Proto: "udp", Allow: true, Countries: []string{"TR"}, Note: `"; flush ruleset`},
	}}
	if err := w.check(); err != nil {
		t.Fatal(err)
	}
	if _, err := s.script(w); !errors.Is(err, errWallGeo) {
		t.Errorf("a country without a list: %v", err)
	}
	s.useGeo(tinyGeo(t))
	if text, err = s.script(w); err != nil {
		t.Fatal(err)
	}
	has(t, text, "ip saddr { 203.0.113.9/32 } tcp dport { 5432 } counter name closed drop", "ip6 saddr { 2001:db8::/32 } tcp dport { 5432 } counter name closed drop",
		"set land_TR_4 {", "ip saddr @land_TR_4 udp dport { 8000-8010, 9000 } accept", "icmp type echo-request counter name closed drop")
	lacks(t, text, "flush", "@rush4 {", "10.0.0.0/8", "limit rate 20/second")
	if strings.Index(text, "5432") > strings.Index(text, "8000-8010") {
		t.Error("the rules changed places")
	}
	if k.script != "" {
		t.Error("writing the rules does not put them in force")
	}
}

func TestBadRules(t *testing.T) {
	for name, r := range map[string]Rule{
		"no port": {Proto: "tcp"}, "port 0": {Ports: "0", Proto: "tcp"}, "too large": {Ports: "70000", Proto: "tcp"}, "backwards": {Ports: "90-80", Proto: "tcp"},
		"text": {Ports: "22 } accept; {", Proto: "tcp"}, "sign": {Ports: "+22", Proto: "tcp"}, "protocol": {Ports: "22", Proto: "icmp"}, "address": {Ports: "22", Proto: "tcp", From: []string{"example.com"}},
		"country": {Ports: "22", Proto: "tcp", Countries: []string{"T}"}}, "note": {Ports: "22", Proto: "tcp", Note: strings.Repeat("a", 61)},
	} {
		if err := (&Wall{On: true, Rules: []Rule{r}}).check(); err == nil {
			t.Errorf("%s is taken", name)
		}
	}
	if err := (&Wall{Rest: "maybe"}).check(); err == nil {
		t.Error("an unknown way for the rest is taken")
	}
	if err := (&Wall{Rules: make([]Rule, maxRules+1)}).check(); err == nil {
		t.Error("too many rules are taken")
	}
}

// New rules hold at once, but only for a minute as long as nobody says that he still gets in.
func TestTrial(t *testing.T) {
	s, c, k := linux(t)
	ctx := context.Background()
	server := s.presets(ctx)[0].Wall
	saved := func() (w Wall) {
		if _, err := s.o.Store.Setting(ctx, settingWall, &w); err != nil {
			t.Fatal(err)
		}
		return w
	}
	if err := s.KeepWall(ctx); !errors.Is(err, errNoTrial) {
		t.Errorf("nothing to keep: %v", err)
	}
	until, err := s.SetWall(ctx, server)
	if err != nil || !until.Equal(c.t.Add(trialTime)) || !k.stands || saved().On {
		t.Fatalf("%v %v, stands %v, saved %+v", until, err, k.stands, saved())
	}
	if s.KeepsKeys() {
		t.Error("the security check trusts rules that may be gone in a minute")
	}
	s.takeBack(until)
	if k.stands || s.wall.set.On {
		t.Fatal("the rules stay without an answer")
	}

	until, _ = s.SetWall(ctx, server)
	if err := s.KeepWall(ctx); err != nil || !saved().On || !k.stands || !s.KeepsKeys() {
		t.Fatalf("%v %+v", err, saved())
	}
	if s.takeBack(until); !k.stands { // the clock that was already running
		t.Error("kept rules are taken back")
	}

	// A second change during a trial goes back to what was kept, not to the first try.
	one, two := server, server
	one.Rules, two.Rules = nil, []Rule{{Ports: "9999", Proto: "tcp", Allow: true}}
	first, _ := s.SetWall(ctx, one)
	c.add(10 * time.Second)
	second, err := s.SetWall(ctx, two)
	if err != nil {
		t.Fatal(err)
	}
	if s.takeBack(first); !strings.Contains(k.script, "9999") {
		t.Error("the first clock ends the second trial")
	}
	s.takeBack(second)
	has(t, k.script, "tcp dport { 2222 } accept")
	lacks(t, k.script, "9999")

	// Rules Linux does not like change nothing.
	k.bad = true
	if _, err := s.SetWall(ctx, two); !errors.Is(err, errWallRules) || !s.wall.until.IsZero() || !strings.Contains(k.script, "2222") {
		t.Errorf("%v", err)
	}
	k.bad = false

	// Off needs no answer.
	off := server
	off.On = false
	if until, err := s.SetWall(ctx, off); err != nil || !until.IsZero() || k.stands || saved().On || len(saved().Rules) != len(server.Rules) {
		t.Errorf("%v %v %+v", until, err, saved())
	}
}

func TestWallStays(t *testing.T) {
	s, _, k := linux(t)
	ctx := context.Background()
	if _, err := s.SetWall(ctx, s.presets(ctx)[0].Wall); err != nil {
		t.Fatal(err)
	}
	// Gocker ends in the middle of the trial: the next one takes the rules away.
	s.wall.timer.Stop()
	again := func() *Service {
		n, err := New(s.o)
		if err != nil {
			t.Fatal(err)
		}
		n.now = s.now
		n.startWall(ctx)
		return n
	}
	s = again()
	if k.stands {
		t.Fatal("rules on trial survive a restart")
	}
	if _, err := s.SetWall(ctx, s.presets(ctx)[0].Wall); err != nil {
		t.Fatal(err)
	}
	if err := s.KeepWall(ctx); err != nil {
		t.Fatal(err)
	}
	k.stands = false // the computer started again
	if s = again(); !k.stands {
		t.Fatal("the rules are not back after a restart")
	}
	k.stands = false // another program loaded its own rules and removed ours
	if s.keepWall(ctx); !k.stands {
		t.Error("the rules are not repaired")
	}

	// The way out on the command line works beside a running panel, which must not put the rules back.
	if err := Off(ctx, s.o.Store, s.o.Machine); err != nil || k.stands {
		t.Fatalf("%v, stands %v", err, k.stands)
	}
	if s.applyAgain(ctx); k.stands || s.wall.set.On {
		t.Error("the panel does not notice that the rules were turned off")
	}
	if s.keepWall(ctx); k.stands {
		t.Error("rules that were turned off are repaired")
	}

	// The same in the middle of a trial.
	if _, err := s.SetWall(ctx, s.presets(ctx)[0].Wall); err != nil || s.KeepWall(ctx) != nil {
		t.Fatal(err)
	}
	until, err := s.SetWall(ctx, s.presets(ctx)[2].Wall)
	if err != nil {
		t.Fatal(err)
	}
	if err := Off(ctx, s.o.Store, s.o.Machine); err != nil {
		t.Fatal(err)
	}
	if s.takeBack(until); k.stands || s.wall.set.On {
		t.Error("the end of the trial brings rules back that were turned off")
	}
	s.wall.timer.Stop()
}

func TestBansInKernel(t *testing.T) {
	s, c, k := linux(t)
	ctx := context.Background()
	now := c.t.UnixMilli()
	one := ban{Address: "203.0.113.1", Until: now + 90_000, net: netip.MustParsePrefix("203.0.113.1/32")}
	six := ban{Address: "2001:db8:1:2::/64", net: netip.MustParsePrefix("2001:db8:1:2::/64")}
	over := ban{Address: "203.0.113.2", Until: now - 1, net: netip.MustParsePrefix("203.0.113.2/32")}
	if s.shut(ctx, []ban{one}); len(k.added) != 0 {
		t.Error("bans are handed over while the rules are off")
	}
	s.bans[one.net], s.bans[six.net], s.bans[over.net] = &one, &six, &over
	s.wide = []*ban{{Address: "198.51.100.0/24", net: netip.MustParsePrefix("198.51.100.0/24")}}
	if _, err := s.SetWall(ctx, s.presets(ctx)[2].Wall); err != nil {
		t.Fatal(err)
	}
	has(t, k.script, "elements = { 203.0.113.1 timeout 90s }", "elements = { 2001:db8:1:2:: }", "elements = { 198.51.100.0/24 }")
	lacks(t, k.script, "203.0.113.2")
	s.shut(ctx, []ban{one, six, over})
	if got := strings.Join(k.added, ""); got != "add element inet gocker banned4 { 203.0.113.1 timeout 90s }\nadd element inet gocker banned6 { 2001:db8:1:2:: }\n" {
		t.Errorf("%q", got)
	}

	k.packets = 70
	s.gather(ctx)
	k.packets = 5
	if _, err := s.SetWall(ctx, s.presets(ctx)[0].Wall); err != nil { // a new table starts at zero, what was counted stays
		t.Fatal(err)
	}
	if s.gather(ctx); s.counts["wall.flood"] != 75 {
		t.Errorf("%v", s.counts)
	}
	s.wall.timer.Stop()
}

func TestNoWall(t *testing.T) {
	s, _, k := linux(t)
	ctx := context.Background()
	w := s.presets(ctx)[0].Wall
	for want, refuse := range map[*core.Error]error{errWallProgram: &exec.Error{Name: "nft", Err: exec.ErrNotFound}, errWallRights: errors.New("Operation not permitted")} {
		k.refuse = refuse
		if _, err := s.SetWall(ctx, w); !errors.Is(err, want) {
			t.Errorf("%v: %v", refuse, err)
		}
	}
	s.o.Machine.GOOS = "darwin"
	if _, err := s.SetWall(ctx, w); !errors.Is(err, errWallSystem) {
		t.Errorf("%v", err)
	}
	if s.wall.set.On {
		t.Error("rules that are not in force look as if they were")
	}
}

type person struct{ caps []core.Cap }

func (p person) Authenticate(*http.Request, string) (*core.Principal, error) {
	return &core.Principal{UserID: "u", Name: "Ada", Caps: p.caps, IP: "203.0.113.50"}, nil
}

func TestRoutes(t *testing.T) {
	s, _, k := linux(t)
	asked := 0
	s.o.Confirm = func(*gin.Context) { asked++ }
	panel := httpx.New(httpx.Options{Auth: person{[]core.Cap{core.CapAll}}, Modules: []httpx.Module{s}})
	call := func(h http.Handler, method, path, body string) (int, map[string]any) {
		t.Helper()
		r := httptest.NewRequest(method, "/api/v1/firewall"+path, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-Gocker", "1")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		var out map[string]any
		_ = json.Unmarshal(w.Body.Bytes(), &out)
		return w.Code, out
	}
	want := func(code int, id, method, path, body string) map[string]any {
		t.Helper()
		got, out := call(panel, method, path, body)
		e, _ := out["error"].(map[string]any)
		if got != code || id != "" && e["code"] != id {
			t.Errorf("%s %s %s: %d %v, want %d %s", method, path, body, got, out, code, id)
		}
		return out
	}
	if code, _ := call(httpx.New(httpx.Options{Auth: person{[]core.Cap{core.CapAppsCreate}}, Modules: []httpx.Module{s}}), "GET", "", ""); code != 403 {
		t.Errorf("somebody who may only look sees the firewall: %d", code)
	}

	want(400, "bad_strength", "PUT", "/settings", `{"auto":true,"strength":"wild"}`)
	want(400, "bad_countries", "PUT", "/settings", `{"auto":true,"strength":"normal","countries":{"mode":"only","list":[]}}`)
	want(400, "bad_address", "PUT", "/settings", `{"auto":true,"strength":"normal","always":["home"]}`)
	want(200, "", "PUT", "/settings", `{"auto":true,"strength":"strict","countries":{"mode":"block","list":["CN","CN"]},"always":["198.51.100.7"]}`)
	want(404, "", "PUT", "/apps/nobody", `{"check":"always"}`)
	want(400, "bad_check", "PUT", "/apps/app_1", `{"check":"sometimes"}`)
	out := want(200, "", "PUT", "/apps/app_1", `{"check":"always","countries":null}`)
	if fmt.Sprint(out["countries"]) != "map[list:[CN] mode:block]" || fmt.Sprint(out["apps"]) != "map[app_1:map[check:always countries:<nil>]]" || out["strength"] != "strict" {
		t.Errorf("%v", out)
	}

	want(400, "own_address", "POST", "/bans", `{"address":"203.0.113.0/24"}`)
	want(400, "too_wide", "POST", "/bans", `{"address":"0.0.0.0/0"}`)
	want(400, "bad_address", "POST", "/bans", `{"address":"x"}`)
	want(400, "", "POST", "/bans", `{"address":"198.51.100.1","hours":-1}`)
	want(200, "", "POST", "/bans", `{"address":"198.51.100.1","hours":1,"note":" noisy "}`)
	want(200, "", "POST", "/bans", `{"address":"192.0.2.0/24"}`)
	out = want(200, "", "GET", "", "")
	if out["banned"] != 2.0 || fmt.Sprint(out["you"]) != "map[address:203.0.113.50 country:]" {
		t.Errorf("%v", out)
	}
	want(200, "", "DELETE", "/bans/192.0.2.0/24", "")
	want(404, "", "DELETE", "/bans/192.0.2.0/24", "")
	if out = want(200, "", "GET", "", ""); out["banned"] != 1.0 {
		t.Errorf("%v", out["bans"])
	}

	want(409, "wall_no_trial", "POST", "/ports/keep", "")
	want(400, "bad_ports", "PUT", "/ports", `{"on":true,"rules":[{"ports":"ssh","proto":"tcp"}]}`)
	out = want(200, "", "PUT", "/ports", `{"on":true,"rest":"closed","rules":[{"ports":"2222","proto":"tcp","allow":true}]}`)
	if until, _ := out["until"].(float64); until <= out["now"].(float64) || !k.stands || asked != 2 {
		t.Errorf("%v, asked for the password %d times", out, asked)
	}
	want(200, "", "POST", "/ports/keep", "")
	out = want(200, "", "GET", "/ports", "")
	if out["possible"] != true || out["until"] != 0.0 || out["wall"].(map[string]any)["on"] != true || len(out["presets"].([]any)) != 3 || len(out["programs"].([]any)) != 1 {
		t.Errorf("%v", out)
	}
	k.refuse = &exec.Error{Name: "nft", Err: exec.ErrNotFound}
	s.wall.set.On = false
	if out = want(200, "", "GET", "/ports", ""); out["possible"] != false || out["missing"] != true || out["problem"] == nil {
		t.Errorf("%v", out)
	}
}

func TestPeopleHearThatTheRulesAreNotInForce(t *testing.T) {
	s, c, k := linux(t)
	n := s.o.Notify.(*told)
	s.wall.set = Wall{On: true}
	s.set.Countries = Countries{Mode: countriesBlock, List: []string{"XX"}}
	_ = s.set.check()
	minutes := func(count int) {
		for range count {
			s.keepWall(t.Context())
			s.warn(t.Context())
			c.add(time.Minute)
		}
	}
	k.refuse = errors.New("nft is gone")
	minutes(3)
	if len(n.events) != 0 {
		t.Fatal("told at once", n.events)
	}
	minutes(10)
	if len(n.events) != 2 || n.events[0].Severity != core.SeverityCritical || n.events[0].Key == n.events[1].Key {
		t.Fatalf("%+v", n.events)
	}
	// The table stands, but a repair is still needed: the last attempt failed.
	k.refuse, k.stands = nil, true
	s.geo = &geo{}
	minutes(3)
	if len(n.events) != 4 || n.events[2].Severity != core.SeverityInfo || n.events[2].Key != n.events[0].Key || s.wall.problem != nil {
		t.Fatalf("%+v %v", n.events, s.wall.problem)
	}

	// The restart that ends the problem must not hide that it is over.
	k.refuse = errors.New("nft is gone")
	minutes(10)
	k.refuse = nil
	next, err := New(s.o)
	if err != nil {
		t.Fatal(err)
	}
	next.now, next.geo = s.now, s.geo
	next.warn(t.Context())
	next.warn(t.Context())
	if len(n.events) != 6 || n.events[5].Severity != core.SeverityInfo || n.events[5].Key != n.events[4].Key {
		t.Errorf("%+v", n.events[4:])
	}
}
