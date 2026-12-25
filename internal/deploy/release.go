package deploy

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/httpx"
)

var (
	errNotWaiting = core.Conflict("not_waiting", core.T(
		"This version does not wait any more. Perhaps somebody decided a moment ago, or a newer one took its place.",
		"Bu sürüm artık beklemiyor. Belki biri az önce karar verdi ya da yerine daha yenisi geldi."))
	errOwnVersion = &core.Error{Status: 403, Code: "own_version", Message: core.T(
		"You asked for this version yourself, so somebody else who manages the app has to agree to it.",
		"Bu sürümü siz istediniz, bu yüzden uygulamayı yöneten başka birinin onaylaması gerekiyor.")}
	errStaysTwo = &core.Error{Status: 403, Code: "needs_admin", Field: "approval", Message: core.T(
		"This app always needs a second person. Only an owner or an administrator can change that.",
		"Bu uygulama her zaman ikinci bir kişi ister. Bunu yalnızca bir sahip ya da yönetici değiştirebilir.")}
	errNotYours = &core.Error{Status: 403, Code: "needs_approval", Message: core.T(
		"Somebody who manages this app has to decide this.",
		"Buna bu uygulamayı yöneten birinin karar vermesi gerekiyor.")}
)

const minute = "2006-01-02 15:04"

func errFrozen(until time.Time) error {
	return core.Conflict("frozen", core.Tf(
		"No version of this app goes live before %s. That is set under its settings.",
		"Bu uygulamanın hiçbir sürümü %s öncesinde yayına girmez. Bu, ayarlarında belirlendi.", until.Format(minute)))
}

// gate tells what a version that is ready still waits for, "" = nothing. Going back, moving and arriving with the
// panel start something that was live before, so they never wait. Neither does a trial that only testers get.
func (s *Service) gate(ctx context.Context, d core.Deployment) (string, time.Time, error) {
	switch d.Trigger {
	case core.TriggerRollback, core.TriggerMove, core.TriggerArrive:
		return "", time.Time{}, nil
	case core.TriggerTakeover:
		if s.taken.letsGo(d.AppID) {
			return "", time.Time{}, nil
		}
		return core.WaitsForSwitch, time.Time{}, nil
	}
	all, err := s.st.Releases(ctx, d.AppID)
	r, there := all[d.AppID]
	if err != nil || !there {
		return "", time.Time{}, err
	}
	if d.Trial {
		trials, err := s.st.Trials(ctx, d.AppID)
		if err != nil || trials[d.AppID].Percent == 0 {
			return "", time.Time{}, err
		}
	}
	until := r.FrozenUntil(s.now())
	switch {
	case !r.Agreed(d):
		return core.WaitsForApproval, until, nil
	case !until.IsZero() && !d.InFreeze:
		return core.WaitsForFreeze, until, nil
	}
	return "", until, nil
}

// wait ends the work on a version that is ready but may not go live yet. Nothing is held meanwhile: other versions
// can be built, and this one goes on from here later.
func (r *rollout) wait(ctx context.Context, why string, until time.Time) error {
	if err := r.s.commit(r.job); err != nil { // canceled in this very moment
		return err
	}
	ctx = context.WithoutCancel(ctx)
	switch why {
	case core.WaitsForSwitch:
		r.say(core.T("This version is ready. It starts as soon as the data of the old panel is here.",
			"Bu sürüm hazır. Eski panelin verileri gelir gelmez başlar."))
	case core.WaitsForApproval:
		r.say(core.T("This version is ready. It goes live when somebody who manages the app agrees.",
			"Bu sürüm hazır. Uygulamayı yöneten biri onayladığında yayına girer."))
	default:
		r.say(core.Tf("This version is ready. Nothing goes live before %s; then it does so by itself.",
			"Bu sürüm hazır. %s öncesinde hiçbir şey yayına girmez; o saatte kendiliğinden girer.", until.Format(minute)))
	}
	r.d.Status, r.d.WaitsFor = core.DeployWaiting, why
	r.s.finish(ctx, r.d)
	return nil
}

// skipOlder ends what still waits when a newer version is ready.
func (s *Service) skipOlder(ctx context.Context, app core.App, d core.Deployment) {
	switch d.Trigger {
	case core.TriggerRollback, core.TriggerMove, core.TriggerArrive:
		return // not newer code
	}
	switch d.Status {
	case core.DeployLive, core.DeployTrial, core.DeployWaiting:
	default:
		return
	}
	waiting, err := s.st.Waiting(ctx, app.ID)
	if err != nil {
		slog.Error("older versions that wait not looked up", "app", app.ID, "err", err)
	}
	for _, old := range waiting {
		if old.Number < d.Number {
			s.settle(ctx, s.newJob(app, old), core.DeploySuperseded)
		}
	}
}

// Approve agrees to a version that waits. now also lets it go live although no version does right now; without that
// it waits for the end of such a time by itself.
func (s *Service) Approve(ctx context.Context, id, userID string, now bool) (core.Deployment, error) {
	d, err := s.st.Deployment(ctx, id)
	if err != nil {
		return d, err
	}
	ctx = context.WithoutCancel(ctx)
	l := s.lane(d.AppID)
	l.queue.Lock()
	defer l.queue.Unlock()
	if d, err = s.st.Deployment(ctx, id); err != nil {
		return d, err
	}
	if d.Status != core.DeployWaiting {
		return d, errNotWaiting
	}
	all, err := s.st.Releases(ctx, d.AppID)
	if err != nil {
		return d, err
	}
	if r := all[d.AppID]; !r.Agreed(d) {
		if r.Approval == core.ApproveTwo && d.CreatedBy == userID {
			return d, errOwnVersion
		}
		d.ApprovedBy = userID
	}
	d.InFreeze = d.InFreeze || now
	why, _, err := s.gate(ctx, d)
	if err != nil {
		return d, err
	}
	if why == "" {
		return s.goOn(ctx, l, d)
	}
	d.WaitsFor = why
	if err := s.st.SaveDeployment(ctx, d); err != nil {
		return d, err
	}
	if app, err := s.st.App(ctx, d.AppID); err == nil {
		s.tellNow(ctx, app, &d)
	}
	return d, nil
}

// dismiss ends a version that waits, because nobody wants it any more.
func (s *Service) dismiss(ctx context.Context, l *lane, id string) error {
	l.queue.Lock()
	defer l.queue.Unlock()
	d, err := s.st.Deployment(ctx, id)
	if err != nil {
		return err
	}
	if d.Status != core.DeployWaiting {
		return errFinished
	}
	app, err := s.st.App(ctx, d.AppID)
	if err != nil {
		return err
	}
	s.settle(ctx, s.newJob(app, d), core.DeployCanceled)
	return nil
}

// goOn puts a version that waited into the queue again; what was built for it is used. l.queue must be held.
func (s *Service) goOn(ctx context.Context, l *lane, d core.Deployment) (core.Deployment, error) {
	app, err := s.st.App(ctx, d.AppID)
	switch {
	case err != nil:
		return d, err
	case automatic(d.Trigger) && app.Desired == core.StateStopped:
		return d, errStopped
	case s.isBusy(l):
		return d, errBusy
	}
	was := d
	if d.Trigger == core.TriggerPromote {
		d.ServerID = app.ServerID // it is copied there
	} else if d.Artifact == "" || d.ServerID != app.ServerID { // it was built on another machine
		d.Artifact, d.ServerID = "", app.ServerID
		if app.Source != core.SourceGit { // only a commit stays what somebody agreed to
			d.ApprovedBy = ""
		}
	}
	d.Status, d.WaitsFor = core.DeployQueued, ""
	if err := s.st.SaveDeployment(ctx, d); err != nil {
		return was, err
	}
	older, err := s.put(l, s.newJob(app, d))
	if err != nil {
		s.finish(ctx, was)
		return was, err
	}
	if older != nil {
		s.settle(ctx, older, core.DeploySuperseded)
	}
	s.tell(app, stateDeploying, &d)
	return d, nil
}

// thaw lets versions go live that waited for the end of a time without any.
func (s *Service) thaw(ctx context.Context) {
	waiting, err := s.st.Waiting(ctx, "")
	if err != nil {
		if ctx.Err() == nil {
			slog.Error("waiting versions not looked up", "err", err)
		}
		return
	}
	for _, d := range waiting {
		if d.WaitsFor != core.WaitsForFreeze {
			continue
		}
		err := s.thawOne(ctx, d)
		var known *core.Error
		if err != nil && !errors.As(err, &known) { // busy, stopped or gone: the next round looks again
			slog.Error("waiting version not put live", "deployment", d.ID, "err", err)
		}
	}
}

func (s *Service) thawOne(ctx context.Context, d core.Deployment) error {
	l := s.lane(d.AppID)
	l.queue.Lock()
	defer l.queue.Unlock()
	d, err := s.st.Deployment(ctx, d.ID)
	if err != nil || d.Status != core.DeployWaiting {
		return err
	}
	why, _, err := s.gate(ctx, d)
	switch {
	case err != nil || why == core.WaitsForFreeze:
		return err
	case why == "":
		_, err = s.goOn(ctx, l, d)
		return err
	}
	d.WaitsFor = why // the settings changed meanwhile
	if err := s.st.SaveDeployment(ctx, d); err != nil {
		return err
	}
	s.announce(ctx, d)
	return nil
}

// mayShow tells whether a person may give a version on trial to visitors now.
func (s *Service) mayShow(ctx context.Context, p *core.Principal, app core.App, d core.Deployment, inFreeze bool) error {
	all, err := s.st.Releases(ctx, app.ID)
	r, there := all[app.ID]
	manages := p.LevelOn(app) >= core.LevelManage
	switch {
	case err != nil || !there:
		return err
	case r.Approval != core.ApproveNobody && !manages:
		return errNotYours
	case r.Approval == core.ApproveTwo && d.CreatedBy == p.UserID:
		return errOwnVersion
	}
	return s.notFrozen(r, inFreeze && manages)
}

// mayPublish is asked before a person publishes. agreed tells that nobody else has to look at the version.
func (s *Service) mayPublish(ctx context.Context, p *core.Principal, app core.App, trial, inFreeze bool) (agreed, hurry bool, err error) {
	all, err := s.st.Releases(ctx, app.ID)
	r, there := all[app.ID]
	if err != nil || !there {
		return false, false, err
	}
	manages := p.LevelOn(app) >= core.LevelManage
	agreed, hurry = manages && r.Approval == core.ApproveOne, manages && inFreeze
	trials, err := s.st.Trials(ctx, app.ID)
	if err != nil {
		return false, false, err
	}
	if t, tries := trials[app.ID]; (trial || tries) && t.Percent == 0 { // only testers get it
		return agreed, hurry, nil
	}
	return agreed, hurry, s.notFrozen(r, hurry)
}

func (s *Service) notFrozen(r core.Release, anyway bool) error {
	if until := r.FrozenUntil(s.now()); !until.IsZero() && !anyway {
		return errFrozen(until)
	}
	return nil
}

// WaitingView is a version that is ready but not live yet.
type WaitingView struct {
	Deployment core.Deployment `json:"deployment"`
	Until      int64           `json:"until"`      // when versions go live again, 0 = they do now
	MayApprove bool            `json:"mayApprove"` // you can let it go live
	Own        bool            `json:"own"`        // you asked for it, so somebody else has to agree
}

func (s *Service) waitingView(p *core.Principal, app core.App, d core.Deployment, r core.Release) *WaitingView {
	v := WaitingView{Deployment: d, Until: ms(r.FrozenUntil(s.now()))}
	v.Own = r.Approval == core.ApproveTwo && !r.Agreed(d) && d.CreatedBy == p.UserID
	v.MayApprove = p.LevelOn(app) >= core.LevelManage && !p.ReadOnly && !v.Own
	return &v
}

func ms(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.UnixMilli()
}

// releaseView is what the panel shows about who lets versions go live, and when.
type releaseView struct {
	core.Release
	Until int64  `json:"until"`
	Clock string `json:"clock"` // what time it is on this machine
}

func (s *Service) releaseView(r core.Release) releaseView {
	r.Days = slices.Clip(append([]int{}, r.Days...)) // never null
	now := s.now()
	return releaseView{Release: r, Until: ms(r.FrozenUntil(now)), Clock: now.Format("15:04 MST")}
}

func (s *Service) getRelease(c *gin.Context) {
	app, _, ok := s.app(c, core.LevelManage)
	if !ok {
		return
	}
	all, err := s.st.Releases(c.Request.Context(), app.ID)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, gin.H{"item": s.releaseView(all[app.ID])})
}

// patchRelease changes only what was sent.
func (s *Service) patchRelease(c *gin.Context) {
	app, p, ok := s.app(c, core.LevelManage)
	if !ok {
		return
	}
	var b struct {
		Approval *string `json:"approval"`
		Days     *[]int  `json:"days"`
		From     *string `json:"from"`
		To       *string `json:"to"`
		First    *string `json:"first"`
		Last     *string `json:"last"`
	}
	if !httpx.Bind(c, &b) {
		return
	}
	ctx := c.Request.Context()
	s.saving.Lock()
	defer s.saving.Unlock()
	all, err := s.st.Releases(ctx, app.ID)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	r := all[app.ID]
	was := r.Approval
	set(&r.Approval, b.Approval)
	set(&r.Days, b.Days)
	set(&r.From, b.From)
	set(&r.To, b.To)
	set(&r.First, b.First)
	set(&r.Last, b.Last)
	if r, err = goodRelease(r); err != nil {
		httpx.Fail(c, err)
		return
	}
	if was == core.ApproveTwo && r.Approval != was { // or one person could switch it off, publish and switch it on again
		if !p.Can(core.CapAll) {
			httpx.Fail(c, errStaysTwo)
			return
		}
		if s.o.Confirm(c); c.IsAborted() {
			return
		}
	}
	if err := s.st.SetRelease(ctx, app.ID, r); err != nil {
		httpx.Fail(c, err)
		return
	}
	s.o.Audit.Record(ctx, p, "app.release", "app", app.ID, map[string]any{"name": app.Name, "approval": r.Approval, "days": r.Days, "from": r.From, "to": r.To, "first": r.First, "last": r.Last})
	httpx.OK(c, gin.H{"item": s.releaseView(r)})
}

// goodRelease checks the settings and brings them into one form.
func goodRelease(r core.Release) (core.Release, error) {
	if !slices.Contains([]string{core.ApproveNobody, core.ApproveOne, core.ApproveTwo}, r.Approval) {
		return r, core.Bad("approval", "bad_approval", core.T("Choose who has to agree.", "Kimin onaylaması gerektiğini seçin."))
	}
	r.Days = slices.Clone(r.Days)
	slices.Sort(r.Days)
	r.Days = slices.Compact(r.Days)
	for _, d := range r.Days {
		if d < 0 || d > 6 {
			return r, core.Bad("days", "bad_day", core.T("A day is a number from 0, Sunday, to 6, Saturday.", "Gün, 0 (pazar) ile 6 (cumartesi) arasında bir sayıdır."))
		}
	}
	if len(r.Days) == 0 {
		r.From, r.To = "", ""
	}
	for _, x := range []struct{ field, clock, other string }{{"from", r.From, r.To}, {"to", r.To, r.From}} {
		if _, err := time.Parse("15:04", x.clock); (x.clock != "" || x.other != "") && (err != nil || len(x.clock) != 5) {
			return r, core.Bad(x.field, "bad_time", core.T("Write both times like 18:00, or leave both empty for the whole day.", "İki saati de 18:00 gibi yazın ya da bütün gün için ikisini de boş bırakın."))
		}
	}
	if r.From != "" && r.From == r.To {
		return r, core.Bad("to", "bad_time", core.T("Both times are the same. For the whole day leave both empty.", "İki saat aynı. Bütün gün için ikisini de boş bırakın."))
	}
	if len(r.Days) == 7 && r.From == "" {
		return r, core.Bad("days", "always_frozen", core.T("Then no version would ever go live. Leave out a day, or give times.", "O zaman hiçbir sürüm yayına giremezdi. Bir günü boş bırakın ya da saat verin."))
	}
	for _, x := range []struct{ field, day, other string }{{"first", r.First, r.Last}, {"last", r.Last, r.First}} {
		if _, err := time.Parse(time.DateOnly, x.day); (x.day != "" || x.other != "") && err != nil {
			return r, core.Bad(x.field, "bad_date", core.T("Give both the first and the last day.", "Hem ilk hem son günü verin."))
		}
	}
	if r.Last < r.First {
		return r, core.Bad("last", "bad_date", core.T("The last day is before the first one.", "Son gün ilk günden önce."))
	}
	return r, nil
}

func (s *Service) approveDeployment(c *gin.Context) {
	d, app, ok := s.deployment(c, core.LevelManage)
	if !ok {
		return
	}
	var b struct {
		Now bool `json:"now"`
	}
	if c.Request.ContentLength != 0 && !httpx.Bind(c, &b) { // the body may be left out
		return
	}
	ctx, p := c.Request.Context(), httpx.User(c)
	d, err := s.Approve(ctx, d.ID, p.UserID, b.Now)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	s.o.Audit.Record(ctx, p, "deployment.approve", "app", app.ID, map[string]any{"name": app.Name, "deployment": d.ID, "number": d.Number, "now": b.Now})
	httpx.OK(c, gin.H{"deployment": d})
}
