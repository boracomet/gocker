package deploy

import (
	"context"
	"log/slog"
	"math"
	"slices"
	"time"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/metrics"
)

// People can choose between which numbers the copies of an app may be. Then Gocker starts one more when they are busy
// for some minutes, and takes one away when the others would do for longer. It goes by the figures that are collected
// once a minute anyway. One step at a time, and rather too late than back and forth.

const (
	busyShare   = 75.0 // percent of what they may use
	quietShare  = 50.0
	growAfter   = 2 * time.Minute // seen in three figures in a row
	shrinkAfter = 10 * time.Minute
	loadFresh   = 3 * time.Minute // older figures, or such a gap between two, say nothing
	roomAgain   = 24 * time.Hour  // before people are told again that the machine is full
)

var (
	errLoadMost = core.Bad("copiesMax", "bad_copies", core.Tf(
		"The largest number of copies must be at least the smallest and at most %d. Write 0 to always run the same number.",
		"En yüksek kopya sayısı en düşükten az, %d sayısından çok olamaz. Hep aynı sayıda çalışsın istiyorsanız 0 yazın.", maxCopies))
	errLoadSpread = core.Bad("copiesMax", "copies_not_possible", core.T(
		"Copies by load only work on one machine. This app runs on several, and each of them has its own load. Choose a fixed number of copies, or take the app off the other machines first.",
		"Yüke göre kopya yalnızca tek makinede olur. Bu uygulama birkaç makinede çalışıyor ve her birinin yükü ayrı. Sabit bir kopya sayısı seçin ya da önce uygulamayı öteki makinelerden kaldırın."))
)

// onOne is how many copies an app should have on each machine, by its settings and its load.
func onOne(a core.App) int {
	if a.CopiesMax == 0 {
		return min(a.Copies, maxCopies)
	}
	return min(max(a.CopiesNow, a.Copies), a.CopiesMax, maxCopies)
}

// load is what a lane remembers about how busy its app is. Guarded by Service.mu.
type load struct {
	at          int64     // of the newest figures, in milliseconds
	cpu, memory float64   // percent of what the copies may use, less than 0 = not known or no limit
	whole       bool      // they take most of the machine's processor: one more would only share it
	busy, quiet time.Time // since when, zero = not

	byMemory bool      // the last one was started because of memory
	full     time.Time // when people were told that the machine has no room
	noRoom   bool
	blind    bool // nobody knows how much memory is free
	changed  time.Time
	why      core.Text // of the last change
}

func (l *load) begin() { l.busy, l.quiet = time.Time{}, time.Time{} }

// forget is for the moments that say nothing about the usual load.
func (l *load) forget() {
	l.begin()
	l.cpu, l.memory, l.noRoom, l.blind, l.whole = -1, -1, false, false, false
}

// follow takes new figures of n copies and returns the number there should be. on is their machine.
func (l *load) follow(app core.App, u metrics.AppUsage, n int, on core.MachineState) int {
	at := time.UnixMilli(u.At)
	if at.Sub(time.UnixMilli(l.at)).Abs() > loadFresh {
		l.begin()
	}
	l.at = u.At
	l.cpu, l.memory = -1, -1
	cpuLeft, memoryLeft := -1.0, -1.0
	one := float64(app.CPUMilli) / 10 // percent of a core, as the figures
	if one == 0 && on.Cores > 0 {
		one = 100 // many programs use no more than one core, however many there are
	}
	if one > 0 {
		l.cpu, cpuLeft = u.CPUPercent/float64(n)/one*100, u.CPUPercent/float64(n-1)/one*100
	}
	l.whole = l.cpu > busyShare && on.Cores > 0 && u.CPUPercent/float64(on.Cores) > busyShare
	if u.MemoryLimit > 0 {
		l.memory = float64(u.MemoryBytes) / float64(u.MemoryLimit) * 100
		// Most memory belongs to a copy and not to its work, so the others stay about where they are. Once memory was the
		// reason to grow, that is not certain, and they have to have room for all of it.
		if memoryLeft = l.memory; l.byMemory {
			memoryLeft *= float64(n) / float64(n-1)
		}
	}
	if l.cpu < 0 {
		l.begin() // the memory alone does not tell whether an app is quiet
		return n
	}
	since(&l.busy, l.cpu > busyShare && !l.whole || l.memory > busyShare, at)
	since(&l.quiet, n > app.Copies && cpuLeft < quietShare && memoryLeft < quietShare, at)
	if l.busy.IsZero() || n >= app.CopiesMax {
		l.noRoom, l.blind = false, false
	}
	switch {
	case !l.busy.IsZero() && at.Sub(l.busy) >= growAfter && n < app.CopiesMax:
		return n + 1
	case !l.quiet.IsZero() && at.Sub(l.quiet) >= shrinkAfter:
		return n - 1
	}
	return n
}

func since(from *time.Time, is bool, at time.Time) {
	if !is {
		*from = time.Time{}
	} else if from.IsZero() {
		*from = at
	}
}

// fits tells whether a machine has memory for one more copy. known is false when that was not measured.
func fits(u metrics.AppUsage, n int, on core.MachineState) (ok, known bool) {
	if on.MemTotal == 0 {
		return false, false
	}
	one := max(u.MemoryBytes, u.MemoryLimit) / uint64(n)
	return on.MemUsed+one+on.MemTotal/20 <= on.MemTotal, true
}

// weigh looks at the apps whose copies follow their load. It does nothing while there are none.
func (s *Service) weigh(ctx context.Context, apps []core.App, trials map[string]place) {
	if s.Usage == nil || s.Machine == nil || !slices.ContainsFunc(apps, func(a core.App) bool { return a.CopiesMax > 0 }) {
		return
	}
	usage, now := s.Usage(), s.now()
	for _, a := range apps {
		if a.CopiesMax == 0 {
			continue
		}
		var u metrics.AppUsage // none counts as very old
		if i := slices.IndexFunc(usage, func(u metrics.AppUsage) bool { return u.AppID == a.ID }); i >= 0 {
			u = usage[i]
		}
		s.mu.Lock()
		l := s.laneLocked(a.ID)
		if l.load == nil {
			l.load = &load{cpu: -1, memory: -1}
		}
		still := s.calmLocked(l, a) && trials[a.ID].id == ""
		fresh := now.Sub(time.UnixMilli(u.At)) <= loadFresh
		if !still || !fresh {
			l.load.forget()
		}
		news := still && fresh && u.At != l.load.at
		s.mu.Unlock()
		if news {
			s.weighOne(ctx, l, a, u)
		}
	}
}

// calmLocked tells whether nothing is being done to an app and all its copies work. Service.mu must be held.
func (s *Service) calmLocked(l *lane, a core.App) bool {
	if s.shut(l) != nil || l.running != nil || l.waiting != nil || l.fixing || len(l.sem) > 0 || len(l.runs) > 0 {
		return false
	}
	return a.CurrentID != "" && a.Desired == core.StateRunning && l.up && l.copies.single != a.CurrentID && 1+len(l.copies.run) == onEach(a)
}

func (s *Service) weighOne(ctx context.Context, l *lane, a core.App, u metrics.AppUsage) {
	n, on := onEach(a), s.Machine(a.ServerID)
	s.mu.Lock()
	w := l.load
	if w == nil || !s.calmLocked(l, a) {
		s.mu.Unlock()
		return
	}
	if u.Instances != n { // one was not measured, or an old one is still finishing its requests
		w.at = u.At
		w.forget()
		s.mu.Unlock()
		return
	}
	next := w.follow(a, u, n, on)
	action, why := "app.copies", core.Text{}
	switch {
	case next > n:
		ok, known := fits(u, n, on)
		if !ok {
			next = n
		}
		w.noRoom, w.blind = known && !ok, !known
		if w.noRoom && s.now().Sub(w.full) >= roomAgain {
			w.full, action = s.now(), "app.copies_full"
		}
		why = grownText(a, w)
	case next < n:
		why = core.T("A copy was taken away, because the others can do the work.", "Bir kopya kaldırıldı, çünkü işe kalanlar yetiyor.")
	}
	cpu, memory := math.Round(w.cpu), math.Round(w.memory)
	s.mu.Unlock()
	detail := map[string]any{"name": a.Name, "from": n, "to": next}
	if action == "app.copies_full" {
		detail["to"] = n + 1
	} else if next == n {
		return
	}
	if cpu >= 0 {
		detail["cpu"] = cpu
	}
	if memory >= 0 {
		detail["memory"] = memory
	}
	if next != n {
		if ok, err := s.st.SetCopiesNow(ctx, a, next); err != nil || !ok { // not ok: somebody just changed the settings
			if err != nil && ctx.Err() == nil {
				slog.Error("number of copies not changed", "app", a.ID, "err", err)
			}
			return
		}
		s.mu.Lock()
		w.begin()
		w.changed, w.why, w.full = s.now(), why, time.Time{}
		if next > n {
			w.byMemory = w.memory > busyShare
		}
		s.mu.Unlock()
		s.checkSoon()
	}
	s.o.Audit.Record(ctx, nil, action, "app", a.ID, detail)
	if app, err := s.st.App(ctx, a.ID); err == nil {
		s.tellNow(ctx, app, nil)
	}
}

func grownText(a core.App, l *load) core.Text {
	switch {
	case l.cpu <= busyShare || l.whole:
		return core.Tf("A copy was added, because they used %d%% of their memory limit.", "Bir kopya eklendi, çünkü bellek sınırlarının %%%d kadarını kullanıyorlardı.", int(math.Round(l.memory)))
	case a.CPUMilli > 0:
		return core.Tf("A copy was added, because they used %d%% of their processor limit.", "Bir kopya eklendi, çünkü işlemci sınırlarının %%%d kadarını kullanıyorlardı.", int(math.Round(l.cpu)))
	}
	return core.Tf("A copy was added, because each used %d%% of a processor core.", "Bir kopya eklendi, çünkü her biri bir işlemci çekirdeğinin %%%d kadarını kullanıyordu.", int(math.Round(l.cpu)))
}

// loadView is what the page shows about the copies of an app that follow its load.
type loadView struct {
	Now     int       `json:"now"`     // how many should run at the moment
	CPU     int       `json:"cpu"`     // percent of the limit, or of one core without one; -1 = not measured
	Memory  int       `json:"memory"`  // percent of the limit; -1 = not measured or no limit
	Changed int64     `json:"changed"` // when the number changed last, 0 = not since Gocker started
	Why     core.Text `json:"why"`     // the reason for that
	State   core.Text `json:"state"`   // how it looks now
}

func (s *Service) loadOf(a core.App) *loadView {
	if a.CopiesMax == 0 {
		return nil
	}
	v := &loadView{Now: onOne(a), CPU: -1, Memory: -1}
	s.mu.Lock()
	defer s.mu.Unlock()
	var w *load
	if l := s.lanes[a.ID]; l != nil {
		w = l.load
	}
	if w != nil && w.cpu >= 0 {
		v.CPU = int(math.Round(w.cpu))
	}
	if w != nil && w.memory >= 0 {
		v.Memory = int(math.Round(w.memory))
	}
	if w != nil && !w.changed.IsZero() {
		v.Changed, v.Why = w.changed.UnixMilli(), w.why
	}
	switch {
	case a.CurrentID == "" || a.Desired != core.StateRunning:
	case v.CPU < 0:
		v.State = core.T("The load is not measured at the moment, so the number stays as it is.", "Yük şu anda ölçülemiyor, bu yüzden sayı olduğu gibi kalıyor.")
	case w.noRoom:
		v.State = core.T("One more copy is needed, but the machine does not have enough free memory for it.", "Bir kopya daha gerekiyor, ama makinede bunun için yeterli boş bellek yok.")
	case w.blind:
		v.State = core.T("One more copy is needed, but how much memory is free on the machine is not known. So none is added.", "Bir kopya daha gerekiyor, ama makinede ne kadar boş bellek olduğu bilinmiyor. Bu yüzden eklenmiyor.")
	case !w.busy.IsZero() && v.Now >= a.CopiesMax:
		v.State = core.T("They are busy, but this is the largest number you allow.", "Yoğunlar, ama izin verdiğiniz en yüksek sayı bu.")
	case !w.busy.IsZero():
		v.State = core.T("They are busy. If that goes on, one more starts.", "Yoğunlar. Böyle sürerse bir kopya daha başlar.")
	case w.whole && v.Now < a.CopiesMax:
		v.State = core.T("They already use most of the machine's processor. One more copy would not help, so none is added.", "Makine işlemcisinin çoğunu zaten kullanıyorlar. Bir kopya daha işe yaramaz, bu yüzden eklenmiyor.")
	case !w.quiet.IsZero():
		v.State = core.T("They are quiet. If that goes on, one of them is taken away.", "Sakinler. Böyle sürerse biri kaldırılır.")
	default:
		v.State = core.T("That is as many as are needed now.", "Şu anda gereken sayı bu.")
	}
	return v
}

// forgetLoad begins anew, because the settings were changed.
func (s *Service) forgetLoad(appID string) {
	s.mu.Lock()
	s.laneLocked(appID).load = nil
	s.mu.Unlock()
}
