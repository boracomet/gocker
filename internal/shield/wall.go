package shield

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/httpx"
	"github.com/boracomet/gocker/internal/security"
)

// The firewall is one table of its own in the kernel, made with nft, the program that took the place of iptables. Rules
// of iptables, ufw and Docker live beside it and keep working: a packet has to get through all of them. The table is
// replaced as a whole, so there is no moment with half of the rules, and "nft delete table inet gocker" removes it.
const table = "gocker"

const (
	restClosed = "closed"
	restOpen   = "open"

	trialTime = time.Minute // until new rules are taken back when nobody says that he still gets in
	maxRules  = 100
)

// Machine is what the firewall needs to know about this computer.
type Machine struct {
	GOOS     string
	Run      func(ctx context.Context, stdin, name string, args ...string) (string, error)
	Programs func(ctx context.Context) ([]security.Program, error)
	SSH      func(ctx context.Context) (ports []int, known bool)
	Web      []int      // the ports of the proxy
	Panel    []int      // the panel's own port, when it does not only answer on this machine
	Tunnel   func() int // the UDP port of the private network, 0 when there is none
}

// ssh returns the ports of the SSH server, or the usual one when nobody knows better.
func (m Machine) ssh(ctx context.Context) []int {
	if m.SSH != nil {
		if ports, _ := m.SSH(ctx); len(ports) > 0 {
			return ports
		}
	}
	return []int{22}
}

// Run starts a program and gives it some text to read.
func Run(ctx context.Context, stdin, name string, args ...string) (string, error) {
	c := exec.CommandContext(ctx, name, args...)
	c.Stdin = strings.NewReader(stdin)
	var out, bad bytes.Buffer
	c.Stdout, c.Stderr = &out, &bad
	c.WaitDelay = time.Second
	if err := c.Run(); err != nil {
		if text := strings.TrimSpace(bad.String()); text != "" {
			err = fmt.Errorf("%w: %.500s", err, text)
		}
		return out.String(), err
	}
	return out.String(), nil
}

// Rule lets somebody in, or keeps him out. The first one that fits counts.
type Rule struct {
	Ports     string   `json:"ports"` // "22", "80,443" or "8000-8010"
	Proto     string   `json:"proto"` // tcp, udp
	Allow     bool     `json:"allow"`
	From      []string `json:"from"`      // addresses and networks; empty = everybody
	Countries []string `json:"countries"` // as well; both empty = everybody
	Note      string   `json:"note"`

	ports []string
	from  []netip.Prefix
}

// Wall is what people choose about the ports of the machine.
type Wall struct {
	On    bool   `json:"on"`
	Rest  string `json:"rest"`  // what happens to ports without a rule: closed, open
	LAN   bool   `json:"lan"`   // the local network may reach everything
	Ping  bool   `json:"ping"`  // answer to ping
	Flood bool   `json:"flood"` // stop addresses that open connections far too fast
	Keys  bool   `json:"keys"`  // containers do not get the keys that a cloud company hands out to this machine
	Rules []Rule `json:"rules"`
}

type wall struct {
	mu      sync.Mutex
	set     Wall
	problem error // why it does not work here
	before  Wall  // during the trial of new rules
	until   time.Time
	timer   *time.Timer

	opened []core.Opening // ports that people opened for apps
}

func (w *wall) needsGeo() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.set.On && slices.ContainsFunc(w.set.Rules, func(r Rule) bool { return len(r.Countries) > 0 })
}

var (
	errWallSystem = core.Conflict("wall_not_possible", core.T(
		"The firewall for ports needs Linux. The protection of your apps works here all the same.",
		"Port kuralları için Linux gerekir. Uygulamalarınızın koruması burada da çalışır."))
	errWallProgram = core.Conflict("wall_no_nft", core.T(
		"The program nft is missing. Install the package nftables, then load this page again.",
		"nft programı eksik. nftables paketini kurup bu sayfayı yeniden yükleyin."))
	errWallRights = core.Conflict("wall_no_rights", core.T(
		"Gocker may not change the firewall. It has to run as a service of the machine (sudo gocker service install), and not inside a container.",
		"Gocker'ın güvenlik duvarını değiştirme izni yok. Makinenin bir hizmeti olarak çalışmalı (sudo gocker service install), konteyner içinde değil."))
	errWallRules = core.Conflict("wall_failed", core.T(
		"Linux did not accept the rules. Nothing was changed.",
		"Linux kuralları kabul etmedi. Hiçbir şey değiştirilmedi."))
	errWallGeo = core.Conflict("wall_no_countries", core.T(
		"The list of countries is not here yet. Fetch it first, then save the rule again.",
		"Ülke listesi henüz yok. Önce listeyi indirin, sonra kuralı yeniden kaydedin."))
	errNoTrial = core.Conflict("wall_no_trial", core.T(
		"There are no new rules to keep. They were probably taken back because the minute was over.",
		"Saklanacak yeni kural yok. Büyük olasılıkla süre dolduğu için geri alındılar."))
)

// possible tells whether the kernel's firewall can be used, and why not.
func (s *Service) possible(ctx context.Context) error {
	m := s.o.Machine
	if m.GOOS != "linux" || m.Run == nil {
		return errWallSystem
	}
	_, err := m.Run(ctx, "", "nft", "list", "tables")
	switch {
	case err == nil:
		return nil
	case errors.Is(err, exec.ErrNotFound):
		return errWallProgram.With(err)
	}
	return errWallRights.With(err)
}

// startWall puts the saved rules in force. Rules nobody confirmed before Gocker ended are gone with that.
func (s *Service) startWall(ctx context.Context) {
	var set Wall
	if _, err := s.o.Store.Setting(ctx, settingWall, &set); err != nil {
		slog.Error("the rules of the firewall cannot be read", "err", err)
		return
	}
	if err := set.check(); err != nil {
		slog.Error("the rules of the firewall are damaged and not used", "err", err)
		return
	}
	s.wall.mu.Lock()
	defer s.wall.mu.Unlock()
	s.wall.set = set
	if s.o.Machine.GOOS != "linux" || !set.On && !s.standing(ctx) {
		return
	}
	s.wall.problem = s.put(ctx, set)
	if s.wall.problem != nil && set.On {
		slog.Error("the firewall is not in force", "err", s.wall.problem)
	}
}

func (s *Service) standing(ctx context.Context) bool {
	m := s.o.Machine
	if m.GOOS != "linux" || m.Run == nil {
		return false
	}
	out, err := m.Run(ctx, "", "nft", "list", "tables")
	return err == nil && strings.Contains(out, "table inet "+table+"\n")
}

// followOff notices "gocker firewall off", which another process did: it removes the table and changes the setting.
// The lock of the wall is held.
func (s *Service) followOff(ctx context.Context) {
	if !s.wall.set.On || !s.wall.until.IsZero() {
		return
	}
	var saved Wall
	if ok, err := s.o.Store.Setting(ctx, settingWall, &saved); err == nil && ok && !saved.On && saved.check() == nil {
		s.wall.set, s.wall.problem = saved, s.put(ctx, saved)
	}
}

// keepWall repairs the table when another program removed it, e.g. by loading its own rules.
func (s *Service) keepWall(ctx context.Context) {
	s.wall.mu.Lock()
	defer s.wall.mu.Unlock()
	s.followOff(ctx)
	if s.wall.set.On && s.wall.until.IsZero() && (s.wall.problem != nil || !s.standing(ctx)) {
		if s.wall.problem = s.put(ctx, s.wall.set); s.wall.problem == nil {
			slog.Warn("the rules of the firewall were not in force, they are back")
		}
	}
}

// Opened tells which ports are open for apps from now on. The rules let people through to them, unless one of the rules
// somebody wrote says otherwise. The kernel learns of it in the background.
func (s *Service) Opened(all []core.Opening) {
	s.wall.mu.Lock()
	defer s.wall.mu.Unlock()
	same := slices.EqualFunc(s.wall.opened, all, func(a, b core.Opening) bool {
		return a.Port == b.Port && a.Proto == b.Proto && slices.Equal(a.From, b.From)
	})
	s.wall.opened = all
	if !same && s.wall.set.On {
		go s.applyAgain(context.Background())
	}
}

func (s *Service) applyAgain(ctx context.Context) {
	s.wall.mu.Lock()
	defer s.wall.mu.Unlock()
	if s.followOff(ctx); s.wall.set.On {
		s.wall.problem = s.put(ctx, s.wall.set)
	}
}

// KeepsKeys tells whether the rules in force keep containers away from the keys of this machine.
func (s *Service) KeepsKeys() bool {
	s.wall.mu.Lock()
	defer s.wall.mu.Unlock()
	return s.wall.set.On && s.wall.set.Keys && s.wall.problem == nil && s.wall.until.IsZero() // new rules may still be taken back
}

// put replaces the table. The lock of the wall is held.
func (s *Service) put(ctx context.Context, w Wall) error {
	if err := s.possible(ctx); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	if s.standing(ctx) {
		s.takeCounters(ctx) // the new table starts at zero
	}
	if !w.On {
		_, err := s.o.Machine.Run(ctx, "add table inet "+table+"\ndelete table inet "+table+"\n", "nft", "-f", "-")
		return err
	}
	text, err := s.script(w)
	if err != nil {
		return err
	}
	if _, err := s.o.Machine.Run(ctx, text, "nft", "-f", "-"); err != nil {
		return errWallRules.With(err)
	}
	return nil
}

// SetWall puts new rules in force, for a minute only when they could keep the person out who made them.
func (s *Service) SetWall(ctx context.Context, w Wall) (until time.Time, err error) {
	if err := w.check(); err != nil {
		return until, err
	}
	s.wall.mu.Lock()
	defer s.wall.mu.Unlock()
	if err := s.put(ctx, w); err != nil {
		return until, err
	}
	old := s.wall.set
	if !s.wall.until.IsZero() {
		old = s.wall.before
		s.wall.timer.Stop()
	}
	s.wall.set, s.wall.problem = w, nil
	if !w.On {
		s.wall.until = time.Time{}
		return until, s.o.Store.SetSetting(ctx, settingWall, w)
	}
	s.wall.before, s.wall.until = old, s.now().Add(s.wait())
	until = s.wall.until
	s.wall.timer = time.AfterFunc(s.wait(), func() { s.takeBack(until) })
	return until, nil
}

func (s *Service) wait() time.Duration { return trialTime }

func (s *Service) takeBack(of time.Time) {
	s.wall.mu.Lock()
	defer s.wall.mu.Unlock()
	if !s.wall.until.Equal(of) {
		return
	}
	s.wall.set, s.wall.until = s.wall.before, time.Time{}
	s.followOff(context.Background())
	if s.wall.problem = s.put(context.Background(), s.wall.set); s.wall.problem != nil {
		slog.Error("the earlier rules of the firewall are not back", "err", s.wall.problem)
		return
	}
	slog.Warn("nobody confirmed the new rules of the firewall, the earlier ones are back")
}

// KeepWall is how a person says that he still gets in.
func (s *Service) KeepWall(ctx context.Context) error {
	s.wall.mu.Lock()
	defer s.wall.mu.Unlock()
	if s.wall.until.IsZero() {
		return errNoTrial
	}
	if err := s.o.Store.SetSetting(ctx, settingWall, s.wall.set); err != nil {
		return err
	}
	s.wall.timer.Stop()
	s.wall.until = time.Time{}
	return nil
}

// shut tells the kernel about new bans.
func (s *Service) shut(ctx context.Context, list []ban) {
	s.wall.mu.Lock()
	defer s.wall.mu.Unlock()
	if !s.wall.set.On || s.wall.problem != nil {
		return
	}
	now := s.now()
	var text strings.Builder
	for _, b := range list {
		if single(b.net) && !b.over(now) {
			fmt.Fprintf(&text, "add element inet %s %s { %s }\n", table, bannedSet(b.net), element(b, now))
		}
	}
	if text.Len() == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if _, err := s.o.Machine.Run(ctx, text.String(), "nft", "-f", "-"); err != nil {
		slog.Warn("the firewall did not take the new bans; the proxy still refuses them", "err", err)
	}
}

func bannedSet(p netip.Prefix) string {
	if p.Addr().Is4() {
		return "banned4"
	}
	return "banned6"
}

func element(b ban, now time.Time) string {
	left := time.UnixMilli(b.Until).Sub(now)
	if b.Until == 0 {
		return b.net.Addr().String()
	}
	return fmt.Sprintf("%s timeout %ds", b.net.Addr(), max(1, int(left/time.Second)))
}

// inside are networks that never lead over the internet.
var inside = networks("10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16", "169.254.0.0/16", "fc00::/7", "fe80::/10")

// script writes the whole table. Everything in it was checked before, nothing a person typed gets here as it was. The
// lock of the wall is held.
func (s *Service) script(w Wall) (string, error) {
	now := s.now()
	s.mu.Lock()
	g, always := s.geo, s.set.always
	var one4, one6, wide4, wide6 []string
	for _, b := range s.bans {
		if b.over(now) {
			continue
		}
		if b.net.Addr().Is4() {
			one4 = append(one4, element(*b, now))
		} else {
			one6 = append(one6, element(*b, now))
		}
	}
	for _, b := range s.wide {
		if b.net.Addr().Is4() {
			wide4 = append(wide4, b.net.String())
		} else {
			wide6 = append(wide6, b.net.String())
		}
	}
	s.mu.Unlock()
	slices.Sort(one4)
	slices.Sort(one6)

	var t strings.Builder
	line := func(format string, args ...any) { fmt.Fprintf(&t, format+"\n", args...) }
	set := func(name, kind, flags string, items []string) {
		line("\tset %s {\n\t\ttype %s\n\t\t%s", name, kind, flags)
		if len(items) > 0 {
			line("\t\telements = { %s }", strings.Join(items, ", "))
		}
		line("\t}")
	}
	line("add table inet %s\ndelete table inet %s\ntable inet %s {", table, table, table)
	for _, c := range []string{"banned", "closed", "flood"} {
		line("\tcounter %s { }", c)
	}
	set("banned4", "ipv4_addr", "flags timeout", one4)
	set("banned6", "ipv6_addr", "flags timeout", one6)
	set("barred4", "ipv4_addr", "flags interval; auto-merge", wide4)
	set("barred6", "ipv6_addr", "flags interval; auto-merge", wide6)
	for _, name := range []string{"rush", "knock"} {
		set(name+"4", "ipv4_addr", "flags dynamic, timeout; timeout 1m; size 65535", nil)
		set(name+"6", "ipv6_addr", "flags dynamic, timeout; timeout 1m; size 65535", nil)
	}
	countries := []string{}
	for _, r := range w.Rules {
		for _, c := range r.Countries {
			if slices.Contains(countries, c) {
				continue
			}
			if g == nil {
				return "", errWallGeo
			}
			countries = append(countries, c)
			v4, v6 := g.networks(c)
			set("land_"+c+"_4", "ipv4_addr", "flags interval; auto-merge", texts(v4))
			set("land_"+c+"_6", "ipv6_addr", "flags interval; auto-merge", texts(v6))
		}
	}

	line("\tchain in {\n\t\ttype filter hook prerouting priority mangle; policy accept;")
	// What passes through to somewhere else, and what containers and private networks send, is none of our business.
	line("\t\tiifname \"lo\" accept")
	if w.Keys {
		// Only TCP, and not DNS: at some companies the same address also answers for names.
		both(httpx.CloudData, func(family, list string) {
			line("\t\t%s daddr { %s } fib daddr type != local tcp dport != 53 drop", family, list)
		})
	}
	line("\t\tfib daddr type != { local, broadcast, multicast } accept")
	for _, name := range []string{"docker*", "br-*", "veth*", "podman*", "cni*", "virbr*", "wg*", "tailscale*", table} {
		line("\t\tiifname %q accept", name)
	}
	both(always, func(family, list string) { line("\t\t%s saddr { %s } accept", family, list) })
	line("\t\tip saddr @banned4 counter name banned drop\n\t\tip saddr @barred4 counter name banned drop")
	line("\t\tip6 saddr & ffff:ffff:ffff:ffff:: @banned6 counter name banned drop\n\t\tip6 saddr @barred6 counter name banned drop")
	line("\t\tct state established,related accept\n\t\tmeta l4proto != { tcp, udp, icmp, ipv6-icmp } accept")
	if w.Flood {
		line("\t\tct state invalid counter name flood drop")
	}
	line("\t\ticmpv6 type != echo-request accept\n\t\ticmp type != echo-request accept")
	line("\t\tudp sport 67 udp dport 68 accept\n\t\tudp dport 546 ip6 saddr fe80::/10 accept") // the router gives the machine its address
	if w.LAN {
		both(inside, func(family, list string) { line("\t\t%s saddr { %s } accept", family, list) })
	}
	if w.Ping {
		line("\t\ticmp type echo-request limit rate 20/second accept\n\t\ticmpv6 type echo-request limit rate 20/second accept")
	} else {
		line("\t\ticmp type echo-request counter name closed drop\n\t\ticmpv6 type echo-request counter name closed drop")
	}
	if w.Flood {
		slow := func(set, ports, rate string) {
			line("\t\ttcp dport { %s } ct state new add @%s4 { ip saddr limit rate over %s } counter name flood drop", ports, set, rate)
			line("\t\ttcp dport { %s } ct state new add @%s6 { ip6 saddr & ffff:ffff:ffff:ffff:: limit rate over %s } counter name flood drop", ports, set, rate)
		}
		busy := slices.Clone(s.o.Machine.Web)
		for _, o := range s.wall.opened {
			if o.Proto == core.TCP {
				busy = append(busy, o.Port)
			}
		}
		if len(busy) > 0 {
			slow("rush", numbers(busy), "100/second burst 400 packets")
		}
		slow("knock", numbers(s.o.Machine.ssh(context.Background())), "10/minute burst 15 packets")
	}
	for _, r := range w.Rules {
		what := "drop"
		if r.Allow {
			what = "accept"
		} else {
			what = "counter name closed drop"
		}
		port := fmt.Sprintf("%s dport { %s } ", r.Proto, strings.Join(r.ports, ", "))
		if len(r.from) == 0 && len(r.Countries) == 0 {
			line("\t\t%s%s", port, what)
		}
		both(r.from, func(family, list string) { line("\t\t%s saddr { %s } %s%s", family, list, port, what) })
		for _, c := range r.Countries {
			line("\t\tip saddr @land_%s_4 %s%s\n\t\tip6 saddr @land_%s_6 %s%s", c, port, what, c, port, what)
		}
	}
	for _, o := range s.wall.opened {
		port := fmt.Sprintf("%s dport %d accept", o.Proto, o.Port)
		if len(o.From) == 0 {
			line("\t\t%s", port)
		}
		both(o.From, func(family, list string) { line("\t\t%s saddr { %s } %s", family, list, port) })
	}
	if w.Rest == restClosed {
		line("\t\tcounter name closed drop")
	}
	line("\t}\n}")
	return t.String(), nil
}

// both calls write for the IPv4 and for the IPv6 networks of a list, when there are any.
func both(list []netip.Prefix, write func(family, list string)) {
	var v4, v6 []netip.Prefix
	for _, p := range list {
		if p.Addr().Is4() {
			v4 = append(v4, p)
		} else {
			v6 = append(v6, p)
		}
	}
	if len(v4) > 0 {
		write("ip", strings.Join(texts(v4), ", "))
	}
	if len(v6) > 0 {
		write("ip6", strings.Join(texts(v6), ", "))
	}
}

func texts(list []netip.Prefix) []string {
	out := make([]string, len(list))
	for i, p := range list {
		out[i] = p.String()
	}
	return out
}

func numbers(list []int) string {
	out := make([]string, len(list))
	for i, n := range list {
		out[i] = strconv.Itoa(n)
	}
	return strings.Join(out, ", ")
}

// gather takes over how many packets the kernel threw away since it was asked the last time.
func (s *Service) gather(ctx context.Context) {
	s.wall.mu.Lock()
	defer s.wall.mu.Unlock()
	if s.wall.set.On && s.wall.problem == nil {
		s.takeCounters(ctx)
	}
}

func (s *Service) takeCounters(ctx context.Context) {
	text, err := s.o.Machine.Run(ctx, "", "nft", "-j", "reset", "counters", "table", "inet", table)
	if err != nil {
		return
	}
	var all struct {
		Nftables []struct {
			Counter struct {
				Name    string `json:"name"`
				Packets int64  `json:"packets"`
			} `json:"counter"`
		} `json:"nftables"`
	}
	if json.Unmarshal([]byte(text), &all) != nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, x := range all.Nftables {
		if x.Counter.Name != "" && x.Counter.Packets > 0 {
			s.counts["wall."+x.Counter.Name] += x.Counter.Packets
		}
	}
}

// preset is a set of rules that fits this machine.
type preset struct {
	ID   string    `json:"id"`
	Name core.Text `json:"name"`
	Help core.Text `json:"help"`
	Wall Wall      `json:"wall"`
}

func (s *Service) presets(ctx context.Context) []preset {
	m := s.o.Machine
	rule := func(ports []int, proto, note string) Rule {
		return Rule{Ports: strings.ReplaceAll(numbers(ports), " ", ""), Proto: proto, Allow: true, From: []string{}, Countries: []string{}, Note: note}
	}
	own := []Rule{rule(m.ssh(ctx), "tcp", "SSH")}
	if m.Tunnel != nil && m.Tunnel() > 0 {
		own = append(own, rule([]int{m.Tunnel()}, "udp", "WireGuard"))
	}
	if len(m.Panel) > 0 {
		own = append(own, rule(m.Panel, "tcp", "Gocker"))
	}
	web := []Rule{}
	if len(m.Web) > 0 {
		web = append(web, rule(m.Web, "tcp", "Web"))
	}
	base := Wall{On: true, Rest: restClosed, LAN: true, Ping: true, Flood: true, Keys: true}
	server, front, open := base, base, base
	server.Rules = slices.Concat(own, web)
	open.Rest, open.Rules = restOpen, []Rule{}
	behind := slices.Clone(web)
	for i := range behind {
		behind[i].From, behind[i].Note = texts(cloudflare), "Cloudflare"
	}
	front.Rules = slices.Concat(own, behind)
	return []preset{
		{"server", core.T("Web server", "Web sunucusu"), core.T("Open are your sites, SSH and the private network. Everything else is closed. Right for most servers.", "Siteleriniz, SSH ve özel ağ açık, geri kalan her şey kapalı. Çoğu sunucu için doğru seçim."), server},
		{"cloudflare", core.T("Behind Cloudflare", "Cloudflare arkasında"), core.T("Like above, but your sites can only be reached through Cloudflare, so nobody gets around its protection. Only for sites whose DNS records are proxied (orange cloud).", "Yukarıdaki gibi, ama sitelerinize yalnızca Cloudflare üzerinden ulaşılır; kimse korumasının arkasından dolaşamaz. Yalnızca DNS kayıtları turuncu bulutlu siteler için."), front},
		{"open", core.T("Only stop attacks", "Yalnızca saldırıları durdur"), core.T("No port is closed. Attackers and floods are stopped in the kernel. Right when other programs of this machine must stay reachable.", "Hiçbir port kapanmaz. Saldırganlar ve bağlantı yağmuru çekirdekte durdurulur. Bu makinedeki başka programlar erişilebilir kalmalıysa bunu seçin."), open},
	}
}
