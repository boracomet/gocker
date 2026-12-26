package deploy

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/boracomet/gocker/internal/appfile"
	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/httpx"
)

// The code of an app may hold a file gocker.yaml with settings that belong to the code: how it is built and started,
// its port, its storage. A version always uses the file it was built with, also when somebody goes back to it. The
// settings of the live version are shown in the panel and can only be changed in the file; what the panel said before
// waits underneath, and counts again when a version comes without them.

func inAppFile(field string) *core.Error {
	return &core.Error{Status: 409, Code: "in_app_file", Field: field, Message: core.T(
		"This setting comes from the file gocker.yaml in the code. Change it there.",
		"Bu ayar koddaki gocker.yaml dosyasından geliyor. Orada değiştirin.")}
}

// inFile says that a mistake is in the file and not in the panel.
func inFile(err error) error {
	var known *core.Error
	if !errors.As(err, &known) {
		return err
	}
	e := *known
	e.Message = join(core.T("In the file gocker.yaml:", "gocker.yaml dosyasında:"), known.Message)
	return &e
}

// versionFile returns the file a version was built with.
func (s *Service) versionFile(ctx context.Context, deploymentID string) (f appfile.File, err error) {
	if deploymentID == "" {
		return f, nil
	}
	text, err := s.st.VersionSettings(ctx, deploymentID)
	if err != nil || text == "" {
		return f, err
	}
	return appfile.Parse(text)
}

// follow makes this version one with such a file, "" = it has none.
func (r *rollout) follow(ctx context.Context, text string) error {
	f, err := appfile.Parse(text)
	if err != nil {
		return err
	}
	if r.vols, err = f.Apply(&r.app, r.vols); err != nil {
		return err
	}
	r.file = f
	names := r.app.FromFile.Names()
	if len(names) == 0 {
		return r.s.st.SetVersionSettings(ctx, r.d.ID, "") // built again, it may have had one before
	}
	if err := r.s.checkFile(ctx, &r.app, r.vols); err != nil {
		return inFile(err)
	}
	if err := checkEnv(f.WithEnv(r.env)); err != nil {
		return inFile(err)
	}
	if r.app.FromFile.Has("volumes") { // said, not refused: a Dockerfile in the code may use this folder for data only
		var e *core.Error
		if errors.As(checkCodeFolder(r.app, r.vols), &e) {
			r.say(e.Message)
		}
	}
	r.say(core.Tf("Settings from gocker.yaml: %s", "gocker.yaml dosyasından alınan ayarlar: %s", strings.Join(names, ", ")))
	return r.s.st.SetVersionSettings(ctx, r.d.ID, text)
}

// checkFile looks at an app and its storage as they are with the file.
func (s *Service) checkFile(ctx context.Context, app *core.App, vols []core.Volume) error {
	if err := checkApp(app); err != nil {
		return err
	}
	folders, err := s.st.HostFolders(ctx, app.ID)
	if err == nil {
		err = foldersFit(*app, folders)
	}
	if err == nil {
		err = besides(folders, vols)
	}
	if err != nil || !app.FromFile.Has("volumes") {
		return err
	}
	if err := checkVolumes(vols); err != nil {
		return err
	}
	if len(vols) > 0 && app.Several() {
		return errDataCopies
	}
	if len(vols) > 0 && len(app.Others()) > 0 {
		return errDataSpread
	}
	files, err := s.st.StartFiles(ctx, *app)
	for _, one := range files {
		if err := apart(nil, vols, one.Path); err != nil {
			return err
		}
	}
	return err
}

// complete adds to the description of a version that is about to start what its own code says and what people wrote
// for it here.
func (s *Service) complete(ctx context.Context, spec core.InstanceSpec) (core.InstanceSpec, error) {
	now, err := s.st.App(ctx, spec.App.ID)
	if err != nil && !errors.Is(err, core.ErrNotFound) {
		return spec, err
	}
	spec.App.Room = now.Room // the project may have changed since the app was read
	if spec.Apart, err = s.st.Apart(ctx, spec.App); err != nil || spec.App.Driver == core.DriverCompose {
		return spec, err
	}
	f, err := s.versionFile(ctx, spec.DeploymentID)
	if err != nil {
		return spec, err
	}
	if spec.Volumes, err = f.Apply(&spec.App, spec.Volumes); err != nil {
		return spec, err
	}
	if err := s.addFolders(ctx, &spec); err != nil {
		return spec, err
	}
	spec.Env = f.WithEnv(spec.Env)
	if spec.Open, err = s.morePorts(ctx, spec.App); err != nil {
		return spec, err
	}
	if spec.DeploymentID != "" {
		d, err := s.st.Deployment(ctx, spec.DeploymentID)
		if err != nil {
			return spec, err
		}
		spec.MadeFor, spec.Env = d.MadeFor, introduce(spec.App, d, spec.Env)
	}
	spec.Files, err = s.st.StartFiles(ctx, spec.App)
	return spec, err
}

// introduce tells a version who it is, for its error reports and for the comment a preview leaves at its request. What
// people chose under the same name wins.
func introduce(app core.App, d core.Deployment, env []core.EnvVar) []core.EnvVar {
	for _, v := range []core.EnvVar{{Key: "GOCKER_VERSION", Value: strconv.Itoa(d.Number)}, {Key: "GOCKER_COMMIT", Value: d.CommitSHA}, {Key: "GOCKER_REQUEST", Value: strconv.Itoa(app.Preview.Number)}} {
		if v.Value != "" && v.Value != "0" && !slices.ContainsFunc(env, func(x core.EnvVar) bool { return x.Key == v.Key }) {
			env = append(env, v)
		}
	}
	return env
}

// keepSettings writes the settings of the version that is live now into the app, where the panel and everything else
// that works with the app finds them.
func (s *Service) keepSettings(ctx context.Context, d core.Deployment) error {
	f, err := s.versionFile(ctx, d.ID)
	if err != nil {
		return err
	}
	s.saving.Lock()
	defer s.saving.Unlock()
	old, err := s.st.App(ctx, d.AppID)
	if err != nil {
		return err
	}
	was, err := s.st.Volumes(ctx, d.AppID)
	if err != nil {
		return err
	}
	now := old
	vols, err := f.Apply(&now, was)
	if err != nil {
		return err
	}
	if now == old && slices.Equal(was, vols) {
		return nil
	}
	if err := s.checkFile(ctx, &now, vols); err != nil {
		return err
	}
	if !slices.Equal(was, vols) {
		if err := errors.Join(s.notePastVolumes(ctx, d.AppID, was), s.st.SetVolumes(ctx, d.AppID, vols)); err != nil {
			return err
		}
	}
	return s.st.UpdateApp(ctx, now)
}

// getAppFile writes the file that says what the app is set to now, for somebody who wants to keep it with the code.
func (s *Service) getAppFile(c *gin.Context) {
	app, _, ok := s.app(c, core.LevelManage)
	if !ok {
		return
	}
	if app.Driver == core.DriverCompose || !app.HasCode() {
		httpx.Fail(c, core.Conflict("no_code", core.T(
			"Only an app that is built from its own code can bring its settings along.",
			"Ayarlarını yalnızca kendi kodundan hazırlanan bir uygulama yanında getirebilir.")))
		return
	}
	text, hidden, err := s.writeFile(c.Request.Context(), app)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, gin.H{"text": text, "hidden": hidden})
}

func (s *Service) writeFile(ctx context.Context, app core.App) (text string, hidden []string, err error) {
	env, err := s.st.Env(ctx, app.ID)
	if err != nil {
		return "", nil, err
	}
	vols, err := s.st.Volumes(ctx, app.ID)
	if err != nil {
		return "", nil, err
	}
	f, err := s.versionFile(ctx, app.CurrentID)
	if err != nil {
		return "", nil, err
	}
	given, err := s.st.GivenEnv(ctx, app.EnvironmentID)
	if err != nil {
		return "", nil, err
	}
	env = f.WithEnv(env)
	text, hidden, err = appfile.Write(app, env, vols)
	for _, v := range given { // another project would not have them
		if !slices.ContainsFunc(env, func(o core.EnvVar) bool { return o.Key == v.Key }) {
			hidden = append(hidden, v.Key)
		}
	}
	return text, hidden, err
}
