package cli

import (
	"context"
	"io"
	"maps"
	"math"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path"
	"slices"
	"strconv"
	"strings"

	"github.com/boracomet/gocker/internal/appfile"
	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/scan"
)

// planner compares a file with a panel. It only reads; what would change becomes the steps of the parts.
type planner struct {
	s       *session
	w       world
	file    appfile.Panel
	remove  bool // take away what the file does not name
	created bool // the app was made a moment ago: nobody can be asked any more, and nothing is taken away

	parts []*section
	asks  []*ask
	late  []*appRow // they use the changes after their next deployment
	open  bool      // a new app still lacks a value

	hosts map[string]string // every domain in the file, and its app there
	goes  map[string]string // the domains to take away, and where to ask for that
	gone  map[string]bool   // those that were taken away
	below *section          // paths of names. They come after all apps: another one may only get the name on the way
}

// section is one app, one project or the checks.
type section struct {
	name  string
	fresh bool
	lines []mark
	stay  []string // on the panel, not in the file
	more  []string // settings the file does not name
	steps []func(context.Context) error
}

// mark begins with + for something new, ~ for a change and - for something that goes.
type mark struct {
	sign byte
	text string
}

func (p *section) add(sign byte, text string) { p.lines = append(p.lines, mark{sign, text}) }

func (p *section) change(what, from, to string) { p.add('~', what+": "+from+" → "+to) }

func (p *section) do(step func(context.Context) error) { p.steps = append(p.steps, step) }

// ask is a value that the file only names.
type ask struct {
	where, name string
	value       string
}

func (s *session) apply(ctx context.Context, in input) error {
	file, err := readPanelFile(in.words[0])
	if err != nil {
		return err
	}
	w, err := s.look(ctx)
	if err != nil {
		return err
	}
	p := &planner{s: s, w: w, file: file, remove: in.has("delete"), hosts: map[string]string{}, goes: map[string]string{}, gone: map[string]bool{}, below: &section{name: s.text("Paths of domains", "Alan adlarının yolları")}}
	if err := p.plan(ctx); err != nil {
		return err
	}
	if !p.show() {
		s.good(core.T("Everything is already as the file says.", "Her şey zaten dosyada yazdığı gibi."))
		p.waiting()
		return nil
	}
	if err := p.mayAsk(); err != nil {
		return err
	}
	if !in.has("yes") {
		if !s.keyboard {
			s.note(core.T("Nothing was changed. To make these changes without a question, add --yes.", "Hiçbir şey değiştirilmedi. Bu değişiklikleri soru sormadan yapmak için --yes ekleyin."))
			return &ExitError{exitFailed}
		}
		answer, err := s.ask(ctx, core.T("Make these changes? Type yes or no:", "Bu değişiklikler yapılsın mı? evet ya da hayır yazın:"))
		if err != nil {
			return err
		}
		if !slices.Contains([]string{"yes", "y", "evet", "e"}, fold(answer)) {
			s.note(core.T("Nothing was changed.", "Hiçbir şey değiştirilmedi."))
			return &ExitError{exitFailed}
		}
	}
	if err := p.fill(ctx); err != nil {
		return err
	}
	return p.run(ctx)
}

func readPanelFile(name string) (appfile.Panel, error) {
	f, err := os.Open(name)
	if err != nil {
		return appfile.Panel{}, problem("no_file", "The file %s could not be opened. Is the name right?", "%s dosyası açılamadı. Adı doğru mu?", word(name)).With(err)
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, appfile.MaxPanel+1))
	if err != nil {
		return appfile.Panel{}, problem("no_file", "The file %s could not be read.", "%s dosyası okunamadı.", word(name)).With(err)
	}
	if len(raw) > appfile.MaxPanel {
		return appfile.Panel{}, errTooLong
	}
	return appfile.ParsePanel(string(raw))
}

// show prints the difference and tells whether there is one.
func (p *planner) show() bool {
	s, some := p.s, false
	for _, x := range p.parts {
		if len(x.lines) > 0 {
			some = true
			title := x.name
			if x.fresh {
				title += " " + s.text("(new)", "(yeni)")
			}
			s.put(s.out, bold, title)
			for _, l := range x.lines {
				s.put(s.out, map[byte]string{'+': green, '~': yellow, '-': red}[l.sign], "  "+string(l.sign)+" "+l.text)
			}
		}
	}
	for _, x := range p.parts {
		if len(x.stay) > 0 {
			s.note(core.Tf("%s has more than the file names. It stays as it is; --delete takes it away: %s", "%s, dosyada yazandan fazlasını içeriyor. Olduğu gibi kalır; --delete kaldırır: %s", x.name, strings.Join(x.stay, ", ")))
		}
	}
	for _, x := range p.parts {
		if len(x.more) > 0 {
			s.note(core.Tf("%s has settings that the file does not name. They stay as they are: %s", "%s, dosyada yazmayan ayarlara sahip. Oldukları gibi kalırlar: %s", x.name, strings.Join(x.more, ", ")))
		}
	}
	if p.file.Apps != nil {
		var others []string
		for _, a := range p.w.apps {
			if _, there := p.file.Apps[a.Slug]; !there {
				others = append(others, a.Slug)
			}
		}
		if len(others) > 0 {
			s.note(core.Tf("These apps are not in the file and are left alone: %s", "Bu uygulamalar dosyada yok, onlara dokunulmaz: %s", strings.Join(others, ", ")))
		}
	}
	return some
}

// mayAsk stops before anything is changed when values are missing and nobody is there to type them.
func (p *planner) mayAsk() error {
	if len(p.asks) == 0 || p.s.keyboard {
		return nil
	}
	names := make([]string, len(p.asks))
	for i, a := range p.asks {
		names[i] = "  " + a.where + ": " + a.name
	}
	return problem("missing_secrets",
		"The panel does not have these secrets yet, and the file only names them:\n%s\nNothing was changed. Run this command once in a terminal, where you can type them, or store them with: gocker env APP set NAME --secret",
		"Panelde bu gizli değerler henüz yok, dosyada da yalnızca adları yazıyor:\n%s\nHiçbir şey değiştirilmedi. Bu komutu bir kez, değerleri yazabileceğiniz bir terminalde çalıştırın ya da şöyle kaydedin: gocker env UYGULAMA set AD --secret", strings.Join(names, "\n"))
}

func (p *planner) fill(ctx context.Context) error {
	for _, a := range p.asks {
		value, err := p.s.secret(ctx, core.Tf("%s of %s (not shown while you type):", "%[2]s için %[1]s (yazarken görünmez):", a.name, a.where), nil)
		if err != nil {
			return err
		}
		if value == "" {
			return problem(errNothingTyped.Code, "Nothing was entered, so nothing was changed.", "Hiçbir şey girilmedi, bu yüzden hiçbir şey değiştirilmedi.")
		}
		a.value = value
	}
	return nil
}

func (p *planner) run(ctx context.Context) error {
	for i := 0; i < len(p.parts); i++ {
		for _, step := range p.parts[i].steps {
			if err := step(ctx); err != nil {
				p.s.note(core.Tf("It stopped at %s. What was done before that stays; the same command goes on from there.", "%s üzerinde durdu. Ondan önce yapılanlar kalır; aynı komut oradan devam eder.", p.parts[i].name))
				return err
			}
		}
	}
	if p.open {
		p.s.good(core.T("Done, except for the values named above.", "Bitti, yukarıda adı geçen değerler dışında."))
	} else {
		p.s.good(core.T("Done. The panel is as the file says.", "Bitti. Panel artık dosyada yazdığı gibi."))
	}
	p.waiting()
	var names []string
	for _, a := range p.late {
		if !slices.Contains(names, a.Slug) {
			names = append(names, a.Slug)
		}
	}
	if len(names) > 0 {
		p.s.say(core.Tf("Some changes count after the next deployment of: %s. Start one: gocker deploy %s", "Bazı değişiklikler şunların bir sonraki yayına alınmasından sonra geçerli olur: %s. Başlatmak için: gocker deploy %s", strings.Join(names, ", "), names[0]))
	}
	return nil
}

// waiting names the apps that never went live: their settings are right, but the first version failed or is on its way.
func (p *planner) waiting() {
	var names []string
	for _, a := range p.w.apps {
		if _, there := p.file.Apps[a.Slug]; there && a.CurrentID == "" {
			names = append(names, a.Slug)
		}
	}
	if len(names) > 0 {
		p.s.note(core.Tf("These apps are not online: %s\nSee why: gocker versions %s", "Bu uygulamalar yayında değil: %s\nNedenini görmek için: gocker versions %s", strings.Join(names, ", "), names[0]))
	}
}

func (p *planner) plan(ctx context.Context) error {
	for _, name := range slices.Sorted(maps.Keys(p.file.Projects)) {
		if err := p.project(ctx, name, p.file.Projects[name]); err != nil {
			return err
		}
	}
	for _, name := range slices.Sorted(maps.Keys(p.file.Apps)) {
		if err := p.app(ctx, name, p.file.Apps[name]); err != nil {
			return err
		}
	}
	for _, a := range p.w.apps {
		for _, d := range a.Domains {
			key := host(d.Host + d.Path)
			if app, there := p.hosts[key]; there && app != a.Slug && p.goes[key] == "" {
				return problem("domain_taken", "%s: %s leads to %s on the panel. Write that app with its domains in the file too and add --delete, so that the name can move. Nothing was changed.",
					"%s: %s panelde %s uygulamasına götürüyor. Adın taşınabilmesi için o uygulamayı da alan adlarıyla dosyaya yazın ve --delete ekleyin. Hiçbir şey değiştirilmedi.", app, key, a.Slug)
			}
			_, stays := p.hosts[host(d.Host)]
			if d.Path != "" && !stays && p.goes[host(d.Host)] != "" && p.goes[key] == "" {
				if p.hosts[key] != "" {
					return problem("name_goes", "%s: the file takes the name %s away from its app but keeps the path %s. A path needs its name. Write the name in the file too, or take the path out. Nothing was changed.",
						"%s: dosya %s adını uygulamasından kaldırıyor ama %s yolunu tutuyor. Bir yolun adı da olmalı. Adı da dosyaya yazın ya da yolu çıkarın. Hiçbir şey değiştirilmedi.", a.Slug, host(d.Host), key)
				}
				p.below.add('-', a.Slug+": domains "+d.Host+d.Path) // it goes with the name
			}
			if d.Path != "" && stays && p.goes[key] == "" {
				p.below.do(func(ctx context.Context) error { // the paths go with a name that moves
					if !p.gone[host(d.Host)] {
						return nil
					}
					return p.send(ctx, nil, http.MethodPost, appPath(a.appView)+"/domains", map[string]any{"host": key, "strip": d.Strip, "service": d.Service, "port": d.Port})
				})
			}
		}
	}
	p.parts = append(p.parts, p.below)
	if p.file.Checks != nil {
		return p.checks(ctx)
	}
	return nil
}

func (p *planner) section(name string) *section {
	x := &section{name: name}
	p.parts = append(p.parts, x)
	return x
}

// send makes a change whose answer may say that the app needs a new version.
func (p *planner) send(ctx context.Context, a *appRow, method, path string, body any) error {
	var answer struct {
		NeedsDeploy bool `json:"needsDeploy"`
	}
	_, err := p.s.panel.call(ctx, method, path, body, &answer)
	if err == nil && answer.NeedsDeploy && a != nil && (a.CurrentID != "" || p.created) {
		p.late = append(p.late, a)
	}
	return err
}

func mayNotManage(name string) error {
	return problem("not_yours", "You may not change %s. Nothing was changed.", "%s üzerinde değişiklik yapma yetkiniz yok. Hiçbir şey değiştirilmedi.", word(name))
}

func (w *world) projectAt(name string) int {
	return slices.IndexFunc(w.projects, func(x projectRow) bool { return fold(x.Name) == fold(name) })
}

func (r projectRow) environmentAt(name string) int {
	return slices.IndexFunc(r.Environments, func(x environmentRow) bool { return fold(x.Name) == fold(name) })
}

func (p *planner) project(ctx context.Context, name string, want appfile.Project) error {
	names := slices.Sorted(maps.Keys(want.Environments))
	at := p.w.projectAt(name)
	x, id := p.section(p.s.textf("Project %s", "Proje: %s", name)), ""
	if at >= 0 {
		id = p.w.projects[at].ID
	} else {
		if len(names) == 0 {
			return problem("no_environment", "The project %s is new and needs at least one environment, for example Live.", "%s projesi yeni ve en az bir ortama ihtiyacı var, örneğin Canlı.", word(name))
		}
		x.fresh = true
		for _, e := range names {
			x.add('+', "environments: "+e)
		}
		x.do(func(ctx context.Context) error {
			return p.group(ctx, http.MethodPost, "/projects", map[string]any{"name": name, "environments": names})
		})
	}
	level := func(l core.Level, name string) error {
		if at >= 0 && l < core.LevelManage {
			return mayNotManage(name)
		}
		return nil
	}
	if want.Env != nil || want.Secrets != nil || want.BuildSecrets != nil {
		if at >= 0 {
			if err := level(p.w.projects[at].Level, name); err != nil {
				return err
			}
		}
		err := p.vars(ctx, x, varsPlace{where: name, fresh: at < 0, path: func() string { return groupPath("projects", p.w.projects[p.w.projectAt(name)].ID) }}, want.Vars)
		if err != nil {
			return err
		}
	}
	var was projectRow
	if at >= 0 {
		was = p.w.projects[at]
	}
	p.bounds(x, name, want, was)
	for _, e := range names {
		fresh, vars := at < 0, want.Environments[e]
		if at >= 0 {
			i := p.w.projects[at].environmentAt(e)
			if fresh = i < 0; fresh {
				if err := level(p.w.projects[at].Level, name); err != nil {
					return err
				}
				x.add('+', "environments: "+e)
				x.do(func(ctx context.Context) error {
					return p.group(ctx, http.MethodPost, "/projects/"+url.PathEscape(id)+"/environments", map[string]any{"name": e})
				})
			} else if vars.Env != nil || vars.Secrets != nil || vars.BuildSecrets != nil {
				if err := level(p.w.projects[at].Environments[i].Level, name+" / "+e); err != nil {
					return err
				}
			}
		}
		err := p.vars(ctx, x, varsPlace{where: name + " / " + e, prefix: e + ": ", fresh: fresh, path: func() string { return groupPath("environments", p.w.environment(name, e)) }}, vars)
		if err != nil {
			return err
		}
	}
	return nil
}

// bounds plans the network of a project and its limits, before its apps come.
func (p *planner) bounds(x *section, name string, want appfile.Project, was projectRow) {
	var network, limits settings
	see(&network, "apart", "apart", want.Apart, &was.Apart, strconv.FormatBool, plain[bool])
	if l, have := want.Limits, was.limits(); l != nil {
		see(&limits, "limits memory", "memoryMb", l.Memory, have.Memory, strconv.Itoa, plain[int])
		see(&limits, "limits cpu", "cpuMilli", l.CPU, have.CPU, showCores, milli)
		see(&limits, "limits apps", "apps", l.Apps, have.Apps, strconv.Itoa, plain[int])
	}
	for _, one := range []struct {
		path string
		list settings
	}{{"/apart", network}, {"/limits", limits}} {
		body := map[string]any{}
		for _, f := range one.list {
			if !f.same {
				x.change(f.word, f.was, f.is)
				maps.Copy(body, f.body)
			}
		}
		if len(body) > 0 {
			x.do(func(ctx context.Context) error {
				return p.group(ctx, http.MethodPut, "/projects/"+url.PathEscape(p.w.projects[p.w.projectAt(name)].ID)+one.path, body)
			})
		}
	}
}

func showCores(v float64) string { return strconv.FormatFloat(v, 'g', -1, 64) }
func milli(v float64) any        { return int(math.Round(v * 1000)) }

// group changes a project or an environment and learns the IDs of what is there now.
func (p *planner) group(ctx context.Context, method, path string, body any) error {
	if _, err := p.s.panel.call(ctx, method, path, body, nil); err != nil {
		return err
	}
	now, err := listOf[projectRow](ctx, p.s, "/projects")
	if err == nil {
		p.w.projects = now
	}
	return err
}

func (w *world) environment(project, name string) string {
	if at := w.projectAt(project); at >= 0 {
		if i := w.projects[at].environmentAt(name); i >= 0 {
			return w.projects[at].Environments[i].ID
		}
	}
	return ""
}

// varsPlace is where variables belong: an app, a project or an environment.
type varsPlace struct {
	where, prefix string
	fresh         bool
	app           *appRow       // nil for a group
	path          func() string // known only when a new group was made
	have          []storedVar   // of an app
}

func (p *planner) vars(ctx context.Context, x *section, at varsPlace, want appfile.Vars) error {
	if at.app == nil && !at.fresh && (want.Env != nil || want.Secrets != nil || want.BuildSecrets != nil) {
		var err error
		if at.have, err = listOf[storedVar](ctx, p.s, at.path()); err != nil {
			return err
		}
	}
	changes, drop, err := p.varChanges(x, at, want)
	if err != nil || len(changes)+len(drop) == 0 {
		return err
	}
	x.do(func(ctx context.Context) error {
		path := at.path()
		now, err := listOf[storedVar](ctx, p.s, path) // once more: what somebody added meanwhile must not be lost
		if err != nil {
			return err
		}
		items := []storedVar{}
		for _, v := range now {
			if _, changed := changes[v.Key]; !changed && !slices.Contains(drop, v.Key) {
				items = append(items, storedVar{Key: v.Key, Secret: v.Secret})
			}
		}
		for _, key := range slices.Sorted(maps.Keys(changes)) {
			items = append(items, changes[key]())
		}
		if at.app != nil {
			return p.send(ctx, at.app, http.MethodPut, path, map[string]any{"items": items})
		}
		var answer struct {
			Apps []struct {
				ID string `json:"id"`
			} `json:"apps"`
		}
		_, err = p.s.panel.call(ctx, http.MethodPut, path, map[string]any{"items": items}, &answer)
		for _, a := range answer.Apps {
			if i := slices.IndexFunc(p.w.apps, func(b appRow) bool { return b.ID == a.ID }); i >= 0 {
				p.late = append(p.late, &p.w.apps[i])
			}
		}
		return err
	})
	return nil
}

// varChanges finds the variables to send and those to take away. A value that somebody still has to type is read when
// the change is made.
func (p *planner) varChanges(x *section, at varsPlace, want appfile.Vars) (changes map[string]func() storedVar, drop []string, err error) {
	changes = map[string]func() storedVar{}
	have := map[string]storedVar{}
	for _, v := range at.have {
		have[v.Key] = v
	}
	shared := func(v storedVar) string {
		if v.Shared == nil {
			return ""
		}
		return *v.Shared
	}
	none := ""
	for _, key := range slices.Sorted(maps.Keys(want.Env)) {
		value, name := string(want.Env[key]), at.prefix+"env "+key
		was, there := have[key]
		switch {
		case there && was.Secret && shared(was) == "":
			return nil, nil, problem("is_secret",
				"%s: %s is a secret on the panel, but its value stands in the file. Write only its name, under secrets, or remove it from the panel first. Nothing was changed.",
				"%s: %s panelde gizli bir değer ama dosyada değeri yazıyor. Yalnızca adını secrets altına yazın ya da önce panelden kaldırın. Hiçbir şey değiştirilmedi.", at.where, key)
		case !there:
			x.add('+', name+": "+shownVariable(key, value))
		case shared(was) != "":
			x.change(name, "shared "+shared(was), shownVariable(key, value))
		case was.Value == nil || *was.Value != value:
			before := ""
			if was.Value != nil {
				before = *was.Value
			}
			x.change(name, shownVariable(key, before), shownVariable(key, value))
		default:
			continue
		}
		changes[key] = func() storedVar {
			v := storedVar{Key: key, Value: &value}
			if at.app != nil {
				v.Shared = &none
			}
			return v
		}
	}
	secret := func(key string, build bool) {
		was, there := have[key]
		name := at.prefix + "secret " + key
		if !there || shared(was) != "" { // the value of a shared one is not its own
			if p.created {
				p.open = true
				p.s.note(core.Tf("%s still needs a value for %s: gocker env %s set %s --secret", "%s için %s değeri hâlâ eksik: gocker env %s set %s --secret", at.where, key, at.where, key))
				return
			}
			x.add('+', name)
			a := p.want(at.where, key)
			changes[key] = func() storedVar {
				v := storedVar{Key: key, Value: &a.value, Secret: true, Build: &build}
				if there {
					v.Shared = &none
				}
				return v
			}
			return
		}
		builds := was.Build != nil && *was.Build
		if was.Secret && builds == build {
			return
		}
		if !was.Secret {
			x.add('~', name+": "+p.s.text("becomes a secret and keeps its value", "gizli olur, değeri aynı kalır"))
		} else {
			x.change(name+", "+p.s.text("also for the build", "hazırlama sırasında da"), strconv.FormatBool(builds), strconv.FormatBool(build))
		}
		changes[key] = func() storedVar { return storedVar{Key: key, Secret: true, Build: &build} }
	}
	for _, key := range want.Secrets {
		secret(key, false)
	}
	for _, key := range want.BuildSecrets {
		secret(key, true)
	}
	for _, key := range slices.Sorted(maps.Keys(want.Shared)) {
		from := want.Shared[key]
		switch was, there := have[key]; {
		case !there:
			x.add('+', "shared "+key+": "+from)
		case shared(was) == from:
			continue
		case shared(was) != "":
			x.change("shared "+key, shared(was), from)
		default:
			x.add('~', "shared "+key+": "+from+" "+p.s.text("(in place of its own value)", "(kendi değerinin yerine)"))
		}
		changes[key] = func() storedVar { return storedVar{Key: key, Shared: &from} }
	}
	named := map[string]bool{}
	for _, key := range slices.Concat(slices.Collect(maps.Keys(want.Env)), want.Secrets, want.BuildSecrets, slices.Collect(maps.Keys(want.Shared))) {
		named[key] = true
	}
	for _, v := range at.have {
		if named[v.Key] || v.Secret && want.Secrets == nil && want.BuildSecrets == nil || !v.Secret && want.Env == nil {
			continue
		}
		if p.extra(x, at.prefix+"env "+v.Key) {
			drop = append(drop, v.Key)
		}
	}
	return changes, drop, nil
}

// want remembers a value to ask for.
func (p *planner) want(where, name string) *ask {
	a := &ask{where: where, name: name}
	p.asks = append(p.asks, a)
	return a
}

// extra decides about something the file does not name.
func (p *planner) extra(x *section, what string) (remove bool) {
	switch {
	case p.created:
	case p.remove:
		x.add('-', what)
		return true
	default:
		x.stay = append(x.stay, what)
	}
	return false
}

// shownVariable hides what somebody forgot to mark as a secret: this also lands in the log of a pipeline.
func shownVariable(key, value string) string {
	switch {
	case value == "":
		return `""`
	case scan.LooksSecret(key, value):
		return "••••••"
	}
	return short(shownValue(value), 80)
}

func shownText(v string) string { return shownVariable("", v) }

// setting is one line of an app in the file beside what the panel has.
type setting struct {
	word    string // in the file
	api     string // in the API, "" when it cannot be changed this way
	was, is string // to read
	same    bool
	body    map[string]any
}

type settings []setting

// see adds a setting that the file names.
func see[T comparable](l *settings, word, api string, want, have *T, show func(T) string, value func(T) any) {
	if want == nil {
		return
	}
	var was T
	if have != nil {
		was = *have
	}
	l.add(setting{word: word, api: api, was: show(was), is: show(*want), same: was == *want, body: map[string]any{api: value(*want)}})
}

func (l *settings) add(x setting) { *l = append(*l, x) }

func plain[T any](v T) any { return v }

func (l *settings) str(word, api string, want, have *string) {
	if want != nil {
		trimmed := strings.TrimSpace(*want)
		want = &trimmed
	}
	see(l, word, api, want, have, shownText, plain[string])
}

// path is a text that names a place in the code.
func (l *settings) path(word, api string, want, have *string) {
	if want != nil {
		clean := inside(*want)
		want = &clean
	}
	l.str(word, api, want, have)
}

// inside writes a path the way the panel keeps it.
func inside(p string) string {
	if p = strings.TrimSpace(p); p != "" {
		p = path.Clean(p)
	}
	if p == "." {
		return ""
	}
	return p
}

func each(list []string, do func(string) string) []string {
	if list == nil {
		return nil
	}
	out := make([]string, len(list))
	for i, v := range list {
		out[i] = do(v)
	}
	return out
}

func (l *settings) list(word, api string, want, have []string) {
	if want == nil {
		return
	}
	want, have = slices.Compact(slices.Sorted(slices.Values(want))), slices.Sorted(slices.Values(have))
	l.add(setting{word: word, api: api, was: shownText(strings.Join(have, ", ")), is: shownText(strings.Join(want, ", ")), same: slices.Equal(want, have), body: map[string]any{api: want}})
}

func compare(want, have appfile.PanelApp) settings {
	var l settings
	yes := true
	l.str("name", "name", want.Name, have.Name)
	l.str("repo", "", want.Repo, have.Repo)
	l.str("template", "", want.Template, have.Template)
	l.str("image", "image", want.Image, have.Image)
	if want.Server != nil && *want.Server == "" {
		want.Server = nil
	}
	l.str("server", "", want.Server, or(have.Server, core.OnPanel))
	see(&l, "container", "", want.Container, or(have.Container, yes), strconv.FormatBool, plain[bool])
	l.str("branch", "branch", want.Branch, have.Branch)
	l.str("tag", "tagPattern", want.TagPattern, have.TagPattern)
	l.path("folder", "rootDir", want.Folder, have.Folder)
	l.list("watch", "watch", each(want.Watch, inside), have.Watch)
	if want.Compose != nil {
		c := *want.Compose
		c.File = inside(c.File)
		want.Compose = &c
	}
	see(&l, "compose", "compose", want.Compose, have.Compose, showCompose, func(c appfile.Compose) any {
		return map[string]any{"file": c.File, "service": c.Service, "trusted": c.Trusted}
	})
	see(&l, "auto", "autoDeploy", want.Auto, have.Auto, strconv.FormatBool, plain[bool])
	l.path("dockerfile", "dockerfile", want.Dockerfile, have.Dockerfile)
	if n := len(l) - 1; want.Dockerfile != nil {
		l[n].body["buildMethod"] = core.BuildDockerfile
		if *want.Dockerfile == "" {
			l[n].body["buildMethod"] = core.BuildAuto
		}
	}
	l.str("build", "buildCmd", want.Build, have.Build)
	l.str("before", "beforeCmd", want.Before, have.Before)
	l.str("start", "runCmd", want.Start, have.Start)
	see(&l, "port", "port", want.Port, have.Port, strconv.Itoa, plain[int])
	see(&l, "web", "web", want.Web, have.Web, strconv.FormatBool, plain[bool])
	l.str("health", "healthPath", want.Health, have.Health)
	see(&l, "memory", "memoryMb", want.Memory, have.Memory, strconv.Itoa, plain[int])
	if want.CPU != nil {
		cpu := math.Round(*want.CPU*1000) / 1000 // the panel counts in thousandths
		want.CPU = &cpu
	}
	see(&l, "cpu", "cpuMilli", want.CPU, have.CPU, showCores, milli)
	see(&l, "copies", "copies", want.Copies, have.Copies, strconv.Itoa, plain[int])
	if want.Most != nil && want.Copies != nil && *want.Most == *want.Copies { // the panel keeps it as a fixed number
		want.Most = new(int)
	}
	see(&l, "maxcopies", "copiesMax", want.Most, have.Most, strconv.Itoa, plain[int])
	see(&l, "sleep", "sleepAfter", want.Sleep, have.Sleep, strconv.Itoa, plain[int])
	see(&l, "noindex", "noIndex", want.NoIndex, have.NoIndex, strconv.FormatBool, plain[bool])
	l.list("tags", "tags", want.Tags, have.Tags)
	return l
}

// alwaysThere are the settings that every app has. The others are only worth a word when somebody set them.
var alwaysThere = []string{"name", "repo", "template", "image", "branch", "auto", "port", "web", "memory", "cpu", "copies", "compose"}

// unnamed finds what is set on the panel although the file does not name it.
func unnamed(want, have appfile.PanelApp) (out []string) {
	named := func(l settings, word string) bool {
		return slices.ContainsFunc(l, func(f setting) bool { return f.word == word })
	}
	told := compare(want, have)
	for _, f := range compare(have, appfile.PanelApp{}) {
		if !slices.Contains(alwaysThere, f.word) && !named(told, f.word) {
			out = append(out, f.word)
		}
	}
	if have.Also != nil && want.Also == nil {
		out = append(out, "also")
	}
	if have.Project != nil && want.Project == nil {
		out = append(out, "project")
	}
	switch {
	case have.Access == nil:
	case want.Access == nil:
		out = append(out, "access")
	default:
		told := compareAccess(*want.Access, *have.Access)
		for _, f := range compareAccess(*have.Access, appfile.Access{}) {
			if !named(told, f.word) {
				out = append(out, f.word)
			}
		}
		if have.Access.Password != nil && want.Access.Password == nil && len(want.Access.People) == 0 {
			out = append(out, "access password")
		}
	}
	return out
}

func or[T any](v *T, usual T) *T {
	if v == nil {
		return &usual
	}
	return v
}

func showCompose(c appfile.Compose) string {
	return "file " + shownText(c.File) + ", service " + shownText(c.Service) + ", trusted " + strconv.FormatBool(c.Trusted)
}

func (p *planner) app(ctx context.Context, name string, want appfile.PanelApp) error {
	x := p.section(name)
	for _, d := range want.Domains {
		if _, there := p.hosts[host(d.Host)]; there {
			return problem("double_domain", "%s is there twice in the file. A name can only lead to one place. Nothing was changed.", "%s dosyada iki kez yazılmış. Bir ad yalnızca tek bir yere götürebilir. Hiçbir şey değiştirilmedi.", host(d.Host))
		}
		p.hosts[host(d.Host)] = name
	}
	i := slices.IndexFunc(p.w.apps, func(a appRow) bool { return a.Slug == name })
	if i < 0 {
		return p.newApp(ctx, x, name, want)
	}
	a := &p.w.apps[i]
	if a.Level < core.LevelManage {
		return mayNotManage(name)
	}
	d, err := p.s.details(ctx, *a)
	if err != nil {
		return err
	}
	return p.differences(ctx, x, a, d, want)
}

// placeOf finds the environment the file means. The ID is "" when the project is made later.
func (p *planner) placeOf(name string, want appfile.PanelApp) (project, environment string, err error) {
	project = *want.Project
	if project == "" {
		return "", "", nil
	}
	var names []string
	if at := p.w.projectAt(project); at >= 0 {
		for _, e := range p.w.projects[at].Environments {
			names = append(names, e.Name)
		}
	}
	for file, f := range p.file.Projects {
		if fold(file) == fold(project) {
			for e := range f.Environments {
				if !slices.ContainsFunc(names, func(n string) bool { return fold(n) == fold(e) }) {
					names = append(names, e)
				}
			}
		}
	}
	slices.Sort(names)
	if want.Environment == nil && len(names) == 1 {
		return project, names[0], nil
	}
	if want.Environment == nil || !slices.ContainsFunc(names, func(n string) bool { return fold(n) == fold(*want.Environment) }) {
		if len(names) == 0 {
			return "", "", problem("no_project", "%s: there is no project called %s, neither on the panel nor in the file.", "%s: %s adında bir proje ne panelde ne de dosyada var.", name, word(project))
		}
		return "", "", problem("no_environment", "%s: write which environment of %s it belongs to. There are: %s", "%s: %s projesinin hangi ortamına ait olduğunu yazın. Olanlar: %s", name, word(project), strings.Join(names, ", "))
	}
	return project, *want.Environment, nil
}

// machines turns the names of servers into what the API calls them.
func (p *planner) machines(ctx context.Context, names []string) ([]string, error) {
	ids := []string{}
	for _, name := range names {
		if fold(name) == core.OnPanel {
			ids = append(ids, core.OnPanel)
			continue
		}
		id, err := p.s.serverID(ctx, name)
		if err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, nil
}

// differences plans everything an app needs to become what the file says.
func (p *planner) differences(ctx context.Context, x *section, a *appRow, d details, want appfile.PanelApp) error {
	have, path := p.w.describe(*a, d), appPath(a.appView)
	if !p.created {
		x.more = unnamed(want, have)
	}
	if err := p.vars(ctx, x, varsPlace{where: a.Slug, app: a, path: func() string { return path + "/env" }, have: d.vars}, want.Vars); err != nil {
		return err
	}
	// Stored data allows only one copy, so whichever makes room for the other comes first.
	if len(want.Volumes) == 0 {
		if err := p.volumes(x, a, d.volumes, want.Volumes); err != nil {
			return err
		}
	}
	body := map[string]any{}
	for _, f := range compare(want, have) {
		if f.same {
			continue
		}
		if f.api != "" && a.FromFile.Has(f.api) {
			return inCode(a.Slug, f.word)
		}
		if f.api == "" {
			return problem("cannot_change",
				"%s: %s is %s on the panel and %s in the file. This command cannot change that. Make it the same in the file, or change it in the panel. Nothing was changed.",
				"%s: %s panelde %s, dosyada %s. Bu komut bunu değiştiremez. Dosyada aynısını yazın ya da panelde değiştirin. Hiçbir şey değiştirilmedi.", a.Slug, f.word, f.was, f.is)
		}
		x.change(f.word, f.was, f.is)
		maps.Copy(body, f.body)
	}
	if want.Also != nil {
		var l settings
		if l.list("also", "alsoOn", want.Also, have.Also); !l[0].same {
			ids, err := p.machines(ctx, want.Also)
			if err != nil {
				return err
			}
			x.change("also", l[0].was, l[0].is)
			body["alsoOn"] = ids
		}
	}
	var move func() string // the environment may only be made on the way
	if want.Project != nil {
		project, environment, err := p.placeOf(a.Slug, want)
		if err != nil {
			return err
		}
		if was, in := p.w.place(a.EnvironmentID); fold(was) != fold(project) || fold(in) != fold(environment) {
			x.change("project", shownPlace(was, in), shownPlace(project, environment))
			move = func() string { return p.w.environment(project, environment) }
		}
	}
	if len(body) > 0 || move != nil {
		x.do(func(ctx context.Context) error {
			if move != nil {
				body["environmentId"] = move()
			}
			return p.send(ctx, a, http.MethodPatch, path, body)
		})
	}
	if len(want.Volumes) > 0 {
		if err := p.volumes(x, a, d.volumes, want.Volumes); err != nil {
			return err
		}
	}
	if want.Access != nil {
		p.access(x, a, d.guard, *want.Access)
	}
	if want.Tasks != nil {
		p.tasks(x, a, d.tasks, want.Tasks)
	}
	if want.Domains != nil {
		return p.domains(x, a, want.Domains)
	}
	return nil
}

func inCode(app, what string) error {
	return problem("in_app_file",
		"%s: %s comes from gocker.yaml in the code of the app. Take that line out of this file. Nothing was changed.",
		"%s: %s ayarı uygulamanın kodundaki gocker.yaml dosyasından geliyor. O satırı bu dosyadan çıkarın. Hiçbir şey değiştirilmedi.", app, what)
}

func shownPlace(project, environment string) string {
	if project == "" {
		return `""`
	}
	return project + " / " + environment
}

func (p *planner) volumes(x *section, a *appRow, have []core.Volume, want map[string]string) error {
	if want == nil {
		return nil
	}
	if a.FromFile.Has("volumes") {
		return inCode(a.Slug, "volumes")
	}
	was := map[string]string{}
	for _, v := range have {
		was[v.Name] = v.Path
	}
	changed, drop := map[string]string{}, []string{}
	for _, name := range slices.Sorted(maps.Keys(want)) {
		switch before, there := was[name]; {
		case !there:
			x.add('+', "volumes "+name+": "+want[name])
		case before != want[name]:
			x.change("volumes "+name, before, want[name])
		default:
			continue
		}
		changed[name] = want[name]
	}
	for _, v := range have {
		if _, named := want[v.Name]; !named && p.extra(x, "volumes "+v.Name) {
			drop = append(drop, v.Name)
		}
	}
	if len(changed)+len(drop) == 0 {
		return nil
	}
	x.do(func(ctx context.Context) error {
		now, err := p.s.volumesOf(ctx, *a)
		if err != nil {
			return err
		}
		items := []core.Volume{}
		for _, v := range now {
			if _, other := changed[v.Name]; !other && !slices.Contains(drop, v.Name) {
				items = append(items, v)
			}
		}
		for _, name := range slices.Sorted(maps.Keys(changed)) {
			items = append(items, core.Volume{Name: name, Path: changed[name]})
		}
		return p.send(ctx, a, http.MethodPut, appPath(a.appView)+"/volumes", map[string]any{"items": items})
	})
	return nil
}

func compareAccess(want, have appfile.Access) settings {
	var l settings
	l.list("access people", "people", each(want.People, account), have.People)
	l.list("access from", "from", each(want.From, network), have.From)
	see(&l, "access both", "both", want.Both, have.Both, strconv.FormatBool, plain[bool])
	l.list("access blocked", "blocked", each(want.Blocked, network), have.Blocked)
	l.list("access open", "open", each(want.Open, strings.TrimSpace), have.Open)
	see(&l, "access limit", "perMinute", want.Limit, have.Limit, strconv.Itoa, plain[int])
	return l
}

func (p *planner) access(x *section, a *appRow, have guardState, want appfile.Access) {
	body, was := map[string]any{}, access(have)
	if was == nil {
		was = &appfile.Access{}
	}
	for _, f := range compareAccess(want, *was) {
		if !f.same {
			x.change(f.word, f.was, f.is)
			maps.Copy(body, f.body)
		}
	}
	var password *ask
	switch {
	case want.Password == nil || *want.Password == have.Password:
	case *want.Password:
		x.add('+', "access password")
		password = p.want(a.Slug, p.s.text("The password for visitors", "Ziyaretçilerin parolası"))
	default:
		x.add('-', "access password")
		body["password"] = ""
	}
	if len(body) == 0 && password == nil {
		return
	}
	x.do(func(ctx context.Context) error {
		if password != nil {
			body["password"] = password.value
		}
		return p.send(ctx, nil, http.MethodPatch, appPath(a.appView)+"/guard", body)
	})
}

// network writes an address the way the panel keeps it. What is none is left for the panel to refuse.
func network(text string) string {
	text = strings.TrimSpace(text)
	if n, err := netip.ParsePrefix(text); err == nil {
		if n = n.Masked(); n.IsSingleIP() {
			return n.Addr().String()
		}
		return n.String()
	}
	if a, err := netip.ParseAddr(text); err == nil {
		return a.Unmap().WithZone("").String()
	}
	return text
}

// account does the same for a person or a group.
func account(who string) string {
	if who = strings.TrimSpace(who); strings.Contains(who, "@") {
		return strings.ToLower(who)
	}
	return who
}

// pairs finds for every entry of the file the one of the panel with the same name, -1 for a new one. Names can be there
// twice. left are those that nobody named.
func pairs[W, H any](want []W, have []H, same func(W, H) bool) (found []int, left []int) {
	used := make([]bool, len(have))
	for _, w := range want {
		at := -1
		for i, h := range have {
			if !used[i] && same(w, h) {
				at, used[i] = i, true
				break
			}
		}
		found = append(found, at)
	}
	for i := range have {
		if !used[i] {
			left = append(left, i)
		}
	}
	return found, left
}

func (p *planner) tasks(x *section, a *appRow, have []taskRow, want []appfile.Task) {
	base := appPath(a.appView) + "/tasks"
	found, left := pairs(want, have, func(w appfile.Task, h taskRow) bool { return strings.TrimSpace(w.Name) == h.Name })
	for i, t := range want {
		t = t.Filled()
		t.Name = strings.TrimSpace(t.Name)
		if t.Service == a.Compose.Service {
			t.Service = "" // the panel means the same by it
		}
		method, path, what := http.MethodPost, base, "tasks "+t.Name
		if at := found[i]; at < 0 {
			x.add('+', what+": "+t.Schedule+"  "+shownText(t.Command))
		} else {
			was := have[at].task()
			if was == t {
				continue
			}
			var l settings
			l.str("schedule", "", &t.Schedule, &was.Schedule)
			l.str("command", "", &t.Command, &was.Command)
			l.str("service", "", &t.Service, &was.Service)
			see(&l, "timeout", "", &t.Timeout, &was.Timeout, strconv.Itoa, plain[int])
			see(&l, "off", "", &t.Off, &was.Off, strconv.FormatBool, plain[bool])
			l.tell(x, what)
			method, path = http.MethodPut, base+"/"+url.PathEscape(have[at].ID)
		}
		x.do(func(ctx context.Context) error {
			return p.send(ctx, nil, method, path, map[string]any{"name": t.Name, "command": t.Command, "service": t.Service, "schedule": t.Schedule, "timeout": t.Timeout, "enabled": !t.Off})
		})
	}
	for _, i := range left {
		if p.extra(x, "tasks "+have[i].Name) {
			x.do(func(ctx context.Context) error {
				return p.send(ctx, nil, http.MethodDelete, base+"/"+url.PathEscape(have[i].ID), nil)
			})
		}
	}
}

// tell adds the lines of what differs inside of something with a name.
func (l settings) tell(x *section, what string) {
	for _, f := range l {
		if !f.same {
			x.change(what+", "+f.word, f.was, f.is)
		}
	}
}

// host is a name as the panel writes it, with its path when it has one.
func host(h string) string {
	h, path, _ := strings.Cut(h, "/")
	if h = strings.TrimSuffix(fold(h), "."); strings.Trim(path, "/") != "" {
		h += "/" + strings.Trim(path, "/")
	}
	return h
}

func shownDomain(d appfile.Domain) string {
	text := "domains " + d.Host
	if d.Strip {
		text += ", strip true"
	}
	if !d.Secure() {
		text += ", https false"
	}
	if d.Service != "" || d.Port != 0 {
		text += ", service " + shownText(d.Service) + ", port " + strconv.Itoa(d.Port)
	}
	if d.Via != "" {
		text += ", via " + d.Via
	}
	return text
}

// letGo takes a name away from its app: when that app has its turn, or before another one gets the name.
func (p *planner) letGo(ctx context.Context, host string) error {
	path := p.goes[host]
	if path == "" {
		return nil
	}
	delete(p.goes, host)
	p.gone[host] = true
	if name, _, below := strings.Cut(host, "/"); below && p.gone[name] {
		return nil // it went with the name
	}
	return p.send(ctx, nil, http.MethodDelete, path, nil)
}

// via is how a name that another app has now is led there. When it moves, the record goes with the old app, so the new
// one needs its own.
func (w *world) via(app, name string) string {
	for _, a := range w.apps {
		for _, d := range a.Domains {
			if a.Slug != app && d.Path == "" && host(d.Host) == name {
				return d.Via
			}
		}
	}
	return ""
}

func (p *planner) domains(x *section, a *appRow, want []appfile.Domain) error {
	base := appPath(a.appView) + "/domains"
	found, left := pairs(want, a.Domains, func(w appfile.Domain, h core.Domain) bool { return host(w.Host) == host(h.Host+h.Path) })
	for _, i := range left {
		if d := a.Domains[i]; p.extra(x, "domains "+d.Host+d.Path) {
			p.goes[host(d.Host+d.Path)] = base + "/" + url.PathEscape(d.ID)
			x.do(func(ctx context.Context) error { return p.letGo(ctx, host(d.Host+d.Path)) })
		}
	}
	for i, d := range want {
		when := x
		if strings.Contains(host(d.Host), "/") {
			when = p.below
			if at := found[i]; at >= 0 {
				was := a.Domains[at]
				if was.Strip == d.Strip && was.Service == d.Service && was.Port == d.Port {
					continue
				}
				x.add('-', shownDomain(domainOf(was)))
				p.goes[host(d.Host)] = base + "/" + url.PathEscape(was.ID)
			}
		} else if at := found[i]; at >= 0 {
			if was := a.Domains[at]; was.HTTPS != d.Secure() || was.Service != d.Service || was.Port != d.Port || d.Via != "" && was.Via != d.Via {
				return problem("domain_differs",
					"%s: %s leads to the app in another way than the file says (https, service, port or via). That cannot be changed while it is in use: take it away with gocker domain %s --remove %s, then run this command again. Nothing was changed.",
					"%s: %s uygulamaya dosyada yazandan farklı bir yolla götürüyor (https, service, port ya da via). Kullanımdayken değiştirilemez: gocker domain %s --remove %s ile kaldırın, sonra bu komutu yeniden çalıştırın. Hiçbir şey değiştirilmedi.",
					a.Slug, d.Host, a.Slug, d.Host)
			}
			continue
		} else if d.Via == "" {
			d.Via = p.w.via(a.Slug, host(d.Host))
		}
		x.add('+', shownDomain(d))
		body := map[string]any{"host": d.Host, "https": d.Secure(), "service": d.Service, "port": d.Port, "via": d.Via, "strip": d.Strip}
		when.do(func(ctx context.Context) error {
			if err := p.letGo(ctx, host(d.Host)); err != nil {
				return err
			}
			return p.send(ctx, nil, http.MethodPost, base, body)
		})
	}
	return nil
}

func (p *planner) checks(ctx context.Context) error {
	have, err := listOf[checkRow](ctx, p.s, "/checks")
	if err != nil {
		return err
	}
	x := p.section(p.s.text("Checks of addresses", "Adres kontrolleri"))
	found, left := pairs(p.file.Checks, have, func(w appfile.Check, h checkRow) bool { return strings.TrimSpace(w.Name) == h.Name })
	for i, c := range p.file.Checks {
		c = c.Filled()
		c.Name = strings.TrimSpace(c.Name)
		method, path := http.MethodPost, "/checks"
		if at := found[i]; at < 0 {
			x.add('+', c.Name+": "+shownText(c.URL))
		} else {
			was := have[at].check()
			if was == c {
				continue
			}
			var l settings
			l.str("url", "", &c.URL, &was.URL)
			l.str("method", "", &c.Method, &was.Method)
			for _, n := range []struct {
				word      string
				want, was *int
			}{{"every", &c.Every, &was.Every}, {"timeout", &c.Timeout, &was.Timeout}, {"expect", &c.Expect, &was.Expect}, {"fails", &c.Fails, &was.Fails}} {
				see(&l, n.word, "", n.want, n.was, strconv.Itoa, plain[int])
			}
			l.str("keyword", "", &c.Keyword, &was.Keyword)
			see(&l, "off", "", &c.Off, &was.Off, strconv.FormatBool, plain[bool])
			l.tell(x, c.Name)
			method, path = http.MethodPut, "/checks/"+url.PathEscape(have[at].ID)
		}
		body := map[string]any{"name": c.Name, "url": c.URL, "method": c.Method, "every": c.Every, "timeout": c.Timeout, "expect": c.Expect, "keyword": c.Keyword, "fails": c.Fails, "enabled": !c.Off}
		x.do(func(ctx context.Context) error { return p.send(ctx, nil, method, path, body) })
	}
	for _, i := range left {
		if p.extra(x, have[i].Name) {
			x.do(func(ctx context.Context) error {
				return p.send(ctx, nil, http.MethodDelete, "/checks/"+url.PathEscape(have[i].ID), nil)
			})
		}
	}
	return nil
}

// newApp plans an app that the panel does not have. It gets its variables and storage at once; the rest follows when
// it is there, and who may open it is settled before a domain leads to it.
func (p *planner) newApp(ctx context.Context, x *section, name string, want appfile.PanelApp) error {
	x.fresh = true
	body := map[string]any{"name": name, "slug": name} // what people read follows
	switch {
	case want.Repo != nil:
		id, err := p.repo(ctx, name, *want.Repo)
		if err != nil {
			return err
		}
		body["source"], body["repoId"] = core.SourceGit, id
	case want.Template != nil:
		body["source"], body["templateId"] = core.SourceTemplate, *want.Template
	case want.Image != nil:
		body["source"] = core.SourceImage
	default:
		return problem("no_source",
			"The app %s is not on the panel, and the file does not say where it comes from (repo, image or template). An app from a folder or with a compose file of its own has to be made first: gocker create %[1]s . Nothing was changed.",
			"%s uygulaması panelde yok ve dosyada nereden geldiği yazmıyor (repo, image ya da template). Bir klasörden gelen ya da kendi compose dosyası olan bir uygulamanın önce oluşturulması gerekir: gocker create %[1]s . Hiçbir şey değiştirilmedi.", name)
	}
	if want.Container != nil && !*want.Container {
		body["driver"] = core.DriverProcess
	} else if want.Compose != nil && want.Template == nil { // a ready-made one knows it by itself
		body["driver"] = core.DriverCompose
	}
	for _, f := range compare(want, appfile.PanelApp{}) {
		x.add('+', f.word+": "+f.is)
		switch {
		case f.word == "compose" && want.Template != nil: // the same
		case slices.Contains([]string{"name", "repo", "template", "server", "container", "copies", "maxcopies", "noindex", "sleep", "tags"}, f.word): // said already, or it follows
		default:
			maps.Copy(body, f.body)
		}
	}
	if want.Also != nil {
		if _, err := p.machines(ctx, want.Also); err != nil {
			return err
		}
		x.add('+', "also: "+strings.Join(want.Also, ", "))
	}
	if want.Server != nil && *want.Server != "" {
		ids, err := p.machines(ctx, []string{*want.Server})
		if err != nil {
			return err
		}
		if ids[0] != core.OnPanel {
			body["serverId"] = ids[0]
		}
	}
	project, environment := "", ""
	if want.Project != nil {
		var err error
		if project, environment, err = p.placeOf(name, want); err != nil {
			return err
		}
		x.add('+', "project: "+shownPlace(project, environment))
	}
	if want.Volumes != nil {
		vols := []core.Volume{}
		for _, v := range slices.Sorted(maps.Keys(want.Volumes)) {
			x.add('+', "volumes "+v+": "+want.Volumes[v])
			vols = append(vols, core.Volume{Name: v, Path: want.Volumes[v]})
		}
		body["volumes"] = vols
	}
	vars := want.Vars
	if want.Template != nil { // the panel makes up the passwords of a ready-made app by itself
		vars.Secrets, vars.BuildSecrets = nil, nil
	}
	changes, _, err := p.varChanges(x, varsPlace{where: name, fresh: true}, vars)
	if err != nil {
		return err
	}
	var password *ask
	if want.Access != nil {
		if want.Access.Password != nil && *want.Access.Password {
			x.add('+', "access password")
			password = p.want(name, p.s.text("The password for visitors", "Ziyaretçilerin parolası"))
		}
		for _, f := range compareAccess(*want.Access, appfile.Access{}) {
			x.add('+', f.word+": "+f.is)
		}
	}
	for _, t := range want.Tasks {
		x.add('+', "tasks "+t.Name+": "+t.Schedule+"  "+shownText(t.Command))
	}
	for i, d := range want.Domains {
		if d.Via == "" {
			d.Via = p.w.via(name, host(d.Host))
			want.Domains[i] = d
		}
		x.add('+', shownDomain(d))
	}
	if want.Domains != nil || want.Access != nil {
		body["address"] = false
	}
	x.do(func(ctx context.Context) error {
		if project != "" {
			body["environmentId"] = p.w.environment(project, environment)
		}
		env := []map[string]any{}
		for _, key := range slices.Sorted(maps.Keys(changes)) {
			v := changes[key]()
			one := map[string]any{"key": key, "secret": v.Secret, "build": v.Build != nil && *v.Build}
			if v.Value != nil {
				one["value"] = *v.Value
			}
			if v.Shared != nil {
				one["shared"] = *v.Shared
			}
			env = append(env, one)
		}
		body["env"] = env
		return p.create(ctx, name, want, body, password)
	})
	return nil
}

// create makes an app and gives it what POST /apps does not take.
func (p *planner) create(ctx context.Context, name string, want appfile.PanelApp, body map[string]any, password *ask) error {
	var made struct {
		Item       appRow          `json:"item"`
		Deployment core.Deployment `json:"deployment"`
	}
	if _, err := p.s.panel.call(ctx, http.MethodPost, "/apps", body, &made); err != nil {
		return err
	}
	a := &made.Item
	if a.ID == "" {
		return errNotGocker
	}
	d, err := p.s.details(ctx, *a)
	if err != nil {
		return err
	}
	rest := &planner{s: p.s, w: p.w, file: p.file, created: true, goes: p.goes, gone: p.gone, below: p.below}
	x := &section{}
	if err := rest.differences(ctx, x, a, d, want); err != nil {
		return err
	}
	for _, q := range rest.asks { // only the password for visitors: it was typed before
		if password != nil {
			q.value = password.value
		}
	}
	for _, step := range x.steps {
		if err := step(ctx); err != nil {
			return err
		}
	}
	p.late, p.open = append(p.late, rest.late...), p.open || rest.open
	if made.Deployment.ID != "" {
		return p.s.follow(ctx, a.appView, made.Deployment, true)
	}
	return nil
}

// repo finds the repository of a new app among those that are connected.
func (p *planner) repo(ctx context.Context, app, name string) (string, error) {
	repos, err := listOf[core.Repo](ctx, p.s, "/repos")
	if err != nil {
		return "", err
	}
	repos = slices.DeleteFunc(repos, func(r core.Repo) bool { return !strings.EqualFold(r.FullName, name) })
	switch len(repos) {
	case 0:
		return "", problem("no_repo", "%s comes from the repository %s, which is not connected with this panel. Connect it in the panel first. Nothing was changed.", "%s, %s deposundan geliyor ama bu depo panele bağlı değil. Önce panelde bağlayın. Hiçbir şey değiştirilmedi.", app, word(name))
	case 1:
		return repos[0].ID, nil
	}
	return "", problem("many_repos", "Several connected repositories are called %s. Make the app %s in the panel first. Nothing was changed.", "Bağlı birkaç deponun adı %s. Önce %s uygulamasını panelde oluşturun. Hiçbir şey değiştirilmedi.", word(name), app)
}
