package rent

import (
	"context"
	"errors"
	"maps"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/store/storetest"
)

// The good way, from the click to a server that can run apps. What a power cut must not take away is in the database
// before the next one is asked for anything.
func TestOrder(t *testing.T) {
	d := newDesk(t)
	a := d.connect("token-of-anna-1")
	at := func(state string, ok func(order) bool) func(context.Context) error {
		return func(context.Context) error {
			if all, err := d.s.orders(context.Background(), ""); err != nil || len(all) != 1 || all[0].State != state || !ok(all[0]) {
				t.Errorf("at %s: %+v %v", state, all, err)
			}
			return nil
		}
	}
	d.on("create", at(stateOrdering, func(o order) bool { return o.Offer.Asked > 0 && o.Secret != "" && o.Remote == "" }))
	d.on("look", at(stateStarting, func(o order) bool { return o.Remote == "m1" && o.Offer.Asked == 0 }))
	d.on("meet", at(stateMeeting, func(o order) bool { return o.Address == "203.0.113.1" && o.Secret != "" }))
	d.on("join", at(statePreparing, func(o order) bool { return o.HostKey == "key of 203.0.113.1" }))
	d.on("prepare", at(statePreparing, func(o order) bool { return o.Secret == "" }))

	const name = "Çiçek Dükkânı"
	o := d.buy(a, " "+name+" ")
	if o.State != stateOrdering || o.Name != name || o.Account != a || o.Company != "acme" || o.CreatedAt == 0 || o.ChangedAt == 0 || o.Listed {
		t.Errorf("right after the click: %+v", o)
	}
	o = d.rest()
	if o.State != stateReady || !o.Problem.IsZero() || !o.Listed || !o.Direct || o.Address != "203.0.113.1" || o.Currency != "EUR" || o.Price != (Price{"3.79", "0.006"}) {
		t.Errorf("%+v", o)
	}
	if o.Place.Name != "Falkenstein" || o.System.Name != "Ubuntu 24.04" || o.Size.Cores != 2 || !maps.Equal(o.Size.Prices, map[string]Price{"fsn": {"3.79", "0.006"}}) {
		t.Errorf("%+v", o)
	}
	if len(d.acme.wishes) != 1 || d.acme.exist() != 1 {
		t.Fatalf("%d servers after %d orders", d.acme.exist(), len(d.acme.wishes))
	}
	w := d.acme.wishes[0]
	if !regexp.MustCompile(`^cicek-dukkani-[a-z2-9]{7}$`).MatchString(w.Name) || w.Place != "fsn" || w.Size != "small" || w.System != "ubuntu-24.04" || w.Mark != markOf("once-for- "+name+" ") ||
		!strings.HasPrefix(w.Key, "ssh-ed25519 ") || !strings.HasPrefix(w.Script, "#!") {
		t.Errorf("%+v", w)
	}
	if j := d.rack.list[o.Server]; j != (Joining{o.Server, name, "203.0.113.1", 22, "key of 203.0.113.1", true}) {
		t.Errorf("%+v", j)
	}
	if told := d.heard.events(); len(told) != 1 || told[0].Kind != core.EventServerOrder || told[0].Severity != core.SeverityInfo || !strings.Contains(told[0].Title.TR, name) {
		t.Errorf("%+v", told)
	}
	actions, all := d.audit()
	if got := strings.Join(actions, " "); got != "rent.connect rent.order rent.open rent.ready" {
		t.Error(got)
	}
	if !strings.Contains(all, `rent.order ada@example.com`) || !strings.Contains(all, `rent.open gocker`) || !strings.Contains(all, `"3.79 EUR"`) || !strings.Contains(all, `"m1"`) {
		t.Error(all)
	}
}

// An answer that got lost is the most expensive moment: there may be a server that nobody knows about.
func TestLostAnswer(t *testing.T) {
	lost := func(t *testing.T, call string, how func(context.Context) error, late int) (*desk, orderView) {
		d := newDesk(t)
		a := d.connect("token-of-anna-1")
		d.acme.late = late
		d.on(call, how)
		d.buy(a, "shop")
		return d, d.rest()
	}
	for name, c := range map[string]struct {
		how  func(context.Context) error
		late int
	}{
		"TheServerExists":    {acmeFails(acmeCut), 0},
		"ItAppearsLate":      {acmeFails(acmeCut), 20},
		"The company broke":  {acmeFails(acmeNo(502, "")), 3},
		"No words at all":    {acmeFails(errors.New("strange")), 1},
		"A no came too late": {acmeFails(acmeNo(403, "the firewall is not yours")), 0},
	} {
		t.Run(name, func(t *testing.T) {
			d, o := lost(t, "created", c.how, c.late)
			if o.State != stateReady || d.acme.called("create") != 1 || d.acme.exist() != 1 || d.acme.called("find") <= c.late {
				t.Errorf("%d servers, asked %d times: %+v", d.acme.exist(), d.acme.called("create"), o)
			}
		})
	}

	t.Run("TheAnswerNeverCame", func(t *testing.T) {
		d := newDesk(t)
		d.s.tm.create = time.Millisecond
		a := d.connect("token-of-anna-1")
		hold, _ := acmeHang()
		d.on("create", acmeFails(nil)) // it arrives, however slow this machine is
		d.on("created", hold)
		d.buy(a, "shop")
		if o := d.rest(); o.State != stateReady || d.acme.called("create") != 1 || d.acme.exist() != 1 {
			t.Errorf("%d servers: %+v", d.acme.exist(), o)
		}
	})

	t.Run("ThereIsNone", func(t *testing.T) {
		d, o := lost(t, "create", acmeFails(acmeCut), 0)
		if o.State != stateOrdering || !strings.Contains(o.Problem.EN, "nothing was opened") || strings.Contains(o.Problem.EN, "costs money") {
			t.Errorf("%+v", o)
		}
		if looked := time.Duration(d.acme.called("find")) * pause; d.acme.called("create") != 1 || d.acme.called("find") < 10 {
			t.Errorf("asked %d times, looked for it for %s", d.acme.called("create"), looked)
		}
		if told := d.heard.events(); len(told) != 1 || told[0].Severity != core.SeverityWarning || told[0].Body.EN != o.Problem.EN {
			t.Errorf("%+v", told)
		}
		looked := d.acme.called("find")
		d.on("create", nil)
		d.want("POST", "/rent/orders/"+o.ID+"/retry", nil, nil, 200, "")
		if o := d.rest(); o.State != stateReady || d.acme.called("create") != 2 || d.acme.exist() != 1 || d.acme.called("find") != looked+1 {
			t.Errorf("after another try: %d servers, looked %d times: %+v", d.acme.exist(), d.acme.called("find"), o)
		}
	})

	// The company was away. When it is back, its list is as old as before.
	t.Run("ItAppearsAfterTheTrouble", func(t *testing.T) {
		d := newDesk(t)
		a := d.connect("token-of-anna-1")
		d.acme.late = 20
		d.on("created", acmeFails(acmeCut))
		n := 0
		d.on("find", func(context.Context) error {
			if n++; n <= 30 { // a minute and a half
				return acmeCut
			}
			return nil
		})
		d.buy(a, "shop")
		if o := d.rest(); o.State != stateReady || d.acme.called("create") != 1 || d.acme.exist() != 1 {
			t.Errorf("%d servers: %+v", d.acme.exist(), o)
		}
	})

	t.Run("NobodyKnows", func(t *testing.T) {
		d := newDesk(t)
		a := d.connect("token-of-anna-1")
		d.on("created", acmeFails(acmeCut))
		d.on("find", acmeFails(acmeCut))
		d.buy(a, "shop")
		o := d.rest()
		if o.State != stateOrdering || !strings.Contains(o.Problem.EN, "not certain") || d.acme.called("create") != 1 {
			t.Errorf("%+v", o)
		}
		for range 2 { // as long as nobody knows, nothing is ordered again
			d.want("POST", "/rent/orders/"+o.ID+"/retry", nil, nil, 200, "")
			if o := d.rest(); o.State != stateOrdering || !strings.Contains(o.Problem.EN, "not certain") || d.acme.called("create") != 1 {
				t.Errorf("%+v", o)
			}
		}
		d.on("find", nil)
		d.want("POST", "/rent/orders/"+o.ID+"/retry", nil, nil, 200, "")
		if o := d.rest(); o.State != stateReady || d.acme.called("create") != 1 || d.acme.exist() != 1 {
			t.Errorf("%+v", o)
		}
	})
}

func TestTwins(t *testing.T) {
	d := newDesk(t)
	a := d.connect("token-of-anna-1")
	d.on("created", func(context.Context) error {
		d.acme.mu.Lock()
		defer d.acme.mu.Unlock()
		twin := *d.acme.rented[0]
		twin.ID = "twin"
		d.acme.rented = append(d.acme.rented, &twin)
		return acmeCut
	})
	d.buy(a, "shop")
	untouched := func(state string) {
		t.Helper()
		o := d.rest()
		if o.State != state || !strings.Contains(o.Problem.EN, "2 servers") || !strings.Contains(o.Problem.EN, "costs money") || d.acme.called("create") != 1 || d.acme.called("remove") != 0 || d.acme.exist() != 2 {
			t.Errorf("%d servers: %+v", d.acme.exist(), o)
		}
	}
	untouched(stateOrdering)
	path := "/rent/orders/" + d.rest().ID
	d.want("POST", path+"/retry", nil, nil, 200, "")
	untouched(stateOrdering)
	d.want("DELETE", path, form{"name": "shop"}, nil, 200, "")
	untouched(stateLeaving)

	d.acme.mu.Lock() // somebody deletes one of them at the company
	d.acme.rented = d.acme.rented[:1]
	d.acme.mu.Unlock()
	d.want("POST", path+"/retry", nil, nil, 200, "")
	if o := d.rest(); o.ID != "" || d.acme.exist() != 0 {
		t.Errorf("%d servers: %+v", d.acme.exist(), o)
	}
}

// Gocker may end at any moment, and then goes on where it was. It never asks for a second server.
func TestRestart(t *testing.T) {
	for call, asked := range map[string]int{"create": 2, "created": 1, "find": 1, "look": 1, "meet": 1, "join": 1, "prepare": 1} {
		t.Run(call, func(t *testing.T) {
			d := newDesk(t)
			a := d.connect("token-of-anna-1")
			hold, there := acmeHang()
			if call == "find" { // it ends for a second time while it still looks for the server
				d.on("created", acmeFails(acmeCut))
			}
			d.on(call, hold)
			d.buy(a, "shop")
			d.arrives(there)
			if !d.s.Busy() {
				t.Error("nobody knows that something is under way")
			}
			d.close()
			d.on(call, nil)
			ended := d.clock.now()
			var waited time.Duration
			first := func(ctx context.Context) error {
				if waited == 0 {
					waited = d.clock.now().Sub(ended)
				}
				return ctx.Err()
			}
			for _, call := range []string{"find", "look", "meet", "join"} {
				d.on(call, first)
			}
			d.open()
			o := d.rest()
			if o.State != stateReady || d.acme.called("create") != asked || d.acme.exist() != 1 {
				t.Errorf("%d servers, asked %d times: %+v", d.acme.exist(), d.acme.called("create"), o)
			}
			if waited < usual.settle {
				t.Errorf("the network got %s after the start", waited)
			}
			if told := d.heard.events(); len(told) != 1 || told[0].Severity != core.SeverityInfo {
				t.Errorf("a restart is no problem: %+v", told)
			}
		})
	}
	for _, call := range []string{"remove", "removed"} {
		t.Run(call, func(t *testing.T) {
			d := newDesk(t)
			d.buy(d.connect("token-of-anna-1"), "shop")
			o := d.rest()
			hold, there := acmeHang()
			d.on(call, hold)
			d.want("DELETE", "/rent/orders/"+o.ID, form{"name": "shop"}, nil, 200, "")
			d.arrives(there)
			d.close()
			d.on(call, nil)
			d.open()
			if o := d.rest(); o.ID != "" || d.acme.exist() != 0 || len(d.rack.list) != 0 {
				t.Errorf("%d servers: %+v", d.acme.exist(), o)
			}
		})
	}
}

// An order from long ago is not sent by itself: it may come out of an old backup, after its server was deleted.
func TestOldOrder(t *testing.T) {
	for _, call := range []string{"create", "created"} {
		t.Run(call, func(t *testing.T) {
			d := newDesk(t)
			hold, there := acmeHang()
			d.on(call, hold)
			d.buy(d.connect("token-of-anna-1"), "shop")
			d.arrives(there)
			d.close()
			d.on(call, nil)
			d.clock.pass(2 * time.Hour)
			d.open()
			o := d.rest()
			if call == "created" { // this one costs money already, so it is better to go on
				if o.State != stateReady || d.acme.called("create") != 1 {
					t.Errorf("%+v", o)
				}
				return
			}
			if o.State != stateOrdering || !strings.Contains(o.Problem.EN, "interrupted") || d.acme.called("create") != 1 || d.acme.exist() != 0 {
				t.Errorf("%d servers: %+v", d.acme.exist(), o)
			}
			d.want("POST", "/rent/orders/"+o.ID+"/retry", nil, nil, 200, "")
			if o := d.rest(); o.State != stateReady || d.acme.exist() != 1 {
				t.Errorf("%+v", o)
			}
		})
	}
}

// Gocker ended while the company made the server, and nobody knows when its list shows it. The time that passed since the
// question says nothing about that.
func TestRestartBeforeTheListKnows(t *testing.T) {
	d := newDesk(t)
	d.acme.late = 20
	hold, there := acmeHang()
	d.on("created", hold)
	d.buy(d.connect("token-of-anna-1"), "shop")
	d.arrives(there)
	d.close()
	d.on("created", nil)
	d.clock.pass(10 * time.Minute)
	d.open()
	if o := d.rest(); o.State != stateReady || d.acme.called("create") != 1 || d.acme.exist() != 1 {
		t.Errorf("%d servers: %+v", d.acme.exist(), o)
	}
}

// The order was written down, but whoever did it could not begin with it. The next request with the same word does.
func TestOrderNobodyBegan(t *testing.T) {
	d := newDesk(t)
	d.aside()
	a := d.connect("token-of-anna-1")
	o := d.deskAdded(a, "shop")
	if got := d.buy(a, "shop"); got.ID != o.ID {
		t.Errorf("another order: %+v", got)
	}
	if o := d.rest(); o.State != stateReady || d.acme.called("create") != 1 {
		t.Errorf("%+v", o)
	}
}

func TestTwoClicksOneServer(t *testing.T) {
	d := newDesk(t)
	a := d.connect("token-of-anna-1")
	var both sync.WaitGroup
	both.Add(2)
	var n atomic.Int32
	d.on("free", func(context.Context) error {
		if n.Add(1) <= 2 { // neither has seen an order of the other
			both.Done()
			both.Wait()
		}
		return nil
	})
	var wg sync.WaitGroup
	got := make([]struct{ Item orderView }, 2)
	for i := range got {
		wg.Go(func() {
			if code, why := d.call("POST", "/rent/orders", wants(a, "shop", "one-and-the-same"), &got[i]); code != 200 {
				t.Errorf("%d %s", code, why)
			}
		})
	}
	wg.Wait()
	o := d.rest()
	if got[0].Item.ID != o.ID || got[1].Item.ID != o.ID || o.State != stateReady || d.acme.called("create") != 1 {
		t.Errorf("%s and %s, asked %d times: %+v", got[0].Item.ID, got[1].Item.ID, d.acme.called("create"), o)
	}
	for _, name := range []string{"shop", "another"} {
		d.want("POST", "/rent/orders", wants(a, name, "one-and-the-same"), &got[0], 200, "")
		if got[0].Item.ID != o.ID || got[0].Item.State != stateReady {
			t.Errorf("the same word again: %+v", got[0].Item)
		}
	}
	d.want("POST", "/rent/orders", wants(a, "Shop", "another-word"), nil, 409, "name_taken")
	d.want("POST", "/rent/orders", wants(a, "blog", "short"), nil, 400, "bad_json")
	d.want("POST", "/rent/orders", wants("rac_nobody", "blog", "another-word"), nil, 404, "not_found")
	d.want("POST", "/rent/orders", wants(a, "", "another-word"), nil, 400, "bad_name")
	if d.rest(); d.acme.called("create") != 1 {
		t.Error("a second server")
	}
}

// Two orders with one name would become two servers that nobody can tell apart.
func TestNameOfAnOrderUnderWay(t *testing.T) {
	d := newDesk(t)
	a := d.connect("token-of-anna-1")
	hold, there := acmeHang()
	d.on("create", hold)
	d.buy(a, "shop")
	d.arrives(there)
	d.want("POST", "/rent/orders", wants(a, "SHOP", "another-word"), nil, 409, "name_taken")
}

func TestSeveralOrders(t *testing.T) {
	d := newDesk(t)
	a := d.connect("token-of-anna-1")
	var all sync.WaitGroup
	all.Add(3)
	d.on("created", func(context.Context) error { all.Done(); all.Wait(); return nil }) // nobody waits for another order
	for _, name := range []string{"one", "two", "three"} {
		d.buy(a, name)
	}
	d.eventually("three servers", func() bool {
		ready := 0
		for _, o := range d.list() {
			if o.State == stateReady {
				ready++
			}
		}
		return ready == 3
	})
}

func TestChangedPrice(t *testing.T) {
	d := newDesk(t)
	a := d.connect("token-of-anna-1")
	for _, c := range []struct {
		what  string
		wrong form
		why   string
	}{
		{"a lower price for a month", form{"price": form{"month": "3.49", "hour": "0.006"}}, "price_changed"},
		{"another price for an hour", form{"price": form{"month": "3.79", "hour": ""}}, "price_changed"},
		{"the same number, written differently", form{"price": form{"month": "3.790", "hour": "0.006"}}, "price_changed"},
		{"another currency", form{"currency": "USD"}, "price_changed"},
		{"another place", form{"place": "nbg"}, "price_changed"},
		{"sold out there", form{"size": "big"}, "sold_out"},
		{"a size nobody has", form{"size": "huge"}, "sold_out"},
		{"a place without servers", form{"place": "moon"}, "sold_out"},
		{"another system", form{"system": "windows"}, "system_gone"},
	} {
		in := wants(a, "shop", "once-for-shop")
		maps.Copy(in, c.wrong)
		if code, why := d.call("POST", "/rent/orders", in, nil); code != 409 || why != c.why {
			t.Errorf("%s: %d %s", c.what, code, why)
		}
	}
	if !strings.Contains(d.answers.String(), "3.79 EUR a month (0.006 EUR an hour)") {
		t.Error("nobody says the new price")
	}
	if d.rest().ID != "" || d.acme.called("create") != 0 {
		t.Fatal("something was ordered")
	}

	// Before Gocker asks for a server once more, the price has to be the one the person agreed to.
	d.on("create", acmeFails(acmeNo(402, "")))
	d.buy(a, "shop")
	o := d.rest()
	d.on("create", nil)
	d.acme.price = Price{"4.99", ""}
	d.want("POST", "/rent/orders/"+o.ID+"/retry", nil, nil, 200, "")
	if o = d.rest(); o.State != stateOrdering || !strings.Contains(o.Problem.EN, "costs 4.99 EUR a month now") || o.Price.Month != "3.79" || d.acme.called("create") != 1 {
		t.Errorf("%+v", o)
	}
	d.acme.price = Price{"3.79", "0.006"}
	d.want("POST", "/rent/orders/"+o.ID+"/retry", nil, nil, 200, "")
	if o = d.rest(); o.State != stateReady || d.acme.called("create") != 2 {
		t.Errorf("%+v", o)
	}
}

func TestRefusal(t *testing.T) {
	d := newDesk(t)
	d.on("create", acmeFails(acmeNo(422, "you have 10 servers, no more are allowed")))
	d.buy(d.connect("token-of-anna-1"), "shop")
	o := d.rest()
	if o.State != stateOrdering || !strings.Contains(o.Problem.EN, "you have 10 servers") || strings.Contains(o.Problem.EN, "costs money") || strings.Contains(o.Problem.EN, "certain") {
		t.Errorf("%+v", o)
	}
	if d.acme.called("create") != 1 || d.acme.called("find") != 1 {
		t.Errorf("asked %d times, looked %d times", d.acme.called("create"), d.acme.called("find"))
	}
	d.close()
	d.open() // it stays where it is until a person says so
	if o = d.rest(); d.acme.called("create") != 1 || o.Problem.IsZero() {
		t.Errorf("%+v", o)
	}
	// A company that repeats what it was sent.
	d.on("create", func(context.Context) error {
		return acmeNo(400, "bad request: Bearer token-of-anna-1, "+d.acme.wishes[len(d.acme.wishes)-1].Script)
	})
	d.want("POST", "/rent/orders/"+o.ID+"/retry", nil, nil, 200, "")
	if o = d.rest(); !strings.Contains(o.Problem.EN, "did not say why") {
		t.Errorf("%+v", o)
	}
	d.want("DELETE", "/rent/orders/"+o.ID, form{"name": "shop"}, nil, 200, "")
	if o = d.rest(); o.ID != "" || d.acme.called("remove") != 0 {
		t.Errorf("%+v", o)
	}
}

func TestDelete(t *testing.T) {
	for _, call := range []string{"create", "created", "created late", "find", "look", "meet", "join", "prepare", "ready"} {
		t.Run(call, func(t *testing.T) {
			d := newDesk(t)
			a := d.connect("token-of-anna-1")
			hold, there := acmeHang()
			switch call {
			case "created late":
				d.acme.late = 9
				d.on("created", hold)
			case "find":
				d.on("created", acmeFails(acmeCut))
				d.on("find", hold)
			case "ready":
			default:
				d.on(call, hold)
			}
			d.buy(a, "shop")
			if call == "ready" {
				d.rest()
			} else {
				d.arrives(there)
			}
			d.on("find", nil)
			path := "/rent/orders/" + d.list()[0].ID
			d.want("DELETE", path, form{"name": "Shop"}, nil, 400, "wrong_name")
			var got struct{ Item orderView }
			d.want("DELETE", path, form{"name": " shop "}, &got, 200, "")
			if got.Item.State != stateLeaving || got.Item.Listed {
				t.Errorf("%+v", got.Item)
			}
			if o := d.rest(); o.ID != "" || d.acme.exist() != 0 || len(d.rack.list) != 0 {
				t.Errorf("%d servers stay: %+v", d.acme.exist(), o)
			}
			if d.acme.clash || d.acme.called("create") != 1 {
				t.Errorf("asked %d times to make the server, and to delete it at the same moment: %v", d.acme.called("create"), d.acme.clash)
			}
			if actions, _ := d.audit(); !strings.HasSuffix(strings.Join(actions, " "), "rent.delete rent.deleted") {
				t.Error(actions)
			}
			d.on("create", nil)
			d.on("created", nil)
			d.on(call, nil)
			d.want("POST", "/rent/orders", wants(a, "shop", "another-word"), nil, 200, "") // the name is free again
			if o := d.rest(); o.State != stateReady {
				t.Errorf("%+v", o)
			}
		})
	}
}

// As long as an app runs on a server, nothing of it is deleted, and what was under way goes on.
func TestDeleteWithApps(t *testing.T) {
	d := newDesk(t)
	hold, there := acmeHang()
	d.on("prepare", hold)
	server := d.buy(d.connect("token-of-anna-1"), "shop").Server
	d.arrives(there)
	d.on("prepare", nil)
	d.rack.apps[server] = true
	path := "/rent/orders/" + d.list()[0].ID
	for range 2 {
		d.want("DELETE", path, form{"name": "shop"}, nil, 409, "server_in_use")
		if o := d.rest(); o.State != stateReady || !o.Listed || !o.Problem.IsZero() || d.acme.called("remove") != 0 || d.acme.exist() != 1 {
			t.Errorf("%+v", o)
		}
	}
	d.rack.apps[server] = false
	d.want("DELETE", path, form{"name": "shop"}, nil, 200, "")
	if o := d.rest(); o.ID != "" || d.acme.exist() != 0 {
		t.Errorf("%+v", o)
	}
}

func TestDeleteWhileTheCompanyIsAway(t *testing.T) {
	d := newDesk(t)
	d.buy(d.connect("token-of-anna-1"), "shop")
	path := "/rent/orders/" + d.rest().ID
	d.on("remove", acmeFails(acmeCut))
	d.want("DELETE", path, form{"name": "shop"}, nil, 200, "")
	stays := func() {
		t.Helper()
		o := d.rest()
		if o.State != stateLeaving || o.Listed || !strings.Contains(o.Problem.EN, "exists at Acme and costs money") || d.acme.exist() != 1 {
			t.Errorf("%+v", o)
		}
	}
	stays()
	asked := d.acme.called("remove")
	if asked < 2 {
		t.Error("it gave up at once")
	}
	if told := d.heard.events(); len(told) != 2 || told[1].Severity != core.SeverityWarning || !strings.Contains(told[1].Title.EN, "was not deleted") {
		t.Errorf("%+v", told)
	}
	d.close()
	d.open()
	if stays(); d.acme.called("remove") != asked {
		t.Error("it went on without a person")
	}
	d.want("POST", path+"/retry", nil, nil, 200, "")
	stays()
	d.want("DELETE", path, form{"name": "shop"}, nil, 200, "")
	stays()
	d.on("remove", nil)
	d.want("POST", path+"/retry", nil, nil, 200, "")
	if o := d.rest(); o.ID != "" || d.acme.exist() != 0 {
		t.Errorf("%+v", o)
	}
	d.want("POST", path+"/retry", nil, nil, 404, "not_found")
}

// Every step has an end, says what did not happen, and goes on at the same place.
func TestTooSlow(t *testing.T) {
	never := func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() }
	for _, c := range []struct {
		state, call, says string
		same              string // the call before, which is not needed again
	}{
		{stateStarting, "look", "has not started the server yet", "create"},
		{stateMeeting, "meet", "does not answer at 203.0.113.1", "look"},
		{statePreparing, "prepare", "Installing Docker", "meet"},
		{stateLeaving, "remove", "has not finished deleting", "prepare"},
	} {
		t.Run(c.state, func(t *testing.T) {
			d := newDesk(t)
			d.s.tm.limits = maps.Clone(usual.limits)
			d.s.tm.limits[c.state] = 20 * time.Millisecond
			d.on(c.call, never)
			d.buy(d.connect("token-of-anna-1"), "shop")
			o := d.rest()
			if c.state == stateLeaving {
				d.want("DELETE", "/rent/orders/"+o.ID, form{"name": "shop"}, nil, 200, "")
				o = d.rest()
			}
			if o.State != c.state || !strings.Contains(o.Problem.EN, c.says) || !strings.Contains(o.Problem.EN, "costs money") {
				t.Errorf("%+v", o)
			}
			before := d.acme.called(c.same) + d.rack.called(c.same)
			d.s.tm.limits[c.state] = time.Minute
			d.on(c.call, nil)
			d.want("POST", "/rent/orders/"+o.ID+"/retry", nil, nil, 200, "")
			if o = d.rest(); o.State != stateReady && c.state != stateLeaving || o.ID != "" && c.state == stateLeaving {
				t.Errorf("%+v", o)
			}
			if after := d.acme.called(c.same) + d.rack.called(c.same); after != before {
				t.Errorf("%s was asked again", c.same)
			}
		})
	}
}

func TestServerThatIsGone(t *testing.T) {
	d := newDesk(t)
	a := d.connect("token-of-anna-1")
	n := 0
	d.on("look", func(context.Context) error { // not everybody at the company knows a new server at once
		if n++; n < 5 {
			return errGone
		}
		return nil
	})
	d.buy(a, "shop")
	if o := d.rest(); o.State != stateReady {
		t.Errorf("%+v", o)
	}
	d.want("POST", "/rent/orders/"+d.rest().ID+"/forget", form{"name": "shop"}, nil, 200, "")

	d.on("look", acmeFails(errGone))
	d.buy(a, "blog")
	o := d.rest()
	if o.State != stateStarting || !strings.Contains(o.Problem.EN, "does not exist any more") || strings.Contains(o.Problem.EN, "costs money") {
		t.Errorf("%+v", o)
	}
	d.want("DELETE", "/rent/orders/"+o.ID, form{"name": "blog"}, nil, 200, "")
	if o = d.rest(); o.ID != "" {
		t.Errorf("%+v", o)
	}
}

func TestForget(t *testing.T) {
	d := newDesk(t)
	a := d.connect("token-of-anna-1")
	d.buy(a, "shop")
	o := d.rest()
	d.want("POST", "/rent/orders/"+o.ID+"/forget", form{"name": "blog"}, nil, 400, "wrong_name")
	d.want("POST", "/rent/orders/"+o.ID+"/forget", form{"name": "shop"}, nil, 200, "")
	if d.rest().ID != "" || d.acme.exist() != 1 || !d.rack.Has(o.Server) || d.acme.called("remove") != 0 {
		t.Error("more than the order went")
	}
	if _, all := d.audit(); !strings.Contains(all, `rent.forget ada@example.com`) || !strings.Contains(all[strings.Index(all, "rent.forget"):], d.acme.wishes[0].Name+" · m1 · 203.0.113.1") {
		t.Error("nobody can find out what is still there: ", all)
	}

	hold, there := acmeHang()
	d.on("create", hold)
	d.buy(a, "blog")
	d.arrives(there)
	d.want("POST", "/rent/orders/"+d.list()[0].ID+"/forget", form{"name": "blog"}, nil, 200, "")
	if d.rest().ID != "" {
		t.Error("it is still there")
	}
	if _, all := d.audit(); !strings.Contains(all[strings.LastIndex(all, "rent.forget"):], `"uncertain":true`) || strings.Count(all, "uncertain") != 1 {
		t.Error("nobody says that a server may be there: ", all)
	}
}

// What the company did must not be forgotten because our own disk is full.
func TestDatabaseInTrouble(t *testing.T) {
	storetest.FileOnly(t)
	d := newDesk(t)
	d.on("created", func(ctx context.Context) error {
		_, err := d.st.DB.ExecContext(ctx, `CREATE TRIGGER broken BEFORE UPDATE ON rent_orders BEGIN SELECT RAISE(ABORT, 'the disk is full'); END`)
		return err
	})
	d.buy(d.connect("token-of-anna-1"), "shop")
	d.eventually("the trouble", func() bool { return strings.Count(d.heard.text(), "cannot be written down") > 2 })
	if d.acme.called("look") != 0 {
		t.Error("it went on without writing down that there is a server")
	}
	if _, err := d.st.DB.Exec(`DROP TRIGGER broken`); err != nil {
		t.Fatal(err)
	}
	if o := d.rest(); o.State != stateReady || d.acme.called("create") != 1 || d.acme.called("find") != 0 {
		t.Errorf("%+v", o)
	}
}

func TestNothingBeginsAfterTheEnd(t *testing.T) {
	d := newDesk(t)
	a := d.connect("token-of-anna-1")
	d.s.Close()
	if o := d.buy(a, "shop"); o.State != stateOrdering || d.s.Busy() || d.acme.called("create") != 0 {
		t.Errorf("%+v", o)
	}
	d.close()
	d.open()
	if o := d.rest(); o.State != stateReady || d.acme.called("create") != 1 {
		t.Errorf("%+v", o)
	}
}

// A newer version may know states that this one does not.
func TestUnknownState(t *testing.T) {
	d := newDesk(t)
	d.buy(d.connect("token-of-anna-1"), "shop")
	d.rest()
	if _, err := d.st.DB.Exec(`UPDATE rent_orders SET state='dancing'`); err != nil {
		t.Fatal(err)
	}
	d.close()
	d.open()
	d.eventually("the start to be over", func() bool { return !d.s.Busy() })
	if all := d.list(); len(all) != 1 || all[0].State != "dancing" {
		t.Errorf("%+v", all)
	}
}

func TestHostNames(t *testing.T) {
	rule := regexp.MustCompile(`^[a-z][a-z0-9-]*-[a-z2-9]{7}$`)
	for name, want := range map[string]string{
		"shop": "shop", "İzmir Şubesi (2)": "izmir-subesi-2", "ILIK  çay": "ilik-cay", "2. sunucu": "server-2-sunucu",
		"": "server", "日本": "server", "--a--": "a", strings.Repeat("ab", 30): strings.Repeat("ab", 20), strings.Repeat("a", 39) + " b": strings.Repeat("a", 39),
	} {
		got := hostOf(name)
		if !rule.MatchString(got) || got[:len(got)-8] != want || len(got) > 50 || strings.Contains(got, "--") {
			t.Errorf("%q: %q", name, got)
		}
		if got == hostOf(name) {
			t.Errorf("%q twice", got)
		}
	}
	if m := markOf("a word"); !regexp.MustCompile(`^gocker-[a-z0-9-]{1,33}$`).MatchString(m) || m != markOf("a word") || m == markOf("another word") {
		t.Error(m)
	}
}

// Somebody took the server out of the list and added it again by hand. It has another ID there now, and apps.
func TestDeleteAServerThatCameBackByHand(t *testing.T) {
	d := newDesk(t)
	d.buy(d.connect("token-of-anna-1"), "shop")
	o := d.rest()
	d.rack.mu.Lock()
	j := d.rack.list[o.Server]
	delete(d.rack.list, o.Server)
	j.ID, j.Name = "srv_hand", "by hand"
	d.rack.list[j.ID], d.rack.apps[j.ID] = j, true
	d.rack.mu.Unlock()
	if o := d.rest(); !o.Listed || o.Server != "srv_hand" {
		t.Errorf("%+v", o)
	}
	d.want("DELETE", "/rent/orders/"+o.ID, form{"name": "shop"}, nil, 409, "server_in_use")
	if o := d.rest(); o.State != stateReady || d.acme.exist() != 1 {
		t.Fatalf("%d servers: %+v", d.acme.exist(), o)
	}
	d.rack.mu.Lock()
	delete(d.rack.apps, "srv_hand")
	d.rack.mu.Unlock()
	d.want("DELETE", "/rent/orders/"+o.ID, form{"name": "shop"}, nil, 200, "")
	if o := d.rest(); o.ID != "" || d.acme.exist() != 0 || len(d.rack.list) != 0 {
		t.Errorf("%d servers, %v: %+v", d.acme.exist(), d.rack.list, o)
	}
}

// The panel moved to a server it had opened, or the standby there took over. internal/backup then empties the ID.
func TestDeleteTheServerOfThePanel(t *testing.T) {
	d := newDesk(t)
	d.buy(d.connect("token-of-anna-1"), "shop")
	o := d.rest()
	d.rack.mu.Lock()
	clear(d.rack.list)
	d.rack.mu.Unlock()
	if _, err := d.st.DB.Exec(`UPDATE rent_orders SET server_id=''`); err != nil {
		t.Fatal(err)
	}
	if o := d.rest(); !o.Listed {
		t.Errorf("shown as if nobody used it: %+v", o)
	}
	d.want("DELETE", "/rent/orders/"+o.ID, form{"name": "shop"}, nil, 409, "panel_there")
	if o := d.rest(); o.State != stateReady || d.acme.exist() != 1 {
		t.Errorf("%d servers: %+v", d.acme.exist(), o)
	}
}
