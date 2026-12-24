package store

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/netip"
	"strings"

	"github.com/boracomet/gocker/internal/core"
)

func guardScope(appID string) string { return "app_guards:" + appID }

// Guards returns who may open the apps, or only that of one. An app that is missing is open to everybody.
func (s *Store) Guards(ctx context.Context, appID string) (map[string]core.Guard, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT app_id, lock_enc, sources, both_needed, blocked, open_pages, per_minute FROM app_guards WHERE ?1 = '' OR app_id = ?1`, appID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]core.Guard{}
	for rows.Next() {
		var g core.Guard
		var id, sealed, from, blocked, open string
		if err := rows.Scan(&id, &sealed, &from, &g.Both, &blocked, &open, &g.PerMinute); err != nil {
			return nil, err
		}
		if sealed != "" {
			g.Lock = &core.Lock{}
			text, err := s.Box.Open(guardScope(id), sealed)
			if err == nil {
				err = json.Unmarshal([]byte(text), g.Lock)
			}
			if err != nil { // the other apps must not depend on it, and this one stays closed: an empty lock fits no password
				slog.Error("password of a site not readable", "app", id, "err", err)
				g.Lock = &core.Lock{}
			}
		}
		if g.From, err = readNetworks(from); err != nil {
			return nil, err
		}
		if g.Blocked, err = readNetworks(blocked); err != nil {
			return nil, err
		}
		g.Open = strings.Fields(open)
		out[id] = g
	}
	return out, rows.Err()
}

// SetGuard decides who may open an app.
func (s *Store) SetGuard(ctx context.Context, appID string, g core.Guard) error {
	if g.Empty() {
		_, err := s.DB.ExecContext(ctx, `DELETE FROM app_guards WHERE app_id=?`, appID)
		return err
	}
	sealed := ""
	if g.Lock != nil {
		raw, err := json.Marshal(g.Lock)
		if err != nil {
			return err
		}
		sealed = s.Box.Seal(guardScope(appID), string(raw))
	}
	_, err := s.DB.ExecContext(ctx, `INSERT INTO app_guards (app_id, lock_enc, sources, both_needed, blocked, open_pages, per_minute) VALUES (?,?,?,?,?,?,?)
		ON CONFLICT (app_id) DO UPDATE SET lock_enc=excluded.lock_enc, sources=excluded.sources, both_needed=excluded.both_needed,
		blocked=excluded.blocked, open_pages=excluded.open_pages, per_minute=excluded.per_minute`,
		appID, sealed, writeNetworks(g.From), g.Both, writeNetworks(g.Blocked), strings.Join(g.Open, " "), g.PerMinute)
	return err
}

// readNetworks reports what it cannot read: leaving out one address could open a site or close it for everybody.
func readNetworks(text string) ([]netip.Prefix, error) {
	var out []netip.Prefix
	for _, f := range strings.Fields(text) {
		p, err := netip.ParsePrefix(f)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, nil
}

func writeNetworks(all []netip.Prefix) string {
	texts := make([]string, len(all))
	for i, p := range all {
		texts[i] = p.String()
	}
	return strings.Join(texts, " ")
}
