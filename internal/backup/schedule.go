package backup

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"slices"
	"time"

	"github.com/boracomet/gocker/internal/core"
)

const (
	settingSchedule = "backup.schedule"
	settingLastRun  = "backup.last"

	maxKeep = 60

	moreLooks = 3 // so many hours later an app is tried again whose server did not answer
)

// schedule says what is copied every day by itself.
type schedule struct {
	Panel bool     `json:"panel"`
	Apps  []string `json:"apps"`
	All   bool     `json:"all"`            // every other app with stored data too, also one that is added later
	Skip  []string `json:"skip,omitempty"` // but not these
	Hour  int      `json:"hour"`           // of the local time
	Keep  int      `json:"keep"`           // newest backups per target that were made by itself
	Try   bool     `json:"try"`            // open the newest one now and then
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

func (p schedule) empty() bool { return !p.Panel && !p.All && len(p.Apps) == 0 }

// chosen are the apps that are copied. stored are those that may hold data.
func (p schedule) chosen(stored []core.App) []string {
	out := slices.Clone(p.Apps)
	for _, a := range stored {
		// The data of a copy for a change request is thrown away with it.
		if p.All && a.Preview.Of == "" && !slices.Contains(p.Skip, a.ID) && !slices.Contains(out, a.ID) {
			out = append(out, a.ID)
		}
	}
	return out
}

// lastRun is what the schedule did last.
type lastRun struct {
	At   int64    `json:"at"`             // when it ran
	Slot int64    `json:"slot"`           // the planned time that is dealt with
	Open []string `json:"open,omitempty"` // apps that still wait for their turn, and kindPanel

	Later []string       `json:"later,omitempty"` // to be tried again when the schedule is looked at next
	Tries map[string]int `json:"tries,omitempty"` // how often that was done
}

func (l *lastRun) again(target string) {
	if l.Tries == nil {
		l.Tries = map[string]int{}
	}
	l.Tries[target]++
	l.Later = append(l.Later, target)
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
	if what == wait && len(last.Open)+len(last.Later) == 0 {
		return
	}
	stored, err := s.storing(ctx)
	if err != nil {
		logIf("apps not read", err)
		return
	}
	apps := plan.chosen(stored)
	switch {
	case what == run:
		last = lastRun{At: now.UnixMilli(), Slot: slot.UnixMilli(), Open: slices.Clone(apps)}
		s.lookAtRest(ctx, stored, apps)
		if plan.Panel { // last, so the list inside it knows the other backups of this night
			last.Open = append(last.Open, kindPanel)
		}
	case what == skip:
		last.Slot = slot.UnixMilli()
		logIf("schedule not saved", s.st.SetSetting(ctx, settingLastRun, last))
	}
	last.Open, last.Later = append(last.Later, last.Open...), nil
	if len(last.Open) == 0 || s.take(ctx) != nil {
		return
	}
	defer s.give()
	for len(last.Open) > 0 && ctx.Err() == nil {
		next := last.Open[0]
		last.Open = last.Open[1:]
		// Written down first: what takes Gocker down must not be tried again and again.
		if err := s.keep(ctx, settingLastRun, last); err != nil {
			logIf("run not continued", err)
			return
		}
		if next == kindPanel && plan.Panel {
			_ = s.daily(ctx, kindPanel, core.App{}, plan.schedule) // it has told people itself
		} else if slices.Contains(apps, next) && !s.dailyApp(ctx, next, plan.schedule, last.Tries[next] >= moreLooks) {
			last.again(next)
			logIf("another try not planned", s.keep(ctx, settingLastRun, last))
		}
	}
}

// dailyApp makes the backup of one app. It returns false when the app cannot be reached now and a later hour is worth
// a try. When it was the last one, people hear of it.
func (s *Service) dailyApp(ctx context.Context, id string, plan schedule, last bool) bool {
	app, err := s.st.App(ctx, id)
	if err != nil || app.CurrentID == "" {
		return true // deleted since, or it never ran and there is nothing to copy
	}
	vols, err := s.reach(ctx, app)
	switch {
	case ctx.Err() != nil:
		return false
	case err != nil && !last:
		slog.Warn("backup: the app cannot be reached, so its daily backup is tried again in an hour", "app", id, "err", err)
		return false
	case err != nil:
		s.missed(ctx, app, err)
	case len(vols) == 0:
		s.holdsNothing(ctx, id, true)
	default:
		s.holdsNothing(ctx, id, false)
		_ = s.daily(ctx, kindApp, app, plan)
	}
	return true
}

// reach returns the storage of an app, but only when its data can be read right now.
func (s *Service) reach(ctx context.Context, app core.App) ([]core.Volume, error) {
	if app.Driver != core.DriverCompose { // known without asking anybody
		if vols, err := s.volumes(ctx, app); err != nil || len(vols) == 0 {
			return nil, err
		}
	}
	d, err := s.driver(app)
	if err != nil {
		return nil, err
	}
	if st := d.Status(ctx); !st.Available {
		return nil, core.Unavailable("no_answer", st.Problem)
	}
	return s.volumes(ctx, app)
}

// missed leaves an entry for a backup that could not even begin, and tells people.
func (s *Service) missed(ctx context.Context, app core.App, why error) {
	var e error = errNoAnswer
	if known := (*core.Error)(nil); errors.As(why, &known) {
		e = explain(errNoAnswer, known.Message)
	}
	r, end, err := s.begin(ctx, kindApp, app, "", markDaily)
	if err != nil {
		logIf("missed backup not written down", err, "app", app.ID)
	} else {
		defer end()
		_ = s.finish(ctx, r, errors.Join(e, why))
		logIf("old entries not removed", s.tidy(ctx, kindApp, app.ID), "app", app.ID)
	}
	s.tellFailed(ctx, kindApp, app, messageOf(e), false)
}

// holdsNothing remembers which apps turned out to store nothing, so nobody is warned that they are in no backup.
func (s *Service) holdsNothing(ctx context.Context, id string, nothing bool) {
	var was bool
	_, err := s.st.Setting(ctx, settingNothing+id, &was)
	switch {
	case err != nil || was == nothing:
	case nothing:
		err = s.st.SetSetting(ctx, settingNothing+id, true)
	default:
		err = s.drop(ctx, settingNothing+id)
	}
	logIf("note about empty storage not saved", err, "app", id)
}

// lookAtRest finds out which projects of several containers that nobody chose store something at all.
func (s *Service) lookAtRest(ctx context.Context, stored []core.App, chosen []string) {
	for _, a := range stored {
		if a.Driver != core.DriverCompose || a.CurrentID == "" || a.Preview.Of != "" || slices.Contains(chosen, a.ID) {
			continue
		}
		if vols, err := s.volumes(ctx, a); err == nil {
			s.holdsNothing(ctx, a.ID, len(vols) == 0)
		}
	}
}

// storing returns the apps that may hold data. What a project of several containers stores is only known where it runs.
func (s *Service) storing(ctx context.Context) ([]core.App, error) {
	rows, err := s.st.DB.QueryContext(ctx, `SELECT app_id FROM app_volumes UNION SELECT id FROM apps WHERE driver='compose'`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	with := map[string]bool{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		with[id] = true
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	all, err := s.st.Apps(ctx)
	return slices.DeleteFunc(all, func(a core.App) bool { return !with[a.ID] }), err
}

// interruptedDaily plans a backup of the schedule once more that ended because Gocker did. Only once: it may be the
// reason why Gocker ended.
func (s *Service) interruptedDaily(ctx context.Context, r record) (again bool) {
	if _, mark, _ := nameParts(r.File); mark != markDaily || r.CreatedBy != "" {
		return false
	}
	plan, err := s.schedule(ctx)
	if err != nil {
		return false
	}
	var last lastRun
	if _, err := s.st.Setting(ctx, settingLastRun, &last); err != nil {
		return false
	}
	target := cmp.Or(r.AppID, kindPanel)
	stored, err := s.storing(ctx)
	if err != nil || last.Tries[target] > 0 || target == kindPanel && !plan.Panel || target != kindPanel && !slices.Contains(plan.chosen(stored), target) {
		return false
	}
	last.again(target)
	return s.keep(ctx, settingLastRun, last) == nil
}

// daily makes one backup of the schedule. Old ones are only deleted after a new one worked.
func (s *Service) daily(ctx context.Context, kind string, app core.App, plan schedule) error {
	r, end, err := s.begin(ctx, kind, app, "", markDaily)
	if err != nil {
		logIf("backup not started", err, "kind", kind, "app", app.ID)
		s.tellFailed(ctx, kind, app, messageOf(err), false)
		return err
	}
	defer end()
	if err := s.runBackup(ctx, r, app, s.tm.stopLimit); err != nil {
		return err
	}
	logIf("old backups not removed", s.prune(ctx, kind, app.ID, plan.Keep), "kind", kind, "app", app.ID)
	if plan.Try && s.trialDue(ctx, cmp.Or(app.ID, kindPanel), tryEvery) {
		s.runTrial(ctx, *r, app)
	}
	return nil
}

// BeforeUpdate copies the data of an app right before Gocker gives it a newer version by itself. The copy counts as one
// of the daily ones, so older ones make room for it.
func (s *Service) BeforeUpdate(ctx context.Context, appID string) error {
	plan, err := s.schedule(ctx)
	if err != nil {
		return err
	}
	if err := s.take(ctx); err != nil {
		return err
	}
	defer s.give()
	app, err := s.st.App(ctx, appID)
	if err != nil {
		return err
	}
	err = s.daily(ctx, kindApp, app, plan.schedule)
	if hasCode(err, errNothingStored.Code) {
		if _, had := s.newest(ctx, appID); !had { // but storage that was full once and is gone now stops the update
			return nil
		}
	}
	return err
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
