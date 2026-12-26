package rent

import (
	"context"
	"errors"
	"net"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/boracomet/gocker/internal/core"
)

// zonery is a company that keeps the DNS of domains, one set of records for each token.
type zonery struct {
	acmeHooks
	owns map[string][]string // domains, by token
	held map[string][]record // what stands there, by token

	where func(call, zone string) // hears in which domain something happens
}

type zoneryLine struct {
	*zonery
	token string
}

func (z *zonery) kind() *kind {
	return &kind{ID: "zonery", Name: "Zonery", Fields: []Field{{ID: "token", Label: core.T("Token", "Anahtar"), Secret: true}},
		names: func(k key, _ string, _ *http.Client) (book, error) { return zoneryLine{z, k["token"]}, nil }}
}

func (l zoneryLine) enter(ctx context.Context, call string) error {
	if err := l.run(ctx, call); err != nil {
		return err
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.owns[l.token] == nil { // it repeats the token, as some companies do
		return errKey("Zonery").With(&refusal{Status: 401, Said: "nobody has the token " + l.token})
	}
	return nil
}

func (l zoneryLine) try(ctx context.Context) error { return l.enter(ctx, "try") }

func (l zoneryLine) zones(ctx context.Context) ([]string, error) {
	if err := l.enter(ctx, "zones"); err != nil {
		return nil, err
	}
	l.mu.Lock()
	all := slices.Clone(l.owns[l.token])
	l.mu.Unlock()
	return all, l.run(ctx, "listed")
}

func (l zoneryLine) records(ctx context.Context, zone, name string) (out []record, err error) {
	if err := l.enter(ctx, "records"); err != nil {
		return nil, err
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, r := range l.held[l.token] {
		if r.Name == name {
			out = append(out, r)
		}
	}
	return out, nil
}

// add runs the hook "added" when the record is there and the answer is on its way.
func (l zoneryLine) add(ctx context.Context, zone string, r record) error {
	if err := l.enter(ctx, "add"); err != nil {
		return err
	}
	l.mu.Lock()
	if l.where != nil {
		l.where("add", zone)
	}
	if slices.ContainsFunc(l.held[l.token], func(o record) bool { return o.Name == r.Name && (o.same(r) || o.Type == "CNAME" || r.Type == "CNAME") }) {
		l.mu.Unlock()
		return acmeNo(409, "there is such a record")
	}
	l.held[l.token] = append(l.held[l.token], r)
	l.mu.Unlock()
	return l.run(ctx, "added")
}

func (l zoneryLine) drop(ctx context.Context, zone string, r record) error {
	if err := l.enter(ctx, "drop"); err != nil {
		return err
	}
	l.mu.Lock()
	if l.where != nil {
		l.where("drop", zone)
	}
	defer l.mu.Unlock()
	l.held[l.token] = slices.DeleteFunc(l.held[l.token], r.same)
	return nil
}

// stands returns what stands at one account, in order.
func (z *zonery) stands(token string) string {
	z.mu.Lock()
	defer z.mu.Unlock()
	out := []string{}
	for _, r := range z.held[token] {
		out = append(out, r.Name+" "+r.Type+" "+r.Value)
	}
	slices.Sort(out)
	return strings.Join(out, ", ")
}

func (z *zonery) put(token string, all ...record) {
	z.mu.Lock()
	defer z.mu.Unlock()
	z.held[token] = append(z.held[token], all...)
}

const annas, berts = "token-of-anna-dns", "token-of-bert-dns"

// newZones is a desk with Zonery beside Acme. Its name servers know every record at once.
func newZones(t *testing.T) (*desk, *zonery) {
	t.Helper()
	z := &zonery{owns: map[string][]string{annas: {"example.com", "Shop.Example.com."}, berts: {"example.com", "example.org"}}, held: map[string][]record{}}
	d := newDesk(t)
	d.kinds = append(d.kinds, z.kind())
	d.who.Caps = append(d.who.Caps, core.CapSettings)
	d.close()
	d.start(z)
	return d, z
}

func (d *desk) start(z *zonery) {
	d.t.Helper()
	d.open()
	d.s.names.changed()
	d.s.names.ask = func(_ context.Context, _, name, text string) (int, int, int) {
		z.mu.Lock()
		defer z.mu.Unlock()
		for _, all := range z.held {
			if slices.ContainsFunc(all, record{Type: "TXT", Name: name, Value: text}.same) {
				return 2, 0, 0
			}
		}
		return 0, 2, 0
	}
}

func (d *desk) dns(token string) account {
	d.t.Helper()
	var got struct{ Item account }
	d.want("POST", "/rent/accounts", form{"company": "zonery", "names": true, "key": form{"token": token}}, &got, 200, "")
	return got.Item
}

func (d *desk) notes() string {
	d.t.Helper()
	all, err := d.s.names.entries(context.Background(), `1=1`)
	if err != nil {
		d.t.Fatal(err)
	}
	out := []string{}
	for _, e := range all {
		out = append(out, e.Name+" "+e.Type+" "+e.Value)
	}
	slices.Sort(out)
	return strings.Join(out, ", ")
}

func why(err error) string {
	var e *core.Error
	if errors.As(err, &e) {
		return e.Code
	}
	if err != nil {
		return err.Error()
	}
	return ""
}

func is(t *testing.T, what, got, want string) {
	t.Helper()
	if got != want {
		t.Errorf("%s: %q, want %q", what, got, want)
	}
}

func TestDomainsOfAccounts(t *testing.T) {
	d, z := newZones(t)
	n, ctx := d.s.names, t.Context()
	if n.Covers("a.example.com") || len(n.Zones()) != 0 || why(n.Lead(ctx, "a.example.com", []string{"203.0.113.1"}, false)) != "domain_not_connected" {
		t.Error("a name without an account")
	}
	z.owns["token-of-nobody-dns"] = []string{}
	d.want("POST", "/rent/accounts", form{"company": "zonery", "names": true, "key": form{"token": "token-of-nobody-dns"}}, nil, 400, "no_zones")
	d.want("POST", "/rent/accounts", form{"company": "zonery", "names": true, "key": form{"token": "token-nobody-has"}}, nil, 400, "bad_key")
	d.want("POST", "/rent/accounts", form{"company": "acme", "names": true, "key": form{"token": "token-of-anna-1", "project": "7"}}, nil, 400, "bad_json")
	anna := d.dns(annas)
	is(t, "the domains", strings.Join(anna.Zones, " "), "example.com shop.example.com")
	// Bert is the second one, also when the clock of the machine was put back meanwhile or both come in the same millisecond.
	if _, err := d.st.DB.Exec(`UPDATE rent_accounts SET created_at=created_at+60000`); err != nil {
		t.Fatal(err)
	}
	bert := d.dns(berts)
	is(t, "all domains", strings.Join(n.Zones(), " "), "example.com example.org shop.example.com")

	// The longest domain wins over all accounts, and the first account where two have the same.
	for host, want := range map[string]string{
		"example.com": anna.ID + " example.com", "a.example.com": anna.ID + " example.com", "*.example.com": anna.ID + " example.com",
		"a.shop.example.com": anna.ID + " shop.example.com", "a.example.org": bert.ID + " example.org", "notexample.org": " ",
	} {
		k, zone, _ := n.zoneOf(host)
		is(t, host, k.id+" "+zone, want)
	}
	d.named("a.example.com")
	if err := n.Lead(ctx, "a.example.com", []string{"203.0.113.1", "::ffff:203.0.113.1", "2001:db8:0::1", "nonsense"}, false); err != nil {
		t.Fatal(err)
	}
	is(t, "Anna", z.stands(annas), "a.example.com A 203.0.113.1, a.example.com AAAA 2001:db8::1")
	is(t, "Bert", z.stands(berts), "")
	is(t, "no address", why(n.Lead(ctx, "a.example.com", nil, false)), "no_public_address")
	is(t, "a tunnel", why(n.Through(ctx, "a.example.com", false)), "no_tunnel")
	if open, problem := n.Tunnel("a.example.com"); open || problem.IsZero() {
		t.Error("a tunnel at a company that has none")
	}

	// Who may use them is chosen for each account. The one that looks after a domain counts.
	is(t, "for everybody", strings.Join(n.Everyone(), " "), "")
	d.want("PUT", "/rent/accounts/"+bert.ID+"/everyone", form{"on": true}, nil, 200, "")
	is(t, "for everybody", strings.Join(n.Everyone(), " "), "example.org")

	d.close()
	d.start(z)
	n = d.s.names
	is(t, "after a restart", strings.Join(n.Zones(), " ")+", "+strings.Join(n.Everyone(), " "), "example.com example.org shop.example.com, example.org")
	d.want("DELETE", "/rent/accounts/"+anna.ID, nil, nil, 200, "")
	if k, _, _ := n.zoneOf("a.example.com"); k.id != bert.ID {
		t.Error("the other account does not take over")
	}
	is(t, "Anna's records stay", z.stands(annas), "a.example.com A 203.0.113.1, a.example.com AAAA 2001:db8::1")
}

func TestLeadChangesOnlyOurs(t *testing.T) {
	d, z := newZones(t)
	d.dns(annas)
	n, ctx := d.s.names, t.Context()
	z.put(annas, record{Type: "A", Name: "a.example.com", Value: "198.51.100.1"}, record{Type: "TXT", Name: "a.example.com", Value: "keep me"},
		record{Type: "CNAME", Name: "b.example.com", Value: "old.example.net"}, record{Type: "A", Name: "c.example.com", Value: "203.0.113.1"})
	before := z.stands(annas)
	err := n.Lead(ctx, "a.example.com", []string{"203.0.113.1"}, false)
	is(t, "somebody else's record", why(err), "record_exists")
	if e := (*core.Error)(nil); !errors.As(err, &e) || !strings.Contains(e.Message.EN, "198.51.100.1") || !strings.Contains(e.Message.EN, "Zonery") || !strings.Contains(e.Message.TR, "Zonery") {
		t.Error(err)
	}
	is(t, "somebody else's alias", why(n.Lead(ctx, "b.example.com", []string{"203.0.113.1"}, false)), "record_exists")
	is(t, "untouched", z.stands(annas), before)
	for _, host := range []string{"a.example.com", "b.example.com"} {
		if err := n.Lead(ctx, host, []string{"203.0.113.1"}, true); err != nil {
			t.Error(err)
		}
	}
	// This one leads here already. It is still not ours, so it stays when the app goes.
	if err := n.Lead(ctx, "c.example.com", []string{"203.0.113.1"}, false); err != nil {
		t.Error(err)
	}
	is(t, "after the yes", z.stands(annas), "a.example.com A 203.0.113.1, a.example.com TXT keep me, b.example.com A 203.0.113.1, c.example.com A 203.0.113.1")
	is(t, "ours", d.notes(), "a.example.com A 203.0.113.1, b.example.com A 203.0.113.1")

	// Another address: ours follow without a question, also after a restart.
	d.named("a.example.com", "b.example.com")
	d.close()
	d.start(z)
	n = d.s.names
	for _, host := range []string{"a.example.com", "b.example.com"} {
		if err := n.Lead(ctx, host, []string{"203.0.113.2"}, false); err != nil {
			t.Error(err)
		}
	}
	is(t, "somebody else's again", why(n.Lead(ctx, "c.example.com", []string{"203.0.113.2"}, false)), "record_exists")
	is(t, "the new address", z.stands(annas), "a.example.com A 203.0.113.2, a.example.com TXT keep me, b.example.com A 203.0.113.2, c.example.com A 203.0.113.1")
	is(t, "ours", d.notes(), "a.example.com A 203.0.113.2, b.example.com A 203.0.113.2")
	d.unnamed("a.example.com")
	d.unnamed("b.example.com")
	for _, host := range []string{"a.example.com", "b.example.com", "c.example.com", "never.example.com"} {
		if err := n.Forget(ctx, host); err != nil {
			t.Error(err)
		}
	}
	is(t, "afterwards", z.stands(annas), "a.example.com TXT keep me, c.example.com A 203.0.113.1")
	is(t, "ours", d.notes(), "")
}

// Whatever breaks, the name leads where it led before.
func TestLeadBreaksOff(t *testing.T) {
	d, z := newZones(t)
	d.dns(annas)
	n, ctx := d.s.names, t.Context()
	z.on("records", acmeFails(errAway("Zonery")))
	is(t, "away", why(n.Lead(ctx, "a.example.com", []string{"203.0.113.1"}, false)), "company_away")
	z.on("records", nil)
	is(t, "nothing happened", z.stands(annas)+d.notes(), "")

	z.put(annas, record{Type: "CNAME", Name: "a.example.com", Value: "old.example.net"})
	z.on("added", acmeFails(acmeCut)) // the record is there, the answer is not
	is(t, "a lost answer", why(n.Lead(ctx, "a.example.com", []string{"203.0.113.1"}, true)), "company_away")
	is(t, "as before", z.stands(annas), "a.example.com CNAME old.example.net")
	is(t, "ours", d.notes(), "")

	// The company goes away in the middle, so nobody can go back. What stands there is still known as ours.
	z.held[annas] = nil
	z.on("added", func(context.Context) error { z.on("drop", acmeFails(errAway("Zonery"))); return acmeCut })
	is(t, "away in the middle", why(n.Lead(ctx, "a.example.com", []string{"203.0.113.1"}, false)), "company_away")
	is(t, "ours", d.notes(), "a.example.com A 203.0.113.1")
	z.on("added", nil)
	z.on("drop", nil)
	if err := n.Lead(ctx, "a.example.com", []string{"203.0.113.2"}, false); err != nil {
		t.Error(err)
	}
	is(t, "at last", z.stands(annas), "a.example.com A 203.0.113.2")

	// Killed between writing down and making.
	d.named("a.example.com", "k.example.com")
	k, zone, _ := n.zoneOf("k.example.com")
	if err := n.note(ctx, k.id, zone, record{Type: "A", Name: "k.example.com", Value: "203.0.113.1"}); err != nil {
		t.Fatal(err)
	}
	d.close()
	d.start(z)
	n = d.s.names
	if err := n.Lead(ctx, "k.example.com", []string{"203.0.113.2"}, false); err != nil {
		t.Error(err)
	}
	is(t, "ours", d.notes(), "a.example.com A 203.0.113.2, k.example.com A 203.0.113.2")
}

func TestProveTwoAtOnce(t *testing.T) {
	d, z := newZones(t)
	d.dns(annas)
	n, ctx := d.s.names, t.Context()
	z.put(annas, record{Type: "TXT", Name: "_acme-challenge.example.com", Value: "of somebody else"})
	var undo [2]func()
	var wg sync.WaitGroup
	for i, host := range []string{"example.com", "*.example.com"} {
		wg.Go(func() {
			var err error
			if undo[i], err = n.Prove(ctx, host, "text-"+host); err != nil {
				t.Error(err)
				undo[i] = func() {}
			}
		})
	}
	wg.Wait()
	both := "_acme-challenge.example.com TXT of somebody else, _acme-challenge.example.com TXT text-*.example.com, _acme-challenge.example.com TXT text-example.com"
	is(t, "both", z.stands(annas), both)
	n.sweep(ctx) // nobody takes away what a certificate waits for
	is(t, "both", z.stands(annas), both)
	undo[0]()
	undo[0]()
	is(t, "one", z.stands(annas), "_acme-challenge.example.com TXT of somebody else, _acme-challenge.example.com TXT text-*.example.com")
	undo[1]()
	is(t, "none", z.stands(annas), "_acme-challenge.example.com TXT of somebody else")
	is(t, "ours", d.notes(), "")
	_, err := n.Prove(ctx, "example.net", "text")
	is(t, "a domain of nobody", why(err), "domain_not_connected")
}

func TestProveWaits(t *testing.T) {
	d, z := newZones(t)
	d.dns(annas)
	n, asked := d.s.names, 0
	answer := func(fn func(took time.Duration) (int, int, int)) {
		begin := d.clock.now()
		asked = 0
		n.ask = func(context.Context, string, string, string) (int, int, int) {
			asked++
			return fn(d.clock.now().Sub(begin))
		}
	}
	took := func() (time.Duration, string) {
		t.Helper()
		begin := d.clock.now()
		undo, err := n.Prove(t.Context(), "a.example.com", "text")
		took := d.clock.now().Sub(begin)
		if err == nil {
			is(t, "shown", z.stands(annas), "_acme-challenge.a.example.com TXT text")
			undo()
		}
		is(t, "afterwards", z.stands(annas)+d.notes(), "")
		return took, why(err)
	}
	answer(func(took time.Duration) (int, int, int) {
		if took < 12*time.Minute {
			return 1, 1, 0 // one of the two is late
		}
		return 2, 0, 0
	})
	if at, err := took(); err != "" || at < 12*time.Minute || at > 13*time.Minute || asked > 60 {
		t.Errorf("a slow company: %v %s, asked %d times", at, err, asked)
	}
	answer(func(time.Duration) (int, int, int) { return 0, 2, 0 })
	if at, err := took(); err != "record_not_seen" || at < n.tm.spread || at > n.tm.spread+time.Minute {
		t.Errorf("another company looks after it: %v %s", at, err)
	}
	for _, x := range [][3]int{{0, 0, 2}, {1, 0, 1}} { // no name server answers us, or one of them does not
		answer(func(time.Duration) (int, int, int) { return x[0], x[1], x[2] })
		if at, err := took(); err != "" || at < n.tm.blind || at > n.tm.blind+time.Minute {
			t.Errorf("%v: %v %s", x, at, err)
		}
	}
	z.on("add", acmeFails(errAway("Zonery")))
	if at, err := took(); err != "company_away" || at > time.Second {
		t.Errorf("away: %v %s", at, err)
	}
	z.on("add", nil)
	ctx, cancel := context.WithCancel(t.Context())
	answer(func(time.Duration) (int, int, int) { cancel(); return 0, 2, 0 })
	if _, err := n.Prove(ctx, "a.example.com", "text"); !errors.Is(err, context.Canceled) {
		t.Error(err)
	}
	is(t, "after it was given up", z.stands(annas)+d.notes(), "")
}

func TestTextsAreTakenAway(t *testing.T) {
	d, z := newZones(t)
	d.dns(annas)
	undo, err := d.s.names.Prove(t.Context(), "a.example.com", "killed")
	if err != nil {
		t.Fatal(err)
	}
	_ = undo // Gocker is killed here
	k, zone, _ := d.s.names.zoneOf("b.example.com")
	if err := d.s.names.note(t.Context(), k.id, zone, record{Type: "TXT", Name: "_acme-challenge.b.example.com", Value: "never made"}); err != nil {
		t.Fatal(err)
	}
	d.named("a.example.com")
	if err := d.s.names.Lead(t.Context(), "a.example.com", []string{"203.0.113.1"}, false); err != nil {
		t.Fatal(err)
	}
	d.close()
	d.start(z)
	d.s.names.Wake()
	d.eventually("the texts to go", func() bool {
		return z.stands(annas) == "a.example.com A 203.0.113.1" && d.notes() == "a.example.com A 203.0.113.1"
	})

	// The company is away when a text has to go.
	n := d.s.names
	undo, err = n.Prove(t.Context(), "a.example.com", "stays")
	if err != nil {
		t.Fatal(err)
	}
	z.on("drop", acmeFails(errAway("Zonery")))
	undo()
	if !n.sweep(t.Context()) {
		t.Error("nothing is said to be left")
	}
	z.on("drop", nil)
	n.Wake()
	d.eventually("the text to go", func() bool { return z.stands(annas) == "a.example.com A 203.0.113.1" })

	// The account goes while a certificate is on its way.
	if undo, err = n.Prove(t.Context(), "a.example.com", "last"); err != nil {
		t.Fatal(err)
	}
	d.want("DELETE", "/rent/accounts/"+k.id, nil, nil, 200, "")
	is(t, "after the account went", z.stands(annas), "a.example.com A 203.0.113.1")
	undo()
}

func TestListsOfDomainsStayFresh(t *testing.T) {
	d, z := newZones(t)
	n := d.s.names
	n.Zones()
	a := d.dns(annas)
	first := z.called("zones")
	n.Zones()
	d.clock.pass(5 * time.Hour)
	n.Zones()
	d.clock.pass(2 * time.Hour)
	n.refresh(t.Context()) // nobody has used the list since it became old
	if got := z.called("zones"); got != first {
		t.Errorf("asked %d times although nobody needs it", got-first)
	}
	z.mu.Lock()
	z.owns[annas] = append(z.owns[annas], "example.net")
	z.mu.Unlock()
	n.Zones()
	d.eventually("the new domain", func() bool { return n.Covers("example.net") })
	if got := z.called("zones") - first; got != 1 {
		t.Errorf("asked %d times", got)
	}

	// In vain: the old list still counts, and nobody asks again and again.
	z.on("zones", acmeFails(errAway("Zonery")))
	d.clock.pass(7 * time.Hour)
	before := z.called("zones")
	n.Zones()
	d.eventually("the question", func() bool { return z.called("zones") > before })
	for range 20 {
		n.Zones()
		n.refresh(t.Context())
	}
	if got := z.called("zones") - before; got != 1 || !n.Covers("example.net") {
		t.Errorf("asked %d times", got)
	}
	d.want("POST", "/rent/accounts/"+a.ID+"/zones", nil, nil, 503, "company_away")
	z.on("zones", nil)
	z.mu.Lock()
	z.owns[annas] = []string{"example.net"}
	z.mu.Unlock()
	var got struct{ Item account }
	d.want("POST", "/rent/accounts/"+a.ID+"/zones", nil, &got, 200, "")
	if !slices.Equal(got.Item.Zones, []string{"example.net"}) || n.Covers("example.com") {
		t.Error(got.Item.Zones)
	}
}

// Whoever looks after the settings may connect accounts for domains, and touches nothing that servers hang on.
func TestAccountsForDomainsOnly(t *testing.T) {
	d, z := newZones(t)
	both := &acmeNamesToo{z}
	d.s.kinds = append(slices.Clone(d.s.kinds), both.kind(d.acme))
	z.owns["token-of-anna-1"] = []string{"example.net"}
	mine := d.connect("token-of-anna-1")
	var a struct{ Item account }
	d.want("POST", "/rent/accounts", form{"company": "both", "key": form{"token": "token-of-anna-1", "project": "7"}}, &a, 200, "")
	d.buy(a.Item.ID, "shop")
	d.rest()

	d.who.Caps = []core.Cap{core.CapSettings}
	var all struct {
		Companies []companyView
		Accounts  []account
		Orders    []orderView
	}
	d.want("GET", "/rent", nil, &all, 200, "")
	if len(all.Companies) != 2 || len(all.Accounts) != 1 || all.Accounts[0].ID != a.Item.ID || all.Orders == nil || len(all.Orders) != 0 {
		t.Errorf("%+v", all)
	}
	for _, c := range []struct {
		method, path string
		in           form
	}{
		{"POST", "/rent/accounts", form{"company": "both", "key": form{"token": annas, "project": "7"}}}, // for servers
		{"PATCH", "/rent/accounts/" + a.Item.ID, form{"name": "Mine"}},
		{"DELETE", "/rent/accounts/" + a.Item.ID, nil},
		{"PATCH", "/rent/accounts/" + mine, form{"name": "Mine"}},
		{"DELETE", "/rent/accounts/" + mine, nil},
		{"GET", "/rent/accounts/" + a.Item.ID + "/offers", nil},
		{"POST", "/rent/orders", wants(a.Item.ID, "more", "once-for-more")},
	} {
		d.want(c.method, c.path, c.in, nil, 403, "forbidden")
	}
	d.want("PUT", "/rent/accounts/"+mine+"/everyone", form{"on": true}, nil, 404, "not_found")
	own := d.dns(annas)
	d.want("PATCH", "/rent/accounts/"+own.ID, form{"name": "DNS"}, &a, 200, "")
	d.want("PATCH", "/rent/accounts/"+own.ID, form{"key": form{"token": berts}}, &a, 200, "")
	is(t, "with the other key", a.Item.Name+" "+strings.Join(a.Item.Zones, " "), "DNS example.com example.org")
	d.typed = false
	d.want("DELETE", "/rent/accounts/"+own.ID, nil, nil, 403, "confirm_required")
	d.typed = true
	d.want("DELETE", "/rent/accounts/"+own.ID, nil, nil, 200, "")
	d.who.Caps = []core.Cap{core.CapServers}
	d.want("PUT", "/rent/accounts/"+a.Item.ID+"/everyone", form{"on": true}, nil, 403, "forbidden")
	d.who.Caps = nil
	d.want("GET", "/rent", nil, nil, 403, "forbidden")
}

// acmeNamesToo is a company that rents out servers and keeps the DNS of domains.
type acmeNamesToo struct{ z *zonery }

func (b *acmeNamesToo) kind(a *acme) *kind {
	k := *a.kind()
	k.ID, k.Name = "both", "Both"
	k.names = func(k key, _ string, _ *http.Client) (book, error) { return zoneryLine{b.z, k["token"]}, nil }
	return &k
}

// nameServer answers questions about names over UDP on this machine, as the name servers of a domain do. text is what it
// shows, "" when it knows of none.
func nameServer(t *testing.T, text func(name string) string) *net.Resolver {
	t.Helper()
	at, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Skip("no port on this machine", err)
	}
	t.Cleanup(func() { at.Close() })
	go func() {
		buf := make([]byte, 1500)
		for {
			n, from, err := at.ReadFrom(buf)
			if err != nil {
				return
			}
			q, end, name := buf[:n], 12, ""
			for q[end] != 0 {
				name += string(q[end+1:end+1+int(q[end])]) + "."
				end += 1 + int(q[end])
			}
			kind := q[end+2]
			out := append(slices.Clone(q[:2]), 0x84, 0, 0, 1, 0, 0, 0, 0, 0, 0) // it knows, and there is one question
			out = append(out, q[12:end+5]...)
			answer := func(data []byte) {
				out[7]++
				out = append(append(out, 0xc0, 12, 0, kind, 0, 1, 0, 0, 0, 60, 0, byte(len(data))), data...)
			}
			switch said := text(name); {
			case kind == 2 && name == "example.com.":
				answer([]byte("\x03ns1\x04test\x00"))
				answer([]byte("\x03ns2\x04test\x00"))
			case kind == 1 && strings.HasSuffix(name, ".test."):
				answer([]byte{127, 0, 0, 1})
			case kind == 16 && said != "":
				answer(append([]byte{byte(len(said))}, said...))
			case kind != 28:
				out[3] = 3 // no such name
			}
			_, _ = at.WriteTo(out, from)
		}
	}()
	return &net.Resolver{PreferGo: true, Dial: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "udp", at.LocalAddr().String())
	}}
}

func TestAskServers(t *testing.T) {
	var shown atomic.Value
	shown.Store("")
	r := nameServer(t, func(string) string { return shown.Load().(string) })
	_, port, _ := net.SplitHostPort(func() string { c, _ := r.Dial(t.Context(), "", ""); defer c.Close(); return c.RemoteAddr().String() }())
	ask := func(zone string) [3]int {
		know, lack, silent := askThrough(t.Context(), r, port, zone, "_acme-challenge."+zone, "text")
		return [3]int{know, lack, silent}
	}
	if got := ask("example.com"); got != [3]int{0, 2, 0} {
		t.Error("before the record is there:", got)
	}
	shown.Store("another text")
	if got := ask("example.com"); got != [3]int{0, 2, 0} {
		t.Error("another text:", got)
	}
	shown.Store("text")
	if got := ask("example.com"); got != [3]int{2, 0, 0} {
		t.Error("both show it:", got)
	}
	// Routers that pass on questions often know nothing about name servers. That says nothing about the record.
	if got := ask("example.net"); got != [3]int{0, 0, 1} {
		t.Error("no name servers found:", got)
	}
}

func TestTally(t *testing.T) {
	none := &net.DNSError{IsNotFound: true}
	if know, lack, silent := tally([]error{nil, none, nil, errors.New("timeout"), &net.DNSError{IsTimeout: true}}); know != 2 || lack != 1 || silent != 2 {
		t.Error(know, lack, silent)
	}
}

// named gives an app a name whose record Gocker makes, as internal/deploy does before it asks for the record.
func (d *desk) named(hosts ...string) {
	d.t.Helper()
	for _, host := range hosts {
		id := core.NewID("app")
		if err := d.st.CreateApp(context.Background(), core.App{ID: id, Name: id, Slug: id, CreatedAt: 1, UpdatedAt: 1}, nil, nil); err != nil {
			d.t.Fatal(err)
		}
		if err := d.st.AddDomain(context.Background(), core.Domain{ID: core.NewID("dom"), AppID: id, Host: host, Via: core.ViaRecord, Status: "pending", CreatedAt: 1}); err != nil {
			d.t.Fatal(err)
		}
	}
}

func (d *desk) unnamed(host string) {
	d.t.Helper()
	if _, err := d.st.DB.Exec(`DELETE FROM domains WHERE host=?`, host); err != nil {
		d.t.Fatal(err)
	}
}

// The company takes the new address and refuses to let go of the old one. The site that was there keeps all its visitors.
func TestARefusedReplacementLeavesNothingBehind(t *testing.T) {
	d, z := newZones(t)
	d.dns(annas)
	z.put(annas, record{Type: "A", Name: "a.example.com", Value: "198.51.100.1"}, record{Type: "A", Name: "a.example.com", Value: "198.51.100.2"})
	before := z.stands(annas)
	n := 0
	z.on("drop", func(context.Context) error {
		if n++; n == 2 {
			return acmeNo(403, "this one is locked")
		}
		return nil
	})
	if err := d.s.names.Lead(t.Context(), "a.example.com", []string{"203.0.113.1"}, true); err == nil {
		t.Fatal("no error")
	}
	is(t, "as before", z.stands(annas), before)
	is(t, "ours", d.notes(), "")
}

// internal/deploy asks to forget a name until it works, and may ask too late: the name can have an app again.
func TestForgetIsRepeated(t *testing.T) {
	d, z := newZones(t)
	d.dns(annas)
	n, ctx := d.s.names, t.Context()
	d.named("a.example.com", "b.example.com")
	for _, host := range []string{"a.example.com", "b.example.com"} {
		if err := n.Lead(ctx, host, []string{"203.0.113.1"}, false); err != nil {
			t.Fatal(err)
		}
	}
	is(t, "forgotten although in use", why(n.Forget(ctx, "b.example.com")), "") // it went to another app in between
	is(t, "names in use", z.stands(annas), "a.example.com A 203.0.113.1, b.example.com A 203.0.113.1")

	d.unnamed("a.example.com")
	z.on("drop", acmeFails(errAway("Zonery")))
	is(t, "the company is away", why(n.Forget(ctx, "a.example.com")), "company_away")
	d.close()
	z.on("drop", nil)
	d.start(z)
	is(t, "at last", why(d.s.names.Forget(ctx, "a.example.com")), "")
	is(t, "names in use", z.stands(annas), "b.example.com A 203.0.113.1")
	is(t, "ours", d.notes(), "b.example.com A 203.0.113.1")
}

// The same account gets a longer domain: what we made in the other one is still ours, there.
func TestALongerDomainInTheSameAccount(t *testing.T) {
	d, z := newZones(t)
	a := d.dns(annas)
	n, ctx := d.s.names, t.Context()
	places := map[string]int{}
	z.where = func(call, zone string) { places[call+" "+zone]++ }
	if err := n.Lead(ctx, "a.new.example.com", []string{"203.0.113.1"}, false); err != nil {
		t.Fatal(err)
	}
	z.mu.Lock()
	z.owns[annas] = append(z.owns[annas], "new.example.com")
	z.held[annas] = nil // what stands in the other domain is not seen in this one
	z.mu.Unlock()
	d.want("POST", "/rent/accounts/"+a.ID+"/zones", nil, nil, 200, "")
	if err := n.Lead(ctx, "a.new.example.com", []string{"203.0.113.1"}, false); err != nil {
		t.Fatal(err)
	}
	if err := n.Forget(ctx, "a.new.example.com"); err != nil {
		t.Fatal(err)
	}
	if places["drop example.com"] != 1 || places["drop new.example.com"] != 1 {
		t.Error("one of the two records stays for ever:", places)
	}
	is(t, "ours", d.notes(), "")
}

// Somebody disconnects an account at the moment in which a certificate or an app wants something from it.
func TestNothingIsMadeInAnAccountThatGoes(t *testing.T) {
	d, z := newZones(t)
	a := d.dns(annas)
	n := d.s.names
	if _, err := n.Prove(t.Context(), "a.example.com", "first"); err != nil {
		t.Fatal(err)
	}
	inside, on := make(chan struct{}), make(chan struct{})
	var first atomic.Bool
	z.on("drop", func(context.Context) error {
		if first.CompareAndSwap(false, true) {
			close(inside)
			<-on
		}
		return nil
	})
	gone := make(chan struct{})
	go func() { defer close(gone); d.want("DELETE", "/rent/accounts/"+a.ID, nil, nil, 200, "") }()
	<-inside
	said := make(chan error, 2)
	go func() { _, err := n.Prove(t.Context(), "b.example.com", "second"); said <- err }()
	go func() { said <- n.Lead(t.Context(), "c.example.com", []string{"203.0.113.1"}, false) }()
	time.Sleep(20 * time.Millisecond) // so that they usually wait already; too late they are in any case
	close(on)
	<-gone
	for range 2 {
		is(t, "too late", why(<-said), "domain_not_connected")
	}
	is(t, "at the company", z.stands(annas), "")
}

// An account with servers stays, and so do the texts that certificates wait for.
func TestAnAccountInUseKeepsItsTexts(t *testing.T) {
	d, z := newZones(t)
	d.s.kinds = append(slices.Clone(d.s.kinds), (&acmeNamesToo{z}).kind(d.acme))
	z.owns["token-of-anna-1"] = []string{"example.net"}
	var a struct{ Item account }
	d.want("POST", "/rent/accounts", form{"company": "both", "key": form{"token": "token-of-anna-1", "project": "7"}}, &a, 200, "")
	d.buy(a.Item.ID, "shop")
	d.rest()
	undo, err := d.s.names.Prove(t.Context(), "a.example.net", "text")
	if err != nil {
		t.Fatal(err)
	}
	d.want("DELETE", "/rent/accounts/"+a.Item.ID, nil, nil, 409, "account_in_use")
	is(t, "the text", z.stands("token-of-anna-1"), "_acme-challenge.a.example.net TXT text")
	undo()
}

// The key changes while the old one is still being asked. Its domains must not take the place of the new ones.
func TestAnOldKeyDoesNotAnswerForTheNewOne(t *testing.T) {
	d, z := newZones(t)
	a := d.dns(annas)
	inside, on := make(chan struct{}), make(chan struct{})
	var first atomic.Bool
	z.on("listed", func(context.Context) error {
		if first.CompareAndSwap(false, true) {
			close(inside)
			<-on
		}
		return nil
	})
	done := make(chan error)
	go func() { done <- d.s.names.refill(context.Background(), a.ID) }()
	<-inside
	d.want("PATCH", "/rent/accounts/"+a.ID, form{"names": true, "key": form{"token": berts}}, nil, 200, "")
	close(on)
	if err := <-done; err != nil {
		t.Error(err)
	}
	is(t, "the domains", strings.Join(d.s.names.Zones(), " "), "example.com example.org")
}

// The database is busy for a moment: the names we knew still count, or a certificate would look as if nobody looked after its domain.
func TestDomainsOutliveABusyDatabase(t *testing.T) {
	d, _ := newZones(t)
	d.dns(annas)
	n := d.s.names
	n.Zones()
	if _, err := d.st.DB.Exec(`ALTER TABLE rent_accounts RENAME TO away`); err != nil {
		t.Fatal(err)
	}
	n.changed()
	if !n.Covers("a.example.com") {
		t.Error("the domains are forgotten")
	}
	if _, err := d.st.DB.Exec(`ALTER TABLE away RENAME TO rent_accounts`); err != nil {
		t.Fatal(err)
	}
}
