package servers

import (
	"bytes"
	"context"
	"encoding/json"
	"html"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/boracomet/gocker/internal/core"
)

// A server that receives its visitors itself runs Caddy in a container (https://caddyserver.com). It gets the whole
// table of names at once and keeps it, so sites go on working while the panel is away or moves.

type object = map[string]any

// Apply implements core.Fronts.
func (s *Service) Apply(byServer map[string][]core.Route) {
	email := ""
	if s.o.Email != nil {
		email = s.o.Email()
	}
	for _, v := range s.list() {
		v.mu.Lock()
		config := frontConfig(byServer[v.row.ID], email)
		changed := v.want == nil || !bytes.Equal(v.want, config)
		if changed {
			v.want, v.retryAt = config, time.Time{}
		}
		v.mu.Unlock()
		if changed {
			v.poke()
		}
	}
}

// publish hands a server its table when that has changed. Without names there is nothing to receive, and no container.
func (s *Service) publish(ctx context.Context, v *server) {
	v.mu.Lock()
	want, ready := v.want, v.online && v.engine.Available
	due := want != nil && ready && (!v.applied || !bytes.Equal(v.have, want)) && !time.Now().Before(v.retryAt)
	v.mu.Unlock()
	if !due {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute) // the first time it is downloaded
	defer cancel()
	var err error
	if len(want) == 0 {
		err = v.drv.RemoveFront(ctx)
	} else {
		err = v.drv.Front(ctx, want)
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	if err != nil {
		slog.Warn("sites of a server not published", "server", v.row.Name, "err", err)
		v.frontErr, v.retryAt = message(err), time.Now().Add(time.Minute)
		return
	}
	v.have, v.applied, v.frontErr = want, true, core.Text{}
}

// frontConfig writes the table as a configuration for Caddy, empty when there is no name in it.
func frontConfig(routes []core.Route, email string) []byte {
	var plain, secure []object
	for _, r := range routes {
		var p, sec []string
		for _, h := range r.Hosts {
			if h.HTTPS {
				sec = append(sec, h.Host)
			} else {
				p = append(p, h.Host)
			}
		}
		handle := guarded(r.Guard, noticed(r, handler(r)))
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
	// Caddy puts its own redirects from http to https before the last route, which has no name.
	plain = append(plain, object{"handle": []object{{"handler": "static_response", "status_code": http.StatusNotFound, "body": "There is no site with this name here.\n"}}})
	servers := object{"plain": object{"listen": []string{":80"}, "routes": plain}}
	if len(secure) > 0 {
		servers["secure"] = object{"listen": []string{":443"}, "routes": secure}
	}
	apps := object{"http": object{"servers": servers}}
	if email != "" {
		apps["tls"] = object{"automation": object{"policies": []object{{"issuers": []object{{"module": "acme", "email": email}}}}}}
	}
	raw, _ := json.Marshal(object{"apps": apps}) // strings and maps always work
	return raw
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
}

func (v *server) frontLocked() frontView {
	return frontView{On: v.applied && len(v.have) > 0, Problem: v.frontErr}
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
