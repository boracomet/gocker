package backup

import (
	"cmp"
	"context"
	"slices"
	"time"

	"github.com/boracomet/gocker/internal/core"
)

const (
	settingSchedule = "backup.schedule"
	settingLastRun  = "backup.last"

	maxKeep = 60
)

// schedule says what is copied every day by itself.
type schedule struct {
	Panel bool     `json:"panel"`
	Apps  []string `json:"apps"`
	Hour  int      `json:"hour"` // of the local time
	Keep  int      `json:"keep"` // newest backups per target that were made by itself
	Try   bool     `json:"try"`  // open the newest one now and then
}

// savedSchedule remembers when it was set: turning it on at noon must not stop an app at noon because
// three o'clock is already over.
type savedSchedule struct {
	schedule
	Since int64 `json:"since"`
}

func (s *Service) schedule(ctx context.Context) (savedSchedule, error) {
	v := savedSchedule{schedule: schedule{Hour: 3, Keep: 7, Try: true}}
	_, err := s.st.Setting(ctx, settingSchedule, &v)
	if v.Apps == nil {
		v.Apps = []string{}
	}
	return v, err
}

func (p schedule) empty() bool { return !p.Panel && len(p.Apps) == 0 }

// lastRun is what the schedule did last.
type lastRun struct {
	At   int64    `json:"at"`             // when it ran
	Slot int64    `json:"slot"`           // the planned time that is dealt with
	Open []string `json:"open,omitempty"` // apps that still wait for their turn, and kindPanel
}

type decision int

const (
	wait decision = iota
	run
	skip // this planned time is dealt with, because there was a run today already
)

// decide looks at the newest planned time that has passed. One that the machine slept through is made up for
// as soon as it is awake, but there is never more than one run per calendar day. A planned time that is
// skipped for that reason is not made up for later: it would move the schedule to midnight for good.
func decide(now time.Time, hour int, since int64, last lastRun) (slot time.Time, _ decision) {
	y, m, d := now.Date()
	slot = time.Date(y, m, d, hour, 0, 0, 0, now.Location())
	if slot.After(now) {
		slot = time.Date(y, m, d-1, hour, 0, 0, 0, now.Location())
	}
	ly, lm, ld := time.UnixMilli(last.At).In(now.Location()).Date()
	today := ly == y && lm == m && ld == d
	if last.At > now.UnixMilli() && !today { // the clock was wrong at that time
		last = lastRun{}
	}
	switch {
	case slot.UnixMilli() <= since || slot.UnixMilli() <= last.Slot:
		return slot, wait
	case today:
		return slot, skip
	}
	return slot, run
}

// untilNextHour ends shortly after the next full hour of the local clock. A sleeping machine stops this
// wait, so after waking up it takes an hour at most until the schedule is looked at.
func untilNextHour(now time.Time) time.Duration {
	y, m, d := now.Date()
	next := time.Date(y, m, d, now.Hour()+1, 0, 1, 0, now.Location())
	return min(max(next.Sub(now), time.Second), time.Hour)
}

// tick runs the schedule when it is due, or goes on with a run that ended when Gocker did.
func (s *Service) tick(ctx context.Context) {
	plan, err := s.schedule(ctx)
	if err != nil {
		logIf("schedule not read", err)
		return
	}
	if plan.empty() {
		return
	}
	var last lastRun
	if _, err := s.st.Setting(ctx, settingLastRun, &last); err != nil {
		logIf("last run not read", err)
		return
	}
	now := s.now()
	slot, what := decide(now, plan.Hour, plan.Since, last)
	switch {
	case what == run:
		last.Open = slices.Clone(plan.Apps)
		if plan.Panel { // last, so the list inside it knows the other backups of this night
			last.Open = append(last.Open, kindPanel)
		}
		last.At, last.Slot = now.UnixMilli(), slot.UnixMilli()
	case what == skip:
		last.Slot = slot.UnixMilli()
		logIf("schedule not saved", s.st.SetSetting(ctx, settingLastRun, last))
	}
	if len(last.Open) == 0 || s.take(ctx) != nil {
		return
	}
	defer s.give()
	for len(last.Open) > 0 && ctx.Err() == nil {
		next := last.Open[0]
		last.Open = last.Open[1:]
		// Written down first: what takes Gocker down must not be tried again an hour later.
		if err := s.keep(ctx, settingLastRun, last); err != nil {
			logIf("run not continued", err)
			return
		}
		if next == kindPanel && plan.Panel {
			s.daily(ctx, kindPanel, core.App{}, plan.schedule)
		} else if slices.Contains(plan.Apps, next) {
			s.dailyApp(ctx, next, plan.schedule)
		}
	}
}

func (s *Service) dailyApp(ctx context.Context, id string, plan schedule) {
	app, err := s.st.App(ctx, id)
	if err != nil {
		return // deleted since; the page no longer shows it either
	}
	vols, err := s.volumes(ctx, app)
	if err != nil {
		logIf("storage not read", err, "app", id)
		return
	}
	if len(vols) > 0 && app.CurrentID != "" { // otherwise there is nothing to copy
		s.daily(ctx, kindApp, app, plan)
	}
}

// daily makes one backup of the schedule. Old ones are only deleted after a new one worked.
func (s *Service) daily(ctx context.Context, kind string, app core.App, plan schedule) {
	r, end, err := s.begin(ctx, kind, app, "", markDaily)
	if err != nil {
		logIf("backup not started", err, "kind", kind, "app", app.ID)
		s.tellFailed(ctx, kind, app, messageOf(err), false)
		return
	}
	defer end()
	if err := s.runBackup(ctx, r, app, s.tm.stopLimit); err != nil {
		return
	}
	logIf("old backups not removed", s.prune(ctx, kind, app.ID, plan.Keep), "kind", kind, "app", app.ID)
	if plan.Try && s.trialDue(ctx, cmp.Or(app.ID, kindPanel)) {
		s.runTrial(ctx, *r, app)
	}
}

// prune keeps the newest backups that the schedule made of one target. The others were made on somebody's request, or
// before a restore, and do not count. Like in newest, the order of the rows decides and not the clock.
func (s *Service) prune(ctx context.Context, kind, appID string, keep int) error {
	all, err := s.records(ctx, `WHERE kind=? AND app_id=? AND status='done' AND created_by='' ORDER BY rowid DESC`, kind, appID)
	if err != nil || len(all) <= keep {
		return err
	}
	return s.discard(ctx, all[keep:])
}

// tidy deletes what else nobody needs any more of one target: old attempts that failed, and old copies made before a
// restore.
func (s *Service) tidy(ctx context.Context, kind, appID string) error {
	all, err := s.records(ctx, `WHERE kind=? AND app_id=? AND created_by<>? ORDER BY rowid DESC`, kind, appID, foundBy)
	if err != nil {
		return err
	}
	young := s.now().Add(-safetyAge).UnixMilli()
	var old []record
	failed, safety := 0, 0
	for _, r := range all {
		switch {
		case r.Status == statusFailed:
			if failed++; failed > maxFailed {
				old = append(old, r)
			}
		case r.Status == statusDone && r.safety():
			if safety++; safety > maxByHand || safety > minSafety && r.CreatedAt < young {
				old = append(old, r)
			}
		}
	}
	return s.discard(ctx, old)
}

// discard deletes backups with their files, except those that somebody works with. As long as the data of the app is
// half replaced all of them stay: nobody knows yet which one will be needed.
func (s *Service) discard(ctx context.Context, all []record) error {
	for _, r := range all {
		if _, broken, err := s.halfOf(ctx, r.AppID); broken || err != nil {
			return err
		}
		if s.held(r.ID) {
			continue
		}
		if err := s.removeFile(r); err != nil {
			return err
		}
		if err := s.forget(ctx, r.ID); err != nil {
			return err
		}
	}
	return nil
}

// uniq drops repeated entries and keeps the order.
func uniq(ids []string) []string {
	out := []string{}
	for _, id := range ids {
		if !slices.Contains(out, id) {
			out = append(out, id)
		}
	}
	return out
}
