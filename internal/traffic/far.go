package traffic

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"net/url"
	"slices"
	"time"

	"github.com/boracomet/gocker/internal/core"
)

// Servers that receive their visitors themselves count them there and send sums. What is written down for a server and
// how far it got go into the database together: whatever happens in between, a sum counts once.

const (
	pause = time.Minute     // so much may lie between two sums without anything being lost
	late  = 3 * time.Minute // after so long without a word nobody knows what happens on a server
)

// far is what is known about the visits of one server.
type far struct {
	loaded bool
	saved  int64 // the end of the last sum in the database, by the clock of the server
	taken  int64 // and of the last one that came
	until  int64 // the same moment by our own clock, in milliseconds
	wait   *waiting
}

// waiting is what a server sent and is not in the database yet.
type waiting struct {
	first bool // nothing ever came from there before
	from  int64
	taken int64
	apps  map[string]bool
	sums  map[string]map[int64]*sum
	gaps  map[string][]gap
}

// gap is a time nobody counted in, in milliseconds.
type gap struct{ since, until int64 }

var _ core.Counter = (*Service)(nil)

// Bounds implements core.Counter.
func (s *Service) Bounds() []int64 { return bounds[:] }

// known reads once how far a server got.
func (s *Service) known(ctx context.Context, server string) (*far, error) {
	s.mu.Lock()
	f := s.servers[server]
	if f == nil {
		f = &far{}
		s.servers[server] = f
	}
	loaded := f.loaded
	s.mu.Unlock()
	if loaded {
		return f, nil
	}
	var at int64
	if err := s.st.DB.QueryRowContext(ctx, `SELECT at FROM traffic_taken WHERE server_id=?`, server).Scan(&at); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !f.loaded {
		f.loaded, f.saved, f.taken, f.until = true, at, at, at*1000
	}
	return f, nil
}

// Taken implements core.Counter. What is not in the database yet is asked for again after a restart, and Count knows it.
func (s *Service) Taken(ctx context.Context, server string) int64 {
	f, err := s.known(ctx, server)
	if err != nil {
		slog.Warn("the visits of a server cannot be kept", "err", err)
		return 0
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return f.saved
}

// Count implements core.Counter.
func (s *Service) Count(t core.Tally) {
	f, err := s.known(context.Background(), t.Server)
	if err != nil { // the server keeps it until we can say that we have it
		slog.Warn("the visits of a server cannot be kept", "err", err)
		return
	}
	now := s.now()
	ahead := max(0, t.To-now.Unix()) // its clock is fast
	s.mu.Lock()
	defer s.mu.Unlock()
	if t.To <= f.taken {
		return
	}
	w := f.wait
	if w == nil {
		w = &waiting{first: f.taken == 0, from: (t.From - ahead) * 1000, apps: map[string]bool{}, sums: map[string]map[int64]*sum{}, gaps: map[string][]gap{}}
		f.wait = w
	}
	for _, id := range t.Apps {
		w.apps[id] = true
		if f.taken > 0 && t.From-f.taken > int64(pause/time.Second) {
			w.gaps[id] = append(w.gaps[id], gap{(f.taken - ahead) * 1000, (t.From - ahead) * 1000})
		}
	}
	f.taken, w.taken, f.until = t.To, t.To, (t.To-ahead)*1000
	for _, r := range t.Rows {
		s.merge(w, r, min(r.At, now.Unix()), now.Unix())
	}
}

// merge adds a row to everything Seen counts. s.mu is held.
func (s *Service) merge(w *waiting, r core.TallyRow, at, now int64) {
	v := sum{Requests: r.Requests, Refused: r.Refused, Failed: r.Failed, Bytes: r.Bytes}
	copy(v.Times[:], r.Times)
	l := s.of(r.App, now/3600)
	l.all.merge(v)
	l.took += time.Duration(r.Took) * time.Millisecond
	slot := time.Unix(at, 0).Truncate(width).UnixMilli()
	if w.sums[r.App] == nil {
		w.sums[r.App] = map[int64]*sum{}
	}
	putBack(w.sums[r.App], map[int64]*sum{slot: &v})
	minute := at / 60
	if m := &l.minutes[minute%int64(len(l.minutes))]; m.at <= minute { // an old one that comes late finds its place taken
		if m.at != minute {
			m.at, m.sum = minute, sum{}
		}
		m.merge(v)
	}
	if r.Path == "" {
		return
	}
	hour := at / 3600
	if hour > l.hour {
		if l.before = l.paths; hour > l.hour+1 {
			l.before = nil
		}
		l.paths, l.hour = map[string]*sum{}, hour
	}
	pages := l.paths
	if hour < l.hour {
		if hour < l.hour-1 {
			return
		}
		if l.before == nil {
			l.before = map[string]*sum{}
		}
		pages = l.before
	}
	path := r.Path
	if p, err := url.PathUnescape(path); err == nil {
		path = p
	}
	if path = plain(path); pages[path] != nil || len(pages) < maxPaths {
		addPage(pages, path, v)
	}
}

func addPage(pages map[string]*sum, path string, v sum) {
	if pages[path] == nil {
		pages[path] = &sum{}
	}
	pages[path].merge(v)
}

// saveFar writes down what servers sent.
func (s *Service) saveFar(ctx context.Context) {
	s.saving.Lock()
	defer s.saving.Unlock()
	s.mu.Lock()
	all := map[string]*waiting{}
	for id, f := range s.servers {
		if f.wait != nil {
			all[id], f.wait = f.wait, nil
		}
	}
	s.mu.Unlock()
	for id, w := range all {
		err := s.st.Tx(ctx, func(tx *sql.Tx) error { return keepFar(ctx, tx, id, w) })
		s.mu.Lock()
		f := s.servers[id]
		if err == nil {
			f.saved = w.taken
		} else if f.wait == nil {
			f.wait = w
		} else {
			w.join(f.wait)
			f.wait = w
		}
		s.mu.Unlock()
		if err != nil && ctx.Err() == nil {
			slog.Warn("visits of a server not saved, trying again in a minute", "err", err)
		}
	}
}

// join adds what came later.
func (w *waiting) join(o *waiting) {
	w.taken = o.taken
	for id := range o.apps {
		w.apps[id] = true
	}
	for id, slots := range o.sums {
		if w.sums[id] == nil {
			w.sums[id] = map[int64]*sum{}
		}
		putBack(w.sums[id], slots)
	}
	for id, gaps := range o.gaps {
		w.gaps[id] = append(w.gaps[id], gaps...)
	}
}

func keepFar(ctx context.Context, tx *sql.Tx, server string, w *waiting) error {
	var there int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM servers WHERE id=?`, server).Scan(&there); err != nil || there == 0 {
		return err // it was removed meanwhile, and what it sent goes with it
	}
	for id := range w.apps {
		var created int64
		err := tx.QueryRowContext(ctx, `SELECT created_at FROM apps WHERE id=?`, id).Scan(&created)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return err
		}
		gaps := w.gaps[id]
		if w.first {
			gaps = append([]gap{{0, w.from}}, gaps...)
		}
		for _, g := range gaps {
			// Until its visitors went there this machine counted them, and that is no gap.
			var last int64
			if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(at), 0) FROM traffic WHERE app_id=? AND at>? AND at<?`, id, g.since, g.until).Scan(&last); err != nil {
				return err
			}
			if last > 0 {
				last += width.Milliseconds()
			}
			if g.since = max(g.since, created, last); g.until-g.since < pause.Milliseconds() {
				continue
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO traffic_gaps (app_id, since, until) VALUES (?,?,?) ON CONFLICT (app_id, since) DO UPDATE SET until=excluded.until`, id, g.since, g.until); err != nil {
				return err
			}
		}
		for at, v := range w.sums[id] {
			if err := save(ctx, tx, "traffic", "app_id", id, at, *v); err != nil {
				return err
			}
		}
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO traffic_taken (server_id, at) VALUES (?,?) ON CONFLICT (server_id) DO UPDATE SET at=excluded.at`, server, w.taken)
	return err
}

// asOf is up to which moment the visits of a server are known, 0 when none ever came.
func (s *Service) asOf(ctx context.Context, server string) (int64, error) {
	f, err := s.known(ctx, server)
	if err != nil {
		return 0, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return f.until, nil
}

func (s *Service) gaps(ctx context.Context, appID string, from int64) ([]gap, error) {
	rows, err := s.st.DB.QueryContext(ctx, `SELECT since, until FROM traffic_gaps WHERE app_id=? AND until>?`, appID, from)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []gap
	for rows.Next() {
		var g gap
		if err := rows.Scan(&g.since, &g.until); err != nil {
			return nil, err
		}
		out = append(out, g)
	}
	return out, rows.Err()
}

// covered is how many milliseconds between two moments lie in gaps, which may overlap.
func covered(gaps []gap, from, to int64) (n int64) {
	gaps = slices.Clone(gaps)
	slices.SortFunc(gaps, func(a, b gap) int { return int(min(1, max(-1, a.since-b.since))) })
	for _, g := range gaps {
		if a, b := max(g.since, from), min(g.until, to); b > a {
			n += b - a
			from = b
		}
	}
	return n
}
