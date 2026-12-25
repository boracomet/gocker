package auth

import (
	"cmp"
	"context"
	"crypto/subtle"
	"database/sql"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/httpx"
)

// With SCIM (RFC 7644) the directory of the company opens and closes accounts here by itself, at the moment somebody
// joins or leaves. This is the part of it that does just that. Groups are read at the sign-in instead, see giveRole.
// An owner can be looked at but never changed, and nothing is ever deleted: a closed account keeps its history.

const (
	scimKey   = "auth.scim"
	scimUser  = "urn:ietf:params:scim:schemas:core:2.0:User"
	scimList  = "urn:ietf:params:scim:api:messages:2.0:ListResponse"
	scimError = "urn:ietf:params:scim:api:messages:2.0:Error"
	maxSCIM   = 200 // people in one answer
)

type scimSettings struct {
	Hash string `json:"hash"` // of the key the directory shows
}

func (s *Service) scim(ctx context.Context) (set scimSettings, err error) {
	_, err = s.store.Setting(ctx, scimKey, &set)
	return set, err
}

// postSCIM makes the key for the directory. It is shown once, and an older one stops working.
func (s *Service) postSCIM(c *gin.Context) { s.setSCIM(c, core.NewSecret(secretBytes)) }

func (s *Service) deleteSCIM(c *gin.Context) { s.setSCIM(c, "") }

func (s *Service) setSCIM(c *gin.Context, key string) {
	u, ctx := httpx.User(c), context.WithoutCancel(c.Request.Context())
	if !u.IsOwner() {
		httpx.Fail(c, errProviderOwn)
		return
	}
	s.settingsMu.Lock()
	defer s.settingsMu.Unlock()
	p, err := s.provider(ctx)
	if err == nil {
		_, err = s.caller(ctx, s.store.DB, u, core.CapSettings)
	}
	set := scimSettings{}
	if key != "" {
		set.Hash = hashToken(key)
	}
	if err == nil {
		err = s.store.SetSetting(ctx, scimKey, set)
	}
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	s.store.Record(ctx, u, "settings.directory", "settings", "provider", map[string]any{"name": p.title(), "on": key != ""})
	httpx.OK(c, gin.H{"key": key})
}

// requireSCIM lets only the directory through, which shows its key with every request.
func (s *Service) requireSCIM(c *gin.Context) {
	set, err := s.scim(c.Request.Context())
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	scheme, key, _ := strings.Cut(c.GetHeader("Authorization"), " ")
	if set.Hash != "" && strings.EqualFold(scheme, "bearer") && subtle.ConstantTimeCompare([]byte(hashToken(key)), []byte(set.Hash)) == 1 {
		return
	}
	if _, ok := s.allow(c, guardSCIM, ""); ok {
		scimFail(c, http.StatusUnauthorized, "", "This key is not known here.")
	}
}

func (s *Service) scimRoutes(g *gin.RouterGroup) {
	g.GET("/ServiceProviderConfig", func(c *gin.Context) {
		no := gin.H{"supported": false}
		scimAnswer(c, http.StatusOK, gin.H{"schemas": []string{"urn:ietf:params:scim:schemas:core:2.0:ServiceProviderConfig"}, "patch": gin.H{"supported": true},
			"bulk": gin.H{"supported": false, "maxOperations": 0, "maxPayloadSize": 0}, "filter": gin.H{"supported": true, "maxResults": maxSCIM}, "changePassword": no, "sort": no, "etag": no,
			"authenticationSchemes": []gin.H{{"type": "oauthbearertoken", "name": "Bearer", "description": "The key made in the panel"}}})
	})
	// Some directories ask for groups before they do anything.
	g.GET("/Groups", func(c *gin.Context) {
		scimAnswer(c, http.StatusOK, gin.H{"schemas": []string{scimList}, "totalResults": 0, "startIndex": 1, "itemsPerPage": 0, "Resources": []gin.H{}})
	})
	g.GET("/Users", s.scimFind)
	g.POST("/Users", s.scimAdd)
	g.GET("/Users/:id", s.scimGet)
	g.PUT("/Users/:id", s.scimPut)
	g.PATCH("/Users/:id", s.scimPatch)
	g.DELETE("/Users/:id", func(c *gin.Context) { s.scimSwitch(c, false, true) })
}

// The words of these answers are for the log of the directory, not for people here, so they are English only.

func scimFail(c *gin.Context, status int, kind, detail string) {
	body := gin.H{"schemas": []string{scimError}, "status": strconv.Itoa(status), "detail": detail}
	if kind != "" {
		body["scimType"] = kind
	}
	scimAnswer(c, status, body)
	c.Abort()
}

func scimAnswer(c *gin.Context, status int, body any) {
	raw, err := json.Marshal(body)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	c.Data(status, "application/scim+json", raw)
}

func scimBroken(c *gin.Context, err error) {
	var e *core.Error
	switch {
	case errors.Is(err, core.ErrNotFound):
		scimFail(c, http.StatusNotFound, "", "There is no such account.")
	case errors.As(err, &e):
		scimFail(c, e.Status, "", e.Message.In("en"))
	default:
		slog.Error("the directory could not change an account", "err", err)
		scimFail(c, http.StatusInternalServerError, "", "Something went wrong. The log of Gocker tells more.")
	}
}

func scimView(p person) gin.H {
	return gin.H{"schemas": []string{scimUser}, "id": p.id, "userName": p.email, "displayName": p.name, "name": gin.H{"formatted": p.name}, "active": !p.disabled,
		"emails": []gin.H{{"value": p.email, "primary": true}}, "meta": gin.H{"resourceType": "User"}}
}

// scimFind answers `userName eq "ada@example.com"`, which is how a directory finds out whom we know, or lists everybody.
func (s *Service) scimFind(c *gin.Context) {
	ctx, email := c.Request.Context(), ""
	if f := strings.TrimSpace(c.Query("filter")); f != "" {
		field, rest, _ := strings.Cut(f, " ")
		op, value, _ := strings.Cut(strings.TrimSpace(rest), " ")
		if !strings.EqualFold(op, "eq") || json.Unmarshal([]byte(strings.TrimSpace(value)), &email) != nil || email == "" {
			scimFail(c, http.StatusBadRequest, "invalidFilter", `Only filters such as userName eq "ada@example.com" are known here.`)
			return
		}
		switch strings.ToLower(field) {
		case "username", "emails", "emails.value":
			email = normalEmail(email)
		case "externalid": // not kept here, so the directory goes on with the name
			email = "-"
		default:
			scimFail(c, http.StatusBadRequest, "invalidFilter", "Only userName and emails can be asked for here.")
			return
		}
	}
	start, count := max(number(c.Query("startIndex"), 1), 1), min(max(number(c.Query("count"), 100), 0), maxSCIM)
	var total int
	err := s.store.DB.QueryRowContext(ctx, `SELECT count(*) FROM users WHERE ?1 = '' OR email = ?1`, email).Scan(&total)
	var ids []string
	if err == nil {
		rows, rerr := s.store.DB.QueryContext(ctx, `SELECT id FROM users WHERE ?1 = '' OR email = ?1 ORDER BY created_at, id LIMIT ?2 OFFSET ?3`, email, count, start-1)
		ids, err = collect(rows, rerr, func(r *sql.Rows) (id string, err error) { return id, r.Scan(&id) })
	}
	found := []gin.H{}
	for _, id := range ids {
		p, perr := personByID(ctx, s.store.DB, id)
		if errors.Is(perr, core.ErrNotFound) {
			continue
		}
		if perr != nil {
			err = perr
			break
		}
		found = append(found, scimView(p))
	}
	if err != nil {
		scimBroken(c, err)
		return
	}
	scimAnswer(c, http.StatusOK, gin.H{"schemas": []string{scimList}, "totalResults": total, "startIndex": start, "itemsPerPage": len(found), "Resources": found})
}

func number(s string, or int) int {
	if n, err := strconv.Atoi(s); err == nil {
		return n
	}
	return or
}

func (s *Service) scimGet(c *gin.Context) {
	p, err := personByID(c.Request.Context(), s.store.DB, c.Param("id"))
	if err != nil {
		scimBroken(c, err)
		return
	}
	scimAnswer(c, http.StatusOK, scimView(p))
}

type scimPerson struct {
	UserName string `json:"userName"`
	Display  string `json:"displayName"`
	Name     struct {
		Formatted string `json:"formatted"`
		Given     string `json:"givenName"`
		Family    string `json:"familyName"`
	} `json:"name"`
	Locale string `json:"locale"`
	Active *truth `json:"active"`
	Emails []struct {
		Value   string `json:"value"`
		Primary truth  `json:"primary"`
	} `json:"emails"`
}

// email is the address the person will sign in with. Some directories call people by something else than that.
func (in scimPerson) email() string {
	if e, err := validEmail(in.UserName); err == nil {
		return e
	}
	for _, e := range in.Emails {
		if bool(e.Primary) || len(in.Emails) == 1 {
			return normalEmail(e.Value)
		}
	}
	return ""
}

func (in scimPerson) name() string {
	for _, n := range []string{in.Display, in.Name.Formatted, strings.TrimSpace(in.Name.Given + " " + in.Name.Family)} {
		if n != "" {
			return n
		}
	}
	return ""
}

// scimRead reads a body. A directory sends far more than we keep, so unknown fields are fine here.
func scimRead(c *gin.Context, into any) bool {
	if err := json.NewDecoder(http.MaxBytesReader(c.Writer, c.Request.Body, httpx.MaxBody)).Decode(into); err != nil {
		scimFail(c, http.StatusBadRequest, "invalidSyntax", "This is not the JSON we expected.")
		return false
	}
	return true
}

// scimAdd opens an account. One that the directory closed before is opened again.
func (s *Service) scimAdd(c *gin.Context) {
	var in scimPerson
	if !scimRead(c, &in) {
		return
	}
	email, err := validEmail(in.email())
	if err != nil {
		scimFail(c, http.StatusBadRequest, "invalidValue", "userName or the primary e-mail has to be the e-mail address of the person.")
		return
	}
	ctx := context.WithoutCancel(c.Request.Context())
	set, err := s.provider(ctx)
	if err != nil {
		scimBroken(c, err)
		return
	}
	var p person
	closed, taken, action := in.Active != nil && !bool(*in.Active), false, "user.create"
	err = s.store.Tx(ctx, func(tx *sql.Tx) error {
		p, err = personByEmail(ctx, tx, email)
		if err == nil && closed {
			taken = true
			return nil
		}
		if err == nil {
			res, err := tx.ExecContext(ctx, `UPDATE users SET disabled = 0, closed = 0 WHERE id = ? AND disabled = 1 AND closed = 1 AND role_id <> ?`, p.id, core.RoleOwner)
			if err != nil {
				return err
			}
			n, err := res.RowsAffected()
			taken, action = n == 0, "user.update"
			return err
		}
		if !errors.Is(err, core.ErrNotFound) {
			return err
		}
		role, err := s.promised(ctx, tx, email)
		if err != nil {
			return err
		}
		if p, err = s.makePerson(ctx, tx, email, in.name(), in.Locale, cmp.Or(role, set.first())); err != nil || !closed {
			return err
		}
		p.disabled = true
		_, err = tx.ExecContext(ctx, `UPDATE users SET disabled = 1, closed = 1 WHERE id = ?`, p.id)
		return err
	})
	if err != nil {
		scimBroken(c, err)
		return
	}
	if taken {
		scimFail(c, http.StatusConflict, "uniqueness", "Somebody with this e-mail address already has an account.")
		return
	}
	p.disabled = closed
	s.store.Record(ctx, nil, action, "user", p.id, map[string]any{"name": p.name, "email": p.email, "role": p.roleID, "from": set.title()})
	scimAnswer(c, http.StatusCreated, scimView(p))
}

func (s *Service) scimPut(c *gin.Context) {
	var in scimPerson
	if scimRead(c, &in) {
		s.scimChange(c, in.Active)
	}
}

// scimChange opens or closes an account when a change says so. All others, such as a new phone number, are not kept here.
func (s *Service) scimChange(c *gin.Context, active *truth) {
	if active == nil {
		s.scimGet(c)
		return
	}
	s.scimSwitch(c, bool(*active), false)
}

// scimPatch reads the one change that counts here: whether the account is open. Entra ID writes it as
// {"path": "active", "value": "False"}, Okta as {"value": {"active": false}}.
func (s *Service) scimPatch(c *gin.Context) {
	var in struct {
		Operations []struct {
			Op    string          `json:"op"`
			Path  string          `json:"path"`
			Value json.RawMessage `json:"value"`
		} `json:"Operations"`
	}
	if !scimRead(c, &in) {
		return
	}
	var active *truth
	for _, o := range in.Operations {
		if !strings.EqualFold(o.Op, "replace") && !strings.EqualFold(o.Op, "add") {
			continue
		}
		if strings.EqualFold(o.Path, "active") {
			active = new(truth)
			if json.Unmarshal(o.Value, active) != nil {
				scimFail(c, http.StatusBadRequest, "invalidValue", "active has to be true or false.")
				return
			}
		} else if v := (struct {
			Active *truth `json:"active"`
		}{}); o.Path == "" && json.Unmarshal(o.Value, &v) == nil && v.Active != nil {
			active = v.Active
		}
	}
	s.scimChange(c, active)
}

// scimSwitch opens or closes an account. Closing ends every session at once, and keys stop with it.
func (s *Service) scimSwitch(c *gin.Context, open, silent bool) {
	ctx, changed := context.WithoutCancel(c.Request.Context()), false
	var p person
	err := s.store.Tx(ctx, func(tx *sql.Tx) (err error) {
		changed = false
		if p, err = personByID(ctx, tx, c.Param("id")); err != nil || p.disabled != open {
			return err
		}
		if p.roleID == core.RoleOwner {
			return errOnlyOwner
		}
		var res sql.Result
		if open { // what somebody here closed by hand stays closed
			res, err = tx.ExecContext(ctx, `UPDATE users SET disabled = 0, closed = 0 WHERE id = ? AND closed = 1`, p.id)
		} else {
			if err := endSessions(ctx, tx, p.id, ""); err != nil {
				return err
			}
			if err := dropInvitesBy(ctx, tx, p.id); err != nil {
				return err
			}
			res, err = tx.ExecContext(ctx, `UPDATE users SET disabled = 1, closed = 1 WHERE id = ?`, p.id)
		}
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if changed = n > 0; changed {
			p.disabled = !open
		}
		return err
	})
	if err != nil {
		scimBroken(c, err)
		return
	}
	if changed {
		s.store.Record(ctx, nil, "user.update", "user", p.id, map[string]any{"name": p.name, "email": p.email, "disabled": !open, "from": "directory"})
	}
	if silent {
		c.Status(http.StatusNoContent)
		return
	}
	scimAnswer(c, http.StatusOK, scimView(p))
}
