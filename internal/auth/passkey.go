package auth

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"log/slog"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/httpx"
	"github.com/boracomet/gocker/internal/store"
)

// maxPasskeys is per person.
const maxPasskeys = 10

// passkey lets somebody sign in with their fingerprint, their face, a PIN or a security key: after the password, or alone.
// The secret half stays with their device or password manager, which checks who uses it, so alone it is still two things in
// one. It works only under the name of the panel it was made for.
type passkey struct {
	ID         string `json:"id"`
	Name       string `json:"name"` // what the person called it, or the browser it was made with
	Host       string `json:"host"`
	CreatedAt  int64  `json:"createdAt"`
	LastUsedAt int64  `json:"lastUsedAt"`
	Alone      bool   `json:"alone"` // it works without the password

	credential string // the device's own name for it, base64url
}

func passkeysOf(ctx context.Context, q querier, userID string) ([]passkey, error) {
	rows, err := q.QueryContext(ctx, `SELECT id, name, host, created_at, last_used_at, alone, credential_id FROM passkeys WHERE user_id = ? ORDER BY created_at, id`, userID)
	return collect(rows, err, func(r *sql.Rows) (k passkey, err error) {
		return k, r.Scan(&k.ID, &k.Name, &k.Host, &k.CreatedAt, &k.LastUsedAt, &k.Alone, &k.credential)
	})
}

// credentials names the keys that work under this name of the panel.
func credentials(keys []passkey, host string) []string {
	ids := []string{}
	for _, k := range keys {
		if k.Host == host {
			ids = append(ids, k.credential)
		}
	}
	return ids
}

// challengeOf is the number a device has to sign. It belongs to one ticket, so it counts as often as the ticket: once.
func challengeOf(ticket string) string {
	sum := sha256.Sum256([]byte("passkey:" + ticket))
	return webText.EncodeToString(sum[:])
}

// passkeySite selects a configured origin by its authority. Host never supplies the expected origin.
func (s *Service) passkeySite(c *gin.Context) (host, origin string) {
	if s.opt.PasskeyOrigins != nil {
		for _, origin := range s.opt.PasskeyOrigins() {
			u, err := url.Parse(origin)
			if err == nil && strings.EqualFold(u.Host, c.Request.Host) {
				return keyHost(u.Host), origin
			}
		}
	}
	return "", ""
}

func (s *Service) asked(c *gin.Context, ticket string) question {
	host, origin := s.passkeySite(c)
	return question{challenge: challengeOf(ticket), host: host, origin: origin}
}

// ways tells the sign-in page how this person can pass the second step here.
type ways struct {
	Ticket    string   `json:"ticket"`
	App       bool     `json:"app"`                 // with a code from an authenticator app
	Passkey   *keyAsk  `json:"passkey"`             // with a key; null when none works under this name
	Elsewhere []string `json:"elsewhere,omitempty"` // other names of the panel their keys were made for
}

// keyAsk goes to navigator.credentials.get.
type keyAsk struct {
	Challenge string   `json:"challenge"`
	Host      string   `json:"host"`
	IDs       []string `json:"ids"`
}

func (s *Service) waysFor(c *gin.Context, p person, purpose string) (ways, error) {
	keys, err := passkeysOf(c.Request.Context(), s.store.DB, p.id)
	if err != nil {
		return ways{}, err
	}
	w := ways{Ticket: s.tickets.issue(purpose, p), App: p.appOn}
	host, _ := s.passkeySite(c)
	if ids := credentials(keys, host); len(ids) > 0 {
		w.Passkey = &keyAsk{Challenge: challengeOf(w.Ticket), Host: host, IDs: ids}
	}
	for _, k := range keys {
		if k.Host != host && !slices.Contains(w.Elsewhere, k.Host) {
			w.Elsewhere = append(w.Elsewhere, k.Host)
		}
	}
	return w, nil
}

// usePasskey accepts the answer of a device to the challenge of this ticket.
func (s *Service) usePasskey(ctx context.Context, p person, q question, in proof) error {
	if q.host == "" {
		return errPasskey
	}
	var id string
	var key []byte
	err := s.store.DB.QueryRowContext(ctx, `SELECT id, public_key FROM passkeys WHERE user_id = ? AND credential_id = ? AND host = ?`, p.id, in.ID, q.host).Scan(&id, &key)
	if errors.Is(err, sql.ErrNoRows) {
		return errPasskey
	}
	if err != nil {
		return err
	}
	count, err := in.signedBy(key, q)
	if err != nil {
		return errPasskey.With(err)
	}
	// Devices that count must count upwards; a number seen before means that somebody copied the key. Many always say 0.
	res, err := s.store.DB.ExecContext(ctx, `UPDATE passkeys SET sign_count = ?1, last_used_at = ?2 WHERE id = ?3 AND (sign_count < ?1 OR sign_count = 0 AND ?1 = 0)`, count, s.now().UnixMilli(), id)
	return affected(res, err, errPasskey)
}

func (s *Service) getPasskeys(c *gin.Context) {
	keys, err := passkeysOf(c.Request.Context(), s.store.DB, httpx.User(c).UserID)
	answerList(c, keys, err)
}

// postPasskeyStart answers with what navigator.credentials.create needs.
func (s *Service) postPasskeyStart(c *gin.Context) {
	u := httpx.User(c)
	host, _ := s.passkeySite(c)
	if host == "" {
		httpx.Fail(c, errPasskeyAddress)
		return
	}
	p, err := personByID(c.Request.Context(), s.store.DB, u.UserID)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	keys, err := passkeysOf(c.Request.Context(), s.store.DB, p.id)
	if err == nil && len(keys) >= maxPasskeys {
		err = errPasskeyLimit
	}
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	ticket := s.tickets.issue(forNewKey, p)
	httpx.OK(c, gin.H{"ticket": ticket, "challenge": challengeOf(ticket), "host": host, "user": gin.H{"id": p.id, "name": p.email, "displayName": p.name}, "ids": credentials(keys, host)})
}

func validKeyName(s string) (string, error) {
	return validLine("name", s, 60, core.T("Write a name of 1 to 60 characters, for example where this passkey is kept.", "1 ile 60 karakter arasında bir ad yazın; örneğin geçiş anahtarının nerede durduğunu."))
}

// freeName numbers a name that another key of this person already has, so that people can tell them apart.
func freeName(name string, keys []passkey) string {
	free := name
	for i := 2; slices.ContainsFunc(keys, func(k passkey) bool { return k.Name == free }); i++ {
		free = name + " " + strconv.Itoa(i)
	}
	return free
}

func (s *Service) postPasskey(c *gin.Context) {
	var in struct {
		Ticket  string `json:"ticket"`
		Passkey proof  `json:"passkey"`
		Name    string `json:"name"`
	}
	if !httpx.Bind(c, &in) {
		return
	}
	if in.Name = strings.TrimSpace(in.Name); in.Name != "" { // before the ticket is used up
		var err error
		if in.Name, err = validKeyName(in.Name); err != nil {
			httpx.Fail(c, err)
			return
		}
	}
	u, ctx := httpx.User(c), context.WithoutCancel(c.Request.Context())
	if t, ok := s.tickets.use(forNewKey, in.Ticket); !ok || t.userID != u.UserID || !s.tickets.redeem(in.Ticket) {
		httpx.Fail(c, errPasskeyLate)
		return
	}
	q := s.asked(c, in.Ticket)
	der, count, err := in.Passkey.newKey(q)
	if err != nil {
		httpx.Fail(c, errPasskeyNew.With(err))
		return
	}
	k := passkey{ID: core.NewID("pky"), Name: in.Name, Host: q.host, CreatedAt: s.now().UnixMilli(), Alone: true, credential: in.Passkey.ID}
	codes := []string{}
	err = s.store.Tx(ctx, func(tx *sql.Tx) error {
		if _, err := s.caller(ctx, tx, u); err != nil {
			return err
		}
		p, err := personByID(ctx, tx, u.UserID)
		if err != nil {
			return err
		}
		keys, err := passkeysOf(ctx, tx, p.id)
		if err != nil {
			return err
		}
		if len(keys) >= maxPasskeys {
			return errPasskeyLimit
		}
		if k.Name == "" {
			k.Name = freeName(deviceName(c.Request.UserAgent()), keys)
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO passkeys (id, user_id, credential_id, public_key, sign_count, host, name, created_at, alone) VALUES (?,?,?,?,?,?,?,?,1)`,
			k.ID, p.id, k.credential, der, count, k.Host, k.Name, k.CreatedAt); store.IsUnique(err) {
			return errPasskeyTwice
		} else if err != nil {
			return err
		}
		if p.twoFactor {
			return nil // the recovery codes they have stay good
		}
		codes = newRecoveryCodes()
		return replaceRecoveryCodes(ctx, tx, p.id, codes)
	})
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	s.recordOwn(ctx, u, "auth.passkey_add", map[string]any{"device": k.Name, "host": k.Host})
	s.tellKeyAdded(ctx, u.UserID)
	httpx.OK(c, gin.H{"item": k, "recoveryCodes": codes})
}

// deletePasskey removes one key. The last way to pass the second step stays: turning two-step sign-in off asks for a
// proof, and this must not be a way around it.
func (s *Service) deletePasskey(c *gin.Context) {
	u, id, ctx := httpx.User(c), c.Param("id"), context.WithoutCancel(c.Request.Context())
	var gone passkey
	err := s.store.Tx(ctx, func(tx *sql.Tx) error {
		if _, err := s.caller(ctx, tx, u); err != nil {
			return err
		}
		p, err := personByID(ctx, tx, u.UserID)
		if err != nil {
			return err
		}
		keys, err := passkeysOf(ctx, tx, p.id)
		if err != nil {
			return err
		}
		i := slices.IndexFunc(keys, func(k passkey) bool { return k.ID == id })
		if i < 0 {
			return core.ErrNotFound
		}
		if gone = keys[i]; len(keys) == 1 && !p.appOn {
			return errPasskeyLast
		}
		_, err = tx.ExecContext(ctx, `DELETE FROM passkeys WHERE id = ?`, id)
		return err
	})
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	s.recordOwn(ctx, u, "auth.passkey_delete", map[string]any{"device": gone.Name, "host": gone.Host})
	httpx.OK(c, nil)
}

// postTwoFactorAsk answers with the ways to prove a second step again, for turning it off.
func (s *Service) postTwoFactorAsk(c *gin.Context) {
	p, err := personByID(c.Request.Context(), s.store.DB, httpx.User(c).UserID)
	if err == nil && !p.twoFactor {
		err = errTwoFactorOff
	}
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	w, err := s.waysFor(c, p, forProof)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, w)
}

// wrongKey leaves a trace of a key that did not fit: whoever tries one already has the password.
func (s *Service) wrongKey(ctx context.Context, who *core.Principal, err error) {
	slog.Warn("a passkey was refused", "user", who.UserID, "err", err)
	s.recordOwn(ctx, who, "auth.login_failed", map[string]any{"method": byPasskey})
}

func (s *Service) tellTwoFactorOn(ctx context.Context, userID string) {
	s.tellAccount(ctx, userID, core.T("Two-step sign-in is on", "İki adımlı giriş açıldı"),
		core.T("From now on signing in to your Gocker account needs a second step after the password: a passkey or a code from your phone. Keep your recovery codes in a safe place.",
			"Bundan sonra Gocker hesabınıza girerken paroladan sonra ikinci bir adım istenecek: geçiş anahtarınız ya da telefonunuzdaki kod. Kurtarma kodlarınızı güvenli bir yerde saklayın."))
}

func (s *Service) tellKeyAdded(ctx context.Context, userID string) {
	s.tellAccount(ctx, userID, core.T("Sign in with a passkey", "Geçiş anahtarıyla giriş"),
		core.T("A passkey was added to your Gocker account. It can sign in without the password. The password alone is no longer enough, so keep your recovery codes in a safe place.\n\nIf this was not you, change your password now and remove it on your account page.",
			"Gocker hesabınıza bir geçiş anahtarı eklendi. Onunla parola yazmadan girilebilir. Yalnızca parola artık yetmez; bu yüzden kurtarma kodlarınızı güvenli bir yerde saklayın.\n\nBunu siz yapmadıysanız parolanızı hemen değiştirin ve onu hesap sayfanızdan kaldırın."))
}

func (s *Service) tellWayAdded(ctx context.Context, userID string) {
	s.tellAccount(ctx, userID, core.T("Another way to pass the second step", "İkinci adım için yeni bir yol eklendi"),
		core.T("A passkey or an authenticator app was added to your Gocker account.\n\nIf this was not you, change your password now and remove it on your account page.",
			"Gocker hesabınıza bir geçiş anahtarı ya da doğrulama uygulaması eklendi.\n\nBunu siz yapmadıysanız parolanızı hemen değiştirin ve onu hesap sayfanızdan kaldırın."))
}
