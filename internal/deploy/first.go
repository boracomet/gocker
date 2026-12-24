package deploy

import (
	"context"
	"errors"

	"github.com/boracomet/gocker/internal/core"
)

// first runs the command that comes before a new version. What it changes, such as the tables of a database, is done
// when the version starts. Going back and moving start something that ran before, so there is nothing to prepare.
func (r *rollout) first(ctx context.Context) error {
	cmd := r.app.BeforeCmd
	if cmd == "" {
		return nil
	}
	switch r.d.Trigger {
	case core.TriggerRollback, core.TriggerMove, core.TriggerArrive, core.TriggerTakeover:
		r.say(core.T("The command before a new version is left out: this version ran before.",
			"Yeni sürümden önceki komut atlanıyor: bu sürüm daha önce çalışmıştı."))
		return nil
	}
	now, err := r.s.st.App(ctx, r.app.ID)
	if err != nil {
		return err
	}
	r.app.Desired = now.Desired
	if err := r.wanted(); err != nil {
		return err
	}
	p, ok := r.drv.(core.Preparer)
	if !ok {
		return errors.New("deploy: this driver runs no command before a version")
	}
	r.say(core.Tf("Running first: %s", "Önce çalıştırılıyor: %s", cmd))
	spec, err := r.s.complete(ctx, core.InstanceSpec{App: r.app, DeploymentID: r.d.ID, Artifact: r.d.Artifact, Env: r.env, Volumes: r.vols})
	if err != nil {
		return err
	}
	r.s.cross(ctx, r.drv, spec, r.log)
	limited, cancel := context.WithTimeoutCause(ctx, r.s.tm.before, errTooLong)
	defer cancel()
	code, err := p.Prepare(limited, spec, cmd, r.log)
	switch {
	case err != nil && errors.Is(context.Cause(limited), errTooLong):
		return &core.Error{Status: 500, Code: "too_long", Err: err, Message: core.Tf(
			"The command before the new version took longer than %d minutes, so we stopped it. The new version did not go online.",
			"Yeni sürümden önceki komut %d dakikadan uzun sürdü, bu yüzden durdurduk. Yeni sürüm yayına alınmadı.", int(r.s.tm.before.Minutes()))}
	case err != nil:
		return plain(err, "before_failed", core.T(
			"The command before the new version could not be run, so the new version did not go online. Please try again.",
			"Yeni sürümden önceki komut çalıştırılamadı, bu yüzden yeni sürüm yayına alınmadı. Lütfen tekrar deneyin."))
	case code == 127 || code == 9009: // what a shell says about a program it cannot find; the second one is Windows
		return &core.Error{Status: 500, Code: "before_missing", Message: core.T(
			"The command before the new version was not found inside it, so the new version did not go online. Check how it is written in the settings.",
			"Yeni sürümden önceki komut sürümün içinde bulunamadı, bu yüzden yeni sürüm yayına alınmadı. Ayarlarda nasıl yazıldığını kontrol edin.")}
	case code != 0:
		return &core.Error{Status: 500, Code: "before_failed", Message: core.Tf(
			"The command before the new version ended with error %d, so the new version did not go online. The last lines of the log usually say why.",
			"Yeni sürümden önceki komut %d hatasıyla bitti, bu yüzden yeni sürüm yayına alınmadı. Nedenini genellikle günlüğün son satırları söyler.", code)}
	}
	return nil
}
