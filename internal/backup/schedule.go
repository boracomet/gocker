package backup

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"maps"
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

// schedule says what is copied by itself, once a day or every few hours.
type schedule struct {
	Panel bool     `json:"panel"`
	Apps  []string `json:"apps"`
	All   bool     `json:"all"`            // every other app with stored data too, also one that is added later
	Skip  []string `json:"skip,omitempty"` // but not these
	Hour  int      `json:"hour"`           // of the local time
	Every int      `json:"every"`          // hours from one to the next, see everyHours
	Keep  int      `json:"keep"`           // newest backups per target that were made by itself
	Try   bool     `json:"try"`            // open the newest one now and then
}

// everyHours are the choices. All of them divide a day, so the times are the same on every day.
var everyHours = []int{1, 2, 3, 6, 12, wholeDay}

const wholeDay = 24

// recent is how many of the kept backups are simply the newest; the others are one for each day before. With several
// a day, half of them show the last hours and half the days before.
func (p schedule) recent(keep int) int {
	if p.Every < wholeDay {
		return max(minSafety, (keep+1)/2)
	}
	return minSafety
}

// savedSchedule remembers when it was set: turning it on at noon must not stop an app at noon because
// three o'clock is already over.
type savedSchedule struct {
	schedule
	Since int64 `json:"since"`
}

func (s *Service) schedule(ctx context.Context) (savedSchedule, error) {
	v := savedSchedule{schedule: schedule{Hour: 3, Every: wholeDay, Keep: 7, Try: true}}
	_, err := s.st.Setting(ctx, settingSchedule, &v)
	if v.Apps == nil {
		v.Apps = []string{}
	}
	if !slices.Contains(everyHours, v.Every) {
		v.Every = wholeDay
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
// skipped for that reason is not made up for later: it would move the schedule to midnight for good. With several a
// day, hour is one of the times, and what was slept through is made up for once.
func decide(now time.Time, hour, every int, since int64, last lastRun) (slot time.Time, _ decision) {
	y, m, d := now.Date()
	hour = now.Hour() - ((now.Hour()-hour)%every+every)%every // below 0 it is on the day before
	slot = time.Date(y, m, d, hour, 0, 0, 0, now.Location())
	if slot.After(now) { // an hour that summer time leaves out
		slot = time.Date(y, m, d, hour-every, 0, 0, 0, now.Location())
	}
	ly, lm, ld := time.UnixMilli(last.At).In(now.Location()).Date()
	today := ly == y && lm == m && ld == d
	if last.At > now.UnixMilli() && !today { // the clock was wrong at that time
		last = lastRun{}
	}
	switch {
	case slot.UnixMilli() <= since || slot.UnixMilli() <= last.Slot:
		return slot, wait
	case today && every == wholeDay:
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
	slot, what := decide(now, plan.Hour, plan.Every, plan.Since, last)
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
		before := last
		last = lastRun{At: now.UnixMilli(), Slot: slot.UnixMilli(), Open: slices.Clone(apps)}
		if plan.Every < wholeDay { // or nobody would ever hear of an app that does not answer
			last.Tries = before.Tries
			maps.DeleteFunc(last.Tries, func(id string, _ int) bool { return !slices.Contains(before.Later, id) })
		}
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
		slog.Warn("backup: the app cannot be reached, so its backup is tried again in an hour", "app", id, "err", err)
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
	if s.news(kindApp + app.ID) {
		s.tellFailed(ctx, kindApp, app, messageOf(e), false)
	}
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

// news tells whether people should hear that the backup of a target failed by itself. With one every hour they would
// get the same message 24 times a day, and once is enough until it works again or a day has passed.
func (s *Service) news(target string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if last, yes := s.told[target]; yes && s.now().Sub(last) < 22*time.Hour+30*time.Minute {
		return false
	}
	if s.told == nil {
		s.told = map[string]time.Time{}
	}
	s.told[target] = s.now()
	return true
}

// daily makes one backup of the schedule. Old ones are only deleted after a new one worked.
func (s *Service) daily(ctx context.Context, kind string, app core.App, plan schedule) error {
	r, end, err := s.begin(ctx, kind, app, "", markDaily)
	if err != nil {
		logIf("backup not started", err, "kind", kind, "app", app.ID)
		if s.news(kind + app.ID) {
			s.tellFailed(ctx, kind, app, messageOf(err), false)
		}
		return err
	}
	defer end()
	if err := s.runBackup(ctx, r, app, s.tm.stopLimit); err != nil {
		return err
	}
	s.mu.Lock()
	delete(s.told, kind+app.ID)
	s.mu.Unlock()
	logIf("old backups not removed", s.prune(ctx, kind, app.ID, plan), "kind", kind, "app", app.ID)
	if plan.Try && s.trialDue(ctx, cmp.Or(app.ID, kindPanel), tryEvery) {
		s.runTrial(ctx, *r, app)
	}
	return nil
}

// BeforeUpdate copies the data of an app right before it gets a newer version, and returns the ID of that backup, or ""
// when nothing is stored. The copy counts as one of the daily ones.
func (s *Service) BeforeUpdate(ctx context.Context, appID string) (string, error) {
	plan, err := s.schedule(ctx)
	if err != nil {
		return "", err
	}
	if err := s.take(ctx); err != nil {
		return "", err
	}
	defer s.give()
	app, err := s.st.App(ctx, appID)
	if err != nil {
		return "", err
	}
	err = s.daily(ctx, kindApp, app, plan.schedule)
	r, had := s.newest(ctx, appID)
	switch {
	case hasCode(err, errNothingStored.Code) && !had: // but storage that was full once and is gone now stops the update
		return "", nil
	case err != nil:
		return "", err
	case !had:
		return "", errGone
	}
	return r.ID, nil
}

// AfterUpdate puts the copy of BeforeUpdate back, because the newer version did not work.
func (s *Service) AfterUpdate(ctx context.Context, id, appID, userID string) error {
	if err := s.take(ctx); err != nil {
		return err
	}
	defer s.give()
	app, err := s.st.App(ctx, appID)
	if err != nil {
		return err
	}
	r, err := s.record(ctx, id)
	if err == nil {
		err = s.canRestore(ctx, r, app)
	}
	if err != nil {
		s.tellRestore(ctx, app, core.SeverityWarning, messageOf(err))
		return err
	}
	defer s.hold(id)()
	s.setRestoring(id)
	defer s.setRestoring("")
	return s.runRestore(ctx, r, app, userID)
}

// prune keeps the newest backups that the schedule made of one target. The others were made on somebody's request, or
// before a restore, and do not count. Like in newest, the order of the rows decides and not the clock.
func (s *Service) prune(ctx context.Context, kind, appID string, plan schedule) error {
	all, err := s.records(ctx, `WHERE kind=? AND app_id=? AND status='done' AND created_by='' ORDER BY rowid DESC`, kind, appID)
	if err != nil {
		return err
	}
	return s.discard(ctx, surplus(all, plan.Keep, plan.recent(plan.Keep), func(r record) int64 { return r.CreatedAt }))
}

// surplus picks what is too much of a list that begins with the newest, so that keep of them stay. An app can get many
// versions on one day, each with a copy made before it, and those must not push the days before out. So the newest,
// as many as recent says, come first, then the newest of every other day, and what room is left goes to the newest of the rest.
func surplus[T any](all []T, keep, recent int, made func(T) int64) (out []T) {
	if len(all) <= keep {
		return nil
	}
	stay, room := make([]bool, len(all)), keep
	take := func(want func(i int) bool) {
		for i := range all {
			if room > 0 && !stay[i] && want(i) {
				stay[i] = true
				room--
			}
		}
	}
	day := func(i int) string { return time.UnixMilli(made(all[i])).Format(time.DateOnly) }
	take(func(i int) bool { return i < recent })
	take(func(i int) bool { return day(i) != day(i-1) }) // the first ones have their place already
	take(func(int) bool { return true })
	for i, c := range all {
		if !stay[i] {
			out = append(out, c)
		}
	}
	return out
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
