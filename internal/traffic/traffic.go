// Package traffic counts what visitors ask of the apps: how much, how fast and how often it goes wrong.
// It keeps numbers only, never who asked.
package traffic

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/httpx"
	"github.com/boracomet/gocker/internal/lazyre"
	"github.com/boracomet/gocker/internal/prom"
	"github.com/boracomet/gocker/internal/proxy"
	"github.com/boracomet/gocker/internal/store"
)

const (
	width     = 5 * time.Minute
	keep      = 30 * 24 * time.Hour
	maxPaths  = 300 // per app and hour; scanners invent endless ones
	showPaths = 10
)

// bounds are the upper ends, in milliseconds, of the classes answer times are counted in. One more takes the rest.
var bounds = [...]int64{5, 10, 20, 35, 50, 75, 100, 150, 200, 300, 400, 500, 750, 1000, 1500, 2000, 3000, 5000, 7500, 10000, 30000}

type times [len(bounds) + 1]int64

func (t *times) add(d time.Duration) {
	i, _ := slices.BinarySearch(bounds[:], d.Milliseconds())
	t[i]++
}

func (t *times) merge(o times) {
	for i, n := range o {
		t[i] += n
	}
}

// at estimates how many milliseconds the given part of all answers took at most.
func (t *times) at(part float64) int64 {
	var all int64
	for _, n := range t {
		all += n
	}
	if all == 0 {
		return 0
	}
	want, seen := part*float64(all), 0.0
	for i, n := range t {
		if n == 0 || seen+float64(n) < want {
			seen += float64(n)
			continue
		}
		if i == len(bounds) {
			return bounds[i-1]
		}
		low := int64(0)
		if i > 0 {
			low = bounds[i-1]
		}
		return low + int64(float64(bounds[i]-low)*(want-seen)/float64(n))
	}
	return bounds[len(bounds)-1]
}

func (t times) String() string {
	parts := make([]string, len(t))
	for i, n := range t {
		parts[i] = strconv.FormatInt(n, 10)
	}
	return strings.Join(parts, ",")
}

func parseTimes(s string) (t times) {
	for i, p := range strings.Split(s, ",") {
		if i < len(t) {
			t[i], _ = strconv.ParseInt(p, 10, 64)
		}
	}
	return t
}

// sum is what happened within some time. Refused are answers of 400 to 499, failed those from 500 on.
type sum struct {
	Requests, Refused, Failed, Bytes int64
	Times                            times
}

func (s *sum) add(v proxy.Visit) {
	s.Requests++
	switch {
	case v.Status >= 500:
		s.Failed++
	case v.Status >= 400:
		s.Refused++
	}
	s.Bytes += v.Bytes
	if v.Took > 0 {
		s.Times.add(v.Took)
	}
}

func (s *sum) merge(o sum) {
	s.Requests += o.Requests
	s.Refused += o.Refused
	s.Failed += o.Failed
	s.Bytes += o.Bytes
	s.Times.merge(o.Times)
}

// live is what is not in the database yet, and what never goes there.
type live struct {
	all      sum                       // since Gocker started
	took     time.Duration             // of all of them together
	waiting  map[int64]*sum            // by the start of their five minutes
	versions map[string]map[int64]*sum // the same by deployment, only while two of them run side by side
	minutes  [6]struct {
		at int64
		sum
	}
	paths, before map[string]*sum // of this hour and the one before
	hour          int64
}

// Service implements httpx.Module.
type Service struct {
	st  *store.Store
	now func() time.Time

	// Aside names the server to which visitors of an app go without passing this machine, "" when there is none.
	Aside func(ctx context.Context, app core.App) (server string, all bool)

	mu      sync.Mutex
	apps    map[string]*live
	servers map[string]*far
	saving  sync.Mutex // one after the other, so that the mark of a server never goes ahead of its sums
}

func New(st *store.Store) *Service {
	return &Service{st: st, now: time.Now, apps: map[string]*live{}, servers: map[string]*far{}}
}

// Seen counts one visit. The proxy calls it after every request, so it only touches memory.
func (s *Service) Seen(v proxy.Visit) {
	now := s.now()
	minute, hour, slot := now.Unix()/60, now.Unix()/3600, now.Truncate(width).UnixMilli()
	path := plain(v.Path)
	s.mu.Lock()
	defer s.mu.Unlock()
	l := s.of(v.AppID, hour)
	l.all.add(v)
	l.took += max(0, v.Took)
	count(l.waiting, slot, v)
	if v.Version != "" {
		if l.versions[v.Version] == nil {
			l.versions[v.Version] = map[int64]*sum{}
		}
		count(l.versions[v.Version], slot, v)
	}
	m := &l.minutes[minute%int64(len(l.minutes))]
	if m.at != minute {
		m.at, m.sum = minute, sum{}
	}
	m.add(v)
	if l.hour != hour {
		l.before, l.paths, l.hour = l.paths, map[string]*sum{}, hour
	}
	p := l.paths[path]
	if p == nil && len(l.paths) < maxPaths {
		p = &sum{}
		l.paths[path] = p
	}
	if p != nil {
		p.add(v)
	}
}

// of finds what is known about an app. s.mu is held.
func (s *Service) of(appID string, hour int64) *live {
	l := s.apps[appID]
	if l == nil {
		l = &live{waiting: map[int64]*sum{}, versions: map[string]map[int64]*sum{}, paths: map[string]*sum{}, hour: hour}
		s.apps[appID] = l
	}
	return l
}

func count(slots map[int64]*sum, at int64, v proxy.Visit) {
	if slots[at] == nil {
		slots[at] = &sum{}
	}
	slots[at].add(v)
}

var changing = lazyre.New(`^(\d+|[0-9a-fA-F-]{16,}|.{41,})$`)

// plain leaves out what differs from visit to visit, so that /posts/17 and /posts/18 are counted together.
func plain(path string) string {
	parts := strings.Split(path, "/")
	if len(parts) > 6 {
		parts = append(parts[:6], "…")
	}
	for i, p := range parts {
		if changing.MatchString(p) {
			parts[i] = "*"
		}
	}
	return strings.ToValidUTF8(strings.Join(parts, "/"), "?")
}

// Recent tells how an app did in the last five minutes: the share of failed answers in percent and the time in
// milliseconds within which 95 of 100 were given. ok is false when too few visitors came to say anything.
func (s *Service) Recent(appID string) (failed, slow float64, ok bool) {
	minute := s.now().Unix() / 60
	s.mu.Lock()
	defer s.mu.Unlock()
	l := s.apps[appID]
	if l == nil {
		return 0, 0, false
	}
	var all sum
	for _, m := range l.minutes {
		if minute-m.at <= 5 {
			all.merge(m.sum)
		}
	}
	if all.Requests < 20 {
		return 0, 0, false
	}
	return 100 * float64(all.Failed) / float64(all.Requests), float64(all.Times.at(0.95)), true
}

// Export adds how the apps answered since Gocker started, for monitoring programs.
func (s *Service) Export(ctx context.Context, u *core.Principal, out *prom.Page) error {
	apps, err := s.st.Apps(ctx)
	if err != nil {
		return err
	}
	seconds := make([]float64, len(bounds))
	for i, ms := range bounds {
		seconds[i] = float64(ms) / 1000
	}
	for _, a := range apps {
		if u.LevelOn(a) < core.LevelView {
			continue
		}
		s.mu.Lock()
		l := s.apps[a.ID]
		var all sum
		var took time.Duration
		if l != nil {
			all, took = l.all, l.took
		}
		s.mu.Unlock()
		if l == nil {
			continue
		}
		const visits = "Answers to visitors since Gocker started: ok, refused (400 to 499) or failed (500 and above)."
		out.Counter("gocker_app_requests_total", visits, all.Requests-all.Refused-all.Failed, "app", a.Slug, "result", "ok")
		out.Counter("gocker_app_requests_total", visits, all.Refused, "app", a.Slug, "result", "refused")
		out.Counter("gocker_app_requests_total", visits, all.Failed, "app", a.Slug, "result", "failed")
		out.Counter("gocker_app_response_bytes_total", "Data sent to visitors since Gocker started.", all.Bytes, "app", a.Slug)
		out.Histogram("gocker_app_response_seconds", "How long visitors waited for an answer.", seconds, all.Times[:], took.Seconds(), "app", a.Slug)
	}
	return nil
}

// Run writes the numbers down once a minute.
func (s *Service) Run(ctx context.Context) {
	t := time.NewTicker(time.Minute)
	defer t.Stop()
	var cleaned time.Time
	for {
		select {
		case <-ctx.Done():
			last, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
			defer cancel()
			s.flush(last)
			return
		case <-t.C:
		}
		s.flush(ctx)
		if s.now().Sub(cleaned) >= time.Hour {
			cleaned = s.now()
			s.forget(ctx)
			for _, q := range []string{`DELETE FROM traffic WHERE at < ?`, `DELETE FROM traffic_versions WHERE at < ?`, `DELETE FROM traffic_gaps WHERE until < ?`} {
				if _, err := s.st.DB.ExecContext(ctx, q, cleaned.Add(-keep).UnixMilli()); err != nil && ctx.Err() == nil {
					slog.Warn("old visits not removed", "err", err)
				}
			}
		}
	}
}

func (s *Service) flush(ctx context.Context) {
	s.saveFar(ctx)
	s.mu.Lock()
	waiting, versions, owner := map[string]map[int64]*sum{}, map[string]map[int64]*sum{}, map[string]string{}
	for id, l := range s.apps {
		if len(l.waiting) > 0 {
			waiting[id], l.waiting = l.waiting, map[int64]*sum{}
		}
		for v, slots := range l.versions {
			versions[v], owner[v] = slots, id
		}
		clear(l.versions)
	}
	s.mu.Unlock()
	waiting = s.saveAll(ctx, "traffic", "app_id", waiting)
	versions = s.saveAll(ctx, "traffic_versions", "deployment_id", versions)
	s.mu.Lock()
	defer s.mu.Unlock()
	for id, slots := range waiting {
		if l := s.apps[id]; l != nil {
			putBack(l.waiting, slots)
		}
	}
	for id, slots := range versions {
		if l := s.apps[owner[id]]; l != nil {
			if l.versions[id] == nil {
				l.versions[id] = map[int64]*sum{}
			}
			putBack(l.versions[id], slots)
		}
	}
}

func putBack(into, slots map[int64]*sum) {
	for at, v := range slots {
		if into[at] == nil {
			into[at] = &sum{}
		}
		into[at].merge(*v)
	}
}

// forget drops the counters of apps that were deleted.
func (s *Service) forget(ctx context.Context) {
	s.mu.Lock()
	gone := map[string]bool{}
	for id := range s.apps {
		gone[id] = true
	}
	s.mu.Unlock()
	apps, err := s.st.Apps(ctx)
	if err != nil {
		return
	}
	for _, a := range apps {
		delete(gone, a.ID)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for id := range gone {
		delete(s.apps, id)
	}
}

// saveAll returns what could not be written now, so that it is tried again.
func (s *Service) saveAll(ctx context.Context, table, key string, waiting map[string]map[int64]*sum) map[string]map[int64]*sum {
	var trouble error
	for id, slots := range waiting {
		for at, v := range slots {
			if err := save(ctx, s.st.DB, table, key, id, at, *v); err != nil && !store.IsForeignKey(err) { // the app may be gone
				trouble = err
				continue
			}
			delete(slots, at)
		}
	}
	if trouble != nil && ctx.Err() == nil {
		slog.Warn("visits not saved, trying again in a minute", "err", trouble)
	}
	return waiting
}

// database is all of it, or one change to it.
type database interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

// save adds to what a table has for these five minutes. table and key are names from this file.
func save(ctx context.Context, db database, table, key, id string, at int64, v sum) error {
	var old string
	err := db.QueryRowContext(ctx, `SELECT times FROM `+table+` WHERE `+key+`=? AND at=?`, id, at).Scan(&old)
	if err == nil {
		v.Times.merge(parseTimes(old))
	} else if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	_, err = db.ExecContext(ctx, `INSERT INTO `+table+` AS t (`+key+`, at, requests, refused, failed, bytes, times) VALUES (?,?,?,?,?,?,?)
		ON CONFLICT (`+key+`, at) DO UPDATE SET requests=t.requests+excluded.requests, refused=t.refused+excluded.refused,
		failed=t.failed+excluded.failed, bytes=t.bytes+excluded.bytes, times=excluded.times`,
		id, at, v.Requests, v.Refused, v.Failed, v.Bytes, v.Times.String())
	return err
}

func (s *Service) Routes(_, api *gin.RouterGroup) { api.GET("/apps/:id/traffic", s.get) }

type point struct {
	At       int64 `json:"at"`
	Requests int64 `json:"requests"`
	Refused  int64 `json:"refused"`
	Failed   int64 `json:"failed"`
	Bytes    int64 `json:"bytes"`
	P50      int64 `json:"p50"`
	P95      int64 `json:"p95"`
	P99      int64 `json:"p99"`
	Missing  bool  `json:"missing,omitempty"` // nobody counted then, so a zero says nothing
}

func (v sum) point(at int64) point {
	return point{At: at, Requests: v.Requests, Refused: v.Refused, Failed: v.Failed, Bytes: v.Bytes, P50: v.Times.at(.5), P95: v.Times.at(.95), P99: v.Times.at(.99)}
}

type pathItem struct {
	Path string `json:"path"`
	point
}

// versionItem is how one version did while it ran beside another one.
type versionItem struct {
	Deployment string `json:"deployment"`
	point
}

var ranges = map[string]struct{ span, step time.Duration }{
	"1h": {time.Hour, width}, "24h": {24 * time.Hour, 30 * time.Minute}, "7d": {7 * 24 * time.Hour, 3 * time.Hour}, "30d": {keep, 12 * time.Hour},
}

func (s *Service) get(c *gin.Context) {
	ctx, id := c.Request.Context(), c.Param("id")
	a, err := s.st.App(ctx, id)
	if err == nil && httpx.User(c).LevelOn(a) < core.LevelView {
		err = core.ErrNotFound
	}
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	r, ok := ranges[c.DefaultQuery("range", "24h")]
	if !ok {
		httpx.Fail(c, core.Bad("range", "bad_range", core.T("Choose 1 hour, 24 hours, 7 days or 30 days.", "1 saat, 24 saat, 7 gün veya 30 gün seçin.")))
		return
	}
	s.flush(ctx)
	step := r.step.Milliseconds()
	last := s.now().UnixMilli() / step * step
	first := last - r.span.Milliseconds() + step
	rows, err := s.st.DB.QueryContext(ctx, `SELECT at, requests, refused, failed, bytes, times FROM traffic WHERE app_id=? AND at>=?`, id, first)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	defer rows.Close()
	slots, all := map[int64]*sum{}, sum{}
	for rows.Next() {
		var at int64
		var v sum
		var t string
		if err := rows.Scan(&at, &v.Requests, &v.Refused, &v.Failed, &v.Bytes, &t); err != nil {
			httpx.Fail(c, err)
			return
		}
		v.Times = parseTimes(t)
		all.merge(v)
		at = at / step * step
		if slots[at] == nil {
			slots[at] = &sum{}
		}
		slots[at].merge(v)
	}
	if err := rows.Err(); err != nil {
		httpx.Fail(c, err)
		return
	}
	// since lets two versions be compared over the same time, from the moment the second one began.
	from := first
	if v, err := strconv.ParseInt(c.Query("since"), 10, 64); err == nil {
		from = max(from, v/width.Milliseconds()*width.Milliseconds())
	}
	versions, err := s.versions(ctx, id, from)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	aside, asOf := "", int64(0)
	if s.Aside != nil {
		aside, _ = s.Aside(ctx, a)
	}
	now := s.now().UnixMilli()
	gaps, err := s.gaps(ctx, id, first)
	if err == nil && aside != "" {
		if asOf, err = s.asOf(ctx, a.ServerID); err == nil && now-asOf > late.Milliseconds() {
			gaps = append(gaps, gap{max(asOf, a.CreatedAt), now})
		}
	}
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	points := []point{}
	for at := first; at <= last; at += step {
		p := point{At: at}
		if v := slots[at]; v != nil {
			p = v.point(at)
		}
		end := min(at+step, now)
		blind := covered(gaps, at, end)
		p.Missing = blind > 0 && blind*2 >= end-at || p.Requests == 0 && blind >= time.Minute.Milliseconds()
		points = append(points, p)
	}
	httpx.OK(c, gin.H{"aside": aside, "asOf": asOf, "missingSeconds": covered(gaps, first, now) / 1000, "stepSeconds": step / 1000, "points": points,
		"total": all.point(first), "versions": versions, "paths": s.slowest(id)})
}

// versions adds up the visits of every version that shared them with another one, the newest first.
func (s *Service) versions(ctx context.Context, appID string, since int64) ([]versionItem, error) {
	rows, err := s.st.DB.QueryContext(ctx, `SELECT d.id, t.requests, t.refused, t.failed, t.bytes, t.times FROM traffic_versions t
		JOIN deployments d ON d.id = t.deployment_id WHERE d.app_id=? AND t.at>=? ORDER BY d.created_at DESC, d.id`, appID, since)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	ids, all := []string{}, map[string]*sum{}
	for rows.Next() {
		var id, t string
		var v sum
		if err := rows.Scan(&id, &v.Requests, &v.Refused, &v.Failed, &v.Bytes, &t); err != nil {
			return nil, err
		}
		v.Times = parseTimes(t)
		if all[id] == nil {
			ids, all[id] = append(ids, id), &sum{}
		}
		all[id].merge(v)
	}
	out := make([]versionItem, len(ids))
	for i, id := range ids {
		out[i] = versionItem{id, all[id].point(since)}
	}
	return out, rows.Err()
}

// slowest lists the parts of an app that kept visitors waiting longest within the last one or two hours.
func (s *Service) slowest(appID string) []pathItem {
	hour := s.now().Unix() / 3600
	s.mu.Lock()
	defer s.mu.Unlock()
	out := []pathItem{}
	l := s.apps[appID]
	if l == nil || hour-l.hour > 1 {
		return out
	}
	all := map[string]sum{}
	for _, m := range []map[string]*sum{l.paths, l.before} {
		for p, v := range m {
			w := all[p]
			w.merge(*v)
			all[p] = w
		}
	}
	for p, v := range all {
		out = append(out, pathItem{p, v.point(0)})
	}
	slices.SortFunc(out, func(a, b pathItem) int {
		if a.P95 != b.P95 {
			return int(b.P95 - a.P95)
		}
		return strings.Compare(a.Path, b.Path)
	})
	return out[:min(len(out), showPaths)]
}
