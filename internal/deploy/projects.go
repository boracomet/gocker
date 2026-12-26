package deploy

import (
	"context"
	"errors"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/gin-gonic/gin"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/httpx"
)

// A project keeps apps together. Each of its environments is one place where they run, usually a live one and one for
// tests. Variables written for a project or an environment reach every app in it, and a role can be for one of them.
// Apps in no project work as if there were none.

const (
	maxProjects     = 200
	maxEnvironments = 10
	maxGroupEnv     = 100
	maxGroupName    = 40
)

var errPlaceRight = &core.Error{Status: 403, Code: "environment_right", Field: "environmentId", Message: core.T(
	"Only somebody who may change this environment can put an app into it, because the app gets its variables.",
	"Bir uygulamayı bu ortama yalnızca ortamı değiştirebilen biri koyabilir, çünkü uygulama ortamın değişkenlerini alır.")}

// environmentLevel is what p may do with an environment. Who manages the panel's settings manages them all.
func environmentLevel(p *core.Principal, e core.Environment) core.Level {
	return max(projectLevel(p, e.ProjectID), p.EnvironmentLevel(e))
}

func projectLevel(p *core.Principal, id string) core.Level {
	if p.Can(core.CapSettings) {
		return core.LevelManage
	}
	return p.ProjectLevel(id)
}

// place puts app into the environment id, or into none. Nothing is stored yet.
func (s *Service) place(ctx context.Context, p *core.Principal, app *core.App, id string) error {
	if app.EnvironmentID == id {
		return nil
	}
	if err := onHost(p, *app); err != nil { // the variables may decide which program it starts
		return err
	}
	if id == "" {
		app.EnvironmentID, app.ProjectID = "", ""
		return nil
	}
	e, err := s.st.Environment(ctx, id)
	if err != nil && !errors.Is(err, core.ErrNotFound) {
		return err
	}
	switch l := environmentLevel(p, e); {
	case err != nil || l < core.LevelView:
		return core.Bad("environmentId", "unknown_environment", core.T("This environment does not exist any more. Reload the page and choose again.", "Bu ortam artık yok. Sayfayı yenileyip yeniden seçin."))
	case l < core.LevelManage:
		return errPlaceRight
	}
	app.EnvironmentID, app.ProjectID = e.ID, e.ProjectID
	return nil
}

// replace does that for an app that exists, and tells whether it has to be published again to get other variables.
func (s *Service) replace(ctx context.Context, p *core.Principal, app *core.App, id string) (needsDeploy bool, err error) {
	before, err := s.st.StartEnv(ctx, *app)
	if err != nil {
		return false, err
	}
	if err := s.place(ctx, p, app, id); err != nil {
		return false, err
	}
	if p.LevelOn(*app) < core.LevelManage {
		return false, core.Conflict("would_lose_access", core.T(
			"You see this app because it is in this project. Somebody with more rights has to take it out.",
			"Bu uygulamayı, bu projede olduğu için görüyorsunuz. Projeden daha yetkili birinin çıkarması gerekir."))
	}
	after, err := s.st.StartEnv(ctx, *app)
	return !sameValues(before, after), err
}

// sameValues tells whether an app would notice a difference.
func sameValues(a, b []core.EnvVar) bool {
	if len(a) != len(b) {
		return false
	}
	for _, v := range a {
		if !slices.ContainsFunc(b, func(o core.EnvVar) bool { return o.Key == v.Key && o.Value == v.Value }) {
			return false
		}
	}
	return true
}

// placeNames maps the ID of every environment to what people call it.
func (s *Service) placeNames(ctx context.Context) (map[string]string, error) {
	list, err := s.st.Projects(ctx)
	out := map[string]string{}
	for _, p := range list {
		for _, e := range p.Environments {
			out[e.ID] = p.Name + " / " + e.Name
		}
	}
	return out, err
}

type projectView struct {
	core.Project
	Level        core.Level        `json:"level"`
	Used         projectUse        `json:"used"`
	Environments []environmentView `json:"environments"`
}

type environmentView struct {
	core.Environment
	Level core.Level `json:"level"`
	Used  int        `json:"used"` // by how many apps
	Apps  []groupApp `json:"apps"` // those the person may see
}

type groupApp struct {
	ID    string     `json:"id"`
	Name  string     `json:"name"`
	Level core.Level `json:"level"`
}

// projectViews shows what p may see: a project with rights on it, and one that holds an app p may see.
func (s *Service) projectViews(ctx context.Context, p *core.Principal) ([]projectView, error) {
	list, err := s.st.Projects(ctx)
	if err != nil {
		return nil, err
	}
	apps, err := s.st.Apps(ctx)
	if err != nil {
		return nil, err
	}
	tried, err := s.onTrials(ctx)
	if err != nil {
		return nil, err
	}
	out := []projectView{}
	for _, pr := range list {
		v := projectView{Project: pr, Level: projectLevel(p, pr.ID), Used: use(pr, apps, tried), Environments: []environmentView{}}
		for _, e := range pr.Environments {
			ev := environmentView{Environment: e, Level: environmentLevel(p, e), Apps: []groupApp{}}
			for _, a := range apps {
				if a.EnvironmentID != e.ID {
					continue
				}
				ev.Used++
				if a.Preview.Of != "" { // they come and go with their app
					continue
				}
				if l := p.LevelOn(a); l >= core.LevelView {
					ev.Apps = append(ev.Apps, groupApp{a.ID, a.Name, l})
				}
			}
			if ev.Level >= core.LevelView || len(ev.Apps) > 0 {
				v.Environments = append(v.Environments, ev)
			}
		}
		if v.Level >= core.LevelView || len(v.Environments) > 0 {
			out = append(out, v)
		}
	}
	return out, nil
}

func (s *Service) listProjects(c *gin.Context) {
	items, err := s.projectViews(c.Request.Context(), httpx.User(c))
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, gin.H{"items": items})
}

// answerProject sends the project as it is now.
func (s *Service) answerProject(c *gin.Context, id string) {
	items, err := s.projectViews(c.Request.Context(), httpx.User(c))
	i := slices.IndexFunc(items, func(v projectView) bool { return v.ID == id })
	if err == nil && i < 0 {
		err = core.ErrNotFound
	}
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, gin.H{"item": items[i]})
}

// groupName checks a name against those it stands beside.
func groupName(name string, others []string) (string, error) {
	name = strings.Join(strings.Fields(name), " ")
	if n := utf8.RuneCountInString(name); n == 0 || n > maxGroupName || hasControl(name) {
		return "", core.Bad("name", "bad_name", core.Tf("Write a name of 1 to %d characters.", "1 ile %d karakter arasında bir ad yazın.", maxGroupName))
	}
	if slices.ContainsFunc(others, func(o string) bool { return strings.EqualFold(o, name) }) {
		return "", core.Bad("name", "name_taken", core.Tf("%q is there already. Choose another name.", "%q zaten var. Başka bir ad seçin.", name))
	}
	return name, nil
}

func projectNames(list []core.Project, but string) (names []string) {
	for _, p := range list {
		if p.ID != but {
			names = append(names, p.Name)
		}
	}
	return names
}

func environmentNames(p core.Project, but string) (names []string) {
	for _, e := range p.Environments {
		if e.ID != but {
			names = append(names, e.Name)
		}
	}
	return names
}

func errTooManyEnvironments() error {
	return core.Bad("environments", "too_many_environments", core.Tf("A project has 1 to %d environments.", "Bir projenin 1 ile %d arasında ortamı olur.", maxEnvironments))
}

func (s *Service) createProject(c *gin.Context) {
	var in struct {
		Name         string   `json:"name"`
		Environments []string `json:"environments"`
	}
	if !httpx.Bind(c, &in) {
		return
	}
	ctx, p := c.Request.Context(), httpx.User(c)
	pr, err := s.newProject(ctx, in.Name, in.Environments)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	s.o.Audit.Record(ctx, p, "project.create", "project", pr.ID, map[string]any{"name": pr.Name, "environments": environmentNames(pr, "")})
	s.answerProject(c, pr.ID)
}

func (s *Service) newProject(ctx context.Context, name string, environments []string) (pr core.Project, err error) {
	s.saving.Lock()
	defer s.saving.Unlock()
	all, err := s.st.Projects(ctx)
	if err != nil {
		return pr, err
	}
	if len(all) >= maxProjects {
		return pr, core.Conflict("too_many_projects", core.Tf("At most %d projects fit.", "En fazla %d proje olabilir.", maxProjects))
	}
	pr = core.Project{ID: core.NewID("prj"), CreatedAt: core.Now()}
	if pr.Name, err = groupName(name, projectNames(all, "")); err != nil {
		return pr, err
	}
	if len(environments) == 0 || len(environments) > maxEnvironments {
		return pr, errTooManyEnvironments()
	}
	for _, name := range environments {
		if name, err = groupName(name, environmentNames(pr, "")); err != nil {
			return pr, onField(err, "environments")
		}
		pr.Environments = append(pr.Environments, core.Environment{ID: core.NewID("env"), ProjectID: pr.ID, Name: name})
	}
	return pr, s.st.CreateProject(ctx, pr)
}

// onField lets an error point at another field of the form.
func onField(err error, field string) error {
	var e *core.Error
	if !errors.As(err, &e) {
		return err
	}
	other := *e
	other.Field = field
	return &other
}

// group is a project, or one environment of it.
type group struct {
	project core.Project
	env     core.Environment // empty for the project itself
	level   core.Level
}

func (g group) id() string {
	if g.env.ID != "" {
		return g.env.ID
	}
	return g.project.ID
}

func (g group) name() string {
	if g.env.ID != "" {
		return g.project.Name + " / " + g.env.Name
	}
	return g.project.Name
}

func (g group) kind() string {
	if g.env.ID != "" {
		return core.GrantEnvironment
	}
	return core.GrantProject
}

func (g group) holds(a core.App) bool {
	return a.ProjectID == g.project.ID && (g.env.ID == "" || a.EnvironmentID == g.env.ID)
}

// group loads what the route names. Somebody without rights on it does not learn that it exists.
func (s *Service) group(ctx context.Context, p *core.Principal, id string, isProject bool, need core.Level) (g group, err error) {
	if isProject {
		g.project, err = s.st.Project(ctx, id)
		g.level = projectLevel(p, id)
	} else if g.env, err = s.st.Environment(ctx, id); err == nil {
		g.project, err = s.st.Project(ctx, g.env.ProjectID)
		g.level = environmentLevel(p, g.env)
	}
	switch {
	case err != nil:
	case g.level < core.LevelView:
		err = core.ErrNotFound
	case g.level < need:
		err = core.ErrForbidden
	}
	return g, err
}

func (s *Service) renameGroup(isProject bool) gin.HandlerFunc {
	return func(c *gin.Context) {
		var in struct {
			Name string `json:"name"`
		}
		if !httpx.Bind(c, &in) {
			return
		}
		ctx, p := c.Request.Context(), httpx.User(c)
		g, err := s.rename(ctx, p, c.Param("id"), isProject, in.Name)
		if err != nil {
			httpx.Fail(c, err)
			return
		}
		s.o.Audit.Record(ctx, p, g.kind()+".rename", g.kind(), g.id(), map[string]any{"name": g.name(), "to": in.Name})
		s.answerProject(c, g.project.ID)
	}
}

func (s *Service) rename(ctx context.Context, p *core.Principal, id string, isProject bool, name string) (g group, err error) {
	s.saving.Lock()
	defer s.saving.Unlock()
	if g, err = s.group(ctx, p, id, isProject, core.LevelManage); err != nil {
		return g, err
	}
	others := environmentNames(g.project, g.env.ID)
	if isProject {
		all, err := s.st.Projects(ctx)
		if err != nil {
			return g, err
		}
		others = projectNames(all, id)
	}
	if name, err = groupName(name, others); err != nil {
		return g, err
	}
	return g, s.st.Rename(ctx, id, name)
}

func (s *Service) addEnvironment(c *gin.Context) {
	var in struct {
		Name string `json:"name"`
	}
	if !httpx.Bind(c, &in) {
		return
	}
	ctx, p := c.Request.Context(), httpx.User(c)
	g, err := s.newEnvironment(ctx, p, c.Param("id"), in.Name)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	s.o.Audit.Record(ctx, p, "environment.create", g.kind(), g.id(), map[string]any{"name": g.name()})
	s.answerProject(c, g.project.ID)
}

func (s *Service) newEnvironment(ctx context.Context, p *core.Principal, projectID, name string) (g group, err error) {
	s.saving.Lock()
	defer s.saving.Unlock()
	if g, err = s.group(ctx, p, projectID, true, core.LevelManage); err != nil {
		return g, err
	}
	if len(g.project.Environments) >= maxEnvironments {
		return g, errTooManyEnvironments()
	}
	if name, err = groupName(name, environmentNames(g.project, "")); err != nil {
		return g, err
	}
	g.env = core.Environment{ID: core.NewID("env"), ProjectID: g.project.ID, Name: name}
	return g, s.st.AddEnvironment(ctx, g.env)
}

func (s *Service) deleteGroup(isProject bool) gin.HandlerFunc {
	return func(c *gin.Context) {
		ctx, p := c.Request.Context(), httpx.User(c)
		g, err := s.removeGroup(ctx, p, c.Param("id"), isProject)
		if err != nil {
			httpx.Fail(c, err)
			return
		}
		s.o.Audit.Record(ctx, p, g.kind()+".delete", g.kind(), g.id(), map[string]any{"name": g.name()})
		httpx.OK(c, nil)
	}
}

func (s *Service) removeGroup(ctx context.Context, p *core.Principal, id string, isProject bool) (g group, err error) {
	s.saving.Lock()
	defer s.saving.Unlock()
	if g, err = s.group(ctx, p, id, isProject, core.LevelManage); err != nil {
		return g, err
	}
	if !isProject {
		if projectLevel(p, g.project.ID) < core.LevelManage { // it is a part of the project
			return g, core.ErrForbidden
		}
		if len(g.project.Environments) == 1 {
			return g, core.Conflict("last_environment", core.T("A project needs at least one environment. Delete the project instead.", "Bir projenin en az bir ortamı olmalı. Bunun yerine projeyi silin."))
		}
	}
	gone, err := s.st.DeleteGroup(ctx, id)
	if err == nil && !gone {
		err = core.Conflict("in_use", core.T("There are still apps in it. Move them or take them out first: each app's settings say where it is.", "İçinde hâlâ uygulama var. Önce onları taşıyın ya da çıkarın: her uygulamanın ayarlarında nerede olduğu yazar."))
	}
	return g, err
}

// unseen leaves out the values of secrets.
func unseen(env []core.EnvVar) []core.EnvVar {
	for i := range env {
		if env[i].Secret {
			env[i].Value = ""
		}
	}
	return env
}

func (s *Service) getGroupEnv(isProject bool) gin.HandlerFunc {
	return func(c *gin.Context) {
		ctx := c.Request.Context()
		g, err := s.group(ctx, httpx.User(c), c.Param("id"), isProject, core.LevelManage)
		if err != nil {
			httpx.Fail(c, err)
			return
		}
		env, err := s.st.GroupEnv(ctx, g.id())
		if err != nil {
			httpx.Fail(c, err)
			return
		}
		out := gin.H{"items": unseen(env)}
		if !isProject {
			whole, err := s.st.GroupEnv(ctx, g.project.ID)
			if err != nil {
				httpx.Fail(c, err)
				return
			}
			out["given"] = unseen(whole)
		}
		httpx.OK(c, out)
	}
}

func (s *Service) putGroupEnv(isProject bool) gin.HandlerFunc {
	return func(c *gin.Context) {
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
		ctx, p := c.Request.Context(), httpx.User(c)
		g, changed, apps, err := s.saveGroupEnv(ctx, p, c.Param("id"), isProject, b.Items)
		if err != nil {
			httpx.Fail(c, err)
			return
		}
		if len(changed) > 0 {
			s.o.Audit.Record(ctx, p, g.kind()+".env", g.kind(), g.id(), map[string]any{"name": g.name(), "keys": changed}) // names only
		}
		httpx.OK(c, gin.H{"apps": apps})
	}
}

// saveGroupEnv replaces the variables and names the running apps that have to be published again to get them.
func (s *Service) saveGroupEnv(ctx context.Context, p *core.Principal, id string, isProject bool, items []envItem) (g group, changed []string, late []groupApp, err error) {
	s.saving.Lock()
	defer s.saving.Unlock()
	late = []groupApp{}
	if g, err = s.group(ctx, p, id, isProject, core.LevelManage); err != nil {
		return g, nil, late, err
	}
	if len(items) > maxGroupEnv {
		return g, nil, late, core.Bad("env", "too_many_variables", core.Tf("At most %d variables fit here.", "Buraya en fazla %d değişken sığar.", maxGroupEnv))
	}
	old, err := s.st.GroupEnv(ctx, id)
	if err != nil {
		return g, nil, late, err
	}
	for i := range items {
		items[i].Shared = nil // those belong to single apps
	}
	env, changed, err := mergeEnv(p, old, items, nil)
	if err != nil || len(changed) == 0 {
		return g, nil, late, err
	}
	all, err := s.st.Apps(ctx)
	if err != nil {
		return g, nil, late, err
	}
	before := map[string][]core.EnvVar{}
	inside := slices.DeleteFunc(all, func(a core.App) bool { return !g.holds(a) })
	for _, a := range inside {
		if err := onHost(p, a); err != nil { // the value may decide which program an app without a container starts
			return g, nil, late, err
		}
		if before[a.ID], err = s.st.StartEnv(ctx, a); err != nil {
			return g, nil, late, err
		}
	}
	if err := s.st.SetGroupEnv(ctx, id, env); err != nil {
		return g, nil, late, err
	}
	for _, a := range inside {
		after, err := s.st.StartEnv(ctx, a)
		if err != nil {
			return g, changed, late, err
		}
		if l := p.LevelOn(a); l >= core.LevelView && a.CurrentID != "" && !sameValues(before[a.ID], after) {
			late = append(late, groupApp{a.ID, a.Name, l})
		}
	}
	return g, changed, late, nil
}
