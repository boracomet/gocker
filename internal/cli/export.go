package cli

import (
	"context"
	"errors"
	"iter"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/boracomet/gocker/internal/appfile"
	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/scan"
)

// world is what the key can see of a panel.
type world struct {
	apps     []appRow
	projects []projectRow
	servers  []server
}

// appRow is an app with what its settings need besides appView.
type appRow struct {
	appView
	Level      core.Level    `json:"level"`
	RepoName   string        `json:"repoName"`
	ServerName string        `json:"serverName"`
	Domains    []core.Domain `json:"domains"`
}

type projectRow struct {
	ID           string             `json:"id"`
	Name         string             `json:"name"`
	Level        core.Level         `json:"level"`
	Apart        bool               `json:"apart"`
	Limits       core.ProjectLimits `json:"limits"`
	Environments []environmentRow   `json:"environments"`
}

// limits are those of the project in the words of the file.
func (p projectRow) limits() appfile.ProjectLimits {
	return appfile.ProjectLimits{Memory: said(p.Limits.MemoryMB), CPU: said(float64(p.Limits.CPUMilli) / 1000), Apps: said(p.Limits.Apps)}
}

type environmentRow struct {
	ID    string     `json:"id"`
	Name  string     `json:"name"`
	Level core.Level `json:"level"`
}

// storedVar is a variable as the API lists it. A nil field in PUT keeps what is stored.
type storedVar struct {
	Key    string  `json:"key"`
	Value  *string `json:"value"`
	Secret bool    `json:"secret"`
	Build  *bool   `json:"build,omitempty"`
	Shared *string `json:"shared,omitempty"`
}

type taskRow struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Command  string `json:"command"`
	Service  string `json:"service"`
	Schedule string `json:"schedule"`
	Timeout  int    `json:"timeout"`
	Enabled  bool   `json:"enabled"`
}

type checkRow struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	URL     string `json:"url"`
	Method  string `json:"method"`
	Every   int    `json:"every"`
	Timeout int    `json:"timeout"`
	Expect  int    `json:"expect"`
	Keyword string `json:"keyword"`
	Fails   int    `json:"fails"`
	Enabled bool   `json:"enabled"`
}

// details is what the list of apps does not tell.
type details struct {
	vars    []storedVar
	volumes []core.Volume
	folders []core.HostFolder // of the machine
	tasks   []taskRow
	guard   guardState
}

// listOf reads the items of an answer.
func listOf[T any](ctx context.Context, s *session, path string) ([]T, error) {
	var list struct {
		Items []T `json:"items"`
	}
	_, err := s.panel.get(ctx, path, &list)
	return list.Items, err
}

// look reads the apps and projects of the panel. Previews come and go with their app and are left out.
func (s *session) look(ctx context.Context) (w world, err error) {
	if err := s.signedIn(); err != nil {
		return w, err
	}
	if w.apps, err = listOf[appRow](ctx, s, "/apps"); err != nil {
		return w, err
	}
	w.apps = slices.DeleteFunc(w.apps, func(a appRow) bool { return a.Preview.Of != "" })
	slices.SortFunc(w.apps, func(a, b appRow) int { return strings.Compare(a.Slug, b.Slug) })
	if w.projects, err = listOf[projectRow](ctx, s, "/projects"); err != nil {
		return w, err
	}
	if slices.ContainsFunc(w.apps, func(a appRow) bool { return a.ServerID != "" || a.AlsoOn != "" }) {
		if w.servers, err = listOf[server](ctx, s, "/places"); err != nil && !forbidden(err) {
			return w, err
		}
	}
	return w, nil
}

func forbidden(err error) bool {
	var known *core.Error
	return errors.As(err, &known) && known.Status == http.StatusForbidden
}

// serverName names a machine as people do, core.OnPanel for the one of the panel.
func (w world) serverName(id string) string {
	if id == "" {
		return core.OnPanel
	}
	for _, x := range w.servers {
		if x.ID == id {
			return x.Name
		}
	}
	return id
}

// place finds the names of an environment.
func (w world) place(id string) (project, environment string) {
	for _, p := range w.projects {
		for _, e := range p.Environments {
			if e.ID == id {
				return p.Name, e.Name
			}
		}
	}
	return "", ""
}

func (s *session) details(ctx context.Context, a appRow) (d details, err error) {
	path := appPath(a.appView)
	if d.vars, err = listOf[storedVar](ctx, s, path+"/env"); err != nil {
		return d, err
	}
	var one struct {
		Volumes []core.Volume     `json:"volumes"`
		Folders []core.HostFolder `json:"folders"`
	}
	if _, err = s.panel.get(ctx, path, &one); err != nil {
		return d, err
	}
	d.volumes, d.folders = one.Volumes, one.Folders
	if d.tasks, err = listOf[taskRow](ctx, s, path+"/tasks"); err != nil {
		return d, err
	}
	var guard struct {
		Item guardState `json:"item"`
	}
	_, err = s.panel.get(ctx, path+"/guard", &guard)
	d.guard = guard.Item
	return d, err
}

func (s *session) volumesOf(ctx context.Context, a appRow) ([]core.Volume, error) {
	var one struct {
		Volumes []core.Volume `json:"volumes"`
	}
	_, err := s.panel.get(ctx, appPath(a.appView), &one)
	return one.Volumes, err
}

// describe writes down what an app is set to. What its gocker.yaml decides comes with the code and is left out.
func (w world) describe(a appRow, d details) appfile.PanelApp {
	compose := a.Driver == core.DriverCompose
	f := appfile.PanelApp{
		Name: &a.Name, Port: &a.Port, Web: &a.Web, Health: said(a.HealthPath), NoIndex: said(a.NoIndex), Tags: a.Tags.List(),
		Domains: []appfile.Domain{}, Tasks: []appfile.Task{}, Access: access(d.guard),
	}
	if len(f.Tags) == 0 {
		f.Tags = nil
	}
	if a.Web && a.Copies < 2 && a.AlsoOn == "" { // otherwise it stays awake, and another panel would refuse it
		f.Sleep = said(a.SleepAfter)
	}
	if project, environment := w.place(a.EnvironmentID); project != "" {
		f.Project, f.Environment = &project, &environment
	}
	switch a.Source {
	case core.SourceGit:
		f.Repo, f.Auto, f.Branch, f.TagPattern = &a.RepoName, &a.AutoDeploy, &a.Branch, said(a.TagPattern)
	case core.SourceImage:
		f.Image, f.Auto = &a.Image, &a.AutoDeploy
	case core.SourceTemplate: // its image is the affair of the panel: a database must not go back to an older one
		f.Template, f.Auto = &a.TemplateID, &a.AutoDeploy
	case core.SourceCompose: // a ready-made app of several containers
		f.Template = said(a.TemplateID)
	}
	if a.HasCode() {
		f.Folder, f.Watch = said(a.RootDir), a.Watch.List()
		if len(f.Watch) == 0 {
			f.Watch = nil
		}
	}
	if compose {
		f.Compose = &appfile.Compose{File: a.Compose.File, Service: a.Compose.Service, Trusted: a.Compose.Trusted}
	} else {
		cpu := float64(a.CPUMilli) / 1000
		f.Build, f.Before, f.Start, f.Memory, f.CPU, f.Copies = said(a.BuildCmd), said(a.BeforeCmd), said(a.RunCmd), &a.MemoryMB, &cpu, &a.Copies
		if a.CopiesMax > 0 {
			f.Most = &a.CopiesMax
		}
		if a.HasCode() && a.BuildMethod == core.BuildDockerfile {
			name := a.Dockerfile
			if name == "" {
				name = "Dockerfile"
			}
			f.Dockerfile = &name
		}
		f.Volumes = map[string]string{}
		for _, v := range d.volumes {
			f.Volumes[v.Name] = v.Path
		}
	}
	if a.Driver == core.DriverProcess {
		f.Container = new(bool)
	}
	if a.ServerID != "" {
		name := w.serverName(a.ServerID)
		if name == a.ServerID && a.ServerName != "" {
			name = a.ServerName
		}
		f.Server = &name
	}
	for _, id := range a.Others() {
		f.Also = append(f.Also, w.serverName(id))
	}
	for _, x := range a.Domains {
		f.Domains = append(f.Domains, domainOf(x))
	}
	for _, t := range d.tasks {
		f.Tasks = append(f.Tasks, t.task().Short())
	}
	f.Vars = varsOf(d.vars)
	for _, name := range a.FromFile.Names() {
		leaveOut(&f, name)
	}
	return f
}

// commandsOf yields every command of an app with the place where it stands.
func commandsOf(f appfile.PanelApp) iter.Seq2[string, string] {
	return func(yield func(string, string) bool) {
		for i, c := range []*string{f.Build, f.Before, f.Start} {
			if c != nil && !yield([]string{"build", "before", "start"}[i], *c) {
				return
			}
		}
		for _, t := range f.Tasks {
			if !yield("tasks "+t.Name, t.Command) {
				return
			}
		}
	}
}

// said is nil for what goes without saying.
func said[T comparable](v T) *T {
	var none T
	if v == none {
		return nil
	}
	return &v
}

func leaveOut(f *appfile.PanelApp, name string) {
	switch name {
	case "beforeCmd":
		f.Before = nil
	case "buildCmd":
		f.Build = nil
	case "buildMethod", "dockerfile":
		f.Dockerfile = nil
	case "healthPath":
		f.Health = nil
	case "port":
		f.Port = nil
	case "runCmd":
		f.Start = nil
	case "volumes":
		f.Volumes = nil
	case "watch":
		f.Watch = nil
	case "web":
		f.Web = nil
	}
}

func domainOf(d core.Domain) appfile.Domain {
	out := appfile.Domain{Host: d.Host + d.Path, Strip: d.Strip, Service: d.Service, Port: d.Port}
	if d.Path != "" { // the rest is up to the name
		return out
	}
	if out.Via = d.Via; !d.HTTPS {
		out.HTTPS = new(bool)
	}
	return out
}

func (t taskRow) task() appfile.Task {
	return appfile.Task{Name: t.Name, Schedule: t.Schedule, Command: t.Command, Service: t.Service, Timeout: t.Timeout, Off: !t.Enabled}
}

func (c checkRow) check() appfile.Check {
	return appfile.Check{Name: c.Name, URL: c.URL, Method: c.Method, Every: c.Every, Timeout: c.Timeout, Expect: c.Expect, Keyword: c.Keyword, Fails: c.Fails, Off: !c.Enabled}
}

// access is nil for an app that everybody may open without a limit.
func access(g guardState) *appfile.Access {
	a := appfile.Access{Password: said(g.Password), Both: said(g.Both), Limit: said(g.PerMinute)}
	for _, l := range []struct {
		to   *[]string
		from []string
	}{{&a.People, g.People}, {&a.From, g.From}, {&a.Blocked, g.Blocked}, {&a.Open, g.Open}} {
		if len(l.from) > 0 {
			*l.to = l.from
		}
	}
	if a.Password == nil && a.People == nil && a.Both == nil && a.Limit == nil && a.From == nil && a.Blocked == nil && a.Open == nil {
		return nil
	}
	return &a
}

// varsOf never takes over the value of a secret, nor of what looks like one.
func varsOf(vars []storedVar) appfile.Vars {
	out := appfile.Vars{Env: map[string]appfile.Value{}, Secrets: []string{}}
	for _, v := range vars {
		value := ""
		if v.Value != nil {
			value = *v.Value
		}
		switch {
		case v.Shared != nil && *v.Shared != "":
			if out.Shared == nil {
				out.Shared = map[string]string{}
			}
			out.Shared[v.Key] = *v.Shared
		case v.Secret && v.Build != nil && *v.Build:
			out.BuildSecrets = append(out.BuildSecrets, v.Key)
		case v.Secret || scan.LooksSecret(v.Key, value):
			out.Secrets = append(out.Secrets, v.Key)
		default:
			out.Env[v.Key] = appfile.Value(value)
		}
	}
	slices.Sort(out.Secrets)
	slices.Sort(out.BuildSecrets)
	return out
}

// export writes the state of the panel, or of one project, as text.
func (s *session) export(ctx context.Context, in input) error {
	w, err := s.look(ctx)
	if err != nil {
		return err
	}
	projects := w.projects
	if len(in.words) == 1 {
		projects = slices.DeleteFunc(slices.Clone(projects), func(p projectRow) bool { return fold(p.Name) != fold(in.words[0]) && p.ID != in.words[0] })
		if len(projects) == 0 {
			return problem("no_project", "There is no project called %s here that you may see.", "Burada görebileceğiniz %s adında bir proje yok.", word(in.words[0]))
		}
	}
	file := appfile.Panel{}
	var left, open, written, doors []string
	loose := func(where string, vars []storedVar) {
		for _, v := range vars {
			if !v.Secret && v.Value != nil && scan.LooksSecret(v.Key, *v.Value) {
				open = append(open, where+": "+v.Key)
			}
		}
	}
	for _, p := range projects {
		one := appfile.Project{Apart: said(p.Apart), Limits: said(p.limits()), Environments: map[string]appfile.Vars{}}
		read := func(l core.Level, where, path string) (v appfile.Vars, err error) {
			if l < core.LevelManage {
				left = append(left, where)
				return v, nil
			}
			vars, err := listOf[storedVar](ctx, s, path)
			loose(where, vars)
			return varsOf(vars), err
		}
		if one.Vars, err = read(p.Level, p.Name, groupPath("projects", p.ID)); err != nil {
			return err
		}
		for _, e := range p.Environments {
			if one.Environments[e.Name], err = read(e.Level, p.Name+" / "+e.Name, groupPath("environments", e.ID)); err != nil {
				return err
			}
		}
		if file.Projects == nil {
			file.Projects = map[string]appfile.Project{}
		}
		file.Projects[p.Name] = one
	}
	file.Apps = map[string]appfile.PanelApp{}
	for _, a := range w.apps {
		if len(in.words) == 1 && !slices.ContainsFunc(projects, func(p projectRow) bool { return p.ID == a.ProjectID }) {
			continue
		}
		if a.Level < core.LevelManage {
			left = append(left, a.Slug)
			continue
		}
		d, err := s.details(ctx, a)
		if err != nil {
			return err
		}
		loose(a.Slug, d.vars)
		for _, x := range d.folders {
			doors = append(doors, a.Slug+": "+x.Folder)
		}
		f := w.describe(a, d)
		file.Apps[a.Slug] = f
		for where, text := range commandsOf(f) {
			if scan.LooksSecret("", text) {
				written = append(written, a.Slug+": "+where)
			}
		}
	}
	if len(in.words) == 0 {
		checks, err := listOf[checkRow](ctx, s, "/checks")
		switch {
		case forbidden(err):
			left = append(left, s.text("the checks of addresses", "adres kontrolleri"))
		case err != nil:
			return err
		}
		for _, c := range checks {
			file.Checks = append(file.Checks, c.check().Short())
			if scan.LooksSecret("", c.URL) {
				written = append(written, c.Name+": url")
			}
		}
	}
	text, err := file.Text()
	if err != nil {
		return err
	}
	head := core.T(
		"Written by gocker export. Compare it with a panel, and change the panel to it, with: gocker apply FILE\nOnly the names of secrets are here. Look through commands and addresses before you share this file: they stand here as people wrote them.",
		"gocker export yazdı. Bir panelle karşılaştırmak ve paneli buna göre değiştirmek için: gocker apply DOSYA\nGizli değerlerin yalnızca adları burada. Dosyayı paylaşmadan önce komutlara ve adreslere bakın: insanların yazdığı gibi duruyorlar.").In(s.locale)
	s.put(s.out, "", "# "+strings.ReplaceAll(head, "\n", "\n# ")+"\n\n"+text)
	if len(open) > 0 {
		s.note(core.Tf("These look like secrets but are not marked as such, so only their names were written:\n  %s\nTo hide one in the panel too, set it again: gocker env APP set NAME --secret",
			"Bunlar gizli değere benziyor ama öyle işaretlenmemiş, bu yüzden yalnızca adları yazıldı:\n  %s\nPanelde de gizlemek için yeniden kaydedin: gocker env UYGULAMA set AD --secret", strings.Join(open, "\n  ")))
	}
	if len(written) > 0 {
		s.warn(core.Tf("A password or key seems to stand in these lines of the file. Put it in a secret variable before you share the file:\n  %s",
			"Dosyanın şu satırlarında bir parola ya da anahtar var gibi görünüyor. Dosyayı paylaşmadan önce onu gizli bir değişkene taşıyın:\n  %s", strings.Join(written, "\n  ")))
	}
	if len(doors) > 0 {
		s.note(core.Tf("Folders of the machine are not in the file. Somebody who looks after the whole panel gives them to an app, under Settings:\n  %s",
			"Makinenin klasörleri dosyada değil. Onları bir uygulamaya, tüm paneli yöneten biri Ayarlar altında verir:\n  %s", strings.Join(doors, "\n  ")))
	}
	if len(left) > 0 {
		s.note(core.Tf("You may not manage these, so their settings are not in the file:\n  %s", "Bunları yönetme yetkiniz yok, bu yüzden ayarları dosyada değil:\n  %s", strings.Join(left, "\n  ")))
	}
	return nil
}

// groupPath leads to the variables of a project or an environment.
func groupPath(kind, id string) string { return "/" + kind + "/" + url.PathEscape(id) + "/env" }
