package deploy

import (
	"context"
	"errors"
	"slices"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/httpx"
	"github.com/boracomet/gocker/internal/store"
)

// patchBody holds what can be changed later. Source, driver and repository stay as they were.
type patchBody struct {
	Name        *string   `json:"name"`
	Branch      *string   `json:"branch"`
	TagPattern  *string   `json:"tagPattern"`
	RootDir     *string   `json:"rootDir"`
	Watch       *[]string `json:"watch"`
	BuildMethod *string   `json:"buildMethod"`
	Dockerfile  *string   `json:"dockerfile"`
	BuildCmd    *string   `json:"buildCmd"`
	RunCmd      *string   `json:"runCmd"`
	BeforeCmd   *string   `json:"beforeCmd"`
	Image       *string   `json:"image"`
	Port        *int      `json:"port"`
	Web         *bool     `json:"web"`
	HealthPath  *string   `json:"healthPath"`
	AutoDeploy  *bool     `json:"autoDeploy"`
	MemoryMB    *int      `json:"memoryMb"`
	CPUMilli    *int      `json:"cpuMilli"`
	NoIndex     *bool     `json:"noIndex"`
	SleepAfter  *int      `json:"sleepAfter"`
	Copies      *int      `json:"copies"`
	CopiesMax   *int      `json:"copiesMax"`
	AlsoOn      *[]string `json:"alsoOn"`
	Compose     struct {
		File    *string `json:"file"`
		Service *string `json:"service"`
		Trusted *bool   `json:"trusted"`
	} `json:"compose"`

	Tags          *[]string `json:"tags"`
	EnvironmentID *string   `json:"environmentId"` // "" takes the app out of its project
}

func set[T any](to *T, from *T) {
	if from != nil {
		*to = *from
	}
}

func (b patchBody) apply(a *core.App) {
	set(&a.Name, b.Name)
	if a.HasCode() {
		set(&a.Branch, b.Branch)
		set(&a.TagPattern, b.TagPattern)
		set(&a.RootDir, b.RootDir)
		set(&a.BuildMethod, b.BuildMethod)
		set(&a.Dockerfile, b.Dockerfile)
		set(&a.BuildCmd, b.BuildCmd)
		set(&a.AutoDeploy, b.AutoDeploy)
		if b.Watch != nil {
			a.Watch = watchList(*b.Watch)
		}
	} else {
		set(&a.Image, b.Image)
		set(&a.AutoDeploy, b.AutoDeploy) // for an app from a compose file checkApp takes it back
	}
	set(&a.RunCmd, b.RunCmd)
	set(&a.BeforeCmd, b.BeforeCmd)
	set(&a.Port, b.Port)
	set(&a.Web, b.Web)
	set(&a.HealthPath, b.HealthPath)
	set(&a.MemoryMB, b.MemoryMB)
	set(&a.CPUMilli, b.CPUMilli)
	set(&a.NoIndex, b.NoIndex)
	set(&a.SleepAfter, b.SleepAfter)
	set(&a.Copies, b.Copies)
	set(&a.CopiesMax, b.CopiesMax)
	if a.CopiesMax == a.Copies { // the same as a fixed number
		a.CopiesMax = 0
	}
	if b.AlsoOn != nil {
		a.AlsoOn = alsoOn(*b.AlsoOn)
	}
	if a.Driver == core.DriverCompose {
		set(&a.Compose.File, b.Compose.File)
		set(&a.Compose.Service, b.Compose.Service)
		if a.Compose.Project == "" { // one that existed before uses the machine anyway
			set(&a.Compose.Trusted, b.Compose.Trusted)
		}
	}
}

// inCompose refuses what the compose file of an app says itself, instead of forgetting it silently.
func (b patchBody) inCompose() error {
	number := func(n *int) bool { return n != nil && *n != 0 }
	if number(b.MemoryMB) || number(b.CPUMilli) {
		return errComposeLimits
	}
	for name, v := range map[string]*string{"buildMethod": b.BuildMethod, "dockerfile": b.Dockerfile, "buildCmd": b.BuildCmd, "runCmd": b.RunCmd, "beforeCmd": b.BeforeCmd, "image": b.Image} {
		if v != nil && *v != "" {
			return core.Bad(name, "in_compose_file", core.T("This app has several containers. Its compose file says how they are built and started, so change that there.",
				"Bu uygulamanın birkaç konteyneri var. Nasıl hazırlanıp başlatılacakları compose dosyasında yazar; bunu orada değiştirin."))
		}
	}
	return nil
}

var errComposeLimits = core.Bad("memoryMb", "in_compose_file", core.T(
	"The limits of an app with several containers belong in its compose file, under mem_limit and cpus.",
	"Birkaç konteynerli bir uygulamanın sınırları compose dosyasına yazılır: mem_limit ve cpus."))

// changes names the fields that differ and tells whether the running version has to be replaced to use them.
func changes(old, now core.App) (fields []string, needsDeploy bool) {
	for _, f := range []struct {
		name    string
		differs bool
		deploy  bool
	}{
		{"name", old.Name != now.Name, false},
		{"branch", old.Branch != now.Branch && now.TagPattern == "", true},
		{"tagPattern", old.TagPattern != now.TagPattern, true},
		{"rootDir", old.RootDir != now.RootDir, true},
		{"buildMethod", old.BuildMethod != now.BuildMethod, true},
		{"dockerfile", old.Dockerfile != now.Dockerfile, true},
		{"buildCmd", old.BuildCmd != now.BuildCmd, true},
		{"runCmd", old.RunCmd != now.RunCmd, true},
		{"beforeCmd", old.BeforeCmd != now.BeforeCmd, false}, // it is for the next version
		{"image", old.Image != now.Image, true},
		{"port", old.Port != now.Port, true},
		{"web", old.Web != now.Web, false},
		{"healthPath", old.HealthPath != now.HealthPath, false},
		{"autoDeploy", old.AutoDeploy != now.AutoDeploy, false},
		{"watch", old.Watch != now.Watch, false},
		{"memoryMb", old.MemoryMB != now.MemoryMB, true},
		{"cpuMilli", old.CPUMilli != now.CPUMilli, true},
		{"noIndex", old.NoIndex != now.NoIndex, false},
		{"sleepAfter", old.SleepAfter != now.SleepAfter, false},
		{"copies", old.Copies != now.Copies, false},
		{"copiesMax", old.CopiesMax != now.CopiesMax, false},
		{"alsoOn", old.AlsoOn != now.AlsoOn, false},
		{"tags", old.Tags != now.Tags, false},
		{"composeFile", old.Compose.File != now.Compose.File, true},
		{"composeService", old.Compose.Service != now.Compose.Service, true},
		{"trusted", old.Compose.Trusted != now.Compose.Trusted, true},
	} {
		if f.differs {
			fields = append(fields, f.name)
			needsDeploy = needsDeploy || f.deploy
		}
	}
	return fields, needsDeploy
}

// otherProgram tells whether a change makes an app that may use the machine start something else.
func otherProgram(old, now core.App) bool {
	return old.Compose.File != now.Compose.File || (now.Compose.Trusted && !old.Compose.Trusted) || old.Branch != now.Branch || old.TagPattern != now.TagPattern || old.RootDir != now.RootDir || old.BuildCmd != now.BuildCmd || old.RunCmd != now.RunCmd || old.BeforeCmd != now.BeforeCmd
}

func (s *Service) patchApp(c *gin.Context) {
	if _, _, ok := s.app(c, core.LevelManage); !ok {
		return
	}
	var b patchBody
	if !httpx.Bind(c, &b) {
		return
	}
	ctx, p := c.Request.Context(), httpx.User(c)
	app, needsDeploy, err := s.saveApp(ctx, p, c.Param("id"), b)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	if !app.Web || app.Port == 0 {
		s.endShare(app.ID)
	}
	s.tellNow(ctx, app, nil)
	v, err := s.view(ctx, p, app)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, gin.H{"item": v, "needsDeploy": needsDeploy})
}

// saveApp puts the changes on top of what is stored right now, not of what was there when the request began.
func (s *Service) saveApp(ctx context.Context, p *core.Principal, id string, b patchBody) (app core.App, needsDeploy bool, err error) {
	s.saving.Lock()
	defer s.saving.Unlock()
	old, err := s.st.App(ctx, id)
	if err != nil {
		return app, false, err
	}
	app = old
	if old.Driver == core.DriverCompose {
		if err := b.inCompose(); err != nil {
			return app, false, err
		}
	}
	b.apply(&app)
	if b.Tags != nil {
		if app.Tags, err = checkTags(*b.Tags); err != nil {
			return app, false, err
		}
	}
	if err := checkApp(&app); err != nil {
		return app, false, err
	}
	if app.AutoDeploy && !app.HasCode() && (!old.AutoDeploy || app.Image != old.Image) {
		if err := checkSelfUpdate(app, s.isDatabase(app)); err != nil {
			return app, false, err
		}
	}
	if otherProgram(old, app) {
		if err := onHost(p, app); err != nil {
			return app, false, err
		}
	}
	if app.Preview.Of != "" && app.OnMachine() { // whoever writes the request would get the machine with it
		return app, false, errPreviewMachine
	}
	if app.MemoryMB != old.MemoryMB || app.CPUMilli != old.CPUMilli {
		if err := s.checkLimits(app); err != nil {
			return app, false, err
		}
	}
	if app.BuildMethod != old.BuildMethod || app.RootDir != old.RootDir {
		vols, err := s.st.Volumes(ctx, id)
		if err != nil {
			return app, false, err
		}
		if err := checkCodeFolder(app, vols); err != nil && checkCodeFolder(old, vols) == nil {
			return app, false, err
		}
	}
	if err := s.checkCopies(ctx, app); err != nil {
		return app, false, err
	}
	if err := s.checkSpread(ctx, p, old, &app); err != nil {
		return app, false, err
	}
	if err := s.checkSleep(ctx, old, app); err != nil {
		return app, false, err
	}
	fields, needsDeploy := changes(old, app)
	if b.EnvironmentID != nil {
		other, err := s.replace(ctx, p, &app, *b.EnvironmentID)
		if err != nil {
			return app, false, err
		}
		needsDeploy = needsDeploy || other
	}
	if app.EnvironmentID != old.EnvironmentID {
		fields = append(fields, "environment")
	}
	for _, name := range fields {
		if old.FromFile.Has(name) {
			return app, false, inAppFile(name)
		}
	}
	if len(fields) > 0 {
		if err := s.fitApp(ctx, app); err != nil {
			return app, false, err
		}
		if err := errors.Join(s.st.UpdateApp(ctx, app), s.st.SetAppEnvironment(ctx, id, app.EnvironmentID)); err != nil {
			return app, false, err
		}
		s.o.Audit.Record(ctx, p, "app.update", "app", app.ID, map[string]any{"name": app.Name, "fields": fields})
		s.applyRoutes(ctx)
		if app.AutoDeploy && !old.AutoDeploy {
			if err := s.st.ForgetImageNews(ctx, id); err != nil {
				return app, false, err
			}
		}
		if app.CopiesMax > 0 && old.CopiesMax == 0 { // it goes on from the number that runs
			app.CopiesNow = old.CopiesNow
			if _, err := s.st.SetCopiesNow(ctx, app, old.Copies); err != nil {
				return app, false, err
			}
		}
		if app.CopiesMax > 0 || old.CopiesMax > 0 {
			s.forgetLoad(id)
		}
		if app.Copies != old.Copies || app.CopiesMax != old.CopiesMax || app.AlsoOn != old.AlsoOn {
			s.checkSoon()
		}
		if app.Asleep() && (app.SleepAfter == 0 || s.restless(app) != nil) {
			s.wakeSoon(id)
		}
		if s.direct(app) != s.direct(old) {
			s.leadAgain(app)
		}
	}
	app, err = s.st.App(ctx, id)
	if err == nil && app.Room != old.Room {
		s.moveRooms(context.WithoutCancel(ctx), []string{id})
	}
	return app, needsDeploy, err
}

func (s *Service) getEnv(c *gin.Context) {
	app, p, ok := s.app(c, core.LevelManage)
	if !ok {
		return
	}
	env, err := s.st.Env(c.Request.Context(), app.ID)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	given, err := s.st.GivenEnv(c.Request.Context(), app.EnvironmentID)
	if app.Preview.Of != "" { // what its app lets it have
		if given, err = s.st.StartEnv(c.Request.Context(), app); err == nil {
			given = slices.DeleteFunc(given, func(v core.EnvVar) bool {
				return slices.ContainsFunc(env, func(o core.EnvVar) bool { return o.Key == v.Key })
			})
		}
	}
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	f, err := s.versionFile(c.Request.Context(), app.CurrentID)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	to := []reaches{}
	if app.CurrentID == "" {
		if to, err = s.reaches(c.Request.Context(), p, app); err != nil {
			httpx.Fail(c, err)
			return
		}
	}
	httpx.OK(c, gin.H{"items": unseen(env), "reaches": to, "given": unseen(given), "fromFile": f.WithEnv([]core.EnvVar{})})
}

// errNoList stops a request that forgot its list. Read as an empty one it would delete everything.
var errNoList = core.Bad("items", "missing_items", core.T(
	"The list is missing, so nothing was changed. Send an empty list to remove everything.",
	"Liste eksik, bu yüzden hiçbir şey değiştirilmedi. Her şeyi kaldırmak için boş bir liste gönderin."))

type envItem struct {
	Key    string  `json:"key"`
	Value  *string `json:"value"` // null keeps the old one
	Secret bool    `json:"secret"`
	Build  *bool   `json:"build"`  // missing keeps the old one: older clients do not know it
	Shared *string `json:"shared"` // the shared variable to take the value from; missing keeps it as long as the value stays
}

func (s *Service) putEnv(c *gin.Context) {
	app, p, ok := s.app(c, core.LevelManage)
	if !ok {
		return
	}
	if err := onHost(p, app); err != nil {
		httpx.Fail(c, err) // a variable such as NODE_OPTIONS or PATH can start any program
		return
	}
	var b struct {
		Items []envItem `json:"items"`
	}
	if !httpx.Bind(c, &b) {
		return
	}
	if b.Items == nil {
		httpx.Fail(c, errNoList)
		return
	}
	ctx := c.Request.Context()
	changed, err := s.saveEnv(ctx, p, app.ID, b.Items)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	if len(changed) > 0 {
		s.o.Audit.Record(ctx, p, "app.env", "app", app.ID, map[string]any{"name": app.Name, "keys": changed}) // names only
	}
	httpx.OK(c, gin.H{"needsDeploy": len(changed) > 0})
}

// saveEnv replaces the variables of an app and names those that are different now.
func (s *Service) saveEnv(ctx context.Context, p *core.Principal, appID string, items []envItem) (changed []string, err error) {
	s.saving.Lock()
	defer s.saving.Unlock()
	old, err := s.st.Env(ctx, appID)
	if err != nil {
		return nil, err
	}
	shared, err := s.sharedByKey(ctx)
	if err != nil {
		return nil, err
	}
	env, changed, err := mergeEnv(p, old, items, shared)
	if err != nil || len(changed) == 0 {
		return nil, err
	}
	return changed, s.st.SetEnv(ctx, appID, env)
}

// mergeEnv makes the new list out of the old one and what somebody sent, and names the variables that are different.
func mergeEnv(p *core.Principal, old []core.EnvVar, items []envItem, shared map[string]store.SharedVar) (env []core.EnvVar, changed []string, err error) {
	before := map[string]core.EnvVar{}
	for _, v := range old {
		before[v.Key] = v
	}
	env = make([]core.EnvVar, 0, len(items))
	for _, v := range items {
		now := core.EnvVar{Key: v.Key, Secret: v.Secret}
		was, known := before[v.Key]
		switch {
		case v.Shared != nil:
			now.Shared = *v.Shared
		case v.Value == nil || *v.Value == was.Value:
			now.Shared = was.Shared
		}
		if now.Shared != "" {
			if err := take(&now, shared, now.Shared == was.Shared || p.Can(core.CapSettings)); err != nil {
				return nil, nil, err
			}
		}
		if now.Build = was.Build; v.Build != nil {
			now.Build = *v.Build
		}
		now.Build = now.Build && now.Secret // the others are there while building anyway
		switch {
		case now.Shared != "":
		case v.Value != nil:
			now.Value = *v.Value
		case known && was.Shared == "" && (v.Secret || !was.Secret):
			now.Value = was.Value
		default: // new, or a secret that would become readable
			return nil, nil, core.Bad("env", "missing_value", core.Tf("Please type the value of %s.", "Lütfen %s değişkeninin değerini yazın.", cut(v.Key, 40)))
		}
		env = append(env, now)
	}
	if err := checkEnv(env); err != nil {
		return nil, nil, err
	}
	for _, v := range env {
		if was, known := before[v.Key]; !known || was != v {
			changed = append(changed, v.Key)
		}
		delete(before, v.Key)
	}
	for key := range before { // removed
		changed = append(changed, key)
	}
	slices.Sort(changed)
	return env, changed, nil
}

func (s *Service) putVolumes(c *gin.Context) {
	app, p, ok := s.app(c, core.LevelManage)
	if !ok {
		return
	}
	if app.Driver == core.DriverCompose {
		httpx.Fail(c, core.Conflict("in_compose_file", core.T(
			"The storage of this app is described in its compose file. Change it there.",
			"Bu uygulamanın depolama alanları compose dosyasında yazılı. Orada değiştirin.")))
		return
	}
	if err := onHost(p, app); err != nil {
		httpx.Fail(c, err)
		return
	}
	var b struct {
		Items []core.Volume `json:"items"`
	}
	if !httpx.Bind(c, &b) {
		return
	}
	if b.Items == nil {
		httpx.Fail(c, errNoList)
		return
	}
	if err := checkVolumes(b.Items); err != nil {
		httpx.Fail(c, err)
		return
	}
	ctx, now := c.Request.Context(), b.Items
	if was, err := s.st.Volumes(ctx, app.ID); err != nil {
		httpx.Fail(c, err)
		return
	} else if err := checkCodeFolder(app, now); err != nil && checkCodeFolder(app, was) == nil { // an older app may live with it
		httpx.Fail(c, err)
		return
	}
	slices.SortFunc(now, func(a, b core.Volume) int { return strings.Compare(a.Name, b.Name) })
	changed, err := s.saveVolumes(ctx, app.ID, now)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	if changed {
		s.o.Audit.Record(ctx, p, "app.volumes", "app", app.ID, map[string]any{"name": app.Name, "volumes": now})
	}
	httpx.OK(c, gin.H{"items": now, "needsDeploy": changed})
}

func (s *Service) saveVolumes(ctx context.Context, appID string, now []core.Volume) (changed bool, err error) {
	s.saving.Lock()
	defer s.saving.Unlock()
	old, err := s.st.Volumes(ctx, appID)
	if err != nil || slices.Equal(old, now) {
		return false, err
	}
	if app, err := s.st.App(ctx, appID); err != nil {
		return false, err
	} else if app.FromFile.Has("volumes") {
		return false, inAppFile("volumes")
	} else if len(now) > 0 && app.Several() {
		return false, errDataCopies
	} else if len(now) > 0 && len(app.Others()) > 0 {
		return false, errDataSpread
	}
	folders, err := s.st.HostFolders(ctx, appID)
	if err == nil {
		err = besides(folders, now)
	}
	if err != nil {
		return false, err
	}
	files, err := s.st.ConfigFiles(ctx, appID)
	if err != nil {
		return false, err
	}
	for _, f := range files {
		if err := apart(nil, now, f.Path); err != nil {
			return false, err
		}
	}
	if err := s.notePastVolumes(ctx, appID, old); err != nil {
		return false, err
	}
	return true, s.st.SetVolumes(ctx, appID, now)
}
