package deploy

import (
	"context"
	"log/slog"
	"net/netip"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/boracomet/gocker/internal/catalog"
	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/httpx"
	"github.com/boracomet/gocker/internal/movein"
)

func (s *Service) listApps(c *gin.Context) {
	ctx, p := c.Request.Context(), httpx.User(c)
	apps, err := s.visible(ctx, p)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	v, err := s.views(ctx, p, apps)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, gin.H{"items": v})
}

func (s *Service) visible(ctx context.Context, p *core.Principal) ([]core.App, error) {
	all, err := s.st.Apps(ctx)
	if err != nil {
		return nil, err
	}
	apps := all[:0]
	for _, a := range all {
		if p.LevelOn(a) >= core.LevelView {
			apps = append(apps, a)
		}
	}
	return apps, nil
}

func (s *Service) getApp(c *gin.Context) {
	app, p, ok := s.app(c, core.LevelView)
	if !ok {
		return
	}
	ctx := c.Request.Context()
	v, err := s.view(ctx, p, app)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	vols, err := s.st.Volumes(ctx, app.ID)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	folders, err := s.st.HostFolders(ctx, app.ID)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	// A read-only token often lies in a script or on a dashboard: it gets no secrets, whoever made it.
	conn, err := s.connection(ctx, app, v.Level >= core.LevelManage && !p.ReadOnly)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	you := "" // where the person comes from, for the addresses that always get a version on trial
	if ip, err := netip.ParseAddr(c.ClientIP()); err == nil && !ip.Unmap().IsLoopback() {
		you = ip.Unmap().WithZone("").String()
	}
	bring := []movein.Step{} // how a dump or a folder from elsewhere gets in
	if app.Driver == core.DriverDocker && v.Level >= core.LevelManage {
		bring = append(bring, movein.Load(app.TemplateID, "label=dev.gocker.app="+app.ID, vols)...)
	}
	httpx.OK(c, gin.H{"item": v, "volumes": vols, "folders": folders, "connection": conn, "bring": bring, "canTry": s.mayTry(ctx, app) == nil, "you": you})
}

// connection tells how to reach a ready-made app, e.g. a database. Secrets are left empty unless reveal is set.
func (s *Service) connection(ctx context.Context, app core.App, reveal bool) ([]catalog.Connection, error) {
	none := []catalog.Connection{}
	if app.TemplateID == "" || s.o.Template == nil {
		return none, nil
	}
	t, ok := s.o.Template(app.TemplateID)
	if !ok {
		return none, nil
	}
	env, err := s.st.StartEnv(ctx, app)
	if err != nil {
		return nil, err
	}
	lines := t.Connect(app.Slug, env)
	for i := range lines {
		for _, v := range env { // e.g. an address that holds the password
			if v.Secret && v.Value != "" && strings.Contains(lines[i].Value, v.Value) {
				lines[i].Secret = true
			}
		}
		if lines[i].Secret && !reveal {
			lines[i].Value = ""
		}
	}
	return lines, nil
}

func (s *Service) deleteApp(c *gin.Context) {
	app, p, ok := s.app(c, core.LevelManage)
	if !ok {
		return
	}
	ctx, data := c.Request.Context(), c.Query("data") == "1"
	if app.Preview.Of != "" {
		if err := s.skipRequest(ctx, app); err != nil {
			httpx.Fail(c, err)
			return
		}
	}
	gone := c.Query("force") == "1"
	later, err := s.deleteFrom(ctx, app, data, gone)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	if gone { // its previews are on the same server
		apps, err := s.st.Apps(ctx)
		for _, a := range apps {
			if a.Preview.Of == app.ID && err == nil {
				_, err = s.deleteFrom(ctx, a, true, true)
			}
		}
		if err != nil {
			slog.Warn("previews of a deleted app not deleted yet", "app", app.ID, "err", err)
		}
	}
	s.o.Audit.Record(ctx, p, "app.delete", "app", app.ID, map[string]any{"name": app.Name, "data": data})
	s.LookAtChanges() // its previews go too, and a place may be free
	names := []core.Text{}
	for _, server := range later {
		names = append(names, s.whereText(server))
	}
	httpx.OK(c, gin.H{"later": names})
}

func (s *Service) deployApp(c *gin.Context) {
	app, p, ok := s.app(c, core.LevelUse)
	if !ok {
		return
	}
	var b struct {
		CommitSHA string `json:"commitSha"`
		UploadID  string `json:"uploadId"` // code that was sent for this app
		Trial     bool   `json:"trial"`
		InFreeze  bool   `json:"inFreeze"` // although no version goes live right now
	}
	if c.Request.ContentLength != 0 && !httpx.Bind(c, &b) { // the body may be left out
		return
	}
	b.CommitSHA = strings.ToLower(strings.TrimSpace(b.CommitSHA))
	if b.CommitSHA != "" && !commitSHA.MatchString(b.CommitSHA) {
		httpx.Fail(c, core.Bad("commitSha", "bad_commit", core.T("This is not a full commit number. It has 40 characters; copy it from the repository's history.", "Bu, tam bir commit numarası değil. Tam numara 40 karakterdir; deponun geçmişinden kopyalayın.")))
		return
	}
	ctx := c.Request.Context()
	agreed, hurry, err := s.mayPublish(ctx, p, app, b.Trial, b.InFreeze)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	if b.UploadID != "" {
		if err := s.newCode(ctx, p, app, b.UploadID); err != nil {
			httpx.Fail(c, err)
			return
		}
	}
	d, err := s.Deploy(ctx, core.DeployRequest{AppID: app.ID, Trigger: core.TriggerManual, CommitSHA: b.CommitSHA, UserID: p.UserID, Trial: b.Trial, Agreed: agreed, InFreeze: hurry})
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	s.o.Audit.Record(ctx, p, "app.deploy", "app", app.ID, map[string]any{"name": app.Name, "deployment": d.ID, "number": d.Number, "trial": d.Trial, "inFreeze": d.InFreeze})
	httpx.OK(c, gin.H{"deployment": d})
}

// newCode gives an app the code somebody sent for it. That decides what runs, so it needs more than publishing does.
func (s *Service) newCode(ctx context.Context, p *core.Principal, app core.App, uploadID string) error {
	if err := allow(p, app, core.LevelManage); err != nil {
		return err
	}
	if err := onHost(p, app); err != nil {
		return err
	}
	if app.Source != core.SourceUpload {
		return core.ErrNotSent
	}
	if err := s.closing(app.ID); err != nil { // before the code changes
		return err
	}
	return s.o.Code.Give(ctx, uploadID, p.UserID, app.ID)
}

func (s *Service) rollbackApp(c *gin.Context) {
	app, p, ok := s.app(c, core.LevelUse)
	if !ok {
		return
	}
	var b struct {
		DeploymentID string `json:"deploymentId"`
	}
	if !httpx.Bind(c, &b) {
		return
	}
	ctx := c.Request.Context()
	d, err := s.Rollback(ctx, app.ID, b.DeploymentID, p.UserID)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	s.o.Audit.Record(ctx, p, "app.rollback", "app", app.ID, map[string]any{"name": app.Name, "to": b.DeploymentID, "deployment": d.ID})
	httpx.OK(c, gin.H{"deployment": d})
}

// act serves restart, stop and start.
func (s *Service) act(action string, do func(context.Context, string) error) gin.HandlerFunc {
	return func(c *gin.Context) {
		app, p, ok := s.app(c, core.LevelUse)
		if !ok {
			return
		}
		if err := do(c.Request.Context(), app.ID); err != nil {
			httpx.Fail(c, err)
			return
		}
		s.o.Audit.Record(c.Request.Context(), p, action, "app", app.ID, map[string]any{"name": app.Name})
		httpx.OK(c, nil)
	}
}

type deploymentView struct {
	core.Deployment
	AppName       string `json:"appName,omitempty"`
	CreatedByName string `json:"createdByName"`
	CanRollback   *bool  `json:"canRollback,omitempty"`
}

func (s *Service) appDeployments(c *gin.Context) {
	app, _, ok := s.app(c, core.LevelView)
	if !ok {
		return
	}
	limit, ok := number(c, "limit", 30, 1, 200)
	if !ok {
		return
	}
	ctx := c.Request.Context()
	ds, err := s.newest(ctx, app.ID, limit)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	names, err := s.namesOf(ctx, ds)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	items := make([]deploymentView, 0, len(ds))
	for _, d := range ds {
		can := canRollback(app, d)
		items = append(items, deploymentView{Deployment: d, CreatedByName: names[d.CreatedBy], CanRollback: &can})
	}
	httpx.OK(c, gin.H{"items": items})
}

func (s *Service) recentDeployments(c *gin.Context) {
	limit, ok := number(c, "limit", 20, 1, 100)
	if !ok {
		return
	}
	ctx := c.Request.Context()
	apps, err := s.visible(ctx, httpx.User(c))
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	appIDs, appNames := make([]any, len(apps)), map[string]string{}
	for i, a := range apps {
		appIDs[i], appNames[a.ID] = a.ID, a.Name
	}
	// One place for every app; "" is none, so that the list is never empty.
	ids, err := s.ids(ctx, `SELECT id FROM deployments WHERE app_id IN (''`+strings.Repeat(",?", len(appIDs))+`) ORDER BY created_at DESC, number DESC LIMIT ?`, append(appIDs, limit)...)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	ds, err := s.load(ctx, ids)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	names, err := s.namesOf(ctx, ds)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	items := make([]deploymentView, 0, len(ds))
	for _, d := range ds {
		items = append(items, deploymentView{Deployment: d, AppName: appNames[d.AppID], CreatedByName: names[d.CreatedBy]})
	}
	httpx.OK(c, gin.H{"items": items})
}

func (s *Service) getDeployment(c *gin.Context) {
	d, _, ok := s.deployment(c, core.LevelView)
	if !ok {
		return
	}
	log, err := s.readLogEnd(d.ID, 256<<10)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, gin.H{"item": d, "log": log})
}

func (s *Service) cancelDeployment(c *gin.Context) {
	d, app, ok := s.deployment(c, core.LevelUse)
	if !ok {
		return
	}
	ctx := c.Request.Context()
	if err := s.Cancel(ctx, d); err != nil {
		httpx.Fail(c, err)
		return
	}
	s.o.Audit.Record(ctx, httpx.User(c), "deployment.cancel", "app", app.ID, map[string]any{"name": app.Name, "deployment": d.ID, "number": d.Number})
	httpx.OK(c, nil)
}
