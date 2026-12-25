package deploy

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/boracomet/gocker/internal/compose"
	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/httpx"
	"github.com/boracomet/gocker/internal/movein"
)

// Somebody who comes from another panel sees the apps there in a list and has those made here that they choose. Databases
// start at once. Everything else waits until somebody publishes it, because its data has to come first.

const moveTime = 5 * time.Minute // a panel with many apps lets only some requests through in a minute

type moveBody struct {
	Panel string       `json:"panel"`
	URL   string       `json:"url"`
	Key   string       `json:"key"` // used for these requests and kept nowhere
	Items []moveChoice `json:"items"`
}

type moveChoice struct {
	ID     string `json:"id"`
	RepoID string `json:"repoId"` // when the code comes from a repository
}

type moveView struct {
	ID          string      `json:"id"`
	Kind        string      `json:"kind"`
	Name        string      `json:"name"`
	Project     string      `json:"project"`
	Environment string      `json:"environment"`
	Source      string      `json:"source"`
	From        string      `json:"from"`   // the image, the repository or the ready-made database
	RepoID      string      `json:"repoId"` // when that repository is connected here already
	Variables   int         `json:"variables"`
	Volumes     int         `json:"volumes"`
	Files       int         `json:"files"`
	Tasks       int         `json:"tasks"`
	Domains     []string    `json:"domains"`
	Notes       []core.Text `json:"notes"`
	Blocked     *core.Text  `json:"blocked"` // why it cannot come along
	Here        bool        `json:"here"`    // an app with this name is in the same project already
	Near        *nearView   `json:"near"`    // the machine Gocker reaches on which it runs now
}

type moveResult struct {
	ID      string        `json:"id"`
	Name    string        `json:"name"`
	Kind    string        `json:"kind"`
	AppID   string        `json:"appId"`
	Domains []string      `json:"domains"` // that the app got here
	Notes   []core.Text   `json:"notes"`
	Steps   []movein.Step `json:"steps"`  // that bring its data along
	Copies  bool          `json:"copies"` // Gocker can copy its data by itself
	Error   *core.Text    `json:"error"`
}

func (s *Service) lookMove(c *gin.Context) {
	var b moveBody
	if !httpx.Bind(c, &b) {
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), moveTime)
	defer cancel()
	r, err := movein.Read(ctx, b.Panel, b.URL, b.Key, nil)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	repos, err := s.reposByAddress(ctx, httpx.User(c))
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	known, err := s.appsHere(ctx, httpx.User(c))
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	near := s.nearby(ctx, httpx.User(c), r.Items)
	out := []moveView{}
	for _, i := range r.Items {
		v := moveView{ID: i.ID, Kind: i.Kind, Name: i.Name, Project: i.Project, Environment: i.Environment, Source: i.Source,
			From: cmp.Or(i.Image, i.Repo, i.Template), Variables: len(i.Env), Volumes: len(i.Volumes), Files: len(i.Files), Tasks: len(i.Tasks), Domains: []string{}, Notes: notNil(i.Notes), Here: known[folded(i.Project)+"/"+folded(i.Name)].ID != ""}
		if i.Source == core.SourceGit {
			v.RepoID = repos[repoAddress(i.Repo)]
			v.From = shownAddress(i.Repo)
		}
		if !i.Blocked.IsZero() {
			v.Blocked = &i.Blocked
		}
		for _, d := range i.Domains {
			v.Domains = append(v.Domains, d.Host)
		}
		if n, ok := near[i.ID]; ok {
			_, pieces := n.Come()
			v.Near = &nearView{ID: n.server, Name: s.whereText(n.server), Copies: len(pieces) > 0}
		}
		out = append(out, v)
	}
	httpx.OK(c, gin.H{"items": out, "notes": notNil(r.Notes)})
}

func notNil(list []core.Text) []core.Text {
	if list == nil {
		return []core.Text{}
	}
	return list
}

func (s *Service) bringMove(c *gin.Context) {
	var b moveBody
	if !httpx.Bind(c, &b) {
		return
	}
	if len(b.Items) == 0 {
		httpx.Fail(c, core.Bad("items", "nothing_chosen", core.T("Choose at least one app.", "En az bir uygulama seçin.")))
		return
	}
	chosen := map[string]string{}
	for _, i := range b.Items {
		chosen[i.ID] = i.RepoID
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), moveTime)
	defer cancel()
	r, err := movein.Read(ctx, b.Panel, b.URL, b.Key, func(id string) bool { _, ok := chosen[id]; return ok })
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	pieces := s.fromAfar(ctx, httpx.User(c), r.Items, chosen)
	if err := ctx.Err(); err != nil { // nothing is made yet, and later nobody would offer to copy the data
		httpx.Fail(c, core.Unavailable("move_slow", core.T(
			"Looking at the old machine took too long, so nothing was brought over. Please try again.",
			"Eski makineye bakmak çok uzun sürdü, bu yüzden hiçbir şey getirilmedi. Lütfen yeniden deneyin.")).With(err))
		return
	}
	ctx = context.WithoutCancel(ctx) // somebody who closes the page must not end up with half of an app
	out := s.bring(ctx, httpx.User(c), b.Panel, r.Items, chosen)
	s.expectData(out, pieces)
	httpx.OK(c, gin.H{"items": out})
}

// arrival is an item with the app it became.
type arrival struct {
	movein.Item
	app core.App
	out moveResult

	take  bool // the whole machine is converted: its data and versions come by themselves
	trust bool // a person agreed that it reaches the machine itself, as it did in the old panel
}

func (a *arrival) note(t core.Text) { a.out.Notes = append(a.out.Notes, t) }

func (a *arrival) fail(err error) {
	t := core.T("Something went wrong here. Look at the log of Gocker.", "Burada bir şeyler ters gitti. Gocker'ın günlüğüne bakın.")
	if e := (*core.Error)(nil); errors.As(err, &e) {
		t = e.Message
	} else {
		slog.Error("an app could not be moved in", "app", a.Name, "err", err)
	}
	a.out.Error = &t
}

// bring makes the apps. What goes wrong with one does not keep the others back.
func (s *Service) bring(ctx context.Context, p *core.Principal, panel string, items []movein.Item, chosen map[string]string) []moveResult {
	out := []moveResult{}
	for _, a := range s.makeAll(ctx, p, panel, items, chosen, nil) {
		a.out.Notes = notNil(a.out.Notes)
		out = append(out, a.out)
	}
	return out
}

// makeAll does the work of bring. trust is not nil when a whole machine is converted, and tells which apps may reach it.
func (s *Service) makeAll(ctx context.Context, p *core.Principal, panel string, items []movein.Item, chosen map[string]string, trust map[string]bool) []*arrival {
	var here []*arrival
	for _, i := range items {
		repo, ok := chosen[i.ID]
		if !ok {
			continue
		}
		a := &arrival{Item: i, take: trust != nil, trust: trust[i.ID], out: moveResult{ID: i.ID, Name: i.Name, Kind: i.Kind, Domains: []string{}, Notes: slices.Clone(i.Notes), Steps: []movein.Step{}}}
		here = append(here, a)
		if !i.Blocked.IsZero() {
			a.out.Error = &i.Blocked
			continue
		}
		if err := s.moveOne(ctx, p, a, repo); err != nil {
			a.fail(err)
			continue
		}
		a.out.AppID, a.out.Name = a.app.ID, a.app.Name
		if steps := i.Steps(a.app.Slug, "label=dev.gocker.app="+a.app.ID); steps != nil && !a.take {
			a.out.Steps = steps
		}
		s.o.Audit.Record(ctx, p, "app.create", "app", a.app.ID, map[string]any{"name": a.app.Name, "source": a.app.Source, "driver": a.app.Driver, "from": panel})
	}
	// Now that every app has a name here, their variables can lead to each other again.
	names := map[string]string{}
	for _, a := range here {
		if a.app.ID == "" || a.Host == "" {
			continue
		}
		if a.app.Driver != core.DriverCompose {
			names[a.Host] = a.app.Slug
		} else if o, err := compose.Peek([]byte(a.Compose.Text)); err == nil {
			for _, part := range o.Services { // this is how Coolify calls them
				names[part.Name+"-"+a.Host] = core.InsideName(a.app.ID, part.Name)
			}
		}
	}
	left := map[string]string{} // the apps that stayed there
	earlier, err := s.appsHere(ctx, p)
	if err != nil {
		slog.Error("the apps that came earlier are not known", "err", err)
	}
	for _, i := range items {
		if i.Host == "" || slices.ContainsFunc(here, func(a *arrival) bool { return a.ID == i.ID && a.app.ID != "" }) {
			continue
		}
		if app := earlier[folded(i.Project)+"/"+folded(i.Name)]; app.ID != "" && i.Kind != movein.KindCompose && app.Driver != core.DriverCompose {
			names[i.Host] = app.Slug // it came along another time
			continue
		}
		left[i.Host] = i.Name
	}
	for _, a := range here {
		if a.app.ID == "" {
			continue
		}
		if err := s.rewire(ctx, a, names, left); err != nil {
			a.fail(err)
			continue
		}
		s.welcome(ctx, p, a.app)
		s.bringNames(ctx, p, a)
		s.bringTasks(ctx, p, a, names)
		if a.Kind == movein.KindDatabase && !a.take {
			if _, err := s.Deploy(ctx, core.DeployRequest{AppID: a.app.ID, Trigger: core.TriggerCreate, UserID: p.UserID}); err != nil {
				a.fail(err)
			}
		}
	}
	return here
}

// moveOne makes one app with its storage and files.
func (s *Service) moveOne(ctx context.Context, p *core.Principal, a *arrival, repo string) error {
	place, err := s.placeLike(ctx, p, a.Project, a.Environment)
	if err != nil {
		return err
	}
	name := []rune(strings.Join(strings.Fields(a.Name), " "))
	b := createBody{
		Name: string(name[:min(len(name), maxName)]), Source: a.Source, Driver: a.App.Driver, Environment: place, RepoID: repo, Branch: a.App.Branch, RootDir: a.App.RootDir,
		BuildMethod: a.App.BuildMethod, Dockerfile: a.App.Dockerfile, BuildCmd: a.App.BuildCmd, RunCmd: a.App.RunCmd, BeforeCmd: a.App.BeforeCmd,
		Image: a.Image, TemplateID: a.Template, Port: a.App.Port, Web: &a.App.Web, HealthPath: a.App.HealthPath,
		MemoryMB: a.App.MemoryMB, CPUMilli: a.App.CPUMilli, Env: a.Env, Volumes: a.Volumes,
	}
	if total := int(s.memTotal >> 20); total > 0 && b.MemoryMB > total {
		b.MemoryMB = 0
		a.note(core.T("Its memory limit is larger than this machine, so it has none here.", "Bellek sınırı bu makineden büyük, bu yüzden burada sınırı yok."))
	}
	if a.Kind == movein.KindCompose {
		b.Compose.File, b.Compose.Service, b.Compose.Trusted = a.Compose.File, a.App.Compose.Service, a.trust
		if a.Source == core.SourceCompose {
			b.Compose.Text = a.Compose.Text
		}
		if o, err := compose.Peek([]byte(a.Compose.Text)); err == nil {
			b.Compose.Service, b.Port = cmp.Or(b.Compose.Service, o.Service), cmp.Or(b.Port, portOf(o, b.Compose.Service), o.Port)
		}
		web := b.Compose.Service != "" && b.Port > 0
		if b.Web = &web; !web {
			b.Compose.Service, b.Port = "", 0
		}
	}
	d, err := s.draft(ctx, p, b)
	if err != nil {
		return err
	}
	if a.Kind != movein.KindDatabase || a.take {
		d.app.Desired = core.StateStopped // so new code does not start it either, until somebody publishes it
	}
	if a.take && a.Source == core.SourceTemplate { // the data only fits the version that wrote it
		d.app.Image, d.app.RunCmd = cmp.Or(a.Image, d.app.Image), cmp.Or(a.App.RunCmd, d.app.RunCmd)
	}
	if a.take { // before it is there, so that no app can be left behind that nobody knows of
		if err := s.note(func(st *takeState) {
			if i := st.item(a.ID); i != nil {
				i.AppID = d.app.ID
			}
		}); err != nil {
			return err
		}
	}
	if a.app, err = s.insert(ctx, d); err != nil {
		a.app = core.App{}
		return err
	}
	if len(a.Files) == 0 {
		return nil
	}
	var files []configItem
	for _, f := range a.Files {
		files = append(files, configItem{Path: f.Path, Content: &f.Content, Secret: f.Secret})
	}
	if _, err := s.saveConfigs(ctx, a.app, files); err != nil { // the app is still worth having
		t := core.T("Its files could not be added.", "Dosyaları eklenemedi.")
		if e := (*core.Error)(nil); errors.As(err, &e) {
			t = core.Join(" ", t, e.Message)
		}
		a.note(t)
	}
	return nil
}

func portOf(o compose.Outline, service string) int {
	for _, x := range o.Services {
		if x.Name == service && len(x.Ports) > 0 {
			return x.Ports[0]
		}
	}
	return 0
}

// folded makes names comparable.
func folded(name string) string { return strings.ToLower(strings.Join(strings.Fields(name), " ")) }

// appsHere finds those the person may see by project/name.
func (s *Service) appsHere(ctx context.Context, p *core.Principal) (map[string]core.App, error) {
	projects, err := s.st.Projects(ctx)
	if err != nil {
		return nil, err
	}
	apps, err := s.st.Apps(ctx)
	if err != nil {
		return nil, err
	}
	names, out := map[string]string{}, map[string]core.App{}
	for _, pr := range projects {
		names[pr.ID] = folded(pr.Name)
	}
	for _, a := range apps {
		if p.LevelOn(a) >= core.LevelView {
			out[names[a.ProjectID]+"/"+folded(a.Name)] = a
		}
	}
	return out, nil
}

// placeLike finds the environment with these names, or makes it.
func (s *Service) placeLike(ctx context.Context, p *core.Principal, project, environment string) (string, error) {
	if project == "" {
		return "", nil
	}
	environment = cmp.Or(environment, "production")
	all, err := s.st.Projects(ctx)
	if err != nil {
		return "", err
	}
	for _, pr := range all {
		if folded(pr.Name) != folded(project) {
			continue
		}
		for _, e := range pr.Environments {
			if folded(e.Name) == folded(environment) {
				return e.ID, nil
			}
		}
		g, err := s.newEnvironment(ctx, p, pr.ID, environment)
		if err == nil {
			s.o.Audit.Record(ctx, p, "environment.create", g.kind(), g.id(), map[string]any{"name": g.name()})
		}
		return g.env.ID, err
	}
	pr, err := s.newProject(ctx, project, []string{environment})
	if err != nil {
		return "", err
	}
	s.o.Audit.Record(ctx, p, "project.create", "project", pr.ID, map[string]any{"name": pr.Name, "environments": environmentNames(pr, "")})
	return pr.Environments[0].ID, nil
}

// rewire puts the names the apps have here into the variables and the compose file of one, and tells which of them still
// lead to the old panel.
func (s *Service) rewire(ctx context.Context, a *arrival, names, left map[string]string) error {
	env, err := s.st.Env(ctx, a.app.ID)
	if err != nil {
		return err
	}
	changed := false
	for n := range env {
		for from, to := range names {
			if v := swapHost(env[n].Value, from, to); v != env[n].Value {
				env[n].Value, changed = v, true
			}
		}
		for host, name := range left {
			if swapHost(env[n].Value, host, "") != env[n].Value {
				a.note(core.Tf("The variable %s still leads to “%s” in the old panel.", "%s değişkeni hâlâ eski paneldeki “%s” uygulamasına gidiyor.", env[n].Key, name))
			}
		}
	}
	if changed {
		if err := s.st.SetEnv(ctx, a.app.ID, env); err != nil {
			return err
		}
	}
	if a.app.Source != core.SourceCompose {
		return nil
	}
	text := a.Compose.Text
	for from, to := range names {
		text = swapHost(text, from, to)
	}
	if text == a.Compose.Text {
		return nil
	}
	return s.st.SetComposeText(ctx, a.app.ID, text)
}

// bringTasks gives the app the commands that ran at fixed times. They wait until the app runs here.
func (s *Service) bringTasks(ctx context.Context, p *core.Principal, a *arrival, names map[string]string) {
	came, on := 0, false
	for _, t := range a.Tasks {
		if s.o.Tasks == nil {
			break
		}
		for from, to := range names {
			t.Command = swapName(swapHost(t.Command, from, to), from, to)
		}
		if err := s.o.Tasks(ctx, p, a.app, t); err != nil {
			why := core.Tf("The scheduled task “%s” could not be added.", "“%s” zamanlanmış görevi eklenemedi.", strings.TrimSpace(t.Name+" ("+t.Schedule+")"))
			if e := (*core.Error)(nil); errors.As(err, &e) {
				why = core.Join(" ", why, e.Message)
			} else {
				slog.Error("a scheduled task could not be moved in", "app", a.app.ID, "err", err)
			}
			a.note(why)
			continue
		}
		came, on = came+1, on || t.Enabled
	}
	if came > 0 {
		a.note(core.Tf("Scheduled tasks that came along: %d. They follow the clock of this machine.", "Gelen zamanlanmış görev: %d. Bu makinenin saatine göre çalışırlar.", came))
	}
	if on && !a.take {
		a.note(core.T("They run here as soon as the app does. Switch them off in the old panel then, or they run twice.",
			"Uygulama burada çalışmaya başlayınca onlar da çalışır. O zaman eski paneldekileri kapatın, yoksa iki kez çalışırlar."))
	}
}

// swapName puts another name for a host into a command, where it may stand alone as in "pg_dump -h db". The names of the other
// panels are long; a short one may mean something else.
func swapName(command, from, to string) string {
	if len(from) < 8 || !strings.Contains(command, from) {
		return command
	}
	in := regexp.MustCompile(`(^|[^\w.-])` + regexp.QuoteMeta(from) + `($|[^\w-])`)
	put := "${1}" + strings.ReplaceAll(to, "$", "$$") + "${2}"
	return in.ReplaceAllString(in.ReplaceAllString(command, put), put) // twice: two of them may share what is between
}

// swapHost puts another name wherever a value names a host: in an address, before a port, or alone. A short name alone may
// mean something else, such as a database called db.
func swapHost(value, from, to string) string {
	if !strings.Contains(value, from) {
		return value
	}
	if value == from && len(from) >= 8 {
		return to
	}
	q := regexp.QuoteMeta(from)
	in := regexp.MustCompile(`(@|//|,)` + q + `($|[:/?,"'\s])`)
	port := regexp.MustCompile(`(^|[=\s"'])` + q + `(:\d)`)
	put := "${1}" + strings.ReplaceAll(to, "$", "$$") + "${2}"
	for range 2 { // names that follow each other share the comma between them
		value = in.ReplaceAllString(value, put)
	}
	return port.ReplaceAllString(value, put)
}

// bringNames gives the app the names it had. They work here as soon as they point to this machine.
func (s *Service) bringNames(ctx context.Context, p *core.Principal, a *arrival) {
	o, _ := compose.Peek([]byte(a.Compose.Text))
	for _, d := range a.Domains {
		want := core.Domain{Host: d.Host, HTTPS: d.HTTPS}
		if a.app.Driver == core.DriverCompose {
			if want.Service, want.Port = d.Service, cmp.Or(d.Port, portOf(o, d.Service)); want.Service == a.app.Compose.Service || want.Port == 0 {
				want.Service, want.Port = "", 0
			}
		}
		if _, err := s.attach(ctx, p, a.app, want, false); err != nil {
			t := core.Tf("The name %s could not be added.", "%s adı eklenemedi.", d.Host)
			if e := (*core.Error)(nil); errors.As(err, &e) {
				t = core.Join(" ", t, e.Message)
			}
			a.note(t)
			continue
		}
		a.out.Domains = append(a.out.Domains, d.Host)
	}
}

// reposByAddress finds connected repositories, whichever way their address is written.
func (s *Service) reposByAddress(ctx context.Context, p *core.Principal) (map[string]string, error) {
	rows, err := s.st.DB.QueryContext(ctx, `SELECT id, clone_url FROM repos ORDER BY created_at DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var id, address string
		if err := rows.Scan(&id, &address); err != nil {
			return nil, err
		}
		if p.RepoLevel(id) >= core.LevelUse {
			out[repoAddress(address)] = id
		}
	}
	delete(out, "")
	return out, rows.Err()
}

// repoAddress is host/owner/name of https://host/owner/name.git, ssh://git@host:22/owner/name and git@host:owner/name.
func repoAddress(raw string) string {
	raw = strings.TrimSpace(raw)
	if !strings.Contains(raw, "://") {
		host, name, ok := strings.Cut(raw[strings.LastIndexByte(raw, '@')+1:], ":")
		if !ok {
			return ""
		}
		raw = "ssh://" + host + "/" + strings.TrimPrefix(name, "/")
	}
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" {
		return ""
	}
	return strings.ToLower(u.Hostname() + "/" + strings.TrimSuffix(strings.Trim(u.Path, "/"), ".git"))
}

// shownAddress leaves out a password that somebody wrote into the address of a repository.
func shownAddress(raw string) string {
	if u, err := url.Parse(raw); err == nil && u.User != nil && u.Scheme != "ssh" {
		u.User = nil
		return u.String()
	}
	return raw
}
