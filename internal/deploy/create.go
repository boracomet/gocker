package deploy

import (
	"cmp"
	"context"
	"errors"

	"github.com/gin-gonic/gin"

	"github.com/boracomet/gocker/internal/catalog"
	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/httpx"
	"github.com/boracomet/gocker/internal/store"
)

type createBody struct {
	Name        string        `json:"name"`
	Slug        string        `json:"slug"` // the short name it must get; without it one is made from the name
	Source      string        `json:"source"`
	Driver      string        `json:"driver"`
	ServerID    string        `json:"serverId"` // "" = this machine
	Environment string        `json:"environmentId"`
	RepoID      string        `json:"repoId"`
	UploadID    string        `json:"uploadId"` // with the source "upload"
	Branch      string        `json:"branch"`
	TagPattern  string        `json:"tagPattern"`
	RootDir     string        `json:"rootDir"`
	Watch       []string      `json:"watch"`
	BuildMethod string        `json:"buildMethod"`
	Dockerfile  string        `json:"dockerfile"`
	BuildCmd    string        `json:"buildCmd"`
	RunCmd      string        `json:"runCmd"`
	BeforeCmd   string        `json:"beforeCmd"`
	Image       string        `json:"image"`
	TemplateID  string        `json:"templateId"`
	Port        int           `json:"port"`
	Web         *bool         `json:"web"`
	HealthPath  string        `json:"healthPath"`
	AutoDeploy  *bool         `json:"autoDeploy"`
	Address     *bool         `json:"address"` // false = none by itself
	MemoryMB    int           `json:"memoryMb"`
	CPUMilli    int           `json:"cpuMilli"`
	Env         []core.EnvVar `json:"env"` // for a template: its fields by key, plus extra variables
	Volumes     []core.Volume `json:"volumes"`
	Compose     struct {
		File    string `json:"file"`
		Service string `json:"service"`
		Trusted bool   `json:"trusted"`
		Text    string `json:"text"`    // with the source "compose"
		Project string `json:"project"` // or the name of a project that runs already
	} `json:"compose"`
}

// draft is a new app before it has a slug.
type draft struct {
	app      core.App
	env      []core.EnvVar
	vols     []core.Volume
	template *catalog.Template
	fields   map[string]string
	slug     string // it gets this one or none
	guess    bool   // nobody said whether the app has a web page
	upload   string // the code somebody sent for it
}

func (s *Service) createApp(c *gin.Context) {
	var b createBody
	if !httpx.Bind(c, &b) {
		return
	}
	ctx, p := c.Request.Context(), httpx.User(c)
	d, err := s.draft(ctx, p, b)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	app, err := s.insert(ctx, d)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	s.o.Audit.Record(ctx, p, "app.create", "app", app.ID, map[string]any{"name": app.Name, "source": app.Source, "driver": app.Driver})
	if b.Address == nil || *b.Address {
		s.welcome(ctx, p, app)
	}
	dep, err := s.Deploy(ctx, core.DeployRequest{AppID: app.ID, Trigger: core.TriggerCreate, UserID: p.UserID})
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	v, err := s.view(ctx, p, app)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, gin.H{"item": v, "deployment": dep})
}

// draft checks who may create what, and every field.
func (s *Service) draft(ctx context.Context, p *core.Principal, b createBody) (draft, error) {
	if err := s.fillShared(ctx, p, b.Env); err != nil {
		return draft{}, err
	}
	now := core.Now()
	if b.Slug != "" && slugFor(b.Slug) != b.Slug {
		return draft{}, core.Bad("slug", "bad_slug", core.Tf(
			"“%s” cannot be the short name of an app. Use small letters, digits and single dashes, at most %d. A few words such as panel and docker are taken.",
			"“%s” bir uygulamanın kısa adı olamaz. Küçük harf, rakam ve tek tire kullanın, en fazla %d karakter. panel ve docker gibi birkaç sözcük ayrılmıştır.", cut(b.Slug, maxSlug), maxSlug))
	}
	d := draft{env: b.Env, vols: b.Volumes, slug: b.Slug, guess: b.Web == nil, app: core.App{
		ID: core.NewID("app"), Name: b.Name, Source: b.Source, Driver: b.Driver, ServerID: b.ServerID,
		Port: b.Port, Web: b.Port > 0, HealthPath: b.HealthPath, MemoryMB: b.MemoryMB, CPUMilli: b.CPUMilli, RunCmd: b.RunCmd, BeforeCmd: b.BeforeCmd,
		Copies: 1, Desired: core.StateRunning, CreatedBy: p.UserID, CreatedAt: now, UpdatedAt: now,
	}}
	a := &d.app
	if a.Driver == "" {
		a.Driver = core.DriverDocker
	}
	if a.Source == core.SourceCompose {
		a.Driver = core.DriverCompose
	}
	if a.Driver != core.DriverDocker && a.Driver != core.DriverProcess && a.Driver != core.DriverCompose {
		return d, core.Bad("driver", "bad_driver", core.T("Choose how the app runs: in a container or directly on the machine.", "Uygulamanın nasıl çalışacağını seçin: konteynerde ya da doğrudan makinede."))
	}
	if a.Driver == core.DriverCompose {
		if a.MemoryMB != 0 || a.CPUMilli != 0 {
			return d, errComposeLimits
		}
		a.Compose = core.Compose{File: b.Compose.File, Service: b.Compose.Service, Trusted: b.Compose.Trusted}
		if len(d.vols) > 0 || (!a.HasCode() && a.Source != core.SourceCompose) {
			return d, core.Bad("source", "bad_source", core.T("A compose project comes from a repository, a folder or its own file.", "Bir compose projesi bir depodan, bir klasörden ya da kendi dosyasından gelir."))
		}
	}
	if (a.OnMachine() || b.Compose.Project != "") && !p.Can(core.CapHostRun) {
		return d, core.ErrForbidden
	}
	if err := s.checkPlace(a.Driver, a.ServerID); err != nil {
		return d, err
	}
	if err := s.place(ctx, p, a, b.Environment); err != nil {
		return d, err
	}
	if a.Driver == core.DriverProcess && !a.HasCode() {
		return d, core.Bad("driver", "needs_container", core.T(
			"Ready-made images only run in a container. Choose Docker for this app.",
			"Hazır imajlar yalnızca konteynerde çalışır. Bu uygulama için Docker'ı seçin."))
	}
	if b.Web != nil {
		a.Web = *b.Web
	}
	switch a.Source {
	case core.SourceGit:
		def, err := s.usableRepo(ctx, p, b.RepoID)
		if err != nil {
			return d, err
		}
		a.RepoID, a.Branch, a.RootDir, a.BuildMethod, a.Dockerfile, a.BuildCmd = b.RepoID, b.Branch, b.RootDir, b.BuildMethod, b.Dockerfile, b.BuildCmd
		if a.Branch == "" {
			a.Branch = def
		}
		a.TagPattern, a.AutoDeploy = b.TagPattern, b.AutoDeploy == nil || *b.AutoDeploy
		a.Watch = watchList(b.Watch)
	case core.SourceUpload:
		if err := s.o.Code.Waiting(ctx, b.UploadID, p.UserID); err != nil {
			return d, err
		}
		d.upload = b.UploadID
		a.RootDir, a.BuildMethod, a.Dockerfile, a.BuildCmd = b.RootDir, b.BuildMethod, b.Dockerfile, b.BuildCmd
	case core.SourceCompose:
		if err := s.fromCompose(ctx, &d, b.Compose.Text, b.Compose.Project); err != nil {
			return d, err
		}
	case core.SourceImage:
		a.Image = b.Image
		a.AutoDeploy = b.AutoDeploy != nil && *b.AutoDeploy
	case core.SourceTemplate:
		if err := s.fromTemplate(ctx, &d, b); err != nil {
			return d, err
		}
	default:
		return d, core.Bad("source", "bad_source", core.T("Choose where the app comes from: a repository, a folder, an image or a ready-made app.", "Uygulamanın nereden geleceğini seçin: depo, klasör, imaj ya da hazır uygulama."))
	}
	if err := checkApp(a); err != nil {
		return d, err
	}
	if a.AutoDeploy && !a.HasCode() {
		if err := checkSelfUpdate(*a, s.isDatabase(*a)); err != nil {
			return d, err
		}
	}
	if err := s.checkLimits(*a); err != nil {
		return d, err
	}
	if err := checkEnv(d.env); err != nil {
		return d, err
	}
	if err := checkVolumes(d.vols); err != nil {
		return d, err
	}
	return d, checkCodeFolder(*a, d.vols)
}

// usableRepo checks that the person may create apps from a repository and returns its default branch.
func (s *Service) usableRepo(ctx context.Context, p *core.Principal, id string) (string, error) {
	if id == "" {
		return "", core.Bad("repoId", "missing_repo", core.T("Choose a repository first.", "Önce bir depo seçin."))
	}
	level := p.RepoLevel(id)
	if level < core.LevelView {
		return "", core.ErrNotFound
	}
	var branch string
	if err := s.st.DB.QueryRowContext(ctx, `SELECT default_branch FROM repos WHERE id=?`, id).Scan(&branch); err != nil {
		return "", store.NotFound(err)
	}
	if level < core.LevelUse {
		return "", core.ErrForbidden
	}
	return branch, nil
}

// fromTemplate fills the draft from the catalog. Entries of env named like a field answer that field.
func (s *Service) fromTemplate(ctx context.Context, d *draft, b createBody) error {
	var t catalog.Template
	ok := false
	if s.o.Template != nil {
		t, ok = s.o.Template(b.TemplateID)
	}
	if !ok {
		return core.Bad("templateId", "unknown_template", core.T("We do not know this ready-made app. Choose one from the list.", "Bu hazır uygulamayı tanımıyoruz. Listeden birini seçin."))
	}
	d.template = &t
	a := &d.app
	a.AutoDeploy = b.AutoDeploy != nil && *b.AutoDeploy
	a.TemplateID, a.Image, a.RunCmd, a.BeforeCmd, a.Port, a.Web, a.HealthPath = t.ID, t.Image, t.Command, cmp.Or(a.BeforeCmd, t.Before), t.Port, t.Web, t.HealthPath
	if t.Like != "" {
		a.TemplateID = t.Like // so that backups know a database, also after the saved one was removed
	} else if t.From != "" {
		a.Source = core.SourceImage
	}
	if t.Compose != "" {
		if a.MemoryMB != 0 || a.CPUMilli != 0 {
			return errComposeLimits
		}
		if len(d.vols) > 0 {
			return core.Bad("volumes", "own_storage", core.T("This ready-made app brings its own storage. Leave the folders out.", "Bu hazır uygulama kendi depolama alanını getirir. Klasör yazmayın."))
		}
		if err := s.checkPlace(core.DriverCompose, a.ServerID); err != nil {
			return err
		}
		if drv := s.o.Drivers.Get(core.Place(core.DriverCompose, a.ServerID)); drv != nil {
			if st := drv.Status(ctx); st.Engine == "Podman" && !st.Available {
				return core.Unavailable("needs_docker", st.Problem)
			}
		}
		// Never trusted, wherever it comes from: what reaches beyond its containers is refused before it starts.
		a.Source, a.Driver, a.Compose = core.SourceCompose, core.DriverCompose, core.Compose{Service: t.Service, Text: t.Compose}
	} else if a.MemoryMB == 0 {
		a.MemoryMB = t.MemoryMB
		if total := int(s.memTotal >> 20); total > 0 && a.MemoryMB > total {
			a.MemoryMB = 0 // a small machine: no limit is better than refusing
		}
	}
	if len(d.vols) == 0 && t.Compose == "" {
		d.vols = append([]core.Volume{}, t.Volumes...)
	}
	fields := map[string]bool{}
	for _, f := range t.Fields {
		fields[f.Key] = true
	}
	d.fields = map[string]string{}
	var extra []core.EnvVar
	for _, v := range d.env {
		if !fields[v.Key] {
			extra = append(extra, v)
			continue
		}
		if len(v.Value) > maxEnvValue || t.From == "" && hasControl(v.Value) {
			return core.Bad(v.Key, "bad_field", core.T("Please use one line of normal text here.", "Lütfen buraya tek satır normal metin yazın."))
		}
		d.fields[v.Key] = v.Value
	}
	d.env = extra
	return nil
}

// insert gives the app a free slug and saves it.
func (s *Service) insert(ctx context.Context, d draft) (core.App, error) {
	s.saving.Lock()
	defer s.saving.Unlock()
	if err := s.fit(ctx, d.app, shareOf(d.app, false)); err != nil {
		return d.app, err
	}
	app, base, tries := d.app, slugFor(d.app.Name), 50
	if d.slug != "" {
		base, tries = d.slug, 1
	}
	for n := 1; n <= tries; n++ {
		app.Slug = slugTry(base, n)
		var taken bool
		if err := s.st.DB.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM apps WHERE slug=?)`, app.Slug).Scan(&taken); err != nil {
			return app, err
		}
		if taken {
			continue
		}
		env := d.env
		if d.template != nil {
			made, err := d.template.Render(app.Slug, d.fields)
			if err != nil {
				return app, err
			}
			env = merge(made, d.env)
			if err := checkEnv(env); err != nil {
				return app, err
			}
		}
		err := s.st.CreateApp(ctx, app, env, d.vols)
		if store.IsUnique(err) { // somebody took the name in this very moment
			continue
		}
		if store.IsForeignKey(err) { // the repository was removed in this very moment
			return app, core.ErrNotFound.With(err)
		}
		if err == nil && d.upload != "" {
			if err = s.o.Code.Give(ctx, d.upload, app.CreatedBy, app.ID); err != nil { // used in this very moment
				err = errors.Join(err, s.st.DeleteApp(context.WithoutCancel(ctx), app.ID))
			}
		}
		return app, err
	}
	if d.slug != "" {
		return app, core.Conflict("name_taken", core.Tf("There is already an app with the short name %s, perhaps one you may not see. Please choose another one.", "Kısa adı %s olan bir uygulama zaten var, belki de göremediğiniz bir uygulama. Lütfen başka bir ad seçin.", d.slug))
	}
	return app, core.Conflict("name_taken", core.T("There are already many apps with this name. Please choose another one.", "Bu adda zaten çok sayıda uygulama var. Lütfen başka bir ad seçin."))
}

// merge puts the person's own variables over the ones of the template.
func merge(base, over []core.EnvVar) []core.EnvVar {
	out := append([]core.EnvVar{}, base...)
	at := map[string]int{}
	for i, v := range out {
		at[v.Key] = i
	}
	for _, v := range over {
		if i, ok := at[v.Key]; ok {
			out[i] = v
		} else {
			out = append(out, v)
		}
	}
	return out
}
