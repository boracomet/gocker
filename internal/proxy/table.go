package proxy

import (
	"net/http/httputil"
	"slices"
	"strings"

	"github.com/boracomet/gocker/internal/core"
)

// table is never changed once it is built; Apply swaps the whole of it.
type table struct {
	hosts map[string]*place
	apps  map[string]*app // by ID
}

// place is what a host name leads to.
type place struct {
	app   *app
	https bool
	local bool // a name that only means something on this machine

	tunnel bool // only for visitors who come through the permanent tunnel

	redirect *core.Redirect // instead of app
}

type app struct {
	id      string
	name    string
	target  string // host:port, "" while the app is stopped
	forward *httputil.ReverseProxy

	version string // the deployment, known only while two versions run side by side
	trial   *trial // the second one, usually nil

	guard  *core.Guard  // who may open it, nil = everybody
	notice *core.Notice // the owner's maintenance page, nil = none
}

func (p *Proxy) build(routes []core.Route) *table {
	t := &table{hosts: make(map[string]*place, 2*len(routes)), apps: make(map[string]*app, len(routes))}
	for _, r := range routes {
		a := p.version(r, r.Target, r.Also...)
		a.guard, a.notice = r.Guard, r.Notice
		if t := r.Trial; t != nil && t.Target != "" && t.Key != "" && a.target != "" {
			second := p.version(r, t.Target)
			remembers(a.forward)
			remembers(second.forward)
			second.forward.Transport = instead{p.transport, a.target}
			a.version, second.version, a.trial = t.Live, t.Version, newTrial(second, t)
		}
		if r.Redirect == nil {
			if t.apps[r.AppID] == nil { // the first one is where the app itself answers
				t.apps[r.AppID] = a
			}
		}
		for _, h := range r.Hosts {
			host := cleanHost(h.Host)
			if _, taken := t.hosts[host]; host == "" || taken {
				continue // the first app keeps the name
			}
			local := host == "localhost" || strings.HasSuffix(host, ".localhost")
			t.hosts[host] = &place{app: a, https: h.HTTPS && !local && !h.Tunnel, local: local, tunnel: h.Tunnel, redirect: r.Redirect}
		}
	}
	return t
}

// version is one version of an app as it answers at its address, and at those of its copies.
func (p *Proxy) version(r core.Route, target string, also ...string) *app {
	a := &app{id: r.AppID, name: r.AppName, target: target}
	if a.target != "" {
		a.forward = p.forwarder(a.name, append([]string{a.target}, also...)...)
		if r.NoIndex {
			a.forward.ModifyResponse = unlisted
		}
	}
	return a
}

// place is what a host leads to, nil when it is not in the table.
func (p *Proxy) place(host string) *place {
	if t := p.table.Load(); t != nil {
		return t.hosts[host]
	}
	return nil
}

// wantsCert tells whether a host is one we get certificates for: nothing else ever reaches the authority.
func (p *Proxy) wantsCert(host string) bool {
	if host == "" {
		return false
	}
	if to := p.place(host); to != nil && to.https {
		return true
	}
	return host == p.panelHost() || host == p.hookHost() || host == p.privateHost()
}

// certHosts lists those hosts in alphabetical order.
func (p *Proxy) certHosts() []string {
	var out []string
	if t := p.table.Load(); t != nil {
		for host, to := range t.hosts {
			if to.https {
				out = append(out, host)
			}
		}
	}
	for _, h := range []string{p.panelHost(), p.hookHost(), p.privateHost()} {
		if h != "" {
			out = append(out, h)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// byDNS tells whether we can prove a name with a DNS record.
func (p *Proxy) byDNS(host string) bool { return p.o.DNS != nil && p.o.DNS.Covers(host) }

// checkKinds lists how the authority can convince itself that a name leads here. Only open ports count,
// because every failed check uses up one of the few it allows.
func (p *Proxy) checkKinds(host string) []string {
	var kinds []string
	if p.byDNS(host) { // works for every name, also when nobody can reach this machine
		kinds = append(kinds, checkDNS)
	}
	if host != p.privateHost() {
		kinds = append(kinds, checkTLS)
	}
	if p.http.up.Load() && host != p.privateHost() {
		kinds = append(kinds, checkHTTP)
	}
	return kinds
}
