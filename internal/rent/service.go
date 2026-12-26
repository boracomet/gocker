package rent

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/gin-gonic/gin"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/httpx"
	"github.com/boracomet/gocker/internal/store"
)

// Options is what New needs from the other modules.
type Options struct {
	Store    *store.Store
	Audit    core.Auditor
	Notify   core.Notifier
	Machines Machines
	Person   gin.HandlerFunc             // lets only people through, who typed their password a moment ago
	Base     func(company string) string // another address for the API of a company, for trials. "" = its own. May be nil
}

// timings are how long we wait for what.
type timings struct {
	settle time.Duration            // for the network, when Gocker starts together with the computer
	lag    time.Duration            // until the list of a company shows a new server for sure
	away   time.Duration            // for a company that does not answer
	create time.Duration            // for the one request that makes the server
	stale  time.Duration            // an interrupted order that is older is not sent by itself any more
	keep   time.Duration            // the offers of an account
	decide time.Duration            // for taking a server out of our own list
	limits map[string]time.Duration // for each state of an order. It normally works out several times over in that time
}

var usual = timings{
	settle: 5 * time.Second, lag: 2 * time.Minute, away: 2 * time.Minute, create: 5 * time.Minute, stale: time.Hour, keep: 10 * time.Minute, decide: 2 * time.Minute,
	limits: map[string]time.Duration{
		stateOrdering: 15 * time.Minute, stateStarting: 30 * time.Minute, stateMeeting: 15 * time.Minute,
		statePreparing: 30 * time.Minute, stateLeaving: 20 * time.Minute,
	},
}

// Service implements httpx.Module.
type Service struct {
	o     Options
	st    *store.Store
	kinds []*kind
	http  *http.Client
	tm    timings
	now   func() time.Time
	wait  func(ctx context.Context, d time.Duration) error // tests let time pass without waiting
	names *Domains

	saving sync.Mutex // one new account, key or order at a time, so that no two get the same key or name and no order begins with a key that goes

	mu      sync.Mutex
	run     context.Context // of everything that is under way
	end     context.CancelFunc
	wg      sync.WaitGroup
	jobs    map[string]*job   // by order
	shelves map[string]*shelf // by account
}

func New(o Options) *Service {
	if o.Person == nil {
		o.Person = func(c *gin.Context) { httpx.Fail(c, errPerson) }
	}
	s := &Service{o: o, st: o.Store, kinds: companies, http: client(), tm: usual, now: time.Now, wait: wait, jobs: map[string]*job{}, shelves: map[string]*shelf{}}
	s.run, s.end = context.WithCancel(context.Background())
	s.names = newDomains(s)
	return s
}

func wait(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// Routes implements httpx.Module.
func (s *Service) Routes(_, api *gin.RouterGroup) {
	a := api.Group("/rent", func(c *gin.Context) { // an account may be for servers, for domains or for both
		if p := httpx.User(c); !p.Can(core.CapServers) && !p.Can(core.CapSettings) {
			httpx.Fail(c, core.ErrForbidden)
		}
	})
	a.GET("", s.index)
	a.POST("/accounts", s.o.Person, s.connect)
	a.PATCH("/accounts/:id", s.o.Person, s.change)
	a.DELETE("/accounts/:id", s.o.Person, s.disconnect)
	a.POST("/accounts/:id/zones", s.zones)
	a.PUT("/accounts/:id/everyone", httpx.Need(core.CapSettings), s.everyone)
	g := a.Group("", httpx.Need(core.CapServers))
	g.GET("/accounts/:id/offers", s.show)
	p := g.Group("", s.o.Person)
	p.POST("/orders", s.buy)
	p.POST("/orders/:id/retry", s.retry)
	p.DELETE("/orders/:id", s.remove)
	p.POST("/orders/:id/forget", s.forget)
}

// Run goes on with the orders that were under way when Gocker ended, looks after the domains, and ends with ctx. Nothing
// works here while no order is under way and nobody uses a domain.
func (s *Service) Run(ctx context.Context) {
	defer s.Close()
	for {
		err := s.resume(ctx)
		if err == nil {
			break
		}
		slog.Error("the orders for servers cannot be read", "err", err)
		if s.wait(ctx, time.Minute) != nil {
			return
		}
	}
	s.names.Run(ctx)
}

// Close stops what is under way and waits until it is written down. The next start goes on with it.
func (s *Service) Close() {
	s.mu.Lock() // whoever begins something holds it and looks at the context, so nothing new begins after this
	s.end()
	s.mu.Unlock()
	s.wg.Wait()
}

// Busy tells whether an order is under way.
func (s *Service) Busy() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.jobs) > 0
}

// kind returns a company, nil when this version does not know it.
func (s *Service) kind(id string) *kind {
	for _, k := range s.kinds {
		if k.ID == id {
			return k
		}
	}
	return nil
}

type companyView struct {
	ID          string    `json:"id"`
	Name        string    `json:"name"`
	Servers     bool      `json:"servers"`
	Names       bool      `json:"names"`
	Fields      []Field   `json:"fields"`
	Make        string    `json:"make"`
	Rights      string    `json:"rights"`
	NamesRights string    `json:"namesRights"`
	Steps       []step    `json:"steps"`
	Note        core.Text `json:"note"`
	NamesNote   core.Text `json:"namesNote"`
	Net         bool      `json:"net"`
}

func (k *kind) view() companyView {
	v := companyView{ID: k.ID, Name: k.Name, Servers: k.open != nil, Names: k.names != nil, Fields: filled(k.Fields), Make: k.Make, Rights: k.Rights[0], NamesRights: k.Rights[1],
		Steps: k.steps(), Note: k.Note, NamesNote: k.NNote, Net: k.Net}
	if k.open == nil {
		v.NamesNote = k.Note
	}
	return v
}

func (s *Service) index(c *gin.Context) {
	ctx, all := c.Request.Context(), httpx.User(c).Can(core.CapServers)
	known := make([]companyView, 0, len(s.kinds))
	for _, k := range s.kinds {
		known = append(known, k.view())
	}
	accounts, err := s.accounts(ctx)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	var orders []order
	if all {
		orders, err = s.orders(ctx, "")
	} else { // whoever looks after the settings has to do with domains only
		known = slices.DeleteFunc(known, func(k companyView) bool { return !k.Names })
		accounts = slices.DeleteFunc(accounts, func(a account) bool { return !s.forNames(httpx.User(c), a) })
	}
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	views := make([]orderView, 0, len(orders))
	for _, o := range orders {
		views = append(views, s.view(o))
	}
	httpx.OK(c, gin.H{"companies": known, "accounts": accounts, "orders": views})
}

// filled makes a list that was never made an empty one, as JSON.
func filled[T any](list []T) []T {
	if list == nil {
		return []T{}
	}
	return list
}

// account is a connection to a company. Its key stays sealed until somebody asks the company something.
type account struct {
	ID        string   `json:"id"`
	Company   string   `json:"company"`
	Name      string   `json:"name"`
	Servers   bool     `json:"servers"` // its key may open servers, as far as we know
	Names     bool     `json:"names"`   // it told which domains it looks after
	Zones     []string `json:"zones"`
	Everyone  bool     `json:"everyone"` // whoever manages an app may use its domains
	CreatedAt int64    `json:"createdAt"`
	sealed    string
	zonesAt   int64 // when it told its domains, 0 = never
}

func keyScope(id string) string { return "rent_accounts:" + id }

// sealKey and openKey are the only ways in which the key of an account goes into the database and comes out of it.
func (s *Service) sealKey(id string, k key) (string, error) {
	raw, err := json.Marshal(k)
	if err != nil {
		return "", err
	}
	return s.st.Box.Seal(keyScope(id), string(raw)), nil
}

func (s *Service) openKey(a account) (k key, err error) {
	raw, err := s.st.Box.Open(keyScope(a.ID), a.sealed)
	if err != nil {
		return nil, err
	}
	return k, json.Unmarshal([]byte(raw), &k)
}

func (s *Service) accounts(ctx context.Context) ([]account, error) {
	rows, err := s.st.DB.QueryContext(ctx, `SELECT id, company, name, servers, zones, zones_at, everyone, created_at, key_enc FROM rent_accounts ORDER BY created_at, id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []account{}
	for rows.Next() {
		var a account
		var zones string
		if err := rows.Scan(&a.ID, &a.Company, &a.Name, &a.Servers, &zones, &a.zonesAt, &a.Everyone, &a.CreatedAt, &a.sealed); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(zones), &a.Zones); err != nil {
			return nil, err
		}
		a.Zones, a.Names = filled(a.Zones), a.zonesAt != 0
		out = append(out, a)
	}
	return out, rows.Err()
}

func (s *Service) account(ctx context.Context, id string) (account, error) {
	all, err := s.accounts(ctx)
	if err != nil {
		return account{}, err
	}
	if i := slices.IndexFunc(all, func(a account) bool { return a.ID == id }); i >= 0 {
		return all[i], nil
	}
	return account{}, core.ErrNotFound
}

const maxKey = 16 << 10 // the longest are files of about 3 KB

// fit checks what somebody typed against what the key of this company consists of. names: it is meant for domains, so
// what only servers need may be left out.
func (k *kind) fit(in map[string]string, names bool) (key, error) {
	out := key{}
	for _, f := range k.Fields {
		v, sent := in[f.ID]
		if !sent && names && f.Only == forServers {
			continue
		}
		if v = strings.TrimSpace(v); v == "" {
			return nil, core.Bad(f.ID, "key_missing", core.Tf("Please fill in “%s”.", "Lütfen “%s” alanını doldurun.", f.Label))
		}
		if len(v) > maxKey || !f.Long && strings.ContainsFunc(v, unicode.IsControl) {
			return nil, core.Bad(f.ID, "bad_key", core.Tf("“%s” does not look right. Please copy it again.", "“%s” doğru görünmüyor. Lütfen yeniden kopyalayın.", f.Label))
		}
		out[f.ID] = v
	}
	for id := range in {
		if _, ok := out[id]; !ok {
			return nil, errUnread("key")
		}
	}
	return out, nil
}

// lacks tells what servers need and somebody who only wanted names left out. What the key may do was not asked then.
func (k *kind) lacks(words key) error {
	for _, f := range k.Fields {
		if f.Only == forServers && words[f.ID] == "" {
			return core.Bad(f.ID, "key_missing", core.Tf("For servers Gocker also needs “%s”. Give the account another key and fill that in too.",
				"Sunucular için Gocker'a “%s” de gerekiyor. Hesaba başka bir anahtar verin ve bu alanı da doldurun.", f.Label)).With(errUnasked)
		}
	}
	return nil
}

// speak opens the way to a company. It repeats neither the key nor one of the other words in an error.
func (s *Service) speak(k *kind, words key, hushed ...string) (company, error) {
	if k.open == nil {
		return nil, errNoServers(k.Name)
	}
	if err := k.lacks(words); err != nil {
		return nil, err
	}
	q := quiet{name: k.Name, hushed: append(k.secrets(words), hushed...)}
	c, err := k.open(words, s.base(k, k.Base), s.http)
	if err != nil {
		return nil, q.hide(err)
	}
	q.company = c
	return q, nil
}

// book opens the way to the DNS a company keeps.
func (s *Service) book(k *kind, words key) (book, error) {
	if k.names == nil {
		return nil, errNoDNS(k.Name)
	}
	q := quiet{name: k.Name, hushed: k.secrets(words)}
	b, err := k.names(words, s.base(k, cmp.Or(k.NBase, k.Base)), s.http)
	if err != nil {
		return nil, q.hide(err)
	}
	return hushed{b, q}, nil
}

// forNames tells whether an account looks after domains, or could if p wants it: one that so far is only for servers
// does not concern people who may not open any.
func (s *Service) forNames(p *core.Principal, a account) bool {
	k := s.kind(a.Company)
	return k != nil && k.names != nil && (a.Names || k.open == nil || p.Can(core.CapServers))
}

// allow refuses people who may only change the settings, when servers hang on an account.
func (s *Service) allow(ctx context.Context, p *core.Principal, a account) error {
	if p.Can(core.CapServers) {
		return nil
	}
	if !s.forNames(p, a) {
		return core.ErrForbidden
	}
	held, err := s.orders(ctx, `WHERE o.account_id=?`, a.ID)
	if err == nil && len(held) > 0 {
		err = core.ErrForbidden
	}
	return err
}

// base is where the API of a company answers: at its own address, except in trials.
func (s *Service) base(k *kind, own string) string {
	if s.o.Base != nil {
		if other := s.o.Base(k.ID); other != "" {
			return other
		}
	}
	return own
}

// dial opens the way to the company of an account that is in the list.
func (s *Service) dial(ctx context.Context, id string, hushed ...string) (company, *kind, error) {
	a, err := s.account(ctx, id)
	if err != nil {
		return nil, nil, err
	}
	k := s.kind(a.Company)
	if k == nil {
		return nil, nil, errUnknown(a.Company)
	}
	words, err := s.openKey(a)
	if err != nil {
		return nil, nil, err
	}
	c, err := s.speak(k, words, hushed...)
	return c, k, err
}

// able is what a key turned out to be good for: why it opens no servers and why it changes no names, nil when it does.
type able struct {
	forNames       bool // what it was meant for
	servers, names error
	zones          []string // the domains it looks after, nil when it may not or nobody knows
}

// errUnasked stands for a question nobody asked.
var errUnasked = errors.New("rent: nobody asked")

// unsure tells whether an error leaves open what a key may do.
func unsure(err error) bool {
	var e *core.Error
	return err != nil && (!errors.As(err, &e) || e.Status >= 500)
}

// inWords is an error for people.
func inWords(err error) core.Text {
	var e *core.Error
	if errors.As(err, &e) {
		return e.Message
	}
	return core.Text{}
}

// try finds out what a key may do. names: it is meant for domains. servers: whoever asks may know whether it opens
// servers. A key that can do only the other of the two is welcome too; one that can do neither is refused, with the
// reason that belongs to what it was meant for.
func (s *Service) try(ctx context.Context, k *kind, words key, names, servers bool) (able, error) {
	can := able{forNames: names && k.names != nil || k.open == nil, servers: cmp.Or(k.lacks(words), errUnasked), names: errUnasked}
	first, second := s.tryServers, s.tryNames
	if can.forNames {
		first, second = second, first
	}
	err := first(ctx, k, words, &can)
	if unsure(err) || k.open == nil || k.names == nil || !servers {
		return can, err
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	if other := second(ctx, k, words, &can); other == nil {
		return can, nil
	}
	return can, err
}

func (s *Service) tryServers(ctx context.Context, k *kind, words key, can *able) error {
	c, err := s.speak(k, words)
	if err == nil {
		err = c.check(ctx)
	}
	can.servers = err
	return err
}

func (s *Service) tryNames(ctx context.Context, k *kind, words key, can *able) error {
	b, err := s.book(k, words)
	if err == nil {
		err = b.try(ctx)
	}
	if err == nil {
		can.zones, err = b.zones(ctx)
	}
	if err != nil {
		can.zones = nil
	} else if can.zones = filled(can.zones); len(can.zones) == 0 {
		err = core.Bad("key", "no_zones", core.Tf("This key sees no domain at %s. Add a domain there first, or give the key access to one.", "Bu anahtar %s şirketinde hiçbir alan adı görmüyor. Önce oraya bir alan adı ekleyin ya da anahtara birine erişim verin.", k.Name))
	}
	can.names = err
	return err
}

// said tells people what their key can do, where that is a question at all. A reason stands there only when it cannot do
// what it was meant for, or when nobody knows.
func (a able) said(k *kind) []core.Text {
	out := []core.Text{}
	if k.open == nil || k.names == nil {
		return out
	}
	switch {
	case a.servers == nil:
		out = append(out, core.T("The key can open servers.", "Anahtar sunucu açabilir."))
	case errors.Is(a.servers, errUnasked):
	case unsure(a.servers):
		out = append(out, core.T("Whether the key can open servers could not be checked.", "Anahtarın sunucu açıp açamadığı denetlenemedi."))
	default:
		out = append(out, core.T("The key cannot open servers.", "Anahtar sunucu açamaz."))
		if !a.forNames {
			out = append(out, inWords(a.servers))
		}
	}
	switch {
	case a.names == nil:
		out = append(out, core.T("The key can change the DNS of your domains there.", "Anahtar oradaki alan adlarınızın DNS kayıtlarını değiştirebilir."))
	case errors.Is(a.names, errUnasked):
	case unsure(a.names):
		out = append(out, core.T("Whether the key can change the DNS of domains could not be checked.", "Anahtarın alan adlarının DNS kayıtlarını değiştirip değiştiremediği denetlenemedi."))
	case a.zones != nil:
		if a.forNames {
			out = append(out, inWords(a.names))
		}
	default:
		out = append(out, core.T("The key cannot change the DNS of domains.", "Anahtar alan adlarının DNS kayıtlarını değiştiremez."))
		if a.forNames {
			out = append(out, inWords(a.names))
		}
	}
	return out
}

func (s *Service) connect(c *gin.Context) {
	var in struct {
		Company string            `json:"company"`
		Name    string            `json:"name"`
		Key     map[string]string `json:"key"`
		Names   bool              `json:"names"` // it is meant for domains
	}
	if !httpx.Bind(c, &in) {
		return
	}
	ctx, p := c.Request.Context(), httpx.User(c)
	k, name := s.kind(in.Company), strings.TrimSpace(in.Name)
	if !in.Names && !p.Can(core.CapServers) {
		httpx.Fail(c, core.ErrForbidden)
		return
	}
	if k == nil || in.Names && k.names == nil {
		httpx.Fail(c, errUnread("company"))
		return
	}
	words, err := k.fit(in.Key, in.Names)
	if err == nil && name != "" {
		err = checkLabel(name)
	}
	var can able
	if err == nil {
		can, err = s.try(ctx, k, words, in.Names, p.Can(core.CapServers))
	}
	var a account
	if err == nil {
		a, err = s.addAccount(ctx, p, k, name, words, can)
	}
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	s.names.changed()
	s.o.Audit.Record(ctx, p, "rent.connect", "rent_account", a.ID, map[string]any{"name": a.Name, "company": k.Name})
	httpx.OK(c, gin.H{"item": a, "can": can.said(k)})
}

// addAccount keeps an account whose key was tried. Without a name it is called as the company.
func (s *Service) addAccount(ctx context.Context, p *core.Principal, k *kind, name string, words key, can able) (account, error) {
	s.saving.Lock()
	defer s.saving.Unlock()
	all, err := s.accounts(ctx)
	if err == nil {
		err = s.unknown(all, k, words)
	}
	if err != nil {
		return account{}, err
	}
	if name == "" {
		name = k.Name
		for n := 2; slices.ContainsFunc(all, func(a account) bool { return strings.EqualFold(a.Name, name) }); n++ {
			name = k.Name + " " + strconv.Itoa(n)
		}
	}
	a := account{ID: core.NewID("rac"), Company: k.ID, Name: name, Servers: can.servers == nil, Names: can.zones != nil, Zones: filled(can.zones), CreatedAt: core.Now()}
	if len(all) > 0 { // the order of the accounts decides which one looks after a domain that several have
		a.CreatedAt = max(a.CreatedAt, all[len(all)-1].CreatedAt+1)
	}
	if a.Names {
		a.zonesAt = s.now().UnixMilli()
	}
	zones, err := json.Marshal(a.Zones)
	if err != nil {
		return account{}, err
	}
	if a.sealed, err = s.sealKey(a.ID, words); err != nil {
		return account{}, err
	}
	_, err = s.st.DB.ExecContext(ctx, `INSERT INTO rent_accounts (id, company, name, key_enc, servers, zones, zones_at, created_by, created_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`, a.ID, a.Company, a.Name, a.sealed, a.Servers, string(zones), a.zonesAt, p.UserID, a.CreatedAt)
	if store.IsUnique(err) {
		err = errAccountName
	}
	return a, err
}

// unknown refuses a key that another account has already: two of them would show every server twice.
func (s *Service) unknown(all []account, k *kind, words key) error {
	for _, a := range all {
		if a.Company != k.ID {
			continue
		}
		if had, err := s.openKey(a); err != nil {
			slog.Warn("the key of an account cannot be read", "account", a.Name, "err", err)
		} else if k.same(had, words) {
			return core.Conflict("account_known", core.Tf("This key is connected already, as “%s”.", "Bu anahtar “%s” adıyla zaten bağlı.", a.Name))
		}
	}
	return nil
}

// same tells whether two keys are the same one, also when what only servers need was left out of one of them.
func (k *kind) same(a, b key) bool {
	return !slices.ContainsFunc(k.Fields, func(f Field) bool {
		x, y := a[f.ID], b[f.ID]
		return x != y && (f.Only == "" || x != "" && y != "")
	})
}

func (s *Service) change(c *gin.Context) {
	var in struct {
		Name  *string           `json:"name"`
		Key   map[string]string `json:"key"`
		Names bool              `json:"names"` // as in connect
	}
	if !httpx.Bind(c, &in) {
		return
	}
	ctx := c.Request.Context()
	a, err := s.account(ctx, c.Param("id"))
	if err == nil {
		err = s.allow(ctx, httpx.User(c), a)
	}
	if err == nil && in.Name != nil {
		a.Name = strings.TrimSpace(*in.Name)
		err = checkLabel(a.Name)
	}
	said := []core.Text{}
	if err == nil && in.Key != nil {
		said, err = s.changeKey(ctx, a, in.Key, in.Names, httpx.User(c).Can(core.CapServers))
	} else if err == nil {
		_, err = s.st.DB.ExecContext(ctx, `UPDATE rent_accounts SET name=? WHERE id=?`, a.Name, a.ID)
	}
	if store.IsUnique(err) {
		err = errAccountName
	}
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	if now, err := s.account(ctx, a.ID); err == nil {
		a = now
	}
	s.o.Audit.Record(ctx, httpx.User(c), "rent.update", "rent_account", a.ID, map[string]any{"name": a.Name, "key": in.Key != nil})
	httpx.OK(c, gin.H{"item": a, "can": said})
}

// changeKey puts another key in the place of the one that is there, and keeps the name of a with it. It must open the
// same account at the company: with the key of another one we would lose sight of our servers, and they would go on
// costing money. It must also go on changing the DNS records we made there. said is what the new key can do.
func (s *Service) changeKey(ctx context.Context, a account, in map[string]string, names, servers bool) (said []core.Text, err error) {
	k := s.kind(a.Company)
	if k == nil {
		return nil, errUnknown(a.Company)
	}
	names = names || !servers
	words, err := k.fit(in, names)
	if err != nil {
		return nil, err
	}
	before, err := s.settled(ctx, a.ID)
	var can able
	if err == nil {
		can, err = s.try(ctx, k, words, names, servers)
	}
	if err == nil && len(before) > 0 && can.servers != nil && !unsure(can.servers) {
		err = can.servers // it may still see our servers, but not delete them
	}
	if err == nil {
		err = s.belongs(ctx, before, k, words)
	}
	if err != nil {
		return nil, err
	}
	s.saving.Lock()
	defer s.saving.Unlock()
	after, err := s.settled(ctx, a.ID)
	if err != nil {
		return nil, err
	}
	if !slices.EqualFunc(before, after, func(a, b order) bool { return a.ID == b.ID && a.Remote == b.Remote && a.Offer.Asked == b.Offer.Asked }) {
		return nil, errOrdering // what we asked the company about is no longer all there is
	}
	all, err := s.accounts(ctx)
	if err != nil {
		return nil, err
	}
	others := slices.DeleteFunc(all, func(o account) bool { return o.ID == a.ID })
	if err := s.unknown(others, k, words); err != nil {
		return nil, err
	}
	sealed, err := s.sealKey(a.ID, words)
	if err != nil {
		return nil, err
	}
	if err := s.names.stranded(ctx, a, can); err != nil {
		return nil, err
	}
	// What could not be found out stays as it was.
	if !unsure(can.servers) {
		a.Servers = can.servers == nil
	}
	if can.zones != nil {
		a.Zones, a.zonesAt = can.zones, s.now().UnixMilli()
	} else if !unsure(can.names) {
		a.Zones, a.zonesAt = []string{}, 0
	}
	zones, err := json.Marshal(a.Zones)
	if err == nil {
		_, err = s.st.DB.ExecContext(ctx, `UPDATE rent_accounts SET name=?, key_enc=?, servers=?, zones=?, zones_at=? WHERE id=?`, a.Name, sealed, a.Servers, string(zones), a.zonesAt, a.ID)
	}
	if err == nil {
		s.clear(a.ID)
		s.names.changed()
	}
	return can.said(k), err
}

// settled returns the orders of an account when none of them is just making a server.
func (s *Service) settled(ctx context.Context, id string) ([]order, error) {
	all, err := s.orders(ctx, `WHERE o.account_id=?`, id)
	if err == nil && slices.ContainsFunc(all, func(o order) bool { return o.State == stateOrdering && o.Problem.IsZero() }) {
		err = errOrdering
	}
	return all, err
}

// belongs looks for our servers with another key of their account. One that is found is proof enough.
func (s *Service) belongs(ctx context.Context, all []order, k *kind, words key) error {
	if len(all) == 0 {
		return nil
	}
	c, err := s.speak(k, words)
	if err != nil {
		return err
	}
	known, doubt := false, ""
	for _, o := range all {
		switch {
		case o.Remote != "":
			known = true
			if _, err = c.look(ctx, o.Remote); errors.Is(err, errGone) {
				continue
			}
		case o.Offer.Asked != 0:
			var found []machine
			if found, err = c.find(ctx, o.Mark); err == nil && len(found) == 0 {
				doubt = o.Name
				continue
			}
		default:
			continue
		}
		return err
	}
	if doubt != "" && !known {
		return core.Conflict("order_in_doubt", core.Tf("It is not certain yet whether %s opened the server %s, and with this key it cannot be found. First try that order again, delete it or take it out of the list.",
			"%s şirketinin %s sunucusunu açıp açmadığı henüz kesin değil ve bu anahtarla sunucu bulunamıyor. Önce o siparişi yeniden deneyin, silin ya da listeden çıkarın.", k.Name, doubt))
	}
	if !known {
		return nil
	}
	return core.Conflict("other_account", core.Tf("With this key none of your servers at %s can be found, so it belongs to another account. Connect that one as a new account.",
		"Bu anahtarla %s üzerindeki sunucularınızın hiçbiri bulunamıyor, yani başka bir hesaba ait. O hesabı yeni bir hesap olarak bağlayın.", k.Name))
}

func (s *Service) disconnect(c *gin.Context) {
	ctx := c.Request.Context()
	a, err := s.account(ctx, c.Param("id"))
	if err == nil {
		err = s.allow(ctx, httpx.User(c), a)
	}
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	if held, err := s.orders(ctx, `WHERE o.account_id=?`, a.ID); err != nil || len(held) > 0 {
		httpx.Fail(c, cmp.Or(err, error(errAccountUsed)))
		return
	}
	defer s.names.leave(ctx, a.ID)()
	// An order holds on to its account in the database too, so one that comes at this moment is noticed.
	if _, err = s.st.DB.ExecContext(ctx, `DELETE FROM rent_accounts WHERE id=?`, a.ID); store.IsForeignKey(err) {
		err = errAccountUsed
	}
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	s.clear(a.ID)
	s.names.changed()
	s.o.Audit.Record(ctx, httpx.User(c), "rent.disconnect", "rent_account", a.ID, map[string]any{"name": a.Name})
	httpx.OK(c, nil)
}

// zones asks an account again which domains it looks after.
func (s *Service) zones(c *gin.Context) {
	ctx := c.Request.Context()
	a, err := s.account(ctx, c.Param("id"))
	if err == nil && !s.forNames(httpx.User(c), a) {
		err = core.ErrNotFound
	}
	if err == nil {
		err = s.names.refill(ctx, a.ID)
	}
	if err == nil {
		a, err = s.account(ctx, a.ID)
	}
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, gin.H{"item": a})
}

// everyone decides whether people who manage an app may use the domains of an account for it.
func (s *Service) everyone(c *gin.Context) {
	var in struct {
		On bool `json:"on"`
	}
	if !httpx.Bind(c, &in) {
		return
	}
	ctx := c.Request.Context()
	a, err := s.account(ctx, c.Param("id"))
	if err == nil && !s.forNames(httpx.User(c), a) {
		err = core.ErrNotFound
	}
	if err == nil {
		_, err = s.st.DB.ExecContext(ctx, `UPDATE rent_accounts SET everyone=? WHERE id=?`, in.On, a.ID)
	}
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	s.names.changed()
	a.Everyone = in.On
	s.o.Audit.Record(ctx, httpx.User(c), "rent.everyone", "rent_account", a.ID, map[string]any{"name": a.Name, "on": in.On})
	httpx.OK(c, gin.H{"item": a})
}

func checkLabel(name string) error {
	if n := len([]rune(name)); n == 0 || n > 60 || strings.ContainsFunc(name, unicode.IsControl) {
		return core.Bad("name", "bad_name", core.T("Give the account a name of up to 60 characters.", "Hesaba en çok 60 karakterlik bir ad verin."))
	}
	return nil
}

// shelf keeps for a while what can be opened with an account, so that looking around does not ask the company again and
// again.
type shelf struct {
	turn chan struct{} // whoever puts something in may ask the company
	at   time.Time     // when the question began; this and got are guarded by Service.mu
	got  Offers
}

func (s *Service) show(c *gin.Context) {
	got, err := s.offers(c.Request.Context(), c.Param("id"), c.Query("fresh") == "1")
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, got)
}

// offers returns what can be opened with an account. fresh means as it is at this moment. Two who ask at the same time
// share one answer.
func (s *Service) offers(ctx context.Context, id string, fresh bool) (Offers, error) {
	if _, err := s.account(ctx, id); err != nil {
		return Offers{}, err
	}
	since := s.now()
	if !fresh {
		since = since.Add(-s.tm.keep)
	}
	s.mu.Lock()
	sh := s.shelves[id]
	if sh == nil {
		sh = &shelf{turn: make(chan struct{}, 1)}
		s.shelves[id] = sh
	}
	s.mu.Unlock()
	select {
	case sh.turn <- struct{}{}:
		defer func() { <-sh.turn }()
	case <-ctx.Done():
		return Offers{}, ctx.Err()
	}
	s.mu.Lock()
	at, got := sh.at, sh.got
	s.mu.Unlock()
	if !at.Before(since) {
		return got, nil
	}
	at = s.now()
	got, err := s.ask(ctx, id)
	if err != nil {
		return Offers{}, err
	}
	s.mu.Lock()
	sh.at, sh.got = at, got
	s.mu.Unlock()
	time.AfterFunc(s.tm.keep, func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.shelves[id] == sh && sh.at.Equal(at) {
			delete(s.shelves, id)
		}
	})
	return got, nil
}

func (s *Service) ask(ctx context.Context, id string) (Offers, error) {
	a, err := s.account(ctx, id)
	if err != nil {
		return Offers{}, err
	}
	c, _, err := s.dial(ctx, id)
	if err == nil && !a.Servers { // it could not open any when it was connected; the company may have given it the right since
		if err = c.check(ctx); err == nil {
			_, err = s.st.DB.ExecContext(ctx, `UPDATE rent_accounts SET servers=1 WHERE id=? AND key_enc=?`, a.ID, a.sealed)
		}
	}
	if err != nil {
		return Offers{}, err
	}
	got, err := c.offers(ctx)
	if err != nil {
		return Offers{}, err
	}
	got.tidy()
	got.Places, got.Sizes, got.Systems = filled(got.Places), filled(got.Sizes), filled(got.Systems)
	return got, nil
}

// clear forgets the offers of an account.
func (s *Service) clear(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.shelves, id)
}

// quiet is a company that does not repeat secrets. Some quote what they were sent when they refuse it.
type quiet struct {
	company
	name   string
	hushed []string
}

// secrets are the parts of a key that must not stand in an error, line by line.
func (k *kind) secrets(words key) (out []string) {
	for _, f := range k.Fields {
		if !f.Secret {
			continue
		}
		for line := range strings.Lines(words[f.ID]) {
			if line = strings.TrimSpace(line); len(line) > 5 {
				out = append(out, line)
			}
		}
	}
	return out
}

func (q quiet) hide(err error) error {
	if err == nil {
		return nil
	}
	said := err.Error()
	if !slices.ContainsFunc(q.hushed, func(v string) bool { return strings.Contains(said, v) }) {
		return err
	}
	return (&wire{name: q.name}).no(refused(err).Status, nil)
}

func (q quiet) check(ctx context.Context) error { return q.hide(q.company.check(ctx)) }

func (q quiet) offers(ctx context.Context) (Offers, error) {
	o, err := q.company.offers(ctx)
	return o, q.hide(err)
}

func (q quiet) create(ctx context.Context, w wish) (machine, error) {
	m, err := q.company.create(ctx, w)
	return m, q.hide(err)
}

func (q quiet) find(ctx context.Context, mark string) ([]machine, error) {
	found, err := q.company.find(ctx, mark)
	return found, q.hide(err)
}

func (q quiet) look(ctx context.Context, id string) (machine, error) {
	m, err := q.company.look(ctx, id)
	return m, q.hide(err)
}

func (q quiet) remove(ctx context.Context, id string) error { return q.hide(q.company.remove(ctx, id)) }

var (
	errPerson      = &core.Error{Status: 403, Code: "confirm_required", Message: core.T("Please type your password again to continue.", "Devam etmek için lütfen şifrenizi yeniden yazın.")}
	errAccountName = core.Conflict("name_taken", core.T("Another account already has this name.", "Bu adı başka bir hesap kullanıyor."))
	errOrdering    = core.Conflict("order_under_way", core.T("A server is being ordered with this account at the moment. Please change the key when that is done.", "Şu anda bu hesapla bir sunucu sipariş ediliyor. Lütfen anahtarı bu iş bitince değiştirin."))
	errAccountUsed = core.Conflict("account_in_use", core.T("Servers that were opened with this account are still in the list. Delete them first, or take them out of the list.", "Bu hesapla açılan sunucular hâlâ listede. Önce onları silin ya da listeden çıkarın."))
)

func errUnread(field string) *core.Error {
	return core.Bad(field, "bad_json", core.T("The panel sent something we could not read. Reload the page and try again.", "Panel okuyamadığımız bir şey gönderdi. Sayfayı yenileyip tekrar deneyin."))
}

func errUnknown(company string) *core.Error {
	return core.Conflict("unknown_company", core.Tf("This version of Gocker does not know the company “%s”. Update Gocker to go on.", "Gocker'ın bu sürümü “%s” şirketini tanımıyor. Devam etmek için Gocker'ı güncelleyin.", company))
}

func errNoServers(company string) *core.Error {
	return core.Conflict("no_servers", core.Tf("%s rents out no servers.", "%s kiralık sunucu sunmuyor.", company))
}

func errNoDNS(company string) *core.Error {
	return core.Conflict("no_names", core.Tf("%s keeps no DNS that Gocker can change.", "%s, Gocker'ın değiştirebileceği bir DNS tutmuyor.", company))
}
