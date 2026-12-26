package deploy

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/boracomet/gocker/internal/appfile"
	"github.com/boracomet/gocker/internal/compose"
	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/events"
)

// rollout is one deployment while it runs. The lane is held only once the new version is built, so what is live
// stays looked after while a build takes long.
type rollout struct {
	s      *Service
	lane   *lane
	held   bool // the lane is ours
	job    *job
	d      core.Deployment
	app    core.App
	file   appfile.File // the settings that came with its code
	env    []core.EnvVar
	vols   []core.Volume
	data   bool // two copies must not run at the same time
	shared bool // the new version uses the containers of the old one
	drv    core.Driver
	wrote  bool        // a move has begun to write data on the new machine
	from   core.Driver // runs the old version: another one than drv when the app moves to another machine
	log    *deployLog
	old    *core.Deployment           // what is live now, nil the first time
	copies []core.Instance            // more of the new version, already running
	sent   []string                   // other machines that have the new version
	away   map[string][]core.Instance // and what already runs of it there
	lost   bool                       // the app moves away from a machine that does not answer
	free   func()                     // gives the build slot back
}

// run carries out one deployment and returns it with its final status, and the driver when one was used.
func (s *Service) run(l *lane, j *job, free func()) (core.Deployment, core.Driver) {
	r := &rollout{s: s, lane: l, job: j, d: j.d, free: free}
	if err := r.do(j.ctx); err != nil {
		r.fail(context.WithoutCancel(j.ctx), err)
	}
	s.skipOlder(context.WithoutCancel(j.ctx), r.app, r.d)
	if r.d.Trial {
		s.endTry(r.app.ID)
	}
	if r.held {
		s.release(l)
	}
	if r.log != nil {
		r.log.Close()
	}
	return r.d, r.drv
}

// fail records why a deployment did not go live. What was live before still is.
func (r *rollout) fail(ctx context.Context, err error) {
	cause := context.Cause(r.job.ctx)
	before := r.d
	r.d.FinishedAt = core.Now()
	switch {
	case errors.Is(cause, errCanceled):
		r.d.Status, r.d.Error = core.DeployCanceled, core.Text{}
		r.say(core.T("Canceled.", "İptal edildi."))
	case cause != nil && r.s.unasked(ctx, r.d) && !r.s.tried(ctx, r.d.ID): // recover goes on with it
		r.d = before
		r.say(core.T("Gocker is stopping. This version starts over when it is back.", "Gocker kapanıyor. Geri geldiğinde bu sürüm baştan başlar."))
		return
	case cause != nil: // Gocker is stopping
		r.d.Status, r.d.Error = core.DeployFailed, interrupted(before)
		r.say(r.d.Error)
	case errors.Is(err, errNotNeeded):
		r.d.Status, r.d.Error = core.DeploySkipped, core.Text{}
	case r.d.Status == core.DeployBuilding && passing(err) && r.s.onceMore(ctx, r.d):
		r.d.Status, r.d.FinishedAt = core.DeployQueued, 0
		r.say(messageOf(err))
		r.say(core.T("That may pass, so this version is tried once more in a minute.", "Bu geçici olabilir, bu yüzden sürüm bir dakika sonra bir kez daha denenecek."))
	default:
		r.d.Status, r.d.Error = core.DeployFailed, messageOf(err)
		r.say(r.d.Error)
		slog.Warn("deployment failed", "app", r.d.AppID, "deployment", r.d.ID, "err", r.hide(err.Error()))
	}
	r.s.finish(ctx, r.d)
	if r.d.Status == core.DeployQueued {
		r.s.o.Bus.Publish(events.DeployTopic(r.d.ID), events.Message{Event: "status", Data: r.d})
	}
}

func (r *rollout) say(t core.Text) {
	if r.log != nil {
		r.log.Say(t)
	}
}

func (r *rollout) hide(s string) string {
	if m := newMask(r.env); m != nil {
		return m.Replace(s)
	}
	return s
}

// step saves the progress and shows it to everybody who watches.
func (r *rollout) step(ctx context.Context, status string) error {
	r.d.Status = status
	if err := r.s.st.SaveDeployment(context.WithoutCancel(ctx), r.d); err != nil {
		return err
	}
	d := r.d
	r.s.o.Bus.Publish(events.DeployTopic(d.ID), events.Message{Event: "status", Data: d})
	r.s.tell(r.app, stateDeploying, &d)
	return nil
}

func (r *rollout) do(ctx context.Context) error {
	if err := r.prepare(ctx); err != nil {
		return err
	}
	if r.d.Trial {
		if err := r.s.beginTry(ctx, r.app.ID); err != nil {
			return err
		}
	}
	if err := r.artifact(ctx); err != nil {
		return err
	}
	r.free()
	if why, until, err := r.s.gate(ctx, r.d); err != nil {
		return err
	} else if why != "" {
		return r.wait(ctx, why, until)
	}
	r.data = r.s.keepsData(ctx, r.drv, r.app.ID, r.d.Artifact, r.vols)
	if !r.data { // what is live goes on meanwhile, and stays looked after
		if err := r.first(ctx); err != nil {
			return err
		}
	}
	r.send(ctx)
	if err := r.enter(ctx); err != nil {
		return err
	}
	if err := r.step(ctx, core.DeployStarting); err != nil {
		return err
	}
	if r.d.Trial {
		return r.beside(ctx)
	}
	if r.app.Driver == core.DriverCompose && r.old != nil && !r.moving() {
		return r.update(ctx)
	}
	if r.data && r.old != nil {
		return r.replace(ctx)
	}
	return r.sideBySide(ctx)
}

// prepare loads today's settings and opens the log.
func (r *rollout) prepare(ctx context.Context) (err error) {
	s := r.s
	if r.app, err = s.st.App(ctx, r.d.AppID); err != nil {
		return err
	}
	from := r.app.ID
	if r.app.Preview.Of != "" { // its variables come from there
		from = r.app.Preview.Of
	}
	behind, err := s.readShared(ctx, from)
	if err != nil {
		return err
	}
	if r.env, err = s.st.StartEnv(ctx, r.app); err != nil {
		return err
	}
	if r.vols, err = s.st.Volumes(ctx, r.app.ID); err != nil {
		return err
	}
	who := r.d.CreatedBy
	if who == "" {
		who = r.app.CreatedBy
	}
	if r.log, err = s.openLog(r.d.ID, s.localeOf(ctx, who), newMask(r.env), r.d.StartedAt != 0); err != nil {
		return err
	}
	if r.d.StartedAt == 0 { // else it waited and goes on now
		r.say(core.Tf("Version #%d of %s", "%[2]s, sürüm #%[1]d", r.d.Number, r.app.Name))
	}
	if len(behind) > 0 {
		r.say(core.Tf("The vault could not be read. These variables keep their last value: %s", "Kasa okunamadı. Şu değişkenler son değerini koruyor: %s", strings.Join(behind, ", ")))
	}
	r.d.StartedAt = core.Now()
	if !r.moving() {
		r.d.ServerID = r.app.ServerID // the app may have moved while this waited
	}
	if err := r.step(ctx, core.DeployBuilding); err != nil {
		return err
	}
	drv, err := s.driver(ctx, core.Place(r.app.Driver, r.d.ServerID))
	if err != nil {
		return err
	}
	r.drv, r.from = drv, drv
	if r.moving() {
		if r.from, err = s.driver(ctx, r.app.Place()); err != nil {
			if !r.standsIn(ctx) {
				return err
			}
			r.from, r.lost = s.o.Drivers.Get(r.app.Place()), true
		}
		return nil // the wish of a person
	}
	return r.wanted()
}

// standsIn tells whether the machine an app moves to runs a copy of it already.
func (r *rollout) standsIn(ctx context.Context) bool {
	if !slices.Contains(r.app.Others(), r.d.ServerID) {
		return false
	}
	cur, err := r.s.st.Deployment(ctx, r.app.CurrentID)
	if err != nil || cur.Artifact == "" {
		return false
	}
	m, ok := r.drv.(mover)
	if !ok {
		return false
	}
	has, err := m.HasImage(ctx, cur.Artifact)
	return err == nil && has
}

// enter takes the lane: from here on nobody else touches the app's instances. What is live is read only now,
// because the app may have been stopped or repaired while the new version was built.
func (r *rollout) enter(ctx context.Context) error {
	if err := r.s.acquire(ctx, r.lane); err != nil {
		return err
	}
	r.held = true
	app, err := r.s.st.App(ctx, r.app.ID)
	if err != nil {
		return err
	}
	r.app.CurrentID, r.app.Desired = app.CurrentID, app.Desired
	if r.app.CurrentID != "" {
		old, err := r.s.st.Deployment(ctx, r.app.CurrentID)
		if err != nil {
			return err
		}
		r.old = &old
	}
	return r.wanted()
}

// wanted ends an automatic deployment when a person stopped the app after it was queued.
func (r *rollout) wanted() error {
	if !automatic(r.d.Trigger) || r.app.Desired != core.StateStopped {
		return nil
	}
	r.say(errStopped.Message)
	r.job.cancel(errCanceled)
	return errStopped
}

// driver returns a driver that can be used right now, or tells what to do about it.
func (s *Service) driver(ctx context.Context, name string) (core.Driver, error) {
	drv := s.o.Drivers.Get(name)
	if drv == nil {
		return nil, core.Unavailable("driver_missing", core.T(
			"This machine cannot run this kind of app.", "Bu makine bu tür uygulamaları çalıştıramıyor."))
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	if st := drv.Status(ctx); !st.Available {
		return nil, core.Unavailable("driver_unavailable", downText(st))
	}
	return drv, nil
}

func downText(st core.DriverStatus) core.Text {
	if st.Problem.IsZero() {
		return core.T("The program that runs your apps does not answer. Check that it is started.",
			"Uygulamalarınızı çalıştıran program yanıt vermiyor. Açık olduğundan emin olun.")
	}
	return join(st.Problem, st.Fix)
}

// artifact makes the thing that will be started: built from code, downloaded, or taken from an older version.
func (r *rollout) artifact(ctx context.Context) error {
	ctx, cancel := context.WithTimeoutCause(ctx, r.s.tm.build, errTooLong)
	defer cancel()
	var err error
	switch {
	case r.moving():
		err = r.bring(ctx)
	case r.d.Trigger == core.TriggerPromote && r.d.Artifact == "": // never something else than what was tried
		return errTestedGone
	case r.d.Artifact != "":
		if r.d.Trigger == core.TriggerRollback {
			r.say(core.T("Going back to a version that is already built.", "Daha önce hazırlanmış bir sürüme dönülüyor."))
		} else if r.s.tried(ctx, r.d.ID) {
			r.say(core.T("This version is built already. It goes on from here.", "Bu sürüm zaten hazırlanmış. Buradan devam ediliyor."))
		} else if r.d.Trigger == core.TriggerPromote {
			r.say(core.T("This version was built and tried in another app. It goes live unchanged.", "Bu sürüm başka bir uygulamada hazırlandı ve denendi. Değiştirilmeden yayına giriyor."))
		} else {
			r.say(core.T("The waiting is over. This version is put live now.", "Bekleme bitti. Bu sürüm şimdi yayına alınıyor."))
		}
		if r.d.Trigger == core.TriggerPromote {
			r.s.markCommit(ctx, r.app, r.d)
			if err := r.fetch(ctx); err != nil {
				return err
			}
		}
		text, err := r.s.st.VersionSettings(ctx, r.d.ID)
		if err != nil {
			return err
		}
		return r.follow(ctx, text)
	case r.d.Trigger == core.TriggerTakeover && r.app.Driver == core.DriverDocker:
		err = r.adopt(ctx)
	case r.app.HasCode() || r.app.Source == core.SourceCompose:
		err = r.build(ctx)
	default:
		r.say(core.Tf("Downloading %s", "%s indiriliyor", r.app.Image))
		r.d.Artifact, err = r.drv.Pull(ctx, r.app.Image, r.log)
		err = plain(err, "pull_failed", core.Tf(
			"We could not download %s. Check its name and version, and that this machine can reach the internet.",
			"%s indirilemedi. Adını ve sürümünü, bir de bu makinenin internete çıkabildiğini kontrol edin.", r.app.Image))
		if err == nil && r.d.Trigger == core.TriggerImage {
			err = r.renewed(ctx)
		}
	}
	if err != nil && errors.Is(context.Cause(ctx), errTooLong) {
		return &core.Error{Status: 500, Code: "too_long", Err: err, Message: core.Tf(
			"This took longer than %d minutes, so we stopped it. The end of the log shows where it got stuck.",
			"Bu işlem %d dakikadan uzun sürdü, bu yüzden durdurduk. Günlüğün sonu nerede takıldığını gösterir.", int(r.s.tm.build.Minutes()))}
	}
	if err != nil {
		return err
	}
	return r.step(ctx, core.DeployBuilding) // the artifact is worth remembering even if Gocker stops now
}

func (r *rollout) build(ctx context.Context) error {
	dir := filepath.Join(r.s.o.DataDir, "work", r.d.ID)
	if err := os.MkdirAll(filepath.Dir(dir), 0o700); err != nil {
		return err
	}
	defer func() {
		if err := removeTree(dir); err != nil {
			slog.Warn("work folder not removed", "dir", dir, "err", err)
		}
	}()
	if r.app.Source == core.SourceCompose {
		text, err := r.s.st.ComposeText(ctx, r.app.ID)
		if err != nil {
			return err
		}
		if err := os.Mkdir(dir, 0o700); err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(dir, compose.Names[0]), []byte(text), 0o600); err != nil {
			return err
		}
		return r.make(ctx, dir)
	}
	var commit core.Commit
	var err error
	if r.app.Source == core.SourceUpload {
		commit, err = r.s.o.Code.Unpack(ctx, r.app.ID, dir, r.log)
	} else {
		if r.app.TagPattern != "" && r.d.CommitSHA == "" {
			tag, sha, err := r.s.o.Source.NewestTag(ctx, r.app)
			if err != nil {
				return err
			}
			r.d.Branch, r.d.CommitSHA = core.TagRef+tag, sha
		}
		commit, err = r.s.o.Source.Checkout(ctx, r.app.RepoID, r.d.Branch, r.d.CommitSHA, dir, r.log)
	}
	if err != nil {
		return plain(err, "checkout_failed", core.T(
			"We could not get the code. Check that the repository is still connected and that the branch exists.",
			"Kod alınamadı. Deponun hâlâ bağlı olduğunu ve dalın var olduğunu kontrol edin."))
	}
	r.d.CommitSHA, r.d.CommitMessage, r.d.CommitAuthor = commit.SHA, cut(commit.Message, 200), cut(commit.Author, 100)
	if r.app.Source == core.SourceGit {
		if err := r.excused(ctx, commit); err != nil {
			return err
		}
	}
	return r.make(ctx, dir)
}

// make turns the code in dir into an artifact.
func (r *rollout) make(ctx context.Context, dir string) (err error) {
	if err := r.step(ctx, core.DeployBuilding); err != nil {
		return err
	}
	r.s.markCommit(ctx, r.app, r.d)
	if r.app.Driver != core.DriverCompose { // its own file says all of that
		text, err := appfile.Read(dir, r.app.RootDir)
		if err != nil {
			return err
		}
		if err := r.follow(ctx, text); err != nil {
			return err
		}
	}
	if r.app.Source == core.SourceGit {
		if err := r.needed(ctx, dir); err != nil {
			return err
		}
	}
	r.say(core.T("Building", "Hazırlanıyor"))
	r.d.MadeFor = ""
	env, secrets := r.buildEnv()
	mark := ""
	if len(secrets) > 0 {
		if mark, err = r.s.st.BuildSecretsMark(ctx, r.app); err != nil {
			return err
		}
	}
	r.d.Artifact, err = r.produce(ctx, core.BuildRequest{
		App: r.app, DeploymentID: r.d.ID, Number: r.d.Number, Dir: dir, Env: env, Secrets: secrets, SecretsMark: mark, Adopt: r.adopted(),
	})
	return err
}

// publicByName recognises variables that Vite, Next.js and similar tools write into the pages everybody gets.
// Holding one back protects nothing and publishes a page that says "undefined".
func publicByName(key string) bool {
	return slices.ContainsFunc([]string{"NEXT_PUBLIC_", "VITE_", "PUBLIC_", "REACT_APP_", "VUE_APP_", "GATSBY_", "NUXT_PUBLIC_"}, func(p string) bool {
		return strings.HasPrefix(key, p)
	})
}

// buildEnv keeps secrets apart from the other variables of a container build: those stay readable inside the image.
// The build gets only the secrets somebody has chosen for it, in a way that leaves nothing behind.
func (r *rollout) buildEnv() (env, secrets map[string]string) {
	env, secrets = map[string]string{}, map[string]string{}
	var kept []string
	for _, v := range r.file.WithEnv(r.env) {
		switch {
		case !v.Secret || r.app.Driver != core.DriverDocker || publicByName(v.Key):
			env[v.Key] = v.Value
		case v.Build:
			secrets[v.Key] = v.Value
		default:
			kept = append(kept, v.Key)
		}
	}
	if len(kept) > 0 {
		names := strings.Join(kept, ", ")
		r.say(core.Tf("Secret variables are only available when the app runs, not while it is built: %s. If the build needs one, choose “While building too” next to it.",
			"Gizli değişkenler yalnızca uygulama çalışırken kullanılabilir, hazırlanırken kullanılamaz: %s. Hazırlama sırasında gerekiyorsa yanındaki “Hazırlanırken de” seçeneğini işaretleyin.", names))
	}
	return env, secrets
}

// sideBySide starts the new version next to the old one and switches when it works.
func (r *rollout) sideBySide(ctx context.Context) error {
	if err := r.s.alone(ctx, r.drv, r.app.ID, r.data, ""); err != nil { // an earlier first version may be half started
		return err
	}
	inst, err := r.start(ctx)
	if err != nil {
		return err
	}
	r.addCopies(ctx)
	if err := r.goLive(ctx, inst); err != nil {
		return err
	}
	if r.old != nil && r.old.InstanceID != "" && r.old.InstanceID != inst.ID {
		r.s.retire(r.from, r.old.InstanceID)
	}
	r.leave(ctx)
	return nil
}

// replace stops the old version first, because two copies must not write to the same data.
func (r *rollout) replace(ctx context.Context) error {
	if err := r.s.alone(ctx, r.from, r.app.ID, r.data, r.old.InstanceID); err != nil {
		return err // the running version was not touched
	}
	if r.moving() {
		if err := r.s.alone(ctx, r.drv, r.app.ID, r.data, ""); err != nil {
			return err
		}
	}
	r.say(core.T("This app stores data, so the running version is stopped first.",
		"Bu uygulama veri sakladığı için önce çalışan sürüm durduruluyor."))
	r.s.point(ctx, r.app.ID, core.Instance{})
	err := r.s.halt(ctx, r.from, r.old.InstanceID, r.s.tm.dataGrace)
	if err != nil {
		err = plain(err, "stop_failed", core.T(
			"We could not stop the running version, so the new one was not started.",
			"Çalışan sürüm durdurulamadı, bu yüzden yeni sürüm başlatılmadı."))
	}
	if err == nil && r.moving() {
		err = r.carry(ctx)
	}
	var inst core.Instance
	if err == nil {
		inst, err = r.start(ctx)
	}
	if err == nil {
		err = r.goLive(ctx, inst)
	}
	if err != nil {
		r.clear(ctx)
		return r.comeBack(ctx, err)
	}
	if r.old.InstanceID != "" && (r.old.InstanceID != inst.ID || r.moving()) {
		if err := r.s.take(context.WithoutCancel(ctx), r.from, r.old.InstanceID); err != nil {
			slog.Warn("old version not removed, trying again later", "instance", r.old.InstanceID, "err", err)
		}
	}
	r.leave(ctx)
	return nil
}

var textNoReturn = core.T(
	"The previous version could not be started again either; we keep trying.",
	"Önceki sürüm de yeniden başlatılamadı; denemeye devam ediyoruz.")

// comeBack starts the old version again after the new one failed. It returns the error to show.
func (r *rollout) comeBack(ctx context.Context, cause error) error {
	if r.app.Desired != core.StateRunning {
		return cause
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Minute)
	defer cancel()
	r.say(core.T("Starting the previous version again.", "Önceki sürüm yeniden başlatılıyor."))
	inst, err := r.s.bringUp(ctx, r.from, r.app, r.old)
	if err != nil {
		slog.Error("previous version not started again", "app", r.app.ID, "err", r.hide(err.Error()))
		return &core.Error{Status: 500, Code: "return_failed", Err: cause, Message: join(messageOf(cause), textNoReturn)}
	}
	r.s.point(ctx, r.app.ID, inst)
	return cause
}

// start runs the new version and waits until it works. When it does not, nothing of it is left.
func (r *rollout) start(ctx context.Context) (core.Instance, error) {
	if r.data { // only now, because the old version has let go of the data
		if err := r.first(ctx); err != nil {
			return core.Instance{}, err
		}
	}
	r.say(core.T("Starting the new version", "Yeni sürüm başlatılıyor"))
	inst, err := r.s.launchTo(ctx, r.drv, core.InstanceSpec{
		App: r.app, DeploymentID: r.d.ID, Artifact: r.d.Artifact, Env: r.env, Volumes: r.vols,
	}, r.log)
	err = plain(err, "start_failed", core.T(
		"The new version could not be started. Please try again; if it happens again, check the start command and the limits in its settings.",
		"Yeni sürüm başlatılamadı. Lütfen tekrar deneyin; yine olursa ayarlarındaki başlatma komutunu ve sınırları kontrol edin."))
	if err == nil {
		r.d.InstanceID, r.d.InstanceAddr = inst.ID, inst.Addr
		err = r.step(ctx, core.DeployStarting)
	}
	if err == nil {
		r.say(core.T("Waiting until it answers", "Yanıt vermesi bekleniyor"))
		inst, err = r.s.waitLonger(ctx, r.drv, r.app, r.s.hostOf(ctx, r.app), inst, r.say)
		if err != nil && ctx.Err() == nil {
			r.lastWords(ctx, inst.ID)
		}
	}
	if err != nil {
		r.discard(ctx, inst.ID)
		return inst, err
	}
	r.d.InstanceAddr = inst.Addr
	return inst, nil
}

// update replaces only those containers of a compose app that changed. When the new version does not work, the old one
// is laid over it in the same way.
func (r *rollout) update(ctx context.Context) error {
	r.shared = true
	r.s.keepOutput(ctx, r.drv, r.old.InstanceID, r.old.ID) // the containers that change take theirs along
	inst, err := r.start(ctx)
	if err == nil {
		err = r.goLive(ctx, inst)
	}
	if err == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*r.s.tm.launch)
	defer cancel()
	r.say(core.T("Going back to the previous version.", "Önceki sürüme geri dönülüyor."))
	r.s.keepOutput(ctx, r.drv, r.old.InstanceID, r.d.ID)
	back, berr := r.s.launchTo(ctx, r.drv, core.InstanceSpec{App: r.app, DeploymentID: r.old.ID, Artifact: r.old.Artifact, Env: r.env, Volumes: r.vols}, r.log)
	if berr != nil {
		slog.Error("previous version not brought back", "app", r.app.ID, "err", r.hide(berr.Error()))
		if inst, ferr := r.s.find(ctx, r.drv, r.old.InstanceID); ferr != nil || inst == nil || !inst.Running {
			r.s.setUnlaid(ctx, r.app.ID, true)
			return &core.Error{Status: 500, Code: "return_failed", Err: err, Message: join(messageOf(err), textNoReturn)}
		}
		return err // it was never touched
	}
	r.s.setUnlaid(ctx, r.app.ID, false)
	r.s.remember(ctx, r.old, back)
	if r.app.Desired != core.StateRunning {
		return errors.Join(err, r.s.halt(ctx, r.drv, back.ID, r.s.tm.dataGrace))
	}
	r.s.point(ctx, r.app.ID, back)
	return err
}

// lastWords copies the end of the instance's own log into the deployment log.
func (r *rollout) lastWords(ctx context.Context, id string) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	rc, err := r.drv.Logs(ctx, id, core.LogOptions{Tail: 50})
	if err != nil {
		return
	}
	defer rc.Close()
	r.say(core.T("The last lines the app itself wrote:", "Uygulamanın kendi yazdığı son satırlar:"))
	r.log.copyTail(rc)
	r.say(core.T("(end of the app's own lines)", "(uygulamanın satırları burada bitiyor)"))
}

// discard removes a version that did not work. Without an ID it looks for one that was half started.
// What it cannot remove now is removed by reconcile, or by alone before anything else uses the same data.
func (r *rollout) discard(ctx context.Context, id string) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), r.s.tm.dataGrace+2*r.s.tm.remove)
	defer cancel()
	r.d.InstanceID, r.d.InstanceAddr = "", ""
	if r.shared || r.app.Compose.Project != "" { // the same containers hold the version that was there before
		return
	}
	ids := []string{id}
	if id == "" {
		all, err := r.s.list(ctx, r.drv)
		if err != nil {
			slog.Warn("failed version not looked up, trying again later", "app", r.app.ID, "err", err)
			return
		}
		ids = nil
		for _, i := range all {
			if i.DeploymentID == r.d.ID {
				ids = append(ids, i.ID)
			}
		}
	}
	for _, c := range r.copies {
		ids = append(ids, c.ID)
	}
	r.s.endAway(ctx, r.app, r.away)
	for _, id := range ids {
		if r.data {
			_ = r.s.halt(ctx, r.drv, id, r.s.tm.dataGrace) // let it close its files; it is removed either way
		}
		if err := r.s.take(ctx, r.drv, id); err != nil {
			slog.Warn("failed version not removed, trying again later", "instance", id, "err", err)
		}
	}
}

// goLive is the switch: remember the new version as the live one, then move all traffic in one step.
func (r *rollout) goLive(ctx context.Context, inst core.Instance) error {
	if err := r.s.commit(r.job); err != nil {
		r.discard(ctx, inst.ID)
		return err
	}
	ctx = context.WithoutCancel(ctx)
	// Said before the status changes: a browser that watches stops reading once it says "live".
	r.say(core.T("It works. Visitors are moved to the new version now.", "Çalışıyor. Ziyaretçiler şimdi yeni sürüme yönlendiriliyor."))
	r.d.Status, r.d.Error, r.d.FinishedAt = core.DeployLive, core.Text{}, core.Now()
	r.d.InstanceID, r.d.InstanceAddr = inst.ID, inst.Addr
	// While the versions change places the live log hides the secrets of both, afterwards those of the new one.
	if err := r.s.addLiveSecrets(ctx, r.app.ID, r.env); err != nil {
		r.discard(ctx, inst.ID)
		return err
	}
	tried, err := r.s.makeLive(ctx, r.d, r.moved(ctx)...)
	if err != nil {
		r.discard(ctx, inst.ID)
		return err
	}
	r.app.CurrentID, r.app.Desired = r.d.ID, core.StateRunning
	r.s.setUnlaid(ctx, r.app.ID, false)
	if err := r.s.setLiveSecrets(ctx, r.app.ID, r.env); err != nil {
		slog.Warn("old secrets not forgotten yet", "app", r.app.ID, "err", err)
	}
	r.s.mu.Lock()
	r.lane.w = watching(inst, r.s.now())
	r.lane.seen = true
	r.lane.second, r.lane.w2 = "", watch{}
	r.s.mu.Unlock()
	before, away := r.s.setCopies(r.app.ID, r.copies), r.s.setAway(r.app.ID, r.away)
	r.s.point(ctx, r.app.ID, inst)
	for _, c := range before {
		r.s.retire(r.from, c.ID)
	}
	r.s.retireAway(r.app, away)
	if tried != nil && tried.InstanceID != "" {
		r.s.retire(r.from, tried.InstanceID)
	}
	return nil
}

// cut shortens a text to n characters.
func cut(s string, n int) string {
	s, _, _ = strings.Cut(s, "\n")
	if r := []rune(s); len(r) > n {
		return string(r[:n-1]) + "…"
	}
	return s
}
