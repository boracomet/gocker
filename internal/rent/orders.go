package rent

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"runtime/debug"
	"slices"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/httpx"
	"github.com/boracomet/gocker/internal/store"
)

// The states of an order. What one of them brought is in the database before the next begins, so that a power cut
// costs nothing but time.
const (
	stateOrdering  = "ordering"  // the company is asked to make the server
	stateStarting  = "starting"  // the server exists and costs money. It has to run and to get an address
	stateMeeting   = "meeting"   // it has to prove that it is the one we ordered
	statePreparing = "preparing" // it comes into the list and gets Docker
	stateReady     = "ready"
	stateLeaving   = "leaving" // a person decided to delete it
	stateGone      = ""        // nothing of it costs money any more. The row goes
)

// agreed is what a person saw and said yes to, and what else has to survive a restart.
type agreed struct {
	Place    Place  `json:"place"`
	Size     Size   `json:"size"`
	System   System `json:"system"`
	Price    Price  `json:"price"`
	Currency string `json:"currency"`
	Host     string `json:"host"`  // the name of the server at the company
	Asked    int64  `json:"asked"` // when the company was asked for a server of which we do not know whether it came to be. 0 = there is none we do not know
}

type order struct {
	ID, Account, Company, Mark, Name string
	Offer                            agreed
	Direct                           bool
	State                            string
	Problem                          core.Text // why it stopped, and waits for a person
	Remote, Address                  string    // at the company
	Port                             int
	Server                           string // its ID in our own list
	Secret                           string // sealed, "" as soon as the server is in the list
	HostKey                          string
	By                               string
	Created, Changed                 int64
}

func orderScope(id string) string { return "rent_orders:" + id }

// orders reads orders, the newest first.
func (s *Service) orders(ctx context.Context, where string, args ...any) ([]order, error) {
	rows, err := s.st.DB.QueryContext(ctx, `SELECT o.id, o.account_id, a.company, o.mark, o.name, o.offer, o.direct, o.state, o.problem, o.remote_id, o.address, o.port, o.server_id, o.secret_enc, o.host_key, o.created_by, o.created_at, o.changed_at
		FROM rent_orders o JOIN rent_accounts a ON a.id=o.account_id `+where+` ORDER BY o.created_at DESC, o.id`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []order
	for rows.Next() {
		var o order
		var offer, problem string
		if err := rows.Scan(&o.ID, &o.Account, &o.Company, &o.Mark, &o.Name, &offer, &o.Direct, &o.State, &problem, &o.Remote, &o.Address, &o.Port, &o.Server, &o.Secret, &o.HostKey, &o.By, &o.Created, &o.Changed); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(offer), &o.Offer); err != nil {
			return nil, err
		}
		if o.Problem, err = core.ReadText(problem); err != nil {
			return nil, err
		}
		out = append(out, o)
	}
	return out, rows.Err()
}

func (s *Service) order(ctx context.Context, column, value string) (order, error) {
	all, err := s.orders(ctx, `WHERE `+column+`=?`, value)
	if err != nil {
		return order{}, err
	}
	if len(all) == 0 {
		return order{}, core.ErrNotFound
	}
	return all[0], nil
}

// write puts down where an order is, also when the request or Gocker ends at this moment. It is on the disk when write
// returns: after a power cut nobody would know of a server that the company was asked for.
func (s *Service) write(ctx context.Context, o *order) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	if o.State == stateGone {
		return s.st.Durably(ctx, `DELETE FROM rent_orders WHERE id=?`, o.ID)
	}
	offer, err := json.Marshal(o.Offer)
	if err != nil {
		return err
	}
	o.Changed = s.now().UnixMilli()
	return s.st.Durably(ctx, `UPDATE rent_orders SET offer=?, state=?, problem=?, remote_id=?, address=?, port=?, secret_enc=?, host_key=?, changed_at=? WHERE id=?`,
		string(offer), o.State, o.Problem.JSON(), o.Remote, o.Address, o.Port, o.Secret, o.HostKey, o.Changed, o.ID)
}

// save is write for an order that is under way. It does not give up: what the company did must not be forgotten, and
// nothing more may happen before it is written down.
func (s *Service) save(ctx context.Context, o *order) error {
	for {
		err := s.write(ctx, o)
		if err == nil {
			return nil
		}
		slog.Error("an order for a server cannot be written down", "order", o.ID, "state", o.State, "machine", o.Remote, "err", err)
		if s.wait(ctx, pause) != nil {
			return err
		}
	}
}

type orderView struct {
	ID        string    `json:"id"`
	Account   string    `json:"account"`
	Company   string    `json:"company"`
	Name      string    `json:"name"`
	Place     Place     `json:"place"`
	Size      Size      `json:"size"`
	System    System    `json:"system"`
	Price     Price     `json:"price"`
	Currency  string    `json:"currency"`
	Direct    bool      `json:"direct"`
	State     string    `json:"state"`
	Problem   core.Text `json:"problem"`
	Address   string    `json:"address"`
	Server    string    `json:"server"`
	Listed    bool      `json:"listed"`
	CreatedAt int64     `json:"createdAt"`
	ChangedAt int64     `json:"changedAt"`
}

func (s *Service) view(o order) orderView {
	if s.kind(o.Company) == nil { // after a step back to an older version. It is not written down: a newer one goes on by itself
		o.Problem = errUnknown(o.Company).Message
	}
	id, listed := s.listed(o)
	return orderView{o.ID, o.Account, o.Company, o.Name, o.Offer.Place, o.Offer.Size, o.Offer.System, o.Offer.Price, o.Offer.Currency,
		o.Direct, o.State, o.Problem, o.Address, id, listed, o.Created, o.Changed}
}

// listed finds the server of an order in our list, "" is the machine of the panel. Since the order the panel may have moved
// there, or somebody may have taken the server out and added it again by hand.
func (s *Service) listed(o order) (id string, yes bool) {
	if o.HostKey != "" {
		if id, yes := s.o.Machines.Known(o.HostKey, o.Address); yes {
			return id, true
		}
	}
	return o.Server, s.o.Machines.Has(o.Server)
}

// record writes into the audit list what happened with an order, and what there is at the company.
func (s *Service) record(ctx context.Context, p *core.Principal, action string, o order) {
	company := o.Company
	if k := s.kind(o.Company); k != nil {
		company = k.Name
	}
	there := slices.DeleteFunc([]string{company, o.Offer.Host, o.Remote, o.Address}, func(v string) bool { return v == "" })
	detail := map[string]any{
		"name": o.Name, "host": strings.Join(there, " · "), "company": company, "machine": o.Remote, "mark": o.Mark, "server": o.Server,
		"place": o.Offer.Place.ID, "size": o.Offer.Size.ID, "price": o.Offer.Price.Month + " " + o.Offer.Currency,
	}
	if o.Offer.Asked != 0 { // there may be a server of which we know only the mark
		detail["uncertain"] = true
	}
	s.o.Audit.Record(ctx, p, action, "rent_order", o.ID, detail)
}

// wanted is what the page sends when somebody orders a server.
type wanted struct {
	Account  string `json:"account"`
	Name     string `json:"name"`
	Place    string `json:"place"`
	Size     string `json:"size"`
	System   string `json:"system"`
	Direct   bool   `json:"direct"`
	Price    Price  `json:"price"`
	Currency string `json:"currency"`
	Once     string `json:"once"`
}

func (s *Service) buy(c *gin.Context) {
	var in wanted
	if !httpx.Bind(c, &in) {
		return
	}
	o, err := s.place(c.Request.Context(), httpx.User(c), in)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, gin.H{"item": s.view(o)})
}

// place writes an order down and begins with it. A second request with the same word gets the first order, whatever
// went wrong with it on the way.
func (s *Service) place(ctx context.Context, p *core.Principal, in wanted) (order, error) {
	if len(in.Once) < 8 || len(in.Once) > 200 {
		return order{}, errUnread("once")
	}
	mark := markOf(in.Once)
	if o, err := s.order(ctx, "o.mark", mark); err == nil {
		s.begin(o.ID, 0, false) // in case the first request ended before it could
		return o, nil
	} else if !errors.Is(err, core.ErrNotFound) {
		return o, err
	}
	o, err := s.agree(ctx, in)
	ctx = context.WithoutCancel(ctx) // whoever ordered may go now
	if err == nil {
		o.Mark, o.By = mark, p.UserID
		err = s.add(ctx, &o)
	}
	if err != nil {
		if first, e := s.order(ctx, "o.mark", mark); e == nil {
			s.begin(first.ID, 0, false)
			return first, nil
		}
		return order{}, err
	}
	s.record(ctx, p, "rent.order", o)
	s.begin(o.ID, 0, true)
	return o, nil
}

// markOf makes the mark that the server carries at the company out of the word the page chose for this order.
func markOf(once string) string {
	sum := sha256.Sum256([]byte(once))
	return "gocker-" + hex.EncodeToString(sum[:16])
}

// agree makes an order out of what somebody chose, when the company offers exactly that at this moment.
func (s *Service) agree(ctx context.Context, in wanted) (order, error) {
	name := strings.TrimSpace(in.Name)
	if err := s.free(ctx, name); err != nil {
		return order{}, err
	}
	a, err := s.account(ctx, in.Account)
	if err != nil {
		return order{}, err
	}
	k := s.kind(a.Company)
	if k == nil {
		return order{}, errUnknown(a.Company)
	}
	now, err := s.offers(ctx, a.ID, true)
	if err != nil {
		return order{}, err
	}
	what, err := now.deal(k.Name, in)
	if err != nil {
		return order{}, err
	}
	what.Host = hostOf(name)
	o := order{ID: core.NewID("ren"), Account: a.ID, Company: a.Company, Name: name, Offer: what, Direct: in.Direct, State: stateOrdering, Port: 22, Server: core.NewID("srv")}
	o.Secret = s.st.Box.Seal(orderScope(o.ID), core.NewSecret(20))
	return o, nil
}

// free says why a server cannot get this name. An order that is under way holds on to its name, too.
func (s *Service) free(ctx context.Context, name string) error {
	if err := s.o.Machines.Free(name); err != nil {
		return err
	}
	others, err := s.orders(ctx, `WHERE o.state<>?`, stateReady)
	if err == nil && slices.ContainsFunc(others, func(o order) bool { return strings.EqualFold(o.Name, name) }) {
		return core.Conflict("name_taken", core.T("Another server already has this name.", "Bu adı başka bir sunucu kullanıyor."))
	}
	return err
}

func (s *Service) add(ctx context.Context, o *order) error {
	s.saving.Lock()
	defer s.saving.Unlock()
	if err := s.free(ctx, o.Name); err != nil { // the company took a moment to answer
		return err
	}
	offer, err := json.Marshal(o.Offer)
	if err != nil {
		return err
	}
	o.Created = s.now().UnixMilli()
	o.Changed = o.Created
	err = s.st.Durably(ctx, `INSERT INTO rent_orders (id, account_id, mark, name, offer, direct, state, port, server_id, secret_enc, created_by, created_at, changed_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		o.ID, o.Account, o.Mark, o.Name, string(offer), o.Direct, o.State, o.Port, o.Server, o.Secret, o.By, o.Created, o.Changed)
	if store.IsForeignKey(err) { // the account went at the same moment
		return core.ErrNotFound
	}
	return err
}

// deal finds what somebody chose among the offers, at the price they saw.
func (o Offers) deal(company string, in wanted) (agreed, error) {
	size := slices.IndexFunc(o.Sizes, func(v Size) bool { return v.ID == in.Size })
	place := slices.IndexFunc(o.Places, func(v Place) bool { return v.ID == in.Place })
	system := slices.IndexFunc(o.Systems, func(v System) bool { return v.ID == in.System })
	if system < 0 {
		return agreed{}, core.Conflict("system_gone", core.Tf("%s does not offer this system. Please choose another one.", "%s bu sistemi sunmuyor. Lütfen başka birini seçin.", company))
	}
	if size < 0 || place < 0 {
		return agreed{}, errSoldOut(company)
	}
	price, ok := o.Sizes[size].Prices[in.Place]
	if !ok {
		return agreed{}, errSoldOut(company)
	}
	if price != in.Price || o.Currency != in.Currency {
		return agreed{}, core.Conflict("price_changed", core.Tf("The price has changed. This server costs %s now, so nothing was ordered. Please look at it again and decide anew.",
			"Fiyat değişti. Bu sunucu artık %s tutuyor, bu yüzden hiçbir şey sipariş edilmedi. Lütfen yeniden bakıp kararınızı verin.", price.says(o.Currency)))
	}
	chosen := o.Sizes[size]
	chosen.Prices = map[string]Price{in.Place: price}
	return agreed{Place: o.Places[place], Size: chosen, System: o.Systems[system], Price: price, Currency: o.Currency}, nil
}

func (p Price) says(currency string) core.Text {
	if p.Hour == "" {
		return core.Tf("%s %s a month", "ayda %s %s", p.Month, currency)
	}
	return core.Tf("%s %s a month (%s %s an hour)", "ayda %s %s (saatte %s %s)", p.Month, currency, p.Hour, currency)
}

var plainLetters = strings.NewReplacer("ç", "c", "ğ", "g", "ı", "i", "ö", "o", "ş", "s", "ü", "u", "â", "a", "î", "i", "û", "u", "ä", "a", "á", "a", "é", "e", "è", "e", "ñ", "n", "ß", "ss")

// hostOf makes a host name out of a name. What it ends with keeps it apart from all others.
func hostOf(name string) string {
	name = plainLetters.Replace(strings.ToLower(strings.ReplaceAll(name, "İ", "i")))
	name = strings.Join(strings.FieldsFunc(name, func(r rune) bool { return (r < 'a' || r > 'z') && (r < '0' || r > '9') }), "-")
	if name == "" || name[0] < 'a' { // some companies want a letter at the beginning
		name = "server-" + name
	}
	return strings.Trim(name[:min(len(name), 40)], "-") + "-" + core.NewSecret(4)
}

// job is an order under way, or a person who decides about it. An order never has two.
type job struct {
	stop context.CancelFunc
	done chan struct{}
}

// resume goes on with the orders that were under way when Gocker ended.
func (s *Service) resume(ctx context.Context) error {
	all, err := s.orders(ctx, `WHERE o.state<>? AND o.problem=''`, stateReady)
	for _, o := range all {
		s.begin(o.ID, s.tm.settle, false)
	}
	return err
}

// begin goes on with an order until it is done, stops or Gocker ends. first means that nobody can have asked the
// company for this server yet. When the order is under way already, nothing happens.
func (s *Service) begin(id string, after time.Duration, first bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.run.Err() != nil || s.jobs[id] != nil {
		return
	}
	ctx, stop := context.WithCancel(s.run)
	j := &job{stop: stop, done: make(chan struct{})}
	s.jobs[id] = j
	s.wg.Go(func() {
		defer s.finish(id, j)
		if after == 0 || s.wait(ctx, after) == nil {
			s.work(ctx, id, first)
		}
	})
}

func (s *Service) finish(id string, j *job) {
	j.stop()
	s.mu.Lock()
	delete(s.jobs, id)
	s.mu.Unlock()
	close(j.done)
}

// decide stops an order that is under way, waits for its end and lets fn change it. So the company is never asked to
// make a server and to delete it at the same moment. Afterwards the order goes on, also when nothing came of it.
func (s *Service) decide(ctx context.Context, id string, fn func(context.Context, *order) error) (order, error) {
	j := &job{stop: func() {}, done: make(chan struct{})}
	for {
		s.mu.Lock()
		other := s.jobs[id]
		if other == nil {
			s.jobs[id] = j
			s.mu.Unlock()
			break
		}
		s.mu.Unlock()
		other.stop()
		<-other.done
	}
	defer s.begin(id, 0, false)
	defer s.finish(id, j)
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), s.tm.decide) // a decision is not taken halfway
	defer cancel()
	o, err := s.order(ctx, "o.id", id)
	if err == nil {
		err = fn(ctx, &o)
	}
	return o, err
}

// goes tells whether there is something to do for an order.
func (s *Service) goes(o order) bool {
	return o.Problem.IsZero() && s.tm.limits[o.State] > 0 && s.kind(o.Company) != nil
}

// work takes an order from step to step.
func (s *Service) work(ctx context.Context, id string, first bool) {
	o, err := s.order(ctx, "o.id", id)
	for err != nil {
		if ctx.Err() != nil || errors.Is(err, core.ErrNotFound) {
			return
		}
		slog.Error("an order for a server cannot be read", "order", id, "err", err)
		if s.wait(ctx, pause) != nil {
			return
		}
		o, err = s.order(ctx, "o.id", id)
	}
	first = first && o.Offer.Asked == 0
	for s.goes(o) {
		limited, cancel := context.WithTimeout(ctx, s.tm.limits[o.State])
		err := s.step(limited, &o, first)
		late := limited.Err() != nil
		cancel()
		first = false
		if ctx.Err() != nil { // somebody stopped it, or Gocker ends. That is no problem of the order
			return
		}
		if err != nil {
			var told *core.Error
			if late && !errors.As(err, &told) {
				err = errSlow(o, s.kind(o.Company).Name).With(err)
			}
			s.halt(ctx, &o, err)
			return
		}
	}
}

func (s *Service) step(ctx context.Context, o *order, first bool) (err error) {
	// Nothing above this goroutine catches a panic: it would end the panel and the apps, and again after every start,
	// because the order goes on then.
	defer func() {
		if v := recover(); v != nil {
			err = fmt.Errorf("panic: %v\n%s", v, debug.Stack())
		}
	}()
	switch o.State {
	case stateOrdering:
		return s.open(ctx, o, first)
	case stateStarting:
		return s.start(ctx, o)
	case stateMeeting:
		return s.meet(ctx, o)
	case statePreparing:
		return s.prepare(ctx, o)
	}
	return s.leave(ctx, o)
}

// open has the company make the server, once. Whenever it may have been asked before, we look for the server first.
func (s *Service) open(ctx context.Context, o *order, first bool) error {
	secret, err := s.st.Box.Open(orderScope(o.ID), o.Secret)
	if err != nil {
		return err
	}
	c, k, err := s.dial(ctx, o.Account, secret)
	if err != nil {
		return err
	}
	if !first {
		m, err := s.seek(ctx, c, k, o)
		if m != nil {
			return s.exists(ctx, o, *m)
		}
		if err == nil {
			err = s.still(ctx, k, *o)
		}
		if err != nil {
			return err
		}
	}
	w := wish{Mark: o.Mark, Name: o.Offer.Host, Place: o.Offer.Place.ID, Size: o.Offer.Size.ID, System: o.Offer.System.ID}
	if w.Key, err = s.o.Machines.Key(); err != nil {
		return err
	}
	if w.Script, err = s.o.Machines.FirstStart(secret); err != nil {
		return err
	}
	o.Offer.Asked = s.now().UnixMilli()
	if err := s.save(ctx, o); err != nil {
		return err
	}
	limited, cancel := context.WithTimeout(ctx, s.tm.create)
	defer cancel()
	m, err := c.create(limited, w)
	if m.ID != "" {
		return errors.Join(s.exists(ctx, o, m), err)
	}
	// Without a clear no the server may exist all the same. Also after a no we look once: a company may have refused
	// only the last of several requests.
	o.Offer.Asked = s.now().UnixMilli()
	status := refused(err).Status
	no := status >= 400 && status < 500
	if no {
		o.Offer.Asked = 0
	}
	if err := s.save(ctx, o); err != nil {
		return err
	}
	found, e := s.seek(ctx, c, k, o)
	switch {
	case found != nil:
		return s.exists(ctx, o, *found)
	case e != nil && (!no || errors.Is(e, twins)):
		return e
	case !no && (err == nil || passing(err)):
		return errLost(k.Name).With(err)
	}
	return err
}

// still makes sure that nothing is ordered that the person would not order today.
func (s *Service) still(ctx context.Context, k *kind, o order) error {
	if s.now().Sub(time.UnixMilli(o.Changed)) > s.tm.stale {
		return core.Conflict("order_stale", core.T("This order was interrupted for a long time, and no server was opened. Try again if you still want it.",
			"Bu sipariş uzun süre yarım kaldı ve sunucu açılmadı. Hâlâ istiyorsanız yeniden deneyin."))
	}
	now, err := s.offers(ctx, o.Account, true)
	if err == nil {
		_, err = now.deal(k.Name, wanted{Place: o.Offer.Place.ID, Size: o.Offer.Size.ID, System: o.Offer.System.ID, Price: o.Offer.Price, Currency: o.Offer.Currency})
	}
	return err
}

// seek looks for the server of an order by its mark. A company may not list a new server at once. So when an answer
// got lost, it is asked again and again before we believe that there is none.
func (s *Service) seek(ctx context.Context, c company, k *kind, o *order) (*machine, error) {
	lag, since := s.tm.lag, s.now() // not since we asked: the company may have been at work until a moment ago
	if o.Offer.Asked == 0 {
		lag = 0
	}
	var found []machine
	err := s.insist(ctx, func() (ok bool, err error) {
		if found, err = c.find(ctx, o.Mark); err != nil {
			since = s.now() // a company that comes back may be behind with its lists
		}
		return err == nil && (len(found) > 0 || s.now().Sub(since) >= lag), err
	})
	switch {
	case err != nil:
		return nil, err
	case len(found) > 1:
		o.Offer.Asked = s.now().UnixMilli() // there is something of which we do not know which one is ours
		if o.State == stateLeaving {
			return nil, core.Conflict(twins.Code, core.Tf("%s shows %d servers that belong to this one order. Each of them costs money, and Gocker did not touch them. If you need one of them, take the order out of this list and delete the others there. Otherwise delete them there until one is left, and try again: Gocker deletes that one.",
				"%s bu tek siparişe ait %d sunucu gösteriyor. Her biri ücretlendirilir ve Gocker hiçbirine dokunmadı. Birine ihtiyacınız varsa siparişi bu listeden çıkarın ve ötekileri orada silin. Yoksa orada tek sunucu kalana kadar silin ve yeniden deneyin: Kalanı Gocker siler.", k.Name, len(found)))
		}
		return nil, core.Conflict(twins.Code, core.Tf("%s shows %d servers that belong to this one order. Each of them costs money, and Gocker did not touch them. Look there which one you need, delete the others and try again.",
			"%s bu tek siparişe ait %d sunucu gösteriyor. Her biri ücretlendirilir ve Gocker hiçbirine dokunmadı. Orada hangisi gerekliyse onu bırakın, ötekileri silin ve yeniden deneyin.", k.Name, len(found)))
	case len(found) == 1:
		return &found[0], nil
	}
	o.Offer.Asked = 0
	return nil, nil
}

// twins is how an error says that a company has more than one server for an order.
var twins = &core.Error{Code: "order_twins"}

// insist asks until something is done. A company that does not answer gets some time, because nothing is lost
// meanwhile.
func (s *Service) insist(ctx context.Context, done func() (bool, error)) error {
	var since time.Time // of the trouble
	for {
		ok, err := done()
		switch {
		case ok:
			return nil
		case ctx.Err() != nil:
			return ctx.Err()
		case err == nil:
			since = time.Time{}
		case !passing(err):
			return err
		case since.IsZero():
			since = s.now()
		case s.now().Sub(since) > s.tm.away:
			return err
		}
		if err := s.wait(ctx, pause); err != nil {
			return err
		}
	}
}

// passing tells whether it may help to ask again: the company did not answer, is in trouble or wants us to wait.
func passing(err error) bool {
	if r := refused(err); r.Status != 0 {
		return r.Status < 400 || r.Status == http.StatusTooManyRequests || r.Status >= 500
	}
	var told *core.Error
	return !errors.As(err, &told) || told.Status >= 500
}

// exists writes down that there is a server. From now on it costs money.
func (s *Service) exists(ctx context.Context, o *order, m machine) error {
	o.learn(m)
	o.State, o.Offer.Asked = stateStarting, 0
	if err := s.save(ctx, o); err != nil {
		return err
	}
	s.record(ctx, nil, "rent.open", *o)
	return nil
}

func (o *order) learn(m machine) {
	if m.ID != "" {
		o.Remote = m.ID
	}
	if m.Address != "" {
		o.Address, o.Port = m.Address, cmp.Or(m.Port, 22)
	}
}

// start waits until the server runs and has an address.
func (s *Service) start(ctx context.Context, o *order) error {
	c, k, err := s.dial(ctx, o.Account)
	if err != nil {
		return err
	}
	began := s.now()
	err = s.insist(ctx, func() (bool, error) {
		m, err := c.look(ctx, o.Remote)
		if errors.Is(err, errGone) {
			if s.now().Sub(began) < s.tm.lag { // it is new, and not everybody there knows it yet
				return false, nil
			}
			return false, core.Conflict("server_gone", core.Tf("%s says that this server does not exist any more.", "%s bu sunucunun artık var olmadığını söylüyor.", k.Name)).With(err)
		}
		if err == nil {
			o.learn(m)
		}
		return err == nil && m.Running && m.Address != "", err
	})
	if err != nil {
		return err
	}
	o.State = stateMeeting
	return s.save(ctx, o)
}

// meet waits until the server has proven that it is ours, and remembers the key by which it is known from then on.
func (s *Service) meet(ctx context.Context, o *order) error {
	secret, err := s.st.Box.Open(orderScope(o.ID), o.Secret)
	if err != nil {
		return err
	}
	known, err := s.o.Machines.Meet(ctx, o.Address, o.Port, secret)
	if err != nil {
		return err
	}
	o.HostKey, o.State = known, statePreparing
	return s.save(ctx, o)
}

// prepare puts the server into the list and installs Docker there.
func (s *Service) prepare(ctx context.Context, o *order) error {
	if err := s.o.Machines.Join(ctx, Joining{ID: o.Server, Name: o.Name, Host: o.Address, Port: o.Port, HostKey: o.HostKey, Direct: o.Direct}); err != nil {
		return err
	}
	if o.Secret != "" { // nobody needs it any more
		o.Secret = ""
		if err := s.save(ctx, o); err != nil {
			return err
		}
	}
	if err := s.o.Machines.Prepare(ctx, o.Server); err != nil {
		return err
	}
	o.State = stateReady
	if err := s.save(ctx, o); err != nil {
		return err
	}
	s.record(ctx, nil, "rent.ready", *o)
	s.tell(ctx, *o, core.SeverityInfo, core.Tf("The server %s is ready", "%s sunucusu hazır", o.Name),
		core.Tf("It was opened at %s, is in the list of your servers and can run apps now.", "%s üzerinde açıldı, sunucularınızın listesinde ve artık uygulama çalıştırabilir.", s.kind(o.Company).Name))
	return nil
}

// leave deletes the server at the company. The order stays until the company says that it is gone.
func (s *Service) leave(ctx context.Context, o *order) error {
	c, k, err := s.dial(ctx, o.Account)
	if err != nil {
		return err
	}
	if o.Remote == "" {
		m, err := s.seek(ctx, c, k, o)
		if err != nil {
			return err
		}
		if m != nil {
			o.learn(*m)
			if err := s.save(ctx, o); err != nil {
				return err
			}
		}
	}
	if o.Remote != "" {
		if err := s.insist(ctx, func() (bool, error) { err := c.remove(ctx, o.Remote); return err == nil, err }); err != nil {
			return err
		}
	}
	o.State = stateGone
	if err := s.save(ctx, o); err != nil {
		return err
	}
	s.record(ctx, nil, "rent.deleted", *o)
	return nil
}

// halt writes down why an order does not go on, and tells people. It waits for a person from then on.
func (s *Service) halt(ctx context.Context, o *order, why error) {
	company := s.kind(o.Company).Name
	o.Problem = httpx.Message(why)
	switch {
	case errors.Is(why, errGone), errors.Is(why, twins):
	case o.Remote != "":
		o.Problem = core.Join(" ", o.Problem, core.Tf("The server exists at %s and costs money until it is deleted.", "Sunucu %s üzerinde var ve silinene kadar ücretlendirilir.", company))
	case o.Offer.Asked != 0:
		o.Problem = core.Join(" ", o.Problem, core.Tf("It is not certain whether %s opened the server. If it did, the server costs money. Gocker looks for it when you try again or delete the order.",
			"%s sunucuyu açtı mı, kesin değil. Açtıysa sunucu ücretlendirilir. Yeniden denediğinizde ya da siparişi sildiğinizde Gocker onu arar.", company))
	}
	if s.save(ctx, o) != nil || o.State == stateGone {
		return
	}
	slog.Warn("an order for a server stopped", "order", o.ID, "state", o.State, "err", why)
	title := core.Tf("Opening the server %s stopped", "%s sunucusunun açılması yarıda kaldı", o.Name)
	if o.State == stateLeaving {
		title = core.Tf("The server %s was not deleted", "%s sunucusu silinemedi", o.Name)
	}
	s.tell(ctx, *o, core.SeverityWarning, title, o.Problem)
}

func (s *Service) tell(ctx context.Context, o order, severity string, title, body core.Text) {
	s.o.Notify.Notify(context.WithoutCancel(ctx), core.Event{Kind: core.EventServerOrder, Severity: severity, Title: title, Body: body, Link: "/servers", Key: o.ID})
}

// named returns the order of a request in which a person typed the name of the server, so that nobody takes the wrong
// one.
func (s *Service) named(c *gin.Context) (order, bool) {
	var in struct {
		Name string `json:"name"`
	}
	if !httpx.Bind(c, &in) {
		return order{}, false
	}
	o, err := s.order(c.Request.Context(), "o.id", c.Param("id"))
	if err == nil && strings.TrimSpace(in.Name) != o.Name {
		err = core.Bad("name", "wrong_name", core.T("This is not the name of the server. Type it exactly as it is shown.", "Sunucunun adı bu değil. Gösterildiği gibi aynen yazın."))
	}
	if err != nil {
		httpx.Fail(c, err)
	}
	return o, err == nil
}

// remove deletes a server, in our list and at the company. As long as an app runs on it, nothing happens at all.
func (s *Service) remove(c *gin.Context) {
	o, ok := s.named(c)
	if !ok {
		return
	}
	if o.State != stateLeaving || !o.Problem.IsZero() {
		var err error
		o, err = s.decide(c.Request.Context(), o.ID, func(ctx context.Context, o *order) error {
			if s.kind(o.Company) == nil {
				return errUnknown(o.Company)
			}
			id, listed := s.listed(*o)
			if listed && id == "" {
				return errPanelThere
			}
			if listed {
				if err := s.o.Machines.Leave(ctx, id); err != nil {
					return err
				}
			}
			o.State, o.Problem = stateLeaving, core.Text{}
			return s.decided(ctx, httpx.User(c), "rent.delete", o)
		})
		if err != nil {
			httpx.Fail(c, err)
			return
		}
	} else {
		s.begin(o.ID, 0, false) // in case nobody works on it
	}
	httpx.OK(c, gin.H{"item": s.view(o)})
}

var errPanelThere = core.Conflict("panel_there", core.T("The panel itself runs on this server now. Deleting it would delete the panel and every app beside it, so nothing was deleted. Move the panel to another machine first.",
	"Panelin kendisi artık bu sunucuda çalışıyor. Silmek paneli ve yanındaki bütün uygulamaları da silerdi, bu yüzden hiçbir şey silinmedi. Önce paneli başka bir makineye taşıyın."))

// retry goes on with an order at the step where it stopped.
func (s *Service) retry(c *gin.Context) {
	o, err := s.order(c.Request.Context(), "o.id", c.Param("id"))
	if err == nil && s.kind(o.Company) == nil {
		err = errUnknown(o.Company)
	}
	if err == nil && o.Problem.IsZero() {
		s.begin(o.ID, 0, false) // in case nobody works on it
	} else if err == nil {
		o, err = s.decide(c.Request.Context(), o.ID, func(ctx context.Context, o *order) error {
			s.saving.Lock() // nobody changes the key of the account at this moment
			defer s.saving.Unlock()
			o.Problem = core.Text{}
			return s.decided(ctx, httpx.User(c), "rent.retry", o)
		})
	}
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, gin.H{"item": s.view(o)})
}

// forget only takes an order out of the list. The audit list keeps what may still be there at the company.
func (s *Service) forget(c *gin.Context) {
	o, ok := s.named(c)
	if !ok {
		return
	}
	_, err := s.decide(c.Request.Context(), o.ID, func(ctx context.Context, o *order) error {
		o.State = stateGone
		return s.decided(ctx, httpx.User(c), "rent.forget", o)
	})
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, nil)
}

// decided writes down what a person decided, before the order goes on.
func (s *Service) decided(ctx context.Context, p *core.Principal, action string, o *order) error {
	err := s.write(ctx, o)
	if err == nil {
		s.record(ctx, p, action, *o)
	}
	return err
}

// errSlow says what did not happen in time.
func errSlow(o order, company string) *core.Error {
	what := errAway(company).Message
	switch o.State {
	case stateStarting:
		what = core.Tf("%s has not started the server yet.", "%s sunucuyu henüz başlatmadı.", company)
	case stateMeeting:
		what = core.Tf("The server was started, but it does not answer at %s.", "Sunucu başlatıldı, ama %s adresinde yanıt vermiyor.", o.Address)
	case statePreparing:
		what = core.T("Installing Docker on the server takes too long.", "Sunucuya Docker kurulması çok uzun sürüyor.")
	case stateLeaving:
		what = core.Tf("%s has not finished deleting the server yet.", "%s sunucuyu silmeyi henüz bitirmedi.", company)
	}
	return core.Unavailable("too_slow", what)
}

func errLost(company string) *core.Error {
	return core.Unavailable("order_lost", core.Tf("%s did not answer when it was asked for the server. Gocker looked for the server there and found none, so nothing was opened.",
		"Sunucu istenirken %s yanıt vermedi. Gocker sunucuyu orada aradı ve bulamadı, yani hiçbir şey açılmadı.", company))
}
