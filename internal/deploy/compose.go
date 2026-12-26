package deploy

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"slices"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/boracomet/gocker/internal/compose"
	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/httpx"
	"github.com/boracomet/gocker/internal/runtime"
)

// Apps of several containers: what only they have.

func (s *Service) composeOn(ctx context.Context, server string) (*runtime.Compose, error) {
	drv, err := s.driver(ctx, core.Place(core.DriverCompose, server))
	if err != nil {
		return nil, err
	}
	c, ok := drv.(*runtime.Compose)
	if !ok {
		return nil, core.Unavailable("driver_missing", core.T("This machine cannot run this kind of app.", "Bu makine bu tür uygulamaları çalıştıramıyor."))
	}
	return c, nil
}

// fromCompose fills the draft from a file somebody typed, or from a project that runs already.
func (s *Service) fromCompose(ctx context.Context, d *draft, text, project string) error {
	a := &d.app
	if project != "" {
		drv, err := s.composeOn(ctx, a.ServerID)
		if err != nil {
			return err
		}
		if a.Compose.Folder, text, err = drv.Adopt(ctx, project); err != nil {
			return err
		}
		a.Compose.Project, a.Compose.Trusted = project, true
	}
	o, err := compose.Peek([]byte(text))
	if err != nil {
		return err
	}
	a.Compose.Text = text
	if a.Compose.Service == "" && a.Port == 0 && !a.Web && o.Service != "" && d.guess {
		a.Compose.Service, a.Port, a.Web = o.Service, o.Port, true
	}
	return hasService(o, a.Compose.Service)
}

func hasService(o compose.Outline, name string) error {
	if name == "" || slices.ContainsFunc(o.Services, func(p compose.Part) bool { return p.Name == name }) {
		return nil
	}
	return core.Bad("composeService", "no_service", core.Tf("The compose file has no service “%s”.", "Compose dosyasında “%s” servisi yok.", cut(name, 40)))
}

// checkPart checks which service of a compose app a name leads to.
func checkPart(app core.App, d *core.Domain) error {
	if d.Service == "" && d.Port == 0 {
		return nil
	}
	if app.Driver != core.DriverCompose || !compose.ServiceName.MatchString(d.Service) {
		return core.Bad("service", "no_such_service", core.T("Choose one of the app's services.", "Uygulamanın servislerinden birini seçin."))
	}
	if d.Port < 1 || d.Port > 65535 {
		return core.Bad("port", "bad_port", core.T("A port is a number between 1 and 65535.", "Port 1 ile 65535 arasında bir sayıdır."))
	}
	if d.Service == app.Compose.Service && d.Port == app.Port {
		d.Service, d.Port = "", 0 // so that it follows when this changes
	}
	return nil
}

// openPart makes a service reachable that got a name. Most are already.
func (s *Service) openPart(ctx context.Context, appID string, d core.Domain) {
	if done, err := s.Awake(ctx, appID); err == nil {
		defer done()
	}
	err := s.change(ctx, appID, func(ctx context.Context, drv core.Driver, app core.App, cur *core.Deployment) error {
		if app.Desired != core.StateRunning || cur.Artifact == "" {
			return nil
		}
		inst, err := s.find(ctx, drv, cur.InstanceID)
		if err != nil {
			return err
		}
		if inst == nil || inst.Ports[net.JoinHostPort(d.Service, strconv.Itoa(d.Port))] == "" || s.direct(app) {
			env, err := s.st.StartEnv(ctx, app)
			if err == nil {
				err = s.addLiveSecrets(ctx, app.ID, env)
			}
			if err != nil {
				return err
			}
			made, err := s.launch(ctx, drv, core.InstanceSpec{App: app, DeploymentID: cur.ID, Artifact: cur.Artifact, Env: env})
			if err != nil {
				return err
			}
			inst = &made
			s.remember(ctx, cur, made)
		}
		s.point(ctx, app.ID, *inst)
		return nil
	})
	if err != nil && !errors.Is(err, errBusy) { // a deployment on its way does it
		slog.Warn("service not opened yet", "app", appID, "service", d.Service, "err", err)
	}
}

// readCompose tells what a compose file consists of, without keeping it.
func (s *Service) readCompose(c *gin.Context) {
	var b struct {
		Text string `json:"text"`
	}
	if !httpx.Bind(c, &b) {
		return
	}
	o, err := compose.Peek([]byte(b.Text))
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, o)
}

// readCommand reads a pasted "docker run" command without starting anything.
func (s *Service) readCommand(c *gin.Context) {
	var b struct {
		Command string `json:"command"`
	}
	if !httpx.Bind(c, &b) {
		return
	}
	r, err := compose.ReadRun(b.Command)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, r)
}

// foundProjects lists compose projects on a machine that run without this panel.
func (s *Service) foundProjects(c *gin.Context) {
	ctx := c.Request.Context()
	drv, err := s.composeOn(ctx, c.Query("serverId"))
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	list, err := drv.Found(ctx)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, gin.H{"items": list})
}

// composeApp loads the app of the route when it is one of several containers.
func (s *Service) composeApp(c *gin.Context, need core.Level) (core.App, *core.Principal, bool) {
	app, p, ok := s.app(c, need)
	if ok && app.Driver != core.DriverCompose {
		httpx.Fail(c, core.ErrNotFound)
		ok = false
	}
	return app, p, ok
}

func (s *Service) appServices(c *gin.Context) {
	app, _, ok := s.composeApp(c, core.LevelView)
	if !ok {
		return
	}
	drv, err := s.composeOn(c.Request.Context(), app.ServerID)
	var parts []runtime.PartStatus
	if err == nil {
		parts, err = drv.Parts(c.Request.Context(), app.ID)
	}
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, gin.H{"items": parts})
}

func (s *Service) getCompose(c *gin.Context) {
	app, p, ok := s.composeApp(c, core.LevelManage)
	if !ok {
		return
	}
	if p.ReadOnly { // it can hold passwords, and such a token often lies in a script
		httpx.Fail(c, core.ErrForbidden)
		return
	}
	text, err := s.st.ComposeText(c.Request.Context(), app.ID)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, gin.H{"text": text})
}

func (s *Service) putCompose(c *gin.Context) {
	app, p, ok := s.composeApp(c, core.LevelManage)
	if !ok {
		return
	}
	if app.Source != core.SourceCompose {
		httpx.Fail(c, core.Conflict("in_repository", core.T("The compose file of this app lies in its repository. Change it there.", "Bu uygulamanın compose dosyası deposunda duruyor. Orada değiştirin.")))
		return
	}
	if err := onHost(p, app); err != nil {
		httpx.Fail(c, err)
		return
	}
	var b struct {
		Text string `json:"text"`
	}
	if !httpx.Bind(c, &b) {
		return
	}
	ctx := c.Request.Context()
	b.Text = strings.ReplaceAll(b.Text, "\r\n", "\n")
	changed, err := s.saveCompose(ctx, app.ID, b.Text)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	if changed {
		s.o.Audit.Record(ctx, p, "app.compose", "app", app.ID, map[string]any{"name": app.Name})
	}
	httpx.OK(c, gin.H{"needsDeploy": changed})
}

func (s *Service) saveCompose(ctx context.Context, appID, text string) (changed bool, err error) {
	s.saving.Lock()
	defer s.saving.Unlock()
	app, err := s.st.App(ctx, appID)
	if err != nil {
		return false, err
	}
	o, err := compose.Peek([]byte(text))
	if err != nil {
		return false, err
	}
	if err := hasService(o, app.Compose.Service); err != nil {
		return false, err
	}
	old, err := s.st.ComposeText(ctx, appID)
	if err != nil || old == text {
		return false, err
	}
	return true, s.st.SetComposeText(ctx, appID, text)
}
