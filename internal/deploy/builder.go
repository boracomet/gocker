package deploy

import (
	"context"
	"log/slog"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/httpx"
)

// Making a version out of code needs far more memory than running it. So one strong machine can do that for all of
// them, and the finished version is copied to the machine its app runs on.

// SettingBuilds is the settings key of the machine that makes the versions.
const SettingBuilds = "apps.builds"

// buildsOn says where that happens: "" where the app runs, "panel" on the panel's own machine, else on this server.
type buildsOn struct {
	On string `json:"on"`
}

const onPanel = "panel"

func (b buildsOn) server() string {
	if b.On == onPanel {
		return ""
	}
	return b.On
}

// buildsOn returns the setting. A server that was removed since does not count any more.
func (s *Service) buildsOn(ctx context.Context) (b buildsOn, err error) {
	_, err = s.st.Setting(ctx, SettingBuilds, &b)
	if err == nil && b.On != "" && s.o.Drivers.Get(core.Place(core.DriverDocker, b.server())) == nil {
		b.On = ""
	}
	return b, err
}

// builder returns the machine that makes the version when it is not the one the app runs on, else nil.
func (r *rollout) builder(ctx context.Context) (from mover, id string, err error) {
	b, err := r.s.buildsOn(ctx)
	id = b.server()
	if err != nil || b.On == "" || id == r.d.ServerID || r.app.Driver != core.DriverDocker {
		return nil, "", err
	}
	drv, err := r.s.driver(ctx, core.Place(r.app.Driver, id))
	if err != nil {
		slog.Warn("the machine that makes the versions does not answer", "server", id, "err", err)
		return nil, "", core.Unavailable("builder_away", join(core.T(
			"The machine chosen to make new versions does not answer. Look at it under Servers, or choose another one there:",
			"Yeni sürümleri hazırlaması için seçilen makine yanıt vermiyor. Sunucular sayfasında ona bakın ya da orada başka bir makine seçin:"), r.s.whereText(id)))
	}
	src, ok := drv.(mover)
	dst, ok2 := r.drv.(mover)
	if !ok || !ok2 {
		return nil, "", nil
	}
	there, err := src.Machine(ctx)
	if err != nil {
		return nil, "", err
	}
	here, err := dst.Machine(ctx)
	switch {
	case err != nil:
		return nil, "", err
	case here.ID != "" && here.ID == there.ID: // two addresses of the same one
		return nil, "", nil
	case here.Platform != there.Platform:
		r.say(core.Tf("The app's own machine makes this version: its processor (%s) is of another kind than that of the machine chosen for it (%s).",
			"Bu sürümü uygulamanın kendi makinesi hazırlıyor: işlemcisi (%s), bunun için seçilen makineninkinden (%s) farklı türde.", here.Platform, there.Platform))
		return nil, "", nil
	}
	return src, id, nil
}

// produce makes the version, here or on the machine chosen for that.
func (r *rollout) produce(ctx context.Context, req core.BuildRequest) (string, error) {
	failed := core.T("The build did not finish. The last lines of the log usually say why.",
		"Hazırlama işlemi tamamlanamadı. Nedenini genellikle günlüğün son satırları söyler.")
	from, id, err := r.builder(ctx)
	if err != nil {
		return "", err
	}
	if from == nil {
		artifact, err := r.drv.Build(ctx, req, r.log)
		return artifact, plain(err, "build_failed", failed)
	}
	r.say(join(core.T("It is made on:", "Hazırlandığı makine:"), r.s.whereText(id)))
	artifact, err := from.Build(ctx, req, r.log)
	if err != nil {
		return "", plain(err, "build_failed", failed)
	}
	defer func() { // nothing runs there from it
		bg, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
		defer cancel()
		if err := from.RemoveArtifact(bg, artifact); err != nil {
			slog.Warn("version stays on the machine that made it", "app", r.app.ID, "server", id, "artifact", artifact, "err", err)
		}
	}()
	r.say(join(core.T("Copying it to:", "Kopyalandığı makine:"), r.s.whereText(r.d.ServerID)))
	if err := copyImage(ctx, from, r.drv.(mover), artifact); err != nil {
		return "", plain(err, "copy_failed", core.T(
			"The version is ready, but it could not be copied to the machine of the app. Check that both machines can be reached and have room on their disks, then publish again.",
			"Sürüm hazır, ama uygulamanın makinesine kopyalanamadı. İki makineye de ulaşılabildiğini ve disklerinde yer olduğunu kontrol edip yeniden yayınlayın."))
	}
	return artifact, nil
}

func (s *Service) getBuilds(c *gin.Context) {
	b, err := s.buildsOn(c.Request.Context())
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, b)
}

func (s *Service) putBuilds(c *gin.Context) {
	var b buildsOn
	if !httpx.Bind(c, &b) {
		return
	}
	ctx := c.Request.Context()
	if b.On != "" {
		if s.o.Drivers.Get(core.Place(core.DriverDocker, b.server())) == nil {
			httpx.Fail(c, errNoServer)
			return
		}
		if _, err := s.driver(ctx, core.Place(core.DriverDocker, b.server())); err != nil {
			httpx.Fail(c, err)
			return
		}
	}
	if err := s.st.SetSetting(ctx, SettingBuilds, b); err != nil {
		httpx.Fail(c, err)
		return
	}
	s.o.Audit.Record(ctx, httpx.User(c), "builds.update", "settings", SettingBuilds, map[string]any{"on": b.On})
	httpx.OK(c, b)
}
