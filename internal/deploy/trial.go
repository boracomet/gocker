package deploy

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"log/slog"
	"net/netip"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/httpx"
	"github.com/boracomet/gocker/internal/store"
)

// A new version can run beside the live one for a part of the visitors: those with the link, those from chosen
// addresses, and as many of the others as a person decides. While it does, every newer version takes its place, so that
// nothing reaches everybody before somebody says so. It ends when it is opened for everybody or taken back, when an
// older version is brought back, or by itself when it keeps stopping.

const maxSources = 50 // addresses that always get the version on trial

var (
	errNoTrial = core.Conflict("no_trial", core.T(
		"No version is on trial. Perhaps somebody ended it a moment ago.",
		"Denenen bir sürüm yok. Belki biri az önce denemeyi bitirdi."))
	errTrialNoPages = core.Conflict("trial_not_possible", core.T(
		"Only an app that visitors open can be tried with some of them. This one has no address.",
		"Yalnızca ziyaretçilerin açtığı bir uygulama bir kısmıyla denenebilir. Bunun adresi yok."))
	errTrialCompose = core.Conflict("trial_not_possible", core.T(
		"An app with several containers cannot run twice at the same time, so its new version cannot be tried first.",
		"Birkaç konteynerli bir uygulama aynı anda iki kez çalışamaz, bu yüzden yeni sürümü önce denenemez."))
	errTrialServer = core.Conflict("trial_not_possible", core.T(
		"Trying a new version with some visitors only works for apps on the panel's own machine so far.",
		"Yeni sürümü ziyaretçilerin bir kısmıyla denemek şimdilik yalnızca panelin kendi makinesindeki uygulamalarda olur."))
	errTrialData = core.Conflict("trial_not_possible", core.T(
		"This app stores data in its own folders. Two versions writing there at the same time would damage it, so the new version cannot be tried first.",
		"Bu uygulama kendi klasörlerinde veri saklıyor. Oraya aynı anda yazan iki sürüm verilere zarar verir, bu yüzden yeni sürüm önce denenemez."))
	errTrialStopped = core.Conflict("app_stopped", core.T(
		"This app is stopped. Start it first.", "Bu uygulama durdurulmuş. Önce başlatın."))
	errTrialDown = core.Conflict("trial_down", core.T(
		"The version on trial does not answer right now, so it was not opened for everybody. The live version stays.",
		"Denenen sürüm şu anda yanıt vermiyor, bu yüzden herkese açılmadı. Yayındaki sürüm yerinde kaldı."))
	errMoveTrial = core.Conflict("on_trial", core.T(
		"A new version of this app is on trial. Open it for everybody or take it back, then move the app.",
		"Bu uygulamanın yeni bir sürümü deneniyor. Onu herkese açın ya da geri alın, sonra uygulamayı taşıyın."))
	errPercent = core.Bad("percent", "bad_percent", core.T("Choose a number from 0 to 100.", "0 ile 100 arasında bir sayı seçin."))
)

var (
	textTakenBack   = core.T("It was on trial and was taken back.", "Denendi ve geri alındı.")
	textTrialNewer  = core.T("It was on trial until a newer version took its place.", "Yerine daha yeni bir sürüm gelene kadar denendi.")
	textTrialPassed = core.T("It was on trial until another version went live for everybody.", "Başka bir sürüm herkese açılana kadar denendi.")
	textTrialCrash  = core.T("It was on trial and was taken back by itself, because it kept stopping.", "Denendi, ama sürekli kapandığı için kendiliğinden geri alındı.")
	textTrialData   = core.T("It was on trial and was taken back by itself, because the app stores data now and two versions must not write there at the same time.",
		"Denendi, ama uygulama artık veri sakladığı ve iki sürüm oraya aynı anda yazamayacağı için kendiliğinden geri alındı.")
)

// onTrial returns the version of an app that is on trial, nil when there is none.
func (s *Service) onTrial(ctx context.Context, appID string) (*store.Trial, core.Deployment, error) {
	all, err := s.st.Trials(ctx, appID)
	t, ok := all[appID]
	if err != nil || !ok {
		return nil, core.Deployment{}, err
	}
	d, err := s.st.Deployment(ctx, t.DeploymentID)
	return &t, d, err
}

// mayTry tells why an app cannot run two versions side by side. A deployment looks once more, also into the image.
func (s *Service) mayTry(ctx context.Context, app core.App) error {
	switch {
	case !app.Web || app.Port == 0:
		return errTrialNoPages
	case app.Driver == core.DriverCompose:
		return errTrialCompose
	case app.ServerID != "":
		return errTrialServer
	case app.CurrentID == "":
		return errNotDeployed
	case app.Desired != core.StateRunning:
		return errTrialStopped
	}
	vols, err := s.st.Volumes(ctx, app.ID)
	if err == nil && len(vols) > 0 {
		return errTrialData
	}
	return err
}

// beside starts the new version next to the live one and leaves it there.
func (r *rollout) beside(ctx context.Context) error {
	if err := r.s.mayTry(ctx, r.app); err != nil {
		return err
	}
	if r.data { // the image itself asks for a place to store data
		return errTrialData
	}
	inst, err := r.start(ctx)
	if err != nil {
		return err
	}
	if err := r.s.commit(r.job); err != nil {
		r.discard(ctx, inst.ID)
		return err
	}
	ctx = context.WithoutCancel(ctx)
	before, old, err := r.s.onTrial(ctx, r.app.ID)
	if err == nil {
		err = r.s.addLiveSecrets(ctx, r.app.ID, r.env) // the live log hides the secrets of both
	}
	if err != nil {
		r.discard(ctx, inst.ID)
		return err
	}
	// Said before the status changes: a browser that watches stops reading then.
	if before == nil {
		r.say(core.T("It works and runs beside the live version now. Only people with the link get it until you decide more.",
			"Çalışıyor ve artık yayındaki sürümün yanında. Siz fazlasına karar verene kadar yalnızca bağlantıyı bilenler görür."))
	} else {
		r.say(core.T("It works. Whoever got the version on trial gets this one now.", "Çalışıyor. Denenen sürümü görenler artık bunu görüyor."))
	}
	r.d.Status, r.d.Error, r.d.FinishedAt = core.DeployTrial, core.Text{}, core.Now()
	err = r.s.st.Tx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `UPDATE deployments SET status=?, artifact=?, instance_id=?, instance_addr=?, error='{}', finished_at=? WHERE id=?`,
			r.d.Status, r.d.Artifact, inst.ID, inst.Addr, r.d.FinishedAt, r.d.ID); err != nil {
			return err
		}
		if before != nil {
			if err := leaveTrial(ctx, tx, old.ID, textTrialNewer); err != nil {
				return err
			}
		}
		return r.s.st.SetTrial(ctx, tx, store.Trial{AppID: r.app.ID, DeploymentID: r.d.ID, Key: rand.Text(), StartedAt: r.d.FinishedAt})
	})
	if err != nil {
		r.discard(ctx, inst.ID)
		return err
	}
	r.s.mu.Lock()
	r.lane.second, r.lane.w2 = inst.Addr, watching(inst, r.s.now())
	r.s.mu.Unlock()
	r.s.applyRoutes(ctx)
	if before != nil && old.InstanceID != "" {
		r.s.retire(r.drv, old.InstanceID)
	}
	return nil
}

// leaveTrial writes down why a version is no longer on trial.
func leaveTrial(ctx context.Context, tx *sql.Tx, deploymentID string, why core.Text) error {
	_, err := tx.ExecContext(ctx, `UPDATE deployments SET status=?, error=? WHERE id=? AND status=?`, core.DeployCanceled, why.JSON(), deploymentID, core.DeployTrial)
	return err
}

// endTrial takes the version on trial away: its visitors get the live one again. The lane must be held.
func (s *Service) endTrial(ctx context.Context, drv core.Driver, d core.Deployment, why core.Text) error {
	ctx = context.WithoutCancel(ctx)
	err := s.st.Tx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM app_trials WHERE app_id=?`, d.AppID); err != nil {
			return err
		}
		return leaveTrial(ctx, tx, d.ID, why)
	})
	if err != nil {
		return err
	}
	s.mu.Lock()
	l := s.laneLocked(d.AppID)
	l.second, l.w2 = "", watch{}
	s.mu.Unlock()
	s.applyRoutes(ctx)
	if drv != nil && d.InstanceID != "" {
		s.retire(drv, d.InstanceID)
	}
	return nil
}

// makeLive writes down that a version is the live one from now on. It returns the version that was on trial and is
// not any more, if there was another one; its instance still runs. The lane must be held.
func (s *Service) makeLive(ctx context.Context, d core.Deployment, more ...func(*sql.Tx) error) (left *core.Deployment, err error) {
	t, old, err := s.onTrial(ctx, d.AppID)
	if err != nil {
		return nil, err
	}
	if t != nil && old.ID != d.ID {
		left = &old
	}
	err = s.st.Tx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `UPDATE deployments SET status=? WHERE app_id=? AND status=? AND id<>?`,
			core.DeployReplaced, d.AppID, core.DeployLive, d.ID); err != nil {
			return err
		}
		if left != nil {
			if err := leaveTrial(ctx, tx, left.ID, textTrialPassed); err != nil {
				return err
			}
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM app_trials WHERE app_id=?`, d.AppID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE deployments SET status=?, artifact=?, instance_id=?, instance_addr=?, error='{}', finished_at=?, server_id=? WHERE id=?`,
			core.DeployLive, d.Artifact, d.InstanceID, d.InstanceAddr, d.FinishedAt, d.ServerID, d.ID); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `UPDATE apps SET current_id=?, desired=?, asleep_at=0, updated_at=?, server_id=? WHERE id=?`, d.ID, core.StateRunning, core.Now(), d.ServerID, d.AppID)
		for _, do := range more {
			err = errors.Join(err, do(tx))
		}
		return err
	})
	if err == nil {
		if err := s.keepSettings(ctx, d); err != nil { // the version is live all the same
			slog.Error("settings from gocker.yaml not kept", "app", d.AppID, "deployment", d.ID, "err", err)
		}
	}
	return left, err
}

// OpenTrial gives the version on trial to everybody. It already runs, so nobody waits.
func (s *Service) OpenTrial(ctx context.Context, appID string) (d core.Deployment, err error) {
	err = s.change(ctx, appID, func(ctx context.Context, drv core.Driver, app core.App, cur *core.Deployment) error {
		t, next, err := s.onTrial(ctx, app.ID)
		switch {
		case err != nil:
			return err
		case t == nil:
			return errNoTrial
		case app.Desired != core.StateRunning:
			return errTrialStopped
		}
		look, cancel := context.WithTimeout(ctx, 15*time.Second)
		inst, err := s.waitHealthy(look, drv, app, s.hostOf(ctx, app), core.Instance{ID: next.InstanceID, Addr: next.InstanceAddr, Restarts: s.restartsOfTrial(app.ID)})
		cancel()
		if err != nil {
			return errTrialDown.With(err)
		}
		old := *cur
		next.Status, next.Error, next.InstanceAddr = core.DeployLive, core.Text{}, inst.Addr // it was finished when the trial began
		if _, err := s.makeLive(ctx, next); err != nil {
			return err
		}
		*cur, d = next, next
		s.mu.Lock()
		l := s.laneLocked(app.ID)
		l.w, l.w2, l.second = l.w2, watch{}, ""
		s.mu.Unlock()
		copies, away := s.setCopies(app.ID, nil), s.setAway(app.ID, nil) // those of the new version follow at once
		s.point(ctx, app.ID, inst)
		if old.InstanceID != "" {
			s.retire(drv, old.InstanceID)
		}
		for _, c := range copies {
			s.retire(drv, c.ID)
		}
		s.retireAway(app, away)
		if app.Several() || len(app.Others()) > 0 {
			defer s.checkSoon()
		}
		return nil
	})
	if err != nil {
		return d, err
	}
	bg := context.WithoutCancel(ctx)
	if app, err := s.st.App(bg, appID); err == nil {
		s.notifyDeployment(bg, app, d)
		if drv := s.o.Drivers.Get(app.Place()); drv != nil {
			s.spawn(func() { s.prune(drv, app.ID, app.ServerID) })
		}
	}
	return d, nil
}

func (s *Service) restartsOfTrial(appID string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.laneLocked(appID).w2.restarts
}

// TakeBack ends the trial. It does not wait for a newer version that is still being built: whoever wants the old state
// back wants it now. That one then begins a trial of its own, for people with its link only.
func (s *Service) TakeBack(ctx context.Context, appID string) (d core.Deployment, err error) {
	app, err := s.st.App(ctx, appID)
	if err != nil {
		return d, err
	}
	l := s.lane(appID)
	wait, stop := context.WithTimeout(ctx, 10*time.Second)
	defer stop()
	if err := s.acquire(wait, l); err != nil {
		return d, errBusy.With(err)
	}
	defer s.release(l)
	t, d, err := s.onTrial(ctx, appID)
	if err != nil {
		return d, err
	}
	if t == nil {
		return d, errNoTrial
	}
	if err := s.endTrial(ctx, s.o.Drivers.Get(app.Place()), d, textTakenBack); err != nil {
		return d, err
	}
	d.Status, d.Error = core.DeployCanceled, textTakenBack
	s.tellNow(context.WithoutCancel(ctx), app, &d)
	return d, nil
}

// ShareTrial decides who gets the version on trial. It works at any moment, also while a newer one is being built.
func (s *Service) ShareTrial(ctx context.Context, appID string, percent int, from []netip.Prefix) error {
	if percent < 0 || percent > 100 {
		return errPercent
	}
	err := s.st.ShareTrial(ctx, appID, percent, from)
	if errors.Is(err, core.ErrNotFound) {
		return errNoTrial
	}
	if err == nil {
		s.applyRoutes(ctx)
	}
	return err
}

// secondRepair is what the version on trial needs.
type secondRepair struct {
	start    bool
	hopeless bool           // it keeps stopping
	moved    *core.Instance // runs somewhere else than the database says
	exitCode int
}

// startTrial runs the version on trial again. It returns errTrialData when that is not allowed any more, because the
// app stores data by now. The lane must be held.
func (s *Service) startTrial(ctx context.Context, drv core.Driver, app core.App, d *core.Deployment) error {
	vols, err := s.st.Volumes(ctx, app.ID)
	if err != nil {
		return err
	}
	if s.keepsData(ctx, drv, app.ID, d.Artifact, vols) {
		return errTrialData
	}
	inst, err := s.find(ctx, drv, d.InstanceID)
	if err != nil {
		return err
	}
	if inst == nil || !inst.Running {
		again, err := s.revive(ctx, drv, app, d, vols)
		if err != nil {
			return err
		}
		inst = &again
	}
	s.remember(ctx, d, *inst)
	s.mu.Lock()
	l := s.laneLocked(app.ID)
	l.second = inst.Addr
	l.w2.instance, l.w2.restarts, l.w2.up, l.w2.since = inst.ID, inst.Restarts, true, s.now()
	s.mu.Unlock()
	s.applyRoutes(ctx)
	return nil
}

// hideTrial sends nobody to the version on trial until it runs again. The caller hands out the new routes.
func (s *Service) hideTrial(appID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	l := s.laneLocked(appID)
	l.second, l.w2 = "", watch{}
}

// mendTrial keeps the version on trial running, or takes it back when that makes no sense.
func (s *Service) mendTrial(ctx context.Context, r *repair) {
	if r.second == (secondRepair{}) {
		return
	}
	t, d, err := s.onTrial(ctx, r.app.ID)
	if err != nil || t == nil {
		return
	}
	var why core.Text
	switch {
	case r.second.moved != nil:
		s.remember(ctx, &d, *r.second.moved)
		return
	case r.second.hopeless:
		why = textTrialCrash
	default:
		err := s.startTrial(ctx, r.drv, r.app, &d)
		if err == nil {
			return
		}
		if errors.Is(err, errTrialData) {
			why = textTrialData
			break
		}
		slog.Warn("version on trial not started again", "app", r.app.ID, "err", err)
		if _, lerr := s.list(ctx, r.drv); lerr != nil {
			return // the driver went away in between
		}
		s.mu.Lock()
		w := &s.laneLocked(r.app.ID).w2
		w.die(s.now(), 1, r.second.exitCode)
		hopeless := w.crashed
		s.mu.Unlock()
		if !hopeless {
			return
		}
		why = textTrialCrash
	}
	if err := s.endTrial(ctx, r.drv, d, why); err != nil {
		slog.Error("trial not ended, trying again later", "app", r.app.ID, "err", err)
		return
	}
	d.Status, d.Error = core.DeployCanceled, why
	s.tellNow(ctx, r.app, &d)
	s.o.Notify.Notify(ctx, core.Event{
		Kind: core.EventDeployFailed, Severity: core.SeverityWarning, AppID: r.app.ID, Link: "/apps/" + r.app.ID,
		Title: core.Tf("%s: version #%d was taken back", "%s: #%d numaralı sürüm geri alındı", r.app.Name, d.Number), Body: why,
	})
}

// TrialView is what the panel shows of a trial.
type TrialView struct {
	Version   *core.Deployment `json:"version"`
	Percent   int              `json:"percent"`
	From      []string         `json:"from"`
	Key       string           `json:"key"` // the end of the link, "" for people who may only look
	StartedAt int64            `json:"startedAt"`
	Running   bool             `json:"running"`
}

func (s *Service) trialView(ctx context.Context, t store.Trial, level core.Level) (*TrialView, error) {
	d, err := s.st.Deployment(ctx, t.DeploymentID)
	if errors.Is(err, core.ErrNotFound) {
		return nil, nil // it ended in this very moment
	}
	if err != nil {
		return nil, err
	}
	v := &TrialView{Version: &d, Percent: t.Percent, From: []string{}, StartedAt: t.StartedAt}
	for _, p := range t.From {
		if p.IsSingleIP() {
			v.From = append(v.From, p.Addr().String())
		} else {
			v.From = append(v.From, p.String())
		}
	}
	if level >= core.LevelUse {
		v.Key = t.Key
	}
	s.mu.Lock()
	v.Running = s.laneLocked(t.AppID).second != ""
	s.mu.Unlock()
	return v, nil
}

func (s *Service) patchTrial(c *gin.Context) {
	app, p, ok := s.app(c, core.LevelUse)
	if !ok {
		return
	}
	var b struct {
		Percent  *int      `json:"percent"`
		From     *[]string `json:"from"`
		InFreeze bool      `json:"inFreeze"`
	}
	if !httpx.Bind(c, &b) {
		return
	}
	ctx := c.Request.Context()
	all, err := s.st.Trials(ctx, app.ID)
	t, there := all[app.ID]
	if err == nil && !there {
		err = errNoTrial
	}
	if err == nil && b.From != nil {
		t.From, err = prefixes(*b.From)
	}
	if b.Percent != nil {
		t.Percent = *b.Percent
	}
	if err == nil && b.Percent != nil && t.Percent > all[app.ID].Percent { // taking it back is always possible
		var d core.Deployment
		if d, err = s.st.Deployment(ctx, t.DeploymentID); err == nil {
			err = s.mayShow(ctx, p, app, d, b.InFreeze)
		}
	}
	if err == nil {
		err = s.ShareTrial(ctx, app.ID, t.Percent, t.From)
	}
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	s.o.Audit.Record(ctx, p, "app.trial.share", "app", app.ID, map[string]any{"name": app.Name, "percent": t.Percent, "from": len(t.From)})
	v, err := s.trialView(ctx, t, core.LevelUse)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, gin.H{"trial": v})
}

// prefixes reads addresses and networks as people write them.
func prefixes(texts []string) ([]netip.Prefix, error) {
	out := []netip.Prefix{}
	for _, text := range texts {
		text = strings.TrimSpace(text)
		if text == "" {
			continue
		}
		p, err := netip.ParsePrefix(text)
		if a, aerr := netip.ParseAddr(text); aerr == nil {
			a = a.Unmap().WithZone("")
			p, err = netip.PrefixFrom(a, a.BitLen()), nil
		}
		if err != nil || p.Addr().Is4In6() {
			return nil, core.Bad("from", "bad_address", core.Tf(
				"“%s” is not an IP address. It looks like 203.0.113.10, or 203.0.113.0/24 for a whole network.",
				"“%s” bir IP adresi değil. Şuna benzer: 203.0.113.10, bütün bir ağ için 203.0.113.0/24.", cut(text, 60)))
		}
		out = append(out, p.Masked())
	}
	if len(out) > maxSources {
		return nil, core.Bad("from", "too_many", core.Tf("At most %d addresses.", "En fazla %d adres.", maxSources))
	}
	return out, nil
}

// openTrial serves giving the version on trial to everybody.
func (s *Service) openTrial(c *gin.Context) {
	var b struct {
		InFreeze bool `json:"inFreeze"`
	}
	if c.Request.ContentLength != 0 && !httpx.Bind(c, &b) { // the body may be left out
		return
	}
	s.decideTrial("app.trial.open", func(ctx context.Context, appID string) (core.Deployment, error) {
		t, d, err := s.onTrial(ctx, appID)
		if err != nil || t == nil {
			return s.OpenTrial(ctx, appID) // it knows what to say
		}
		app, err := s.st.App(ctx, appID)
		if err == nil {
			err = s.mayShow(ctx, httpx.User(c), app, d, b.InFreeze)
		}
		if err != nil {
			return d, err
		}
		return s.OpenTrial(ctx, appID)
	})(c)
}

// decideTrial serves opening a trial for everybody and taking it back.
func (s *Service) decideTrial(action string, do func(context.Context, string) (core.Deployment, error)) gin.HandlerFunc {
	return func(c *gin.Context) {
		app, p, ok := s.app(c, core.LevelUse)
		if !ok {
			return
		}
		ctx := c.Request.Context()
		d, err := do(ctx, app.ID)
		if err != nil {
			httpx.Fail(c, err)
			return
		}
		s.o.Audit.Record(ctx, p, action, "app", app.ID, map[string]any{"name": app.Name, "deployment": d.ID, "number": d.Number})
		httpx.OK(c, gin.H{"deployment": d})
	}
}
