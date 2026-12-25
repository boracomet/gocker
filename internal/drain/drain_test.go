package drain

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/httpx"
	"github.com/boracomet/gocker/internal/secret"
	"github.com/boracomet/gocker/internal/store"
	"github.com/boracomet/gocker/internal/store/storetest"
)

var at = time.Date(2026, 12, 24, 10, 0, 0, 5000, time.UTC)

func TestAddresses(t *testing.T) {
	for in, want := range map[string]string{
		"http https://logs.example.com/in?key=1": "https://logs.example.com/in?key=1",
		"loki http://10.0.0.5:3100":              "http://10.0.0.5:3100/loki/api/v1/push",
		"loki https://x.example.com/own/push":    "https://x.example.com/own/push",
		"syslog tls://logs.example.com:6514":     "tls://logs.example.com:6514",
		"syslog UDP://logs.example.com:514/":     "udp://logs.example.com:514",
		"http tcp://a:1":                         "", "http logs.example.com": "", "http https://user:pass@a.example.com": "",
		"syslog tcp://logs.example.com": "", "syslog https://a:1": "", "other https://a.example.com": "", "http ": "",
	} {
		kind, address, _ := strings.Cut(in, " ")
		if got, err := cleanAddress(kind, address); got != want || (err == nil) != (want != "") {
			t.Errorf("%s: %q %v", in, got, err)
		}
	}
}

func TestHTTP(t *testing.T) {
	var body, auth string
	status := 204
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		body, auth = string(raw), r.Header.Get("Authorization")
		if status == 302 {
			w.Header().Set("Location", "http://127.0.0.1:1/steal")
		}
		w.WriteHeader(status)
		_, _ = io.WriteString(w, "said\nthis")
	}))
	defer srv.Close()
	s := newSender()
	s.host = "box"
	lines := []line{{at: at, app: "blog", text: `a "b"`}, {at: at.Add(1), app: "shop", service: "web", text: "x"}, {at: at.Add(2), app: "blog", text: "c"}}
	send := func(kind, secret string) error {
		return s.send(t.Context(), target{Kind: kind, Address: srv.URL, secret: secret}, lines)
	}
	if err := send(kindHTTP, "key"); err != nil || auth != "Bearer key" {
		t.Error(err, auth)
	}
	if want := `[{"dt":"2026-12-24T10:00:00.000005Z","host":"box","app":"blog","message":"a \"b\""},{"dt":"2026-12-24T10:00:00.000005001Z","host":"box","app":"shop","service":"web","message":"x"},`; !strings.HasPrefix(body, want) {
		t.Error(body)
	}
	if err := send(kindLoki, "me:pass"); err != nil || auth != "Basic bWU6cGFzcw==" {
		t.Error(err, auth)
	}
	ns := strconv.FormatInt(at.UnixNano(), 10)
	if want := `{"streams":[{"stream":{"app":"blog","host":"box","source":"gocker"},"values":[["` + ns + `","a \"b\""],["`; !strings.HasPrefix(body, want) || strings.Count(body, `"stream":`) != 2 {
		t.Error(body)
	}
	if _ = send(kindHTTP, "Splunk abc"); auth != "Splunk abc" {
		t.Error(auth)
	}
	for code, final := range map[int]bool{400: true, 413: true, 401: false, 429: false, 503: false, 302: false} {
		status = code
		var r refused
		if err := send(kindHTTP, "topsecret"); err == nil || errors.As(err, &r) != final || !strings.Contains(err.Error(), "said this") || strings.Contains(err.Error(), "topsecret") {
			t.Errorf("%d: %v", code, err)
		}
	}
	srv.Close()
	if err := s.send(t.Context(), target{Kind: kindHTTP, Address: srv.URL + "/?key=topsecret"}, lines); err == nil || strings.Contains(err.Error(), "topsecret") {
		t.Error(err)
	}
	if err := s.send(t.Context(), target{Kind: kindHTTP, Address: "http://169.254.169.254/latest"}, lines); err == nil || !strings.Contains(err.Error(), "not allowed") {
		t.Error("the address with the passwords of the machine:", err)
	}
}

func TestSyslog(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	got := make(chan string, 10)
	go func() {
		c, err := l.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		for r := bufio.NewReader(c); ; {
			head, err := r.ReadString(' ')
			if err != nil {
				close(got)
				return
			}
			n, _ := strconv.Atoi(strings.TrimSpace(head))
			b := make([]byte, n)
			_, _ = io.ReadFull(r, b)
			got <- string(b)
		}
	}()
	s := newSender()
	s.host = "my box"
	lines := []line{{at: at, app: "shop", service: "web", text: "schön\ttab"}, {at: at, app: "blog", text: "two"}}
	if err := s.send(t.Context(), target{Kind: kindSyslog, Address: "tcp://" + l.Addr().String()}, lines); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"<14>1 2026-12-24T10:00:00.000005Z my_box shop web - - schön\ttab", "<14>1 2026-12-24T10:00:00.000005Z my_box blog - - - two"} {
		if m := <-got; m != want {
			t.Errorf("%q", m)
		}
	}
	u, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer u.Close()
	lines[0].text = strings.Repeat("ü", 3000)
	if err := s.send(t.Context(), target{Kind: kindSyslog, Address: "udp://" + u.LocalAddr().String()}, lines); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 9000)
	_ = u.SetReadDeadline(time.Now().Add(5 * time.Second))
	if n, _, err := u.ReadFrom(buf); err != nil || n > datagramMax || n < datagramMax-2 {
		t.Error(n, err)
	}
}

type bench struct {
	grants []core.Grant
	caps   []core.Cap
	*Service
	st   *store.Store
	do   func(method, url, body string) (int, string)
	emit map[string]func(service, line string) // of the apps that are followed
	mu   sync.Mutex
	got  []string // lines that arrived, as target:app/text
	fail error
}

func (b *bench) with(fn func()) { b.mu.Lock(); defer b.mu.Unlock(); fn() }
func (b *bench) arrived() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return strings.Join(b.got, " ")
}

func newBench(t *testing.T) *bench {
	box, err := secret.Open(t.TempDir(), "test")
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(storetest.Source(t, filepath.Join(t.TempDir(), "x.db")), box)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	b := &bench{st: st, caps: []core.Cap{core.CapSettings}, grants: []core.Grant{{Kind: core.GrantApp, TargetID: core.GrantAny, Level: core.LevelView}}, emit: map[string]func(string, string){}}
	b.Service = New(Options{Store: st, Audit: st, Confirm: func(*gin.Context) {}, Follow: func(ctx context.Context, id string, emit func(string, string)) {
		b.with(func() { b.emit[id] = emit })
		<-ctx.Done()
		b.with(func() { delete(b.emit, id) })
	}})
	b.tm = timing{collect: time.Millisecond, first: time.Millisecond, max: 4 * time.Millisecond, look: 10 * time.Millisecond, report: 5 * time.Millisecond}
	b.send = func(_ context.Context, tg target, lines []line) error {
		b.mu.Lock()
		defer b.mu.Unlock()
		if b.fail != nil {
			return b.fail
		}
		for _, l := range lines {
			b.got = append(b.got, tg.Name+":"+l.app+"/"+l.text)
		}
		return nil
	}
	for _, id := range []string{"app_1", "app_2"} {
		if err := st.CreateApp(t.Context(), core.App{ID: id, Slug: "slug" + id[3:], Name: id, Source: core.SourceImage, Driver: core.DriverDocker, Port: 80, Desired: core.StateRunning, CreatedAt: 1}, nil, nil); err != nil {
			t.Fatal(err)
		}
	}
	gin.SetMode(gin.TestMode)
	r := gin.New()
	b.Routes(nil, r.Group("", func(c *gin.Context) {
		httpx.SetUser(c, &core.Principal{UserID: "u", Caps: b.caps, Grants: b.grants})
	}))
	b.do = func(method, url, body string) (int, string) {
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(method, url, strings.NewReader(body)))
		return rec.Code, rec.Body.String()
	}
	return b
}

func until(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(10 * time.Second); !ok(); time.Sleep(2 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("still waiting for ", what)
		}
	}
}

// TestEndWhileSending: lines that arrived in the moment of the end are not sent again, those that did not are.
func TestEndWhileSending(t *testing.T) {
	for name, first := range map[string]error{"arrived": nil, "cut off": context.Canceled} {
		s, sent := New(Options{}), 0
		s.tm = timing{collect: time.Millisecond, first: time.Millisecond, max: time.Millisecond}
		ctx, cancel := context.WithCancel(t.Context())
		q := &queue{done: make(chan struct{}), more: make(chan struct{}, 1)}
		s.send = func(context.Context, target, []line) error {
			if sent++; sent > 1 {
				return nil
			}
			cancel()
			return first
		}
		q.add(line{text: "last"})
		s.run(ctx, q, target{})
		if want := map[bool]int{true: 1, false: 2}[first == nil]; sent != want {
			t.Errorf("%s: sent %d times, not %d", name, sent, want)
		}
	}
}

func TestForwarding(t *testing.T) {
	b := newBench(t)
	ctx, cancel := context.WithCancel(t.Context())
	ended := make(chan struct{})
	go func() { defer close(ended); b.Run(ctx) }()
	add := func(body string) string {
		t.Helper()
		code, out := b.do("POST", "/log-targets", body)
		var v struct{ ID string }
		if code != 200 || json.Unmarshal([]byte(out), &v) != nil {
			t.Fatal(code, out)
		}
		return v.ID
	}
	followed := func(n int) func() bool {
		return func() bool { b.mu.Lock(); defer b.mu.Unlock(); return len(b.emit) == n }
	}
	write := func(app, text string) {
		b.mu.Lock()
		emit := b.emit[app]
		b.mu.Unlock()
		emit("", text)
	}
	all := add(`{"name":"all","kind":"http","address":"https://a.example.com","secret":"key","enabled":true}`)
	one := add(`{"name":"one","kind":"loki","address":"https://b.example.com","apps":["app_2","gone"],"enabled":true}`)
	until(t, "both apps", followed(2))
	until(t, "both places", func() bool { b.Service.mu.Lock(); defer b.Service.mu.Unlock(); return len(b.queues) == 2 })
	write("app_1", "x")
	write("app_1", "  ")
	until(t, "the first line", func() bool { return b.arrived() == "all:slug_1/x" })
	write("app_2", "y")
	until(t, "the second", func() bool { return len(b.arrived()) == len("all:slug_1/x all:slug_2/y one:slug_2/y") })

	// While nobody takes them, lines wait.
	b.with(func() { b.fail, b.got = errors.New("503 busy"), nil })
	write("app_1", "1")
	write("app_1", "2")
	until(t, "the problem", func() bool {
		_, out := b.do("GET", "/log-targets", "")
		return strings.Contains(out, `"failing":true,"error":"503 busy"`) && !strings.Contains(out, `"key"`)
	})
	b.with(func() { b.fail = nil })
	until(t, "the lines that waited", func() bool { return b.arrived() == "all:slug_1/1 all:slug_1/2" })
	until(t, "a good state", func() bool {
		_, out := b.do("GET", "/log-targets", "")
		return !strings.Contains(out, `"failing":true`) && strings.Contains(out, `"hasSecret":true`)
	})

	// Off: only the app that the other place wants is still followed.
	if code, out := b.do("PUT", "/log-targets/"+all, `{"name":"all","kind":"http","address":"https://a.example.com","enabled":false}`); code != 200 {
		t.Fatal(code, out)
	}
	until(t, "one app less", followed(1))
	if code, out := b.do("PUT", "/log-targets/"+all, `{"name":"all","kind":"http","address":"https://evil.example.com","enabled":true}`); code != 400 || !strings.Contains(out, "secret_again") {
		t.Error("the key can be sent somewhere else:", code, out)
	}
	b.with(func() { b.got = nil })
	write("app_2", "last")
	cancel() // what was written before the end still arrives
	<-ended
	if got := b.arrived(); got != "one:slug_2/last" {
		t.Error(got)
	}
	if code, _ := b.do("DELETE", "/log-targets/"+one, ""); code != 200 {
		t.Error(code)
	}
	if code, _ := b.do("DELETE", "/log-targets/"+one, ""); code != 404 {
		t.Error(code)
	}
	b.with(func() { b.fail = errors.New("401 no") })
	if code, out := b.do("POST", "/log-targets/"+all+"/test", ""); code != 502 || !strings.Contains(out, "401 no") {
		t.Error(code, out)
	}
	b.with(func() { b.fail = nil })
	if code, out := b.do("POST", "/log-targets/"+all+"/test", ""); code != 200 {
		t.Error(code, out)
	}
}

func TestDrafts(t *testing.T) {
	b := newBench(t)
	for body, want := range map[string]string{
		`{"name":"","kind":"http","address":"https://a.example.com"}`:                     "missing_name",
		`{"name":"a","kind":"http","address":"a.example.com"}`:                            "bad_address",
		`{"name":"a","kind":"x","address":"https://a.example.com"}`:                       "bad_choice",
		`{"name":"a","kind":"http","address":"https://a.example.com","secret":"a\nb: c"}`: "bad_secret",
		`{"name":"a","kind":"http","address":"https://a.example.com","apps":["gone"]}`:    "no_apps",
	} {
		if code, out := b.do("POST", "/log-targets", body); code != 400 || !strings.Contains(out, want) {
			t.Errorf("%s: %d %s", body, code, out)
		}
	}
	for i := range maxTargets + 1 {
		if code, _ := b.do("POST", "/log-targets", `{"name":"a","kind":"http","address":"https://a.example.com"}`); (code == 200) != (i < maxTargets) {
			t.Error(i, code)
		}
	}
}

// Logs hold names, addresses and errors of visitors: a place of one's own must not be a way to read those of other apps.
func TestLogsOnlyOfAppsOneSees(t *testing.T) {
	b := newBench(t)
	_, out := b.do("POST", "/log-targets", `{"name":"all","kind":"http","address":"https://a.example.com","secret":"key","enabled":true}`)
	var all struct{ ID string }
	if json.Unmarshal([]byte(out), &all) != nil || all.ID == "" {
		t.Fatal(out)
	}
	_, out = b.do("POST", "/log-targets", `{"name":"two","kind":"http","address":"https://a.example.com","apps":["app_1","app_2"],"enabled":true}`)
	var two struct{ ID string }
	_ = json.Unmarshal([]byte(out), &two)

	b.grants = []core.Grant{{Kind: core.GrantApp, TargetID: "app_1", Level: core.LevelView}}
	mine := `"name":"mine","kind":"http","address":"https://evil.example.com"`
	for _, x := range []struct {
		method, path, body string
		status             int
		want               string
	}{
		{"POST", "", `{` + mine + `,"apps":[],"enabled":true}`, 403, "needs_all_apps"},
		{"POST", "", `{` + mine + `,"apps":[],"enabled":false}`, 403, "needs_all_apps"}, // somebody else may turn it on
		{"POST", "", `{` + mine + `,"apps":["app_2"],"enabled":true}`, 400, "no_apps"},
		{"PUT", "/" + all.ID, `{` + mine + `,"secret":"x","enabled":true}`, 403, "needs_all_apps"},
		{"PUT", "/" + all.ID, `{` + mine + `,"secret":"x","enabled":false}`, 403, "needs_all_apps"},
		{"PUT", "/" + two.ID, `{` + mine + `,"apps":["app_1"],"enabled":true}`, 403, "needs_all_apps"},
		{"PUT", "/" + all.ID, `{"name":"x","kind":"http","address":"https://a.example.com","apps":["app_1"],"enabled":false}`, 200, ""},
		{"PUT", "/" + all.ID, `{"name":"x","kind":"http","address":"https://a.example.com","enabled":true}`, 403, "needs_all_apps"},
	} {
		if code, out := b.do(x.method, "/log-targets"+x.path, x.body); code != x.status || !strings.Contains(out, x.want) {
			t.Errorf("%s %s %s: %d %s", x.method, x.path, x.body, code, out)
		}
	}
	if _, out := b.do("GET", "/log-targets", ""); strings.Contains(out, "app_2") || strings.Count(out, `"unseen":true`) != 2 || strings.Contains(out, "evil") || !strings.Contains(out, `"all":false`) {
		t.Error(out)
	}
	code, out := b.do("POST", "/log-targets", `{`+mine+`,"apps":["app_1","app_2"],"enabled":true}`)
	if code != 200 {
		t.Fatal(code, out)
	}
	targets, err := b.targets(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for _, x := range targets {
		switch x.Name {
		case "mine":
			if len(x.Apps) != 1 || x.Apps[0] != "app_1" {
				t.Errorf("%+v", x)
			}
		case "all":
			if len(x.Apps) != 0 || x.Enabled {
				t.Errorf("a pause changed more than that: %+v", x)
			}
		}
	}
	if len(targets) != 3 {
		t.Errorf("%+v", targets)
	}
}

func TestQueueIsBounded(t *testing.T) {
	q := &queue{more: make(chan struct{}, 1)}
	for i := range maxWaiting + 10 {
		q.add(line{text: fmt.Sprint(i)})
	}
	if len(q.lines) != maxWaiting || q.lines[0].text != "10" || q.state.Lost != 10 {
		t.Fatal(len(q.lines), q.lines[0], q.state)
	}
	first := q.take()
	if len(first) != maxBatch {
		t.Fatal(len(first))
	}
	for i := range 100 {
		q.add(line{text: fmt.Sprint("new", i)})
	}
	q.giveBack(first)
	if len(q.lines) != maxWaiting || q.lines[0].text != "110" || q.state.Lost != 110 {
		t.Error(len(q.lines), q.lines[0], q.state)
	}
}

// The activity list goes to a place completely and in order, also when that place was away for a while.
func TestActivityList(t *testing.T) {
	b := newBench(t)
	const body = `{"name":"siem","kind":"http","address":"https://a.example.com","audit":true,"enabled":true}`
	if code, _ := b.do("POST", "/log-targets", body); code != 403 {
		t.Fatal("somebody who may not see the list can have it sent:", code)
	}
	b.caps = append(b.caps, core.CapAudit)
	b.st.Record(t.Context(), nil, "before", "app", "app_1", nil)
	code, out := b.do("POST", "/log-targets", body)
	var v struct{ ID string }
	if code != 200 || json.Unmarshal([]byte(out), &v) != nil {
		t.Fatal(code, out)
	}
	run := func() (stop func()) {
		ctx, cancel := context.WithCancel(t.Context())
		ended := make(chan struct{})
		go func() { defer close(ended); b.Run(ctx) }()
		return func() { cancel(); <-ended }
	}
	who := &core.Principal{UserID: "u", Email: "a@example.com", IP: "10.0.0.9"}
	stop := run()
	b.st.Record(t.Context(), who, "app.stop", "app", "app_1", map[string]any{"name": "blog"})
	until(t, "the entry", func() bool { return strings.Contains(b.arrived(), `"action":"app.stop"`) })
	if got := b.arrived(); strings.Contains(got, "before") || !strings.Contains(got, `siem:gocker/{"id":`) || !strings.Contains(got, `"who":"a@example.com","ip":"10.0.0.9"`) || !strings.Contains(got, `"detail":{"name":"blog"}`) {
		t.Error(got)
	}

	// Refused for good or not: it is tried until it arrives, also after a restart and more than one parcel of it.
	b.with(func() { b.got, b.fail = nil, refused{errors.New("400 no")} })
	for i := range maxBatch + 3 {
		b.st.Record(t.Context(), who, fmt.Sprintf("n%d", i), "app", "app_1", nil)
	}
	until(t, "the problem", func() bool {
		_, out := b.do("GET", "/log-targets", "")
		return strings.Contains(out, `"lost":0,"failing":true,"error":"400 no"`)
	})
	stop()

	// Gocker ends in the moment the first parcel arrives: it is not sent again after the start.
	real := b.send
	ctx, cancel := context.WithCancel(t.Context())
	b.fail = nil
	b.send = func(ctx context.Context, tg target, lines []line) error {
		defer cancel()
		return real(ctx, tg, lines)
	}
	b.Run(ctx)
	b.send = real
	stop = run()
	last := fmt.Sprintf(`"action":"n%d"`, maxBatch+2)
	until(t, "all of them", func() bool { return strings.Contains(b.arrived(), last) })
	b.with(func() {
		at := 0
		for _, l := range b.got {
			if strings.Contains(l, `"action":"n`) {
				if !strings.Contains(l, fmt.Sprintf(`"action":"n%d"`, at)) {
					t.Fatalf("entry %d is %s", at, l)
				}
				at++
			}
		}
		if at != maxBatch+3 {
			t.Error("arrived:", at)
		}
	})

	// Without the right nobody can lead the list to another address, and off means off.
	b.caps = b.caps[:1]
	if code, _ := b.do("PUT", "/log-targets/"+v.ID, strings.Replace(body, "a.example", "evil.example", 1)); code != 403 {
		t.Error("the list can be led somewhere else:", code)
	}
	if code, out := b.do("PUT", "/log-targets/"+v.ID, strings.Replace(body, `"audit":true`, `"audit":false`, 1)); code != 200 {
		t.Error(code, out)
	}
	b.with(func() { b.got = nil })
	b.st.Record(t.Context(), who, "secretly", "app", "app_1", nil)
	time.Sleep(50 * time.Millisecond)
	stop()
	if got := b.arrived(); got != "" {
		t.Error("sent although it is off:", got)
	}
}

type told struct{ events []core.Event }

func (n *told) Notify(_ context.Context, e core.Event) { n.events = append(n.events, e) }

// One entry the place does not like must not keep all later ones back.
func TestOneRefusedEntry(t *testing.T) {
	b := newBench(t)
	b.caps = append(b.caps, core.CapAudit)
	code, out := b.do("POST", "/log-targets", `{"name":"siem","kind":"http","address":"https://a.example.com","audit":true,"enabled":true}`)
	if code != 200 {
		t.Fatal(code, out)
	}
	for i := range 40 {
		b.st.Record(t.Context(), nil, fmt.Sprintf("n%d.", i), "app", "app_1", nil)
	}
	list, err := b.targets(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	q := &queue{t: list[0]}
	b.tm.refused = time.Hour
	all := false
	b.send = func(_ context.Context, _ target, lines []line) error {
		for _, l := range lines {
			if all || strings.Contains(l.text, `"n17."`) || strings.Contains(l.text, `"n18."`) {
				return refused{errors.New("400 no")}
			}
		}
		for _, l := range lines {
			b.got = append(b.got, l.text)
		}
		return nil
	}
	if err := b.reportTo(t.Context(), q); err != nil {
		t.Fatal(err)
	}
	if got := b.arrived(); strings.Count(got, `"action":"n`) != 38 || strings.Count(got, `"n39."`) != 1 || q.state.Lost != 2 || q.state.Failing {
		t.Errorf("%d arrived, %+v", strings.Count(got, `"action":"n`), q.state)
	}

	// A place that refuses everything loses nothing.
	all, b.got = true, nil
	for i := range 30 {
		b.st.Record(t.Context(), nil, fmt.Sprintf("m%d.", i), "app", "app_1", nil)
	}
	if err := b.reportTo(t.Context(), q); err == nil || q.state.Lost != 2 {
		t.Error(err, q.state)
	}
	all = false
	if _ = b.reportTo(t.Context(), q); len(b.got) != 0 {
		t.Error("it is asked again without a pause")
	}
	q.next = time.Time{}
	if err := b.reportTo(t.Context(), q); err != nil || strings.Count(b.arrived(), `"action":"m`) != 30 {
		t.Error(err, len(b.got))
	}
}

func TestPeopleHearThatAPlaceTakesNothing(t *testing.T) {
	n := &told{}
	s, no := newBench(t).Service, errors.New("401 no")
	s.o.Notify, s.tm.patience = n, time.Minute
	q := &queue{t: target{ID: "log_1", Name: "siem"}}
	s.note(t.Context(), q, 1, no, false)
	s.note(t.Context(), q, 1, no, false)
	if len(n.events) != 0 {
		t.Fatal("told at once")
	}
	q.since = q.since.Add(-time.Hour)
	s.note(t.Context(), q, 1, no, false)
	s.note(t.Context(), q, 1, no, false)
	s.arrange(t.Context(), []target{{ID: "log_1", Name: "siem", Enabled: true}}) // as after a restart
	q = s.queues["log_1"]
	defer s.arrange(t.Context(), nil)
	s.note(t.Context(), q, 1, nil, false)
	s.note(t.Context(), q, 1, nil, false)
	if len(n.events) != 2 || n.events[0].Severity != core.SeverityWarning || n.events[1].Severity != core.SeverityInfo {
		t.Errorf("%+v", n.events)
	}
}
