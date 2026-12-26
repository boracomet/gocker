package servers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/boracomet/gocker/internal/core"
	gruntime "github.com/boracomet/gocker/internal/runtime"
)

func nets(all ...string) []netip.Prefix {
	out := make([]netip.Prefix, len(all))
	for i, s := range all {
		out[i] = netip.MustParsePrefix(s)
	}
	return out
}

// fakeFront is a web server whose container is a folder here.
type fakeFront struct {
	t   *testing.T
	dir string

	mu       sync.Mutex
	configs  []string
	refuse   func(config string) error
	state    gruntime.FrontState
	told     []string
	broken   bool
	renewals int
	renewed  bool
	renewErr error
	listener func(ctx context.Context, s core.ExecSpec) (int, error)
}

func (f *fakeFront) Front(_ context.Context, config []byte) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.refuse != nil {
		if err := f.refuse(string(config)); err != nil {
			return err
		}
	}
	f.configs = append(f.configs, string(config))
	return nil
}

func (f *fakeFront) RemoveFront(context.Context) error { return nil }

func (f *fakeFront) RenewFront(context.Context) (bool, error) {
	f.renewals++
	return f.renewed, f.renewErr
}

func (f *fakeFront) FrontState(context.Context) (gruntime.FrontState, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.state, nil
}

func (f *fakeFront) InFront(ctx context.Context, s core.ExecSpec) (int, error) {
	f.mu.Lock()
	broken, listener := f.broken, f.listener
	f.mu.Unlock()
	if broken {
		return 0, errors.New("away")
	}
	if s.Cmd[2] == eyeScript {
		if listener == nil {
			<-ctx.Done()
			return 0, ctx.Err()
		}
		return listener(ctx, s)
	}
	args := slices.Clone(s.Cmd[1:])
	args[3], args[4], args[7] = filepath.Join(f.dir, "gocker"), filepath.Join(f.dir, "gocker-visits"), f.dir
	if _, err := os.Stat(filepath.Join(f.dir, "gocker.json")); err != nil {
		must(f.t, os.WriteFile(filepath.Join(f.dir, "gocker.json"), nil, 0o600))
	}
	c := exec.CommandContext(ctx, s.Cmd[0], args...)
	c.Stdin, c.Stdout, c.Stderr = s.Stdin, s.Stdout, s.Stderr
	f.mu.Lock()
	f.told = append(f.told, args[6])
	f.mu.Unlock()
	err := c.Run()
	var ended *exec.ExitError
	if errors.As(err, &ended) {
		return ended.ExitCode(), nil
	}
	return 0, err
}

func (f *fakeFront) names(folder string) []string {
	var out []string
	list, _ := os.ReadDir(filepath.Join(f.dir, "gocker", folder))
	for _, e := range list {
		out = append(out, e.Name())
	}
	return out
}

func newFakeFront(t *testing.T) *fakeFront {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the web server's container is Linux")
	}
	f := &fakeFront{t: t, dir: t.TempDir()}
	t.Cleanup(func() {
		raw, _ := os.ReadFile(filepath.Join(f.dir, "gocker", "broom"))
		if pid, err := strconv.Atoi(strings.TrimSpace(string(raw))); err == nil {
			_ = exec.Command("pkill", "-P", strconv.Itoa(pid)).Run()
			if p, err := os.FindProcess(pid); err == nil {
				_ = p.Kill()
			}
		}
	})
	return f
}

// fakeShield says what a test wants.
type fakeShield struct {
	mu   sync.Mutex
	shut core.Shut
	out  core.Out
	seen []core.Watched
}

func (f *fakeShield) Shelter([]string) core.Shut { f.mu.Lock(); defer f.mu.Unlock(); return f.shut }
func (f *fakeShield) Out() core.Out              { f.mu.Lock(); defer f.mu.Unlock(); return f.out }
func (f *fakeShield) Watched(w core.Watched) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.seen = append(f.seen, w)
}

var shopRoutes = []core.Route{
	{AppID: "a", AppName: "Shop", Inside: "in:80", Hosts: []core.RouteHost{{Host: "shop.example.com", HTTPS: true}, {Host: "old.example.com"}}},
	{AppID: "b", AppName: "Blog", Inside: "in:81", Hosts: []core.RouteHost{{Host: "blog.example.com"}}},
	{Hosts: []core.RouteHost{{Host: "www.example.com", HTTPS: true}}, Redirect: &core.Redirect{Target: "https://shop.example.com/"}},
}

// visitor asks as much of Caddy's matchers and routes as the shelter uses, read from its documentation.
type visitor struct {
	host, addr string
	files      map[string]bool
	header     map[string]string
	notes      map[string]any // in the log
	vars       map[string]string
	checks     int
	path       string // what was asked for, and then what the app gets to see
	at         string // the app that answered
}

func (v *visitor) text(s string) string {
	return strings.NewReplacer("{http.request.remote.host}", v.addr, varHome, v.vars[varHome]).Replace(s)
}

func strs(x any) []string {
	var out []string
	for _, s := range x.([]any) {
		out = append(out, s.(string))
	}
	return out
}

func (v *visitor) fits(set map[string]any) bool {
	for kind, x := range set {
		ok := false
		switch kind {
		case "host":
			ok = slices.Contains(strs(x), v.host)
		case "path_regexp":
			ok = regexp.MustCompile(x.(map[string]any)["pattern"].(string)).MatchString(v.path)
		case "remote_ip":
			for _, r := range strs(x.(map[string]any)["ranges"]) {
				v.checks++
				if netip.MustParsePrefix(r).Contains(netip.MustParseAddr(v.addr)) {
					ok = true
					break
				}
			}
		case "file":
			m := x.(map[string]any)
			for _, f := range strs(m["try_files"]) {
				ok = ok || v.files[strings.TrimPrefix(m["root"].(string), shelterDir+"/")+v.text(f)]
			}
		case "header":
			for k, want := range x.(map[string]any) {
				has, there := v.header[k]
				ok = there == (want != nil) && (want == nil || len(want.([]any)) == 0 || slices.Contains(strs(want), has))
			}
		case "header_regexp":
			for k, re := range x.(map[string]any) {
				ok = regexp.MustCompile(re.(map[string]any)["pattern"].(string)).MatchString(v.header[k])
			}
		case "vars":
			for k, want := range x.(map[string]any) {
				ok = slices.Contains(strs(want), v.vars[k])
			}
		case "not":
			ok = !slices.ContainsFunc(x.([]any), func(s any) bool { return v.fits(s.(map[string]any)) })
		default:
			panic(kind)
		}
		if !ok {
			return false
		}
	}
	return true
}

// walk returns the status of the answer, 0 when nobody answered.
func (v *visitor) walk(routes []any) int {
	for _, x := range routes {
		r := x.(map[string]any)
		if sets, ok := r["match"]; ok && !slices.ContainsFunc(sets.([]any), func(s any) bool { return v.fits(s.(map[string]any)) }) {
			continue
		}
		for _, y := range r["handle"].([]any) {
			switch h := y.(map[string]any); h["handler"] {
			case "subroute":
				if code := v.walk(h["routes"].([]any)); code != 0 {
					return code
				}
			case "vars":
				for k, val := range h {
					if s, ok := val.(string); ok && k != "handler" {
						v.vars[k] = s
					}
				}
			case "map":
				for _, m := range h["mappings"].([]any) {
					re := regexp.MustCompile(m.(map[string]any)["input_regexp"].(string))
					if at := re.FindStringSubmatchIndex(v.addr); at != nil {
						v.vars[varHome] = string(re.ExpandString(nil, strs(m.(map[string]any)["outputs"])[0], v.addr, at))
						break
					}
				}
			case "log_append":
				v.notes[h["key"].(string)] = h["value"]
			case "authentication":
				return 401
			case "static_response":
				return int(h["status_code"].(float64))
			case "rewrite":
				v.path = strings.TrimPrefix(v.path, h["strip_path_prefix"].(string))
			case "reverse_proxy":
				v.at = h["upstreams"].([]any)[0].(map[string]any)["dial"].(string)
				return 200
			}
		}
	}
	return 0
}

func ask(t *testing.T, config []byte, server, host, addr string, files map[string]string) (int, int) {
	t.Helper()
	return askRoutes(routesOf(t, config, server), host, addr, files)
}

func routesOf(t *testing.T, config []byte, server string) []any {
	t.Helper()
	var c struct {
		Apps struct {
			HTTP struct {
				Servers map[string]struct{ Routes []any }
			}
		}
	}
	must(t, json.Unmarshal(config, &c))
	return c.Apps.HTTP.Servers[server].Routes
}

func askRoutes(routes []any, host, addr string, files map[string]string) (int, int) {
	v := &visitor{host: host, addr: addr, files: map[string]bool{}, vars: map[string]string{}}
	for f := range files {
		v.files[f] = true
	}
	return v.walk(routes), v.checks
}

func TestShelterRules(t *testing.T) {
	shut := core.Shut{Always: nets("198.51.100.7/32"), Near: nets("10.0.0.0/8"), Nets: nets("198.51.100.0/24", "2001:db8:66::/48"), Lands: []core.Lands{
		{Apps: []string{"a"}, Nets: nets("5.0.0.0/8", "2a01::/16")},
		{Apps: []string{"b"}, Only: true, Nets: nets("5.0.0.0/8")},
	}}
	now := time.Now()
	have, _ := filesFor(core.Out{Banned: []core.Ending{{Home: nets("203.0.113.9/32")[0]}, {Home: nets("2001:db8:1:2::/64")[0], Until: now.Add(time.Hour)}, {Home: nets("203.0.113.10/32")[0], Until: now}},
		Known: nets("5.5.5.5/32")}, nil, now)
	config := frontConfig(shopRoutes, "", &shut)
	for _, x := range []struct {
		host, addr string
		want       int
		why        string
	}{
		{"shop.example.com", "203.0.113.1", 200, "anybody"},
		{"shop.example.com", "203.0.113.9", 403, "a ban"},
		{"nobody.example.com", "203.0.113.9", 403, "a ban at an unknown name"},
		{"shop.example.com", "203.0.113.10", 200, "a ban that is over"},
		{"shop.example.com", "2001:db8:1:2:9:9:9:9", 403, "the home of a ban"},
		{"shop.example.com", "2001:db8:1:3::1", 200, "the neighbour of that home"},
		{"shop.example.com", "198.51.100.8", 403, "a network"},
		{"shop.example.com", "2001:db8:66:7::1", 403, "a network of IPv6"},
		{"shop.example.com", "2001:db8:67::1", 200, "the network beside it"},
		{"shop.example.com", "198.51.100.7", 200, "always let in"},
		{"shop.example.com", "5.1.2.3", 403, "a closed country"},
		{"shop.example.com", "2a01:4f8::1", 403, "a closed country over IPv6"},
		{"shop.example.com", "5.5.5.5", 200, "somebody who is signed in to the panel"},
		{"blog.example.com", "5.1.2.3", 200, "the only open country"},
		{"blog.example.com", "203.0.113.1", 403, "another country than the open one"},
		{"blog.example.com", "2a01:4f8::1", 403, "another one over IPv6"},
		{"blog.example.com", "10.1.2.3", 200, "the local network"},
		{"blog.example.com", "198.51.100.7", 200, "always let in, from any country"},
	} {
		server := "plain"
		if x.host == "shop.example.com" {
			server = "secure"
		}
		if x.host == "nobody.example.com" && x.want == 200 {
			x.want = 404
		}
		if got, _ := ask(t, config, server, x.host, x.addr, have); got != x.want {
			t.Errorf("%s (%s at %s): %d, want %d", x.why, x.addr, x.host, got, x.want)
		}
	}
	if code, _ := ask(t, config, "plain", "nobody.example.com", "203.0.113.1", have); code != 404 {
		t.Errorf("an unknown name: %d", code)
	}
	if strings.Contains(string(frontConfig(shopRoutes, "", nil)), "gocker_") {
		t.Error("without protection nothing of it is there")
	}
	if len(frontConfig(nil, "", &shut)) != 0 {
		t.Error("without sites there is nothing to protect")
	}
}

// However many networks a country has, an address is compared with few of them, and the right one is found.
func TestShelterManyNetworks(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2))
	var list []netip.Prefix
	in := map[netip.Addr]bool{}
	for a := uint32(1 << 24); a < 200<<24; a += 256 << r.IntN(9) {
		if len(list) < 15000 && r.IntN(4) == 0 {
			p := netip.PrefixFrom(netip.AddrFrom4([4]byte{byte(a >> 24), byte(a >> 16), byte(a >> 8), 0}), 24+r.IntN(3))
			list = append(list, p)
			in[p.Addr()] = true
		}
	}
	for i := range 5000 {
		list = append(list, netip.PrefixFrom(netip.AddrFrom16([16]byte{0x2a, byte(i >> 8), byte(i), 7}), 32+i%16))
	}
	slices.SortFunc(list, netip.Prefix.Compare)
	config := frontConfig(shopRoutes, "", &core.Shut{Lands: []core.Lands{{Apps: []string{"b"}, Nets: list}}})
	if len(config) > 60*len(list) {
		t.Errorf("%d networks make %d bytes", len(list), len(config))
	}
	t.Logf("%d networks make %d bytes", len(list), len(config))
	routes, worst := routesOf(t, config, "plain"), 0
	for range 60 {
		p := list[r.IntN(len(list))]
		code, n := askRoutes(routes, "blog.example.com", p.Addr().String(), nil)
		if worst = max(worst, n); code != 403 {
			t.Errorf("%s is not found", p)
		}
		if a := p.Addr().Next(); p.Addr().Is4() && !in[a] {
			if code, _ := askRoutes(routes, "blog.example.com", netip.AddrFrom4([4]byte{230, 1, 2, 3}).String(), nil); code != 200 {
				t.Errorf("a stranger: %d", code)
			}
		}
	}
	if worst > 300 {
		t.Errorf("one visitor is compared %d times", worst)
	}

	big := make([]netip.Prefix, maxLands)
	for i := range big {
		big[i] = netip.PrefixFrom(netip.AddrFrom4([4]byte{20, byte(i >> 16), byte(i >> 8), byte(i)}), 32)
	}
	lands, open := fitting([]core.Lands{{Apps: []string{"a"}, Nets: big}, {Apps: []string{"b"}, Nets: list[:10]}})
	if !slices.Equal(open, []string{"a"}) || len(lands) != 1 || lands[0].Apps[0] != "b" {
		t.Errorf("what does not fit is named, and the small rule stays: %v", open)
	}

	// Whoever types in a whole list of networks makes nobody wait either.
	routes = routesOf(t, frontConfig(shopRoutes, "", &core.Shut{Nets: list}), "plain")
	for _, p := range list[:50] {
		if code, n := askRoutes(routes, "blog.example.com", p.Addr().String(), nil); code != 403 || n > 300 {
			t.Errorf("%s: %d after %d", p, code, n)
		}
	}
	// A name with https needs its list only on the port for https.
	if raw := frontConfig(shopRoutes, "", &core.Shut{Lands: []core.Lands{{Apps: []string{"b"}, Nets: list}}}); len(raw) > len(config)+1000 || strings.Contains(string(mustJSON(routesOf(t, raw, "secure"))), varLand) {
		t.Error("the list is there twice")
	}
}

// Whatever Caddy calls an address, its home is found by the names the panel gives it.
func TestShelterHomes(t *testing.T) {
	r := rand.New(rand.NewPCG(3, 4))
	for range 20000 {
		b := [16]byte{0x20, 0x01}
		for i := 2; i < 16; i += 2 {
			if r.IntN(2) == 0 {
				b[i], b[i+1] = byte(r.IntN(3)), byte(1+r.IntN(200))
			}
		}
		a := net.IP(b[:]).String()
		v := &visitor{addr: a, vars: map[string]string{}}
		raw, _ := json.Marshal([]object{{"handle": []object{homes}}})
		var routes []any
		must(t, json.Unmarshal(raw, &routes))
		v.walk(routes)
		if names := fileNames(homeOf(netip.AddrFrom16(b))); !slices.Contains(names, "net-"+v.vars[varHome]) {
			t.Fatalf("%s is called %q, its files are %v", a, v.vars[varHome], names)
		}
		other := b
		other[7] ^= 1
		if slices.Contains(fileNames(homeOf(netip.AddrFrom16(other))), "net-"+v.vars[varHome]) {
			t.Fatalf("%s is shut out with its neighbour", a)
		}
	}
}

func TestTellScript(t *testing.T) {
	w, f := newWorld(t), newFakeFront(t)
	v := &server{front: f}
	ctx := t.Context()
	past, soon := time.Now().Add(-time.Hour).UTC().Format(touchAt), time.Now().Add(time.Hour).UTC().Format(touchAt)
	if err := v.tellFiles(ctx, "", "", ""); !errors.Is(err, errRestarted) {
		t.Errorf("a container that knows nothing yet: %v", err)
	}
	must(t, v.tellFiles(ctx, "+ "+forever+" shut/ip-1.2.3.4 open/ip-5.5.5.5\n+ "+soon+" shut/net-2001:db8:1:2\n+ "+past+" shut/ip-9.9.9.9\n", "all", w.s.broom()))
	for end := time.Now().Add(30 * time.Second); slices.Contains(f.names("shut"), "ip-9.9.9.9"); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("a ban that is over does not end")
		}
	}
	if got := f.names("shut"); !slices.Equal(got, []string{"ip-1.2.3.4", "net-2001:db8:1:2"}) {
		t.Errorf("%v", got)
	}
	broom, err := os.ReadFile(filepath.Join(f.dir, "gocker", "broom"))
	must(t, err)
	must(t, v.tellFiles(ctx, "- shut/ip-1.2.3.4 shut/ip-7.7.7.7\n+ "+past+" shut/ip-9.9.9.9\n", "", w.s.broom()))
	if got := f.names("shut"); !slices.Equal(got, []string{"ip-9.9.9.9", "net-2001:db8:1:2"}) {
		t.Errorf("%v", got)
	}
	if again, _ := os.ReadFile(filepath.Join(f.dir, "gocker", "broom")); string(again) != string(broom) {
		t.Errorf("one of these is enough: %s %s", broom, again)
	}
	// What it does every minute, once.
	sweep := `cd "$1" && log=$2 && ` + broomScript[strings.Index(broomScript, "touch now"):strings.Index(broomScript, "  find new")] +
		broomScript[strings.Index(broomScript, `    if [ -s "$log" ]`):strings.Index(broomScript, "    sleep 60")]
	log := filepath.Join(f.dir, "gocker-visits")
	must(t, os.WriteFile(log, []byte("somebody\n"), 0o600))
	if out, err := exec.Command("sh", "-c", sweep, "sh", filepath.Join(f.dir, "gocker"), log).CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	if got := f.names("shut"); !slices.Equal(got, []string{"net-2001:db8:1:2"}) {
		t.Errorf("only the ban that is over ends: %v", got)
	}
	if i, err := os.Stat(log); err != nil || i.Size() != 0 {
		t.Errorf("nobody's address stays: %v %v", i, err)
	}
}

func TestDifference(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	var out core.Out
	for i := range maxFar + 3 {
		out.Banned = append(out.Banned, core.Ending{Home: netip.PrefixFrom(netip.AddrFrom4([4]byte{20, byte(i >> 16), byte(i >> 8), byte(i)}), 32)})
	}
	all, left := filesFor(out, nil, now)
	if len(all) != maxFar || left != 3 {
		t.Errorf("%d files, %d left", len(all), left)
	}
	text := difference(nil, all)
	if n := strings.Count(text, "\n"); n != maxFar/50 {
		t.Errorf("%d lines", n)
	}
	if got := difference(map[string]string{"shut/a": "1", "shut/b": "1", "shut/c": "1"}, map[string]string{"shut/a": "1", "shut/b": "2", "shut/d": "2"}); got != "- shut/c\n+ 2 shut/b shut/d\n" {
		t.Errorf("%q", got)
	}
}

// sheltering is a server that is on, with sites and a shield.
func sheltering(t *testing.T) (*world, *server, *fakeFront, *fakeShield) {
	t.Helper()
	w, f, shield := newWorld(t), newFakeFront(t), &fakeShield{shut: core.Shut{Watch: true}}
	w.s.Shelter = shield
	v := w.s.add(Row{ID: "srv_1", Name: "Far", Host: "127.0.0.1", Port: 1, User: "root", Direct: true})
	v.front, v.online, v.engine.Available = f, true, true
	w.s.Apply(map[string][]core.Route{"srv_1": shopRoutes})
	return w, v, f, shield
}

func TestBansReachOtherServers(t *testing.T) {
	w, v, f, shield := sheltering(t)
	ctx := t.Context()
	w.s.publish(ctx, v)
	w.s.tell(ctx, v)
	if got := w.s.Sheltered(); len(got) != 1 || !got[0].On || got[0].Name != "Far" {
		t.Fatalf("%+v", got)
	}
	shield.out.Banned = []core.Ending{{Home: nets("203.0.113.9/32")[0], Until: time.Now().Add(time.Hour)}}
	w.s.Spread(false)
	w.s.tell(ctx, v)
	if got := f.names("shut"); !slices.Equal(got, []string{"ip-203.0.113.9"}) {
		t.Fatalf("%v", got)
	}
	if len(f.configs) != 1 {
		t.Errorf("a ban is no reason for a new configuration: %d", len(f.configs))
	}
	shield.out.Banned = nil
	w.s.Spread(false)
	w.s.tell(ctx, v)
	if got := f.names("shut"); len(got) != 0 {
		t.Errorf("%v", got)
	}
	n := len(f.told)
	w.s.tell(ctx, v)
	if len(f.told) != n {
		t.Error("nothing changed, so nothing is told")
	}

	// The container started again and forgot everybody.
	must(t, os.RemoveAll(filepath.Join(f.dir, "gocker", "shut")))
	shield.out.Banned = []core.Ending{{Home: nets("203.0.113.9/32")[0]}, {Home: nets("203.0.113.8/32")[0]}}
	w.s.Spread(false)
	w.s.tell(ctx, v)
	v.shelter.next = time.Time{} // the pause is over
	w.s.tell(ctx, v)
	if got := f.names("shut"); len(got) != 2 {
		t.Errorf("%v", got)
	}

	v.online, v.missed = false, 1
	if got := w.s.Sheltered(); got[0].On || !strings.Contains(got[0].Problem.EN, "cannot reach") {
		t.Errorf("a new ban does not arrive there: %+v", got)
	}
	v.online, v.missed = true, 0
	shield.shut.Nets = nets("198.51.100.0/24")
	w.s.Spread(true)
	if got := w.s.Sheltered(); got[0].On {
		t.Errorf("the new rules are not there yet: %+v", got)
	}
	w.s.publish(ctx, v)
	if got := w.s.Sheltered(); !got[0].On {
		t.Errorf("%+v", got)
	}

	// Without sites the container goes, and the next one knows nobody.
	w.s.Apply(map[string][]core.Route{})
	w.s.publish(ctx, v)
	must(t, os.RemoveAll(filepath.Join(f.dir, "gocker", "shut")))
	w.s.Apply(map[string][]core.Route{"srv_1": shopRoutes})
	w.s.publish(ctx, v)
	w.s.tell(ctx, v)
	if got := f.names("shut"); len(got) != 2 {
		t.Errorf("%v", got)
	}

	f.broken = true
	shield.out.Banned = nil
	w.s.Spread(false)
	w.s.tell(ctx, v)
	if got := w.s.Sheltered(); got[0].On || got[0].Problem.EN == "" {
		t.Errorf("people have to know: %+v", got)
	}
}

// Sites are worth more than their protection.
func TestShelterRefused(t *testing.T) {
	w, v, f, _ := sheltering(t)
	f.refuse = func(config string) error {
		if strings.Contains(config, shelterDir) {
			return fmt.Errorf("%w: unknown module", gruntime.ErrFrontRefused)
		}
		return nil
	}
	w.s.publish(t.Context(), v)
	w.s.tell(t.Context(), v)
	if len(f.configs) != 1 || strings.Contains(f.configs[0], "gocker") || !v.view(0).Front.On || v.frontErr.EN != "" {
		t.Fatalf("%v %+v", f.configs, v.view(0).Front)
	}
	if got := w.s.Sheltered(); got[0].On || !strings.Contains(got[0].Problem.EN, "open to everybody") || len(f.told) != 0 {
		t.Errorf("%+v %v", got, f.told)
	}
	f.refuse, v.retryAt = nil, time.Time{} // later it does
	w.s.publish(t.Context(), v)
	w.s.tell(t.Context(), v)
	if got := w.s.Sheltered(); !got[0].On {
		t.Errorf("%+v", got)
	}
}

// A line that is cut says nothing about the protection, so it must not cost a server its protection.
func TestShelterStaysWhenTheLineIsCut(t *testing.T) {
	w, v, f, _ := sheltering(t)
	cuts := 1
	f.refuse = func(config string) error {
		if !strings.Contains(config, shelterDir) {
			t.Error("the protection was left out")
		}
		if cuts--; cuts >= 0 {
			return errors.New("the connection was cut")
		}
		return nil
	}
	w.s.publish(t.Context(), v)
	w.s.tell(t.Context(), v)
	if got := w.s.Sheltered(); !got[0].On || v.bare {
		t.Fatalf("after one cut: %+v", got)
	}
	cuts = 2
	w.s.Apply(map[string][]core.Route{"srv_1": shopRoutes[:1]})
	w.s.publish(t.Context(), v)
	if v.bare || v.frontErr.EN == "" || v.retryAt.IsZero() {
		t.Errorf("while it stays cut: bare %v, %+v", v.bare, v.view(0).Front)
	}
	v.retryAt = time.Time{}
	w.s.publish(t.Context(), v)
	if got := w.s.Sheltered(); !got[0].On || v.frontErr.EN != "" {
		t.Errorf("when it is back: %+v", got)
	}
}

const loggedLine = `{"level":"info","ts":1800000000.5,"logger":"http.log.access.%s","msg":"handled request","request":{"remote_ip":"%s","method":"GET","host":"%s","uri":"%s"},"user_id":"%s","status":%d%s}`

func TestVisited(t *testing.T) {
	w, v, _, shield := sheltering(t)
	routes := append(slices.Clone(shopRoutes), core.Route{AppID: "s", Inside: "in:1", Hosts: []core.RouteHost{{Host: "*.star.example.com", HTTPS: true}}})
	w.s.Apply(map[string][]core.Route{"srv_1": routes})
	addr := "203.0.113.9"
	door, tried := `,"gocker_door":"yes"`, `,"gocker_door":"yes","gocker_tried":"yes"`
	for _, x := range []struct {
		logger, host, user string
		status             int
		more               string
		want               *core.Watched
	}{
		{"secure", "shop.example.com", "", 200, "", &core.Watched{AppID: "a", Status: 200}},
		{"secure", "SHOP.example.com:443", "", 404, "", &core.Watched{AppID: "a", Status: 404}},
		{"secure", "x.star.example.com", "", 200, "", &core.Watched{AppID: "s", Status: 200}},
		{"plain", "blog.example.com", "", 401, "", &core.Watched{AppID: "b", Status: 401}},
		{"plain", "blog.example.com", "", 401, door, &core.Watched{AppID: "b", Status: 401, Door: true}},
		{"plain", "blog.example.com", "", 401, tried, &core.Watched{AppID: "b", Status: 401, Door: true, Wrong: true}},
		{"plain", "blog.example.com", "", 401, tried + `,"gocker_page":"yes"`, &core.Watched{AppID: "b", Status: 401}},
		{"plain", "blog.example.com", "", 401, door + `,"gocker_page":"yes"`, &core.Watched{AppID: "b", Status: 401, Door: true}},
		{"plain", "blog.example.com", "guest", 401, tried, &core.Watched{AppID: "b", Status: 401}},
		{"plain", "203.0.113.200", "", 404, "", &core.Watched{Status: 404}},
		{"plain", "shop.example.com", "", 308, "", nil},
		{"secure", "www.example.com", "", 307, "", nil},
	} {
		shield.seen = nil
		w.s.visited(v, fmt.Appendf(nil, loggedLine, x.logger, addr, x.host, "/a?b=1", x.user, x.status, x.more))
		if x.want == nil {
			if len(shield.seen) != 0 {
				t.Errorf("%s %d: %+v", x.host, x.status, shield.seen)
			}
			continue
		}
		x.want.Addr, x.want.Method, x.want.URI = netip.MustParseAddr(addr), "GET", "/a?b=1"
		if len(shield.seen) != 1 || shield.seen[0] != *x.want {
			t.Errorf("%s %d %s: %+v", x.host, x.status, x.more, shield.seen)
		}
	}
	shield.seen = nil
	v.facts.caller = "8.8.4.4" // the panel looks from there whether its sites work, and its owner lives there
	w.s.visited(v, fmt.Appendf(nil, loggedLine, "secure", "8.8.4.4", "shop.example.com", "/.env", "", 404, ""))
	for _, broken := range []string{"", "{", "null", "[]", `"x"`, `{"status":"200"}`, `{"status":200,"request":{"remote_ip":"nobody"}}`, `{"status":200}`, "\x00\x00"} {
		w.s.visited(v, []byte(broken))
	}
	if len(shield.seen) != 0 {
		t.Errorf("%+v", shield.seen)
	}
}

func TestLogReader(t *testing.T) {
	now, got := time.Unix(1_800_000_000, 0), 0
	last := ""
	r := &reader{line: func(raw []byte) { got++; last = string(raw) }, now: func() time.Time { return now }}
	write := func(s string) error { _, err := r.Write([]byte(s)); return err }
	must(t, write("one\ntw"))
	must(t, write("o\n\n"))
	if got != 2 || last != "two" {
		t.Errorf("%d %q", got, last)
	}
	must(t, write(strings.Repeat("x", maxLine)))
	must(t, write("xx\nafter\n"))
	if got != 3 || last != "after" {
		t.Errorf("a line that is too long is left out alone: %d %q", got, last)
	}
	now, got = now.Add(time.Second), 0
	must(t, write(strings.Repeat("flood\n", 10*maxLines)))
	if got != 2*maxLines {
		t.Errorf("%d lines in one second", got)
	}
	now, got = now.Add(time.Second), 0
	must(t, write("again\n"))
	if got != 1 {
		t.Error("the next second counts anew")
	}
	var err error
	for range maxWaste/maxLine + 2 {
		if err = write(strings.Repeat("\x00", maxLine)); err != nil {
			break
		}
	}
	if !errors.Is(err, errNoLog) {
		t.Errorf("this never ends: %v", err)
	}
}

// Nothing is read when the protection is off.
func TestObserve(t *testing.T) {
	w, v, f, shield := sheltering(t)
	began, ended := make(chan struct{}, 4), make(chan struct{}, 4)
	f.listener = func(ctx context.Context, s core.ExecSpec) (int, error) {
		_, _ = fmt.Fprintf(s.Stdout, loggedLine+"\n", "plain", "203.0.113.9", "blog.example.com", "/.env", "", 404, "")
		began <- struct{}{}
		<-ctx.Done()
		ended <- struct{}{}
		return 0, ctx.Err()
	}
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(func() { cancel(); w.s.wg.Wait() })
	w.s.publish(ctx, v)
	w.s.observe(ctx, v)
	if v.shelter.eye != nil {
		t.Error("nobody empties the log yet")
	}
	w.s.tell(ctx, v)
	w.s.observe(ctx, v)
	w.s.observe(ctx, v)
	<-began
	shield.mu.Lock()
	if len(shield.seen) != 1 || shield.seen[0].URI != "/.env" {
		t.Errorf("%+v", shield.seen)
	}
	shield.shut.Watch = false
	shield.mu.Unlock()
	w.s.Spread(true)
	w.s.publish(ctx, v)
	w.s.observe(ctx, v)
	<-ended
	if last := f.configs[len(f.configs)-1]; strings.Contains(last, shelterLog) || !strings.Contains(last, shelterDir+"/shut") {
		t.Errorf("no log, but bans: %s", last)
	}
	if len(began) != 0 {
		t.Error("one listener is enough")
	}
}

func TestVisitLog(t *testing.T) {
	config := frontConfig([]core.Route{{AppID: "a", Inside: "in:80", Hosts: []core.RouteHost{{Host: "a.example.com"}}, Guard: &core.Guard{Lock: &core.Lock{Bcrypt: "x"}, Blocked: nets("9.9.9.0/24")}}}, "", &core.Shut{Watch: true})
	s := string(config)
	for _, want := range []string{`"logs":{"default_logger_name":"plain"}`, `"include":["http.log.access"]`, `"exclude":["http.log.access"]`, `"filename":"/dev/shm/gocker-visits"`, `"roll":false`,
		`"request\u003eheaders":{"filter":"delete"}`, `"sampling":{"first":3000,"interval":1000000000,"thereafter":1000}`, `{"handler":"log_append","key":"gocker_door","value":"yes"}`,
		`"log_skip":true`} {
		if !strings.Contains(s, want) {
			t.Errorf("%s is missing in %s", want, s)
		}
	}
	for _, x := range []struct {
		header map[string]string
		want   string
	}{
		{nil, "map[gocker_door:yes gocker_lock:a]"},
		{map[string]string{"Authorization": "Basic eDp5"}, "map[gocker_door:yes gocker_lock:a gocker_tried:yes]"},
		{map[string]string{"Authorization": "bAsIC eDp5"}, "map[gocker_door:yes gocker_lock:a gocker_tried:yes]"},
		{map[string]string{"Authorization": "Bearer x"}, "map[gocker_door:yes gocker_lock:a]"},
		{map[string]string{"Authorization": "Basic eDp5", "Sec-Fetch-Mode": "navigate"}, "map[gocker_door:yes gocker_lock:a gocker_tried:yes]"},
		{map[string]string{"Authorization": "Basic eDp5", "Sec-Fetch-Mode": "cors"}, "map[gocker_door:yes gocker_lock:a gocker_page:yes gocker_tried:yes]"},
	} {
		v := &visitor{host: "a.example.com", addr: "5.5.5.5", header: x.header, notes: map[string]any{}, vars: map[string]string{}}
		if code := v.walk(routesOf(t, config, "plain")); code != 401 || fmt.Sprint(v.notes) != x.want {
			t.Errorf("%v: %d %v", x.header, code, v.notes)
		}
	}
	if s := string(frontConfig(shopRoutes, "", &core.Shut{})); strings.Contains(s, "logging") || strings.Contains(s, "log_append") {
		t.Errorf("nobody wants to know: %s", s)
	}
}
