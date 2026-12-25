package servers

import (
	"net/netip"
	"strings"
	"testing"

	"github.com/boracomet/gocker/internal/core"
)

// Everything Caddy gets must keep out the same people as Gocker's own web server.
func TestFrontGuards(t *testing.T) {
	hosts := []core.RouteHost{{Host: "a.example.com"}}
	office := []netip.Prefix{netip.MustParsePrefix("198.51.100.0/24")}
	lock := &core.Lock{Bcrypt: "$2a$10$abc"}
	const (
		app    = `{"encodings":{"gzip":{},"zstd":{}},"handler":"encode","prefer":["zstd","gzip"]},{"handler":"reverse_proxy","upstreams":[{"dial":"in:80"}]}`
		alone  = `{"handler":"headers","response":{"add":{"Cache-Control":["private"]},"deferred":true}},` + app
		away   = `"handle":[{"body":"This site is not open to your address.\n","handler":"static_response","headers":{"Cache-Control":["no-store"]},"status_code":403}]`
		asks   = `{"handler":"authentication","providers":{"http_basic":{"accounts":[{"password":"$2a$10$abc","username":"guest"}],"hash_cache":{},"realm":"Gocker"}}},{"handler":"headers","request":{"delete":["Authorization"]}},`
		inside = `"match":[{"remote_ip":{"ranges":["198.51.100.0/24"]}}]`
	)
	for name, c := range map[string]struct {
		g    core.Guard
		want []string // the routes inside, in their order
	}{
		"only a limit": {core.Guard{PerMinute: 60}, nil},
		"password":     {core.Guard{Lock: lock}, []string{`{"handle":[` + asks + alone + `]`}},
		"addresses":    {core.Guard{From: office}, []string{`{` + away + `,"match":[{"not":[{"remote_ip":{"ranges":["198.51.100.0/24"]}}]}]`, `{"handle":[` + alone + `]`}},
		"one of them":  {core.Guard{From: office, Lock: lock}, []string{`{"handle":[` + alone + `],` + inside, `{"handle":[` + asks + alone + `]`}},
		// It cannot ask for one, so nobody it does not know comes in.
		"account":          {core.Guard{People: &core.People{}, Open: []string{"/health"}}, []string{`"path":["/health"]`, `{"handle":[{"body":"This site asks for an account`}},
		"account, inside":  {core.Guard{People: &core.People{}, From: office}, []string{`{"handle":[` + alone + `],` + inside, `{"handle":[{"body":"This site asks for an account`}},
		"both":             {core.Guard{From: office, Lock: lock, Both: true}, []string{`{` + away + `,"match":[{"not":[`, `{"handle":[` + asks + alone + `]`}},
		"blocked and open": {core.Guard{Blocked: office, Lock: lock, Open: []string{"/hooks/*"}}, []string{`{` + away + `,` + inside, `{"handle":[` + app + `],"match":[{"not":[{"path_regexp":{"pattern":"[;\\\\]"}}],"path":["/hooks/*"]}]`, `{"handle":[` + asks + alone + `]`}},
	} {
		s := string(frontConfig([]core.Route{{AppID: "a", Inside: "in:80", Hosts: hosts, Guard: &c.g}}, "", nil))
		if c.want == nil {
			if strings.Contains(s, "subroute") {
				t.Errorf("%s: %s", name, s)
			}
			continue
		}
		at := strings.Index(s, `"handler":"subroute","routes":[`)
		for _, want := range c.want {
			i := strings.Index(s[max(at, 0):], want)
			if at < 0 || i < 0 {
				t.Errorf("%s: %s is missing or too early in %s", name, want, s)
				break
			}
			at += i + 1
		}
		if n := strings.Count(s, `"terminal":true`); n != len(c.want)+1 {
			t.Errorf("%s: %d routes in %s", name, n, s)
		}
	}
}

func TestFrontMaintenance(t *testing.T) {
	config := func(inside string, n *core.Notice, g *core.Guard) string {
		return string(frontConfig([]core.Route{{AppID: "a", AppName: "Shop", Inside: inside, Hosts: []core.RouteHost{{Host: "a.example.com"}}, Notice: n, Guard: g}}, "", nil))
	}
	own := core.Notice{On: true, Title: "Back <soon>", Text: "At {6} pm"}
	const page, app = `"status_code":503`, `"handler":"reverse_proxy"`
	s := config("in:80", &own, nil)
	if strings.Contains(s, app) || !strings.Contains(s, page) || !strings.Contains(s, `Back \u0026lt;soon`) || !strings.Contains(s, `At \\{6} pm`) || strings.Contains(s, "Shop") {
		t.Errorf("%s", s)
	}
	own.From = []netip.Prefix{netip.MustParsePrefix("198.51.100.0/24")}
	s = config("in:80", &own, nil)
	if a, b, c := strings.Index(s, `"ranges":["198.51.100.0/24"]`), strings.Index(s, app), strings.Index(s, page); b < 0 || a < b || c < a {
		t.Errorf("whoever works on it comes first: %s", s)
	}
	if s := config("in:80", &own, &core.Guard{Lock: &core.Lock{Bcrypt: "$2a$10$abc"}}); strings.Index(s, "http_basic") < 0 || strings.Index(s, "http_basic") > strings.Index(s, page) {
		t.Errorf("the password comes first: %s", s)
	}
	own.On = false
	if s := config("in:80", &own, nil); strings.Contains(s, page) {
		t.Errorf("not switched on: %s", s)
	}
	if s := config("", &own, nil); !strings.Contains(s, page) || !strings.Contains(s, "At ") {
		t.Errorf("stopped, in the owner's words: %s", s)
	}
	if s := config("", nil, nil); !strings.Contains(s, "Shop") || !strings.Contains(s, "taking a break") {
		t.Errorf("stopped: %s", s)
	}
}
