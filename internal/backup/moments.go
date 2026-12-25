package backup

import (
	"archive/tar"
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/lazyre"
)

// PostgreSQL writes every change into a log before it changes its files. With one full copy of those files and the log
// from then on, every moment since can be set up again. Once a minute Gocker asks the running database for what is new
// in the log; nothing has to be restarted for that and nothing runs in between. Copies and log lie in <data>/moments.
//
// Going back does not touch the database that is in use, see moments_back.go.

const (
	settingMoments = "backup.moments" // momentPlan by app
	momentsFolder  = "moments"
	momentEngine   = "postgresql"

	defaultDays = 7
	maxDays     = 30

	logOverlap = 8 << 10 // so much of the log is read twice, to see that it is still the same one
	logAtOnce  = 64      // files of the log that one command brings

	giveUpAfter = 15 * time.Minute // so long it may go wrong before people hear of it
)

// momentPlan is what somebody chose for a database.
type momentPlan struct {
	Days int `json:"days"` // how far back; 0 = turned off, but the database does not know that yet
}

// stretch is a time without a gap. Another one begins when the log does not go on where ours ends: after the files of
// the database were replaced, or when Gocker was away for too long.
type stretch struct {
	ID       string `json:"id"` // its folder
	System   string `json:"system"`
	Timeline string `json:"timeline"`
	Major    int    `json:"major"`
	Segment  uint64 `json:"segment"` // how long a file of the log is

	Begun int64  `json:"begun"`
	Next  uint64 `json:"next"` // up to here we have the log
	Tail  []byte `json:"tail"` // its last bytes
	Until int64  `json:"until"`
	Bases []base `json:"bases"` // oldest first
}

// base is a full copy of the files. They change while it is made, so it needs the log from Start to End to be whole.
type base struct {
	File  string `json:"file"`
	Start uint64 `json:"start"`
	End   uint64 `json:"end"`
	At    int64  `json:"at"` // when it was complete
	Size  int64  `json:"size"`
}

// whole returns the copies that can be used.
func (t stretch) whole() []base {
	return slices.DeleteFunc(slices.Clone(t.Bases), func(b base) bool { return b.End > t.Next })
}

// history is what we have of one database.
type history struct {
	app, dir string
	ctx      context.Context
	cancel   context.CancelFunc
	jobs     sync.WaitGroup

	mu         sync.Mutex
	stretches  []stretch // oldest first; the last one goes on
	following  bool
	copying    bool
	gone       bool
	using      int // somebody reads it
	problem    core.Text
	wrongSince time.Time
	told       bool
	copyAgain  time.Time // not before, after a copy that did not work
	copyWrong  core.Text
	lost       bool // what was there before could not be read, and nobody was told yet
}

var errGone = errors.New("the history was turned off")

// historyOf opens what is on the disk about a database.
func (s *Service) historyOf(id string) (*history, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if h := s.histories[id]; h != nil {
		return h, nil
	}
	if !volumePattern.MatchString(id) {
		return nil, fmt.Errorf("app ID %q", id)
	}
	h := &history{app: id, dir: filepath.Join(s.o.DataDir, momentsFolder, id)}
	raw, err := os.ReadFile(filepath.Join(h.dir, "state.json"))
	if err == nil {
		err = json.Unmarshal(raw, &h.stretches)
	}
	var disk *fs.PathError
	switch {
	case errors.Is(err, fs.ErrNotExist):
	case errors.As(err, &disk): // it may be readable again in a moment
		return nil, err
	case err != nil:
		if err := h.putAside(err); err != nil {
			return nil, err
		}
	}
	h.stretches = slices.DeleteFunc(h.stretches, func(t stretch) bool { return !volumePattern.MatchString(t.ID) || t.Segment == 0 })
	h.ctx, h.cancel = context.WithCancel(s.base)
	h.sweep()
	s.histories[id] = h
	return h, nil
}

const brokenEnd = ".broken" // of a history whose state cannot be read

// putAside keeps the files of a history that nobody can use any more, for somebody who knows PostgreSQL well, and lets a
// new one begin. They go after as many days as every other moment.
func (h *history) putAside(why error) error {
	slog.Error("backup: the state of a history is damaged, so it begins anew", "app", h.app, "kept", h.dir+brokenEnd, "err", why)
	if err := os.RemoveAll(h.dir + brokenEnd); err != nil {
		return err
	}
	h.stretches, h.lost = nil, true
	now := time.Now()
	return errors.Join(os.Rename(h.dir, h.dir+brokenEnd), os.Chtimes(h.dir+brokenEnd, now, now)) // its days begin now
}

// sweep deletes what an interrupted job left.
func (h *history) sweep() {
	entries, _ := os.ReadDir(h.dir)
	for _, e := range entries {
		i := slices.IndexFunc(h.stretches, func(t stretch) bool { return t.ID == e.Name() })
		if !e.IsDir() {
			continue
		}
		dir := filepath.Join(h.dir, e.Name())
		if i < 0 {
			logIf("old history not removed", os.RemoveAll(dir), "app", h.app)
			continue
		}
		files, _ := os.ReadDir(dir)
		for _, f := range files {
			known := !strings.HasPrefix(f.Name(), "base-") || slices.ContainsFunc(h.stretches[i].Bases, func(b base) bool { return b.File == f.Name() })
			if strings.HasSuffix(f.Name(), ".new") || !known {
				logIf("unfinished file not removed", os.Remove(filepath.Join(dir, f.Name())), "app", h.app)
			}
		}
	}
}

// change alters the state and writes it down. It is on the disk when change returns.
func (h *history) change(alter func() error) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.gone {
		return errGone
	}
	if err := alter(); err != nil {
		return err
	}
	raw, err := json.Marshal(h.stretches)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(h.dir, 0o700); err != nil {
		return err
	}
	return replaceFile(filepath.Join(h.dir, "state.json"), raw)
}

// replaceFile writes a small file anew, so that after a power cut there is either the old one or the new one.
func replaceFile(name string, raw []byte) error {
	f, err := os.OpenFile(name+".new", os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	if _, err = f.Write(raw); err == nil {
		err = f.Sync()
	}
	if err = errors.Join(err, f.Close()); err == nil {
		err = os.Rename(name+".new", name)
	}
	if err == nil {
		err = syncDir(filepath.Dir(name))
	}
	return err
}

// last returns the stretch that goes on.
func (h *history) last() (stretch, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.stretches) == 0 {
		return stretch{}, false
	}
	return h.stretches[len(h.stretches)-1], true
}

func (h *history) folder(t stretch) string { return filepath.Join(h.dir, t.ID) }

func (s *Service) momentPlans(ctx context.Context) (map[string]momentPlan, error) {
	plans := map[string]momentPlan{}
	_, err := s.st.Setting(ctx, settingMoments, &plans)
	return plans, err
}

// changePlans alters what is followed and lets the loop look at it at once.
func (s *Service) changePlans(ctx context.Context, alter func(map[string]momentPlan)) error {
	s.planning.Lock()
	defer s.planning.Unlock()
	plans, err := s.momentPlans(ctx)
	if err != nil {
		return err
	}
	alter(plans)
	if err := s.keep(ctx, settingMoments, plans); err != nil {
		return err
	}
	select {
	case s.nudge <- struct{}{}:
	default:
	}
	return nil
}

// followAll asks every chosen database for the news of its log, once a minute.
func (s *Service) followAll(ctx context.Context) {
	for ctx.Err() == nil {
		s.followOnce(ctx)
		next := time.NewTimer(s.tm.moment)
		select {
		case <-ctx.Done():
		case <-s.nudge:
		case <-next.C:
		}
		next.Stop()
	}
}

func (s *Service) followOnce(ctx context.Context) {
	plans, err := s.momentPlans(ctx)
	if err != nil {
		logIf("chosen databases not read", err)
		return
	}
	for id, plan := range plans {
		app, err := s.st.App(ctx, id)
		switch {
		case errors.Is(err, core.ErrNotFound): // deleted, and its data with it
			if s.dropHistory(id) == nil {
				logIf("choice not removed", s.changePlans(ctx, func(all map[string]momentPlan) { delete(all, id) }), "app", id)
			}
		case err != nil:
			logIf("app not read", err, "app", id)
		case plan.Days == 0:
			s.launch(func(ctx context.Context) { s.letGo(ctx, app) })
		default:
			h, err := s.historyOf(id)
			if err != nil {
				logIf("history not opened", err, "app", id)
				continue
			}
			s.tellLost(ctx, h, app)
			h.do(s, &h.following, func(ctx context.Context) { s.follow(ctx, h, app, plan) })
		}
	}
}

func (s *Service) tellLost(ctx context.Context, h *history, app core.App) {
	h.mu.Lock()
	lost := h.lost
	h.lost = false
	h.mu.Unlock()
	if lost {
		s.notify(ctx, core.Event{Severity: core.SeverityWarning, AppID: app.ID, Title: core.Tf(
			"%s: its earlier moments are lost", "%s: önceki anlar kayboldu", app.Name),
			Body: core.T("The file that describes them was damaged, for example by a power cut. Gocker begins again from now. The daily backups are not affected.",
				"Onları tanımlayan dosya, örneğin bir elektrik kesintisinde bozulmuş. Gocker şu andan itibaren yeniden başlıyor. Günlük yedekler etkilenmedi.")})
	}
}

// do runs a job in the background, unless one of the same kind still does.
func (h *history) do(s *Service, running *bool, job func(ctx context.Context)) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if *running || h.gone {
		return
	}
	h.jobs.Add(1)
	*running = s.launch(func(context.Context) {
		defer h.jobs.Done()
		defer func() {
			h.mu.Lock()
			*running = false
			h.mu.Unlock()
		}()
		job(h.ctx)
	})
	if !*running {
		h.jobs.Done()
	}
}

// follow brings the history of one database up to date.
func (s *Service) follow(ctx context.Context, h *history, app core.App, plan momentPlan) {
	d, err := s.serverOf(ctx, app)
	if errors.Is(err, errNoDump) {
		return // it does not run, so nothing changes; the rest of its log waits for us
	}
	if err == nil {
		err = s.readOn(ctx, h, d)
	}
	if ctx.Err() != nil {
		return
	}
	s.report(ctx, h, app, err)
	if err != nil {
		return
	}
	hour := 3
	if p, err := s.schedule(ctx); err == nil {
		hour = p.Hour
	}
	if h.copyDue(s.now(), plan, hour) {
		h.do(s, &h.copying, func(ctx context.Context) { s.copyFiles(ctx, h, d, app) })
	}
	logIf("old history not removed", h.prune(s.now().Add(-time.Duration(plan.Days)*24*time.Hour)), "app", app.ID)
}

// report remembers how it went and tells people once when it goes wrong for a while.
func (s *Service) report(ctx context.Context, h *history, app core.App, err error) {
	h.mu.Lock()
	if err == nil {
		h.problem, h.wrongSince, h.told = core.Text{}, time.Time{}, false
		h.mu.Unlock()
		return
	}
	if h.wrongSince.IsZero() {
		h.wrongSince = s.now()
		slog.Warn("backup: the log of a database was not read", "app", app.ID, "err", err)
	}
	h.problem = messageOf(err)
	tell := !h.told && s.now().Sub(h.wrongSince) >= giveUpAfter
	h.told = h.told || tell
	why := h.problem
	h.mu.Unlock()
	if tell {
		s.notify(ctx, core.Event{Severity: core.SeverityWarning, AppID: app.ID, Body: why, Title: core.Tf(
			"%s: its latest moments cannot be brought back", "%s: son anlarına dönülemiyor", app.Name)})
	}
}

// logState is what a database says about its log.
type logState struct {
	major    int
	system   string
	standby  bool
	level    string
	at       int64 // by its clock
	timeline string
	pos      uint64 // up to here the log is safe on its disk
	segment  uint64
	slot     int64  // from here on it keeps the log for us; -1 = it does not
	limit    string // how much of the log it keeps for others at most
	spaces   int    // tablespaces outside of its folder
	dir      string
}

const (
	logSlot = "gocker_moments"
	// When Gocker is away for good, the log must not fill the disk of the database.
	logLimit, logLimitMB = "4GB", "4096"

	askLog = pgSetup + `q <<'S'
SELECT current_setting('server_version_num')::int / 10000,
 (SELECT system_identifier FROM pg_control_system()),
 pg_is_in_recovery(), current_setting('wal_level'),
 floor(extract(epoch FROM clock_timestamp()) * 1000)::bigint,
 CASE WHEN pg_is_in_recovery() THEN '' ELSE substr(pg_walfile_name(pg_current_wal_flush_lsn()), 1, 8) END,
 CASE WHEN pg_is_in_recovery() THEN 0 ELSE pg_current_wal_flush_lsn() - '0/0'::pg_lsn END,
 pg_size_bytes(current_setting('wal_segment_size')),
 coalesce((SELECT restart_lsn - '0/0'::pg_lsn FROM pg_replication_slots WHERE slot_name = '` + logSlot + `'), -1),
 coalesce(current_setting('max_slot_wal_keep_size', true), ''),
 (SELECT count(*) FROM pg_tablespace WHERE spcname NOT IN ('pg_default', 'pg_global')),
 current_setting('data_directory');
S`

	dropSlot = `q <<'S' >/dev/null
SELECT pg_drop_replication_slot(slot_name) FROM pg_replication_slots WHERE slot_name = '` + logSlot + `';
S
`
	keepLog = pgSetup + dropSlot + `if [ "$GOCKER_LIMIT" = -1 ]; then q <<'S' >/dev/null
ALTER SYSTEM SET max_slot_wal_keep_size = '` + logLimit + `';
SELECT pg_reload_conf();
S
fi
q <<'S' >/dev/null
SELECT pg_create_physical_replication_slot('` + logSlot + `', true);
S`
	// What we set is taken back; another limit is somebody else's.
	freeLog = pgSetup + dropSlot + `if [ "$(q -c "SELECT setting FROM pg_settings WHERE name = 'max_slot_wal_keep_size'")" = ` + logLimitMB + ` ]; then q <<'S' >/dev/null
ALTER SYSTEM RESET max_slot_wal_keep_size;
SELECT pg_reload_conf();
S
fi`
	advanceLog = pgSetup + `q -v pos="$GOCKER_POS" <<'S' >/dev/null
SELECT pg_replication_slot_advance('` + logSlot + `', :'pos');
S`
	// Before version 15 the list of files (manifest) came at the end without the zeros that belong after it, and we do
	// not need it.
	copyAll = pgSetup + `exec pg_basebackup -D - -Ft -X none -c fast -l gocker --no-manifest`
)

func (s *Service) logState(ctx context.Context, d *server) (p logState, err error) {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	var out strings.Builder
	if err := d.run(ctx, askLog, nil, nil, &atMost{&out, 10 << 10, errors.New("too long an answer")}); err != nil {
		return p, err
	}
	f := strings.SplitN(strings.TrimSpace(out.String()), "|", 12)
	if len(f) != 12 {
		return p, fmt.Errorf("the database says %q", out.String())
	}
	var errs [7]error
	p.major, errs[0] = strconv.Atoi(f[0])
	p.system, p.standby, p.level = f[1], f[2] == "t", f[3]
	p.at, errs[1] = strconv.ParseInt(f[4], 10, 64)
	p.timeline = f[5]
	p.pos, errs[2] = strconv.ParseUint(f[6], 10, 64)
	p.segment, errs[3] = strconv.ParseUint(f[7], 10, 64)
	p.slot, errs[4] = strconv.ParseInt(f[8], 10, 64)
	p.limit = f[9]
	p.spaces, errs[5] = strconv.Atoi(f[10])
	p.dir = f[11]
	if !p.standby && !timelinePattern.MatchString(p.timeline) || p.segment < 1<<20 || p.segment > 1<<30 || p.segment&(p.segment-1) != 0 {
		errs[6] = fmt.Errorf("the database says %q", out.String())
	}
	return p, errors.Join(errs[:]...)
}

var timelinePattern = lazyre.New(`^[0-9A-F]{8}$`)

var (
	errOldPostgres = core.Conflict("old_postgres", core.T(
		"This needs PostgreSQL 13 or newer.",
		"Bunun için PostgreSQL 13 ya da daha yenisi gerekir."))
	errFollower = core.Conflict("follows_another", core.T(
		"This database only follows another one. Turn this on for that one.",
		"Bu veritabanı yalnızca başka birini izliyor. Bunu izlediği veritabanında açın."))
	errLittleLog = core.Conflict("wal_level", core.T(
		"The database writes too little into its log: wal_level is set to minimal. Remove that setting, restart it, then try again.",
		"Veritabanı günlüğüne çok az şey yazıyor: wal_level ayarı minimal. Bu ayarı kaldırıp veritabanını yeniden başlatın, sonra tekrar deneyin."))
	errOutside = core.Conflict("tablespaces", core.T(
		"This database keeps some of its data in other folders (tablespaces). Gocker cannot follow that.",
		"Bu veritabanı verilerinin bir kısmını başka klasörlerde (tablespace) tutuyor. Gocker bunu izleyemez."))
	errLogBroken = core.Conflict("log_broken", core.T(
		"The files of this database were replaced, so its history begins anew in a few minutes.",
		"Bu veritabanının dosyaları değişti, bu yüzden geçmişi birkaç dakika içinde baştan başlayacak."))
)

// unfit tells why a database cannot be followed.
func (p logState) unfit() error {
	switch {
	case p.major < 13:
		return errOldPostgres
	case p.standby:
		return errFollower
	case p.level == "minimal":
		return errLittleLog
	case p.spaces > 0:
		return errOutside
	}
	return nil
}

// goesOn tells whether the log is still the one we know.
func (t stretch) goesOn(p logState) bool {
	return t.System == p.system && t.Timeline == p.timeline && t.Major == p.major && t.Segment == p.segment &&
		p.pos >= t.Next && p.slot >= 0 && uint64(p.slot)/t.Segment <= (t.Next-uint64(len(t.Tail)))/t.Segment
}

// readOn stores what is new in the log.
func (s *Service) readOn(ctx context.Context, h *history, d *server) error {
	p, err := s.logState(ctx, d)
	if err == nil {
		err = p.unfit()
	}
	if err != nil {
		return err
	}
	t, there := h.last()
	if there && t.goesOn(p) {
		if err = s.bring(ctx, h, d, t, p); !errors.Is(err, errLogBroken) {
			return err
		}
	}
	if there && t.System == p.system && s.now().Sub(time.UnixMilli(t.Begun)) < s.tm.stretch {
		return errors.Join(errLogBroken, err) // something is wrong with it, and a full copy every minute would make it worse
	}
	if there {
		slog.Warn("backup: the history of a database begins anew, because its log does not go on where ours ends", "app", h.app)
	}
	if err := d.run(ctx, keepLog, []string{"GOCKER_LIMIT=" + p.limit}, nil, nil); err != nil {
		return err
	}
	if p, err = s.logState(ctx, d); err != nil {
		return err
	}
	if p.slot < 0 {
		return errors.New("the database keeps no log for us")
	}
	t = stretch{
		ID: strings.ToLower(core.NewID("time")), System: p.system, Timeline: p.timeline, Major: p.major, Segment: p.segment,
		Begun: s.now().UnixMilli(), Next: uint64(p.slot) / p.segment * p.segment,
	}
	if err := os.MkdirAll(h.folder(t), 0o700); err != nil {
		return err
	}
	if err := h.change(func() error { h.stretches = append(h.stretches, t); return nil }); err != nil {
		return err
	}
	return s.bring(ctx, h, d, t, p)
}

// logName is how the database calls a file of its log.
func (t stretch) logName(n uint64) string {
	per := uint64(1<<32) / t.Segment
	return fmt.Sprintf("%s%08X%08X", t.Timeline, n/per, n%per)
}

// readLog is a command that prints the log between two places.
func (t stretch) readLog(from, to uint64) string {
	var b strings.Builder
	b.WriteString(`set -eu; cd "$GOCKER_DIR/pg_wal"`)
	for from < to {
		n := from / t.Segment
		end := min((n+1)*t.Segment, to)
		if off := from - n*t.Segment; off > 0 {
			fmt.Fprintf(&b, "\ntail -c +%d %s | head -c %d", off+1, t.logName(n), end-from)
		} else {
			fmt.Fprintf(&b, "\nhead -c %d %s", end-from, t.logName(n))
		}
		from = end
	}
	return b.String()
}

// bring stores the log up to where the database is now. Only when it is on our disk the database may forget it.
func (s *Service) bring(ctx context.Context, h *history, d *server, t stretch, p logState) error {
	before := t.Next
	for t.Next < p.pos {
		to := min(p.pos, (t.Next/t.Segment+logAtOnce)*t.Segment)
		if err := s.need(h.dir, to-t.Next); err != nil {
			return err
		}
		in := &logWriter{dir: h.folder(t), t: t, again: t.Tail, pos: t.Next}
		err := func() error {
			ctx, alive, stop := s.stalling(ctx)
			defer stop()
			return stalled(ctx, d.run(ctx, t.readLog(t.Next-uint64(len(t.Tail)), to), []string{"GOCKER_DIR=" + p.dir}, nil, &watchedWriter{in, alive}))
		}()
		if err = errors.Join(err, in.close()); err != nil {
			return err
		}
		if in.pos != to {
			return fmt.Errorf("the log ended at %d instead of %d", in.pos, to)
		}
		t.Next, t.Tail = in.pos, in.tail
		if err := h.store(t); err != nil {
			return err
		}
	}
	// What was finished in this very moment may not be in the log yet.
	t.Until = max(t.Until, p.at-s.tm.late.Milliseconds())
	if err := h.store(t); err != nil {
		return err
	}
	if t.Next > before {
		logIf("time not written down", h.mark(t), "app", h.app)
	}
	free := t.Next - uint64(len(t.Tail))
	if free/t.Segment > uint64(p.slot)/t.Segment { // it only ever deletes whole files
		return d.run(ctx, advanceLog, []string{"GOCKER_POS=" + place(free)}, nil, nil)
	}
	return nil
}

// store writes down how far the last stretch is.
func (h *history) store(t stretch) error {
	return h.change(func() error {
		i := len(h.stretches) - 1
		if i < 0 || h.stretches[i].ID != t.ID {
			return errGone
		}
		h.stretches[i].Next, h.stretches[i].Tail, h.stretches[i].Until = t.Next, t.Tail, t.Until
		return nil
	})
}

// place is how PostgreSQL writes a place in the log.
func place(pos uint64) string { return fmt.Sprintf("%X/%X", pos>>32, pos&(1<<32-1)) }

const marksName = "times" // which part of the log is needed for a moment

func (h *history) mark(t stretch) error {
	f, err := os.OpenFile(filepath.Join(h.folder(t), marksName), os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(f, "%d %d\n", t.Until, t.Next)
	return errors.Join(err, f.Close())
}

// upTo returns a place in the log before which everything is that had happened at a moment.
func (h *history) upTo(t stretch, at int64) uint64 {
	f, err := os.Open(filepath.Join(h.folder(t), marksName))
	if err != nil {
		return t.Next
	}
	defer f.Close()
	for lines := bufio.NewScanner(f); lines.Scan(); {
		when, where, _ := strings.Cut(lines.Text(), " ")
		ms, err := strconv.ParseInt(when, 10, 64)
		pos, err2 := strconv.ParseUint(where, 10, 64)
		if err == nil && err2 == nil && ms >= at {
			return min(pos, t.Next)
		}
	}
	return t.Next
}

// logWriter stores the log in files like those of the database. A complete one is compressed.
type logWriter struct {
	dir   string
	t     stretch
	again []byte // comes first, and has to be what we already have
	pos   uint64
	tail  []byte
	f     *os.File
}

func (w *logWriter) Write(p []byte) (int, error) {
	all := len(p)
	if n := min(len(w.again), len(p)); n > 0 {
		if string(p[:n]) != string(w.again[:n]) {
			return 0, errLogBroken
		}
		w.tail, w.again, p = append(w.tail, p[:n]...), w.again[n:], p[n:]
	}
	for len(p) > 0 {
		n := w.pos / w.t.Segment
		off := w.pos - n*w.t.Segment
		name := filepath.Join(w.dir, w.t.logName(n))
		if w.f == nil {
			if err := w.open(name, off > 0); err != nil {
				return 0, err
			}
		}
		now := p[:min(uint64(len(p)), w.t.Segment-off)]
		if _, err := w.f.WriteAt(now, int64(off)); err != nil {
			return 0, err
		}
		w.pos += uint64(len(now))
		p = p[len(now):]
		if w.tail = append(w.tail, now...); len(w.tail) > logOverlap {
			w.tail = slices.Clone(w.tail[len(w.tail)-logOverlap:])
		}
		if w.pos%w.t.Segment == 0 {
			if err := w.pack(name); err != nil {
				return 0, err
			}
		}
	}
	return all, nil
}

const partEnd, packedEnd = ".part", ".gz"

// open opens the file that is written next. When an earlier attempt failed after that one was complete, only the
// compressed file is left of it.
func (w *logWriter) open(name string, goesOn bool) error {
	f, err := os.OpenFile(name+partEnd, os.O_RDWR, 0o600)
	if errors.Is(err, fs.ErrNotExist) {
		if f, err = os.OpenFile(name+partEnd, os.O_RDWR|os.O_CREATE, 0o600); err == nil && goesOn {
			var old io.ReadCloser
			if old, err = unzipped(name + packedEnd); err == nil {
				_, err = io.Copy(f, old)
				err = errors.Join(err, old.Close())
			}
			if err != nil {
				err = errors.Join(err, f.Close(), os.Remove(name+partEnd))
			}
		}
	}
	w.f = f
	if err != nil {
		w.f = nil
	}
	return err
}

func unzipped(name string) (io.ReadCloser, error) {
	f, err := os.Open(name)
	if err != nil {
		return nil, err
	}
	gz, err := gzip.NewReader(bufio.NewReaderSize(f, copyBuffer))
	if err != nil {
		return nil, errors.Join(err, f.Close())
	}
	return struct {
		io.Reader
		io.Closer
	}{gz, f}, nil
}

// pack compresses the open file, which is complete.
func (w *logWriter) pack(name string) error {
	if _, err := w.f.Seek(0, io.SeekStart); err != nil {
		return err
	}
	_ = os.Remove(name + packedEnd + ".new")
	err := createFile(name+packedEnd+".new", func(out io.Writer) error {
		gz, _ := gzip.NewWriterLevel(out, gzip.BestSpeed)
		_, err := io.Copy(gz, io.LimitReader(w.f, int64(w.t.Segment)))
		return errors.Join(err, gz.Close())
	})
	err = errors.Join(err, w.f.Close())
	w.f = nil
	if err == nil {
		err = os.Rename(name+packedEnd+".new", name+packedEnd)
	}
	if err == nil {
		err = syncDir(w.dir)
	}
	if err == nil {
		logIf("part of the log not removed", os.Remove(name+partEnd))
	}
	return err
}

func (w *logWriter) close() error {
	if w.f == nil {
		return nil
	}
	err := errors.Join(w.f.Sync(), w.f.Close(), syncDir(w.dir))
	w.f = nil
	return err
}

// openLog opens a file of the log. The last one may be compressed in this very moment.
func (h *history) openLog(t stretch, n uint64) (io.ReadCloser, error) {
	name := filepath.Join(h.folder(t), t.logName(n))
	for range 2 {
		f, err := unzipped(name + packedEnd)
		if errors.Is(err, fs.ErrNotExist) {
			var part *os.File
			if part, err = os.Open(name + partEnd); err == nil {
				return part, nil
			}
		}
		if err == nil {
			return f, nil
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return nil, err
		}
	}
	return nil, fmt.Errorf("the log lacks %s", t.logName(n))
}

// copyDue tells whether it is time for another full copy: the older the last one is, the longer it takes to go back.
func (h *history) copyDue(now time.Time, plan momentPlan, hour int) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.stretches) == 0 || h.copying || now.Before(h.copyAgain) {
		return false
	}
	t := h.stretches[len(h.stretches)-1]
	if len(t.Bases) == 0 {
		return true
	}
	b := t.Bases[len(t.Bases)-1]
	age, much := now.Sub(time.UnixMilli(b.At)), t.Next-min(b.End, t.Next) > max(1<<30, 2*uint64(b.Size))
	const day = 24 * time.Hour
	due := time.Duration(min(plan.Days, 7)) * day
	if much {
		due = day
	}
	return age >= due && now.Hour() == hour || age >= due+day
}

var labelPattern = lazyre.New(`START WAL LOCATION: ([0-9A-F]{1,8})/([0-9A-F]{1,8})`)

// copyFiles makes a full copy while the database works.
func (s *Service) copyFiles(ctx context.Context, h *history, d *server, app core.App) {
	select { // one after the other: this is the only part that is much work
	case s.copies <- struct{}{}:
		defer func() { <-s.copies }()
	case <-ctx.Done():
		return
	}
	t, there := h.last()
	if !there {
		return
	}
	b, err := s.copyBase(ctx, h, d, t)
	if err == nil {
		err = h.change(func() error {
			last := &h.stretches[len(h.stretches)-1]
			if last.ID != t.ID {
				return errLogBroken
			}
			last.Bases = append(last.Bases, b)
			h.copyWrong, h.copyAgain = core.Text{}, time.Time{}
			return nil
		})
	}
	if err == nil || ctx.Err() != nil {
		return
	}
	slog.Error("backup: a database was not copied, so its history has no beginning yet", "app", app.ID, "err", err)
	if b.File != "" {
		logIf("copy not removed", os.Remove(filepath.Join(h.folder(t), b.File)))
	}
	h.mu.Lock()
	first := h.copyWrong.IsZero()
	h.copyWrong, h.copyAgain = messageOf(err), s.now().Add(time.Hour)
	why := h.copyWrong
	h.mu.Unlock()
	if first {
		s.notify(ctx, core.Event{Severity: core.SeverityWarning, AppID: app.ID, Body: why, Title: core.Tf(
			"%s could not be copied for going back in time", "%s istenen ana dönüş için kopyalanamadı", app.Name)})
	}
}

func (s *Service) copyBase(ctx context.Context, h *history, d *server, t stretch) (base, error) {
	b := base{File: "base-" + strconv.FormatInt(s.now().UnixMilli(), 10) + ".tar.gz"}
	name := filepath.Join(h.folder(t), b.File)
	if len(t.Bases) > 0 {
		if err := s.need(h.dir, uint64(t.Bases[len(t.Bases)-1].Size)); err != nil {
			return base{}, err
		}
	}
	out := &roomWriter{s: s}
	err := createFile(name+".new", func(w io.Writer) error {
		ctx, alive, stop := s.stalling(ctx)
		defer stop()
		out.w = w
		found := make(chan error, 1)
		look, feed := io.Pipe()
		go func() {
			var err error
			b.Start, err = readLabel(look)
			_ = look.CloseWithError(err)
			found <- err
		}()
		gz, _ := gzip.NewWriterLevel(out, gzip.BestSpeed)
		err := stalled(ctx, d.run(ctx, copyAll, nil, nil, &watchedWriter{io.MultiWriter(gz, feed), alive}))
		_ = feed.CloseWithError(err)
		return errors.Join(err, <-found, gz.Close())
	})
	b.Size = out.n
	var p logState
	if err == nil {
		p, err = s.logState(ctx, d)
	}
	if err == nil && (p.system != t.System || p.timeline != t.Timeline || b.Start/t.Segment*t.Segment < t.Next && !h.has(t, b.Start)) {
		err = errLogBroken
	}
	if err == nil {
		err = os.Rename(name+".new", name)
	}
	if err != nil {
		_ = os.Remove(name + ".new")
		return base{}, err
	}
	b.End, b.At = p.pos, p.at
	return b, syncDir(h.folder(t))
}

// has tells whether a place in the log is among our files.
func (h *history) has(t stretch, pos uint64) bool {
	f, err := h.openLog(t, pos/t.Segment)
	if err != nil {
		return false
	}
	return f.Close() == nil
}

// readLabel reads a full copy to its end and finds where in the log it begins.
func readLabel(r io.Reader) (uint64, error) {
	in := bufio.NewReaderSize(r, copyBuffer)
	var start uint64
	for tr := tar.NewReader(in); ; {
		f, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return 0, err
		}
		if path.Clean(f.Name) != "backup_label" {
			continue
		}
		raw, err := io.ReadAll(io.LimitReader(tr, 64<<10))
		if err != nil {
			return 0, err
		}
		if m := labelPattern.FindSubmatch(raw); m != nil {
			high, _ := strconv.ParseUint(string(m[1]), 16, 32)
			low, _ := strconv.ParseUint(string(m[2]), 16, 32)
			start = high<<32 | low
		}
	}
	if start == 0 {
		return 0, errors.New("the copy does not say where it begins")
	}
	_, err := io.Copy(io.Discard, in)
	return start, err
}

// prune deletes what is only needed for moments before a time.
func (h *history) prune(before time.Time) error {
	if aside, err := os.Stat(h.dir + brokenEnd); err == nil && aside.ModTime().Before(before) {
		logIf("damaged history not removed", os.RemoveAll(h.dir+brokenEnd), "app", h.app)
	}
	cut := before.UnixMilli()
	errNothing := errors.New("nothing is that old")
	var old []string
	err := h.change(func() error {
		if h.using > 0 {
			return errNothing
		}
		var kept []stretch
		for i, t := range h.stretches {
			whole := t.whole()
			if i < len(h.stretches)-1 && (t.Until < cut || len(whole) == 0) {
				old = append(old, h.folder(t))
				continue
			}
			first := 0
			for n, b := range whole {
				if b.At <= cut {
					first = n
				}
			}
			if first > 0 {
				for _, b := range whole[:first] {
					old = append(old, filepath.Join(h.folder(t), b.File))
				}
				t.Bases = slices.Clone(t.Bases[slices.Index(t.Bases, whole[first]):])
				old = append(old, h.logsBefore(t, t.Bases[0].Start)...)
				logIf("old times not removed", h.trimMarks(t), "app", h.app)
			}
			kept = append(kept, t)
		}
		if len(old) == 0 {
			return errNothing
		}
		h.stretches = kept
		return nil
	})
	if errors.Is(err, errNothing) || errors.Is(err, errGone) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, f := range old {
		err = errors.Join(err, os.RemoveAll(f))
	}
	return err
}

// trimMarks forgets the times before the first copy.
func (h *history) trimMarks(t stretch) error {
	name := filepath.Join(h.folder(t), marksName)
	raw, err := os.ReadFile(name)
	if err != nil {
		return err
	}
	for line := range bytes.Lines(raw) {
		when, _, _ := strings.Cut(string(line), " ")
		if ms, err := strconv.ParseInt(when, 10, 64); err == nil && ms >= t.Bases[0].At {
			break
		}
		raw = raw[len(line):]
	}
	if err := os.WriteFile(name+".new", raw, 0o600); err != nil {
		return err
	}
	return os.Rename(name+".new", name)
}

// logsBefore lists the files of the log that end before a place.
func (h *history) logsBefore(t stretch, pos uint64) []string {
	entries, _ := os.ReadDir(h.folder(t))
	first := t.logName(pos / t.Segment)
	var out []string
	for _, e := range entries {
		name, _, _ := strings.Cut(e.Name(), ".")
		if len(name) == len(first) && strings.HasPrefix(name, t.Timeline) && name < first {
			out = append(out, filepath.Join(h.folder(t), e.Name()))
		}
	}
	return out
}

// letGo tells a database that nobody follows it any more, as soon as it runs.
func (s *Service) letGo(ctx context.Context, app core.App) {
	if err := s.dropHistory(app.ID); err != nil {
		logIf("history not removed", err, "app", app.ID)
		return
	}
	d, err := s.serverOf(ctx, app)
	if err == nil {
		ctx, cancel := context.WithTimeout(ctx, time.Minute)
		defer cancel()
		err = d.run(ctx, freeLog, nil, nil, nil)
	}
	if err != nil {
		return // the next look tries it again; until then the database keeps a little more of its log
	}
	logIf("choice not removed", s.changePlans(ctx, func(all map[string]momentPlan) {
		if all[app.ID].Days == 0 {
			delete(all, app.ID)
		}
	}), "app", app.ID)
}

// dropHistory deletes everything we have of a database.
func (s *Service) dropHistory(id string) error {
	h, err := s.historyOf(id)
	if err != nil {
		return err
	}
	h.mu.Lock()
	if h.using > 0 {
		h.mu.Unlock()
		return errInUse
	}
	h.gone = true
	h.mu.Unlock()
	h.cancel()
	h.jobs.Wait()
	err = errors.Join(os.RemoveAll(h.dir), os.RemoveAll(h.dir+brokenEnd))
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.histories, id)
	return err
}

// size is what the history takes on the disk.
func (h *history) size() (n int64) {
	_ = filepath.WalkDir(h.dir, func(_ string, e fs.DirEntry, err error) error {
		if err == nil && !e.IsDir() {
			if i, err := e.Info(); err == nil {
				n += i.Size()
			}
		}
		return nil
	})
	return n
}

// span is a time to which one can go back.
type span struct {
	From  int64 `json:"from"`
	Until int64 `json:"until"`
}

// spans are the times that can be brought back, oldest first.
func (h *history) spans() []span {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := []span{}
	for _, t := range h.stretches {
		if whole := t.whole(); len(whole) > 0 && t.Until >= whole[0].At {
			out = append(out, span{whole[0].At, t.Until})
		}
	}
	return out
}
