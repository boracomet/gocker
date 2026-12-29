package auth

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/httpx"
	"github.com/boracomet/gocker/internal/store"
)

const (
	sessionCookie = "gocker_session"
	tokenPrefix   = "gkr_"
	secretBytes   = 32 // 256 bits
	secretLen     = 52 // the same as text

	confirmFor   = 10 * time.Minute
	touchEvery   = time.Minute // how often "last seen" is written
	maxSessions  = 50          // per person; the least used ones end first
	maxUserAgent = 300

	// Whoever came through the sign-in provider has to go there again after a working day. Somebody who left the
	// company is out then, without anybody here having to know.
	providedLife = 12 * time.Hour

	actionSignIn = "auth.login"
	rememberSeen = 90 * 24 * time.Hour
	apiPrefix    = "/api/v1"
)

// How somebody proved who they are, for the audit list.
const (
	byPassword = "password"
	byCode     = "2fa"
	byPasskey  = "passkey"
	byKeyAlone = "passkey-alone" // without the password
	byRecovery = "recovery"
	bySetup    = "setup"
	byInvite   = "invite"
)

// pathsWithout2FA are the only ones open to somebody who still has to turn on 2FA.
var pathsWithout2FA = []string{
	"/me", "/me/password", "/me/2fa/start", "/me/2fa/enable", "/me/2fa/disable", "/me/2fa/recovery", "/me/2fa/ask", "/me/passkeys", "/me/passkeys/start",
	"/me/oidc/confirm/start", "/me/oidc/confirm",
	"/auth/confirm", "/auth/logout",
}

// without2FAKey marks the context of a request to one of them.
type without2FAKey struct{}

func (s *Service) twoFactorMet(ctx context.Context, a access) bool {
	return !s.mustEnable(a.p.Caps, a.twoFactor) || ctx.Value(without2FAKey{}) != nil
}

// Authenticate implements httpx.Authenticator. A changed role or a disabled account counts from the next request on,
// because everything is read again each time. Still does the same for requests that stay open.
func (s *Service) Authenticate(r *http.Request, ip string) (*core.Principal, error) {
	var a access
	var err error
	// A request with a bearer token skips the origin check, so it must never fall back to the cookie.
	if scheme, token, _ := strings.Cut(r.Header.Get("Authorization"), " "); strings.EqualFold(scheme, "bearer") {
		a, err = s.byToken(r.Context(), strings.TrimSpace(token))
	} else {
		a, err = s.bySession(r)
	}
	if err != nil {
		return nil, err
	}
	if slices.Contains(pathsWithout2FA, strings.TrimPrefix(r.URL.Path, apiPrefix)) {
		*r = *r.WithContext(context.WithValue(r.Context(), without2FAKey{}, true))
	}
	if !s.twoFactorMet(r.Context(), a) {
		return nil, errMustTwoFactor
	}
	a.p.IP = ip
	return a.p, s.loadRights(r.Context(), a)
}

// access is a valid session or API token and the person it belongs to.
type access struct {
	p                         *core.Principal // without grants, see loadGrants
	twoFactor                 bool
	lastUse, expires, confirm int64

	only []string   // the apps an API token is for, nil = whatever its person may do
	most core.Level // with them
}

const (
	principalCols = `u.id, u.email, u.name, u.locale, u.role_id, ` + store.TwoFactorOn + `, r.caps`
	sessionSelect = `SELECT s.last_seen_at, s.expires_at, s.confirmed_at, ` + principalCols + `
		FROM sessions s JOIN users u ON u.id = s.user_id JOIN roles r ON r.id = u.role_id WHERE u.disabled = 0 AND s.id_hash = ?`
	tokenSelect = `SELECT t.id, t.read_only, t.full_rights, t.last_used_at, t.expires_at, t.apps, t.level, ` + principalCols + `
		FROM api_tokens t JOIN users u ON u.id = t.user_id JOIN roles r ON r.id = u.role_id WHERE u.disabled = 0 AND `
)

// loadSession and loadToken only read. They return core.ErrUnauthorized for everything that no longer counts.
func (s *Service) loadSession(ctx context.Context, q querier, idHash string) (access, error) {
	a := access{p: &core.Principal{SessionID: idHash}}
	err := a.scan(q.QueryRowContext(ctx, sessionSelect, idHash), &a.lastUse, &a.expires, &a.confirm)
	ms := s.now().UnixMilli()
	// The second test makes a shorter setting count for sessions that already exist.
	if err == nil && (a.expires <= ms || a.lastUse+s.settings.Load().sessionLife().Milliseconds() <= ms) {
		err = core.ErrUnauthorized
	}
	return a, err
}

func (s *Service) loadToken(ctx context.Context, where, value string) (access, error) {
	a, only := access{p: &core.Principal{}}, ""
	err := a.scan(s.store.DB.QueryRowContext(ctx, tokenSelect+where, value), &a.p.TokenID, &a.p.ReadOnly, &a.p.Full, &a.lastUse, &a.expires, &only, &a.most)
	if err == nil && a.expires > 0 && a.expires <= s.now().UnixMilli() {
		err = core.ErrUnauthorized
	}
	if err == nil && only != "" {
		a.only = []string{}
		err = json.Unmarshal([]byte(only), &a.only)
	}
	return a, err
}

// loadRights adds what somebody may do with single apps and repositories. A token for some apps keeps nothing of the
// role but these apps: no right over the panel, no repository and no app that is made later. It never gets more than
// its person has at this moment.
func (s *Service) loadRights(ctx context.Context, a access) error {
	if err := loadGrants(ctx, s.store.DB, a.p); err != nil || a.only == nil {
		return err
	}
	grants := []core.Grant{}
	for _, id := range a.only {
		app, err := s.store.App(ctx, id)
		if errors.Is(err, core.ErrNotFound) {
			continue
		}
		if err != nil {
			return err
		}
		if l := min(a.p.LevelOn(app), a.most); l > core.LevelNone {
			grants = append(grants, core.Grant{Kind: core.GrantApp, TargetID: id, Level: l})
		}
	}
	a.p.Caps, a.p.Grants = nil, grants
	return nil
}

func (a *access) scan(row *sql.Row, first ...any) error {
	var caps string
	err := row.Scan(append(first, &a.p.UserID, &a.p.Email, &a.p.Name, &a.p.Locale, &a.p.RoleID, &a.twoFactor, &caps)...)
	if errors.Is(err, sql.ErrNoRows) {
		return core.ErrUnauthorized
	}
	if err != nil {
		return err
	}
	return json.Unmarshal([]byte(caps), &a.p.Caps)
}

// loadGrants adds what a role may do with single apps and repositories. Who may do everything needs none.
func loadGrants(ctx context.Context, q querier, p *core.Principal) (err error) {
	if !p.Can(core.CapAll) {
		p.Grants, err = grantsOf(ctx, q, p.RoleID)
	}
	return err
}

func (s *Service) bySession(r *http.Request) (access, error) {
	cookie, err := readCookie(r, sessionCookie)
	if err != nil || len(cookie.Value) != secretLen {
		return access{}, core.ErrUnauthorized
	}
	a, err := s.loadSession(r.Context(), s.store.DB, hashToken(cookie.Value))
	if err != nil {
		return a, err
	}
	now := s.now()
	ms := now.UnixMilli()
	if ms-a.lastUse >= touchEvery.Milliseconds() {
		if _, err := s.store.DB.ExecContext(r.Context(), `UPDATE sessions SET last_seen_at = ?1, expires_at = CASE WHEN ends_at > 0 AND ends_at < ?2 THEN ends_at ELSE ?2 END WHERE id_hash = ?3`, ms, now.Add(s.settings.Load().sessionLife()).UnixMilli(), a.p.SessionID); err != nil {
			slog.Warn("session not extended", "err", err)
		}
	}
	// A time in the future means that the clock was set back since then. It counts for nothing.
	if ago := ms - a.confirm; a.confirm > 0 && ago >= 0 && ago < confirmFor.Milliseconds() {
		// RequireConfirm runs later and sees only the request.
		*r = *r.WithContext(Confirmed(r.Context()))
	}
	return a, nil
}

func (s *Service) byToken(ctx context.Context, token string) (access, error) {
	if !strings.HasPrefix(token, tokenPrefix) || len(token) != len(tokenPrefix)+secretLen {
		return access{}, core.ErrUnauthorized
	}
	a, err := s.loadToken(ctx, `t.token_hash = ?`, hashToken(token))
	if err != nil {
		return a, err
	}
	if ms := s.now().UnixMilli(); ms-a.lastUse >= touchEvery.Milliseconds() {
		if _, err := s.store.DB.ExecContext(ctx, `UPDATE api_tokens SET last_used_at = ? WHERE id = ?`, ms, a.p.TokenID); err != nil {
			slog.Warn("token use not recorded", "err", err)
		}
	}
	return a, nil
}

// signIn starts a session for somebody who has just proved who they are, and answers with {user: Me}.
// It fails when the account was disabled or got another password since p was read.
func (s *Service) signIn(c *gin.Context, p person, how string) {
	ctx := context.WithoutCancel(c.Request.Context())
	token := core.NewSecret(secretBytes)
	now := s.now()
	ms := now.UnixMilli()
	ip, agent := c.RemoteIP(), cut(c.Request.UserAgent(), maxUserAgent)
	device := deviceName(agent)
	known, err := s.seenBefore(ctx, p.id, network(ip), device)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	ends, expires := int64(0), now.Add(s.settings.Load().sessionLife()).UnixMilli()
	if p.provided || p.roleID != core.RoleOwner && s.onlyProvider(ctx) {
		ends = now.Add(providedLife).UnixMilli()
		expires = min(expires, ends)
	}
	confirmed := ms
	if how == byKeyAlone || p.provided {
		confirmed = 0 // sensitive steps need a separate confirmation
	}
	err = s.store.Tx(ctx, func(tx *sql.Tx) error {
		if old, err := readCookie(c.Request, sessionCookie); err == nil {
			if _, err := tx.ExecContext(ctx, `DELETE FROM sessions WHERE id_hash = ?`, hashToken(old.Value)); err != nil {
				return err
			}
		}
		res, err := tx.ExecContext(ctx, `INSERT INTO sessions (id_hash, user_id, created_at, last_seen_at, expires_at, ends_at, ip, user_agent, confirmed_at)
			SELECT ?, id, ?, ?, ?, ?, ?, ?, ? FROM users WHERE id = ? AND disabled = 0 AND password_changed_at = ?`,
			hashToken(token), ms, ms, expires, ends, ip, agent, confirmed, p.id, p.changedAt)
		if err := affected(res, err, errLogin); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM sessions WHERE user_id = ?1 AND id_hash NOT IN
			(SELECT id_hash FROM sessions WHERE user_id = ?1 ORDER BY last_seen_at DESC, created_at DESC LIMIT ?2)`, p.id, maxSessions); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `UPDATE users SET last_login_at = ? WHERE id = ?`, ms, p.id)
		return err
	})
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	setCookie(c, token)
	s.rememberBrowser(c, p.email)
	s.recordOwn(ctx, p.principal(ip), actionSignIn, map[string]any{"device": device, "network": network(ip), "method": how})
	if !known && how != bySetup && how != byInvite {
		s.notifySignIn(ctx, p.id, device, ip)
	}
	httpx.OK(c, gin.H{"user": s.view(p)})
}

// seenBefore looks for an earlier sign-in from the same browser and network in the audit list.
func (s *Service) seenBefore(ctx context.Context, userID, network, device string) (yes bool, err error) {
	err = s.store.DB.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM audit_log WHERE at > ? AND user_id = ? AND action = ?
		AND json_extract(detail, '$.network') = ? AND json_extract(detail, '$.device') = ?)`,
		s.now().Add(-rememberSeen).UnixMilli(), userID, actionSignIn, network, device).Scan(&yes)
	return yes, err
}

func (s *Service) notifySignIn(ctx context.Context, userID, device, ip string) {
	browser := core.Plain(device)
	if device == "?" {
		browser = core.T("an unknown browser", "bilinmeyen bir tarayıcı")
	}
	s.notify(ctx, core.Event{
		Kind: core.EventSignIn, Severity: core.SeverityWarning, UserID: userID,
		Title: core.T("New sign-in to your account", "Hesabınıza yeni bir giriş yapıldı"),
		Body: core.Tf(
			"Somebody signed in to your Gocker account from a browser or address we have not seen before: %s, address %s.\n\nIf this was you, there is nothing to do. If not, change your password now and end the other sessions on your account page.",
			"Gocker hesabınıza daha önce görmediğimiz bir tarayıcıdan ya da adresten giriş yapıldı: %s, adres %s.\n\nBu sizseniz yapmanız gereken bir şey yok. Değilseniz parolanızı hemen değiştirin ve hesap sayfanızdan diğer oturumları kapatın.", browser, ip),
	})
}

// cookieName is what a cookie is called on this connection. Browsers accept a name with __Host- only over TLS and
// only from this very host. Without it an app on shop.example.com could set a cookie for panel.example.com too, and
// sign its owner out or into an account of somebody else.
// They also send a cookie to every port of a name. Without the port in it, signing in to a server through SSH on
// another port would sign people out of the panel at home.
func cookieName(r *http.Request, name string) string {
	if httpx.Secure(r) {
		return "__Host-" + name
	}
	if _, port, err := net.SplitHostPort(r.Host); err == nil && port != "7878" {
		if n, err := strconv.ParseUint(port, 10, 16); err == nil {
			return name + "_" + strconv.FormatUint(n, 10)
		}
	}
	return name
}

// readCookie finds a cookie. Before 0.4 its name had no port, so whoever signed in then stays signed in. A cookie of
// another panel can be found that way too, but nobody knows it here.
func readCookie(r *http.Request, name string) (*http.Cookie, error) {
	cookie, err := r.Cookie(cookieName(r, name))
	if err != nil && r.TLS == nil {
		return r.Cookie(name)
	}
	return cookie, err
}

// putCookie sets a cookie that scripts and other sites cannot use. A negative life removes it.
func putCookie(c *gin.Context, name, value string, life time.Duration) {
	http.SetCookie(c.Writer, &http.Cookie{
		Name: cookieName(c.Request, name), Value: value, Path: "/", MaxAge: int(life.Seconds()),
		HttpOnly: true, SameSite: http.SameSiteStrictMode, Secure: httpx.Secure(c.Request),
	})
}

// setCookie lets the browser keep the cookie for as long as any session can last. The session gets longer with every
// request but the cookie does not; when the session ends is decided here and not in the browser.
func setCookie(c *gin.Context, token string) {
	putCookie(c, sessionCookie, token, maxSessionDays*24*time.Hour)
}

func clearCookie(c *gin.Context) { putCookie(c, sessionCookie, "", -time.Second) }

func (s *Service) postLogout(c *gin.Context) {
	u := httpx.User(c)
	if _, err := s.store.DB.ExecContext(c.Request.Context(), `DELETE FROM sessions WHERE id_hash = ?`, u.SessionID); err != nil {
		httpx.Fail(c, err)
		return
	}
	clearCookie(c)
	s.recordOwn(c.Request.Context(), u, "auth.logout", nil)
	httpx.OK(c, nil)
}

func (s *Service) getSessions(c *gin.Context) {
	type item struct {
		ID         string `json:"id"`
		Current    bool   `json:"current"`
		IP         string `json:"ip"`
		Device     string `json:"device"`
		CreatedAt  int64  `json:"createdAt"`
		LastSeenAt int64  `json:"lastSeenAt"`
	}
	u, now := httpx.User(c), s.now()
	rows, err := s.store.DB.QueryContext(c.Request.Context(), `SELECT id_hash, ip, user_agent, created_at, last_seen_at FROM sessions
		WHERE user_id = ? AND expires_at > ? AND last_seen_at > ? ORDER BY last_seen_at DESC`,
		u.UserID, now.UnixMilli(), now.Add(-s.settings.Load().sessionLife()).UnixMilli())
	items, err := collect(rows, err, func(r *sql.Rows) (i item, err error) {
		var agent string
		err = r.Scan(&i.ID, &i.IP, &agent, &i.CreatedAt, &i.LastSeenAt)
		i.Device, i.Current = deviceName(agent), i.ID == u.SessionID
		return i, err
	})
	answerList(c, items, err)
}

func (s *Service) deleteSession(c *gin.Context) {
	u, id := httpx.User(c), c.Param("id")
	res, err := s.store.DB.ExecContext(c.Request.Context(), `DELETE FROM sessions WHERE id_hash = ? AND user_id = ?`, id, u.UserID)
	if err := affected(res, err, core.ErrNotFound); err != nil {
		httpx.Fail(c, err)
		return
	}
	if id == u.SessionID {
		clearCookie(c)
	}
	s.recordOwn(c.Request.Context(), u, "session.end", nil)
	httpx.OK(c, nil)
}

func (s *Service) postEndOthers(c *gin.Context) {
	u := httpx.User(c)
	if err := endSessions(c.Request.Context(), s.store.DB, u.UserID, u.SessionID); err != nil {
		httpx.Fail(c, err)
		return
	}
	s.recordOwn(c.Request.Context(), u, "session.end_others", nil)
	httpx.OK(c, nil)
}

// endSessions ends every session of a person except one ("" ends all).
func endSessions(ctx context.Context, q querier, userID, except string) error {
	_, err := q.ExecContext(ctx, `DELETE FROM sessions WHERE user_id = ? AND id_hash <> ?`, userID, except)
	return err
}

// collect reads all rows; the result is never nil, so lists are never null.
func collect[T any](rows *sql.Rows, err error, scan func(*sql.Rows) (T, error)) ([]T, error) {
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []T{}
	for rows.Next() {
		v, err := scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

func answerList[T any](c *gin.Context, items []T, err error) {
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, gin.H{"items": items})
}
