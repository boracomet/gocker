package rent

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/boracomet/gocker/internal/core"
)

// Domains makes names lead to apps at the companies that keep their DNS, and proves to the certificate authority that a
// name is ours. It uses every connected account that can do that. Nothing works here in the background, except when
// something has to be cleaned up.
type Domains struct {
	s    *Service
	tm   spans
	ask  func(ctx context.Context, zone, name, text string) (know, lack, silent int) // how many name servers of a domain show a text
	wake chan struct{}

	mu     sync.Mutex
	loaded bool
	list   []keeper                 // the oldest first
	wanted bool                     // somebody used a list that is old
	tried  map[string]time.Time     // when an account was last asked for its domains, also in vain
	live   map[string]int           // texts a certificate waits for at this moment
	turns  map[string]chan struct{} // one change at a time in an account: some companies only take all records of a name at once
}

// keeper is an account that looks after domains.
type keeper struct {
	id, company string
	zones       []string
	everyone    bool
	asked       time.Time // when it last told its domains
}

type spans struct {
	fresh  time.Duration // a list of domains that is older is asked for again when somebody uses it
	undo   time.Duration // for putting something back in order after everything else
	again  time.Duration // until something is taken away that could not be taken away before; the pauses grow
	spread time.Duration // until all name servers of a domain show a new record. Some companies publish every few minutes
	blind  time.Duration // the same when they do not answer us at all, or some of them do not
	look   time.Duration // between the first two questions; the pauses grow
	slow   time.Duration // up to this
}

var usualSpans = spans{fresh: 6 * time.Hour, undo: 30 * time.Second, again: 10 * time.Minute, spread: 20 * time.Minute, blind: 5 * time.Minute, look: 3 * time.Second, slow: 20 * time.Second}

func newDomains(s *Service) *Domains {
	return &Domains{s: s, tm: usualSpans, ask: askServers, wake: make(chan struct{}, 1), tried: map[string]time.Time{}, live: map[string]int{}, turns: map[string]chan struct{}{}}
}

// Domains is what makes names lead to apps with the accounts of this service.
func (s *Service) Domains() *Domains { return s.names }

var errNoAddress = core.Conflict("no_public_address", core.T(
	"We cannot see a public address of this machine; it is probably behind a router. So a DNS record cannot lead to it.",
	"Bu makinenin dış adresi görülemiyor; büyük olasılıkla bir yönlendiricinin arkasında. Bu yüzden bir DNS kaydı ona götüremez."))

// keepers returns the accounts that look after domains.
func (d *Domains) keepers() []keeper {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.loaded {
		return d.list
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	all, err := d.s.accounts(ctx)
	if err != nil {
		slog.Error("the accounts that look after domains cannot be read", "err", err)
		return d.list // what we knew is better than a certificate that gives up
	}
	d.list = nil
	for _, a := range all {
		if k := d.s.kind(a.Company); k != nil && k.names != nil {
			d.list = append(d.list, keeper{id: a.ID, company: k.Name, zones: a.Zones, everyone: a.Everyone, asked: time.UnixMilli(a.zonesAt)})
		}
	}
	d.loaded = true
	return d.list
}

// changed makes the accounts be read again.
func (d *Domains) changed() {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.loaded = false
}

// use is keepers for somebody who relies on the domains. Old lists are asked for again meanwhile.
func (d *Domains) use() []keeper {
	all := d.keepers()
	d.mu.Lock()
	old := slices.ContainsFunc(all, d.old)
	d.wanted = d.wanted || old
	d.mu.Unlock()
	if old {
		d.Wake()
	}
	return all
}

// old leaves out an account that never told its domains: it was connected for servers, and nobody asked for more.
func (d *Domains) old(k keeper) bool { // d.mu is held
	if k.asked.UnixMilli() == 0 {
		return false
	}
	since := k.asked
	if t := d.tried[k.id]; t.After(since) {
		since = t
	}
	return d.s.now().Sub(since) > d.tm.fresh
}

// zoneOf finds the domain a name belongs to: the longest one of all accounts, and of the account that was connected
// first when several have it.
func (d *Domains) zoneOf(host string) (best keeper, zone string, ok bool) {
	for _, k := range d.use() {
		if z := core.DomainOf(host, k.zones); len(z) > len(zone) {
			best, zone = k, z
		}
	}
	return best, zone, zone != ""
}

// Zones lists the domains of all accounts.
func (d *Domains) Zones() []string {
	out := []string{}
	for _, k := range d.use() {
		out = append(out, k.zones...)
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// Everyone lists those of them that people who are not administrators may use for their apps.
func (d *Domains) Everyone() []string {
	return slices.DeleteFunc(d.Zones(), func(z string) bool { k, _, _ := d.zoneOf(z); return !k.everyone })
}

// Covers tells whether a name belongs to a domain of a connected account.
func (d *Domains) Covers(host string) bool {
	_, _, ok := d.zoneOf(host)
	return ok
}

// Tunnels, Through and Tunnel are the answers of companies that have no permanent tunnel.
func (d *Domains) Tunnels() []string { return nil }

func (d *Domains) Through(context.Context, string, bool) error { return core.ErrNoTunnel }

func (d *Domains) Tunnel(string) (open bool, problem core.Text) {
	return false, core.ErrNoTunnel.Message
}

// Wake makes Run look at once whether there is something to do.
func (d *Domains) Wake() {
	select {
	case d.wake <- struct{}{}:
	default:
	}
}

// Run takes away what was left behind and asks for old lists of domains again, when somebody uses them. It ends with ctx.
func (d *Domains) Run(ctx context.Context) {
	pause := d.tm.again
	for {
		var later <-chan time.Time
		if len(d.keepers()) > 0 {
			if d.sweep(ctx) { // perhaps for good: the domain may have gone to another company
				later = time.After(pause)
				pause = min(2*pause, d.tm.fresh)
			} else {
				pause = d.tm.again
			}
			d.refresh(ctx)
		}
		select {
		case <-ctx.Done():
			return
		case <-d.wake:
		case <-later:
		}
	}
}

func (d *Domains) refresh(ctx context.Context) {
	all := d.keepers()
	d.mu.Lock()
	due := []keeper{}
	if d.wanted {
		due = slices.DeleteFunc(slices.Clone(all), func(k keeper) bool { return !d.old(k) })
	}
	d.wanted = false
	d.mu.Unlock()
	for _, k := range due {
		if err := d.refill(ctx, k.id); err != nil && ctx.Err() == nil {
			slog.Warn("the domains of an account could not be read", "company", k.company, "err", err)
		}
	}
}

// refill asks an account which domains it looks after.
func (d *Domains) refill(ctx context.Context, id string) error {
	d.mu.Lock()
	d.tried[id] = d.s.now()
	d.mu.Unlock()
	a, err := d.s.account(ctx, id)
	if err != nil {
		return err
	}
	b, err := d.with(a)
	if err != nil {
		return err
	}
	if !a.Names { // it may only be allowed to look at them
		if err := b.try(ctx); err != nil {
			return err
		}
	}
	zones, err := b.zones(ctx)
	if err != nil {
		return err
	}
	return d.keep(ctx, a, zones)
}

// keep writes down the domains of an account, unless it has got another key since a was read.
func (d *Domains) keep(ctx context.Context, a account, zones []string) error {
	raw, err := json.Marshal(filled(zones))
	if err == nil {
		_, err = d.s.st.DB.ExecContext(ctx, `UPDATE rent_accounts SET zones=?, zones_at=? WHERE id=? AND key_enc=?`, string(raw), d.s.now().UnixMilli(), a.ID, a.sealed)
	}
	d.changed()
	return err
}

// enter waits for its turn in an account and opens the way to its DNS. Only then, because the account may have got
// another key meanwhile, or be gone.
func (d *Domains) enter(ctx context.Context, id string) (b book, done func(), err error) {
	if done, err = d.turn(ctx, id); err != nil {
		return nil, nil, err
	}
	a, err := d.s.account(ctx, id)
	if err == nil {
		b, err = d.with(a)
	} else if errors.Is(err, core.ErrNotFound) {
		err = core.ErrNoDomain.With(err)
	}
	if err != nil {
		done()
		return nil, nil, err
	}
	return b, done, nil
}

func (d *Domains) with(a account) (book, error) {
	k := d.s.kind(a.Company)
	if k == nil {
		return nil, errUnknown(a.Company)
	}
	words, err := d.s.openKey(a)
	if err != nil {
		return nil, err
	}
	return d.s.book(k, words)
}

// turn waits until nobody else changes records in an account.
func (d *Domains) turn(ctx context.Context, id string) (done func(), err error) {
	d.mu.Lock()
	t := d.turns[id]
	if t == nil {
		t = make(chan struct{}, 1)
		d.turns[id] = t
	}
	d.mu.Unlock()
	select {
	case t <- struct{}{}:
		return func() { <-t }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// entry is a record we made, or were about to make when Gocker ended.
type entry struct {
	id, account, zone string
	record
}

func (d *Domains) entries(ctx context.Context, where string, args ...any) ([]entry, error) {
	rows, err := d.s.st.DB.QueryContext(ctx, `SELECT id, account_id, zone, name, type, value FROM rent_records WHERE `+where+` ORDER BY created_at, id`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []entry
	for rows.Next() {
		var e entry
		if err := rows.Scan(&e.id, &e.account, &e.zone, &e.Name, &e.Type, &e.Value); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// stranded refuses a key with which records we made in an account could no longer be changed. A domain that was gone from
// there already does not count.
func (d *Domains) stranded(ctx context.Context, a account, can able) error {
	if unsure(can.names) {
		return nil
	}
	made, err := d.entries(ctx, `account_id=?`, a.ID)
	if err != nil {
		return err
	}
	for _, e := range made {
		if can.zones != nil && (slices.Contains(can.zones, e.zone) || !slices.Contains(a.Zones, e.zone)) {
			continue
		}
		why := inWords(can.names)
		if can.names == nil {
			why = core.Tf("It does not see the domain %s.", "%s alan adını görmüyor.", e.zone)
		}
		return core.Conflict("names_in_use", core.Tf("Gocker made DNS records with this account, such as the one for %s, and could no longer change them with this key. %s",
			"Gocker bu hesapla DNS kayıtları oluşturdu, örneğin %s için. Bu anahtarla onları artık değiştiremez. %s", e.Name, why)).With(can.names)
	}
	return nil
}

// note writes a record down before it is made. Otherwise nobody would know after a power cut that it is ours.
func (d *Domains) note(ctx context.Context, account, zone string, r record) error {
	return d.s.st.Durably(ctx, `INSERT INTO rent_records (id, account_id, zone, name, type, value, created_at) VALUES (?, ?, ?, ?, ?, ?, ?) ON CONFLICT DO NOTHING`,
		core.NewID("rec"), account, zone, r.Name, r.Type, r.Value, core.Now())
}

func (d *Domains) strike(ctx context.Context, id string) error {
	_, err := d.s.st.DB.ExecContext(ctx, `DELETE FROM rent_records WHERE id=?`, id)
	return err
}

// plain brings an address into one form, so that it can be compared.
func plain(r record) record {
	if ip, err := netip.ParseAddr(r.Value); err == nil && r.Type != "TXT" {
		r.Value = ip.String()
	}
	return r
}

func among(list []record, r record) bool {
	return slices.ContainsFunc(list, func(o record) bool { return plain(o).same(plain(r)) })
}

// Lead makes a name lead to IP addresses. A record that somebody else made is only replaced when that is wanted.
func (d *Domains) Lead(ctx context.Context, host string, ips []string, replace bool) error {
	var want []record
	for _, text := range ips {
		ip, err := netip.ParseAddr(text)
		if err != nil {
			continue
		}
		kind := "A"
		if ip = ip.Unmap(); ip.Is6() {
			kind = "AAAA"
		}
		if r := (record{Type: kind, Name: host, Value: ip.String(), TTL: 300}); !among(want, r) {
			want = append(want, r)
		}
	}
	if len(want) == 0 {
		return errNoAddress
	}
	k, zone, ok := d.zoneOf(host)
	if !ok {
		return core.ErrNoDomain
	}
	b, done, err := d.enter(ctx, k.id)
	if err != nil {
		return err
	}
	defer done()
	return d.settle(ctx, b, k, zone, host, want, replace)
}

// settle brings the addresses of a name into the wanted form. When that breaks off, it goes back to what was there.
func (d *Domains) settle(ctx context.Context, b book, k keeper, zone, host string, want []record, replace bool) error {
	have, err := b.records(ctx, zone, host)
	if err != nil {
		return err
	}
	noted, err := d.entries(ctx, `account_id=? AND zone=? AND name=? AND type<>'TXT'`, k.id, zone, host)
	if err != nil {
		return err
	}
	var ours, alias, old []record
	var strange []string
	for _, e := range noted {
		ours = append(ours, e.record)
	}
	for _, r := range have {
		switch {
		case r.Type == "TXT", among(want, r):
			continue
		case r.Type == "CNAME": // nothing can stand beside it
			alias = append(alias, r)
		default:
			old = append(old, r)
		}
		if !among(ours, r) {
			strange = append(strange, r.Value)
		}
	}
	if len(strange) > 0 && !replace {
		return core.Conflict("record_exists", core.Tf(
			"At %s this name already leads to %s. Replacing that takes whatever is there offline under this name.",
			"%s şirketinde bu ad zaten %s adresine götürüyor. Değiştirirseniz orada ne varsa bu adla artık açılmaz.", k.company, strings.Join(strange, ", ")))
	}
	var back []func(context.Context) error
	drop := func(list []record) error {
		for _, r := range list {
			back = append(back, func(ctx context.Context) error {
				now, err := b.records(ctx, zone, host)
				if err != nil || among(now, r) { // the company did not let it go
					return err
				}
				return b.add(ctx, zone, r)
			})
			if err := b.drop(ctx, zone, r); err != nil {
				return err
			}
		}
		return nil
	}
	add := func() error {
		for _, r := range want {
			if among(have, r) {
				continue
			}
			if err := d.note(ctx, k.id, zone, r); err != nil {
				return err
			}
			back = append(back, func(ctx context.Context) error {
				if err := b.drop(ctx, zone, r); err != nil {
					return err
				}
				_, err := d.s.st.DB.ExecContext(ctx, `DELETE FROM rent_records WHERE account_id=? AND zone=? AND name=? AND type=? AND value=?`, k.id, zone, r.Name, r.Type, r.Value)
				return err
			})
			if err := b.add(ctx, zone, r); err != nil {
				return err
			}
		}
		return nil
	}
	err = drop(alias)
	if err == nil {
		err = add()
	}
	if err == nil { // only now, so that the name leads somewhere all the time
		err = drop(old)
	}
	if err != nil {
		d.goBack(ctx, host, back)
		return err
	}
	for _, e := range noted {
		if !among(want, e.record) {
			err = errors.Join(err, d.strike(ctx, e.id))
		}
	}
	return err
}

// goBack undoes what was done, the last thing first. When the company does not answer now, nobody knows what stands
// there, and our notes about it stay.
func (d *Domains) goBack(ctx context.Context, host string, back []func(context.Context) error) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), d.tm.undo)
	defer cancel()
	for _, fn := range slices.Backward(back) {
		if err := fn(ctx); err != nil {
			slog.Warn("the DNS records of a name may be incomplete", "name", host, "err", err)
			return
		}
	}
}

// Forget removes the records we made for a name, unless an app has got the name again meanwhile. Others stay.
func (d *Domains) Forget(ctx context.Context, host string) error {
	all, err := d.entries(ctx, `name=? AND type<>'TXT'`, host)
	for _, e := range all {
		err = errors.Join(err, d.take(ctx, e))
	}
	return err
}

// take deletes a record of ours at its company when nobody needs it any more, and only then our note about it.
func (d *Domains) take(ctx context.Context, e entry) error {
	b, done, err := d.enter(ctx, e.account)
	if err != nil {
		return err
	}
	defer done()
	if needed, err := d.needed(ctx, e); err != nil || needed {
		return err
	}
	return d.remove(ctx, b, e)
}

func (d *Domains) remove(ctx context.Context, b book, e entry) error {
	if err := b.drop(ctx, e.zone, e.record); err != nil {
		return err
	}
	return d.strike(ctx, e.id)
}

// needed tells whether a certificate waits for a text, or an app has the name of an address. An app has its name
// before the record is made, so with the turn in the account the answer stays true.
func (d *Domains) needed(ctx context.Context, e entry) (yes bool, err error) {
	if e.Type == "TXT" {
		return d.waits(e.account, e.record) > 0, nil
	}
	err = d.s.st.DB.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM domains WHERE host=? AND via=?)`, e.Name, core.ViaRecord).Scan(&yes)
	return yes, err
}

// sweep takes away the texts no certificate waits for any more, such as those from before Gocker was killed. It tells
// whether some are left. Which names are gone is known to internal/deploy, which calls Forget until it works.
func (d *Domains) sweep(ctx context.Context) (left bool) {
	all, err := d.entries(ctx, `type='TXT'`)
	if err != nil {
		slog.Warn("the records for certificates cannot be read", "err", err)
		return true
	}
	for _, e := range all {
		if d.waits(e.account, e.record) > 0 {
			continue
		}
		if err := d.take(ctx, e); err != nil && ctx.Err() == nil {
			slog.Warn("a record for a certificate is still there", "name", e.Name, "err", err)
			left = true
		}
	}
	return left
}

// leave takes away the texts of an account that is about to go, also those a certificate waits for: nobody could do that
// afterwards. The addresses of names stay, so that no site goes offline by surprise. Nothing new is made there before
// done is called.
func (d *Domains) leave(ctx context.Context, id string) (done func()) {
	ctx, cancel := context.WithTimeout(ctx, d.tm.undo)
	defer cancel()
	b, done, err := d.enter(ctx, id)
	if err != nil {
		slog.Warn("records for certificates may stay at a company", "err", err)
		return func() {}
	}
	all, err := d.entries(ctx, `account_id=? AND type='TXT'`, id)
	for _, e := range all {
		d.hold(id, e.record, -d.waits(id, e.record))
		err = errors.Join(err, d.remove(ctx, b, e))
	}
	if err != nil {
		slog.Warn("records for certificates stay at a company", "err", err)
	}
	return done
}

func liveKey(account string, r record) string { return account + " " + r.Name + " " + r.Value }

// waits counts the certificates that wait for a text at this moment.
func (d *Domains) waits(account string, r record) int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.live[liveKey(account, r)]
}

func (d *Domains) hold(account string, r record, n int) {
	d.mu.Lock()
	defer d.mu.Unlock()
	key := liveKey(account, r)
	if d.live[key] += n; d.live[key] <= 0 {
		delete(d.live, key)
	}
}

// Prove shows a text under a name for as long as the certificate authority needs to see it. A name with a star and the
// one without it are proven in the same place, so there may be two texts at a time.
func (d *Domains) Prove(ctx context.Context, host, text string) (undo func(), err error) {
	k, zone, ok := d.zoneOf(host)
	if !ok {
		return nil, core.ErrNoDomain
	}
	r := record{Type: "TXT", Name: "_acme-challenge." + strings.TrimPrefix(host, "*."), Value: text, TTL: 60}
	d.hold(k.id, r, 1)
	undo = sync.OnceFunc(func() {
		d.hold(k.id, r, -1)
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), d.tm.undo)
		defer cancel()
		all, err := d.entries(ctx, `account_id=? AND name=? AND type='TXT' AND value=?`, k.id, r.Name, r.Value)
		for _, e := range all {
			err = errors.Join(err, d.take(ctx, e))
		}
		if err != nil {
			slog.Warn("a record for a certificate was not removed, trying again later", "name", r.Name, "err", err)
			d.Wake()
		}
	})
	if err = d.show(ctx, k, zone, r); err == nil {
		err = d.spread(ctx, k.company, zone, r)
	}
	if err != nil {
		undo()
		return nil, err
	}
	return undo, nil
}

func (d *Domains) show(ctx context.Context, k keeper, zone string, r record) error {
	b, done, err := d.enter(ctx, k.id)
	if err != nil {
		return err
	}
	defer done()
	if err := d.note(ctx, k.id, zone, r); err != nil {
		return err
	}
	have, err := b.records(ctx, zone, r.Name)
	if err != nil || among(have, r) { // the authority may ask for the same text again after a restart
		return err
	}
	return b.add(ctx, zone, r)
}

// spread waits until all name servers of a domain show a record. The authority asks only once and counts failures.
func (d *Domains) spread(ctx context.Context, company, zone string, r record) error {
	begin := d.s.now()
	for pause := d.tm.look; ; pause = min(pause*3/2, d.tm.slow) {
		know, lack, silent := d.ask(ctx, zone, r.Name, r.Value)
		took := d.s.now().Sub(begin)
		switch {
		case lack == 0 && know > 0 && silent == 0:
			return nil
		case lack == 0 && took >= d.tm.blind:
			return nil // perhaps this machine may not ask other name servers
		case took >= d.tm.spread:
			return core.Unavailable("record_not_seen", core.Tf(
				"%s took the record for the certificate, but the name servers of %s do not show it. We try again by ourselves. If it stays like this, another company probably looks after the DNS of this domain.",
				"%s sertifika için gereken kaydı aldı ama %s alan adının ad sunucuları onu göstermiyor. Kendiliğinden yeniden denenir. Böyle kalırsa bu alan adının DNS'ine büyük olasılıkla başka bir şirket bakıyordur.", company, zone))
		}
		if err := d.s.wait(ctx, pause); err != nil {
			return err
		}
	}
}

// askServers asks the name servers of a domain, not the one of this machine: that one remembers for a while that there
// was nothing.
func askServers(ctx context.Context, zone, name, text string) (know, lack, silent int) {
	return askThrough(ctx, net.DefaultResolver, "53", zone, name, text)
}

// askThrough finds the name servers with the resolver of this machine.
func askThrough(ctx context.Context, here *net.Resolver, port, zone, name, text string) (know, lack, silent int) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	servers, err := here.LookupNS(ctx, zone+".")
	if len(servers) == 0 { // many routers do not answer this question, so it says nothing about the record
		slog.Debug("no name servers found", "zone", zone, "err", err)
		return 0, 0, 1
	}
	said := make([]error, len(servers))
	var wg sync.WaitGroup
	for i, s := range servers {
		wg.Go(func() {
			r := net.Resolver{PreferGo: true, Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
				dialer := net.Dialer{Timeout: 3 * time.Second, Resolver: here}
				return dialer.DialContext(ctx, network, net.JoinHostPort(s.Host, port))
			}}
			found, err := r.LookupTXT(ctx, name+".")
			if err == nil && !slices.Contains(found, text) {
				err = &net.DNSError{Err: "another text", Name: name, IsNotFound: true}
			}
			said[i] = err
		})
	}
	wg.Wait()
	return tally(said)
}

// tally counts who shows a text, who says that there is none, and who says nothing.
func tally(said []error) (know, lack, silent int) {
	for _, err := range said {
		var no *net.DNSError
		switch {
		case err == nil:
			know++
		case errors.As(err, &no) && no.IsNotFound:
			lack++
		default:
			silent++
		}
	}
	return know, lack, silent
}

// tidyZones brings the names of domains into one form.
func tidyZones(all []string) []string {
	out := []string{}
	for _, z := range all {
		if z = strings.ToLower(strings.TrimSuffix(strings.TrimSpace(z), ".")); z != "" {
			out = append(out, z)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// hushed is a book that repeats no secrets, see quiet.
type hushed struct {
	book
	q quiet
}

func (h hushed) try(ctx context.Context) error { return h.q.hide(h.book.try(ctx)) }

func (h hushed) zones(ctx context.Context) ([]string, error) {
	all, err := h.book.zones(ctx)
	return tidyZones(all), h.q.hide(err)
}

func (h hushed) records(ctx context.Context, zone, name string) ([]record, error) {
	all, err := h.book.records(ctx, zone, name)
	return all, h.q.hide(err)
}

func (h hushed) add(ctx context.Context, zone string, r record) error {
	return h.q.hide(h.book.add(ctx, zone, r))
}

func (h hushed) drop(ctx context.Context, zone string, r record) error {
	return h.q.hide(h.book.drop(ctx, zone, r))
}
