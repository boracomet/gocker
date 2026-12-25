package shield

import (
	"context"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/proxy"
)

// A firewall that closes everything lets people through to the ports that were opened for apps, after the rules that
// somebody wrote.
func TestOpenedPorts(t *testing.T) {
	s, _, k := linux(t)
	ctx := context.Background()
	w := s.presets(ctx)[0].Wall
	w.Rules = append(w.Rules, Rule{Ports: "25565", Proto: "tcp"})
	if _, err := s.SetWall(ctx, w); err != nil {
		t.Fatal(err)
	}
	if err := s.KeepWall(ctx); err != nil {
		t.Fatal(err)
	}
	script := func() string {
		s.wall.mu.Lock()
		defer s.wall.mu.Unlock()
		return k.script
	}
	has := func(what ...string) bool {
		text, at := script(), 0
		for _, x := range what {
			i := strings.Index(text[at:], x)
			if i < 0 {
				return false
			}
			at += i
		}
		return true
	}
	waits := func(why string, ok func() bool) {
		t.Helper()
		for end := time.Now().Add(5 * time.Second); !ok(); time.Sleep(time.Millisecond) {
			if time.Now().After(end) {
				t.Fatalf("%s:\n%s", why, script())
			}
		}
	}
	s.Opened([]core.Opening{
		{ID: "a", Port: 25565, Proto: core.TCP},
		{ID: "b", Port: 19132, Proto: core.UDP, From: []netip.Prefix{netip.MustParsePrefix("203.0.113.0/24"), netip.MustParsePrefix("2001:db8::/32")}},
	})
	waits("the ports are not in the rules", func() bool {
		return has("tcp dport { 25565 } counter name closed drop", "tcp dport 25565 accept", "ip saddr { 203.0.113.0/24 } udp dport 19132 accept",
			"ip6 saddr { 2001:db8::/32 } udp dport 19132 accept", "\n\t\tcounter name closed drop\n")
	})
	s.Opened(nil)
	waits("a port that was closed again stays in the rules", func() bool { return !has("dport 19132") && !has("25565 accept") })
}

func TestKnock(t *testing.T) {
	s, c, _ := service(t)
	at := func(a string) proxy.Caller {
		addr := netip.MustParseAddr(a)
		return proxy.Caller{Addr: addr, Home: addr, AppID: "app_1"}
	}
	if !s.Knock(at("203.0.113.9")) {
		t.Error("a stranger may knock")
	}
	s.mu.Lock()
	s.ban(netip.MustParseAddr("203.0.113.9"), "probe", "app_1", c.t)
	s.mu.Unlock()
	if s.Knock(at("203.0.113.9")) || !s.Knock(at("203.0.113.10")) {
		t.Error("a ban counts for ports too, and only for the one who has it")
	}
}
