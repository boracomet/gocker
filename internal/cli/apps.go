package cli

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/boracomet/gocker/internal/core"
)

// appView is what GET /apps tells about an app, as far as we show it.
type appView struct {
	core.App
	URL     string           `json:"url"`
	State   string           `json:"state"`
	Health  core.Text        `json:"health"`
	Current *core.Deployment `json:"current"`
	Share   *shareState      `json:"share"`
	Waiting *waitingState    `json:"waiting"`
	Trial   *trialState      `json:"trial"`

	Load *struct {
		Now int `json:"now"`
	} `json:"load"` // when the number of copies follows the load
	CopiesUp int       `json:"copiesUp"`
	Machines []machine `json:"machines"` // when it runs on several, its own first

	Unchecked bool `json:"unchecked"` // its machine does not answer
}

// copies is how many of it should run now on each of its machines.
func (a appView) copies() int {
	if a.Load != nil {
		return a.Load.Now
	}
	return max(a.Copies, 1)
}

// machine is one of several on which an app runs.
type machine struct {
	ServerID string    `json:"serverId"`
	Name     core.Text `json:"name"`
}

// shown is the state as people should read it: what was not checked is not called running.
func (a appView) shown() string {
	if a.Unchecked && a.State == "running" {
		return "unchecked"
	}
	return a.State
}

// waitingState is a version that is ready but not live yet.
type waitingState struct {
	Deployment core.Deployment `json:"deployment"`
	Until      int64           `json:"until"` // when versions go live again, 0 = they do now
}

// shareState is the temporary address of an app.
type shareState struct {
	Status  string    `json:"status"`
	URL     string    `json:"url"`
	Problem core.Text `json:"problem"`
}

type appList struct {
	Items []appView `json:"items"`
}

func (s *session) apps(ctx context.Context, in input) error {
	if err := s.signedIn(); err != nil {
		return err
	}
	var list appList
	raw, err := s.panel.get(ctx, "/apps", &list)
	if err != nil {
		return err
	}
	if in.has("json") {
		return s.writeJSON(raw)
	}
	if len(list.Items) == 0 {
		s.say(textNoApps)
		return nil
	}
	rows := make([][]cell, 0, len(list.Items))
	for _, a := range list.Items {
		version := "-"
		if a.Current != nil {
			version = versionName(*a.Current)
		}
		state, style := s.stateName(a.shown())
		name := a.Name
		if a.Slug != "" && fold(name) != a.Slug { // renamed, or another app had the name first
			name += " (" + a.Slug + ")"
		}
		rows = append(rows, []cell{{name, bold}, {state, style}, {version, ""}, {a.URL, ""}})
	}
	s.table([]string{s.text("NAME", "AD"), s.text("STATE", "DURUM"), s.text("VERSION", "SÜRÜM"), s.text("ADDRESS", "ADRES")}, rows)
	return nil
}

var textNoApps = core.T("There are no apps here that you may see. Create one in the panel.", "Burada görebileceğiniz bir uygulama yok. Panelde bir tane oluşturun.")

func versionName(d core.Deployment) string {
	name := fmt.Sprintf("#%d", d.Number)
	if d.CommitSHA != "" {
		name += " " + d.CommitSHA[:min(7, len(d.CommitSHA))]
	}
	return name
}

// stateName uses the words of the panel.
func (s *session) stateName(state string) (name, style string) {
	switch state {
	case "running":
		return s.text("Running", "Çalışıyor"), green
	case "unchecked":
		return s.text("Cannot be checked", "Kontrol edilemiyor"), yellow
	case "sleeping":
		return s.text("Sleeping", "Uyuyor"), faint
	case "stopped":
		return s.text("Stopped", "Durduruldu"), faint
	case "deploying":
		return s.text("Publishing", "Yayınlanıyor"), yellow
	case "crashed":
		return s.text("Keeps crashing", "Sürekli çöküyor"), red
	case "failed":
		return s.text("Could not start", "Başlatılamadı"), red
	case "new":
		return s.text("Not published yet", "Henüz yayınlanmadı"), faint
	}
	return state, ""
}

// findApp signs in and looks the app up that somebody named.
func (s *session) findApp(ctx context.Context, name string) (appView, error) {
	if err := s.signedIn(); err != nil {
		return appView{}, err
	}
	var list appList
	if _, err := s.panel.get(ctx, "/apps", &list); err != nil {
		return appView{}, err
	}
	return match(list.Items, name)
}

// match prefers the ID and the slug, which are unique, over the name, which is not. An app keeps its slug when it
// gets a new name, so the slug can be what another app is called now. Then nobody can know which one is meant.
func match(apps []appView, want string) (appView, error) {
	if len(apps) == 0 {
		return appView{}, &core.Error{Code: "no_app", Message: textNoApps}
	}
	key := fold(want)
	for _, a := range apps {
		if a.ID == want {
			return a, nil
		}
	}
	for _, a := range apps {
		if a.Slug != want {
			continue
		}
		if short := shortNames(apps); short(a) != a.Slug {
			both := slices.DeleteFunc(slices.Clone(apps), func(b appView) bool { return b.ID != a.ID && fold(b.Name) != key })
			return appView{}, problem("many_apps", "%s can mean several apps. Use the word on the left:\n%s", "%s birden fazla uygulama anlamına gelebilir. Soldaki kelimeyi kullanın:\n%s", word(want), candidates(both, short))
		}
		return a, nil
	}
	var same, near []appView
	for _, a := range apps {
		name, slug := fold(a.Name), fold(a.Slug)
		switch {
		case name == key || slug == key:
			same = append(same, a)
		case key != "" && (strings.Contains(name, key) || strings.Contains(slug, key)):
			near = append(near, a)
		}
	}
	if len(same) == 1 {
		return same[0], nil
	}
	if len(same) > 1 {
		list := candidates(same, shortNames(apps))
		return appView{}, problem("many_apps", "Several apps are called %s. Use the short name on the left:\n%s", "%s adında birden fazla uygulama var. Soldaki kısa adı kullanın:\n%s", word(want), list)
	}
	if len(near) == 0 {
		near = apps
	}
	list := candidates(near, shortNames(apps))
	return appView{}, problem("no_app", "There is no app called %s. Did you mean one of these?\n%s", "%s adında bir uygulama yok. Bunlardan birini mi demek istediniz?\n%s", word(want), list)
}

// fold ignores upper and lower case, also for the Turkish letters whose pairs differ from English.
func fold(s string) string {
	return strings.ToLower(strings.NewReplacer("İ", "i", "ı", "i", "I", "i").Replace(strings.TrimSpace(s)))
}

// shortNames tells the word that means one app and no other: its slug, or its ID when another app has the slug as
// its name and this one is called something else.
func shortNames(all []appView) func(appView) string {
	return func(a appView) string {
		taken := fold(a.Name) != a.Slug && slices.ContainsFunc(all, func(b appView) bool { return b.ID != a.ID && fold(b.Name) == a.Slug })
		if taken {
			return a.ID
		}
		return a.Slug
	}
}

func candidates(apps []appView, short func(appView) string) string {
	const most = 15
	rows := [][]string{}
	for _, a := range apps[:min(most, len(apps))] {
		rows = append(rows, []string{word(short(a)), word(a.Name)})
	}
	if len(apps) > most {
		rows = append(rows, []string{"…"})
	}
	return strings.TrimRight(columns(rows, "  "), "\n")
}

func (s *session) start(ctx context.Context, in input) error {
	return s.act(ctx, in, "start", func(app string) core.Text { return core.Tf("%s was started.", "%s başlatıldı.", app) })
}

func (s *session) stop(ctx context.Context, in input) error {
	return s.act(ctx, in, "stop", func(app string) core.Text {
		return core.Tf("%s was stopped. Its data is kept.", "%s durduruldu. Verileri saklanıyor.", app)
	})
}

func (s *session) restart(ctx context.Context, in input) error {
	return s.act(ctx, in, "restart", func(app string) core.Text { return core.Tf("%s was restarted.", "%s yeniden başlatıldı.", app) })
}

func (s *session) act(ctx context.Context, in input, action string, done func(app string) core.Text) error {
	app, err := s.findApp(ctx, in.words[0])
	if err != nil {
		return err
	}
	if _, err := s.panel.call(ctx, http.MethodPost, appPath(app)+"/"+action, nil, nil); err != nil {
		return err
	}
	s.good(done(word(app.Name)))
	return nil
}

func appPath(a appView) string { return "/apps/" + url.PathEscape(a.ID) }

func (s *session) open(ctx context.Context, in input) error {
	app, err := s.findApp(ctx, in.words[0])
	if err != nil {
		return err
	}
	if app.URL == "" {
		return problem("no_address", "%s has no web address.", "%s uygulamasının bir web adresi yok.", word(app.Name))
	}
	u, err := webAddress(app.URL)
	if err != nil {
		return err
	}
	s.put(s.out, "", u.String())
	if isLocalName(u.Hostname()) && !s.appsAreHere(ctx, u) {
		s.note(core.T("This address works only on the server itself. Give the app a domain in the panel to reach it from anywhere.", "Bu adres yalnızca sunucunun kendisinde çalışır. Uygulamaya her yerden ulaşmak için panelde bir alan adı verin."))
		return nil
	}
	if s.desktop() && s.browse(u.String()) != nil {
		s.note(core.T("The browser could not be opened. Open the address yourself.", "Tarayıcı açılamadı. Adresi kendiniz açın."))
	}
	return nil
}

// appsAreHere reports whether a .localhost address leads to the panel's apps. A panel on 127.0.0.1 can also be at the
// other end of an SSH tunnel, which brings only the panel here.
func (s *session) appsAreHere(ctx context.Context, app *url.URL) bool {
	panel, err := url.Parse(s.panel.base)
	if err != nil || !isLocalName(panel.Hostname()) && !net.ParseIP(panel.Hostname()).IsLoopback() {
		return false
	}
	port := app.Port()
	if port == "" {
		port = map[string]string{"http": "80", "https": "443"}[app.Scheme]
	}
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	conn, err := s.dial(ctx, "tcp", net.JoinHostPort("127.0.0.1", port))
	if err != nil {
		return false
	}
	_ = conn.Close()
	return true
}

// newest sorts deployments with the highest number first.
func newest(ds []deployment) []deployment {
	slices.SortStableFunc(ds, func(a, b deployment) int { return b.Number - a.Number })
	return ds
}
