package backup

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/store/storetest"
)

// street is the way from the panel to its server, where to is what listens there.
type street struct {
	to    atomic.Pointer[string]
	open  map[string]bool // other addresses that answer over there
	asked []string
}

func (s *street) lead(srv *httptest.Server) {
	at := ""
	if srv != nil {
		at = srv.Listener.Addr().String()
	}
	s.to.Store(&at)
}

func (s *street) From(ctx context.Context, server, addr string) (net.Conn, error) {
	if addr != StandbyAddr {
		if !s.open[addr] {
			return nil, errors.New("refused")
		}
		near, far := net.Pipe()
		_ = far.Close()
		return near, nil
	}
	at := *s.to.Load()
	if at == "" {
		return nil, core.Unavailable("server_away", core.T("The server is away", "Sunucu yok"))
	}
	return (&net.Dialer{}).DialContext(ctx, "tcp", at)
}

func (s *street) Mirror(_ context.Context, server, host string, port int, user string) (string, error) {
	if host == "198.51.100.1" {
		return "", core.Bad("host", "mirror_away", core.T("Away", "Yok"))
	}
	s.asked = append(s.asked, server+" "+user+"@"+host)
	return "ssh-ed25519 AAAAold", nil
}

func (s *street) SetupCode(context.Context, string) string { return "" }
func (s *street) SeenFrom(context.Context, string) (string, error) {
	return "203.0.113.9", nil
}
func (s *street) KeyCommand() (string, error) { return "echo key", nil }

type standbyView struct {
	On, Possible             bool
	Server, Problem, Version string
	After                    int
	Contact, Copied, Size    int64
}

func (w *world) beside() standbyView {
	w.t.Helper()
	var v standbyView
	w.ok("GET", "/backups/standby", "", &v)
	return v
}

func waitFor(t *testing.T, what string, yes func() bool) {
	t.Helper()
	for range 600 {
		if yes() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("never: %s", what)
}

// openDoors gives every machine of a panel an address in the tunnel and some doors.
func (w *world) openDoors() {
	w.t.Helper()
	for i, id := range []string{"", "srv_far", "srv_near"} {
		w.exec(`INSERT INTO tunnel_places (server_id, place) VALUES (?, ?)`, id, i+1)
		w.exec(`INSERT INTO tunnel_doors (id, place, port, server_id, kind, name, created_by, created_at) VALUES (?, ?, 20022, ?, 'ssh', 'SSH', '', 1)`, "ssh"+strings.TrimPrefix(id, "srv"), i+1, id)
	}
	for _, id := range []string{"srv_far", "srv_near"} {
		w.exec(`INSERT INTO tunnel_own (server_id, endpoint, port) VALUES (?, 'x.example.com', 51820)`, id)
	}
	w.exec(`INSERT INTO tunnel_doors (id, place, port, server_id, kind, name, host, target, created_by, created_at) VALUES ('db', 1, 25432, '', 'port', 'DB', '127.0.0.1', 5432, '', 1)`)
	w.exec(`INSERT INTO tunnel_doors (id, place, port, server_id, kind, app_id, name, target, created_by, created_at) VALUES ('web', 1, 28080, '', 'app', 'app_web', 'Web', 8080, '', 1)`)
}

// doorsNow says of every door at which address it is and where it leads, and which machine has which address.
func (w *world) doorsNow() string {
	w.t.Helper()
	var all []string
	for _, q := range []string{`SELECT id || '@' || place || ':' || port, server_id FROM tunnel_doors ORDER BY id`, `SELECT 'place ' || place, server_id FROM tunnel_places ORDER BY place`, `SELECT 'own', server_id FROM tunnel_own ORDER BY server_id`} {
		rows, err := w.st.DB.Query(q)
		must(w.t, err)
		for rows.Next() {
			var what, server string
			must(w.t, rows.Scan(&what, &server))
			all = append(all, what+">"+server)
		}
		must(w.t, rows.Err())
		must(w.t, rows.Close())
	}
	return strings.Join(all, " ")
}

// pair is a panel, and a Gocker on its server srv_near that nobody set up yet.
func pair(t *testing.T) (from, to *world, way *street, fromEnds, toEnds *atomic.Int32) {
	from, to = newWorld(t), newWorld(t)
	must(t, os.WriteFile(filepath.Join(from.dir, engineName), []byte(`{"panel":"pnl_old","pulled":[]}`), 0o600))
	from.app("app_web", core.StateRunning, map[string]map[string]string{"files": {"a.txt": "photo"}})
	from.app("app_twice", core.StateRunning, nil)
	from.app("app_near", core.StateRunning, nil)
	from.app("app_far", core.StateRunning, nil)
	from.app("app_bare", core.StateRunning, nil)
	from.app("app_adopted", core.StateRunning, nil)
	from.exec(`UPDATE deployments SET artifact='img:1', instance_id='c1' WHERE app_id='app_web'`)
	from.exec(`UPDATE apps SET driver='process' WHERE id='app_bare'`)
	from.exec(`UPDATE apps SET driver='compose', compose='{"project":"legacy"}' WHERE id='app_adopted'`)
	from.exec(`UPDATE apps SET also_on='srv_near' WHERE id='app_twice'`)
	from.exec(`UPDATE apps SET also_on='panel' WHERE id='app_near'`)
	for app, server := range map[string]string{"app_far": "srv_far", "app_near": "srv_near"} {
		from.exec(`UPDATE apps SET server_id=? WHERE id=?`, server, app)
		from.exec(`UPDATE deployments SET server_id=? WHERE app_id=?`, server, app)
	}
	for id, key := range map[string]string{"srv_far": "ssh-ed25519 AAAAfar", "srv_near": farKey} {
		from.exec(`INSERT INTO servers (id, name, host, port, username, host_key, direct, created_at) VALUES (?, ?, ?, 22, 'root', ?, ?, 1)`, id, id, id+".example.com", key, id == "srv_far")
	}
	for _, app := range []string{"app_web", "app_twice", "app_near", "app_far"} {
		from.exec(`INSERT INTO domains (id, host, app_id, status, created_at) VALUES (?, ?, ?, 'active', 1)`, "dom_"+app, strings.TrimPrefix(app, "app_")+".example.com", app)
	}
	from.openDoors()
	way = &street{open: map[string]bool{"203.0.113.9:443": true}}
	config, err := to.s.StandbyTLS(t.Context(), "code")
	must(t, err)
	way.lead(standbyTestServer(t, config, to.srv.Config.Handler))
	fromEnds, toEnds = from.movable(), to.movable()
	from.s.o.Neighbors, from.s.o.Ports, from.s.o.Direct = way, []string{"80", "443"}, true
	return from, to, way, fromEnds, toEnds
}

const setStandby = `{"server":"srv_near","token":"code","host":"203.0.113.9","user":"root","after":5}`

func (w *world) refuses(method, path, body, code string) {
	w.t.Helper()
	if _, got, raw, _ := w.call("owner", method, path, body, true); got != code {
		w.t.Errorf("%s %s says %s instead of %s", method, path, raw, code)
	}
}

// watching opens the second machine as it is after its restart.
func watching(t *testing.T, to *world, way *street) (*Watch, *httptest.Server) {
	t.Helper()
	to.shutdown()
	_ = to.st.Close()
	w, err := OpenWatch(to.dir, storetest.Source(t, filepath.Join(to.dir, dbName)), "1.2.3")
	must(t, err)
	w.tick, w.pause, w.keys, w.s.tm = time.Millisecond, time.Millisecond, nil, quick
	w.dial = func(context.Context, string, bool) error { return errors.New("silence") }
	config, err := w.StandbyTLS()
	must(t, err)
	srv := standbyTestServer(t, config, w.Handler())
	way.lead(srv)
	return w, srv
}

func standbyTestServer(t *testing.T, config *tls.Config, handler http.Handler) *httptest.Server {
	t.Helper()
	srv := httptest.NewUnstartedServer(handler)
	srv.TLS = config
	srv.Config.ErrorLog = log.New(io.Discard, "", 0)
	srv.StartTLS()
	t.Cleanup(srv.Close)
	return srv
}

func TestStandbyRejectsUntrustedListener(t *testing.T) {
	var requests atomic.Int32
	untrusted := http.HandlerFunc(func(http.ResponseWriter, *http.Request) { requests.Add(1) })
	plain := httptest.NewServer(untrusted)
	defer plain.Close()
	seed, err := standbyTLSSeed(core.NewSecret(32))
	must(t, err)
	config, err := standbyServerTLS(seed)
	must(t, err)
	wrongKey := standbyTestServer(t, config, untrusted)
	way := &street{}
	s := New(Options{Neighbors: way})
	secret := core.NewSecret(32)
	for name, srv := range map[string]*httptest.Server{"plain HTTP": plain, "different TLS key": wrongKey} {
		t.Run(name, func(t *testing.T) {
			way.lead(srv)
			for _, r := range []struct {
				method, path string
				data         any
			}{
				{http.MethodPost, "/setup/standby", invitation{Token: secret}},
				{http.MethodPost, "/standby/news", news{Secret: secret}},
				{http.MethodPost, "/standby/copy", map[string]string{"secret": secret}},
				{http.MethodPut, "/standby/file/hash", &sending{strings.NewReader("archive"), 7, secret}},
				{http.MethodPost, "/standby/end", news{Secret: secret}},
			} {
				if err := s.askStandby(t.Context(), "server", secret, r.method, r.path, r.data, nil); err == nil {
					t.Errorf("%s accepted an untrusted listener", r.path)
				}
			}
			if got := requests.Load(); got != 0 {
				t.Fatalf("untrusted listener received %d HTTP requests", got)
			}
		})
	}
}

func TestStandby(t *testing.T) {
	from, to, way, fromEnds, toEnds := pair(t)
	if v := from.beside(); v.On || !v.Possible {
		t.Fatalf("%+v", v)
	}
	for body, code := range map[string]string{
		strings.Replace(setStandby, ":5}", ":1}", 1):                  "bad_after",
		strings.Replace(setStandby, `"code"`, `""`, 1):                "bad_setup_code",
		strings.Replace(setStandby, `"code"`, `"wrong"`, 1):           "bad_setup_code",
		strings.Replace(setStandby, "203.0.113.9", "198.51.100.1", 1): "mirror_away",
	} {
		from.refuses("POST", "/backups/standby", body, code)
	}
	if _, code, _, _ := from.call("keeper", "POST", "/backups/standby", setStandby, true); code != "forbidden" {
		t.Errorf("somebody without the right to everything: %s", code)
	}
	from.refuses("PUT", "/backups/standby", `{"after":9}`, "no_standby")
	if from.beside().On || StandsBy(to.dir) || toEnds.Load() != 0 {
		t.Fatal("a refused request changed something")
	}
	from.ok("POST", "/backups/standby", setStandby, nil)
	from.refuses("POST", "/backups/standby", setStandby, "standby_there")
	waitFor(t, "the second machine begins to stand by", func() bool { return toEnds.Load() == 1 })
	if !StandsBy(to.dir) || from.s.OnServer(t.Context(), "srv_near") == nil || from.s.OnServer(t.Context(), "srv_far") != nil {
		t.Fatal("it does not stand by, or its server may go")
	}
	w, _ := watching(t, to, way)

	// The first sign of life brings a copy, the second one nothing new.
	from.s.tellStandby(t.Context())
	v := from.beside()
	if v.Problem != "" || v.Copied == 0 || v.Size == 0 || v.Contact == 0 || w.has().Mark == "" {
		t.Fatalf("%+v, over there %+v", v, w.has())
	}
	first := readFile(t, to.dir, watchFolder, watchCopy)
	from.s.tellStandby(t.Context())
	if v := from.beside(); v.Version != "1.2.3" || readFile(t, to.dir, watchFolder, watchCopy) != first {
		t.Errorf("sent again although nothing changed: %+v", v)
	}
	from.exec(`UPDATE apps SET name='New name' WHERE id='app_far'`)
	from.ok("PUT", "/backups/standby", `{"after":7}`, nil)
	from.s.beside.took = 0 // on a slow machine copies are made less often
	from.s.tellStandby(t.Context())
	if readFile(t, to.dir, watchFolder, watchCopy) == first || w.k.After != 7 {
		t.Error("a change did not arrive")
	}
	if left, _ := os.ReadDir(watchPath(to.dir, watchFiles)); len(left) != 1 {
		t.Errorf("%d files of older copies lie there", len(left))
	}
	if !slices.Equal(w.k.Signs, []string{"203.0.113.9:443"}) || !slices.Equal(w.k.Others, []string{"srv_far.example.com:22"}) {
		t.Errorf("it would look at %v and %v", w.k.Signs, w.k.Others)
	}

	// Silence alone is not enough.
	silent := func(d time.Duration, answers ...string) {
		w.mu.Lock()
		w.silent, w.why = d, core.Text{}
		w.mu.Unlock()
		w.dial = func(_ context.Context, addr string, answer bool) error {
			if slices.Contains(answers, addr) && answer == slices.Contains(w.k.Signs, addr) {
				return nil
			}
			return errors.New("silence")
		}
	}
	for _, c := range []struct {
		d       time.Duration
		answers []string
		why     string
	}{
		{6 * time.Minute, []string{publicDoors[0]}, ""},
		{8 * time.Minute, []string{publicDoors[0], "203.0.113.9:443"}, "still answers its visitors"},
		{8 * time.Minute, nil, "seems to be offline"},
	} {
		if silent(c.d, c.answers...); w.due(t.Context()) || !strings.Contains(w.why.EN, c.why) || c.why == "" && !w.why.IsZero() {
			t.Errorf("after %v with %v: %s", c.d, c.answers, w.why.EN)
		}
	}
	w.k.Heard = core.Now() - (48 * time.Hour).Milliseconds()
	if silent(8*time.Minute, publicDoors[0]); w.due(t.Context()) || !strings.Contains(w.why.EN, "more than a day") {
		t.Errorf("a copy from the day before yesterday: %s", w.why.EN)
	}
	w.k.Heard = core.Now()

	// While it waits like that, it asks now and then and not all the time.
	silent(8*time.Minute, "203.0.113.9:443")
	var asked atomic.Int64
	answer := w.dial
	w.dial = func(ctx context.Context, addr string, reply bool) error {
		asked.Add(1)
		return answer(ctx, addr, reply)
	}
	w.pause = time.Hour
	soon, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	must(t, w.Run(soon))
	cancel()
	if asked.Load() != 1 {
		t.Errorf("it knocked %d times within a moment", asked.Load())
	}
	w.pause, w.calm = time.Millisecond, time.Time{}

	// It follows the version of a panel that it hears, and leaves nothing half done.
	if w.Panel() != "" {
		t.Error("it would restart although the panel is silent")
	}
	if silent(0); w.Panel() != from.s.o.Version {
		t.Errorf("the panel runs %q", w.Panel())
	}
	w.taking = true
	if err := w.Still(func() error { return nil }); err == nil {
		t.Error("something else goes on during a takeover")
	}
	from.s.tellStandby(t.Context())
	if _, yes := Resting(from.dir); yes || fromEnds.Load() != 0 {
		t.Error("the panel went to rest before the takeover was certain")
	}
	w.taking = false
	must(t, w.Still(func() error { return nil }))

	// Now the machine of the panel is gone.
	silent(8*time.Minute, "srv_far.example.com:22")
	must(t, w.Run(t.Context()))
	if StandsBy(to.dir) || exists(filepath.Join(to.dir, arrivalFolder)) {
		t.Fatal("files of the wait are left")
	}
	to.st = openStore(t, to.dir, "")
	to.dep.st = to.st
	to.boot()
	to.movable()
	var led []string
	to.s.o.Arrived = func(a core.App) { led = append(led, a.ID) }
	to.s.arrive(t.Context())

	var old, name, host, key string
	var direct bool
	must(t, to.st.DB.QueryRow(`SELECT id, name, host, host_key, direct FROM servers WHERE id<>'srv_far'`).Scan(&old, &name, &host, &key, &direct))
	if host != "203.0.113.9" || key != "ssh-ed25519 AAAAold" || !direct || name == "" {
		t.Errorf("the old machine is known as %s at %s with %s, direct %v", name, host, key, direct)
	}
	if got, want := strings.ReplaceAll(to.doorsNow(), old, "OLD"), "db@1:25432>OLD ssh@1:20022>OLD ssh_far@2:20022>srv_far ssh_near@3:20022> web@1:28080> place 1>OLD place 2>srv_far place 3> own>srv_far"; got != want {
		t.Errorf("doors:\n%s, want\n%s", got, want)
	}
	apps, err := to.st.Apps(t.Context())
	must(t, err)
	got := map[string]string{}
	for _, a := range apps {
		got[strings.TrimPrefix(a.ID, "app_")] = strings.ReplaceAll(a.ServerID+"|"+string(a.AlsoOn)+"|"+a.Desired+"|"+a.CurrentID, old, "OLD")
	}
	want := map[string]string{
		"web":   "OLD||running|dep_app_web",
		"twice": "OLD|panel|running|dep_app_twice",
		"near":  "|OLD||",
		"far":   "srv_far||running|dep_app_far",
		"bare":  "||stopped|",
	}
	for app, is := range want {
		if app != "near" && got[app] != is {
			t.Errorf("%s: %q instead of %q", app, got[app], is)
		}
	}
	if len(got) != len(want) || !strings.HasPrefix(got["near"], "|OLD|") {
		t.Errorf("apps: %v", got)
	}
	if got["near"] != "|OLD|running|dep_app_near" {
		t.Errorf("the app of this machine does not go on: %q", got["near"])
	}
	var instance string
	must(t, to.st.DB.QueryRow(`SELECT instance_id FROM deployments WHERE id='dep_app_web'`).Scan(&instance))
	if instance != "c1" {
		t.Error("nobody would find the container of an app again")
	}
	status := map[string]string{}
	rows, err := to.st.DB.Query(`SELECT host, status FROM domains`)
	must(t, err)
	for rows.Next() {
		var h, s string
		must(t, rows.Scan(&h, &s))
		status[strings.TrimSuffix(h, ".example.com")] = s
	}
	must(t, rows.Close())
	if status["web"] != "active" || status["far"] != "active" || status["twice"] != "pending" || status["near"] != "pending" {
		t.Errorf("names: %v", status)
	}
	slices.Sort(led)
	if strings.Join(led, " ") != "app_bare app_far app_near app_twice" {
		t.Errorf("these names were led here: %v", led)
	}
	if v := to.move(); v.Arrival == nil || !v.Arrival.Done || len(v.Arrival.Apps) != 1 || v.Arrival.Apps[0].State != "failed" {
		t.Errorf("%+v", v.Arrival)
	}
	if len(to.note.sent) != 1 || !strings.Contains(to.note.sent[0].Body.EN, "wait for it: 1.") {
		t.Errorf("people were told: %+v", to.note.sent)
	}

	// The old panel comes back, hears of it and rests.
	config, err := to.s.StandbyTLS(t.Context(), "")
	must(t, err)
	way.lead(standbyTestServer(t, config, to.srv.Config.Handler))
	if _, yes := Resting(from.dir); yes || fromEnds.Load() != 0 {
		t.Fatal("it rests before it heard of anything")
	}
	from.s.tellStandby(t.Context())
	if _, yes := Resting(from.dir); !yes || fromEnds.Load() != 1 {
		t.Fatalf("it goes on beside the new one: %+v", from.beside())
	}
	_, err = Wake(t.Context(), from.dir, from.st)
	must(t, err)
	if from.beside().On {
		t.Error("the woken panel would go to sleep again")
	}
	from.s.arrive(t.Context())
	if from.move().Arrival != nil {
		t.Error("the woken panel says that it arrived")
	}
}

func TestStandbyLetGo(t *testing.T) {
	from, to, way, _, toEnds := pair(t)
	from.ok("POST", "/backups/standby", setStandby, nil)
	waitFor(t, "it stands by", func() bool { return toEnds.Load() == 1 })
	w, srv := watching(t, to, way)

	// Nobody else may write to it, and it says what it is.
	for _, r := range []struct{ method, path, body string }{
		{"POST", "/news", `{"secret":"guess"}`}, {"POST", "/end", `{}`}, {"POST", "/copy", `{"secret":"guess"}`}, {"PUT", "/file/" + strings.Repeat("a", 64), "x"},
	} {
		req, err := http.NewRequest(r.method, srv.URL+"/api/v1/standby"+r.path, strings.NewReader(r.body))
		must(t, err)
		res, err := srv.Client().Do(req)
		must(t, err)
		var e struct{ Error struct{ Code string } }
		_ = json.NewDecoder(res.Body).Decode(&e)
		_ = res.Body.Close()
		if e.Error.Code != "stands_by" {
			t.Errorf("%s %s without the secret: %d %s", r.method, r.path, res.StatusCode, e.Error.Code)
		}
	}
	if yes, err := TakeOverNow(to.dir); !yes || err == nil {
		t.Error("without a copy it would take over")
	}
	res, err := srv.Client().Get(srv.URL + "/#/apps")
	must(t, err)
	_ = res.Body.Close()
	if res.StatusCode != http.StatusServiceUnavailable {
		t.Errorf("status %d", res.StatusCode)
	}

	// It may take a moment until it listens; that is no trouble yet. Later the panel says so once and keeps it.
	way.lead(nil)
	from.s.tellStandby(t.Context())
	if v := from.beside(); v.Problem != "" || len(from.note.sent) != 0 {
		t.Errorf("%+v, told %d times", v, len(from.note.sent))
	}
	way.lead(srv)
	from.s.tellStandby(t.Context())
	way.lead(nil)
	from.s.tellStandby(t.Context())
	from.s.tellStandby(t.Context())
	if v := from.beside(); v.Problem != "Sunucu yok" || len(from.note.sent) != 1 {
		t.Errorf("%+v, told %d times", v, len(from.note.sent))
	}
	from.refuses("DELETE", "/backups/standby", "", "standby_silent")
	if !from.beside().On {
		t.Fatal("it was given up although it may take over")
	}
	way.lead(srv)
	from.ok("DELETE", "/backups/standby", "", nil)
	must(t, w.Run(t.Context()))
	if StandsBy(to.dir) || from.beside().On {
		t.Error("it still stands by")
	}
	if yes, err := TakeOverNow(to.dir); yes || err != nil {
		t.Error("nothing to take over", yes, err)
	}
}

// Somebody can make it take over although the panel is well; that one hears of it at once.
func TestStandbyByHand(t *testing.T) {
	from, to, way, fromEnds, toEnds := pair(t)
	from.ok("POST", "/backups/standby", strings.Replace(setStandby, ":5}", ":0}", 1), nil)
	waitFor(t, "it stands by", func() bool { return toEnds.Load() == 1 })
	w, _ := watching(t, to, way)
	from.s.tellStandby(t.Context())
	w.mu.Lock()
	w.silent = 100 * time.Hour
	w.mu.Unlock()
	w.dial = func(context.Context, string, bool) error { return nil }
	if w.due(t.Context()) {
		t.Fatal("it would take over by itself")
	}
	if yes, err := TakeOverNow(to.dir); !yes || err != nil {
		t.Fatal(yes, err)
	}
	must(t, w.Run(t.Context()))
	from.s.tellStandby(t.Context())
	if _, yes := Resting(from.dir); !yes || fromEnds.Load() != 1 {
		t.Errorf("the old panel goes on: %+v", from.beside())
	}
}

// The system of a frozen machine still opens the door. Only a word counts, or a door that is shut again.
func TestKnock(t *testing.T) {
	t.Parallel()
	door := func(open func(net.Conn)) string {
		l, err := net.Listen("tcp", "127.0.0.1:0")
		must(t, err)
		t.Cleanup(func() { _ = l.Close() })
		if open != nil {
			go func() {
				for {
					c, err := l.Accept()
					if err != nil {
						return
					}
					go open(c)
				}
			}()
		}
		return l.Addr().String()
	}
	web := httptest.NewServer(http.NotFoundHandler())
	defer web.Close()
	safe := httptest.NewUnstartedServer(http.NotFoundHandler())
	safe.Config.ErrorLog = log.New(io.Discard, "", 0)
	safe.StartTLS()
	defer safe.Close()
	gone, err := net.Listen("tcp", "127.0.0.1:0")
	must(t, err)
	must(t, gone.Close())
	var wg sync.WaitGroup
	defer wg.Wait()
	for name, c := range map[string]struct {
		addr         string
		opens, talks bool
	}{
		"frozen": {door(nil), true, false},
		"ssh":    {door(func(c net.Conn) { _, _ = io.WriteString(c, "SSH-2.0-test\r\n") }), true, true},
		"shut":   {door(func(c net.Conn) { _ = c.Close() }), true, true},
		"web":    {web.Listener.Addr().String(), true, true},
		"https":  {safe.Listener.Addr().String(), true, true},
		"gone":   {gone.Addr().String(), false, false},
	} {
		wg.Go(func() {
			if err := knock(t.Context(), c.addr, false); (err == nil) != c.opens {
				t.Errorf("%s opens: %v", name, err)
			}
			if err := knock(t.Context(), c.addr, true); (err == nil) != c.talks {
				t.Errorf("%s talks: %v", name, err)
			}
		})
	}
}
