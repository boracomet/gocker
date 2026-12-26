package deploy

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"net"
	"slices"
	"strings"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/prom"
	"github.com/boracomet/gocker/internal/share"
)

// States of an app as the panel shows them.
const (
	stateRunning   = "running"
	stateStopped   = "stopped"
	stateSleeping  = "sleeping" // until the next visitor
	stateDeploying = "deploying"
	stateCrashed   = "crashed"
	stateFailed    = "failed" // never went live
	stateNew       = "new"
	stateDeleted   = "deleted" // only as a message, so that open lists drop the app
)

// AppView is an app with everything its card needs.
type AppView struct {
	core.App
	Level    core.Level       `json:"level"`
	In       string           `json:"in"` // the names of its project and environment, "" when it is in none
	URL      string           `json:"url"`
	LocalURL string           `json:"localUrl"`
	State    string           `json:"state"`
	Health   core.Text        `json:"health"`
	RepoName string           `json:"repoName"`
	Code     *sentCode        `json:"code"` // of an app whose code somebody sent
	Domains  []core.Domain    `json:"domains"`
	Share    *share.State     `json:"share"`   // the temporary address, if somebody asked for one
	Guarded  bool             `json:"guarded"` // not everybody may open it
	Paused   bool             `json:"paused"`  // visitors see the maintenance page instead
	Current  *core.Deployment `json:"current"`
	Latest   *core.Deployment `json:"latest"`
	Trial    *TrialView       `json:"trial"`   // the version that runs beside the live one, usually nil
	Waiting  *WaitingView     `json:"waiting"` // a version that is ready but may not go live yet, usually nil
	News     *newsView        `json:"news"`    // about the image of an app that comes from a registry

	CopiesUp   int         `json:"copiesUp"`   // how many of its copies work right now
	Load       *loadView   `json:"load"`       // when their number follows the load, usually nil
	Machines   []onMachine `json:"machines"`   // when it runs on several, its own first
	ServerName string      `json:"serverName"` // "" = this machine
	SleepNote  core.Text   `json:"sleepNote"`  // why an app that shall sleep cannot, empty when it can
	Unchecked  bool        `json:"unchecked"`  // the machine it runs on does not answer, so the state is only what we know last
}

// views builds the cards of apps the person was already allowed to see.
func (s *Service) views(ctx context.Context, p *core.Principal, apps []core.App) ([]AppView, error) {
	only := "" // the domains of every app, unless there is just one
	if len(apps) == 1 {
		only = apps[0].ID
	}
	domains, err := s.st.Domains(ctx, only)
	if err != nil {
		return nil, err
	}
	byApp := map[string][]core.Domain{}
	for _, d := range domains {
		byApp[d.AppID] = append(byApp[d.AppID], domainFor(p, d))
	}
	paths, err := s.st.Paths(ctx, only)
	if err != nil {
		return nil, err
	}
	urls := map[string]string{} // of paths, by ID
	for _, a := range apps {
		for _, d := range paths {
			if d.AppID != a.ID {
				continue
			}
			root, err := s.st.App(ctx, d.Of)
			if errors.Is(err, core.ErrNotFound) {
				continue // deleted just now, and the path with it
			} else if err != nil {
				return nil, err
			}
			d = s.pathFor(p, root, a, d)
			urls[d.ID] = s.domainURL(root, d) + d.Path
			byApp[a.ID] = append(byApp[a.ID], d)
		}
	}
	trials, err := s.st.Trials(ctx, only)
	if err != nil {
		return nil, err
	}
	repos, err := s.pairs(ctx, `SELECT id, full_name FROM repos`)
	if err != nil {
		return nil, err
	}
	sent, err := s.sentCode(ctx)
	if err != nil {
		return nil, err
	}
	guards, err := s.st.Guards(ctx, only)
	if err != nil {
		return nil, err
	}
	notices, err := s.st.Notices(ctx, only)
	if err != nil {
		return nil, err
	}
	releases, err := s.st.Releases(ctx, only)
	if err != nil {
		return nil, err
	}
	images, err := s.st.ImageNews(ctx, only)
	if err != nil {
		return nil, err
	}
	ready, err := s.st.Waiting(ctx, only)
	if err != nil {
		return nil, err
	}
	waiting := map[string]core.Deployment{} // the newest one of each app
	for _, d := range ready {
		waiting[d.AppID] = d
	}
	in, err := s.placeNames(ctx)
	if err != nil {
		return nil, err
	}
	targets := s.snapshotTargets()
	out := make([]AppView, 0, len(apps))
	for _, a := range apps {
		v := AppView{App: a, Level: p.LevelOn(a), In: in[a.EnvironmentID], RepoName: repos[a.RepoID], Code: sent[a.ID], Domains: byApp[a.ID], Share: s.shared(a.ID), ServerName: s.serverName(a.ServerID), Unchecked: s.isDown(a.Place()), News: s.newsView(a, images[a.ID])}
		g := guards[a.ID]
		v.Guarded, v.Paused = g.Asks() || len(g.From) > 0, notices[a.ID].On
		if v.Domains == nil {
			v.Domains = []core.Domain{}
		}
		if v.Latest, err = s.latest(ctx, a.ID); err != nil {
			return nil, err
		}
		switch {
		case a.CurrentID == "":
		case v.Latest != nil && v.Latest.ID == a.CurrentID:
			v.Current = v.Latest
		default:
			d, err := s.st.Deployment(ctx, a.CurrentID)
			if err != nil {
				return nil, err
			}
			v.Current = &d
		}
		if t, ok := trials[a.ID]; ok {
			if v.Trial, err = s.trialView(ctx, t, v.Level); err != nil {
				return nil, err
			}
		}
		if d, ok := waiting[a.ID]; ok {
			v.Waiting = s.waitingView(p, a, d, releases[a.ID])
		}
		v.State, v.Health = s.condition(a, v.Latest)
		if v.SleepNote, err = s.sleepNote(ctx, a); err != nil {
			return nil, err
		}
		v.CopiesUp, v.Machines = targets[a.ID].working(a), s.machinesOf(a, targets[a.ID])
		v.Load = s.loadOf(a)
		if v.Unchecked && slices.ContainsFunc(v.Machines, func(m onMachine) bool { return m.Up > 0 }) {
			v.Unchecked = false
			v.Health = core.T("Its own machine does not answer. Visitors get the copies on the others.", "Kendi makinesi yanıt vermiyor. Ziyaretçilere öteki makinelerdeki kopyalar bakıyor.")
			if a.Port == 0 {
				v.Health = core.T("Its own machine does not answer. The copies on the others go on working.", "Kendi makinesi yanıt vermiyor. Öteki makinelerdeki kopyalar çalışmayı sürdürüyor.")
			}
		}
		if a.Web && a.Port > 0 {
			v.LocalURL = s.o.Router.LocalURL(a.Slug)
			v.URL = v.LocalURL
		}
		best := 0
		for _, d := range v.Domains {
			if n := standing(d, v.LocalURL != ""); n > best {
				best, v.URL = n, cmp.Or(urls[d.ID], s.domainURL(a, d))
			}
		}
		out = append(out, v)
	}
	return out, nil
}

// sentCode is what the panel tells about code somebody sent.
type sentCode struct {
	Name      string `json:"name"`
	Size      int64  `json:"size"`
	Files     int    `json:"files"`
	CreatedAt int64  `json:"createdAt"`
}

func (s *Service) sentCode(ctx context.Context) (map[string]*sentCode, error) {
	rows, err := s.st.DB.QueryContext(ctx, `SELECT app_id, name, size, files, created_at FROM uploads WHERE app_id IS NOT NULL`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]*sentCode{}
	for rows.Next() {
		var id string
		var c sentCode
		if err := rows.Scan(&id, &c.Name, &c.Size, &c.Files, &c.CreatedAt); err != nil {
			return nil, err
		}
		out[id] = &c
	}
	return out, rows.Err()
}

// standing orders the names of an app; the highest one is shown as its address and 0 never is. A domain of its own goes
// before a name made from an IP address. The name of another part only counts when the app has no address at all.
func standing(d core.Domain, web bool) int {
	_, fromIP := ipInName(d.Host)
	switch {
	case d.Status != domainActive, d.Service != "" && web, core.IsStar(d.Host): // nobody can open a star
		return 0
	case d.Service != "":
		return 1
	case fromIP, d.Path != "":
		return 2
	}
	return 3
}

func (s *Service) view(ctx context.Context, p *core.Principal, app core.App) (AppView, error) {
	v, err := s.views(ctx, p, []core.App{app})
	if err != nil {
		return AppView{}, err
	}
	return v[0], nil
}

// newest returns the last deployments of an app, the newest first. Their numbers tell the order: the clock of a
// machine can be set back.
func (s *Service) newest(ctx context.Context, appID string, limit int) ([]core.Deployment, error) {
	ids, err := s.ids(ctx, `SELECT id FROM deployments WHERE app_id=? ORDER BY number DESC LIMIT ?`, appID, limit)
	if err != nil {
		return nil, err
	}
	return s.load(ctx, ids)
}

func (s *Service) load(ctx context.Context, ids []string) ([]core.Deployment, error) {
	ds := make([]core.Deployment, 0, len(ids))
	for _, id := range ids {
		d, err := s.st.Deployment(ctx, id)
		if errors.Is(err, core.ErrNotFound) {
			continue // deleted in this very moment
		}
		if err != nil {
			return nil, err
		}
		ds = append(ds, d)
	}
	return ds, nil
}

func (s *Service) latest(ctx context.Context, appID string) (*core.Deployment, error) {
	ds, err := s.newest(ctx, appID, 1)
	if err != nil || len(ds) == 0 {
		return nil, err
	}
	return &ds[0], nil
}

// condition puts the state of an app into one word and one sentence. It never claims more than was checked.
// isDown tells whether a machine did not answer when we last asked what runs there.
func (s *Service) isDown(place string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return !s.down[place].IsZero()
}

func (s *Service) condition(app core.App, latest *core.Deployment) (string, core.Text) {
	s.mu.Lock()
	var l lane
	if at := s.lanes[app.ID]; at != nil {
		l.running, l.waiting, l.seen, l.w, l.deleted, l.waking = at.running, at.waiting, at.seen, at.w, at.deleted, at.waking
	}
	down := s.down[app.Place()]
	s.mu.Unlock()

	switch {
	case !l.deleted && (l.running != nil || l.waiting != nil):
		if app.CurrentID == "" {
			return stateDeploying, core.T("The first version is on its way.", "İlk sürüm hazırlanıyor.")
		}
		return stateDeploying, core.T("A new version is on its way.", "Yeni bir sürüm hazırlanıyor.")
	case app.CurrentID == "" && latest != nil && latest.Status == core.DeployFailed:
		return stateFailed, latest.Error
	case app.CurrentID == "":
		return stateNew, core.T("Not published yet.", "Henüz yayına alınmadı.")
	case app.Desired == core.StateStopped:
		return stateStopped, core.T("Stopped. Its data is kept.", "Durduruldu. Verileri saklanıyor.")
	case l.waking != nil && !l.waking.failed():
		return stateRunning, core.T("It slept and is waking up now.", "Uyuyordu, şimdi uyanıyor.")
	case app.Asleep():
		return stateSleeping, core.T("It sleeps, because nobody visited it for a while. The next visitor wakes it.", "Bir süredir ziyaretçisi olmadığı için uyuyor. Gelecek ilk ziyaretçi onu uyandırır.")
	case l.w.crashed:
		return stateCrashed, crashText(l.w.exitCode)
	case !down.IsZero():
		return stateRunning, join(core.T("We cannot check this app right now.", "Bu uygulama şu anda kontrol edilemiyor."), down)
	case !l.seen:
		return stateRunning, core.T("Not checked yet.", "Henüz kontrol edilmedi.")
	case !l.w.up:
		return stateRunning, core.T("It stopped a moment ago and is being started again.", "Az önce kapandı, yeniden başlatılıyor.")
	}
	return stateRunning, core.T("Running.", "Çalışıyor.")
}

// Export adds the state of the apps to the page for monitoring programs.
func (s *Service) Export(ctx context.Context, p *core.Principal, out *prom.Page) error {
	apps, err := s.st.Apps(ctx)
	if err != nil {
		return err
	}
	targets := s.snapshotTargets()
	for _, a := range apps {
		if p.LevelOn(a) < core.LevelView {
			continue
		}
		latest, err := s.latest(ctx, a.ID)
		if err != nil {
			return err
		}
		now, _ := s.condition(a, latest)
		for _, state := range []string{stateRunning, stateStopped, stateSleeping, stateDeploying, stateCrashed, stateFailed, stateNew} {
			is := 0.0
			if state == now {
				is = 1
			}
			out.Gauge("gocker_app_state", "The state of an app is the one with 1.", is, "app", a.Slug, "state", state)
		}
		out.Gauge("gocker_app_copies", "How many copies of an app work right now.", float64(targets[a.ID].working(a)), "app", a.Slug)
		if latest != nil && latest.FinishedAt > 0 {
			out.Gauge("gocker_app_last_deployment_timestamp_seconds", "When the newest version was finished, whether it went live or not.", float64(latest.FinishedAt)/1000, "app", a.Slug)
			failed := 0.0
			if latest.Status == core.DeployFailed {
				failed = 1
			}
			out.Gauge("gocker_app_last_deployment_failed", "1 when the newest version did not go live.", failed, "app", a.Slug)
		}
	}
	return nil
}

// Tally counts the apps of a machine, "" is this one: all of them, those that run, and those that need somebody.
func (s *Service) Tally(ctx context.Context, server string) (all, running, broken int, err error) {
	apps, err := s.st.Apps(ctx)
	if err != nil {
		return 0, 0, 0, err
	}
	for _, a := range apps {
		if a.ServerID != server && !slices.Contains(a.Others(), server) {
			continue
		}
		var latest *core.Deployment
		if a.CurrentID == "" { // only then it matters
			if latest, err = s.latest(ctx, a.ID); err != nil {
				return 0, 0, 0, err
			}
		}
		all++
		switch state, _ := s.condition(a, latest); state {
		case stateRunning, stateSleeping: // one that sleeps is there for whoever visits it
			running++
		case stateCrashed, stateFailed:
			broken++
		}
	}
	return all, running, broken, nil
}

// domainFor turns the stored problem into a sentence in the person's language.
func domainFor(p *core.Principal, d core.Domain) core.Domain {
	var t core.Text
	if d.LastError != "" && json.Unmarshal([]byte(d.LastError), &t) == nil {
		d.LastError = t.In(localeFor(p))
	}
	return d
}

func localeFor(p *core.Principal) string {
	if p == nil {
		return ""
	}
	return p.Locale
}

// domainURL is the address visitors use. The port shows only when the proxy does not use the usual one.
func (s *Service) domainURL(app core.App, d core.Domain) string {
	if d.Via == core.ViaTunnel {
		return "https://" + d.Host
	}
	if s.straight(app, d) {
		if d.HTTPS {
			return "https://" + d.Host
		}
		return "http://" + d.Host
	}
	st := s.proxyStatus()
	if d.HTTPS && st.secure() {
		return "https://" + d.Host + portSuffix(st.HTTPS, "443")
	}
	return "http://" + d.Host + portSuffix(st.HTTP, "80")
}

func portSuffix(listen, usual string) string {
	if _, port, err := net.SplitHostPort(listen); err == nil && port != usual {
		return ":" + port
	}
	return ""
}

// pairs runs a query that returns an ID and a name.
func (s *Service) pairs(ctx context.Context, query string, args ...any) (map[string]string, error) {
	rows, err := s.st.DB.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var id, name string
		if err := rows.Scan(&id, &name); err != nil {
			return nil, err
		}
		out[id] = name
	}
	return out, rows.Err()
}

// namesOf returns the names of people. Somebody who was removed has none.
func (s *Service) namesOf(ctx context.Context, ds []core.Deployment) (map[string]string, error) {
	seen := map[string]bool{}
	args := []any{}
	for _, d := range ds {
		if d.CreatedBy != "" && !seen[d.CreatedBy] {
			seen[d.CreatedBy] = true
			args = append(args, d.CreatedBy)
		}
	}
	if len(args) == 0 {
		return nil, nil
	}
	return s.pairs(ctx, `SELECT id, name FROM users WHERE id IN (?`+strings.Repeat(",?", len(args)-1)+`)`, args...)
}
