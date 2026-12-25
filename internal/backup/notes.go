package backup

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/boracomet/gocker/internal/core"
)

// What a job has to remember on disk about an app, because Gocker itself may end in the middle. All of them
// are settings; the app's ID follows.
const (
	settingPaused = "backup.paused." // paused: a job has stopped the app
	settingHalf   = "backup.half."   // half: its data is broken until a restore works
	settingDump   = "backup.dump."   // loading: its database is reading a backup
	settingRoom   = "backup.room."   // bytes on the disk that were not enough for a copy of its data

	settingNothing = "backup.nothing." // true: it had no storage when the schedule looked last
)

// paused is an app that a job has stopped.
type paused struct {
	Start   bool   `json:"start"`             // it shall run again afterwards
	At      int64  `json:"at"`                // a stop that a person asks for from here on counts
	Backup  string `json:"backup,omitempty"`  // the one that is being put back
	Writing bool   `json:"writing,omitempty"` // that has begun: the data may be half replaced
	Undo    string `json:"undo,omitempty"`    // holds the data from before; "" when nothing was stored
	Told    bool   `json:"told,omitempty"`    // we gave up and said so: from here on people may take care of it
}

// loading is an app whose running database reads a backup.
type loading struct {
	Backup string `json:"backup"`
	Safety int64  `json:"safety,omitempty"` // when the backup of the data from before was made; 0 when there was none
}

// half is an app whose data was replaced only in part.
type half struct {
	Safety string `json:"safety"` // the backup with the data from before; "" when nothing was stored
	Start  bool   `json:"start"`  // the app ran before all this
}

// keep writes a note that is on the disk when it returns.
func (s *Service) keep(ctx context.Context, key string, v any) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return s.durably(context.WithoutCancel(ctx), `INSERT INTO settings (key, value) VALUES (?, ?) ON CONFLICT (key) DO UPDATE SET value=excluded.value`, key, string(raw))
}

func (s *Service) drop(ctx context.Context, key string) error {
	_, err := s.st.DB.ExecContext(context.WithoutCancel(ctx), `DELETE FROM settings WHERE key=?`, key)
	return err
}

// pausedApps returns what jobs left behind, by app.
func (s *Service) pausedApps(ctx context.Context) (map[string]paused, error) {
	rows, err := s.st.DB.QueryContext(ctx, `SELECT key, value FROM settings WHERE key LIKE ? || '%'`, settingPaused)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]paused{}
	for rows.Next() {
		var key, raw string
		if err := rows.Scan(&key, &raw); err != nil {
			return nil, err
		}
		var p paused
		if err := json.Unmarshal([]byte(raw), &p); err != nil {
			return nil, err
		}
		out[strings.TrimPrefix(key, settingPaused)] = p
	}
	return out, rows.Err()
}

// forgetDeleted removes the notes about apps that no longer exist.
func (s *Service) forgetDeleted(ctx context.Context) error {
	for _, key := range []string{settingPaused, settingHalf, settingDump, settingRoom, settingNothing} {
		_, err := s.st.DB.ExecContext(ctx, `DELETE FROM settings WHERE key LIKE ?1 || '%' AND substr(key, length(?1)+1) NOT IN (SELECT id FROM apps)`, key)
		if err != nil {
			return err
		}
	}
	return nil
}

// halfOf reports whether the data of an app is only half replaced.
func (s *Service) halfOf(ctx context.Context, appID string) (h half, is bool, err error) {
	is, err = s.st.Setting(ctx, settingHalf+appID, &h)
	return h, is, err
}

// needed reports whether a backup is the only copy of an app's earlier data after a restore that did not work.
func (s *Service) needed(ctx context.Context, r record) (bool, error) {
	if _, err := s.st.App(ctx, r.AppID); errors.Is(err, core.ErrNotFound) {
		return false, nil // no app is left that would need it
	} else if err != nil {
		return false, err
	}
	h, _, err := s.halfOf(ctx, r.AppID)
	if err != nil {
		return false, err
	}
	var p paused
	_, err = s.st.Setting(ctx, settingPaused+r.AppID, &p)
	return h.Safety == r.ID || p.Undo == r.ID, err
}

// halfBack tells what to do about an app whose data is half replaced.
func (s *Service) halfBack(ctx context.Context, safety string) *core.Error {
	e, more := *errHalfBack, textRestoreAgain
	if safety != "" {
		r, err := s.record(ctx, safety)
		logIf("earlier data not looked up", err, "backup", safety)
		if err == nil {
			more = core.Tf(
				"The earlier data is in the backup of %s, which was made just before: restore that one.",
				"Önceki veriler hemen öncesinde, %s tarihinde alınan yedekte duruyor: onu geri yükleyin.",
				time.UnixMilli(r.CreatedAt).Format("2006-01-02 15:04"))
		}
	}
	e.Message = join(e.Message, more)
	return &e
}
