package rent

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/boracomet/gocker/internal/store/storetest"
)

// aside ends Gocker and puts a service in its place that does not look for orders by itself.
func (d *desk) aside() {
	d.end()
	s := New(d.s.o)
	s.kinds, s.tm, s.now, s.wait = d.kinds, d.tm, d.clock.now, d.clock.wait
	d.s, d.end = s, s.Close
	d.route()
}

// deskAdded writes an order down that nobody began, as when Gocker had no time for it.
func (d *desk) deskAdded(account, name string) order {
	d.t.Helper()
	ctx := context.Background()
	o, err := d.s.agree(ctx, wanted{Account: account, Name: name, Place: "fsn", Size: "small", System: "ubuntu-24.04", Price: Price{"3.79", "0.006"}, Currency: "EUR"})
	if err != nil {
		d.t.Fatal(err)
	}
	o.Mark, o.By = markOf("once-for-"+name), "usr_ada"
	if err := d.s.add(ctx, &o); err != nil {
		d.t.Fatal(err)
	}
	return o
}

// The database is fast because it does not wait for the disk. After a power cut an order would be missing whose server
// exists already.
func TestOrdersSurviveAPowerCut(t *testing.T) {
	storetest.FileOnly(t)
	d := newDesk(t)
	a := d.connect("token-of-anna-1")
	if _, err := d.st.DB.Exec(`CREATE TABLE levels (what TEXT, level INTEGER);
		CREATE TRIGGER added AFTER INSERT ON rent_orders BEGIN INSERT INTO levels SELECT 'added', synchronous FROM pragma_synchronous; END;
		CREATE TRIGGER changed AFTER UPDATE ON rent_orders BEGIN INSERT INTO levels SELECT NEW.state, synchronous FROM pragma_synchronous; END`); err != nil {
		t.Fatal(err)
	}
	d.buy(a, "shop")
	if o := d.rest(); o.State != stateReady {
		t.Fatalf("%+v", o)
	}
	var all, fast int
	if err := d.st.DB.QueryRow(`SELECT COUNT(*), COUNT(CASE WHEN level<2 THEN 1 END) FROM levels`).Scan(&all, &fast); err != nil {
		t.Fatal(err)
	}
	if all < 5 || fast != 0 {
		t.Errorf("%d of %d times nobody waited for the disk", fast, all)
	}
}

// A key of another account that comes while a server is being ordered would hide that server for good.
func TestAnotherKeyWhileAServerIsOrdered(t *testing.T) {
	d := newDesk(t)
	a := d.connect("token-of-anna-1")
	d.on("create", acmeFails(acmeNo(402, "")))
	d.buy(a, "shop")
	o := d.rest()
	d.on("create", nil)
	there, on := make(chan struct{}, 9), make(chan struct{})
	d.on("offers", func(ctx context.Context) error { // it asks for the price once more, just before it orders
		there <- struct{}{}
		select {
		case <-on:
		case <-ctx.Done():
		}
		return ctx.Err()
	})
	d.want("POST", "/rent/orders/"+o.ID+"/retry", nil, nil, 200, "")
	d.arrives(there)
	d.want("PATCH", "/rent/accounts/"+a, form{"key": form{"token": "token-of-bert-1", "project": "7"}}, nil, 409, "order_under_way")
	d.want("PATCH", "/rent/accounts/"+a, form{"name": "Anna"}, nil, 200, "")
	close(on)
	if o := d.rest(); o.State != stateReady || d.acme.exist() != 1 {
		t.Errorf("%+v", o)
	}
}

// An order that begins and ends while the other key is tried has a server of which that question knew nothing.
func TestOrderWhileAnotherKeyIsTried(t *testing.T) {
	for _, call := range []string{"new", "again"} {
		t.Run(call, func(t *testing.T) {
			d := newDesk(t)
			a := d.connect("token-of-anna-1")
			if call == "again" {
				d.on("create", acmeFails(acmeNo(402, "")))
				d.buy(a, "shop")
				d.rest()
				d.on("create", nil)
			}
			d.on("check", func(context.Context) error {
				if call == "again" {
					d.want("POST", "/rent/orders/"+d.list()[0].ID+"/retry", nil, nil, 200, "")
				} else {
					d.buy(a, "shop")
				}
				if o := d.rest(); o.State != stateReady {
					t.Errorf("%+v", o)
				}
				return nil
			})
			d.want("PATCH", "/rent/accounts/"+a, form{"key": form{"token": "token-of-bert-1", "project": "7"}}, nil, 409, "order_under_way")
		})
	}
}

// Whoever keeps one of two servers must not lose it with the next click, and what is there must not be forgotten.
func TestTwinsWhileDeleting(t *testing.T) {
	d := newDesk(t)
	d.on("created", func(context.Context) error {
		d.acme.mu.Lock()
		defer d.acme.mu.Unlock()
		twin := *d.acme.rented[0]
		twin.ID = "twin"
		d.acme.rented = append(d.acme.rented, &twin)
		return acmeNo(422, "the second one is too much") // a no, but not to everything
	})
	d.buy(d.connect("token-of-anna-1"), "shop")
	o := d.rest()
	if !strings.Contains(o.Problem.EN, "which one you need") {
		t.Errorf("%+v", o)
	}
	d.want("DELETE", "/rent/orders/"+o.ID, form{"name": "shop"}, nil, 200, "")
	if o = d.rest(); o.State != stateLeaving || !strings.Contains(o.Problem.EN, "out of this list") || !strings.Contains(o.Problem.EN, "costs money") || d.acme.exist() != 2 {
		t.Errorf("%+v", o)
	}
	d.want("POST", "/rent/orders/"+o.ID+"/forget", form{"name": "shop"}, nil, 200, "")
	if _, all := d.audit(); !strings.Contains(all[strings.LastIndex(all, "rent.forget"):], `"uncertain":true`) {
		t.Error("nobody says that servers are there: ", all)
	}
}

// An order that shows no problem and that nobody works on goes on when a person presses "try again" or "delete".
func TestOrderThatStandsStill(t *testing.T) {
	for _, state := range []string{stateOrdering, stateLeaving} {
		t.Run(state, func(t *testing.T) {
			d := newDesk(t)
			d.aside()
			o := d.deskAdded(d.connect("token-of-anna-1"), "shop")
			o.State = state
			if err := d.s.write(context.Background(), &o); err != nil {
				t.Fatal(err)
			}
			if state == stateLeaving {
				d.want("DELETE", "/rent/orders/"+o.ID, form{"name": "shop"}, nil, 200, "")
				if o := d.rest(); o.ID != "" {
					t.Errorf("%+v", o)
				}
				return
			}
			d.want("POST", "/rent/orders/"+o.ID+"/retry", nil, nil, 200, "")
			if o := d.rest(); o.State != stateReady {
				t.Errorf("%+v", o)
			}
		})
	}
}

// When the database cannot be read for a moment, the order waits for it.
func TestOrderThatCannotBeRead(t *testing.T) {
	storetest.FileOnly(t)
	d := newDesk(t)
	d.aside()
	o := d.deskAdded(d.connect("token-of-anna-1"), "shop")
	if _, err := d.st.DB.Exec(`UPDATE rent_orders SET problem='{'`); err != nil {
		t.Fatal(err)
	}
	d.s.begin(o.ID, 0, true)
	d.eventually("the trouble", func() bool { return strings.Contains(d.heard.text(), "cannot be read") })
	if _, err := d.st.DB.Exec(`UPDATE rent_orders SET problem=''`); err != nil {
		t.Fatal(err)
	}
	if o := d.rest(); o.State != stateReady || d.acme.called("create") != 1 {
		t.Errorf("%+v", o)
	}
}

// What the panel remembers from a few minutes ago is good enough for looking, but not for buying.
func TestPriceIsAskedForAnew(t *testing.T) {
	d := newDesk(t)
	a := d.connect("token-of-anna-1")
	d.want("GET", "/rent/accounts/"+a+"/offers", nil, nil, 200, "")
	d.acme.mu.Lock()
	d.acme.price = Price{"4.99", "0.008"}
	d.acme.mu.Unlock()
	d.want("POST", "/rent/orders", wants(a, "shop", "once-for-shop"), nil, 409, "price_changed")
	if d.acme.called("create") != 0 {
		t.Error("it was ordered at a price nobody agreed to")
	}
}

func TestTwoOrdersWithOneName(t *testing.T) {
	d := newDesk(t)
	a := d.connect("token-of-anna-1")
	var mu sync.Mutex
	var both, all sync.WaitGroup
	both.Add(2)
	n := 0
	d.rack.on("free", func(context.Context) error { // each of them finds the name free
		mu.Lock()
		n++
		early := n <= 2
		mu.Unlock()
		if early {
			both.Done()
			both.Wait()
		}
		return nil
	})
	codes := make([]int, 2)
	for i, once := range []string{"one-word", "another-word"} {
		all.Go(func() { codes[i], _ = d.call("POST", "/rent/orders", wants(a, "shop", once), nil) })
	}
	all.Wait()
	if o := d.rest(); codes[0]+codes[1] != 200+409 || o.State != stateReady || d.acme.exist() != 1 {
		t.Errorf("%v, %d servers: %+v", codes, d.acme.exist(), o)
	}
}

// The question to make a server cannot always be called back. Nothing is decided before its end is known.
func TestDeleteWaitsForTheEnd(t *testing.T) {
	d := newDesk(t)
	there := make(chan struct{}, 1)
	d.on("created", func(ctx context.Context) error {
		there <- struct{}{}
		<-ctx.Done()
		for range 100 { // whoever does not wait has a moment to show it
			if o := d.list()[0]; o.State != stateOrdering {
				t.Errorf("decided while the server was being made: %+v", o)
				break
			}
			time.Sleep(time.Millisecond)
		}
		return nil // the answer comes all the same
	})
	d.buy(d.connect("token-of-anna-1"), "shop")
	d.arrives(there)
	looked := d.acme.called("find")
	d.want("DELETE", "/rent/orders/"+d.list()[0].ID, form{"name": "shop"}, nil, 200, "")
	if o := d.rest(); o.ID != "" || d.acme.exist() != 0 || d.acme.clash || d.acme.called("find") != looked {
		t.Errorf("%d servers, %d questions where it is: %+v", d.acme.exist(), d.acme.called("find")-looked, o)
	}
}

// A company may answer in a way nobody thought of. That must not end the panel, and again at every start.
func TestPanicIsAProblemOfTheOrder(t *testing.T) {
	d := newDesk(t)
	d.on("created", func(context.Context) error { panic("nobody thought of this") })
	d.buy(d.connect("token-of-anna-1"), "shop")
	if o := d.rest(); o.State != stateOrdering || !strings.Contains(o.Problem.EN, "not certain") {
		t.Errorf("%+v", o)
	}
	d.on("created", nil)
	d.want("POST", "/rent/orders/"+d.rest().ID+"/retry", nil, nil, 200, "")
	if o := d.rest(); o.State != stateReady || d.acme.exist() != 1 || d.acme.called("create") != 1 {
		t.Errorf("%+v", o)
	}
}
