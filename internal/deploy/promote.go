package deploy

import (
	"context"
	"log/slog"
	"slices"

	"github.com/gin-gonic/gin"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/httpx"
)

// A version that was built and tried in one app, such as shop-test, can go live in another one of the same code without
// being built again. So what visitors get is what was tried. Variables, storage and addresses stay those of each app.

var (
	errTestedGone = core.Conflict("version_gone", core.T(
		"This version is no longer kept in the app it was tried in. Publish it there again, then take it over.",
		"Bu sürüm, denendiği uygulamada artık saklanmıyor. Orada yeniden yayınlayın, sonra buraya alın."))
	errNotPromotable = core.Conflict("not_promotable", core.T(
		"Only a version that worked can go live in another app, and both apps have to use the same repository and folder and run as one container.",
		"Yalnızca çalışmış bir sürüm başka bir uygulamada yayına alınabilir. İki uygulamanın da aynı depoyu ve klasörü kullanması ve tek konteyner olarak çalışması gerekir."))
	errOtherProcessor = core.Conflict("other_processor", core.T(
		"The machines of the two apps have different kinds of processors, so this version cannot run there. Publish the same code in the other app instead.",
		"İki uygulamanın makinelerinde farklı türde işlemci var, bu yüzden sürüm orada çalışamaz. Bunun yerine aynı kodu öteki uygulamada yayınlayın."))
)

// sameCode tells whether a version of one app can run as the other one.
func sameCode(from, to core.App) bool {
	fits := func(a core.App) bool {
		return a.Source == core.SourceGit && a.Driver == core.DriverDocker && a.Preview.Of == ""
	}
	return from.ID != to.ID && fits(from) && fits(to) && from.RepoID != "" && from.RepoID == to.RepoID && from.RootDir == to.RootDir
}

// Promote puts a version of another app live in this one, as it is.
func (s *Service) Promote(ctx context.Context, appID, deploymentID string, r core.DeployRequest) (*core.Deployment, error) {
	app, err := s.st.App(ctx, appID)
	if err != nil {
		return nil, err
	}
	old, err := s.st.Deployment(ctx, deploymentID)
	if err != nil {
		return nil, err
	}
	from, err := s.st.App(ctx, old.AppID)
	if err != nil {
		return nil, err
	}
	switch old.Status {
	case core.DeployLive, core.DeployReplaced, core.DeployTrial:
	default:
		return nil, errNotPromotable
	}
	if !sameCode(from, app) {
		return nil, errNotPromotable
	} else if old.Artifact == "" {
		return nil, errTestedGone
	}
	d := core.Deployment{
		Trigger: core.TriggerPromote, CreatedBy: r.UserID, InFreeze: r.InFreeze, Artifact: old.Artifact, MadeFor: old.MadeFor,
		Branch: old.Branch, CommitSHA: old.CommitSHA, CommitMessage: old.CommitMessage, CommitAuthor: old.CommitAuthor,
	}
	if d.MadeFor == "" {
		d.MadeFor = from.ID
	}
	if r.Agreed {
		d.ApprovedBy = r.UserID
	}
	if d.Settings, err = s.st.VersionSettings(ctx, old.ID); err != nil {
		return nil, err
	}
	if d.Trial, err = s.triesFirst(ctx, app, r); err != nil {
		return nil, err
	}
	return s.enqueue(ctx, app, d)
}

// fetch copies a version from the machine it was tried on when the app runs on another one.
func (r *rollout) fetch(ctx context.Context) error {
	dst, ok := r.drv.(mover)
	if !ok {
		return errOnlyContainers
	}
	if there, err := dst.HasImage(ctx, r.d.Artifact); err != nil || there {
		return err
	}
	servers, err := r.s.ids(ctx, `SELECT DISTINCT server_id FROM deployments WHERE artifact=?`, r.d.Artifact)
	if err != nil {
		return err
	}
	here, err := dst.Machine(ctx)
	if err != nil {
		return err
	}
	gone := error(errTestedGone)
	for _, server := range servers {
		if server == r.d.ServerID {
			continue
		}
		drv, err := r.s.driver(ctx, core.Place(r.app.Driver, server))
		src, ok := drv.(mover)
		if err != nil || !ok {
			gone = plainOr(err, gone)
			continue
		}
		if there, err := src.HasImage(ctx, r.d.Artifact); err != nil || !there {
			gone = plainOr(err, gone)
			continue
		}
		m, err := src.Machine(ctx)
		if err != nil {
			return err
		} else if m.Platform != here.Platform {
			return errOtherProcessor
		}
		r.say(core.T("Copying the program.", "Program kopyalanıyor."))
		return plain(copyImage(ctx, src, dst, r.d.Artifact), "copy_failed", core.T(
			"The version could not be copied to the machine of this app. Please try again.",
			"Sürüm bu uygulamanın makinesine kopyalanamadı. Lütfen tekrar deneyin."))
	}
	return gone
}

func plainOr(err, other error) error {
	if err != nil {
		return err
	}
	return other
}

// targetView is an app that can take over the versions of another one.
type targetView struct {
	ID      string   `json:"id"`
	Name    string   `json:"name"`
	Slug    string   `json:"slug"`
	Differs []string `json:"differs"` // variables a build can see that have another value there
}

func (s *Service) listTargets(c *gin.Context) {
	app, p, ok := s.app(c, core.LevelManage)
	if !ok {
		return
	}
	ctx := c.Request.Context()
	items := []targetView{}
	apps, err := s.st.AppsByRepo(ctx, app.RepoID)
	for _, a := range apps {
		if err != nil || !sameCode(app, a) || p.LevelOn(a) < core.LevelManage {
			continue
		}
		v := targetView{ID: a.ID, Name: a.Name, Slug: a.Slug}
		v.Differs, err = s.differs(ctx, app, a)
		items = append(items, v)
	}
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, gin.H{"items": items})
}

// differs names the variables whose value may have been written into a version while it was built, and that the other
// app has otherwise. The values themselves are not told.
func (s *Service) differs(ctx context.Context, from, to core.App) ([]string, error) {
	seen := func(a core.App) (map[string]string, error) {
		env, err := s.st.StartEnv(ctx, a)
		m := map[string]string{}
		for _, v := range env {
			if !v.Secret || v.Build || publicByName(v.Key) {
				m[v.Key] = v.Value
			}
		}
		return m, err
	}
	a, err := seen(from)
	if err != nil {
		return nil, err
	}
	b, err := seen(to)
	if err != nil {
		return nil, err
	}
	names := []string{}
	for k, v := range a {
		if w, there := b[k]; !there || v != w {
			names = append(names, k)
		}
	}
	for k := range b {
		if _, there := a[k]; !there {
			names = append(names, k)
		}
	}
	slices.Sort(names)
	return names, nil
}

// promoteApp takes the right to manage both apps: what was built elsewhere decides what runs with the secrets of this
// one, and variables of the other one may have been written into it, where they can be read from here.
func (s *Service) promoteApp(c *gin.Context) {
	app, p, ok := s.app(c, core.LevelManage)
	if !ok {
		return
	}
	var b struct {
		DeploymentID string `json:"deploymentId"`
		Trial        bool   `json:"trial"`
		InFreeze     bool   `json:"inFreeze"`
	}
	if !httpx.Bind(c, &b) {
		return
	}
	ctx := c.Request.Context()
	old, err := s.st.Deployment(ctx, b.DeploymentID)
	var from core.App
	if err == nil {
		from, err = s.st.App(ctx, old.AppID)
	}
	if err == nil {
		err = allow(p, from, core.LevelManage)
	}
	var agreed, hurry bool
	if err == nil {
		agreed, hurry, err = s.mayPublish(ctx, p, app, b.Trial, b.InFreeze)
	}
	var d *core.Deployment
	if err == nil {
		d, err = s.Promote(ctx, app.ID, old.ID, core.DeployRequest{UserID: p.UserID, Trial: b.Trial, Agreed: agreed, InFreeze: hurry})
	}
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	s.o.Audit.Record(ctx, p, "app.promote", "app", app.ID, map[string]any{"name": app.Name, "from": from.Name, "version": old.Number, "deployment": d.ID, "number": d.Number})
	slog.Info("version taken over from another app", "app", app.ID, "from", from.ID, "deployment", d.ID)
	httpx.OK(c, gin.H{"deployment": d})
}
