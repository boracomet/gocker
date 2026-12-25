package rent

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/boracomet/gocker/internal/core"
)

func TestAccounts(t *testing.T) {
	d := newDesk(t)
	add := func(key form, more ...string) form {
		in := form{"company": "acme", "key": key}
		if len(more) > 0 {
			in["name"] = more[0]
		}
		return in
	}
	good := form{"token": " token-of-anna-1\n", "project": " 7 "}
	for _, c := range []struct {
		what string
		in   form
		why  string
	}{
		{"another company", form{"company": "nobody", "key": good}, "bad_json"},
		{"no project", add(form{"token": "token-of-anna-1"}), "key_missing"},
		{"only spaces", add(form{"token": "token-of-anna-1", "project": "  "}), "key_missing"},
		{"a field too many", add(form{"token": "token-of-anna-1", "project": "7", "extra": "token-of-anna-1"}), "bad_json"},
		{"a break in the middle", add(form{"token": "token-of-\nanna-1", "project": "7"}), "bad_key"},
		{"far too long", add(form{"token": strings.Repeat("x", maxKey+1), "project": "7"}), "bad_key"},
		{"a key nobody has", add(form{"token": "token-nobody-has", "project": "7"}), "bad_key"},
		{"a name of two lines", add(good, "a\nb"), "bad_name"},
	} {
		if code, why := d.call("POST", "/rent/accounts", c.in, nil); code != 400 || why != c.why {
			t.Errorf("%s: %d %s, want %s", c.what, code, why, c.why)
		}
	}
	if n := d.acme.called("check"); n != 1 {
		t.Errorf("the company was asked %d times, but only one key was worth it", n)
	}

	var first, second, got struct{ Item account }
	d.want("POST", "/rent/accounts", add(good), &first, 200, "")
	if a := first.Item; a.Name != "Acme" || a.Company != "acme" || a.ID == "" || a.Zones == nil || a.CreatedAt == 0 {
		t.Errorf("%+v", a)
	}
	d.want("POST", "/rent/accounts", add(form{"token": "token-of-anna-1", "project": "7"}, "Again"), nil, 409, "account_known")
	d.want("POST", "/rent/accounts", add(form{"token": "token-of-bert-1", "project": "7"}, "ACME"), nil, 409, "name_taken")
	time.Sleep(2 * time.Millisecond) // the older account comes first in the list
	d.want("POST", "/rent/accounts", add(form{"token": "token-of-bert-1", "project": "7"}), &second, 200, "")
	if second.Item.Name != "Acme 2" {
		t.Errorf("a second account is called %q", second.Item.Name)
	}

	mine := "/rent/accounts/" + first.Item.ID
	d.want("PATCH", mine, form{"name": "acme 2"}, nil, 409, "name_taken")
	d.want("PATCH", mine, form{"name": ""}, nil, 400, "bad_name")
	d.want("PATCH", mine, form{"name": "Anna"}, &got, 200, "")
	if got.Item.Name != "Anna" {
		t.Errorf("%+v", got.Item)
	}
	d.want("PATCH", mine, form{"key": form{"token": "token-of-bert-1", "project": "7"}}, nil, 409, "account_known")
	d.want("PATCH", mine, form{"key": form{"token": "token-nobody-has", "project": "7"}}, nil, 400, "bad_key")

	d.close()
	d.open() // keys and names are still there
	var all struct {
		Companies []companyView
		Accounts  []account
		Orders    []orderView
	}
	d.want("GET", "/rent", nil, &all, 200, "")
	if len(all.Accounts) != 2 || all.Accounts[0].Name != "Anna" || all.Orders == nil {
		t.Errorf("%+v", all)
	}
	if c := all.Companies; len(c) != 1 || c[0].ID != "acme" || !c[0].Servers || c[0].Names || !c[0].Net || len(c[0].Fields) != 2 || c[0].Steps == nil {
		t.Errorf("%+v", c)
	}
	d.want("GET", mine+"/offers", nil, nil, 200, "")
	d.want("DELETE", mine, nil, nil, 200, "")
	d.want("GET", mine+"/offers", nil, nil, 404, "not_found")
	d.want("DELETE", mine, nil, nil, 404, "not_found")
	d.connect("token-of-anna-1") // the same key is welcome again

	actions, _ := d.audit()
	if got := strings.Join(actions, " "); got != "rent.connect rent.connect rent.update rent.disconnect rent.connect" {
		t.Error(got)
	}
}

// With the key of another account we would lose sight of the servers in this one.
func TestAnotherKey(t *testing.T) {
	d := newDesk(t)
	a := d.connect("token-of-anna-1")
	d.buy(a, "shop")
	if o := d.rest(); o.State != stateReady {
		t.Fatalf("%+v", o)
	}
	use := func(token string) form { return form{"key": form{"token": token, "project": "7"}} }
	d.want("PATCH", "/rent/accounts/"+a, use("token-of-bert-1"), nil, 409, "other_account")
	d.acme.on("look", acmeFails(acmeCut))
	d.want("PATCH", "/rent/accounts/"+a, use("token-of-anna-2"), nil, 503, "company_away")
	d.acme.on("look", nil)
	d.want("GET", "/rent/accounts/"+a+"/offers", nil, nil, 200, "")
	d.want("PATCH", "/rent/accounts/"+a, use("token-of-anna-2"), nil, 200, "")
	delete(acmeOwners, "token-of-anna-1") // the old key ends
	t.Cleanup(func() { acmeOwners["token-of-anna-1"] = "anna" })
	d.want("GET", "/rent/accounts/"+a+"/offers?fresh=1", nil, nil, 200, "")
	d.want("DELETE", "/rent/accounts/"+a, nil, nil, 409, "account_in_use")
}

// Either all of a change counts or nothing of it.
func TestChangeOfNameAndKey(t *testing.T) {
	d := newDesk(t)
	a := d.connect("token-of-anna-1")
	d.connect("token-of-bert-1")
	d.want("PATCH", "/rent/accounts/"+a, form{"name": "acme 2", "key": form{"token": "token-of-anna-2", "project": "7"}}, nil, 409, "name_taken")
	d.want("POST", "/rent/accounts", form{"company": "acme", "key": form{"token": "token-of-anna-1", "project": "7"}}, nil, 409, "account_known")
	d.want("PATCH", "/rent/accounts/"+a, form{"name": "Anna", "key": form{"token": "token-of-anna-2", "project": "7"}}, nil, 200, "")
	d.want("POST", "/rent/accounts", form{"company": "acme", "key": form{"token": "token-of-anna-2", "project": "7"}}, nil, 409, "account_known")
}

// As long as nobody knows whether a server came to be, the key of another account would hide it for good.
func TestAnotherKeyInDoubt(t *testing.T) {
	d := newDesk(t)
	a := d.connect("token-of-anna-1")
	d.on("created", acmeFails(acmeCut))
	d.on("find", acmeFails(acmeCut))
	d.buy(a, "shop")
	if o := d.rest(); !strings.Contains(o.Problem.EN, "not certain") {
		t.Fatalf("%+v", o)
	}
	d.on("find", nil)
	use := func(token string) form { return form{"key": form{"token": token, "project": "7"}} }
	d.want("PATCH", "/rent/accounts/"+a, use("token-of-bert-1"), nil, 409, "order_in_doubt")
	d.want("PATCH", "/rent/accounts/"+a, use("token-of-anna-2"), nil, 200, "")
}

func TestSameKeyTwiceAtOnce(t *testing.T) {
	d := newDesk(t)
	var both sync.WaitGroup
	both.Add(2)
	d.acme.on("check", func(context.Context) error { both.Done(); both.Wait(); return nil })
	var wg sync.WaitGroup
	codes := make([]int, 2)
	for i := range codes {
		wg.Go(func() {
			codes[i], _ = d.call("POST", "/rent/accounts", form{"company": "acme", "key": form{"token": "token-of-anna-1", "project": "7"}}, nil)
		})
	}
	wg.Wait()
	if codes[0]+codes[1] != 200+409 {
		t.Error(codes)
	}
}

// A server costs money. So only a person opens one who may do that and typed their password a moment ago.
func TestOnlyPeople(t *testing.T) {
	d := newDesk(t)
	a := d.connect("token-of-anna-1")
	d.buy(a, "shop")
	o := d.rest()
	changes := []struct{ method, path string }{
		{"POST", "/rent/accounts"}, {"PATCH", "/rent/accounts/" + a}, {"DELETE", "/rent/accounts/" + a},
		{"POST", "/rent/orders"}, {"POST", "/rent/orders/" + o.ID + "/retry"}, {"DELETE", "/rent/orders/" + o.ID}, {"POST", "/rent/orders/" + o.ID + "/forget"},
	}
	d.typed = false
	for _, c := range changes {
		d.want(c.method, c.path, form{}, nil, 403, "confirm_required")
	}
	d.want("GET", "/rent", nil, nil, 200, "")
	d.want("GET", "/rent/accounts/"+a+"/offers", nil, nil, 200, "")
	d.typed, d.who = true, &core.Principal{UserID: "usr_bob", Email: "bob@example.com", Caps: []core.Cap{core.CapNetwork}}
	for _, c := range append(changes, struct{ method, path string }{"GET", "/rent"}, struct{ method, path string }{"GET", "/rent/accounts/" + a + "/offers"}) {
		d.want(c.method, c.path, form{}, nil, 403, "forbidden")
	}

	open := New(Options{Store: d.st, Audit: d.st, Notify: d.heard, Machines: d.rack}) // nobody said who a person is
	defer open.Close()
	d.s, d.who = open, &core.Principal{UserID: "usr_ada", Caps: []core.Cap{core.CapServers}}
	d.route()
	d.want("POST", "/rent/orders", wants(a, "blog", "another-word"), nil, 403, "confirm_required")
}

func TestOffers(t *testing.T) {
	d := newDesk(t)
	a := d.connect("token-of-anna-1")
	path := "/rent/accounts/" + a + "/offers"
	asked := func(want int) {
		t.Helper()
		if n := d.acme.called("offers"); n != want {
			t.Errorf("the company was asked %d times, want %d", n, want)
		}
	}
	var got Offers
	d.want("GET", path, nil, &got, 200, "")
	if len(got.Sizes) != 2 || got.Sizes[0].ID != "small" || len(got.Places) != 2 || got.Systems[0].ID != "ubuntu-24.04" || got.Currency != "EUR" {
		t.Errorf("%+v", got)
	}
	d.want("GET", path, nil, nil, 200, "")
	asked(1)
	d.want("GET", path+"?fresh=1", nil, nil, 200, "")
	asked(2)
	d.clock.pass(9 * time.Minute)
	d.want("GET", path, nil, nil, 200, "")
	asked(2)
	d.clock.pass(2 * time.Minute)
	d.want("GET", path, nil, nil, 200, "")
	asked(3)

	d.want("GET", "/rent/accounts/rac_nobody/offers", nil, nil, 404, "not_found")
	d.s.mu.Lock()
	if n := len(d.s.shelves); n != 1 {
		t.Errorf("%d accounts in memory", n)
	}
	d.s.mu.Unlock()

	// Two who ask at the same time cost one question, and one who gives up does not spoil it for the other.
	hold, there := acmeHang()
	d.acme.on("offers", hold)
	d.clock.pass(time.Hour)
	ctx, leave := context.WithCancel(t.Context())
	left := make(chan error, 1)
	go func() { _, err := d.s.offers(ctx, a, false); left <- err }()
	d.arrives(there)
	d.acme.on("offers", nil)
	second := make(chan error, 2)
	for range 2 {
		go func() { _, err := d.s.offers(t.Context(), a, false); second <- err }()
	}
	leave()
	if err := <-left; err == nil {
		t.Error("whoever left got an answer")
	}
	for range 2 {
		if err := <-second; err != nil {
			t.Error(err)
		}
	}
	asked(5)
}

func TestOffersAreForgotten(t *testing.T) {
	d := newDesk(t)
	d.s.tm.keep = time.Millisecond
	a := d.connect("token-of-anna-1")
	d.want("GET", "/rent/accounts/"+a+"/offers", nil, nil, 200, "")
	d.eventually("the offers to be forgotten", func() bool {
		d.s.mu.Lock()
		defer d.s.mu.Unlock()
		return len(d.s.shelves) == 0
	})
}

// acmeNames is a company that looks after names only.
type acmeNames struct {
	book
	token string
}

func (n acmeNames) try(context.Context) error {
	if acmeOwners[n.token] == "" {
		return errKey("Names").With(&refusal{Status: 401, Said: "unknown: " + n.token})
	}
	return nil
}

func (n acmeNames) zones(context.Context) ([]string, error) { return []string{"example.com"}, nil }

func TestCompanyWithoutServers(t *testing.T) {
	d := newDesk(t)
	var where string
	d.s.o.Base = func(company string) string { return map[string]string{"acme": "http://127.0.0.1:9"}[company] }
	d.s.kinds = append(d.s.kinds, &kind{ID: "names", Name: "Names", Base: "https://a.example", NBase: "https://b.example", Fields: []Field{{ID: "token", Secret: true}},
		names: func(k key, base string, _ *http.Client) (book, error) {
			where = base
			return acmeNames{token: k["token"]}, nil
		}})
	d.want("POST", "/rent/accounts", form{"company": "names", "key": form{"token": "token-nobody-has"}}, nil, 400, "bad_key")
	var got struct{ Item account }
	d.want("POST", "/rent/accounts", form{"company": "names", "key": form{"token": "token-of-anna-1"}}, &got, 200, "")
	if where != "https://b.example" {
		t.Error(where)
	}
	d.want("PATCH", "/rent/accounts/"+got.Item.ID, form{"key": form{"token": "token-of-anna-2"}}, nil, 200, "")
	d.want("GET", "/rent/accounts/"+got.Item.ID+"/offers", nil, nil, 409, "no_servers")
	d.want("POST", "/rent/orders", wants(got.Item.ID, "shop", "once-for-shop"), nil, 409, "no_servers")
	if base := d.s.base(d.kinds[0], d.kinds[0].Base); base != "http://127.0.0.1:9" {
		t.Error(base)
	}
}

// After a step back to an older version a company may be unknown. Its orders stay and wait for the newer one.
func TestUnknownCompany(t *testing.T) {
	d := newDesk(t)
	a := d.connect("token-of-anna-1")
	hold, there := acmeHang()
	d.rack.on("prepare", hold)
	d.buy(a, "shop")
	d.arrives(there)
	d.close()

	known := d.kinds
	d.kinds = nil
	d.open()
	o := d.rest()
	if o.State != statePreparing || !strings.Contains(o.Problem.EN, "does not know the company") {
		t.Errorf("%+v", o)
	}
	path := "/rent/orders/" + o.ID
	d.want("DELETE", path, form{"name": "shop"}, nil, 409, "unknown_company")
	d.want("POST", path+"/retry", nil, nil, 409, "unknown_company")
	d.want("GET", "/rent/accounts/"+a+"/offers", nil, nil, 409, "unknown_company")
	d.want("PATCH", "/rent/accounts/"+a, form{"key": form{"token": "x"}}, nil, 409, "unknown_company")
	d.close()

	d.kinds = known
	d.rack.on("prepare", nil)
	d.open()
	if o := d.rest(); o.State != stateReady || !o.Problem.IsZero() {
		t.Errorf("with the newer version: %+v", o)
	}
	d.close()
	d.kinds = nil
	d.open()
	d.want("POST", path+"/forget", form{"name": "shop"}, nil, 200, "")
	d.want("DELETE", "/rent/accounts/"+a, nil, nil, 200, "")
}
