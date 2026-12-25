package cloudflare

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/httpx"
	"github.com/boracomet/gocker/internal/store"
)

const (
	settingState   = "cloudflare"
	secretToken    = "cloudflare.token"
	secretTunnels  = "cloudflare.tunnels"
	refreshEvery   = 6 * time.Hour
	tunnelSuffix   = ".cfargotunnel.com"
	statusOff      = "off"
	statusStarting = "connecting"
	statusOpen     = "open"
	statusFailed   = "failed"
)

// Options is what New needs from the other modules.
type Options struct {
	Store   *store.Store
	Audit   core.Auditor
	Notify  core.Notifier // may be nil
	Confirm gin.HandlerFunc
	Keep    func(ctx context.Context, name, token string, connected func(bool)) error // runs one tunnel until ctx ends or it breaks
	Changed func()                                                                    // called when a tunnel comes up or goes down; may be nil

	// The panel's own name when it is only for a private network, and its address there; "" when there is none.
	PanelName    func() string
	PanelAddress func() string
	PanelSecure  func() bool // whether the panel answers under that name over https
	OnPanel      func()      // called when the panel's name was made to lead there; may be nil

	API string // "" = Cloudflare
}

type state struct {
	Zones    []zone `json:"zones"`
	Sign     string `json:"sign"`     // tells our records from those of another panel
	Everyone bool   `json:"everyone"` // whoever manages an app may use it, not only administrators
	Panel    string `json:"panel"`    // the private name we made for the panel
}

// tunnel is a permanent connection of one Cloudflare account to this machine.
type tunnel struct {
	ID     string `json:"id"`
	Secret string `json:"secret"`
}

// token is what cloudflared needs to run it.
func (t tunnel) token(account string) string {
	raw, _ := json.Marshal(map[string]string{"a": account, "s": t.Secret, "t": t.ID})
	return base64.StdEncoding.EncodeToString(raw)
}

type timing struct {
	spread, look time.Duration // how long and how often we look for a new record
	pause        time.Duration // before a broken tunnel is opened again, at first
	patience     time.Duration // how long a tunnel may be closed before people hear of it
}

// Service implements httpx.Module.
type Service struct {
	o       Options
	http    *http.Client
	tm      timing
	visible func(ctx context.Context, servers []string, name, text string) bool
	wake    chan struct{}
	records sync.Mutex // one change of records at a time
	saving  sync.Mutex // the same for our settings and tunnels

	mu    sync.Mutex
	state state // as saved
	token string
	open  map[string]*running // by account
}

// running is a tunnel that should be open.
type running struct {
	id      string
	cancel  context.CancelFunc
	done    chan struct{}
	status  string
	problem core.Text

	alarm *time.Timer // set while the tunnel is not open
	told  bool
}

func New(o Options) *Service {
	if o.API == "" {
		o.API = endpoint
	}
	s := &Service{o: o, http: &http.Client{Timeout: 30 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
		tm: timing{spread: 90 * time.Second, look: 2 * time.Second, pause: 5 * time.Second, patience: 5 * time.Minute}, visible: seen, wake: make(chan struct{}, 1), open: map[string]*running{}}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := s.load(ctx); err != nil { // the panel works without it
		slog.Error("the connection to Cloudflare cannot be read", "err", err)
	}
	return s
}

func (s *Service) load(ctx context.Context) error {
	var st state
	if _, err := s.o.Store.Setting(ctx, settingState, &st); err != nil {
		return err
	}
	token, err := s.o.Store.SecretSetting(ctx, secretToken)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.state, s.token = st, token
	return nil
}

// change saves what fn makes of the settings.
func (s *Service) change(ctx context.Context, fn func(*state)) error {
	s.saving.Lock()
	defer s.saving.Unlock()
	s.mu.Lock()
	next := s.state
	s.mu.Unlock()
	fn(&next)
	if err := s.o.Store.SetSetting(ctx, settingState, next); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.state = next
	return nil
}

func (s *Service) client() *client {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.token == "" {
		return nil
	}
	return &client{base: s.o.API, token: s.token, http: s.http}
}

func (s *Service) sign() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return mark + s.state.Sign
}

// Everyone tells whether people who manage an app may use the connection for it.
func (s *Service) Everyone() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.state.Everyone
}

// Zones lists the connected domains.
func (s *Service) Zones() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]string, len(s.state.Zones))
	for i, z := range s.state.Zones {
		out[i] = z.Name
	}
	return out
}

// PrivateName is the panel's name in its private network, "" when we did not make one or it is another by now.
func (s *Service) PrivateName() string {
	s.mu.Lock()
	name := s.state.Panel
	s.mu.Unlock()
	if name == "" || s.o.PanelName == nil || s.o.PanelName() != name || !s.Covers(name) {
		return ""
	}
	return name
}

// Run keeps the tunnels open that names need, and the list of domains fresh.
func (s *Service) Run(ctx context.Context) {
	defer s.closeAll()
	look := time.NewTicker(time.Minute)
	defer look.Stop()
	var fresh time.Time
	for {
		if c := s.client(); c != nil && time.Since(fresh) > refreshEvery {
			fresh = time.Now()
			if err := s.refresh(ctx, c); err != nil && ctx.Err() == nil {
				slog.Warn("the domains at Cloudflare could not be read", "err", err)
			}
		}
		s.arrange(ctx)
		select {
		case <-ctx.Done():
			return
		case <-look.C:
		case <-s.wake:
		}
	}
}

// Wake makes Run look at once which tunnels are needed.
func (s *Service) Wake() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

func (s *Service) refresh(ctx context.Context, c *client) error {
	zones, err := c.zones(ctx)
	if err != nil {
		return err
	}
	return s.change(ctx, func(st *state) { st.Zones = zones })
}

// arrange opens and closes tunnels until exactly those run that a name needs.
func (s *Service) arrange(ctx context.Context) {
	domains, err := s.o.Store.Domains(ctx, "")
	if err != nil {
		return // next time
	}
	tunnels, err := s.tunnels(ctx)
	if err != nil {
		slog.Error("the permanent tunnels cannot be read", "err", err)
		return
	}
	want := map[string]tunnel{}
	for _, d := range domains {
		if d.Via != core.ViaTunnel {
			continue
		}
		if z, ok := s.zoneOf(d.Host); ok && tunnels[z.Account.ID].ID != "" {
			want[z.Account.ID] = tunnels[z.Account.ID]
		}
	}
	s.mu.Lock()
	var stop []*running
	for account, r := range s.open {
		if want[account].ID != r.id {
			stop = append(stop, r)
			delete(s.open, account)
		}
	}
	for account, t := range want {
		if s.open[account] != nil || ctx.Err() != nil {
			continue
		}
		rctx, cancel := context.WithCancel(ctx)
		r := &running{id: t.ID, cancel: cancel, done: make(chan struct{}), status: statusStarting}
		s.open[account] = r
		go func() { defer close(r.done); s.keep(rctx, r, t.token(account)) }()
	}
	s.mu.Unlock()
	for _, r := range stop {
		r.cancel()
		<-r.done
	}
}

func (s *Service) closeAll() {
	s.mu.Lock()
	all := slices.Collect(maps.Values(s.open))
	clear(s.open)
	s.mu.Unlock()
	for _, r := range all {
		r.cancel()
		<-r.done
	}
}

// keep holds one tunnel open. When it breaks it is opened again, after pauses that grow to five minutes.
func (s *Service) keep(ctx context.Context, r *running, token string) {
	set := func(status string, problem core.Text) {
		s.mu.Lock()
		changed := r.status != status || r.problem.EN != problem.EN
		r.status, r.problem = status, problem
		s.watch(ctx, r)
		s.mu.Unlock()
		if changed && ctx.Err() == nil && s.o.Changed != nil {
			s.o.Changed()
		}
	}
	s.mu.Lock()
	r.told = s.o.Store.Told(ctx, "tunnel "+r.id)
	s.watch(ctx, r) // Keep says nothing while a tunnel does not come up at all
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		if r.alarm != nil {
			r.alarm.Stop()
		}
	}()
	for pause := s.tm.pause; ; pause = min(2*pause, 5*time.Minute) {
		begin := time.Now()
		err := s.o.Keep(ctx, r.id, token, func(up bool) {
			if up {
				set(statusOpen, core.Text{})
			} else {
				set(statusStarting, core.Text{})
			}
		})
		if ctx.Err() != nil {
			return
		}
		slog.Warn("the permanent tunnel ended, opening it again", "err", err)
		why := core.T("The connection to Cloudflare broke. We keep trying.", "Cloudflare bağlantısı koptu. Denemeye devam ediyoruz.")
		if e := (*core.Error)(nil); errors.As(err, &e) {
			why = e.Message
		}
		set(statusFailed, why)
		if time.Since(begin) > 10*time.Minute {
			pause = s.tm.pause
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(pause):
		}
	}
}

// watch tells people when a tunnel stays closed, and when it is open again. The lock of the service is held.
func (s *Service) watch(ctx context.Context, r *running) {
	if s.o.Notify == nil {
		return
	}
	switch {
	case r.status != statusOpen && r.alarm == nil:
		r.alarm = time.AfterFunc(s.tm.patience, func() {
			s.mu.Lock()
			late, why := ctx.Err() == nil && r.status != statusOpen && !r.told, r.problem
			r.told = r.told || late
			s.mu.Unlock()
			if late {
				s.o.Store.SetTold(ctx, "tunnel "+r.id, true)
				s.o.Notify.Notify(ctx, core.Event{Kind: core.EventSiteDown, Severity: core.SeverityCritical, Link: "/settings/cloudflare", Key: "tunnel " + r.id,
					Title: core.T("The Cloudflare tunnel is down", "Cloudflare tüneli kapalı"),
					Body:  core.Join(" ", core.T("Visitors who come through it cannot reach your apps.", "Tünelden gelen ziyaretçiler uygulamalarınıza ulaşamıyor."), why)})
			}
		})
	case r.status == statusOpen:
		if r.alarm != nil {
			r.alarm.Stop()
			r.alarm = nil
		}
		if r.told {
			r.told = false
			go func() {
				s.o.Store.SetTold(ctx, "tunnel "+r.id, false)
				s.o.Notify.Notify(ctx, core.Event{Kind: core.EventSiteUp, Severity: core.SeverityInfo, Link: "/settings/cloudflare", Key: "tunnel " + r.id,
					Title: core.T("The Cloudflare tunnel is open again", "Cloudflare tüneli yeniden açık")})
			}()
		}
	}
}

func (s *Service) tunnels(ctx context.Context) (map[string]tunnel, error) {
	raw, err := s.o.Store.SecretSetting(ctx, secretTunnels)
	out := map[string]tunnel{}
	if err != nil || raw == "" {
		return out, err
	}
	return out, json.Unmarshal([]byte(raw), &out)
}

// Through makes a name lead to this machine through the permanent tunnel, which is made when there is none.
func (s *Service) Through(ctx context.Context, host string, replace bool) error {
	z, ok := s.zoneOf(host)
	c := s.client()
	if !ok || c == nil {
		return errNotCovered
	}
	id, err := s.ensure(ctx, c, z.Account.ID)
	if err != nil {
		return known(err)
	}
	err = s.settle(ctx, host, []record{{Type: "CNAME", Content: id + tunnelSuffix, Proxied: true}}, replace)
	s.Wake()
	return err
}

func (s *Service) ensure(ctx context.Context, c *client, account string) (string, error) {
	s.saving.Lock()
	defer s.saving.Unlock()
	all, err := s.tunnels(ctx)
	if err != nil {
		return "", err
	}
	if t := all[account]; t.ID != "" {
		if there, err := c.hasTunnel(ctx, account, t.ID); err != nil || there {
			return t.ID, err
		}
	}
	key := make([]byte, 32)
	_, _ = rand.Read(key) // never fails
	t := tunnel{Secret: base64.StdEncoding.EncodeToString(key)}
	if t.ID, err = c.addTunnel(ctx, account, "gocker-"+strings.ToLower(core.NewSecret(8)), t.Secret); err != nil {
		return "", err
	}
	all[account] = t
	raw, err := json.Marshal(all)
	if err == nil {
		err = s.o.Store.SetSecretSetting(ctx, secretTunnels, string(raw))
	}
	if err != nil {
		return "", errors.Join(err, c.dropTunnel(ctx, account, t.ID))
	}
	return t.ID, nil
}

// Tunnel tells how the tunnel behind a name is.
func (s *Service) Tunnel(host string) (open bool, problem core.Text) {
	z, ok := s.zoneOf(host)
	if !ok {
		return false, core.T("Gocker is no longer connected to the Cloudflare account of this name.", "Gocker artık bu adın Cloudflare hesabına bağlı değil.")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	r := s.open[z.Account.ID]
	if r == nil {
		return false, core.Text{}
	}
	return r.status == statusOpen, r.problem
}

func (s *Service) Routes(_, api *gin.RouterGroup) {
	g := api.Group("/cloudflare", httpx.Need(core.CapSettings))
	g.GET("", s.get)
	g.PUT("", s.o.Confirm, s.put)
	g.DELETE("", s.o.Confirm, s.delete)
	g.PUT("/everyone", s.putEveryone)
	g.PUT("/panel", httpx.Need(core.CapAll), s.o.Confirm, s.putPanel)
}

type zoneView struct {
	Name    string    `json:"name"`
	Account string    `json:"account"`
	Tunnel  string    `json:"tunnel"` // off, connecting, open, failed
	Problem core.Text `json:"problem"`
}

func (s *Service) get(c *gin.Context) {
	out := gin.H{"connected": s.client() != nil, "zones": []zoneView{}, "everyone": s.Everyone(), "panel": gin.H{"name": s.panelName(), "address": s.panelAddress(), "on": s.PrivateName() != "", "secure": s.PrivateName() != "" && s.o.PanelSecure != nil && s.o.PanelSecure()}}
	if cl := s.client(); cl != nil {
		if err := s.refresh(c.Request.Context(), cl); err != nil {
			out["problem"] = httpx.Message(known(err))
		}
		s.mu.Lock()
		views := []zoneView{}
		for _, z := range s.state.Zones {
			v := zoneView{Name: z.Name, Account: z.Account.Name, Tunnel: statusOff}
			if r := s.open[z.Account.ID]; r != nil {
				v.Tunnel, v.Problem = r.status, r.problem
			}
			views = append(views, v)
		}
		s.mu.Unlock()
		out["zones"] = views
	}
	httpx.OK(c, out)
}

func (s *Service) put(c *gin.Context) {
	var in struct {
		Token string `json:"token"`
	}
	if !httpx.Bind(c, &in) {
		return
	}
	ctx := c.Request.Context()
	in.Token = strings.TrimSpace(in.Token)
	if in.Token == "" || len(in.Token) > 500 || strings.ContainsFunc(in.Token, func(r rune) bool { return r <= ' ' || r > '~' }) {
		httpx.Fail(c, errToken)
		return
	}
	cl := &client{base: s.o.API, token: in.Token, http: s.http}
	zones, err := cl.zones(ctx)
	if a := (*apiError)(nil); errors.As(err, &a) && !errors.Is(err, errAway) {
		err = errToken.With(err)
	}
	if err == nil && len(zones) == 0 {
		err = core.Bad("token", "no_zones", core.T("This token sees no active domain. Give it access to at least one.", "Bu anahtar etkin bir alan adı görmüyor. En az birine erişim verin."))
	}
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	if err := s.o.Store.SetSecretSetting(ctx, secretToken, in.Token); err != nil {
		httpx.Fail(c, err)
		return
	}
	s.mu.Lock()
	s.token = in.Token
	s.mu.Unlock()
	err = s.change(ctx, func(st *state) {
		st.Zones = zones
		if st.Sign == "" {
			st.Sign = strings.ToLower(core.NewSecret(8))
		}
	})
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	s.Wake()
	s.o.Audit.Record(ctx, httpx.User(c), "cloudflare.connect", "settings", settingState, map[string]any{"domains": len(zones)})
	s.get(c)
}

// delete forgets the account. Records and tunnels at Cloudflare stay, so that no site goes offline by surprise; names
// that come through a tunnel stop, because it is ours to run.
func (s *Service) delete(c *gin.Context) {
	ctx := c.Request.Context()
	if err := s.o.Store.SetSecretSetting(ctx, secretToken, ""); err != nil {
		httpx.Fail(c, err)
		return
	}
	s.mu.Lock()
	s.token = ""
	s.mu.Unlock()
	if err := s.change(ctx, func(st *state) { st.Zones, st.Panel = nil, "" }); err != nil {
		httpx.Fail(c, err)
		return
	}
	s.Wake()
	s.o.Audit.Record(ctx, httpx.User(c), "cloudflare.disconnect", "settings", settingState, nil)
	s.get(c)
}

func (s *Service) putEveryone(c *gin.Context) {
	var in struct {
		On bool `json:"on"`
	}
	if !httpx.Bind(c, &in) {
		return
	}
	ctx := c.Request.Context()
	if err := s.change(ctx, func(st *state) { st.Everyone = in.On }); err != nil {
		httpx.Fail(c, err)
		return
	}
	s.o.Audit.Record(ctx, httpx.User(c), "cloudflare.everyone", "settings", settingState, map[string]any{"on": in.On})
	httpx.OK(c, nil)
}

func (s *Service) panelName() string {
	if s.o.PanelName == nil {
		return ""
	}
	return s.o.PanelName()
}

func (s *Service) panelAddress() string {
	if s.o.PanelAddress == nil {
		return ""
	}
	return s.o.PanelAddress()
}

// putPanel makes the panel's name lead to its private address, or removes that again. With the name comes a certificate,
// although nobody can reach the panel from the internet.
func (s *Service) putPanel(c *gin.Context) {
	var in struct {
		On      bool `json:"on"`
		Replace bool `json:"replace"`
	}
	if !httpx.Bind(c, &in) {
		return
	}
	ctx := c.Request.Context()
	name, addr := s.panelName(), s.panelAddress()
	var err error
	switch {
	case !in.On:
		s.mu.Lock()
		name = s.state.Panel
		s.mu.Unlock()
		if name != "" {
			err = s.Forget(ctx, name)
		}
		name = ""
	case name == "" || addr == "":
		err = core.Conflict("no_private_panel", core.T(
			"First set up private access and give the panel a name there.",
			"Önce özel erişimi kurun ve orada panele bir ad verin."))
	default:
		err = s.Lead(ctx, name, []string{addr}, in.Replace)
	}
	if err == nil {
		err = s.change(ctx, func(st *state) { st.Panel = name })
	}
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	if s.o.OnPanel != nil {
		s.o.OnPanel()
	}
	s.o.Audit.Record(ctx, httpx.User(c), "cloudflare.panel", "settings", settingState, map[string]any{"name": name})
	s.get(c)
}
