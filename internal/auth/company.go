package auth

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"net/url"
	"slices"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/httpx"
)

// What the owner lets the sign-in provider decide: who gets an account here and with which role, and who may open an
// app. Owners stand outside of all that. The provider can neither make one nor change or close one.

const (
	maxGroups  = 50
	maxDomains = 50
	forVisit   = "app" // a visitor of an app, see core.Company
)

var (
	errOnlyProvider = &core.Error{Status: 403, Code: "only_provider", Message: core.T("Here you sign in with your company account. Use the button for it below; only owners can still use their password.", "Buraya şirket hesabınızla girilir. Aşağıdaki düğmeyi kullanın; parolayı yalnızca sahipler kullanabilir.")}
	errRoleGiven    = core.Conflict("role_in_use", core.T("The sign-in provider gives this role. Choose another one there first, under Settings.", "Bu rolü giriş sağlayıcısı veriyor. Önce Ayarlar bölümünde orada başka bir rol seçin."))
	errNotSame      = core.Bad("", "other_identity", core.T("At the provider you are signed in as somebody else. Sign in there with the account that belongs to you here.", "Sağlayıcıda başka biri olarak giriş yapmışsınız. Orada, buradaki hesabınıza ait olan hesapla girin."))
	errHasPassword  = core.Conflict("has_password", core.T("You have a password here. Please type it to continue.", "Burada bir parolanız var. Devam etmek için lütfen onu yazın."))
)

type groupRole struct {
	Group string `json:"group"`
	Role  string `json:"role"`
}

// peopleRules are the fields of the settings that decide about people. What is missing stays as it is.
type peopleRules struct {
	Domains *[]string    `json:"domains"`
	Role    *string      `json:"role"`
	Groups  *[]groupRole `json:"groups"`
	Trusted *bool        `json:"trusted"`
	Only    *bool        `json:"only"`
}

func (r peopleRules) apply(p *providerSettings) {
	put(&p.Domains, r.Domains)
	put(&p.Role, r.Role)
	put(&p.Groups, r.Groups)
	put(&p.Trusted, r.Trusted)
	put(&p.Only, r.Only)
}

func put[T any](to, from *T) {
	if from != nil {
		*to = *from
	}
}

// cleanRules checks what an owner wrote.
func (s *Service) cleanRules(ctx context.Context, r *peopleRules) error {
	if r.Domains != nil {
		out := []string{}
		for _, d := range *r.Domains {
			if d = strings.TrimPrefix(normalEmail(d), "@"); d == "" || slices.Contains(out, d) {
				continue
			}
			if _, err := validEmail("a@" + d); err != nil || !strings.Contains(d, ".") {
				return core.Bad("domains", "bad_domain", core.Tf("“%s” is not the end of an e-mail address. It looks like example.com.", "“%s” bir e-posta adresinin sonu değil. Şuna benzer: example.com.", cut(d, 60)))
			}
			if core.FreeMail(d) {
				return core.Bad("domains", "everybody", core.Tf("Everybody in the world can get an address at %s. Invite these people one by one.", "%s adresini dünyada herkes alabilir. Bu kişileri tek tek davet edin.", d))
			}
			out = append(out, d)
		}
		if len(out) > maxDomains {
			return core.Bad("domains", "too_many", core.Tf("At most %d domains.", "En fazla %d alan adı.", maxDomains))
		}
		r.Domains = &out
	}
	good := func(field, id string) error {
		if id == core.RoleOwner {
			return core.Bad(field, "only_owner", core.T("The provider cannot make owners. Do that by hand under People.", "Sağlayıcı kimseyi sahip yapamaz. Bunu Kişiler bölümünden elle yapın."))
		}
		if _, err := roleByID(ctx, s.store.DB, id); errors.Is(err, core.ErrNotFound) {
			e := *errUnknownRole
			e.Field = field
			return &e
		} else if err != nil {
			return err
		}
		return nil
	}
	if r.Role != nil {
		if err := good("role", *r.Role); err != nil {
			return err
		}
	}
	if r.Groups == nil {
		return nil
	}
	if len(*r.Groups) > maxGroups {
		return core.Bad("groups", "too_many", core.Tf("At most %d groups.", "En fazla %d grup.", maxGroups))
	}
	for i, g := range *r.Groups {
		name, err := validLine("groups", g.Group, 200, core.T("Write the name of the group as the provider sends it.", "Grubun adını sağlayıcının gönderdiği gibi yazın."))
		if err != nil {
			return err
		}
		if err := good("groups", g.Role); err != nil {
			return err
		}
		(*r.Groups)[i].Group = name
	}
	return nil
}

// first is the role of a new account without a group.
func (p providerSettings) first() string {
	if p.Role == "" {
		return core.RoleViewer
	}
	return p.Role
}

// byGroup is the role of the first group somebody belongs to, or "".
func (p providerSettings) byGroup(who identity) string {
	for _, g := range p.Groups {
		if slices.Contains(who.groups, g.Group) {
			return g.Role
		}
	}
	return ""
}

// gives tells whether the provider may give a role to somebody.
func (p providerSettings) gives(role string) bool {
	return p.Role == role || slices.ContainsFunc(p.Groups, func(g groupRole) bool { return g.Role == role })
}

// welcomes tells whether somebody without an account gets one.
func (p providerSettings) welcomes(who identity) bool {
	return p.byGroup(who) != "" || who.domain() != "" && slices.Contains(p.Domains, who.domain())
}

// onlyProvider tells whether passwords count for owners only. When that cannot be read they count for nobody else.
func (s *Service) onlyProvider(ctx context.Context) bool {
	p, err := s.provider(ctx)
	return err == nil && p.Only || err != nil && !errors.Is(err, errNoProvider)
}

// arrival is somebody who came back from the provider.
type arrival struct {
	person
	isNew   bool   // connected with their account here just now
	made    bool   // got that account just now
	oldRole string // what they were until now, "" when their role stayed
}

// recognize finds the account of somebody the provider vouches for: the one connected with them, or else the one with
// their e-mail address, which is then connected. Somebody the owner welcomes gets a new one.
func (s *Service) recognize(ctx context.Context, set providerSettings, who identity) (a arrival, err error) {
	err = s.store.Tx(ctx, func(tx *sql.Tx) error {
		a = arrival{}
		var userID string
		err := tx.QueryRowContext(ctx, `SELECT user_id FROM user_identities WHERE issuer = ? AND subject = ?`, who.issuer, who.subject).Scan(&userID)
		switch {
		case err == nil:
			if a.person, err = personByID(ctx, tx, userID); err != nil {
				return err
			}
			_, err = tx.ExecContext(ctx, `UPDATE user_identities SET last_used_at = ?, email = ? WHERE issuer = ? AND subject = ?`, s.now().UnixMilli(), who.email, who.issuer, who.subject)
		case errors.Is(err, sql.ErrNoRows):
			if err = s.meet(ctx, tx, &a, set, who); err == nil && !a.disabled {
				a.isNew = true
				err = s.connect(ctx, tx, a.id, who)
			}
		}
		if err != nil || a.disabled {
			return err
		}
		return s.giveRole(ctx, tx, &a, set, who)
	})
	return a, err
}

// meet finds or makes the account of somebody who comes for the first time.
func (s *Service) meet(ctx context.Context, tx *sql.Tx, a *arrival, set providerSettings, who identity) (err error) {
	if who.email == "" {
		return errStranger
	}
	if !who.verified {
		return errUnverified // the same answer whether or not there is such an account
	}
	a.person, err = personByEmail(ctx, tx, who.email)
	if err == nil && a.roleID == core.RoleOwner && who.believed {
		return errUnverified // whoever writes addresses into the directory of the company must not become an owner here
	}
	if !errors.Is(err, core.ErrNotFound) {
		return err
	}
	if !set.welcomes(who) {
		return errStranger
	}
	role := set.byGroup(who)
	if role == "" {
		role = set.first()
	}
	a.made = true
	a.person, err = s.makePerson(ctx, tx, who.email, who.name, who.locale, role)
	return err
}

// makePerson adds an account without a password. No password fits it until its person chooses one.
func (s *Service) makePerson(ctx context.Context, tx *sql.Tx, email, name, locale, role string) (p person, err error) {
	if email, err = validEmail(email); err != nil {
		return p, err
	}
	if name, err = validName(cut(name, 80)); err != nil {
		name, _, _ = strings.Cut(email, "@")
	}
	if locale, err = validLocale(locale); err != nil {
		locale = "en"
	}
	if role, err = safeRole(ctx, tx, role); err != nil {
		return p, err
	}
	ms := s.now().UnixMilli()
	p = person{id: core.NewID("usr"), email: email, name: name, locale: locale, roleID: role, createdAt: ms, changedAt: ms}
	if err := insertPerson(ctx, tx, p); err != nil {
		return p, err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM invites WHERE email = ?`, email); err != nil {
		return p, err
	}
	return personByID(ctx, tx, p.id)
}

// safeRole falls back to the role that changes nothing when the chosen one is gone.
func safeRole(ctx context.Context, tx *sql.Tx, id string) (string, error) {
	_, err := roleByID(ctx, tx, id)
	if errors.Is(err, core.ErrNotFound) || id == core.RoleOwner {
		return core.RoleViewer, nil
	}
	return id, err
}

// giveRole gives somebody the role of their group at the provider. Whoever leaves every group goes back to the role of a
// new account, but only when a group had given the one they have: a role chosen by hand stays.
func (s *Service) giveRole(ctx context.Context, tx *sql.Tx, a *arrival, set providerSettings, who identity) error {
	if len(set.Groups) == 0 || a.roleID == core.RoleOwner || who.manyGroups {
		return nil
	}
	var given string
	if err := tx.QueryRowContext(ctx, `SELECT role_id FROM user_identities WHERE issuer = ? AND subject = ?`, who.issuer, who.subject).Scan(&given); err != nil {
		return err
	}
	role, note := set.byGroup(who), ""
	switch {
	case role != "":
	case given != "" && given == a.roleID:
		role = set.first()
	default:
		return nil
	}
	role, err := safeRole(ctx, tx, role)
	if err != nil {
		return err
	}
	if set.byGroup(who) != "" {
		note = role
	}
	if _, err := tx.ExecContext(ctx, `UPDATE user_identities SET role_id = ? WHERE issuer = ? AND subject = ?`, note, who.issuer, who.subject); err != nil {
		return err
	}
	if role == a.roleID {
		return nil
	}
	if _, err := tx.ExecContext(ctx, `UPDATE users SET role_id = ? WHERE id = ?`, role, a.id); err != nil {
		return err
	}
	if err := dropInvitesBy(ctx, tx, a.id); err != nil {
		return err
	}
	a.oldRole = a.roleID
	a.person, err = personByID(ctx, tx, a.id)
	return err
}

// tellArrival writes down what the provider changed here.
func (s *Service) tellArrival(ctx context.Context, a arrival, p *core.Principal, set providerSettings, who identity) {
	switch {
	case a.made:
		s.store.Record(ctx, p, "user.create", "user", a.id, map[string]any{"name": a.name, "email": a.email, "role": a.roleID, "from": set.title()})
	case a.isNew:
		s.linked(ctx, p, set, who)
	}
	if a.oldRole != "" {
		s.store.Record(ctx, p, "user.update", "user", a.id, map[string]any{"name": a.name, "email": a.email, "oldRole": a.oldRole, "role": a.roleID, "from": set.title()})
	}
}

// Whoever has no password proves at the provider that it is really them.

func (s *Service) postSureStart(c *gin.Context) {
	p, err := personByID(c.Request.Context(), s.store.DB, httpx.User(c).UserID)
	if err == nil && p.passwordHash != "" {
		err = errHasPassword
	}
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	s.depart(c, forSure, p.id)
}

func (s *Service) postSure(c *gin.Context) {
	u := httpx.User(c)
	_, who, ok := s.arrive(c, forSure, u.UserID)
	if !ok {
		return
	}
	if !who.at.IsZero() && s.now().Sub(who.at) > confirmFor {
		httpx.Fail(c, errTrip)
		return
	}
	res, err := s.store.DB.ExecContext(c.Request.Context(), `UPDATE sessions SET confirmed_at = ?1 WHERE id_hash = ?2 AND user_id =
		(SELECT i.user_id FROM user_identities i JOIN users u ON u.id = i.user_id WHERE i.issuer = ?3 AND i.subject = ?4 AND u.password_hash = '')`,
		s.now().UnixMilli(), u.SessionID, who.issuer, who.subject)
	if err := affected(res, err, errNotSame); err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, nil)
}

// Visitors of apps. They need no account here, and get none.

var _ core.Company = (*Service)(nil)

// SendOff implements core.Company.
func (s *Service) SendOff(ctx context.Context, back, note string, groups bool) (to, state, kept string, err error) {
	to, kept, state, err = s.plan(ctx, forVisit, journey{Note: note, trip: trip{Redirect: back, groups: groups}})
	return to, state, kept, err
}

// Welcome implements core.Company.
func (s *Service) Welcome(ctx context.Context, kept string, q url.Values) (m core.Member, note string, err error) {
	_, who, j, err := s.settle(ctx, forVisit, "", kept, answer{Code: q.Get("code"), State: q.Get("state"), Iss: q.Get("iss"), Error: q.Get("error")})
	if err != nil {
		return m, "", err
	}
	if who.manyGroups {
		slog.Warn("the sign-in provider left out the groups of a visitor because there are too many; let it send only those that belong to this program")
	}
	m = core.Member{ID: who.subject, Domain: who.domain(), Groups: who.groups, World: openToWorld(who.issuer)}
	if who.verified {
		m.Email = who.email
	}
	return m, j.Note, nil
}

// Provider tells which provider there is, "" for none, and whether everybody in the world can have an account there.
func (s *Service) Provider(ctx context.Context) (name string, world bool, err error) {
	p, err := s.provider(ctx)
	if errors.Is(err, errNoProvider) {
		return "", false, nil
	}
	return p.title(), openToWorld(p.Issuer), err
}
