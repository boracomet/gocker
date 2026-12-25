package rent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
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

// acmeHooks let a test fail, hold or watch a call of a double.
type acmeHooks struct {
	mu    sync.Mutex
	fn    map[string]func(context.Context) error
	count map[string]int
}

func (h *acmeHooks) on(call string, fn func(context.Context) error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.fn == nil {
		h.fn = map[string]func(context.Context) error{}
	}
	h.fn[call] = fn
}

func (h *acmeHooks) called(call string) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.count[call]
}

func (h *acmeHooks) run(ctx context.Context, call string) error {
	h.mu.Lock()
	if h.count == nil {
		h.count = map[string]int{}
	}
	h.count[call]++
	fn := h.fn[call]
	h.mu.Unlock()
	if fn == nil {
		return ctx.Err()
	}
	return fn(ctx)
}

// acmeHang holds a call until it is given up, and tells when it is there.
func acmeHang() (fn func(context.Context) error, there chan struct{}) {
	there = make(chan struct{}, 100)
	return func(ctx context.Context) error {
		there <- struct{}{}
		<-ctx.Done()
		return errAway("Acme").With(ctx.Err())
	}, there
}

func acmeFails(err error) func(context.Context) error {
	return func(context.Context) error { return err }
}

// acmeCut is what the wire makes of an answer that got lost.
var acmeCut = errAway("Acme").With(errors.New("unexpected EOF"))

// acmeNo is what the wire makes of a refusal.
func acmeNo(status int, said string) error {
	w := &wire{name: "Acme", words: func(int, []byte) (string, string) { return "no", said }}
	return w.no(status, nil)
}

// acme is a company that rents out servers. After the hook "create" the server exists, after "created" the answer
// arrives.
type acme struct {
	acmeHooks
	price    Price
	currency string
	rented   []*acmeServer
	n        int
	late     int // so many questions pass before a new server shows up in the list
	wishes   []wish
	making   int // calls of create at this moment
	clash    bool
}

type acmeServer struct {
	machine
	owner, mark string
	late        int
}

// acmeOwners are the people with an account at Acme, by their tokens.
var acmeOwners = map[string]string{"token-of-anna-1": "anna", "token-of-anna-2": "anna", "token-of-bert-1": "bert"}

// acmeLine is a connection to Acme with a token.
type acmeLine struct {
	*acme
	token string
}

func (a acmeLine) enter(ctx context.Context, call string) (owner string, err error) {
	if err := a.run(ctx, call); err != nil {
		return "", err
	}
	if owner = acmeOwners[a.token]; owner == "" { // it repeats the token, as some companies do
		return "", errKey("Acme").With(&refusal{Status: 401, Code: "unauthorized", Said: "nobody has the token " + a.token})
	}
	return owner, nil
}

func (a acmeLine) check(ctx context.Context) error { _, err := a.enter(ctx, "check"); return err }

func (a acmeLine) offers(ctx context.Context) (Offers, error) {
	if _, err := a.enter(ctx, "offers"); err != nil {
		return Offers{}, err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return Offers{Currency: a.currency,
		Places: []Place{{"nbg", "Nürnberg", "DE"}, {"fsn", "Falkenstein", "DE"}, {"moon", "Moon", ""}},
		Sizes: []Size{
			{ID: "big", Name: "Big", Cores: 8, Memory: 16 * gb, Disk: 160 * gb, Arch: "amd64", Prices: map[string]Price{"nbg": {"12.49", "0.02"}}},
			{ID: "small", Name: "Small", Cores: 2, Memory: 4 * gb, Disk: 40 * gb, Arch: "amd64", Prices: map[string]Price{"nbg": {"3.99", "0.007"}, "fsn": a.price}},
			{ID: "tiny", Name: "Tiny", Cores: 1, Memory: gb / 2, Disk: 10 * gb, Arch: "amd64", Prices: map[string]Price{"fsn": {"1", ""}}},
		},
		Systems: []System{{"debian-13", "Debian 13"}, {"ubuntu-24.04", "Ubuntu 24.04"}},
	}, nil
}

func (a acmeLine) create(ctx context.Context, w wish) (machine, error) {
	a.mu.Lock()
	a.making++
	a.wishes = append(a.wishes, w)
	a.mu.Unlock()
	defer func() { a.mu.Lock(); a.making--; a.mu.Unlock() }()
	owner, err := a.enter(ctx, "create")
	if err != nil {
		return machine{}, err
	}
	a.mu.Lock()
	a.n++
	m := &acmeServer{owner: owner, mark: w.Mark, late: a.late, machine: machine{ID: fmt.Sprint("m", a.n), Address: fmt.Sprint("203.0.113.", a.n), Running: true}}
	a.rented = append(a.rented, m)
	a.mu.Unlock()
	if err := a.run(ctx, "created"); err != nil {
		return machine{}, err
	}
	return machine{ID: m.ID}, nil
}

func (a acmeLine) find(ctx context.Context, mark string) (found []machine, err error) {
	owner, err := a.enter(ctx, "find")
	if err != nil {
		return nil, err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, m := range a.rented {
		if m.owner != owner || m.mark != mark {
			continue
		}
		if m.late > 0 {
			m.late--
			continue
		}
		found = append(found, m.machine)
	}
	return found, nil
}

func (a acmeLine) look(ctx context.Context, id string) (machine, error) {
	owner, err := a.enter(ctx, "look")
	if err != nil {
		return machine{}, err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, m := range a.rented {
		if m.owner == owner && m.ID == id {
			return m.machine, nil
		}
	}
	return machine{}, errGone
}

func (a acmeLine) remove(ctx context.Context, id string) error {
	a.mu.Lock()
	a.clash = a.clash || a.making > 0
	a.mu.Unlock()
	owner, err := a.enter(ctx, "remove")
	if err != nil {
		return err
	}
	a.mu.Lock()
	a.rented = slices.DeleteFunc(a.rented, func(m *acmeServer) bool { return m.owner == owner && m.ID == id })
	a.mu.Unlock()
	return a.run(ctx, "removed")
}

func (a *acme) exist() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return len(a.rented)
}

func (a *acme) kind() *kind {
	return &kind{
		ID: "acme", Name: "Acme", Base: "https://api.acme.example", Make: "https://acme.example/tokens", Net: true,
		Fields: []Field{{ID: "token", Label: core.T("Token", "Token"), Secret: true}, {ID: "project", Label: core.T("Project", "Proje")}},
		open:   func(k key, _ string, _ *http.Client) (company, error) { return acmeLine{a, k["token"]}, nil },
	}
}

// deskRack is the list of our own servers.
type deskRack struct {
	acmeHooks
	acme *acme
	list map[string]Joining
	apps map[string]bool // servers on which one runs
	said []string        // the first secrets
	here string          // the host key of the panel's machine
}

func (r *deskRack) Key() (string, error) { return "ssh-ed25519 AAAAC3Nza gocker", nil }

func (r *deskRack) FirstStart(secret string) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.said = append(r.said, secret)
	return "#!/bin/sh\necho " + secret + "\n", nil
}

func (r *deskRack) Meet(ctx context.Context, host string, port int, secret string) (string, error) {
	if err := r.run(ctx, "meet"); err != nil {
		return "", err
	}
	r.acme.mu.Lock()
	defer r.acme.mu.Unlock()
	for _, m := range r.acme.rented {
		if m.Address == host && port == 22 && slices.ContainsFunc(r.acme.wishes, func(w wish) bool { return w.Mark == m.mark && strings.Contains(w.Script, secret) }) {
			return "key of " + host, nil
		}
	}
	return "", core.Conflict("other_server", core.T("Another server answers there.", "Orada başka bir sunucu yanıt veriyor."))
}

func (r *deskRack) Free(name string) error {
	if err := r.run(context.Background(), "free"); err != nil {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if name == "" {
		return core.Bad("name", "bad_name", core.T("Give the server a name.", "Sunucuya bir ad verin."))
	}
	for _, j := range r.list {
		if strings.EqualFold(j.Name, name) {
			return core.Conflict("name_taken", core.T("Another server already has this name.", "Bu adı başka bir sunucu kullanıyor."))
		}
	}
	return nil
}

func (r *deskRack) Join(ctx context.Context, j Joining) error {
	if err := r.run(ctx, "join"); err != nil {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.list[j.ID] = j
	return nil
}

func (r *deskRack) Prepare(ctx context.Context, id string) error {
	if !r.Has(id) {
		return core.ErrNotFound
	}
	return r.run(ctx, "prepare")
}

func (r *deskRack) Has(id string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	_, ok := r.list[id]
	return ok
}

func (r *deskRack) Known(hostKey, _ string) (string, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.here == hostKey {
		return "", true
	}
	for id, j := range r.list {
		if j.HostKey == hostKey {
			return id, true
		}
	}
	return "", false
}

func (r *deskRack) Leave(ctx context.Context, id string) error {
	if err := r.run(ctx, "leave"); err != nil {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.apps[id] {
		return core.Conflict("server_in_use", core.T("An app still runs on this server.", "Bu sunucuda hâlâ bir uygulama var."))
	}
	delete(r.list, id)
	return nil
}

// deskClock lets hours pass in no time: whoever waits moves it on.
type deskClock struct {
	mu sync.Mutex
	at time.Time
}

func (c *deskClock) now() time.Time { return c.pass(time.Millisecond) }

func (c *deskClock) pass(d time.Duration) time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.at = c.at.Add(d)
	return c.at
}

func (c *deskClock) wait(ctx context.Context, d time.Duration) error {
	c.pass(d)
	select {
	case <-ctx.Done():
	case <-time.After(50 * time.Microsecond): // others get their turn
	}
	return ctx.Err()
}

// deskHeard is what people and the log were told.
type deskHeard struct {
	mu   sync.Mutex
	list []core.Event
	log  bytes.Buffer
}

func (h *deskHeard) Notify(_ context.Context, e core.Event) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.list = append(h.list, e)
}

func (h *deskHeard) Write(p []byte) (int, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.log.Write(p)
}

func (h *deskHeard) text() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.log.String()
}

func (h *deskHeard) events() []core.Event {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.list)
}

// desk is the service with Acme on one side, our list of servers on the other and a person in front of it.
type desk struct {
	t     *testing.T
	acme  *acme
	rack  *deskRack
	heard *deskHeard
	clock *deskClock
	tm    timings
	kinds []*kind

	source string
	box    *secret.Box
	st     *store.Store
	s      *Service
	web    http.Handler
	end    func()

	who   *core.Principal
	typed bool // their password, a moment ago

	mu      sync.Mutex
	answers strings.Builder
}

func newDesk(t *testing.T) *desk {
	t.Helper()
	gin.SetMode(gin.TestMode)
	box, err := secret.Open(t.TempDir(), "test")
	if err != nil {
		t.Fatal(err)
	}
	co := &acme{price: Price{"3.79", "0.006"}, currency: "EUR"}
	d := &desk{t: t, acme: co, rack: &deskRack{acme: co, list: map[string]Joining{}, apps: map[string]bool{}}, heard: &deskHeard{},
		clock: &deskClock{at: time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)}, tm: usual, kinds: []*kind{co.kind()},
		source: storetest.Source(t, filepath.Join(t.TempDir(), "gocker.db")), box: box,
		who: &core.Principal{UserID: "usr_ada", Email: "ada@example.com", Caps: []core.Cap{core.CapServers}}, typed: true}
	log, short := slog.Default(), pause
	slog.SetDefault(slog.New(slog.NewTextHandler(d.heard, &slog.HandlerOptions{Level: slog.LevelDebug})))
	pause = 3 * time.Second // of a clock that does not wait
	t.Cleanup(func() { slog.SetDefault(log); pause = short })
	d.open()
	t.Cleanup(func() {
		d.secretsStay()
		d.close()
	})
	return d
}

// open starts Gocker, close ends it: whatever is not in the database is lost in between.
func (d *desk) open() {
	d.t.Helper()
	st, err := store.Open(d.source, d.box)
	if err != nil {
		d.t.Fatal(err)
	}
	d.st = st
	d.s = New(Options{Store: st, Audit: st, Notify: d.heard, Machines: d.rack, Person: func(c *gin.Context) {
		if !d.typed {
			httpx.Fail(c, errPerson)
		}
	}})
	d.s.kinds, d.s.tm, d.s.now, d.s.wait = d.kinds, d.tm, d.clock.now, d.clock.wait
	d.route()
	ctx, cancel := context.WithCancel(context.Background())
	done, s := make(chan struct{}), d.s
	// As Run does it, but the look for orders from before is over when a test begins. Otherwise it can take a new order for
	// one of them, and then the company is asked once more whether the server is there.
	for s.resume(ctx) != nil {
		time.Sleep(time.Millisecond)
	}
	go func() { defer close(done); defer s.Close(); s.names.Run(ctx) }()
	d.end = func() { cancel(); <-done }
}

func (d *desk) route() {
	e := gin.New()
	d.s.Routes(nil, e.Group("", func(c *gin.Context) { httpx.SetUser(c, d.who) }))
	d.web = e
}

func (d *desk) close() {
	d.t.Helper()
	d.end()
	if d.s.Busy() {
		d.t.Error("something is still under way after the end")
	}
	if err := d.st.Close(); err != nil {
		d.t.Error(err)
	}
}

func (d *desk) call(method, path string, in, out any) (code int, why string) {
	raw, _ := json.Marshal(in)
	r := httptest.NewRequest(method, path, bytes.NewReader(raw))
	w := httptest.NewRecorder()
	d.web.ServeHTTP(w, r)
	d.mu.Lock()
	d.answers.WriteString(w.Body.String())
	d.mu.Unlock()
	var no struct{ Error struct{ Code string } }
	_ = json.Unmarshal(w.Body.Bytes(), &no)
	if out != nil && w.Code == 200 {
		if err := json.Unmarshal(w.Body.Bytes(), out); err != nil {
			d.t.Errorf("%s %s: %v in %s", method, path, err, w.Body)
		}
	}
	return w.Code, no.Error.Code
}

type form map[string]any

// want is call for what has to work, or has to be refused with exactly this code.
func (d *desk) want(method, path string, in, out any, code int, why string) {
	d.t.Helper()
	if got, said := d.call(method, path, in, out); got != code || said != why {
		d.t.Fatalf("%s %s: %d %q, want %d %q", method, path, got, said, code, why)
	}
}

// connect adds an account and returns its ID.
func (d *desk) connect(token string) string {
	d.t.Helper()
	var got struct{ Item account }
	d.want("POST", "/rent/accounts", form{"company": "acme", "key": form{"token": token, "project": "7"}}, &got, 200, "")
	return got.Item.ID
}

// wants is an order as the page sends it.
func wants(account, name, once string) form {
	return form{"account": account, "name": name, "place": "fsn", "size": "small", "system": "ubuntu-24.04", "direct": true, "price": form{"month": "3.79", "hour": "0.006"}, "currency": "EUR", "once": once}
}

func (d *desk) buy(account, name string) orderView {
	d.t.Helper()
	var got struct{ Item orderView }
	d.want("POST", "/rent/orders", wants(account, name, "once-for-"+name), &got, 200, "")
	return got.Item
}

func (d *desk) list() (orders []orderView) {
	d.t.Helper()
	var got struct{ Orders []orderView }
	d.want("GET", "/rent", nil, &got, 200, "")
	return got.Orders
}

// rest waits until every order is ready, stopped or gone, and returns the only order, or an empty one when there is none.
func (d *desk) rest() (o orderView) {
	d.t.Helper()
	var all []orderView
	d.eventually("the orders to come to rest", func() bool {
		all = d.list()
		return !d.s.Busy() && !slices.ContainsFunc(all, func(o orderView) bool { return o.State != stateReady && o.Problem.IsZero() })
	})
	switch len(all) {
	case 0:
	case 1:
		o = all[0]
	default:
		d.t.Fatalf("%d orders", len(all))
	}
	return o
}

func (d *desk) eventually(what string, ok func() bool) {
	d.t.Helper()
	for end := time.Now().Add(time.Minute); !ok(); time.Sleep(2 * time.Millisecond) {
		if time.Now().After(end) {
			d.t.Fatalf("waited in vain for %s; log:\n%s", what, d.heard.text())
		}
	}
}

// on puts a hook on a call of either double.
func (d *desk) on(call string, fn func(context.Context) error) {
	d.acme.on(call, fn)
	d.rack.on(call, fn)
}

func (d *desk) arrives(there chan struct{}) {
	d.t.Helper()
	select {
	case <-there:
	case <-time.After(time.Minute):
		d.t.Fatal("nobody came")
	}
}

// audit returns what happened, in order, and all of it as text.
func (d *desk) audit() (actions []string, all string) {
	d.t.Helper()
	rows, err := d.st.DB.Query(`SELECT action, user_email, detail FROM audit_log ORDER BY id`)
	if err != nil {
		d.t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var action, who, detail string
		if err := rows.Scan(&action, &who, &detail); err != nil {
			d.t.Fatal(err)
		}
		actions = append(actions, action)
		all += action + " " + who + " " + detail + "\n"
	}
	return actions, all
}

// secretsStay looks everywhere for keys and for the first secrets of servers.
func (d *desk) secretsStay() {
	d.t.Helper()
	_, places := d.audit()
	rows, err := d.st.DB.Query(`SELECT key_enc || name FROM rent_accounts UNION ALL SELECT offer || problem || secret_enc || host_key || mark FROM rent_orders`)
	if err != nil {
		d.t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var row string
		if err := rows.Scan(&row); err != nil {
			d.t.Fatal(err)
		}
		places += row
	}
	told, _ := json.Marshal(d.heard.events())
	d.mu.Lock()
	places += string(told) + d.heard.text() + d.answers.String()
	d.mu.Unlock()
	for _, v := range append([]string{"token-of-", "token-nobody-has"}, d.rack.said...) {
		if i := strings.Index(places, v); i >= 0 {
			d.t.Errorf("a secret stands where people can see it: %s", places[max(0, i-200):min(len(places), i+60)])
		}
	}
}
