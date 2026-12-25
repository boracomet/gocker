package servers

import (
	"net/http"
	"net/netip"

	"github.com/boracomet/gocker/internal/core"
)

// guarded lets only those reach the handlers who may open the app. Caddy asks for the password in a window of the
// browser, with core.GuardUser as the name, and cannot count requests: Guard.PerMinute does not work here. With watch the
// log tells who was stopped at the door and who gave a password there. It cannot ask for an account at the sign-in provider
// either, so an app that wants one stays closed here but for its open pages and the addresses that need none.
func guarded(g *core.Guard, handle []object, watch bool) []object {
	if g == nil || !g.Asks() && len(g.From) == 0 && len(g.Blocked) == 0 {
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
			inside = append([]object{noted(noteDoor), {"handler": "subroute", "routes": []object{
				{"match": []object{{"header_regexp": object{"Authorization": object{"pattern": "(?i)^basic "}}}}, "handle": []object{noted(noteTried)}},
				{"match": []object{page}, "handle": []object{noted(notePage)}},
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
