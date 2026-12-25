package notify

import (
	"context"
	"database/sql"
	"encoding/json"
	"log/slog"
	"strconv"
	"sync"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/httpx"
)

const kept = 500 // messages people can read again

func messageScope(id string) string { return "messages:" + id + ":event_enc" }

// file keeps a message for the list in the panel, and for the channels in ids until they got it. A full disk must
// not keep a message back, so a failure is only logged. It is sealed, because messages name apps and problems.
func (s *Service) file(ctx context.Context, m message, ids []string) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	raw, err := json.Marshal(m.Event)
	if err == nil {
		err = s.store.Tx(ctx, func(tx *sql.Tx) error {
			if _, err := tx.ExecContext(ctx, `INSERT INTO messages (id, at, event_enc, channels) VALUES (?,?,?,?)`,
				m.ID, m.At, s.store.Box.Seal(messageScope(m.ID), string(raw)), len(ids)); err != nil {
				return err
			}
			for _, id := range ids {
				// The channel may have been removed a moment ago.
				if _, err := tx.ExecContext(ctx, `INSERT INTO message_waits (message_id, channel_id) SELECT ?, id FROM channels WHERE id=?`, m.ID, id); err != nil {
					return err
				}
			}
			_, err := tx.ExecContext(ctx, `DELETE FROM messages WHERE id IN (SELECT id FROM messages ORDER BY at DESC, id DESC LIMIT 1000 OFFSET ?)`, kept)
			return err
		})
	}
	if err != nil {
		slog.Error("a message was not kept", "kind", m.Event.Kind, "err", err)
	}
}

// finish notes that a channel got a message, or never will.
func (s *Service) finish(ctx context.Context, channel string, m message, got bool) {
	query := `UPDATE message_waits SET lost=1 WHERE message_id=? AND channel_id=?`
	if got {
		query = `DELETE FROM message_waits WHERE message_id=? AND channel_id=?`
	}
	if _, err := s.store.DB.ExecContext(ctx, query, m.ID, channel); err != nil {
		slog.Error("the outcome of a message was not noted", "channel", channel, "err", err)
	}
}

// resume continues with what the last stop left behind.
func (s *Service) resume(ctx context.Context, workers *sync.WaitGroup) {
	oldest := s.now().Add(-newsLife).UnixMilli()
	if _, err := s.store.DB.ExecContext(ctx, `UPDATE message_waits SET lost=1 WHERE lost=0 AND message_id IN (SELECT id FROM messages WHERE at < ?)`, oldest); err != nil {
		slog.Error("old notifications could not be put aside", "err", err)
	}
	type waiting struct {
		channel string
		m       message
	}
	var list []waiting
	rows, err := s.store.DB.QueryContext(ctx, `SELECT w.channel_id, m.id, m.at, m.event_enc FROM message_waits w JOIN messages m ON m.id=w.message_id
		WHERE w.lost=0 ORDER BY m.at, m.id`)
	if err != nil {
		slog.Error("notifications from before the last stop could not be read", "err", err)
		return
	}
	defer rows.Close()
	for rows.Next() {
		var w waiting
		var sealed string
		err := rows.Scan(&w.channel, &w.m.ID, &w.m.At, &sealed)
		if err == nil {
			w.m.Event, err = s.open(w.m.ID, sealed)
		}
		if err != nil {
			slog.Error("a notification from before the last stop is lost", "err", err)
			continue
		}
		list = append(list, w)
	}
	if err := rows.Err(); err != nil {
		slog.Error("notifications from before the last stop could not be read", "err", err)
	}
	_ = rows.Close()
	for _, w := range list {
		s.enqueue(ctx, workers, w.channel, w.m)
	}
}

func (s *Service) open(id, sealed string) (e core.Event, err error) {
	raw, err := s.store.Box.Open(messageScope(id), sealed)
	if err == nil {
		err = json.Unmarshal([]byte(raw), &e)
	}
	return e, err
}

type messageView struct {
	ID       string   `json:"id"`
	Event    string   `json:"event"`
	Severity string   `json:"severity"`
	Title    string   `json:"title"`
	Message  string   `json:"message"`
	AppID    string   `json:"appId"`
	Link     string   `json:"link"` // a page of the panel
	At       int64    `json:"at"`
	Channels int      `json:"channels"` // how many wanted to hear it
	Waits    []string `json:"waits"`    // names of channels that did not get it yet
	Lost     []string `json:"lost"`     // and of those that never will
}

// messages lists what Gocker had to tell, the newest first, whether or not a channel wanted it.
func (s *Service) messages(c *gin.Context) {
	limit, err := strconv.Atoi(c.DefaultQuery("limit", "50"))
	if err != nil || limit < 1 || limit > kept {
		limit = 50
	}
	items, err := s.last(c.Request.Context(), httpx.User(c), limit)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, gin.H{"items": items})
}

func (s *Service) last(ctx context.Context, p *core.Principal, limit int) ([]messageView, error) {
	missing := map[string]*messageView{}
	list := []*messageView{}
	rows, err := s.store.DB.QueryContext(ctx, `SELECT id, at, event_enc, channels FROM messages ORDER BY at DESC, id DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	all := p.AppLevel(core.GrantAny, "") >= core.LevelView
	for len(list) < limit && rows.Next() {
		v := messageView{Waits: []string{}, Lost: []string{}}
		var sealed string
		if err := rows.Scan(&v.ID, &v.At, &sealed, &v.Channels); err != nil {
			return nil, err
		}
		e, err := s.open(v.ID, sealed)
		if err != nil {
			return nil, err
		}
		if !all && namesApps(e.Kind) {
			continue
		}
		v.Event, v.Severity, v.AppID, v.Link = e.Kind, e.Severity, e.AppID, e.Link
		v.Title, v.Message = e.Title.In(p.Locale), e.Body.In(p.Locale)
		list = append(list, &v)
		missing[v.ID] = &v
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	_ = rows.Close()
	waits, err := s.store.DB.QueryContext(ctx, `SELECT w.message_id, c.name, w.lost FROM message_waits w JOIN channels c ON c.id=w.channel_id ORDER BY c.name, c.id`)
	if err != nil {
		return nil, err
	}
	defer waits.Close()
	for waits.Next() {
		var id, name string
		var lost bool
		if err := waits.Scan(&id, &name, &lost); err != nil {
			return nil, err
		}
		if v := missing[id]; v != nil && lost {
			v.Lost = append(v.Lost, name)
		} else if v != nil {
			v.Waits = append(v.Waits, name)
		}
	}
	items := make([]messageView, len(list))
	for i, v := range list {
		items[i] = *v
	}
	return items, waits.Err()
}
