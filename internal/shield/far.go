package shield

import (
	"cmp"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/proxy"
)

// Servers that receive their visitors themselves get told whom to keep away, and tell how visitors behave there.

// local are networks that mean another place on every machine: a ban of one of them says nothing about the others.
var local = networks("10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16", "127.0.0.0/8", "169.254.0.0/16", "::1/128", "fc00::/7", "fe80::/10")

var near = slices.Concat(local, cloudflare)

// far remembers the networks of countries, which take a moment to put together.
type far struct {
	mu   sync.Mutex
	geo  *geo
	nets map[string][]netip.Prefix // by countries
}

func (f *far) networks(g *geo, codes []string) []netip.Prefix {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.geo != g || len(f.nets) > 20 {
		f.geo, f.nets = g, map[string][]netip.Prefix{}
	}
	key := strings.Join(codes, ",")
	all, ok := f.nets[key]
	if !ok {
		v4, v6 := g.networks(codes...)
		all = slices.Concat(v4, v6)
		f.nets[key] = all
	}
	return all
}

// spread says that something changed for the other servers. s.mu must not be held.
func (s *Service) spread(rules bool) {
	if s.Spread != nil {
		s.Spread(rules)
	}
}

func isLocal(p netip.Prefix) bool {
	return slices.ContainsFunc(local, func(l netip.Prefix) bool { return l.Contains(p.Addr()) && l.Bits() <= p.Bits() })
}

// Shelter implements core.Shelter.
func (s *Service) Shelter(apps []string) core.Shut {
	now := s.now()
	s.mu.Lock()
	set, g := s.set, s.geo
	out := core.Shut{Always: set.always, Near: near, Watch: set.Auto}
	for _, b := range s.wide {
		if !b.over(now) && !isLocal(b.net) {
			out.Nets = append(out.Nets, b.net)
		}
	}
	s.mu.Unlock()
	slices.SortFunc(out.Nets, netip.Prefix.Compare)
	last := netip.Prefix{}
	out.Nets = slices.DeleteFunc(out.Nets, func(p netip.Prefix) bool { // a network comes before what lies inside it
		if last.IsValid() && last.Overlaps(p) {
			return true
		}
		last = p
		return false
	})
	type rule struct {
		only  bool
		codes string
	}
	byRule := map[rule]int{}
	for _, app := range slices.Sorted(slices.Values(apps)) {
		l := set.land(app)
		if g == nil || l.mode != countriesBlock && l.mode != countriesOnly {
			continue // without the list of countries every site is open, as on this machine
		}
		var codes []string
		for code := range l.list {
			codes = append(codes, code)
		}
		slices.Sort(codes)
		r := rule{l.mode == countriesOnly, strings.Join(codes, ",")}
		i, ok := byRule[r]
		if !ok {
			i = len(out.Lands)
			byRule[r] = i
			out.Lands = append(out.Lands, core.Lands{Only: r.only, Nets: s.far.networks(g, codes)})
		}
		out.Lands[i].Apps = append(out.Lands[i].Apps, app)
	}
	return out
}

// Out implements core.Shelter.
func (s *Service) Out() core.Out {
	now := s.now()
	var out core.Out
	s.mu.Lock()
	defer s.mu.Unlock()
	list := make([]*ban, 0, len(s.bans))
	for _, b := range s.bans {
		if !b.over(now) && !isLocal(b.net) {
			list = append(list, b)
		}
	}
	// What people typed comes first: when there are too many, the others are the ones that are left out.
	slices.SortFunc(list, func(a, b *ban) int {
		if x, y := a.Reason == "hand", b.Reason == "hand"; x != y {
			if x {
				return -1
			}
			return 1
		}
		return cmp.Or(cmp.Compare(b.Since, a.Since), a.net.Compare(b.net))
	})
	for _, b := range list {
		e := core.Ending{Home: b.net}
		if b.Until > 0 {
			e.Until = time.UnixMilli(b.Until)
		}
		out.Banned = append(out.Banned, e)
	}
	if s.set.needsGeo() {
		for a := range s.owners {
			if p := homeOf(a); !isLocal(p) {
				out.Known = append(out.Known, p)
			}
		}
	}
	return out
}

// Watched implements core.Shelter. It judges like Admit and Seen, but the rush of all visitors together counts only on
// this machine: nobody checks browsers on the others.
func (s *Service) Watched(w core.Watched) {
	u, err := url.ParseRequestURI(w.URI)
	if err != nil {
		u = &url.URL{Path: w.URI}
	}
	addr := w.Addr.Unmap().WithZone("")
	if !addr.IsValid() || addr.IsLoopback() {
		return
	}
	c := proxy.Caller{Addr: addr, Home: homeOf(addr).Addr(), AppID: w.AppID, Request: &http.Request{Method: w.Method, URL: u}, Door: w.Door, Wrong: w.Wrong}
	now := s.now()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.unwatched(c) || s.banOf(c) != nil {
		return
	}
	o := s.meet(c.Home, now)
	if o == nil || s.tooFast(o, c, now) {
		return
	}
	if c.AppID != "" && s.crowds[c.AppID] == nil {
		s.crowds[c.AppID] = &crowd{}
	}
	s.judge(o, c, w.Status, now)
}
