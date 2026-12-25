package auth

import (
	"context"
	"database/sql"
	"encoding/csv"
	"encoding/json"
	"log/slog"
	"maps"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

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

const auditPage = 500 // rows read at once for a file

// getAuditFile answers with the entries of a period as a table for a spreadsheet. It reads them in small parts, so that
// a slow download holds nothing up.
func (s *Service) getAuditFile(c *gin.Context) {
	from, err1 := strconv.ParseInt(c.Query("from"), 10, 64)
	to, err2 := strconv.ParseInt(c.Query("to"), 10, 64)
	if err1 != nil || err2 != nil || from >= to {
		httpx.Fail(c, core.Bad("to", "bad_period", core.T("Choose a first and a last day; the first one comes earlier.", "Bir ilk, bir de son gün seçin; ilk gün daha önce olmalı.")))
		return
	}
	read := func(before int64) ([][]string, int64, error) {
		rows, err := s.store.DB.QueryContext(c.Request.Context(), `SELECT id, at, user_email, ip, action, target_kind, target_id, detail FROM audit_log
			WHERE id < ? AND at >= ? AND at < ? ORDER BY id DESC LIMIT ?`, before, from, to, auditPage)
		lines, err := collect(rows, err, func(r *sql.Rows) ([]string, error) {
			var at int64
			l := make([]string, 7)
			err := r.Scan(&before, &at, &l[1], &l[2], &l[3], &l[4], &l[5], &l[6])
			l[0] = time.UnixMilli(at).UTC().Format(time.RFC3339)
			for i := range l {
				l[i] = noFormula(l[i])
			}
			return l, err
		})
		return lines, before, err
	}
	lines, before, err := read(math.MaxInt64)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	c.Header("Content-Type", "text/csv; charset=utf-8")
	c.Header("Content-Disposition", `attachment; filename="gocker-activity.csv"`)
	c.Status(http.StatusOK)
	_, _ = c.Writer.WriteString("\ufeff") // or a spreadsheet takes ş for something else
	w := csv.NewWriter(c.Writer)
	_ = w.Write([]string{"time", "person", "address", "action", "kind", "target", "detail"})
	for len(lines) > 0 {
		if err := w.WriteAll(lines); err != nil {
			return // they have left
		}
		if len(lines) < auditPage {
			return
		}
		if lines, before, err = read(before); err != nil {
			slog.Error("activity list not read to its end", "err", err)
			panic(http.ErrAbortHandler) // a file that looks complete would be a lie
		}
	}
	w.Flush()
}

// noFormula keeps a spreadsheet from running what a stranger wrote into the list, for example as a name.
func noFormula(s string) string {
	if s != "" && strings.ContainsRune("=+-@\t\r", rune(s[0])) {
		return "'" + s
	}
	return s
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
