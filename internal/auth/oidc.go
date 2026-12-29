package auth

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/httpx"
	"github.com/boracomet/gocker/internal/store"
)

// Signing in with an account somewhere else (OpenID Connect). The provider takes the place of the password: a second step
// stays. Only people with an account here get in, unless the owner lets the provider bring new ones, see company.go.

const (
	providerKey    = "auth.provider"
	providerSecret = "settings:auth.provider:secretEnc"

	tripCookie   = "gocker_trip"
	tripScope    = "auth:trip"
	tripLife     = 10 * time.Minute
	callbackPath = apiPrefix + "/auth/oidc/callback"

	// What a trip is for. The page reads it from the start of the state, because it cannot read the cookie.
	forEntry = "in"
	forLink  = "link"
	forSure  = "sure" // to go on with a sensitive step, for somebody without a password

	byProvider = "provider"
)

var (
	errNoProvider   = &core.Error{Status: 404, Code: "no_provider", Message: core.T("This panel has no sign-in provider.", "Bu panelde bir giriş sağlayıcısı yok.")}
	errProviderOwn  = &core.Error{Status: 403, Code: "only_owner", Message: core.T("Only an owner can change the sign-in provider: it decides who gets in.", "Giriş sağlayıcısını yalnızca bir sahip değiştirebilir: kimin girebileceğine o karar verir.")}
	errTrip         = core.Bad("", "trip_expired", core.T("This sign-in took too long or was started in another window. Please start again.", "Bu giriş çok uzun sürdü ya da başka bir pencerede başlatıldı. Lütfen yeniden başlayın."))
	errStranger     = &core.Error{Status: 403, Code: "no_account", Message: core.T("There is no account here for this person. Ask an administrator of this panel for an invitation.", "Bu kişinin burada bir hesabı yok. Bu panelin bir yöneticisinden davet isteyin.")}
	errUnverified   = &core.Error{Status: 403, Code: "email_not_verified", Message: core.T("The provider does not confirm that this e-mail address is yours. Sign in with your password once and connect it under “My account”. If you have no password here, ask an owner of this panel.", "Sağlayıcı bu e-posta adresinin size ait olduğunu doğrulamıyor. Bir kez parolanızla girip “Hesabım” bölümünden bağlayın. Burada parolanız yoksa bu panelin bir sahibine başvurun.")}
	errOtherAccount = core.Conflict("other_identity", core.T("Your account here is connected with another account at the provider. Sign in with your password and disconnect that one first. If you have no password here, an administrator can delete the old account.", "Buradaki hesabınız sağlayıcıdaki başka bir hesaba bağlı. Parolanızla girip önce onu ayırın. Burada parolanız yoksa bir yönetici eski hesabı silebilir."))
	errTakenAccount = core.Conflict("identity_taken", core.T("This account at the provider already belongs to somebody else here.", "Sağlayıcıdaki bu hesap burada başka birine bağlı."))
	errRefused      = core.Bad("", "provider_refused", core.T("The provider did not let you in, or you stopped there.", "Sağlayıcı girişe izin vermedi ya da orada vazgeçtiniz."))

	guardProvider = guard{ip: rule{"provider", 20, 5 * time.Second, 15 * time.Minute, time.Hour}}
)

// providerSettings is stored as JSON. The secret is sealed.
type providerSettings struct {
	Issuer    string `json:"issuer"`
	ClientID  string `json:"clientId"`
	SecretEnc string `json:"secretEnc"`
	Name      string `json:"name"` // on the button; the host when empty

	Domains []string    `json:"domains,omitempty"` // people with a proven address there get an account by themselves
	Role    string      `json:"role,omitempty"`    // of such an account, see first
	Groups  []groupRole `json:"groups,omitempty"`  // the first one somebody belongs to decides their role, at every sign-in
	Trusted bool        `json:"trusted,omitempty"` // its addresses are right, also when it does not say so
	Only    bool        `json:"only,omitempty"`    // only owners may still use their password
}

func (p providerSettings) title() string {
	if p.Name != "" {
		return p.Name
	}
	return hostOf(p.Issuer)
}

func (s *Service) provider(ctx context.Context) (p providerSettings, err error) {
	ok, err := s.store.Setting(ctx, providerKey, &p)
	if err == nil && (!ok || p.Issuer == "") {
		err = errNoProvider
	}
	return p, err
}

func (s *Service) providerClientOf(p providerSettings) (oidcClient, error) {
	c := oidcClient{id: p.ClientID}
	if p.SecretEnc == "" {
		return c, nil
	}
	var err error
	c.secret, err = s.store.Box.Open(providerSecret, p.SecretEnc)
	return c, err
}

// callback is the address the provider sends people back to. They return to the name they came from, because the cookie
// of the trip only exists there. The provider accepts only the addresses that were entered at its side.
func callback(r *http.Request) string {
	scheme := "http://"
	if httpx.Secure(r) {
		scheme = "https://"
	}
	return scheme + r.Host + callbackPath
}

func (s *Service) getProvider(c *gin.Context) {
	p, err := s.provider(c.Request.Context())
	if err != nil && !errors.Is(err, errNoProvider) {
		httpx.Fail(c, err)
		return
	}
	scim, serr := s.scim(c.Request.Context())
	if serr != nil {
		httpx.Fail(c, serr)
		return
	}
	httpx.OK(c, gin.H{"on": err == nil, "issuer": p.Issuer, "clientId": p.ClientID, "hasSecret": p.SecretEnc != "", "name": p.Name, "callback": callback(c.Request),
		"domains": append([]string{}, p.Domains...), "role": p.first(), "groups": append([]groupRole{}, p.Groups...), "trusted": p.Trusted, "only": p.Only,
		"scim": scim.Hash != "", "scimUrl": strings.TrimSuffix(callback(c.Request), "/auth/oidc/callback") + "/scim/v2"})
}

func (s *Service) putProvider(c *gin.Context) {
	var in struct {
		Issuer       string  `json:"issuer"`
		ClientID     string  `json:"clientId"`
		ClientSecret *string `json:"clientSecret"` // missing: keep the stored one
		Name         string  `json:"name"`
		peopleRules
	}
	if !httpx.Bind(c, &in) {
		return
	}
	if !httpx.User(c).IsOwner() {
		httpx.Fail(c, errProviderOwn)
		return
	}
	in.Issuer, in.ClientID, in.Name = strings.TrimSuffix(strings.TrimSpace(in.Issuer), "/.well-known/openid-configuration"), strings.TrimSpace(in.ClientID), strings.TrimSpace(in.Name)
	if _, ok := safeURL(in.Issuer); !ok || len(in.Issuer) > 500 {
		httpx.Fail(c, core.Bad("issuer", "bad_issuer", core.T("Enter the address of the provider (issuer). It starts with https://", "Sağlayıcının adresini (issuer) girin. https:// ile başlar.")))
		return
	}
	if in.ClientID == "" || len(in.ClientID) > 500 {
		httpx.Fail(c, core.Bad("clientId", "bad_client", core.T("Enter the client ID the provider shows for this panel.", "Sağlayıcının bu panel için gösterdiği istemci kimliğini (client ID) girin.")))
		return
	}
	if len([]rune(in.Name)) > 40 {
		httpx.Fail(c, core.Bad("name", "bad_name", core.T("Use at most 40 characters.", "En fazla 40 karakter kullanın.")))
		return
	}
	if err := s.cleanRules(c.Request.Context(), &in.peopleRules); err != nil {
		httpx.Fail(c, err)
		return
	}
	found, err := s.oidc.find(c.Request.Context(), in.Issuer, true)
	if err != nil {
		httpx.Fail(c, providerProblem("issuer", err))
		return
	}
	next := providerSettings{Issuer: found.Issuer, ClientID: in.ClientID, Name: in.Name}
	ctx := context.WithoutCancel(c.Request.Context())
	s.settingsMu.Lock()
	defer s.settingsMu.Unlock()
	old, err := s.provider(ctx)
	if err != nil && !errors.Is(err, errNoProvider) {
		httpx.Fail(c, err)
		return
	}
	switch {
	case in.ClientSecret != nil && len(*in.ClientSecret) > 1000:
		httpx.Fail(c, core.Bad("clientSecret", "bad_secret", core.T("This client secret is too long.", "Bu istemci sırrı (client secret) çok uzun.")))
		return
	case in.ClientSecret != nil && *in.ClientSecret != "":
		next.SecretEnc = s.store.Box.Seal(providerSecret, strings.TrimSpace(*in.ClientSecret))
	case in.ClientSecret == nil && old.Issuer == next.Issuer: // never send a secret to another provider than it was made for
		next.SecretEnc = old.SecretEnc
	}
	if old.Issuer == next.Issuer {
		next.Domains, next.Role, next.Groups, next.Trusted, next.Only = old.Domains, old.Role, old.Groups, old.Trusted, old.Only
	}
	in.apply(&next)
	if err := next.fits(); err != nil {
		httpx.Fail(c, err)
		return
	}
	if err := s.storeProvider(ctx, httpx.User(c), old, &next); err != nil {
		httpx.Fail(c, err)
		return
	}
	s.store.Record(ctx, httpx.User(c), "settings.provider", "settings", "provider", map[string]any{"name": next.title(), "issuer": next.Issuer,
		"domains": next.Domains, "role": next.first(), "groups": next.Groups, "trusted": next.Trusted, "only": next.Only})
	httpx.OK(c, nil)
}

func (s *Service) deleteProvider(c *gin.Context) {
	if !httpx.User(c).IsOwner() {
		httpx.Fail(c, errProviderOwn)
		return
	}
	ctx := context.WithoutCancel(c.Request.Context())
	s.settingsMu.Lock()
	defer s.settingsMu.Unlock()
	old, err := s.provider(ctx)
	if err == nil {
		err = s.storeProvider(ctx, httpx.User(c), old, nil)
	}
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	s.store.Record(ctx, httpx.User(c), "settings.provider_removed", "settings", "provider", map[string]any{"name": old.title()})
	httpx.OK(c, nil)
}

// storeProvider writes the settings, or removes them when next is nil. Connections made with another provider, or as
// another client of the same one, name people in a way that means nothing any more, so they go.
func (s *Service) storeProvider(ctx context.Context, by *core.Principal, old providerSettings, next *providerSettings) error {
	return s.store.Tx(ctx, func(tx *sql.Tx) error {
		now, err := s.caller(ctx, tx, by, core.CapSettings)
		if err != nil {
			return err
		}
		if !now.IsOwner() {
			return errProviderOwn
		}
		if next == nil || next.Issuer != old.Issuer || next.ClientID != old.ClientID {
			if _, err := tx.ExecContext(ctx, `DELETE FROM user_identities`); err != nil {
				return err
			}
		}
		if next == nil || next.Issuer != old.Issuer { // the directory goes with its provider
			if _, err := tx.ExecContext(ctx, `DELETE FROM settings WHERE key = ?`, scimKey); err != nil {
				return err
			}
		}
		if next == nil {
			_, err = tx.ExecContext(ctx, `DELETE FROM settings WHERE key = ?`, providerKey)
			return err
		}
		if next.Only && !old.Only { // whoever is in with a password that no longer counts
			if _, err := tx.ExecContext(ctx, `DELETE FROM sessions WHERE ends_at = 0 AND user_id IN (SELECT id FROM users WHERE role_id <> ?)`, core.RoleOwner); err != nil {
				return err
			}
		}
		value, err := json.Marshal(next)
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO settings (key, value) VALUES (?, ?) ON CONFLICT (key) DO UPDATE SET value = excluded.value`, providerKey, string(value))
		return err
	})
}

// providerProblem tells what went wrong at the provider. Its own words are shown as they are.
func providerProblem(field string, err error) error {
	if !errors.Is(err, errProvider) {
		return err
	}
	why := strings.TrimPrefix(err.Error(), errProvider.Error()+": ")
	return &core.Error{Status: 400, Code: "provider_failed", Field: field, Message: core.Tf("The sign-in provider could not be used: %s", "Giriş sağlayıcısı kullanılamadı: %s", why)}
}

// getOIDC tells the sign-in page whether there is a button to show.
func (s *Service) getOIDC(c *gin.Context) {
	p, err := s.provider(c.Request.Context())
	if err != nil && !errors.Is(err, errNoProvider) {
		httpx.Fail(c, err)
		return
	}
	name := ""
	if err == nil {
		name = p.title()
	}
	key, err := s.keysAlone(c)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, gin.H{"name": name, "only": p.Only, "passkey": key})
}

// journey is what the browser carries in a sealed cookie while somebody is at the provider. So nothing has to be kept
// here for strangers, and only the browser that started can finish: nobody can be signed in to the account of another
// person by a link.
type journey struct {
	trip
	UserID  string `json:"userId"` // who wants to connect; empty when signing in
	Issuer  string `json:"issuer"`
	Expires int64  `json:"expires"`
	Note    string `json:"note"` // for whom the trip is, see SendOff
}

// answer is what the provider gave the browser to bring back.
type answer struct {
	Code  string `json:"code"`
	State string `json:"state"`
	Iss   string `json:"iss"`
	Error string `json:"error"`
}

// plan begins a trip. It returns where the browser goes and what it has to keep meanwhile.
func (s *Service) plan(ctx context.Context, purpose string, j journey) (to string, kept string, state string, err error) {
	p, err := s.provider(ctx)
	if err != nil {
		return "", "", "", err
	}
	e, err := s.oidc.find(ctx, p.Issuer, false)
	if err != nil {
		slog.Warn("sign-in provider", "err", err)
		return "", "", "", providerProblem("", err)
	}
	j.Issuer, j.Expires = p.Issuer, s.now().Add(tripLife).UnixMilli()
	j.State, j.Nonce, j.Verifier = purpose+"."+core.NewSecret(secretBytes), core.NewSecret(secretBytes), core.NewSecret(secretBytes)
	j.groups, j.again = j.groups || len(p.Groups) > 0, purpose == forSure
	if to, err = e.address(oidcClient{id: p.ClientID}, j.trip); err != nil {
		return "", "", "", err
	}
	text, err := json.Marshal(j)
	return to, s.store.Box.Seal(tripScope, string(text)), j.State, err
}

// settle checks the answer of the provider and returns who came back.
func (s *Service) settle(ctx context.Context, purpose, userID, kept string, in answer) (p providerSettings, who identity, j journey, err error) {
	text, err := s.store.Box.Open(tripScope, kept)
	if err != nil || json.Unmarshal([]byte(text), &j) != nil {
		return p, who, j, errTrip
	}
	if p, err = s.provider(ctx); err != nil {
		return p, who, j, err
	}
	left := j.Expires - s.now().UnixMilli()
	if in.State == "" || subtle.ConstantTimeCompare([]byte(in.State), []byte(j.State)) != 1 || !strings.HasPrefix(j.State, purpose+".") || j.UserID != userID ||
		j.Issuer != p.Issuer || left <= 0 || left > tripLife.Milliseconds() {
		return p, who, j, errTrip
	}
	if in.Iss != "" && in.Iss != p.Issuer { // the answer of another provider
		return p, who, j, errTrip
	}
	if in.Error != "" || in.Code == "" {
		slog.Info("sign-in provider refused", "error", shorten(in.Error))
		return p, who, j, errRefused
	}
	client, err := s.providerClientOf(p)
	if err != nil {
		return p, who, j, err
	}
	e, err := s.oidc.find(ctx, p.Issuer, false)
	if err == nil {
		who, err = s.oidc.redeem(ctx, e, client, j.trip, in.Code)
	}
	if err != nil {
		slog.Warn("sign-in provider", "err", err)
		return p, who, j, providerProblem("", err)
	}
	if purpose == forSure {
		// max_age requires auth_time. Allow time to finish the trip, but don't count an old SSO session.
		earliest := time.UnixMilli(j.Expires).Add(-tripLife - providerMaxAge).Truncate(time.Second)
		age := s.now().Sub(who.at)
		if who.at.IsZero() || who.at.Before(earliest) || age < -clockSlack || age >= confirmFor {
			return p, who, j, errTrip
		}
	}
	if p.Trusted && who.unsaid && who.email != "" {
		who.verified, who.believed = true, true
	}
	return p, who, j, nil
}

func (s *Service) depart(c *gin.Context, purpose, userID string) {
	to, kept, _, err := s.plan(c.Request.Context(), purpose, journey{UserID: userID, trip: trip{Redirect: callback(c.Request)}})
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	putCookie(c, tripCookie, kept, tripLife)
	httpx.OK(c, gin.H{"url": to})
}

func (s *Service) postOIDCStart(c *gin.Context) {
	if _, ok := s.allow(c, guardProvider, ""); ok {
		s.depart(c, forEntry, "")
	}
}

func (s *Service) postLinkStart(c *gin.Context) { s.depart(c, forLink, httpx.User(c).UserID) }

// getOIDCCallback is where the provider sends the browser. It only hands the answer to the page: a request that comes
// from another site carries no cookies of ours, one from the page does. Behind the # it reaches no log.
func (s *Service) getOIDCCallback(c *gin.Context) {
	q, out := c.Request.URL.Query(), url.Values{}
	for _, k := range []string{"code", "state", "iss", "error"} {
		if v := q.Get(k); v != "" {
			out.Set(k, cut(v, 4096))
		}
	}
	c.Header("Cache-Control", "no-store")
	c.Redirect(http.StatusSeeOther, "/#/oidc?"+out.Encode())
}

// arrive reads the answer of the provider from a request and returns who came back. It answers the request itself when
// nobody did.
func (s *Service) arrive(c *gin.Context, purpose, userID string) (p providerSettings, who identity, ok bool) {
	var in answer
	if !httpx.Bind(c, &in) {
		return p, who, false
	}
	cookie, err := c.Request.Cookie(cookieName(c.Request, tripCookie))
	if err != nil {
		httpx.Fail(c, errTrip)
		return p, who, false
	}
	putCookie(c, tripCookie, "", -time.Second) // one try for each trip
	if p, who, _, err = s.settle(c.Request.Context(), purpose, userID, cookie.Value, in); err != nil {
		httpx.Fail(c, err)
		return p, who, false
	}
	return p, who, true
}

func (s *Service) postOIDCFinish(c *gin.Context) {
	good, ok := s.allow(c, guardProvider, "")
	if !ok {
		return
	}
	set, who, ok := s.arrive(c, forEntry, "")
	if !ok {
		return
	}
	ctx := context.WithoutCancel(c.Request.Context())
	a, err := s.recognize(ctx, set, who)
	p := a.person
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	if p.disabled {
		s.recordOwn(ctx, p.principal(c.RemoteIP()), "auth.login_failed", map[string]any{"reason": "disabled"})
		httpx.Fail(c, errDisabled)
		return
	}
	good()
	s.tellArrival(ctx, a, p.principal(c.RemoteIP()), set, who)
	p.provided = true
	s.enter(c, p, byProvider)
}

func (s *Service) connect(ctx context.Context, tx *sql.Tx, userID string, who identity) error {
	var other bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM user_identities WHERE user_id = ? AND issuer = ?)`, userID, who.issuer).Scan(&other); err != nil {
		return err
	}
	if other {
		return errOtherAccount
	}
	now := s.now().UnixMilli()
	_, err := tx.ExecContext(ctx, `INSERT INTO user_identities (issuer, subject, user_id, email, created_at, last_used_at) VALUES (?,?,?,?,?,?)`,
		who.issuer, who.subject, userID, who.email, now, now)
	if store.IsUnique(err) {
		return errTakenAccount
	}
	return err
}

func (s *Service) noteLink(ctx context.Context, p *core.Principal, set providerSettings, who identity) {
	s.recordOwn(ctx, p, "auth.provider_linked", map[string]any{"provider": set.title(), "email": who.email})
}

// linked leaves a trace of a new way into an account and tells the person.
func (s *Service) linked(ctx context.Context, p *core.Principal, set providerSettings, who identity) {
	s.noteLink(ctx, p, set, who)
	s.tellAccount(ctx, p.UserID, core.T("Your account is connected with a sign-in provider", "Hesabınız bir giriş sağlayıcısına bağlandı"),
		core.Tf("You can now sign in to Gocker with %s (%s). Your password still works.\n\nIf this was not you, sign in, disconnect it under “My account” and change your password.",
			"Artık Gocker'a %s (%s) ile girebilirsiniz. Parolanız çalışmaya devam eder.\n\nBunu yapan siz değilseniz giriş yapın, “Hesabım” bölümünden bağlantıyı kesin ve parolanızı değiştirin.", core.Plain(set.title()), core.Plain(who.email)))
}

func (s *Service) getLink(c *gin.Context) {
	ctx := c.Request.Context()
	p, err := s.provider(ctx)
	if errors.Is(err, errNoProvider) {
		httpx.OK(c, gin.H{"name": "", "connected": false})
		return
	}
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	out := struct {
		Name       string `json:"name"`
		Connected  bool   `json:"connected"`
		Email      string `json:"email"`
		CreatedAt  int64  `json:"createdAt"`
		LastUsedAt int64  `json:"lastUsedAt"`
		OnlyWay    bool   `json:"onlyWay"` // it cannot be taken away
	}{Name: p.title(), Connected: true}
	err = s.store.DB.QueryRowContext(ctx, `SELECT email, created_at, last_used_at FROM user_identities WHERE user_id = ? AND issuer = ?`, httpx.User(c).UserID, p.Issuer).
		Scan(&out.Email, &out.CreatedAt, &out.LastUsedAt)
	if errors.Is(err, sql.ErrNoRows) {
		out.Connected, err = false, nil
	}
	if err == nil && out.Connected {
		var who person
		who, err = personByID(ctx, s.store.DB, httpx.User(c).UserID)
		out.OnlyWay = err == nil && who.onlyThere(p)
	}
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, out)
}

// postLink connects the signed-in person with whoever they are at the provider. The e-mail address may differ.
func (s *Service) postLink(c *gin.Context) {
	u := httpx.User(c)
	set, who, ok := s.arrive(c, forLink, u.UserID)
	if !ok {
		return
	}
	ctx := context.WithoutCancel(c.Request.Context())
	err := s.store.Tx(ctx, func(tx *sql.Tx) error {
		if _, err := s.caller(ctx, tx, u); err != nil {
			return err
		}
		return s.connect(ctx, tx, u.UserID, who)
	})
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	s.linked(ctx, u, set, who)
	httpx.OK(c, nil)
}

func (s *Service) deleteLink(c *gin.Context) {
	ctx, u := context.WithoutCancel(c.Request.Context()), httpx.User(c)
	set, err := s.provider(ctx)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	p, err := personByID(ctx, s.store.DB, u.UserID)
	if err == nil && p.onlyThere(set) {
		err = errOnlyWay
	}
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	res, err := s.store.DB.ExecContext(ctx, `DELETE FROM user_identities WHERE user_id = ?`, u.UserID)
	if err := affected(res, err, core.ErrNotFound); err != nil {
		httpx.Fail(c, err)
		return
	}
	s.recordOwn(ctx, u, "auth.provider_unlinked", nil)
	httpx.OK(c, nil)
}

// challengeS256 is what the provider learns about the verifier before the code comes back (PKCE).
func challengeS256(verifier string) string {
	sum := sha256.Sum256([]byte(verifier))
	return webText.EncodeToString(sum[:])
}
