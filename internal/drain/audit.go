package drain

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"time"
)

// The activity list is not like the lines of an app: every entry has to arrive, also after hours without a connection.
// So it does not wait in memory. The database tells how far each place has come, and the next look goes on from there.

const (
	auditApp     = "gocker" // the name its lines have there, with this service
	auditService = "audit"
)

// entry is one line of the activity list as it is sent.
type entry struct {
	ID     int64           `json:"id"`
	Who    string          `json:"who"` // empty for what Gocker did by itself
	IP     string          `json:"ip,omitempty"`
	Action string          `json:"action"`
	Kind   string          `json:"targetKind,omitempty"`
	Target string          `json:"targetId,omitempty"`
	Detail json.RawMessage `json:"detail,omitempty"`
}

// report sends new entries until ctx ends.
func (s *Service) report(ctx context.Context) {
	look := time.NewTicker(s.tm.report)
	defer look.Stop()
	for {
		s.mu.Lock()
		var to []*queue
		for _, q := range s.queues {
			if q.t.Audit {
				to = append(to, q)
			}
		}
		s.mu.Unlock()
		for _, q := range to {
			if err := s.reportTo(ctx, q); err != nil && ctx.Err() == nil {
				slog.Warn("the activity list was not sent", "err", err)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-look.C:
		}
	}
}

// reportTo sends one place what it does not have yet. What was refused is tried again too: nobody should find out later
// that an entry is missing. Left out is only what is refused alone while the place takes an entry behind it.
func (s *Service) reportTo(ctx context.Context, q *queue) error {
	if time.Now().Before(q.next) {
		return nil
	}
	s.mu.Lock()
	t := q.t
	s.mu.Unlock()
	for size := maxBatch; ctx.Err() == nil; {
		lines, last, err := s.entries(ctx, t.ID, 0, size)
		if err != nil || len(lines) == 0 {
			return err
		}
		err = s.send(ctx, t, lines)
		if err != nil && ctx.Err() != nil {
			return nil
		}
		s.note(ctx, q, len(lines), err, false)
		if isRefused(err) {
			if len(lines) > 1 {
				size = len(lines) / 2
				continue
			}
			size = maxBatch
			last, err = s.stepOver(ctx, q, t, last, err)
		}
		if err != nil {
			if isRefused(err) {
				q.next = time.Now().Add(s.tm.refused)
			}
			return errors.New(t.Name + ": " + err.Error())
		}
		// Written down even when Gocker ends right now, or the same entries would go there again after the start.
		if _, err := s.o.Store.DB.ExecContext(context.WithoutCancel(ctx), `UPDATE log_targets SET audit_seen=? WHERE id=? AND address=?`, last, t.ID, t.Address); err != nil {
			return err
		}
	}
	return nil
}

const probe = 20 // entries behind a refused one that are tried before we take it that the place refuses everything

// stepOver looks for an entry behind a refused one that the place takes, and returns it. Without one nothing is left out.
func (s *Service) stepOver(ctx context.Context, q *queue, t target, entry int64, cause error) (last int64, err error) {
	last = entry
	for n := 1; n <= probe; n++ {
		var lines []line
		if lines, last, err = s.entries(ctx, t.ID, last, 1); err != nil {
			return 0, err
		}
		if len(lines) == 0 {
			break
		}
		if err = s.send(ctx, t, lines); err == nil {
			slog.Warn("a log service refuses entries of the activity list, they are left out", "target", t.Name, "first", entry, "entries", n)
			q.mu.Lock()
			q.state.Lost += int64(n)
			q.mu.Unlock()
			s.note(ctx, q, 1, nil, false)
			return last, nil
		}
		if !isRefused(err) {
			return 0, err
		}
	}
	return 0, cause
}

// entries returns what target does not have yet, behind the entry after.
func (s *Service) entries(ctx context.Context, target string, after int64, limit int) (lines []line, last int64, err error) {
	rows, err := s.o.Store.DB.QueryContext(ctx, `SELECT a.id, a.at, a.user_email, a.ip, a.action, a.target_kind, a.target_id, a.detail FROM audit_log a
		JOIN log_targets t ON t.id = ? AND t.enabled = 1 AND t.audit = 1 WHERE a.id > t.audit_seen AND a.id > ? ORDER BY a.id LIMIT ?`, target, after, limit)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	for rows.Next() {
		var e entry
		var at int64
		var detail string
		if err := rows.Scan(&e.ID, &at, &e.Who, &e.IP, &e.Action, &e.Kind, &e.Target, &detail); err != nil {
			return nil, 0, err
		}
		if json.Valid([]byte(detail)) && detail != "null" {
			e.Detail = json.RawMessage(detail)
		}
		text, err := json.Marshal(e)
		if err != nil {
			return nil, 0, err
		}
		lines, last = append(lines, line{at: time.UnixMilli(at), app: auditApp, service: auditService, text: string(text)}), e.ID
	}
	return lines, last, rows.Err()
}
