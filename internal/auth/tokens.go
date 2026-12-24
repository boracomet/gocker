package auth

import (
	"context"
	"database/sql"

	"github.com/gin-gonic/gin"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/httpx"
	"github.com/boracomet/gocker/internal/store"
)

const (
	maxTokens    = 50 // per person
	maxTokenDays = 3650
)

type tokenItem struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	ReadOnly   bool   `json:"readOnly"`
	Full       bool   `json:"full"`
	CreatedAt  int64  `json:"createdAt"`
	LastUsedAt int64  `json:"lastUsedAt"`
	ExpiresAt  int64  `json:"expiresAt"`
}

func (s *Service) getTokens(c *gin.Context) {
	rows, err := s.store.DB.QueryContext(c.Request.Context(), `SELECT id, name, read_only, full_rights, created_at, last_used_at, expires_at FROM api_tokens WHERE user_id = ? ORDER BY created_at DESC`, httpx.User(c).UserID)
	items, err := collect(rows, err, func(r *sql.Rows) (t tokenItem, err error) {
		return t, r.Scan(&t.ID, &t.Name, &t.ReadOnly, &t.Full, &t.CreatedAt, &t.LastUsedAt, &t.ExpiresAt)
	})
	answerList(c, items, err)
}

func validTokenName(s string) (string, error) {
	return validLine("name", s, 60, core.T("Write a name of 1 to 60 characters, for example what the token is for.", "1 ile 60 karakter arasında bir ad yazın; örneğin anahtarın ne için olduğunu."))
}

// newToken makes a token without storing it. days 0 means that it never expires.
func (s *Service) newToken(name string, readOnly bool, days int) (t tokenItem, token string) {
	now := s.now()
	t = tokenItem{ID: core.NewID("tok"), Name: name, ReadOnly: readOnly, CreatedAt: now.UnixMilli()}
	if days > 0 {
		t.ExpiresAt = now.AddDate(0, 0, days).UnixMilli()
	}
	return t, tokenPrefix + core.NewSecret(secretBytes)
}

func insertToken(ctx context.Context, tx *sql.Tx, userID string, t tokenItem, token string) error {
	res, err := tx.ExecContext(ctx, `INSERT INTO api_tokens (id, user_id, name, token_hash, read_only, full_rights, created_at, expires_at)
		SELECT ?, ?, ?, ?, ?, ?, ?, ? WHERE (SELECT count(*) FROM api_tokens WHERE user_id = ?) < ?`,
		t.ID, userID, t.Name, hashToken(token), t.ReadOnly, t.Full, t.CreatedAt, t.ExpiresAt, userID, maxTokens)
	return affected(res, err, errTokenLimit)
}

func (s *Service) postToken(c *gin.Context) {
	var in struct {
		Name     string `json:"name"`
		ReadOnly *bool  `json:"readOnly"`
		Full     bool   `json:"full"`
		Days     int    `json:"days"`
	}
	if !httpx.Bind(c, &in) {
		return
	}
	name, err := validTokenName(in.Name)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	if in.Days < 0 || in.Days > maxTokenDays {
		httpx.Fail(c, core.Bad("days", "bad_value", core.T("Choose a number of days between 1 and 3650, or 0 for a token that never expires.", "1 ile 3650 arasında bir gün sayısı seçin; süresiz anahtar için 0 yazın.")))
		return
	}
	u, ctx := httpx.User(c), c.Request.Context()
	// Only an explicit "readOnly": false gives a token that can change things.
	t, token := s.newToken(name, !in.Full && (in.ReadOnly == nil || *in.ReadOnly), in.Days)
	t.Full = in.Full
	err = s.store.Tx(ctx, func(tx *sql.Tx) error {
		if _, err := s.caller(ctx, tx, u); err != nil {
			return err
		}
		return insertToken(ctx, tx, u.UserID, t, token)
	})
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	s.store.Record(ctx, u, "token.create", "token", t.ID, map[string]any{"name": t.Name, "readOnly": t.ReadOnly, "full": t.Full, "days": in.Days})
	s.tellAccount(ctx, u.UserID, core.T("New API token", "Yeni API anahtarı"),
		core.Tf("An API token named \"%s\" was created for your Gocker account. Programs that have it can act in your name.\n\nIf this was not you, delete it on your account page and change your password.",
			"Gocker hesabınız için \"%s\" adında bir API anahtarı oluşturuldu. Bu anahtara sahip programlar sizin adınıza işlem yapabilir.\n\nBunu siz yapmadıysanız anahtarı hesap sayfanızdan silin ve parolanızı değiştirin.", t.Name))
	httpx.OK(c, gin.H{"token": token, "item": t})
}

func (s *Service) deleteToken(c *gin.Context) {
	u, id := httpx.User(c), c.Param("id")
	var name string
	err := s.store.DB.QueryRowContext(c.Request.Context(), `DELETE FROM api_tokens WHERE id = ? AND user_id = ? RETURNING name`, id, u.UserID).Scan(&name)
	if err != nil {
		httpx.Fail(c, store.NotFound(err))
		return
	}
	s.store.Record(c.Request.Context(), u, "token.delete", "token", id, map[string]any{"name": name})
	httpx.OK(c, nil)
}
