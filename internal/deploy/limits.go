package deploy

import (
	"context"
	"maps"
	"slices"
	"strconv"

	"github.com/gin-gonic/gin"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/httpx"
)

// A project can have limits for all its apps together. What counts is what the settings of the apps allow, also while
// they are stopped, and every copy counts. Whatever makes an app bigger or brings one in goes through fit, with
// Service.saving held, so that two requests at the same moment cannot both take the last of it.

// portion is what one app takes of the limits of its project.
type portion struct {
	Apps     int `json:"apps"`
	MemoryMB int `json:"memoryMb"`
	CPUMilli int `json:"cpuMilli"`

	runs             int  // how many of it there may be at the same time
	noMemory, noCore bool // it has no limit of its own
}

func (a portion) plus(b portion) portion {
	return portion{a.Apps + b.Apps, a.MemoryMB + b.MemoryMB, a.CPUMilli + b.CPUMilli, a.runs + b.runs, a.noMemory || b.noMemory, a.noCore || b.noCore}
}

// shareOf is that of an app with as many copies as it may ever have, on all its machines, and with a version on trial beside them.
func shareOf(a core.App, trial bool) portion {
	n := max(a.Copies, a.CopiesMax, 1) * (1 + len(a.Others()))
	if trial {
		n++
	}
	return portion{1, a.MemoryMB * n, a.CPUMilli * n, n, a.MemoryMB == 0, a.CPUMilli == 0}
}

// onTrials tells which apps have a version on trial, or one on its way there.
func (s *Service) onTrials(ctx context.Context) (map[string]bool, error) {
	all, err := s.st.Trials(ctx, "")
	s.mu.Lock()
	defer s.mu.Unlock()
	out := maps.Clone(s.trying)
	for id := range all {
		out[id] = true
	}
	return out, err
}

// fit tells whether an app may take this much of the limits of its project. What it has already is never refused.
// Service.saving must be held.
func (s *Service) fit(ctx context.Context, app core.App, now portion) error {
	if app.ProjectID == "" {
		return nil
	}
	pr, err := s.st.Project(ctx, app.ProjectID)
	if err != nil || pr.Limits == (core.ProjectLimits{}) {
		return err
	}
	all, err := s.st.Apps(ctx)
	if err != nil {
		return err
	}
	tried, err := s.onTrials(ctx)
	if err != nil {
		return err
	}
	var was, others portion
	for _, a := range all {
		switch {
		case a.ID == app.ID && a.ProjectID == pr.ID:
			was = shareOf(a, tried[a.ID])
		case a.ID == app.ID:
		case a.ProjectID == pr.ID:
			others = others.plus(shareOf(a, tried[a.ID]))
		case a.Preview.Of == app.ID: // they come along
			now = now.plus(shareOf(a, tried[a.ID]))
		}
	}
	if l := pr.Limits.Apps; l > 0 && now.Apps > was.Apps && others.Apps+now.Apps > l {
		return core.Conflict("project_full", core.Tf("The project %s may have %d apps, previews included, and has %d. Delete one, or ask somebody who looks after the panel for a higher limit.",
			"%s projesinde önizlemelerle birlikte en fazla %d uygulama olabilir, şu anda %d tane var. Birini silin ya da panele bakan birinden sınırı yükseltmesini isteyin.", pr.Name, l, others.Apps+was.Apps))
	}
	limits := []struct {
		field                 string
		limit, now, was, rest int
		none, noneBefore      bool
		write                 func(int) string
		what                  core.Text
	}{
		{"memoryMb", pr.Limits.MemoryMB, now.MemoryMB, was.MemoryMB, others.MemoryMB, now.noMemory, was.noMemory, megabytes, core.T("memory", "bellek")},
		{"cpuMilli", pr.Limits.CPUMilli, now.CPUMilli, was.CPUMilli, others.CPUMilli, now.noCore, was.noCore, coresText, core.T("processor", "işlemci")},
	}
	for _, x := range limits {
		if x.limit == 0 {
			continue
		}
		left := x.write(max(x.limit-x.rest, 0))
		if x.none && (was.Apps == 0 || !x.noneBefore || now.runs > was.runs) {
			if app.Driver != core.DriverDocker {
				return core.Bad(x.field, "project_needs_container", core.Tf(
					"The project %s has a limit for %s, so only apps in a single container fit into it. Gocker cannot count what an app with several containers or without one takes.",
					"%s projesinin %s sınırı var, bu yüzden içine yalnızca tek konteynerli uygulamalar girebilir. Gocker, birkaç konteynerli ya da konteynersiz bir uygulamanın ne kadar kullanacağını sayamaz.", pr.Name, x.what))
			}
			return core.Bad(x.field, "project_needs_limit", core.Tf(
				"The project %s has a limit for %s, so each of its apps needs one of its own. %s are left.",
				"%s projesinin %s sınırı var, bu yüzden içindeki her uygulamanın kendi sınırı olmalı. Kalan: %s.", pr.Name, x.what, left))
		}
		if x.now > x.was && x.rest+x.now > x.limit {
			return core.Bad(x.field, "project_limit", core.Tf(
				"This is too much %s for the project %s. All its apps together may use %s, %s are left for this app, and it would take %s with all its copies.",
				"%[2]s projesi için bu kadar %[1]s fazla. Bütün uygulamaları birlikte en fazla %[3]s kullanabilir, bu uygulama için %[4]s kaldı, o ise tüm kopyalarıyla %[5]s alırdı.",
				x.what, pr.Name, x.write(x.limit), left, x.write(x.now)))
		}
	}
	return nil
}

func megabytes(n int) string { return strconv.Itoa(n) + " MB" }

func coresText(milli int) string {
	return strconv.FormatFloat(float64(milli)/1000, 'f', -1, 64) + " CPU"
}

// fitApp is fit for an app with changed settings.
func (s *Service) fitApp(ctx context.Context, app core.App) error {
	tried, err := s.onTrials(ctx)
	if err != nil {
		return err
	}
	return s.fit(ctx, app, shareOf(app, tried[app.ID]))
}

// beginTry counts the version on trial from the moment it is on its way, until endTry. Then the database tells of it.
func (s *Service) beginTry(ctx context.Context, appID string) error {
	s.saving.Lock()
	defer s.saving.Unlock()
	app, err := s.st.App(ctx, appID)
	if err == nil {
		err = s.fit(ctx, app, shareOf(app, true))
	}
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.trying[appID] = true
	return nil
}

func (s *Service) endTry(appID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.trying, appID)
}

func (s *Service) putLimits(c *gin.Context) {
	var in struct {
		MemoryMB *int `json:"memoryMb"`
		CPUMilli *int `json:"cpuMilli"`
		Apps     *int `json:"apps"`
	}
	if !httpx.Bind(c, &in) {
		return
	}
	ctx, p, id := c.Request.Context(), httpx.User(c), c.Param("id")
	s.saving.Lock()
	pr, err := s.st.Project(ctx, id)
	l := pr.Limits
	if err == nil {
		set(&l.MemoryMB, in.MemoryMB)
		set(&l.CPUMilli, in.CPUMilli)
		set(&l.Apps, in.Apps)
		err = checkProjectLimits(l)
	}
	if err == nil && l != pr.Limits {
		err = s.st.SetProjectLimits(ctx, id, l)
	}
	s.saving.Unlock()
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	if l != pr.Limits {
		s.o.Audit.Record(ctx, p, "project.limits", "project", id, map[string]any{"name": pr.Name, "memoryMb": l.MemoryMB, "cpuMilli": l.CPUMilli, "apps": l.Apps})
	}
	s.answerProject(c, id)
}

func checkProjectLimits(l core.ProjectLimits) error {
	const huge = 1 << 30
	switch {
	case l.MemoryMB != 0 && (l.MemoryMB < minMemoryMB || l.MemoryMB > huge):
		return core.Bad("memoryMb", "bad_memory", core.Tf("The memory limit must be at least %d MB, or 0 for no limit.",
			"Bellek sınırı en az %d MB olmalı; sınır istemiyorsanız 0 yazın.", minMemoryMB))
	case l.CPUMilli != 0 && (l.CPUMilli < minCPUMilli || l.CPUMilli > huge):
		return core.Bad("cpuMilli", "bad_cpu", core.Tf("The processor limit must be at least %d (1000 is one core), or 0 for no limit.",
			"İşlemci sınırı en az %d olmalı (1000 bir çekirdektir); sınır istemiyorsanız 0 yazın.", minCPUMilli))
	case l.Apps < 0 || l.Apps > huge:
		return core.Bad("apps", "bad_apps", core.T("Write how many apps the project may have, or 0 for no limit.", "Projede kaç uygulama olabileceğini yazın; sınır istemiyorsanız 0 yazın."))
	}
	return nil
}

// projectUse is what the pages show beside the limits.
type projectUse struct {
	portion
	Bare int `json:"bare"` // apps without a limit of their own, where the project has one
}

func use(pr core.Project, apps []core.App, tried map[string]bool) (u projectUse) {
	for _, a := range slices.DeleteFunc(slices.Clone(apps), func(a core.App) bool { return a.ProjectID != pr.ID }) {
		x := shareOf(a, tried[a.ID])
		u.portion = u.plus(x)
		if pr.Limits.MemoryMB > 0 && x.noMemory || pr.Limits.CPUMilli > 0 && x.noCore {
			u.Bare++
		}
	}
	return u
}
