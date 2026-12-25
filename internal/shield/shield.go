// Package shield keeps attackers away: it watches how visitors behave, shuts out who attacks, closes apps for countries,
// and on Linux sets up the firewall of the kernel.
package shield

import (
	"context"
	"crypto/rand"
	"errors"
	"io/fs"
	"log/slog"
	"maps"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/httpx"
	"github.com/boracomet/gocker/internal/proxy"
	"github.com/boracomet/gocker/internal/store"
)

const (
	settingShield = "shield"
	settingWall   = core.SettingWall

	countriesOff   = "off"
	countriesBlock = "block"
	countriesOnly  = "only"

	checkAuto   = "auto"
	checkAlways = "always"
	checkNever  = "never"

	firstBan = 15 * time.Minute // each further one of the same address is four times as long
	longest  = 24 * time.Hour
	remember = 7 * 24 * time.Hour // after the end of a ban
	maxBans  = 20000
)

// Options is what New needs.
type Options struct {
	Store   *store.Store
	Audit   core.Auditor
	Notify  core.Notifier
	Confirm gin.HandlerFunc
	Dir     string // for the list of countries
	Machine Machine
}

// Countries closes apps for some countries, or for all others.
type Countries struct {
	Mode string   `json:"mode"` // off, block, only
	List []string `json:"list"` // two letters each
}

// AppRule is what is different for one app.
type AppRule struct {
	Countries *Countries `json:"countries"` // null = the same as for all
	Check     string     `json:"check"`     // whether browsers are checked: auto (during an attack), always, never
}

// Settings is what people choose about visitors.
type Settings struct {
	Auto      bool               `json:"auto"` // shut out attackers without being asked
	Strength  string             `json:"strength"`
	Countries Countries          `json:"countries"`
	Always    []string           `json:"always"` // addresses that are never stopped
	Apps      map[string]AppRule `json:"apps"`

	always []netip.Prefix
	lands  map[string]land
}

func (s Settings) copy() Settings {
	s.Always, s.Countries.List, s.Apps = slices.Clone(s.Always), slices.Clone(s.Countries.List), maps.Clone(s.Apps)
	return s
}

type land struct {
	mode string
	list map[string]bool
}

func (l land) allows(code string) bool {
	switch l.mode {
	case countriesBlock:
		return !l.list[code]
	case countriesOnly:
		return l.list[code]
	}
	return true
}

func (c Countries) land() land {
	l := land{mode: c.Mode, list: map[string]bool{}}
	for _, code := range c.List {
		l.list[code] = true
	}
	return l
}

func (s *Settings) land(app string) land {
	if l, ok := s.lands[app]; ok {
		return l
	}
	return s.lands[""]
}

// needsGeo reports whether any app is closed for a country.
func (s *Settings) needsGeo() bool {
	for _, l := range s.lands {
		if l.mode != countriesOff && l.mode != "" {
			return true
		}
	}
	return false
}

func usual() Settings {
	s := Settings{Auto: true, Strength: "normal", Countries: Countries{Mode: countriesOff, List: []string{}}, Always: []string{}, Apps: map[string]AppRule{}}
	_ = s.check()
	return s
}

// ban is an address, or a whole network, that gets no answer.
type ban struct {
	Address string `json:"address"`
	Country string `json:"country"`
	Reason  string `json:"reason"` // probe, flood, login, misses, hand
	AppID   string `json:"appId"`
	Since   int64  `json:"since"`
	Until   int64  `json:"until"` // 0 = until somebody ends it
	Times   int    `json:"times"`
	Hits    int64  `json:"hits"` // requests since then, as far as they came here
	Note    string `json:"note"`

	net netip.Prefix
}

func (b *ban) over(now time.Time) bool { return b.Until > 0 && b.Until <= now.UnixMilli() }

// Service implements httpx.Module and proxy.Shield.
type Service struct {
	o       Options
	now     func() time.Time
	key     []byte
	sources []source
	few     int
	wake    chan struct{}

	mu       sync.Mutex
	set      Settings
	geo      *geo
	geoFail  bool
	known    map[netip.Addr]*one
	regulars map[netip.Addr]int64
	crowds   map[string]*crowd
	owners   map[netip.Addr]bool
	bans     map[netip.Prefix]*ban // of one home
	wide     []*ban                // of whole networks, by hand
	times    map[netip.Prefix]past
	fresh    []*ban // not saved yet
	counts   map[string]int64
	behind   int64 // when a request came through Cloudflare without telling from whom

	saving sync.Mutex // one change of the settings at a time
	wall   wall

	open, everywhere trouble // of the port rules and the country rules; only Run uses them
	far              far

	// Spread is called when other servers have to keep somebody else away: after new bans, and with rules also after
	// other changes. Elsewhere tells how well they do it. Set both before Run.
	Spread    func(rules bool)
	Elsewhere func() []core.Sheltered
}

// New reads what was chosen before.
func New(o Options) (*Service, error) {
	s := &Service{o: o, now: time.Now, key: make([]byte, 32), sources: sources, few: fewRanges, wake: make(chan struct{}, 1),
		known: map[netip.Addr]*one{}, regulars: map[netip.Addr]int64{}, crowds: map[string]*crowd{}, owners: map[netip.Addr]bool{},
		bans: map[netip.Prefix]*ban{}, times: map[netip.Prefix]past{}, counts: map[string]int64{}}
	_, _ = rand.Read(s.key)
	ctx := context.Background()
	s.open.told, s.everywhere.told = o.Store.Told(ctx, "firewall ports"), o.Store.Told(ctx, "firewall countries")
	s.set = usual()
	saved := usual()
	if ok, err := o.Store.Setting(ctx, settingShield, &saved); err != nil {
		slog.Error("the settings against attacks cannot be read, the usual ones count", "err", err)
	} else if ok {
		if err := saved.check(); err != nil {
			slog.Error("the settings against attacks are damaged, the usual ones count", "err", err)
		} else {
			s.set = saved
		}
	}
	if s.set.needsGeo() { // before the first visitor, and before other servers get their rules again
		s.recallGeo()
	}
	if err := s.loadBans(ctx); err != nil {
		return nil, err
	}
	return s, nil
}

// recallGeo takes the list of countries of an earlier download. Only New and the beginning of Run call it.
func (s *Service) recallGeo() {
	if g, err := s.loadGeo(); err == nil {
		s.useGeo(g)
	} else if !errors.Is(err, fs.ErrNotExist) {
		slog.Warn("the list of countries cannot be read; it is fetched again", "err", err)
	}
}

func newID() string { return core.NewID("atk") }

func (s *Service) nudge() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

func (s *Service) count(what string) { s.counts[what]++ }

// homeOf is the form in which the ban of one visitor is kept.
func homeOf(a netip.Addr) netip.Prefix {
	if a.Is4() {
		return netip.PrefixFrom(a, 32)
	}
	return netip.PrefixFrom(a, 64).Masked()
}

func single(p netip.Prefix) bool {
	return p.Addr().Is4() && p.Bits() == 32 || p.Addr().Is6() && p.Bits() == 64
}

func (s *Service) banOf(c proxy.Caller) *ban {
	now := s.now()
	if c.Home.IsValid() {
		if b := s.bans[homeOf(c.Home)]; b != nil && !b.over(now) {
			return b
		}
	}
	for _, b := range s.wide {
		if b.net.Contains(c.Addr) && !b.over(now) {
			return b
		}
	}
	return nil
}

// past is how often an address was shut out, and when the last time ends.
type past struct {
	n     int
	until int64
}

// ban shuts an address out for a while. The lock is held.
func (s *Service) ban(home netip.Addr, reason, app string, now time.Time) {
	p := homeOf(home)
	if b := s.bans[p]; b != nil && !b.over(now) || len(s.bans) >= maxBans {
		return
	}
	n := s.times[p].n
	long := longest
	if n < 4 {
		long = min(firstBan<<(2*n), longest)
	}
	b := &ban{Address: show(p), Country: s.geo.country(home), Reason: reason, AppID: app, Since: now.UnixMilli(), Until: now.Add(long).UnixMilli(), Times: n + 1, net: p}
	s.times[p] = past{b.Times, b.Until}
	s.bans[p] = b
	s.fresh = append(s.fresh, b)
	delete(s.known, home)
	delete(s.regulars, home)
	s.nudge()
}

// show writes a network the way people do.
func show(p netip.Prefix) string {
	if p.IsSingleIP() {
		return p.Addr().String()
	}
	return p.String()
}

func (s *Service) loadBans(ctx context.Context) error {
	now := s.now()
	rows, err := s.o.Store.DB.QueryContext(ctx, `SELECT address, country, reason, app_id, since, until, times, note FROM shield_bans WHERE until = 0 OR until > ?`, now.Add(-remember).UnixMilli())
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		b := &ban{}
		if err := rows.Scan(&b.Address, &b.Country, &b.Reason, &b.AppID, &b.Since, &b.Until, &b.Times, &b.Note); err != nil {
			return err
		}
		p, err := parseNet(b.Address)
		if err != nil {
			continue
		}
		b.net = p
		if single(p) {
			s.times[p] = past{b.Times, b.Until}
		}
		if b.over(now) {
			continue
		}
		if single(p) {
			s.bans[p] = b
		} else {
			s.wide = append(s.wide, b)
		}
	}
	return rows.Err()
}

// parseNet reads an address or a network.
func parseNet(v string) (netip.Prefix, error) {
	v = strings.TrimSpace(v)
	if a, err := netip.ParseAddr(v); err == nil {
		a = a.Unmap()
		if a.Zone() != "" {
			return netip.Prefix{}, errors.New("an address of one device")
		}
		return netip.PrefixFrom(a, a.BitLen()), nil
	}
	p, err := netip.ParsePrefix(v)
	if err != nil {
		return p, err
	}
	if p.Addr().Is4In6() {
		if p.Bits() < 96 {
			return p, errors.New("too wide")
		}
		p = netip.PrefixFrom(p.Addr().Unmap(), p.Bits()-96)
	}
	return p.Masked(), nil
}

// Run keeps everything going until ctx ends. The rules of the kernel stay when it does: a restart of Gocker opens nothing.
func (s *Service) Run(ctx context.Context) {
	// What was going on when Gocker ended is over.
	if _, err := s.o.Store.DB.ExecContext(ctx, `UPDATE shield_attacks SET ended_at = ? WHERE ended_at = 0`, s.now().UnixMilli()); err != nil {
		slog.Error("earlier attacks were not closed", "err", err)
	}
	s.readOwners(ctx)
	if s.geo == nil {
		s.recallGeo()
	}
	s.startWall(ctx)
	second, piece, minute := time.NewTicker(time.Second), time.NewTicker(window), time.NewTicker(time.Minute)
	defer second.Stop()
	defer piece.Stop()
	defer minute.Stop()
	var wait sync.WaitGroup
	defer wait.Wait()
	fetched := make(chan struct{}, 1)
	fetching, next := false, time.Time{}
	look := func() {
		if fetching || !s.wantsGeo() || s.now().Before(next) {
			return
		}
		fetching = true
		wait.Go(func() {
			if err := s.UpdateGeo(ctx); err != nil && ctx.Err() == nil {
				slog.Warn("the list of countries could not be fetched", "err", err)
			}
			fetched <- struct{}{}
		})
	}
	look()
	for {
		select {
		case <-ctx.Done():
			s.save(context.WithoutCancel(ctx))
			return
		case <-s.wake:
			s.saveBans(ctx)
			look()
		case <-second.C:
			s.saveBans(ctx)
		case <-fetched:
			fetching, next = false, s.now().Add(geoRetry)
		case <-piece.C:
			began, ended := s.tick(s.now())
			s.tell(ctx, began, ended)
		case <-minute.C:
			s.keepWall(ctx)
			s.warn(ctx)
			s.gather(ctx)
			s.save(ctx)
			s.readOwners(ctx)
			look()
		}
	}
}

// wantsGeo reports whether the list of countries is needed and missing or old.
func (s *Service) wantsGeo() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return (s.set.needsGeo() || s.wall.needsGeo()) && (s.geo == nil || s.now().Sub(s.geo.at) > geoEvery)
}

// UpdateGeo fetches the list of countries.
func (s *Service) UpdateGeo(ctx context.Context) error {
	g, err := s.fetchGeo(ctx)
	if err != nil {
		s.mu.Lock()
		s.geoFail = true
		s.mu.Unlock()
		return err
	}
	s.useGeo(g)
	if s.wall.needsGeo() {
		s.applyAgain(ctx)
	}
	return nil
}

func (s *Service) useGeo(g *geo) {
	s.mu.Lock()
	s.geo, s.geoFail = g, false
	needed := s.set.needsGeo()
	s.mu.Unlock()
	if needed {
		s.spread(true)
	}
}

// readOwners remembers from where people are signed in to the panel.
func (s *Service) readOwners(ctx context.Context) {
	rows, err := s.o.Store.DB.QueryContext(ctx, `SELECT DISTINCT ip FROM sessions WHERE expires_at > ?`, s.now().UnixMilli())
	if err != nil {
		return
	}
	defer rows.Close()
	all := map[netip.Addr]bool{}
	for rows.Next() {
		var ip string
		if rows.Scan(&ip) == nil {
			if a, err := netip.ParseAddr(ip); err == nil {
				all[a.Unmap()] = true
			}
		}
	}
	if rows.Err() == nil {
		s.mu.Lock()
		changed := s.set.needsGeo() && !maps.Equal(s.owners, all)
		s.owners = all
		s.mu.Unlock()
		if changed {
			s.spread(false)
		}
	}
}

// saveBans writes down new bans and tells the kernel, which then drops these addresses at no cost.
func (s *Service) saveBans(ctx context.Context) {
	s.mu.Lock()
	list := s.fresh
	s.fresh = nil
	rows := make([]ban, len(list))
	for i, b := range list {
		rows[i] = *b
	}
	s.mu.Unlock()
	if len(rows) == 0 {
		return
	}
	s.shut(ctx, rows)
	s.spread(false)
	for _, b := range rows {
		slog.Info("an address is shut out", "address", b.Address, "reason", b.Reason, "until", time.UnixMilli(b.Until).Format(time.RFC3339))
		if err := s.saveBan(ctx, b); err != nil {
			slog.Error("a ban was not saved", "err", err)
		}
	}
}

func (s *Service) saveBan(ctx context.Context, b ban) error {
	_, err := s.o.Store.DB.ExecContext(ctx, `INSERT INTO shield_bans (address, country, reason, app_id, since, until, times, note) VALUES (?,?,?,?,?,?,?,?)
		ON CONFLICT (address) DO UPDATE SET country=excluded.country, reason=excluded.reason, app_id=excluded.app_id, since=excluded.since, until=excluded.until, times=excluded.times, note=excluded.note`,
		b.Address, b.Country, b.Reason, b.AppID, b.Since, b.Until, b.Times, b.Note)
	return err
}

// save writes the counters and forgets what is over.
func (s *Service) save(ctx context.Context) {
	s.saveBans(ctx)
	now := s.now()
	s.mu.Lock()
	counts := s.counts
	s.counts = map[string]int64{}
	for p, b := range s.bans {
		if b.over(now) {
			delete(s.bans, p)
		}
	}
	before := len(s.wide)
	s.wide = slices.DeleteFunc(s.wide, func(b *ban) bool { return b.over(now) })
	ended := len(s.wide) < before
	maps.DeleteFunc(s.times, func(_ netip.Prefix, t past) bool { return t.until > 0 && t.until < now.Add(-remember).UnixMilli() })
	s.mu.Unlock()
	if ended {
		s.spread(true)
	}
	if there, err := s.o.Store.AppIDs(ctx); err != nil {
		slog.Error("deleted apps were not forgotten", "err", err)
	} else {
		s.mu.Lock()
		// An attack that is going on is finished and written down first.
		maps.DeleteFunc(s.crowds, func(id string, w *crowd) bool { return !there[id] && w.attack == nil })
		s.mu.Unlock()
	}
	hour := now.Truncate(time.Hour).UnixMilli()
	for _, what := range slices.Sorted(maps.Keys(counts)) {
		if _, err := s.o.Store.DB.ExecContext(ctx, `INSERT INTO shield_counts (at, what, n) VALUES (?,?,?) ON CONFLICT (at, what) DO UPDATE SET n = shield_counts.n + excluded.n`, hour, what, counts[what]); err != nil {
			slog.Error("numbers about attacks were not saved", "err", err)
		}
	}
	for _, q := range []struct {
		sql string
		at  time.Time
	}{
		{`DELETE FROM shield_bans WHERE until > 0 AND until < ?`, now.Add(-remember)},
		{`DELETE FROM shield_counts WHERE at < ?`, now.Add(-30 * 24 * time.Hour)},
		{`DELETE FROM shield_attacks WHERE ended_at > 0 AND ended_at < ?`, now.Add(-90 * 24 * time.Hour)},
	} {
		if _, err := s.o.Store.DB.ExecContext(ctx, q.sql, q.at.UnixMilli()); err != nil {
			slog.Error("old records about attacks were not removed", "err", err)
		}
	}
}

// trouble is a protection that does not work. People hear of it when that lasts, and again when it is over.
type trouble struct {
	since time.Time
	told  bool
}

const patience = 5 * time.Minute

func (s *Service) watch(ctx context.Context, t *trouble, key string, why, title, over core.Text) {
	e := core.Event{Kind: core.EventAttack, Severity: core.SeverityCritical, Link: "/firewall", Key: key, Title: title, Body: why}
	switch now := s.now(); {
	case why.IsZero():
		told := t.told
		*t = trouble{}
		if !told {
			return
		}
		s.o.Store.SetTold(ctx, "firewall "+key, false)
		e.Severity, e.Title = core.SeverityInfo, over
	case t.since.IsZero():
		t.since = now
		return
	case t.told || now.Sub(t.since) < patience:
		return
	default:
		t.told = true
		s.o.Store.SetTold(ctx, "firewall "+key, true)
	}
	if s.o.Notify != nil {
		s.o.Notify.Notify(ctx, e)
	}
}

// warn tells people about rules they made that are not in force.
func (s *Service) warn(ctx context.Context) {
	var ports, countries core.Text
	s.wall.mu.Lock()
	if s.wall.set.On && s.wall.problem != nil {
		ports = core.Join(" ", core.T("Ports you closed may be open to everybody.", "Kapattığınız portlar herkese açık olabilir."), httpx.Message(s.wall.problem))
	}
	s.wall.mu.Unlock()
	s.mu.Lock()
	if s.set.needsGeo() && s.geo == nil {
		countries = core.T("The list of countries could not be fetched yet, so visitors from everywhere get in. Gocker tries again by itself. Check the internet connection of this machine.",
			"Ülke listesi henüz indirilemedi, bu yüzden her yerden gelen ziyaretçiler girebiliyor. Gocker kendiliğinden yeniden dener. Bu makinenin internet bağlantısını kontrol edin.")
	}
	s.mu.Unlock()
	s.watch(ctx, &s.open, "ports", ports, core.T("The firewall rules are not in force", "Güvenlik duvarı kuralları yürürlükte değil"),
		core.T("The problem with the firewall rules is over", "Güvenlik duvarı kurallarındaki sorun bitti"))
	s.watch(ctx, &s.everywhere, "countries", countries, core.T("The rules for countries are not in force", "Ülke kuralları yürürlükte değil"),
		core.T("The problem with the rules for countries is over", "Ülke kurallarındaki sorun bitti"))
}

// tell writes down attacks and lets people know.
func (s *Service) tell(ctx context.Context, began, ended []attack) {
	for _, a := range slices.Concat(began, ended) {
		app, err := s.o.Store.App(ctx, a.AppID)
		if err != nil { // deleted meanwhile
			continue
		}
		if _, err := s.o.Store.DB.ExecContext(ctx, `INSERT INTO shield_attacks (id, app_id, started_at, ended_at, peak, asked, passed, verdict) VALUES (?,?,?,?,?,?,?,?)
			ON CONFLICT (id) DO UPDATE SET ended_at=excluded.ended_at, peak=excluded.peak, asked=excluded.asked, passed=excluded.passed, verdict=excluded.verdict`,
			a.ID, a.AppID, a.StartedAt, a.EndedAt, a.Peak, a.Asked, a.Passed, a.Verdict); err != nil {
			slog.Error("an attack was not written down", "err", err)
		}
		if s.o.Notify == nil {
			continue
		}
		e := core.Event{Kind: core.EventAttack, Severity: core.SeverityWarning, AppID: a.AppID, Link: "/firewall", Key: a.ID,
			Title: core.Tf("%s gets unusually many requests", "%s alışılmadık sayıda istek alıyor", app.Name),
			Body: core.Tf("About %d requests per minute, far more than usual. This may be an attack, so Gocker checks the browser of new visitors before they get through. People notice a short pause at most; regular visitors notice nothing.",
				"Dakikada yaklaşık %d istek geliyor, bu normalin çok üzerinde. Bir saldırı olabilir; bu yüzden Gocker yeni ziyaretçilerin tarayıcısını denetleyip öyle içeri alıyor. İnsanlar en fazla kısa bir bekleme fark eder, düzenli ziyaretçiler hiçbir şey fark etmez.", a.Peak)}
		if a.EndedAt > 0 {
			e.Severity = core.SeverityInfo
			e.Title = core.Tf("The rush to %s is over", "%s üzerindeki yoğunluk bitti", app.Name)
			e.Body = core.Tf("It looks like it was an attack: of %d addresses only %d showed a real browser. At its peak there were %d requests per minute.",
				"Büyük olasılıkla bir saldırıydı: %d adresten yalnızca %d tanesi gerçek bir tarayıcı gösterdi. En yoğun anda dakikada %d istek geldi.", a.Asked, a.Passed, a.Peak)
			if a.Verdict == "visitors" {
				e.Title = core.Tf("%s simply has many visitors", "%s yalnızca çok ziyaretçi alıyor", app.Name)
				e.Body = core.Tf("Most of the %d new addresses showed a real browser, so the check is off again and Gocker takes this number of visitors as normal.",
					"%d yeni adresin çoğu gerçek bir tarayıcı gösterdi. Bu yüzden denetim kapandı ve Gocker bu yoğunluğu artık normal sayıyor.", a.Asked)
			}
		}
		s.o.Notify.Notify(ctx, e)
	}
}
