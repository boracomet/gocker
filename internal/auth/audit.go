package auth

import (
	"context"
	"database/sql"
	"encoding/json"
	"maps"
	"math"
	"strconv"

	"github.com/gin-gonic/gin"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/httpx"
)

func (s *Service) getAudit(c *gin.Context) {
	type item struct {
		ID         string          `json:"id"`
		At         int64           `json:"at"`
		UserEmail  string          `json:"userEmail"`
		IP         string          `json:"ip"`
		Action     string          `json:"action"`
		TargetKind string          `json:"targetKind"`
		TargetID   string          `json:"targetId"`
		Detail     json.RawMessage `json:"detail"`
	}
	before, limit := int64(math.MaxInt64), 50
	var err1, err2 error
	if q := c.Query("before"); q != "" {
		before, err1 = strconv.ParseInt(q, 10, 64)
	}
	if q := c.Query("limit"); q != "" {
		limit, err2 = strconv.Atoi(q)
	}
	if err1 != nil || err2 != nil || limit < 1 || limit > 200 {
		httpx.Fail(c, core.Bad("limit", "bad_value", core.T("This page of the list does not exist. Reload the page and try again.", "Listenin bu sayfası yok. Sayfayı yenileyip tekrar deneyin.")))
		return
	}
	rows, err := s.store.DB.QueryContext(c.Request.Context(), `SELECT id, at, user_email, ip, action, target_kind, target_id, detail FROM audit_log WHERE id < ? ORDER BY id DESC LIMIT ?`, before, limit)
	items, err := collect(rows, err, func(r *sql.Rows) (i item, err error) {
		var id int64
		var detail string
		err = r.Scan(&id, &i.At, &i.UserEmail, &i.IP, &i.Action, &i.TargetKind, &i.TargetID, &detail)
		i.ID, i.Detail = strconv.FormatInt(id, 10), json.RawMessage(detail)
		return i, err
	})
	answerList(c, items, err)
}

// recordOwn writes down what happened to somebody's own account. The activity list shows "name" for every entry:
// after a deletion the ID says nothing any more.
func (s *Service) recordOwn(ctx context.Context, who *core.Principal, action string, more map[string]any) {
	detail := map[string]any{"name": who.Name}
	maps.Copy(detail, more)
	s.store.Record(ctx, who, action, "user", who.UserID, detail)
}

const maxAuditGrants = 50 // of one role in one entry

// auditGrants adds the access a role gives to an entry, so that the list tells who gave it.
func auditGrants(detail map[string]any, key string, grants []core.Grant) {
	detail[key], detail[key+"Total"] = grants[:min(len(grants), maxAuditGrants)], len(grants)
}
