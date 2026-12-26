package servers

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"html"
	"log/slog"
	"maps"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/runtime"
)

// A server that receives its visitors itself runs Caddy in a container (https://caddyserver.com). It gets the whole
// table of names at once and keeps it, so sites go on working while the panel is away or moves.

type object = map[string]any

// Apply implements core.Fronts.
func (s *Service) Apply(byServer map[string][]core.Route) {
	for _, v := range s.list() {
		v.mu.Lock()
		v.routes, v.routed = byServer[v.row.ID], true
		v.mu.Unlock()
		if s.design(v) {
			v.poke()
		}
	}
}

// design writes the configuration of a server anew and tells whether it is another one than before.
func (s *Service) design(v *server) bool {
	v.designing.Lock()
	defer v.designing.Unlock()
	email := ""
	if s.o.Email != nil {
		email = s.o.Email()
	}
	v.mu.Lock()
	routes, routed := v.routes, v.routed
	v.mu.Unlock()
	if !routed {
		return false
	}
	own := s.brought(routes)
	bare := frontConfig(routes, email, nil, own)
	config, watch, count := bare, false, s.Visits != nil
	var open []string
	if s.Shelter != nil && len(bare) > 0 {
		var apps []string
		for _, r := range routes {
			if r.Redirect == nil && !slices.Contains(apps, r.AppID) {
				apps = append(apps, r.AppID)
			}
		}
		shut := s.Shelter.Shelter(apps)
		shut.Lands, open = fitting(shut.Lands)
		shut.Count = count
		config, watch = frontConfig(routes, email, &shut, own), shut.Watch
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	v.shelter.open, v.shelter.watch, v.shelter.count, v.shelter.places = open, watch, count, places(routes)
	if v.want != nil && bytes.Equal(v.want, config) {
		return false
	}
	v.want, v.plain, v.retryAt = config, bare, time.Time{}
	return true
}

// publish hands a server its table when that has changed. Without names there is nothing to receive, and no container.
func (s *Service) publish(ctx context.Context, v *server) {
	v.mu.Lock()
	want, plain, ready := v.want, v.plain, v.online && v.engine.Available
	due := want != nil && ready && (!v.applied || v.bare || !bytes.Equal(v.have, want)) && !time.Now().Before(v.retryAt)
	v.mu.Unlock()
	if !due {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute) // the first time it is downloaded
	defer cancel()
	var err error
	bare := false
	if len(want) == 0 {
		err = v.front.RemoveFront(ctx)
	} else {
		err = v.front.Front(ctx, want)
		if err != nil && ctx.Err() == nil && !errors.Is(err, runtime.ErrFrontRefused) {
			err = v.front.Front(ctx, want) // the connection may have been cut in the middle
		}
		if errors.Is(err, runtime.ErrFrontRefused) && !bytes.Equal(plain, want) && ctx.Err() == nil {
			if v.front.Front(ctx, plain) == nil { // the sites are worth more than their protection
				slog.Warn("a server does not take the protection against attacks", "server", v.name(), "err", err)
				err, bare = nil, true
			}
		}
	}
	v.mu.Lock()
	why := core.Text{}
	if err != nil {
		slog.Warn("sites of a server not published", "server", v.row.Name, "err", err)
		why = message(err)
		v.retryAt = time.Now().Add(time.Minute)
	} else {
		v.have, v.applied, v.bare = want, true, bare
		if bare {
			v.retryAt = time.Now().Add(shelterRetry)
		}
		if len(want) == 0 {
			v.shelter.files = nil // they went with it
		}
	}
	v.frontErr = why
	event := v.missedFront(why)
	v.mu.Unlock()
	if event != nil && s.o.Notify != nil {
		s.o.Notify.Notify(ctx, *event)
	}
}

// frontConfig writes the table as a configuration for Caddy, empty when there is no name in it. shut is who does not get
// through, nil without any protection.
func frontConfig(routes []core.Route, email string, shut *core.Shut, with ...trust) []byte {
	var plain, secure []object
	var below []core.RouteHost // paths with an app of their own
	apart := map[string][]object{}
	log := shut != nil && (shut.Watch || shut.Count)
	var d door
	if log {
		d = door{log: true, near: shut.Near}
	}
	for _, r := range routes {
		var p, sec []string
		for _, h := range r.Hosts {
			if h.Path != "" {
				below = append(below, h)
				apart[h.Host+h.Path] = append(stripped(h), guarded(r.Guard, noticed(r, counted(r, handler(r), log)), d.of(r))...)
				continue
			}
			if h.HTTPS {
				sec = append(sec, h.Host)
			} else {
				p = append(p, h.Host)
			}
		}
		handle := guarded(r.Guard, noticed(r, counted(r, handler(r), log)), d.of(r))
		if len(p) > 0 {
			plain = append(plain, object{"match": []object{{"host": p}}, "handle": handle, "terminal": true})
		}
		if len(sec) > 0 {
			secure = append(secure, object{"match": []object{{"host": sec}}, "handle": handle, "terminal": true})
		}
	}
	if len(plain)+len(secure) == 0 {
		return []byte{}
	}
	// Each goes before those that are already there, so the longest one ends up first.
	slices.SortStableFunc(below, func(a, b core.RouteHost) int { return len(a.Path) - len(b.Path) })
	for _, h := range below {
		route := []object{{"match": []object{matchOf(h)}, "handle": apart[h.Host+h.Path], "terminal": true}}
		if h.HTTPS {
			secure = append(route, secure...)
		} else {
			plain = append(route, plain...)
		}
	}
	// Caddy puts its own redirects from http to https before the last route, which has no name.
	plain = append(plain, object{"handle": []object{{"handler": "static_response", "status_code": http.StatusNotFound, "body": "There is no site with this name here.\n"}}})
	if shut != nil {
		plain = append([]object{sheltered(*shut, routes, false)}, plain...)
		if len(secure) > 0 {
			secure = append([]object{sheltered(*shut, routes, true)}, secure...)
		}
	}
	servers := object{"plain": object{"listen": []string{":80"}, "routes": plain}}
	if len(secure) > 0 {
		servers["secure"] = object{"listen": []string{":443"}, "routes": secure}
	}
	apps := object{"http": object{"servers": servers}}
	var own trust
	if len(with) > 0 {
		own = with[0]
	}
	if part := own.config(email); len(part) > 0 {
		apps["tls"] = part
	}
	if len(own.pairs) > 0 && len(secure) > 0 {
		// Caddy gets none for the names of a certificate it was given. When those are all, only this switches https on.
		servers["secure"].(object)["tls_connection_policies"] = []object{{}}
	}
	config := object{"apps": apps}
	if log {
		for name, x := range servers {
			x.(object)["logs"] = object{"default_logger_name": name}
		}
		config["logging"] = object{"logs": visitLog}
	}
	raw, _ := json.Marshal(config) // strings and maps always work
	return raw
}

// matchOf finds the requests for a name, or for a path below it.
func matchOf(h core.RouteHost) object {
	m := object{"host": []string{h.Host}}
	if h.Path != "" { // the matcher for paths would take capital letters for small ones
		m["path_regexp"] = object{"pattern": "^" + regexp.QuoteMeta(h.Path) + "(/|$)"}
	}
	return m
}

// stripped takes the path away from an app that does not want to see it.
func stripped(h core.RouteHost) []object {
	if !h.Strip {
		return nil
	}
	return []object{{"handler": "rewrite", "strip_path_prefix": h.Path},
		{"handler": "headers", "request": object{"set": object{"X-Forwarded-Prefix": []string{h.Path}}}}}
}

// trust is what a server needs to know about certificates that it does not get from Let's Encrypt.
type trust struct {
	pairs     []core.KeptCert // certificates people brought along
	authority core.Authority
}

// brought collects that for the names of a server.
func (s *Service) brought(routes []core.Route) trust {
	var t trust
	if s.o.Authority != nil {
		// The web server there only believes what every computer believes, so an authority with a root of its own is not for it.
		if a := s.o.Authority(); a.Root == "" {
			t.authority = a
		}
	}
	for _, r := range routes {
		for _, h := range r.Hosts {
			if !h.HTTPS || s.o.Pair == nil {
				continue
			}
			if p := s.o.Pair(h.Host); p != nil && !slices.Contains(t.pairs, *p) {
				t.pairs = append(t.pairs, *p)
			}
		}
	}
	return t
}

func (t trust) config(email string) object {
	out := object{}
	if len(t.pairs) > 0 {
		var load []object
		for _, p := range t.pairs {
			load = append(load, object{"certificate": p.Chain, "key": p.Key})
		}
		out["certificates"] = object{"load_pem": load}
	}
	usual := object{"module": "acme"}
	if email != "" {
		usual["email"] = email
	}
	issuers := []object{usual}
	if t.authority.URL != "" {
		// Let's Encrypt stays behind it: the sites keep what they have from there, and an authority that takes an account
		// key only once has given it to the panel already.
		first := maps.Clone(usual)
		first["ca"] = t.authority.URL
		if t.authority.KeyID != "" {
			first["external_account"] = object{"key_id": t.authority.KeyID, "mac_key": t.authority.Key}
		}
		issuers = []object{first, usual}
	}
	if len(issuers) > 1 || email != "" {
		out["automation"] = object{"policies": []object{{"issuers": issuers}}}
	}
	return out
}

func handler(r core.Route) []object {
	switch {
	case r.Redirect != nil:
		to := escape(r.Redirect.Target)
		if r.Redirect.KeepPath {
			to = strings.TrimRight(to, "/") + "{http.request.uri}"
		}
		code := http.StatusTemporaryRedirect
		if r.Redirect.Permanent {
			code = http.StatusPermanentRedirect
		}
		return []object{{"handler": "static_response", "status_code": code, "headers": object{"Location": []string{to}}}}
	case r.Inside == "":
		return waiting(r)
	}
	out := []object{{"handler": "encode", "encodings": object{"gzip": object{}, "zstd": object{}}, "prefer": []string{"zstd", "gzip"}}}
	if r.NoIndex { // deferred: it counts whatever the app itself says
		out = append(out, object{"handler": "headers", "response": object{"deferred": true, "set": object{"X-Robots-Tag": []string{"noindex, nofollow"}}}})
	}
	to := object{"handler": "reverse_proxy", "upstreams": []object{{"dial": r.Inside}}}
	if n := len(r.InsideAlso); n > 0 { // a visitor stays with one copy, unless that one cannot be reached
		up := []object{{"dial": r.Inside}}
		for _, at := range r.InsideAlso {
			up = append(up, object{"dial": at})
		}
		to["upstreams"] = up
		to["load_balancing"] = object{"selection_policy": object{"policy": "ip_hash"}, "retries": n}
		to["health_checks"] = object{"passive": object{"fail_duration": "10s"}}
	}
	return append(out, to)
}

// counted writes into the log that a request got to its app. Whoever is stopped before is no visit, as on this machine.
func counted(r core.Route, handle []object, log bool) []object {
	if !log || r.Redirect != nil || r.Inside == "" {
		return handle
	}
	return append([]object{notedAs(noteApp, r.AppID)}, handle...)
}

// escape keeps Caddy from reading {…} in a text as a placeholder.
func escape(s string) string { return strings.ReplaceAll(s, "{", `\{`) }

// noticed shows the maintenance page instead of an app that is closed for work.
func noticed(r core.Route, handle []object) []object {
	if r.Notice == nil || !r.Notice.On {
		return handle
	}
	if len(r.Notice.From) == 0 {
		return waiting(r)
	}
	return []object{{"handler": "subroute", "routes": []object{
		{"match": []object{from(r.Notice.From)}, "handle": handle, "terminal": true},
		{"handle": waiting(r), "terminal": true},
	}}}
}

// waiting is a page for an app that cannot be opened now: in its owner's words, or with its name.
func waiting(r core.Route) []object {
	title, text := r.AppName, "This site is taking a break. Please try again soon."
	if r.Notice.Own() {
		title = "We will be right back"
		if r.Notice.Title != "" {
			title = r.Notice.Title
		}
		if r.Notice.Text != "" {
			text = r.Notice.Text
		}
	}
	return []object{{"handler": "static_response", "status_code": http.StatusServiceUnavailable, "body": escape(waitingPage(title, text)),
		"headers": object{"Content-Type": []string{"text/html; charset=utf-8"}, "Retry-After": []string{"30"}, "Cache-Control": []string{"no-store"}}}}
}

func waitingPage(title, text string) string {
	return `<!doctype html><meta charset="utf-8"><meta name="viewport" content="width=device-width"><title>` + html.EscapeString(title) + `</title>` +
		`<body style="font:16px/1.6 system-ui,sans-serif;display:grid;place-items:center;min-height:90vh;margin:0;color:#334">` +
		`<main style="text-align:center;padding:2rem;max-width:30rem;overflow-wrap:anywhere"><h1 style="font-size:1.4rem">` + html.EscapeString(title) + `</h1>` +
		`<p style="white-space:pre-line">` + html.EscapeString(text) + `</p></main>`
}

// frontView is what the page shows about the front.
type frontView struct {
	On      bool      `json:"on"`
	Problem core.Text `json:"problem"`
	Version string    `json:"version"` // of the web server there
	Stale   core.Text `json:"stale"`   // why it was not renewed
}

func (v *server) frontLocked() frontView {
	return frontView{On: v.applied && len(v.have) > 0, Problem: v.frontErr, Version: v.state.Version, Stale: v.stale}
}

// splitHost brings what a person typed as an address into one form: a name, an IP address, or one of them with a port.
func splitHost(in string, port int) (string, int) {
	in = strings.TrimSpace(in)
	if u, err := url.Parse(in); err == nil && u.Scheme == "ssh" && u.Host != "" {
		in = u.Host
	}
	if _, after, ok := strings.Cut(in, "@"); ok {
		in = after
	}
	if h, p, ok := strings.Cut(in, ":"); ok && !strings.Contains(p, ":") {
		if n, err := strconv.Atoi(p); err == nil {
			return h, n
		}
	}
	return strings.Trim(in, "[]"), port
}
