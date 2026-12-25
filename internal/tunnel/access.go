package tunnel

import (
	"context"
	"database/sql"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/httpx"
	"github.com/boracomet/gocker/internal/store"
)

const (
	accessKey = "access"
	maxAllow  = 64
	maxHosts  = 32
)

type accessSettings struct {
	Mode      string   `json:"mode"`
	Allow     []string `json:"allow"`
	Hosts     []string `json:"hosts"`
	PanelHost string   `json:"panelHost"`
}

// access returns the saved rules. When the row is damaged it returns the closed defaults and what is wrong.
func (s *Service) access(ctx context.Context) (a accessSettings, damage, err error) {
	closed := accessSettings{Mode: modeLocal, Allow: []string{}, Hosts: []string{}}
	a = closed
	found, err := s.o.Store.Setting(ctx, accessKey, &a)
	if !found {
		return closed, nil, err
	}
	if damage = err; damage == nil {
		a, damage = a.clean()
	}
	if damage == nil && a.Mode == modePublic && a.PanelHost == "" {
		damage = errPanelHostNeeded
	}
	if damage != nil {
		return closed, damage, nil
	}
	return a, nil, nil
}

func (s *Service) getAccess(c *gin.Context) {
	a, _, err := s.access(c.Request.Context())
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, gin.H{
		"mode": a.Mode, "allow": a.Allow, "hosts": a.Hosts, "panelHost": a.PanelHost,
		"listen": s.o.PanelAddr, "yourIp": callerIP(c).String(), "publicIps": s.PublicIPs(c.Request.Context()),
		"problem": s.accessProblem(c.Request, callerIP(c)),
	})
}

func callerIP(c *gin.Context) netip.Addr {
	ip, _ := netip.ParseAddr(c.RemoteIP())
	return ip.Unmap().WithZone("")
}

// localIP is the address of this machine the connection came in on.
func localIP(r *http.Request) netip.Addr {
	a, _ := r.Context().Value(http.LocalAddrContextKey).(net.Addr)
	if a == nil {
		return netip.Addr{}
	}
	at, _ := netip.ParseAddrPort(a.String())
	return at.Addr().Unmap().WithZone("")
}

// clean validates the settings a person sent and brings them into one form.
func (a accessSettings) clean() (accessSettings, error) {
	out := accessSettings{Mode: a.Mode, Allow: []string{}, Hosts: []string{}, PanelHost: cleanHost(a.PanelHost)}
	if a.Mode != modeLocal && a.Mode != modeTunnel && a.Mode != modePublic {
		return out, errMode
	}
	if len(a.Allow) > maxAllow {
		return out, errAllow
	}
	for _, v := range a.Allow {
		p, ok := parseAllow(v)
		if !ok {
			return out, errAllow
		}
		if !slices.Contains(out.Allow, p.String()) {
			out.Allow = append(out.Allow, p.String())
		}
	}
	if len(a.Hosts) > maxHosts {
		return out, errHosts
	}
	for _, v := range a.Hosts {
		h, ok := parseHost(v)
		if !ok {
			return out, orSpelling(v, errHosts)
		}
		if !slices.Contains(out.Hosts, h) {
			out.Hosts = append(out.Hosts, h)
		}
	}
	if out.PanelHost != "" && !domainName(out.PanelHost) {
		return out, orSpelling(out.PanelHost, errPanelHost)
	}
	return out, nil
}

func (s *Service) putAccess(c *gin.Context) {
	var in accessSettings
	if !httpx.Bind(c, &in) {
		return
	}
	if err := s.saveAccess(c, in); err != nil {
		httpx.Fail(c, err)
		return
	}
	s.getAccess(c)
}

func (s *Service) saveAccess(c *gin.Context, in accessSettings) error {
	ctx, user := c.Request.Context(), httpx.User(c)
	a, err := in.clean()
	if err != nil {
		return err
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	saved, damage, err := s.access(ctx)
	if err != nil {
		return err
	}
	// The links in invitation and password mails follow the mode and the names, so whoever changes
	// those could receive them. The list of networks alone is harmless in that way.
	moves := damage != nil || !a.sameAddress(saved)
	if moves {
		if !user.Can(core.CapAll) {
			return errOwnersOnly
		}
		if err := s.checkNames(ctx, a); err != nil {
			return err
		}
		if err := s.checkPublic(ctx, a, user.UserID); err != nil {
			return err
		}
	}
	old := s.policy.Load()
	next, err := newPolicy(a, old.network)
	if err != nil {
		return err
	}
	if !s.reaches(next, callerIP(c), localIP(c.Request)) {
		return errLockOut
	}
	if err := s.o.Store.SetSetting(ctx, accessKey, a); err != nil {
		return err
	}
	ctx = context.WithoutCancel(ctx) // saved: the running policy must follow
	if err := s.reload(ctx); err != nil {
		return err
	}
	if moves {
		// An app may have taken the name between the check above and now.
		if err := s.checkNames(ctx, a); err != nil {
			return errors.Join(err, s.o.Store.SetSetting(ctx, accessKey, saved), s.reload(ctx))
		}
	}
	s.o.Audit.Record(ctx, user, "access.update", "settings", accessKey, map[string]any{"mode": a.Mode, "before": old.mode, "allow": a.Allow, "hosts": a.Hosts, "panelHost": a.PanelHost})
	return nil
}

// sameAddress reports whether the panel is opened in the same way as with b; only the networks may differ.
func (a accessSettings) sameAddress(b accessSettings) bool {
	sorted := func(l []string) []string { return slices.Sorted(slices.Values(l)) }
	return a.Mode == b.Mode && a.PanelHost == b.PanelHost && slices.Equal(sorted(a.Hosts), sorted(b.Hosts))
}

// checkPublic makes sure that a panel for the whole internet has a name and a careful owner.
func (s *Service) checkPublic(ctx context.Context, a accessSettings, userID string) error {
	if a.Mode != modePublic {
		return nil
	}
	if a.PanelHost == "" {
		return errPanelHostNeeded
	}
	on, err := s.hasTwoFactor(ctx, userID)
	if err == nil && !on {
		err = errTwoFactorNeeded
	}
	return err
}

// checkNames refuses names that belong to an app or to the public status page. Browsers send a cookie to every port of a name,
// so the app would receive the panel's session.
func (s *Service) checkNames(ctx context.Context, a accessSettings) error {
	if a.PanelHost == "" && len(a.Hosts) == 0 {
		return nil
	}
	if s.o.StatusHost != nil {
		switch host := s.o.StatusHost(); {
		case host == "":
		case strings.EqualFold(host, a.PanelHost):
			return errStatusName("panelHost")
		case slices.Contains(a.Hosts, strings.ToLower(host)):
			return errStatusName("hosts")
		}
	}
	domains, err := s.o.Store.Domains(ctx, "")
	if err != nil {
		return err
	}
	for _, d := range domains {
		if strings.EqualFold(d.Host, a.PanelHost) {
			return errNameUsed("panelHost")
		}
		if slices.Contains(a.Hosts, strings.ToLower(d.Host)) {
			return errNameUsed("hosts")
		}
	}
	return nil
}

func (s *Service) hasTwoFactor(ctx context.Context, userID string) (on bool, err error) {
	err = s.o.Store.DB.QueryRowContext(ctx, `SELECT `+store.TwoFactorOn+` FROM users u WHERE u.id = ?`, userID).Scan(&on)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return on, err
}
