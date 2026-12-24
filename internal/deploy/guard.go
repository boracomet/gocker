package deploy

import (
	"net/netip"
	"slices"
	"strings"

	"github.com/gin-gonic/gin"
	"golang.org/x/crypto/bcrypt"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/httpx"
)

const (
	minSitePassword = 6
	maxSitePassword = 72 // bcrypt ignores what comes after that
	maxNetworks     = 100
	maxOpenPages    = 20
	minPerMinute    = 10
	maxPerMinute    = 100_000
)

// guardView is what the panel shows about who may open an app. The password itself is known to nobody.
type guardView struct {
	Password  bool     `json:"password"`
	From      []string `json:"from"`
	Both      bool     `json:"both"`
	Blocked   []string `json:"blocked"`
	Open      []string `json:"open"`
	PerMinute int      `json:"perMinute"`

	Address string `json:"address"` // from which the person looks at the panel right now
	Server  string `json:"server"`  // the server that receives the visitors itself, "" when they come through this machine
	User    string `json:"user"`    // the name that server asks for together with the password
}

func (s *Service) guardView(c *gin.Context, app core.App, g core.Guard) guardView {
	v := guardView{Password: g.Lock != nil, From: texts(g.From), Both: g.Both, Blocked: texts(g.Blocked), Open: append([]string{}, g.Open...), PerMinute: g.PerMinute}
	if a, err := netip.ParseAddr(c.RemoteIP()); err == nil && !a.IsLoopback() {
		v.Address = a.Unmap().WithZone("").String()
	}
	if s.direct(app) {
		v.Server, v.User = s.serverName(app.ServerID), core.GuardUser
	}
	return v
}

func texts(all []netip.Prefix) []string {
	out := make([]string, len(all))
	for i, p := range all {
		if out[i] = p.String(); p.IsSingleIP() {
			out[i] = p.Addr().String()
		}
	}
	return out
}

func (s *Service) getGuard(c *gin.Context) {
	app, _, ok := s.app(c, core.LevelManage)
	if !ok {
		return
	}
	all, err := s.st.Guards(c.Request.Context(), app.ID)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, gin.H{"item": s.guardView(c, app, all[app.ID])})
}

// patchGuard changes only what was sent.
func (s *Service) patchGuard(c *gin.Context) {
	app, p, ok := s.app(c, core.LevelManage)
	if !ok {
		return
	}
	var b struct {
		Password  *string   `json:"password"` // "" takes it away
		From      *[]string `json:"from"`
		Both      *bool     `json:"both"`
		Blocked   *[]string `json:"blocked"`
		Open      *[]string `json:"open"`
		PerMinute *int      `json:"perMinute"`
	}
	if !httpx.Bind(c, &b) {
		return
	}
	var lock *core.Lock
	if b.Password != nil && *b.Password != "" {
		var err error
		if lock, err = newLock(*b.Password); err != nil {
			httpx.Fail(c, err)
			return
		}
	}
	ctx := c.Request.Context()
	s.saving.Lock()
	defer s.saving.Unlock()
	all, err := s.st.Guards(ctx, app.ID)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	g := all[app.ID]
	if b.Password != nil {
		g.Lock = lock
	}
	set(&g.Both, b.Both)
	if b.From != nil {
		if g.From, err = networks("from", *b.From); err != nil {
			httpx.Fail(c, err)
			return
		}
	}
	if b.Blocked != nil {
		if g.Blocked, err = networks("blocked", *b.Blocked); err != nil {
			httpx.Fail(c, err)
			return
		}
	}
	if b.Open != nil {
		if g.Open, err = openPages(*b.Open); err != nil {
			httpx.Fail(c, err)
			return
		}
	}
	if b.PerMinute != nil {
		if n := *b.PerMinute; n != 0 && (n < minPerMinute || n > maxPerMinute) {
			httpx.Fail(c, core.Bad("perMinute", "bad_limit", core.Tf(
				"Write a number from %d to %d, or 0 for no limit. A single page with its pictures can already be 50 requests.",
				"%d ile %d arasında bir sayı yazın, 0 = sınırsız. Resimleriyle tek bir sayfa bile 50 istek olabilir.", minPerMinute, maxPerMinute)))
			return
		}
		g.PerMinute = *b.PerMinute
	}
	if err := s.st.SetGuard(ctx, app.ID, g); err != nil {
		httpx.Fail(c, err)
		return
	}
	s.o.Audit.Record(ctx, p, "app.guard", "app", app.ID, map[string]any{"name": app.Name, "password": g.Lock != nil, "newPassword": lock != nil,
		"from": texts(g.From), "both": g.Both, "blocked": texts(g.Blocked), "open": g.Open, "perMinute": g.PerMinute})
	s.applyRoutes(ctx)
	s.tellNow(ctx, app, nil)
	httpx.OK(c, gin.H{"item": s.guardView(c, app, g)})
}

func newLock(password string) (*core.Lock, error) {
	if n := len(password); n < minSitePassword || n > maxSitePassword {
		return nil, core.Bad("password", "bad_password", core.Tf(
			"The password needs %d to %d characters. Letters such as ü or ş count twice.",
			"Parola %d ile %d karakter arasında olmalı. ü ya da ş gibi harfler iki karakter sayılır.", minSitePassword, maxSitePassword))
	}
	if strings.TrimSpace(password) != password || strings.ContainsFunc(password, func(r rune) bool { return r < ' ' || r == 0x7f }) {
		return nil, core.Bad("password", "bad_password", core.T(
			"The password must not begin or end with a space.", "Parola boşlukla başlayamaz ya da bitemez."))
	}
	l := core.NewLock(password)
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	l.Bcrypt = string(hash)
	return l, err
}

// networks reads addresses as people write them: alone, or a whole network.
func networks(field string, in []string) ([]netip.Prefix, error) {
	var out []netip.Prefix
	for _, text := range in {
		if text = strings.TrimSpace(text); text == "" {
			continue
		}
		p, err := netip.ParsePrefix(text)
		if a, aerr := netip.ParseAddr(text); aerr == nil {
			a = a.Unmap().WithZone("")
			p, err = netip.PrefixFrom(a, a.BitLen()), nil
		}
		if err != nil || p.Addr().Is4In6() {
			return nil, core.Bad(field, "bad_address", core.Tf(
				"“%s” is not an IP address. It looks like 203.0.113.10, or 203.0.113.0/24 for a whole network.",
				"“%s” bir IP adresi değil. Şuna benzer: 203.0.113.10, bütün bir ağ için 203.0.113.0/24.", cut(text, 60)))
		}
		if p.Bits() == 0 {
			return nil, core.Bad(field, "everybody", core.Tf("“%s” means every address there is.", "“%s” bütün adresler demektir.", cut(text, 60)))
		}
		if p = p.Masked(); !slices.Contains(out, p) {
			out = append(out, p)
		}
	}
	if len(out) > maxNetworks {
		return nil, core.Bad(field, "too_many", core.Tf("At most %d addresses.", "En fazla %d adres.", maxNetworks))
	}
	return out, nil
}

// openPages reads the pages that stay open to everybody.
func openPages(in []string) ([]string, error) {
	var out []string
	for _, page := range in {
		if page = strings.TrimSpace(page); page == "" || slices.Contains(out, page) {
			continue
		}
		plain := strings.TrimSuffix(page, "/*")
		switch {
		case page == "/*":
			return nil, core.Bad("open", "everything", core.T("“/*” would open the whole site to everybody.", "“/*” bütün siteyi herkese açar."))
		case !strings.HasPrefix(page, "/") || len(page) > 200 || strings.ContainsAny(plain, "*?#%{}\\; \t") || strings.Contains(plain, "//") || strings.Contains(plain+"/", "/../") || strings.Contains(plain+"/", "/./"):
			return nil, core.Bad("open", "bad_page", core.Tf(
				"“%s” is not a page of this site. Write /health for one page, or /hooks/* for everything in a folder.",
				"“%s” bu sitenin bir sayfası değil. Tek sayfa için /health, bir klasördeki her şey için /hooks/* yazın.", cut(page, 60)))
		}
		out = append(out, page)
	}
	if len(out) > maxOpenPages {
		return nil, core.Bad("open", "too_many", core.Tf("At most %d pages.", "En fazla %d sayfa.", maxOpenPages))
	}
	return out, nil
}
