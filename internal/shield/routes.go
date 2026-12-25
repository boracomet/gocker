package shield

import (
	"context"
	"errors"
	"net/netip"
	"os/exec"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/gin-gonic/gin"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/httpx"
	"github.com/boracomet/gocker/internal/security"
	"github.com/boracomet/gocker/internal/store"
)

const (
	shownBans    = 200
	shownAttacks = 30
	maxHours     = 24 * 365
)

var (
	errOwn = core.Bad("address", "own_address", core.T(
		"This would shut you out yourself: you are here from this address.",
		"Bu, sizi dışarıda bırakır: panele bu adresten bağlısınız."))
	errWide = core.Bad("address", "too_wide", core.T(
		"This network is too large. At most a /8 network (IPv4) or a /16 network (IPv6) can be blocked at once.",
		"Bu ağ çok büyük. Bir defada en çok /8 (IPv4) ya da /16 (IPv6) büyüklüğünde bir ağ engellenebilir."))
	errHours = core.Bad("hours", "bad_value", core.T("Choose between 1 hour and a year, or 0 for no end.", "1 saat ile bir yıl arasında bir süre seçin; süresiz için 0 yazın."))
	errNote  = core.Bad("note", "bad_value", core.T("The note is too long.", "Not çok uzun."))
	errFetch = &core.Error{Status: 502, Code: "countries_not_fetched", Message: core.T(
		"The list of countries could not be downloaded. Is the machine connected to the internet?",
		"Ülke listesi indirilemedi. Makine internete bağlı mı?")}
)

// Routes implements httpx.Module.
func (s *Service) Routes(_, api *gin.RouterGroup) {
	g := api.Group("/firewall", httpx.Need(core.CapNetwork))
	g.GET("", s.get)
	g.PUT("/settings", s.putSettings)
	g.PUT("/apps/:id", s.putApp)
	g.POST("/bans", s.postBan)
	g.DELETE("/bans/*address", s.deleteBan)
	g.POST("/countries/update", s.postGeo)
	g.GET("/ports", s.getPorts)
	g.PUT("/ports", s.o.Confirm, s.putPorts)
	g.POST("/ports/keep", s.postKeep)
}

type attackView struct {
	attack
	App string `json:"app"`
}

func (s *Service) get(c *gin.Context) {
	ctx := c.Request.Context()
	s.gather(ctx)
	s.save(ctx)
	now := s.now()
	s.mu.Lock()
	set := s.set
	bans := make([]ban, 0, len(s.bans)+len(s.wide))
	for _, b := range s.bans {
		bans = append(bans, *b)
	}
	for _, b := range s.wide {
		bans = append(bans, *b)
	}
	countries := gin.H{"at": int64(0), "failed": s.geoFail, "codes": []string{}}
	if s.geo != nil {
		codes := slices.Clone(s.geo.codes[1:])
		slices.Sort(codes)
		countries["at"], countries["codes"] = s.geo.at.UnixMilli(), codes
	}
	you := httpx.User(c).IP
	mine := ""
	if a, err := netip.ParseAddr(you); err == nil {
		mine = s.geo.country(a)
	}
	behind := s.behind > 0 && now.Unix()-s.behind < 24*3600
	running := map[string]attack{}
	for _, w := range s.crowds {
		if w.attack != nil {
			running[w.attack.ID] = *w.attack
		}
	}
	s.mu.Unlock()
	bans = slices.DeleteFunc(bans, func(b ban) bool { return b.over(now) })
	slices.SortFunc(bans, func(a, b ban) int { return int(b.Since - a.Since) })

	attacks, err := s.attacks(ctx, running)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	day, err := s.counted(ctx, now.Add(-24*time.Hour))
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	month, err := s.counted(ctx, now.Add(-30*24*time.Hour))
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	elsewhere := []core.Sheltered{}
	if s.Elsewhere != nil {
		elsewhere = s.Elsewhere()
	}
	httpx.OK(c, gin.H{
		"settings": set, "bans": bans[:min(len(bans), shownBans)], "banned": len(bans), "attacks": attacks, "countries": countries,
		"day": day, "month": month, "you": gin.H{"address": you, "country": mine}, "behindCloudflare": behind, "elsewhere": elsewhere,
	})
}

func (s *Service) attacks(ctx context.Context, running map[string]attack) ([]attackView, error) {
	rows, err := s.o.Store.DB.QueryContext(ctx, `SELECT x.id, x.app_id, x.started_at, x.ended_at, x.peak, x.asked, x.passed, x.verdict, a.name
		FROM shield_attacks x JOIN apps a ON a.id = x.app_id ORDER BY x.started_at DESC, x.id LIMIT ?`, shownAttacks)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []attackView{}
	for rows.Next() {
		var v attackView
		if err := rows.Scan(&v.ID, &v.AppID, &v.StartedAt, &v.EndedAt, &v.Peak, &v.Asked, &v.Passed, &v.Verdict, &v.App); err != nil {
			return nil, err
		}
		if a, ok := running[v.ID]; ok {
			v.attack = a
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

func (s *Service) counted(ctx context.Context, since time.Time) (map[string]int64, error) {
	rows, err := s.o.Store.DB.QueryContext(ctx, `SELECT what, SUM(n) FROM shield_counts WHERE at > ? GROUP BY what`, since.UnixMilli())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int64{}
	for rows.Next() {
		var what string
		var n int64
		if err := rows.Scan(&what, &n); err != nil {
			return nil, err
		}
		out[what] = n
	}
	return out, rows.Err()
}

// change saves new settings. to gets a copy of the present ones.
func (s *Service) change(ctx context.Context, to func(*Settings) error) (Settings, error) {
	s.saving.Lock()
	defer s.saving.Unlock()
	s.mu.Lock()
	next := s.set.copy()
	s.mu.Unlock()
	if err := to(&next); err != nil {
		return next, err
	}
	if err := next.check(); err != nil {
		return next, err
	}
	if err := s.o.Store.SetSetting(ctx, settingShield, next); err != nil {
		return next, err
	}
	s.mu.Lock()
	always := !slices.Equal(s.set.always, next.always)
	s.set = next
	for p, b := range s.bans { // who is always let in is not shut out
		if holds(next.always, p.Addr()) {
			b.Until = s.now().UnixMilli()
		}
	}
	s.mu.Unlock()
	if always {
		s.applyAgain(ctx)
	}
	s.spread(true)
	s.nudge()
	return next, nil
}

func (s *Service) putSettings(c *gin.Context) {
	var in struct {
		Auto      bool      `json:"auto"`
		Strength  string    `json:"strength"`
		Countries Countries `json:"countries"`
		Always    []string  `json:"always"`
	}
	if !httpx.Bind(c, &in) {
		return
	}
	ctx := c.Request.Context()
	set, err := s.change(ctx, func(n *Settings) error {
		n.Auto, n.Strength, n.Countries, n.Always = in.Auto, in.Strength, in.Countries, in.Always
		return nil
	})
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	s.o.Audit.Record(ctx, httpx.User(c), "firewall.update", "settings", settingShield, map[string]any{"auto": set.Auto, "strength": set.Strength, "countries": set.Countries, "always": set.Always})
	httpx.OK(c, set)
}

func (s *Service) putApp(c *gin.Context) {
	var in AppRule
	if !httpx.Bind(c, &in) {
		return
	}
	ctx := c.Request.Context()
	app, err := s.o.Store.App(ctx, c.Param("id"))
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	set, err := s.change(ctx, func(n *Settings) error {
		for id := range n.Apps { // the rules of apps that are gone go too
			if _, err := s.o.Store.App(ctx, id); store.NotFound(err) == core.ErrNotFound {
				delete(n.Apps, id)
			}
		}
		n.Apps[app.ID] = in
		return nil
	})
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	s.o.Audit.Record(ctx, httpx.User(c), "firewall.app", "app", app.ID, map[string]any{"countries": in.Countries, "check": in.Check})
	httpx.OK(c, set)
}

func (s *Service) postBan(c *gin.Context) {
	var in struct {
		Address string `json:"address"`
		Hours   int    `json:"hours"`
		Note    string `json:"note"`
	}
	if !httpx.Bind(c, &in) {
		return
	}
	ctx, u, now := c.Request.Context(), httpx.User(c), s.now()
	p, err := parseNet(in.Address)
	if err == nil && p.Addr().Is6() && p.Bits() > 64 {
		p = netip.PrefixFrom(p.Addr(), 64).Masked() // one home has at least that many addresses
	}
	in.Note = strings.TrimSpace(in.Note)
	you, _ := netip.ParseAddr(u.IP)
	switch {
	case err != nil:
		err = errAddress(in.Address)
	case p.Addr().Is4() && p.Bits() < 8 || p.Addr().Is6() && p.Bits() < 16:
		err = errWide
	case p.Contains(you.Unmap()):
		err = errOwn
	case in.Hours < 0 || in.Hours > maxHours:
		err = errHours
	case utf8.RuneCountInString(in.Note) > 200:
		err = errNote
	}
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	b := &ban{Address: show(p), Reason: "hand", Since: now.UnixMilli(), Times: 1, Note: in.Note, net: p}
	if in.Hours > 0 {
		b.Until = now.Add(time.Duration(in.Hours) * time.Hour).UnixMilli()
	}
	if err := s.saveBan(ctx, *b); err != nil {
		httpx.Fail(c, err)
		return
	}
	s.mu.Lock()
	b.Country = s.geo.country(p.Addr())
	if single(p) {
		s.bans[p] = b
	} else {
		s.wide = append(slices.DeleteFunc(slices.Clone(s.wide), func(x *ban) bool { return x.net == p }), b)
	}
	s.mu.Unlock()
	s.applyAgain(ctx)
	s.spread(!single(p))
	s.o.Audit.Record(ctx, u, "firewall.ban", "address", b.Address, map[string]any{"hours": in.Hours, "note": in.Note})
	httpx.OK(c, b)
}

func (s *Service) deleteBan(c *gin.Context) {
	ctx := c.Request.Context()
	p, err := parseNet(strings.TrimPrefix(c.Param("address"), "/"))
	if err != nil {
		httpx.Fail(c, core.ErrNotFound)
		return
	}
	s.mu.Lock()
	found := s.bans[p] != nil || slices.ContainsFunc(s.wide, func(b *ban) bool { return b.net == p })
	delete(s.bans, p)
	delete(s.times, p)
	s.wide = slices.DeleteFunc(slices.Clone(s.wide), func(b *ban) bool { return b.net == p })
	s.fresh = slices.DeleteFunc(s.fresh, func(b *ban) bool { return b.net == p })
	s.mu.Unlock()
	if !found {
		httpx.Fail(c, core.ErrNotFound)
		return
	}
	if _, err := s.o.Store.DB.ExecContext(ctx, `DELETE FROM shield_bans WHERE address = ?`, show(p)); err != nil {
		httpx.Fail(c, err)
		return
	}
	s.applyAgain(ctx)
	s.spread(!single(p))
	s.o.Audit.Record(ctx, httpx.User(c), "firewall.unban", "address", show(p), nil)
	httpx.OK(c, nil)
}

func (s *Service) postGeo(c *gin.Context) {
	if err := s.UpdateGeo(c.Request.Context()); err != nil {
		httpx.Fail(c, errFetch.With(err))
		return
	}
	httpx.OK(c, nil)
}

func (s *Service) getPorts(c *gin.Context) {
	ctx := c.Request.Context()
	s.wall.mu.Lock()
	s.followOff(ctx)
	set, problem, until, opened := s.wall.set, s.wall.problem, s.wall.until, []gin.H{}
	for _, o := range s.wall.opened {
		opened = append(opened, gin.H{"port": o.Port, "proto": o.Proto, "from": append([]string{}, texts(o.From)...), "app": o.AppName})
	}
	s.wall.mu.Unlock()
	if !set.On {
		problem = s.possible(ctx)
	}
	if set.Rules == nil {
		set.Rules = []Rule{}
	}
	out := gin.H{"wall": set, "possible": problem == nil, "until": int64(0), "now": s.now().UnixMilli(), "presets": s.presets(ctx), "opened": opened, "programs": []security.Program{}}
	if problem != nil {
		m := httpx.Message(problem)
		out["problem"], out["missing"] = m, errors.Is(problem, exec.ErrNotFound)
	}
	if !until.IsZero() {
		out["until"] = until.UnixMilli()
	}
	if s.o.Machine.Programs != nil {
		if list, err := s.o.Machine.Programs(ctx); err == nil {
			out["programs"] = list
		}
	}
	httpx.OK(c, out)
}

func (s *Service) putPorts(c *gin.Context) {
	var in Wall
	if !httpx.Bind(c, &in) {
		return
	}
	ctx := c.Request.Context()
	if s.lacksGeo(in) {
		if err := s.UpdateGeo(ctx); err != nil {
			httpx.Fail(c, errFetch.With(err))
			return
		}
	}
	until, err := s.SetWall(ctx, in)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	s.o.Audit.Record(ctx, httpx.User(c), "firewall.ports", "settings", settingWall, map[string]any{"on": in.On, "rest": in.Rest, "rules": len(in.Rules)})
	out := gin.H{"until": int64(0), "now": s.now().UnixMilli()}
	if !until.IsZero() {
		out["until"] = until.UnixMilli()
	}
	httpx.OK(c, out)
}

func (s *Service) lacksGeo(w Wall) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.geo == nil && w.On && slices.ContainsFunc(w.Rules, func(r Rule) bool { return len(r.Countries) > 0 })
}

func (s *Service) postKeep(c *gin.Context) {
	ctx := c.Request.Context()
	if err := s.KeepWall(ctx); err != nil {
		httpx.Fail(c, err)
		return
	}
	s.o.Audit.Record(ctx, httpx.User(c), "firewall.ports.keep", "settings", settingWall, nil)
	httpx.OK(c, nil)
}

// Off is the way out for somebody who shut himself out: it changes the setting and removes the rules at once.
func Off(ctx context.Context, st *store.Store, m Machine) error {
	var w Wall
	if _, err := st.Setting(ctx, settingWall, &w); err != nil {
		return err
	}
	w.On = false
	if err := w.check(); err != nil {
		w = Wall{Rest: restClosed, Rules: []Rule{}}
	}
	if err := st.SetSetting(ctx, settingWall, w); err != nil {
		return err
	}
	s := &Service{o: Options{Machine: m}, now: time.Now, counts: map[string]int64{}}
	return s.put(ctx, w)
}
