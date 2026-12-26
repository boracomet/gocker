package servers

import (
	"net/http"
	"net/netip"
	"strconv"

	"github.com/boracomet/gocker/internal/core"
)

// door is what guarded has to know besides the guard. Without a log nothing can be counted.
type door struct {
	app  string
	log  bool
	near []netip.Prefix // many people share these, so nobody is slowed down there
}

func (d door) of(r core.Route) door { d.app = r.AppID; return d }

// slowed answers visitors whom the broom gave a file of this kind, for as long as it lies there.
func (d door) slowed(kind, title, text string) object {
	no := []object{listed("open")}
	if len(d.near) > 0 {
		no = append(no, from(d.near))
	}
	begin := "/" + kind + "-" + d.app
	return object{"terminal": true,
		"match": []object{{"not": no, "file": object{"root": shelterDir + "/slow", "try_files": []string{begin + "-ip-{http.request.remote.host}", begin + "-net-" + varHome}}}},
		"handle": []object{{"handler": "static_response", "status_code": http.StatusTooManyRequests, "body": waitingPage(title, text),
			"headers": object{"Content-Type": []string{"text/html; charset=utf-8"}, "Cache-Control": []string{"no-store"}, "Retry-After": []string{"60"}}}}}
}

// guarded lets only those reach the handlers who may open the app. Caddy asks for the password in a window of the
// browser, with core.GuardUser as the name. It cannot count, so the log tells the broom who sends how much, who was
// stopped at the door and who gave a password there. It cannot ask for an account at the sign-in provider either, so an
// app that wants one stays closed here but for its open pages and the addresses that need none.
func guarded(g *core.Guard, handle []object, d door) []object {
	watch := d.log
	if g == nil || !g.Asks() && len(g.From) == 0 && len(g.Blocked) == 0 && (g.PerMinute == 0 || !watch) {
		return handle
	}
	var routes []object
	add := func(match object, handle []object) {
		route := object{"handle": handle, "terminal": true}
		if match != nil {
			route["match"] = []object{match}
		}
		routes = append(routes, route)
	}
	keptOut := []object{{"handler": "static_response", "status_code": http.StatusForbidden, "body": "This site is not open to your address.\n",
		"headers": object{"Cache-Control": []string{"no-store"}}}}
	if watch {
		keptOut = append([]object{noted(noteDoor)}, keptOut...)
	}
	needsAccount := []object{{"handler": "static_response", "status_code": http.StatusForbidden, "headers": object{"Cache-Control": []string{"no-store"}},
		"body": "This site asks for an account, and that does not work on this server. Its owner has to let visitors come through the machine of the panel.\n"}}
	if len(g.Blocked) > 0 {
		add(from(g.Blocked), keptOut)
	}
	if g.PerMinute > 0 && watch {
		routes = append(routes, object{"handle": []object{notedAs(noteLimit, d.app+" "+strconv.Itoa(g.PerMinute))}},
			d.slowed("m", "Too many requests from your address", "This site answers each visitor only a certain number of times per minute. Wait a minute and try again."))
	}
	if len(g.Open) > 0 { // some programs read /hooks/..;/admin as /admin
		add(object{"path": g.Open, "not": []object{{"path_regexp": object{"pattern": `[;\\]`}}}}, handle)
	}
	private := object{"handler": "headers", "response": object{"deferred": true, "add": object{"Cache-Control": []string{"private"}}}}
	inside := append([]object{private}, handle...)
	if len(g.From) > 0 {
		if !g.Asks() || g.Both {
			add(object{"not": []object{from(g.From)}}, keptOut)
		} else {
			add(from(g.From), inside)
		}
	}
	if g.Lock != nil {
		ask := object{"handler": "authentication", "providers": object{"http_basic": object{
			"accounts": []object{{"username": core.GuardUser, "password": g.Lock.Bcrypt}}, "realm": "Gocker", "hash_cache": object{}}}}
		forget := object{"handler": "headers", "request": object{"delete": []string{"Authorization"}}} // it was not meant for the app
		inside = append([]object{ask, forget}, inside...)
		if watch {
			mode := func(is ...string) object {
				return object{"header": object{"Sec-Fetch-Mode": append([]string{}, is...)}}
			}
			page := mode()
			page["not"] = []object{mode("navigate")}
			given := object{"Authorization": object{"pattern": "(?i)^basic "}}
			tired := d.slowed("t", "Too many wrong passwords", "For safety, no password is accepted from your address at the moment, not even the right one. Wait a minute and try again.")
			tired["match"].([]object)[0]["header_regexp"] = given
			inside = append([]object{noted(noteDoor), notedAs(noteLock, d.app), {"handler": "subroute", "routes": []object{
				{"match": []object{{"header_regexp": given}}, "handle": []object{noted(noteTried)}},
				{"match": []object{page}, "handle": []object{noted(notePage)}},
				tired,
			}}}, inside...)
		}
	}
	if g.People != nil {
		inside = needsAccount
	}
	add(nil, inside)
	return []object{{"handler": "subroute", "routes": routes}}
}

// from matches visitors who come from certain addresses.
func from(all []netip.Prefix) object {
	ranges := make([]string, len(all))
	for i, p := range all {
		ranges[i] = p.String()
	}
	return object{"remote_ip": object{"ranges": ranges}}
}
