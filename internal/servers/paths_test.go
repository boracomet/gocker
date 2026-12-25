package servers

import (
	"testing"

	"github.com/boracomet/gocker/internal/core"
)

// A path of a name leads to an app of its own, which has its own rules about who gets in.
func TestPathsOfAName(t *testing.T) {
	routes := []core.Route{
		{AppID: "api", AppName: "API", Inside: "api:80", Hosts: []core.RouteHost{{Host: "shop.example.com", HTTPS: true, Path: "/api", Strip: true}}},
		{AppID: "new", AppName: "New", Inside: "new:80", Hosts: []core.RouteHost{{Host: "shop.example.com", HTTPS: true, Path: "/api/v2"}}},
		{AppID: "a", AppName: "Shop", Inside: "shop:80", Hosts: []core.RouteHost{{Host: "shop.example.com", HTTPS: true}}},
	}
	shut := core.Shut{Lands: []core.Lands{{Apps: []string{"a"}, Nets: nets("5.0.0.0/8")}, {Apps: []string{"api"}, Nets: nets("6.0.0.0/8")}}}
	all := routesOf(t, frontConfig(routes, "", &shut), "secure")
	for _, x := range []struct {
		addr, path string
		want       int
		at, sees   string
	}{
		{"203.0.113.1", "/", 200, "shop:80", "/"},
		{"203.0.113.1", "/apiary", 200, "shop:80", "/apiary"},
		{"203.0.113.1", "/API", 200, "shop:80", "/API"},
		{"203.0.113.1", "/api", 200, "api:80", ""},
		{"203.0.113.1", "/api/users", 200, "api:80", "/users"},
		{"203.0.113.1", "/api/v2/users", 200, "new:80", "/api/v2/users"},
		{"5.1.1.1", "/", 403, "", "/"},
		{"5.1.1.1", "/api/users", 200, "api:80", "/users"},
		{"6.1.1.1", "/", 200, "shop:80", "/"},
		{"6.1.1.1", "/api/users", 403, "", "/api/users"},
	} {
		v := &visitor{host: "shop.example.com", addr: x.addr, path: x.path, files: map[string]bool{}, vars: map[string]string{}}
		if got := v.walk(all); got != x.want || v.at != x.at || v.path != x.sees {
			t.Errorf("%s from %s: %d at %q, which sees %q", x.path, x.addr, got, v.at, v.path)
		}
	}
	seen := places(routes)
	for uri, app := range map[string]string{"/": "a", "/apiary?x=/api": "a", "/api?x": "api", "/api/v2": "new"} {
		if p, _ := find(seen, "shop.example.com"); p.at(uri).app != app {
			t.Errorf("%s counts for %q", uri, p.at(uri).app)
		}
	}
}
