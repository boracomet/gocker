package servers

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/boracomet/gocker/internal/core"
)

// fakeVisits remembers what it was told.
type fakeVisits struct {
	mu    sync.Mutex
	taken int64
	all   []core.Tally
}

func (f *fakeVisits) Bounds() []int64                     { return []int64{5, 10, 100} }
func (f *fakeVisits) Taken(context.Context, string) int64 { return f.taken }
func (f *fakeVisits) Count(t core.Tally) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if n := len(f.all); n == 0 || t.To > f.all[n-1].To {
		f.all = append(f.all, t)
	}
}

func (f *fakeVisits) refused(app string) (n int64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, t := range f.all {
		for _, r := range t.Rows {
			if r.App == app {
				n += r.Refused
			}
		}
	}
	return n
}

// brush is one look of the broom at the log. at is now: what it keeps between two looks lies in the folder.
type brush struct {
	t         *testing.T
	dir, keep string
}

func newBrush(t *testing.T) *brush {
	f := newFakeFront(t)
	b := &brush{t, filepath.Join(f.dir, "gocker"), f.dir}
	for _, d := range []string{b.dir + "/slow", b.dir + "/new", b.keep + "/visits"} {
		must(t, os.MkdirAll(d, 0o700))
	}
	return b
}

func shortCount() string {
	s := countScript
	if runtime.GOOS == "linux" { // srand of mawk says something else; the container has the one of BusyBox
		s = strings.Replace(s, "srand(); return srand()", "return systime()", 1)
	}
	s = strings.Replace(s, "} while (t >= this && t < this + 60)", "} while (0)", 1)
	return strings.Replace(s, `cmd = "sleep " (lines ? 2 : 5)`, `cmd = "sleep 0"`, 1)
}

func (b *brush) look(lines ...string) {
	b.t.Helper()
	log := filepath.Join(b.keep, "log")
	if len(lines) > 0 {
		must(b.t, os.WriteFile(log, []byte(strings.Join(lines, "\n")+"\n"), 0o600))
	}
	from, _ := os.ReadFile(b.dir + "/last")
	last := ""
	if all, _ := os.ReadDir(b.keep + "/visits"); len(all) > 0 {
		last = all[len(all)-1].Name()
	}
	c := exec.Command("awk", "-v", "log_="+log, "-v", "keep="+b.keep, "-v", "bounds=5 10 100", "-v", "told=2", "-v", "pages=2", "-v", "tries=3",
		"-v", "last="+last, "-v", "from="+strings.TrimSpace(string(from)), shortCount())
	c.Dir = b.dir
	if out, err := c.CombinedOutput(); err != nil || len(out) > 0 {
		b.t.Fatalf("%v %s", err, out)
	}
	if i, err := os.Stat(log); err == nil && i.Size() != 0 {
		b.t.Error("nobody's address stays")
	}
}

func (b *brush) names(folder string) (out []string) {
	all, _ := os.ReadDir(folder)
	for _, e := range all {
		out = append(out, e.Name())
	}
	return out
}

// sums reads what lies there for the panel and takes it away.
func (b *brush) sums() (out []core.Tally) {
	b.t.Helper()
	t := &tallies{classes: 4, done: func(x core.Tally) { out = append(out, x) }}
	for _, n := range b.names(b.keep + "/visits") {
		raw, err := os.ReadFile(b.keep + "/visits/" + n)
		must(b.t, err)
		for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
			if !t.line([]byte(line)) {
				b.t.Errorf("%q", line)
			}
		}
	}
	return out
}

// logged is a line as Caddy writes it.
func logged(from, uri, user string, status, size int, took float64, more map[string]string) string {
	word := func(s string) string { raw, _ := json.Marshal(s); return string(raw) }
	line := fmt.Sprintf(`{"level":"info","ts":%d.25,"logger":"http.log.access.secure","msg":"handled request","request":{"remote_ip":%s,"method":"GET","host":"shop.example.com","uri":%s},"user_id":%s,"duration":%g,"size":%d,"status":%d`,
		time.Now().Unix(), word(from), word(uri), word(user), took, size, status)
	for _, k := range slices.Sorted(maps.Keys(more)) {
		line += "," + word(k) + ":" + word(more[k])
	}
	return line + "}"
}

func sameMinute() { // the counters begin again with a minute
	if left := 60 - time.Now().Unix()%60; left < 5 {
		time.Sleep(time.Duration(left) * time.Second)
	}
}

func TestBroomCounts(t *testing.T) {
	b := newBrush(t)
	app := map[string]string{noteApp: "app_a"}
	big := 3 << 30
	must(t, os.WriteFile(b.dir+"/eye", []byte("1 1\n"), 0o600))
	b.look(logged("1.2.3.4", "/posts/17?x=1", "", 200, big, 0.004, app), logged("1.2.3.4", "/posts/18", "", 200, big, 0.0101, app),
		logged("1.2.3.4", `/x","status":500,"size":7,"gocker_app":"app_b`, "", 404, 1, 5, app), logged("1.2.3.4", "/third", "", 502, 1, 0.05, app),
		logged("1.2.3.4", "/", "", 101, 1, 900, app), logged("1.2.3.4", "/door", "", 401, 1, 0.1, nil), "half a li")
	got := b.sums()
	if len(got) != 1 || got[0].To < time.Now().Unix()-20 || got[0].From > got[0].To {
		t.Fatalf("%+v", got)
	}
	all := map[string]core.TallyRow{}
	for _, r := range got[0].Rows {
		if r.App != "app_a" || r.At%60 != 0 || r.At > got[0].To || r.At < got[0].To-90 {
			t.Errorf("%+v", r)
		}
		all[r.Path] = r
	}
	if r := all["/posts/*"]; r.Requests != 2 || r.Bytes != int64(2*big) || !slices.Equal(r.Times, []int64{1, 1, 0, 0}) || r.Took != 14 || r.Failed+r.Refused != 0 {
		t.Errorf("%+v", r)
	}
	// Only two pages are told apart here; what a visitor writes into an address changes no number.
	if r := all[""]; len(all) != 3 || r.Requests != 2 || r.Failed != 1 || r.Refused != 0 || !slices.Equal(r.Times, []int64{0, 0, 1, 0}) {
		t.Errorf("%+v", all)
	}
	if new := b.names(b.dir + "/new"); len(new) != 1 {
		t.Errorf("%v", new)
	} else if raw, _ := os.ReadFile(b.dir + "/new/" + new[0]); strings.Count(string(raw), "\n") != 2 {
		t.Errorf("at most two lines go on: %s", raw)
	}

	// Nobody listens: no addresses for the shield, no pages. And a quiet time is told as well, without a hole.
	must(t, os.Remove(b.dir+"/eye"))
	must(t, os.RemoveAll(b.dir+"/new"))
	must(t, os.Mkdir(b.dir+"/new", 0o700))
	b.look(logged("1.2.3.4", "/a", "", 200, 1, 0.004, app), logged("1.2.3.4", "/b", "", 200, 1, 0.004, app))
	b.look()
	got = b.sums()
	if len(got) != 3 || len(got[1].Rows) != 1 || got[1].Rows[0].Path != "" || got[1].Rows[0].Requests != 2 || len(got[2].Rows) != 0 || got[1].From != got[0].To || got[2].From != got[1].To || got[2].To <= got[1].To {
		t.Errorf("%+v", got)
	}
	if len(b.names(b.dir+"/new")) != 0 {
		t.Error("nobody asked for these")
	}
}

func TestBroomLimits(t *testing.T) {
	b := newBrush(t)
	sameMinute()
	slow := func() []string { return b.names(b.dir + "/slow") }
	limit := map[string]string{noteLimit: "app_a 3"}
	six := "2001:db8:1:2:3:4:5:6"
	b.look(logged("1.2.3.4", "/", "", 200, 1, 1, limit), logged("1.2.3.4", "/", "", 200, 1, 1, limit), logged("1.2.3.4", "/", "", 200, 1, 1, limit), logged(six, "/", "", 200, 1, 1, limit))
	if len(slow()) != 0 {
		t.Errorf("three are allowed: %v", slow())
	}
	var many []string
	for i := range 4 {
		many = append(many, logged("1.2.3.4", "/", "", 200, 1, 1, limit), logged(fmt.Sprintf("2001:db8:1:2::%d", i+1), "/", "", 200, 1, 1, limit))
	}
	b.look(many...)
	if want := []string{"m-app_a-ip-1.2.3.4", "m-app_a-net-2001:db8:1:2"}; !slices.Equal(slow(), want) {
		t.Errorf("%v", slow())
	}

	// Passwords: what counts is a wrong one that somebody typed.
	must(t, os.RemoveAll(b.dir+"/slow"))
	must(t, os.Mkdir(b.dir+"/slow", 0o700))
	wrong := map[string]string{noteLock: "app_a", noteDoor: "yes", noteTried: "yes"}
	page := map[string]string{noteLock: "app_a", noteDoor: "yes", noteTried: "yes", notePage: "yes"}
	asked := map[string]string{noteLock: "app_a", noteDoor: "yes"}
	for range 2 {
		b.look(logged("9.9.9.9", "/", "", 401, 1, 1, wrong), logged("8.8.8.8", "/", "", 401, 1, 1, page), logged("8.8.8.8", "/", "guest", 401, 1, 1, wrong), logged("8.8.8.8", "/", "", 200, 1, 1, wrong), logged("8.8.8.8", "/", "", 401, 1, 1, asked))
	}
	if len(slow()) != 0 {
		t.Errorf("one try a minute is given back: %v", slow())
	}
	b.look(logged("9.9.9.9", "/", "", 401, 1, 1, wrong), logged("9.9.9.9", "/", "", 401, 1, 1, wrong), logged("9.9.9.9", "/", "", 401, 1, 1, wrong), logged("9.9.9.9", "/", "", 401, 1, 1, wrong))
	if want := []string{"t-app_a-ip-9.9.9.9"}; !slices.Equal(slow(), want) {
		t.Errorf("%v", slow())
	}
	if raw, _ := os.ReadFile(b.dir + "/tries"); string(raw) != "app_a-ip-9.9.9.9 3\n" {
		t.Errorf("no more than that many wait: %q", raw)
	}
}

// The broom has to find the same names as the web server.
func TestBroomHomes(t *testing.T) {
	b := newBrush(t)
	sameMinute()
	var lines, want []string
	for _, a := range []string{"2001:db8:1:2:3:4:5:6", "2001:db8::1", "2001:db8:0:5::1", "2001:db8:1::", "2001:0:0:7:1:2:3:4", "2001::7:1:2:3:4", "2001:0:3:0:1:1:1:1", "10.20.30.40"} {
		v := &visitor{addr: a, vars: map[string]string{}}
		raw, _ := json.Marshal([]object{{"handle": []object{homes}}})
		var routes []any
		must(t, json.Unmarshal(raw, &routes))
		v.walk(routes)
		name := "m-x-net-" + v.vars[varHome]
		if netip.MustParseAddr(a).Is4() {
			name = "m-x-ip-" + a
		}
		if !slices.Contains(want, name) {
			want = append(want, name)
		}
		lines = append(lines, logged(a, "/", "", 200, 1, 1, map[string]string{noteLimit: "x 0"}))
	}
	b.look(lines...)
	slices.Sort(want)
	if got := b.names(b.dir + "/slow"); !slices.Equal(got, want) {
		t.Errorf("%v\n%v", got, want)
	}
}

// The whole program: it begins, counts, makes place for a newer one, and the panel gets everything once.
func TestBroomAndEye(t *testing.T) {
	w, v, f, _ := sheltering(t)
	visits := &fakeVisits{}
	w.s.Visits = visits
	ctx := t.Context()
	until := func(what string, ok func() bool) {
		t.Helper()
		for end := time.Now().Add(30 * time.Second); !ok(); time.Sleep(20 * time.Millisecond) {
			if time.Now().After(end) {
				t.Fatal("this never came: " + what)
			}
		}
	}
	quick := strings.Replace(w.s.broom(), countScript, shortCount(), 1)
	quick = strings.Replace(quick, `|| sleep 10`, `; sleep 0.2`, 1)
	must(t, v.tellFiles(ctx, "", "all", quick))
	log := filepath.Join(f.dir, "gocker-visits")
	must(t, os.WriteFile(filepath.Join(f.dir, "gocker.json"), []byte(log), 0o600)) // the web server writes it from now on
	pid, err := os.ReadFile(filepath.Join(f.dir, "gocker", "broom"))
	must(t, err)
	if !strings.Contains(quick, "sleep 60") {
		t.Fatal("this test needs another way")
	}
	_ = exec.Command("pkill", "-P", strings.TrimSpace(string(pid)), "sleep").Run() // it saw no log at first
	must(t, os.WriteFile(log, []byte(logged("1.2.3.4", "/", "", 200, 1, 1, map[string]string{noteApp: "a"})+"\n"), 0o600))
	folder := filepath.Join(f.dir, "visits")
	begun := func() int { all, _ := os.ReadDir(folder); return len(all) }
	until("a sum", func() bool { return begun() >= 3 })

	// Another one in its place, which ends at once.
	must(t, v.tellFiles(ctx, "", "", "exit 0\n"))
	n, _ := strconv.Atoi(strings.TrimSpace(string(pid)))
	until("the end of the old one", func() bool { return exec.Command("kill", "-0", strconv.Itoa(n)).Run() != nil })

	eye := func(since int64) {
		stop, cancel := context.WithTimeout(ctx, 1500*time.Millisecond)
		defer cancel()
		sums := w.s.tallies(v)
		in := &reader{sum: sums.line, line: func([]byte) {}, now: time.Now}
		c := exec.CommandContext(stop, "sh", "-c", eyeScript, "sh", filepath.Join(f.dir, "gocker"), f.dir, strconv.FormatInt(since, 10), "0")
		c.Stdout, c.WaitDelay = in, time.Second
		_ = c.Run()
	}
	eye(0)
	total := int64(0)
	for i, x := range visits.all {
		if i > 0 && x.From != visits.all[i-1].To {
			t.Errorf("a hole before %+v", x)
		}
		for _, r := range x.Rows {
			total += r.Requests
		}
	}
	if total != 1 || len(visits.all) != begun() || !slices.Equal(visits.all[0].Apps, []string{"a", "b"}) || visits.all[0].Server != "srv_1" {
		t.Fatalf("%d visits in %+v", total, visits.all)
	}
	last := visits.all[len(visits.all)-1].To
	visits.all = nil
	eye(last)
	if len(visits.all) != 0 || begun() != 0 {
		t.Errorf("what the panel has can go: %d %+v", begun(), visits.all)
	}
}

func TestTallies(t *testing.T) {
	var got []core.Tally
	w, v, _, _ := sheltering(t)
	visits := &fakeVisits{}
	w.s.Visits = visits
	x := w.s.tallies(v)
	for _, s := range []string{"V 60 a 1 0 0 1 1 - /early", "B 1 100", "V 60 a 3 1 1 9 7 0:1,3:2 /a b", "V 60 other 3 0 0 9 7 - /", "V 60 a -3 0 0 9 7 - /", "V 60 a 3 0 0 9 7 9:1 /", "V 60 a 3 0", "V x", "E", "E", "B 5 1", "E", "B x", "E"} {
		if !x.line([]byte(s)) {
			t.Errorf("%q", s)
		}
	}
	if x.line([]byte(`{"level":"info"}`)) || x.line(nil) {
		t.Error("this is for the shield")
	}
	got = visits.all
	if len(got) != 1 || len(got[0].Rows) != 1 || got[0].Rows[0].Path != "/a b" || !slices.Equal(got[0].Rows[0].Times, []int64{1, 0, 0, 2}) || got[0].To != 100 {
		t.Errorf("%+v", got)
	}
}

func TestLimitsInFront(t *testing.T) {
	route := func(g *core.Guard) []core.Route {
		return []core.Route{{AppID: "a", Inside: "in:80", Hosts: []core.RouteHost{{Host: "a.example.com"}}, Guard: g}}
	}
	shut := &core.Shut{Count: true, Near: nets("10.0.0.0/8")}
	ask := func(g *core.Guard, shut *core.Shut, addr string, header map[string]string, files ...string) (int, map[string]any) {
		v := &visitor{host: "a.example.com", addr: addr, header: header, notes: map[string]any{}, vars: map[string]string{}, files: map[string]bool{}}
		for _, f := range files {
			v.files[f] = true
		}
		return v.walk(routesOf(t, frontConfig(route(g), "", shut), "plain")), v.notes
	}
	limit := &core.Guard{PerMinute: 30}
	if code, notes := ask(limit, shut, "5.5.5.5", nil); code != 200 || notes[noteLimit] != "a 30" || notes[noteApp] != "a" {
		t.Errorf("%d %v", code, notes)
	}
	if code, notes := ask(limit, shut, "5.5.5.5", nil, "slow/m-a-ip-5.5.5.5"); code != 429 || notes[noteApp] != nil {
		t.Errorf("too fast, and no visit: %d %v", code, notes)
	}
	if code, _ := ask(limit, shut, "2001:db8:1:2:3:4:5:6", nil, "slow/m-a-net-2001:db8:1:2"); code != 429 {
		t.Errorf("IPv6: %d", code)
	}
	for _, x := range []struct {
		addr string
		more string
	}{{"5.5.5.5", "slow/m-b-ip-5.5.5.5"}, {"10.0.0.1", "slow/m-a-ip-10.0.0.1"}, {"5.5.5.5", "open/ip-5.5.5.5"}} {
		if code, _ := ask(limit, shut, x.addr, nil, x.more, "slow/m-a-ip-6.6.6.6"); code != 200 {
			t.Errorf("%+v: %d", x, code)
		}
	}
	lock := &core.Guard{Lock: &core.Lock{Bcrypt: "x"}}
	word := map[string]string{"Authorization": "Basic eDp5"}
	if code, notes := ask(lock, shut, "5.5.5.5", word, "slow/t-a-ip-5.5.5.5"); code != 429 || notes[noteTried] != "yes" || notes[noteLock] != "a" {
		t.Errorf("no more tries: %d %v", code, notes)
	}
	if code, _ := ask(lock, shut, "5.5.5.5", nil, "slow/t-a-ip-5.5.5.5"); code != 401 {
		t.Errorf("he may see the question: %d", code)
	}
	if code, notes := ask(limit, &core.Shut{}, "5.5.5.5", nil); code != 200 || len(notes) != 0 {
		t.Errorf("nobody counts: %d %v", code, notes)
	}
}
