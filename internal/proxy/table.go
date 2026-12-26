package proxy

import (
	"cmp"
	"maps"
	"net/http/httputil"
	"net/url"
	"slices"
	"strings"

	"github.com/boracomet/gocker/internal/core"
)

// table is never changed once it is built; Apply swaps the whole of it.
type table struct {
	hosts map[string]*place
	certs map[string]bool // the names on the certificates it needs
	apps  map[string]*app // by ID
}

// place is what a host name leads to.
type place struct {
	app   *app
	https bool
	cert  string // the name on its certificate
	local bool   // a name that only means something on this machine

	tunnel bool // only for visitors who come through the permanent tunnel

	redirect *core.Redirect // instead of app

	below []*place // paths of this name that lead to other apps, the longest first
}

type app struct {
	id      string
	name    string
	target  string // host:port, "" while the app is stopped
	forward *httputil.ReverseProxy

	version string // the deployment, known only while two versions run side by side
	trial   *trial // the second one, usually nil

	doze   *core.Doze   // of an app that may sleep, usually nil
	guard  *core.Guard  // who may open it, nil = everybody
	notice *core.Notice // the owner's maintenance page, nil = none

	path  string // it only answers below this one, such as /api; "" = the whole name
	strip bool   // the app does not see that path
}

func (p *Proxy) build(routes []core.Route) *table {
	t := &table{certs: map[string]bool{}, hosts: make(map[string]*place, 2*len(routes)), apps: make(map[string]*app, len(routes))}
	type branch struct {
		core.RouteHost
		app *app
	}
	var branches []branch
	for _, r := range routes {
		a := p.version(r, r.Target, r.Also...)
		a.guard, a.notice, a.doze = r.Guard, r.Notice, r.Doze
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
			if h.Path != "" {
				h.Host = host
				branches = append(branches, branch{h, a})
				continue
			}
			if _, taken := t.hosts[host]; host == "" || taken {
				continue // the first app keeps the name
			}
			local := host == "localhost" || strings.HasSuffix(host, ".localhost")
			to := &place{app: a, https: h.HTTPS && !local && !h.Tunnel, cert: cmp.Or(h.Cert, host), local: local, tunnel: h.Tunnel, redirect: r.Redirect}
			if t.hosts[host] = to; to.https {
				t.certs[to.cert] = true
			}
		}
	}
	for _, b := range branches { // a name that leads nowhere itself has no paths
		if root := t.hosts[b.Host]; root != nil && root.redirect == nil {
			to, a := *root, *b.app
			a.path, a.strip = b.Path, b.Strip
			to.app, to.below = &a, nil
			root.below = append(root.below, &to)
			slices.SortStableFunc(root.below, func(x, y *place) int { return len(y.app.path) - len(x.app.path) })
		}
	}
	return t
}

// at is where a path of this name leads.
func (to *place) at(path string) *place {
	if to != nil && path != backPath { // there the visitors of the name itself come back from the company's sign-in
		for _, b := range to.below {
			if rest, ok := strings.CutPrefix(path, b.app.path); ok && (rest == "" || rest[0] == '/') {
				return b
			}
		}
	}
	return to
}

// folder is the part of a name whose cookies are for this app.
func (a *app) folder() string { return cmp.Or(a.path, "/") }

// back is where the visitors of this app come back to from the company's sign-in.
func (a *app) back() string { return a.path + backPath }

// inner is an address as the app sees it.
func (a *app) inner(u *url.URL) *url.URL {
	if !a.strip {
		return u
	}
	in := *u
	in.Path = cmp.Or(strings.TrimPrefix(u.Path, a.path), "/")
	raw, ok := strings.CutPrefix(u.RawPath, a.path)
	if in.RawPath = raw; !ok { // the path itself was written in another way
		in.RawPath = ""
	}
	return &in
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
	return p.find(p.table.Load(), host)
}

// find looks for a name of its own first, then for one with a star. A star never covers a name of the panel, because
// browsers would send the panel's cookies to the app.
func (p *Proxy) find(t *table, host string) *place {
	if t == nil {
		return nil
	}
	if to := t.hosts[host]; to != nil {
		return to
	}
	to := t.hosts[core.StarOf(host)]
	if to == nil || p.o.Own != nil && slices.ContainsFunc(p.o.Own(), func(own string) bool { return cleanHost(own) == host }) {
		return nil
	}
	return to
}

// wantsCert tells whether a host is one we get certificates for: nothing else ever reaches the authority.
func (p *Proxy) wantsCert(host string) bool { return p.certFor(host) != "" }

// certFor is the name on the certificate for a host, which is another one when names share it, or "".
func (p *Proxy) certFor(host string) string {
	if host == "" {
		return ""
	}
	if host == p.panelHost() || host == p.hookHost() || host == p.privateHost() || host == p.statusHost() {
		return host
	}
	t := p.table.Load()
	if t != nil && t.certs[host] {
		return host
	}
	if to := p.find(t, host); to != nil && to.https {
		return to.cert
	}
	return ""
}

// certHosts lists those hosts in alphabetical order.
func (p *Proxy) certHosts() []string {
	var out []string
	if t := p.table.Load(); t != nil {
		out = slices.Collect(maps.Keys(t.certs))
	}
	for _, h := range []string{p.panelHost(), p.hookHost(), p.privateHost(), p.statusHost()} {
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
	if core.IsStar(host) { // the authority accepts nothing else
		return kinds
	}
	if host != p.privateHost() {
		kinds = append(kinds, checkTLS)
	}
	if p.http.up.Load() && host != p.privateHost() {
		kinds = append(kinds, checkHTTP)
	}
	return kinds
}
