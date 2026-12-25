package deploy

import (
	"context"
	"errors"
	"log/slog"
	"path"
	"slices"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/shirou/gopsutil/v4/disk"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/httpx"
	"github.com/boracomet/gocker/internal/movein"
)

const takeReserve = 1 << 30 // bytes that stay free on the disk after everything is copied

var (
	errNoTakeover = core.Conflict("no_takeover", core.T(
		"There is no other panel to convert on this machine.", "Bu makinede dönüştürülecek başka bir panel yok."))
	errTakeBusy = core.Conflict("takeover_busy", core.T(
		"The conversion is already on its way.", "Dönüştürme zaten sürüyor."))
	errTakePhase = core.Conflict("takeover_phase", core.T(
		"That is not possible at this point of the conversion.", "Dönüştürmenin bu aşamasında bu yapılamaz."))
	errTakeSpace = core.Conflict("takeover_space", core.T(
		"The disk has too little room for a copy of the data. Free some space, or leave out apps with a lot of data.",
		"Diskte verilerin kopyası için yeterli yer yok. Biraz yer açın ya da çok verisi olan uygulamaları dışarıda bırakın."))
	errTakeTrust = core.Bad("items", "needs_trust", core.T(
		"One of these apps reaches into the machine itself. Agree to that first, or leave it out.",
		"Bu uygulamalardan biri makinenin kendisine erişiyor. Önce bunu onaylayın ya da onu dışarıda bırakın."))
	errTakeKey = core.Conflict("takeover_key", core.T(
		"Gocker is still taking back an earlier key in the old panel. Try again in two minutes.",
		"Gocker eski paneldeki önceki anahtarını hâlâ geri alıyor. İki dakika sonra yeniden deneyin."))
	errNoImageThere = core.Conflict("no_image_there", core.T(
		"The version that ran in the old panel is not on this machine any more.",
		"Eski panelde çalışan sürüm artık bu makinede yok."))

	textTakeWrong = core.T("Something went wrong here. Look at the log of Gocker.", "Burada bir şeyler ters gitti. Gocker'ın günlüğüne bakın.")
	textNoRepo    = core.T(
		"Its repository could not be connected, so it goes on as the image it is now. For new versions, make it again from its repository.",
		"Deposu bağlanamadı, bu yüzden şimdiki imajıyla devam eder. Yeni sürümler için onu deposundan yeniden oluşturun.")
	textNoFile = core.T(
		"Its repository could not be connected and its compose file could not be read, so it cannot come along.",
		"Deposu bağlanamadı ve compose dosyası okunamadı, bu yüzden gelemez.")
	textTakeInterrupted = core.T(
		"Gocker was restarted before anything was stopped. The old panel goes on as before; you can start again.",
		"Hiçbir şey durdurulmadan önce Gocker yeniden başladı. Eski panel eskisi gibi çalışıyor; yeniden başlayabilirsiniz.")
	textBackPartly = core.T(
		"Not everything of the old panel could be started again. The names are in the log of Gocker; “docker start” with such a name tries it again.",
		"Eski panelin bazı bölümleri yeniden başlatılamadı. Adları Gocker'ın günlüğünde; “docker start” ile o adı yazarak yeniden deneyebilirsiniz.")
)

func (s *Service) takeoverRoutes(api *gin.RouterGroup) {
	may := []gin.HandlerFunc{httpx.Need(core.CapSettings), httpx.Need(core.CapAppsCreate), httpx.Need(core.CapHostRun)}
	with := func(h ...gin.HandlerFunc) []gin.HandlerFunc { return append(slices.Clone(may), h...) }
	api.GET("/takeover", with(s.getTakeover)...)
	api.POST("/takeover/look", with(s.lookTakeover)...)
	api.POST("/takeover/start", with(s.o.Confirm, s.startTakeover)...)
	api.POST("/takeover/go", with(s.goTakeover)...)
	api.POST("/takeover/back", with(s.o.Confirm, s.backTakeover)...)
	api.POST("/takeover/done", with(s.doneTakeover)...)
	api.POST("/takeover/forget", with(s.o.Confirm, s.forgetTakeover)...)
}

type takeChoice struct {
	ID     string `json:"id"`
	Trust  bool   `json:"trust"`
	RepoID string `json:"repoId"`
}

type takeBody struct {
	Panel string       `json:"panel"`
	URL   string       `json:"url"`
	Key   string       `json:"key"` // used for these requests and kept nowhere
	Items []takeChoice `json:"items"`
}

func (s *Service) getTakeover(c *gin.Context) {
	ctx := c.Request.Context()
	st, err := s.takeState(ctx)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	found := []gin.H{}
	if n, err := s.neighborhood(ctx); err == nil {
		all, err := movein.Find(ctx, n)
		if err != nil {
			slog.Warn("could not look for another panel on this machine", "err", err)
		}
		for _, f := range all {
			v := gin.H{"panel": f.Panel, "version": f.Version, "problem": nil}
			if !f.Problem.IsZero() {
				v["problem"] = f.Problem
			}
			found = append(found, v)
		}
	}
	httpx.OK(c, gin.H{"found": found, "state": s.showTakeover(ctx, st)})
}

func (s *Service) showTakeover(ctx context.Context, st *takeState) any {
	s.lookAround(ctx)
	s.taken.mu.Lock()
	defer s.taken.mu.Unlock()
	if st == nil || s.taken.state == nil {
		return nil
	}
	return s.taken.state.view()
}

// reading is everything the old panel and the engine told.
type reading struct {
	found movein.Found
	notes []core.Text
	all   []movein.Holding
	n     neighborhood
	old   []core.Neighbor
	svc   []core.NeighborService
}

// readOld asks the old panel for its apps with a key that exists only for this moment.
func (s *Service) readOld(ctx context.Context, b takeBody) (reading, error) {
	var r reading
	n, err := s.neighborhood(ctx)
	if err != nil {
		return r, err
	}
	all, err := movein.Find(ctx, n)
	if err != nil {
		return r, err
	}
	at := slices.IndexFunc(all, func(f movein.Found) bool { return f.Panel == b.Panel })
	if at < 0 {
		return r, errNoTakeover
	}
	r.n, r.found = n, all[at]
	if !r.found.Problem.IsZero() {
		return r, core.Conflict("takeover_problem", r.found.Problem)
	}
	address, key := r.found.Address, strings.TrimSpace(b.Key)
	if b.URL != "" {
		address = b.URL
	}
	s.taken.keyMu.Lock()
	defer s.taken.keyMu.Unlock()
	clean, err := s.takeBackKey(ctx, n, b.Panel)
	if err != nil {
		slog.Warn("an earlier key in the old panel could not be taken back yet", "err", err)
	}
	if key == "" {
		switch {
		case err != nil:
			return r, movein.NeedsKey(b.Panel, err)
		case !clean:
			return r, errTakeKey
		}
		defer s.dropKey(ctx, n, b.Panel)
		if key, err = movein.MakeKey(ctx, n, r.found, func(t movein.Trace) error { return s.noteKey(ctx, b.Panel, t) }); err != nil {
			return r, err
		}
	}
	res, err := movein.Read(ctx, b.Panel, address, key, nil)
	if err != nil {
		return r, err
	}
	if r.old, err = n.Neighbors(ctx); err != nil {
		return r, err
	}
	if r.svc, err = n.NeighborServices(ctx); err != nil {
		return r, err
	}
	r.notes, r.all = res.Notes, movein.OnServer(res.Items, r.old, r.svc)
	return r, movein.Settle(ctx, n, r.all)
}

func (s *Service) lookTakeover(c *gin.Context) {
	var b takeBody
	if !httpx.Bind(c, &b) {
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), moveTime)
	defer cancel()
	if err := s.takeTurn(ctx); err != nil {
		httpx.Fail(c, err)
		return
	}
	defer s.endTurn()
	r, err := s.readOld(ctx, b)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	items, needed := []gin.H{}, int64(0)
	for _, h := range r.all {
		size := s.sizeOf(ctx, r.n, h)
		needed += size
		domains := []string{}
		for _, d := range h.Domains {
			domains = append(domains, d.Host)
		}
		v := gin.H{
			"id": h.ID, "kind": h.Kind, "name": h.Name, "project": h.Project, "environment": h.Environment, "from": cmpFrom(h.Item),
			"variables": len(h.Env), "volumes": len(h.Copies), "size": size, "domains": domains,
			"notes": notNil(h.Notes), "reaches": notNil(h.Reaches), "blocked": nil, "idle": h.Idle(),
		}
		if !h.Blocked.IsZero() {
			v["blocked"] = h.Blocked
		}
		items = append(items, v)
	}
	if behind := r.found.Behind(r.old, r.all); len(behind) > 0 {
		r.notes = append([]core.Text{core.Tf(
			"Visitors reach these containers through the web server of the old panel, but it does not know them as apps: %s. They stay where they are, and their addresses stop working when Gocker takes over.",
			"Ziyaretçiler şu konteynerlere eski panelin web sunucusu üzerinden ulaşıyor, ama panel onları uygulama olarak tanımıyor: %s. Oldukları yerde kalırlar ve Gocker devraldığında adresleri çalışmaz.",
			strings.Join(behind, ", "))}, r.notes...)
	}
	if s.o.WebClosed != nil {
		if closed := s.o.WebClosed(ctx); !closed.IsZero() {
			r.notes = append([]core.Text{closed}, r.notes...)
		}
	}
	free := s.roomFor(r.all)
	out := gin.H{"items": items, "notes": notNil(r.notes), "space": gin.H{"needed": needed, "free": free}, "problem": nil}
	if free > 0 && needed+takeReserve > free {
		out["problem"] = errTakeSpace.Message
	}
	httpx.OK(c, out)
}

func cmpFrom(i movein.Item) string {
	if i.Source == core.SourceGit {
		return shownAddress(i.Repo)
	}
	if i.Image != "" {
		return i.Image
	}
	return i.Template
}

func (s *Service) sizeOf(ctx context.Context, n neighborhood, h movein.Holding) (sum int64) {
	for _, c := range h.Copies {
		size, err := n.SizeOfNeighbor(ctx, c.From)
		if err != nil {
			slog.Warn("the size of some data is not known", "app", h.Name, "path", c.From.Path, "err", err)
		}
		sum += size
	}
	return sum
}

// roomFor is what is free where the engine keeps its volumes, 0 when we cannot tell.
func (s *Service) roomFor(all []movein.Holding) int64 {
	look := []string{"/var/lib/docker/volumes", s.o.DataDir}
	for _, h := range all {
		for _, c := range h.Copies {
			if c.From.Kind == core.MountVolume && c.From.Source != "" {
				look = append([]string{path.Dir(path.Dir(c.From.Source))}, look...)
			}
		}
	}
	for _, dir := range look {
		if u, err := disk.Usage(dir); err == nil && u.Total > 0 {
			return int64(u.Free)
		}
	}
	return 0
}

// takeTurn lets one person at a time look or start.
func (s *Service) takeTurn(ctx context.Context) error {
	st, err := s.takeState(ctx)
	if err != nil {
		return err
	}
	s.taken.mu.Lock()
	defer s.taken.mu.Unlock()
	if s.taken.busy || st.active() {
		return errTakeBusy
	}
	s.taken.busy = true
	return nil
}

func (s *Service) endTurn() {
	s.taken.mu.Lock()
	defer s.taken.mu.Unlock()
	s.taken.busy = false
}

func (s *Service) startTakeover(c *gin.Context) {
	var b takeBody
	if !httpx.Bind(c, &b) {
		return
	}
	if len(b.Items) == 0 {
		httpx.Fail(c, core.Bad("items", "nothing_chosen", core.T("Choose at least one app.", "En az bir uygulama seçin.")))
		return
	}
	// Somebody who closes the page must not stop it half way.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(c.Request.Context()), moveTime)
	defer cancel()
	p := httpx.User(c)
	if err := s.takeTurn(ctx); err != nil {
		httpx.Fail(c, err)
		return
	}
	defer s.endTurn()
	if st, _ := s.takeState(ctx); st != nil && st.Phase != takeDone && (st.Phase != takeFailed || slices.ContainsFunc(st.Items, func(i *takeItem) bool { return i.AppID != "" })) {
		httpx.Fail(c, errTakePhase) // the apps of the first time have to go before
		return
	}
	r, err := s.readOld(ctx, b)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	choice := map[string]takeChoice{}
	for _, i := range b.Items {
		choice[i.ID] = i
	}
	st := &takeState{Panel: b.Panel, Phase: takePreparing, StartedAt: core.Now(), By: p.UserID, Items: []*takeItem{}}
	st.Panels = append(partsOf(r.old, r.found.Own), servicesOf(r.svc, r.found.OwnServices)...)
	st.Fronts = append(partsOf(r.old, r.found.Proxy), servicesOf(r.svc, r.found.ProxyServices)...)
	needed := int64(0)
	for _, h := range r.all {
		i := &takeItem{ID: h.ID, Kind: h.Kind, Name: h.Name, Project: h.Project, Status: itemWaiting, Notes: []core.Text{}, Domains: []takeDomain{},
			Main: h.Main, Adopt: h.Adopt, Built: h.Built, Copies: h.Copies, Old: []oldPart{}, Held: h.Held(b.Panel)}
		ch, chosen := choice[h.ID]
		switch {
		case !chosen || !h.Blocked.IsZero():
			i.Status = itemLeft
			delete(choice, h.ID)
		case len(h.Reaches) > 0 && !ch.Trust:
			httpx.Fail(c, errTakeTrust)
			return
		default:
			for _, o := range h.Old {
				if o.Service == "" {
					i.Old = append(i.Old, partOf(o))
				}
			}
			for _, o := range h.Services {
				i.Old = append(i.Old, serviceOf(o))
			}
			needed += s.sizeOf(ctx, r.n, h)
		}
		st.Items = append(st.Items, i)
	}
	if len(choice) == 0 {
		httpx.Fail(c, core.Bad("items", "nothing_chosen", core.T("Choose at least one app.", "En az bir uygulama seçin.")))
		return
	}
	if free := s.roomFor(r.all); free > 0 && needed+takeReserve > free {
		httpx.Fail(c, errTakeSpace)
		return
	}
	var acme []byte
	if at := r.found.Certs; at.Container != "" {
		if acme, err = r.n.ReadNeighborFile(ctx, at.Container, at.Path); err != nil {
			slog.Warn("the certificates of the old panel could not be read; new ones are asked for", "err", err)
		}
	}
	s.taken.mu.Lock()
	s.taken.state, s.taken.loaded, s.taken.lets, s.taken.back, s.taken.cancel = st, true, map[string]bool{}, false, nil
	s.taken.mu.Unlock()
	if err := s.note(func(*takeState) {}); err != nil {
		httpx.Fail(c, err)
		return
	}
	s.o.Audit.Record(ctx, p, "takeover.start", "panel", b.Panel, map[string]any{"apps": len(choice)})
	if !s.spawn(func() { s.prepareTakeover(p, r.found, r.all, choice, acme) }) {
		httpx.Fail(c, errClosing)
		return
	}
	httpx.OK(c, s.showTakeover(ctx, st))
}

func partOf(o core.Neighbor) oldPart {
	return oldPart{ID: o.ID, Name: o.Name, Running: o.Running, Restart: o.Restart}
}

func serviceOf(o core.NeighborService) oldPart {
	return oldPart{ID: o.ID, Name: o.Name, Service: true, Running: o.Replicas > 0, Replicas: o.Replicas}
}

func partsOf(all []core.Neighbor, names []string) (out []oldPart) {
	for _, name := range names {
		for _, o := range all {
			if o.Name == name && o.Service == "" {
				out = append(out, partOf(o))
			}
		}
	}
	return out
}

func servicesOf(all []core.NeighborService, names []string) (out []oldPart) {
	for _, name := range names {
		for _, o := range all {
			if o.Name == name {
				out = append(out, serviceOf(o))
			}
		}
	}
	return out
}

// next moves the conversion on when it is in one of the phases, and runs fn in the background.
func (s *Service) next(c *gin.Context, action, to string, from []string, fn func()) {
	ctx := c.Request.Context()
	st, err := s.takeState(ctx)
	if err == nil && st == nil {
		err = errNoTakeover
	}
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	right := false
	s.lookAround(ctx)
	if err := s.note(func(st *takeState) {
		if right = slices.Contains(from, st.Phase); right {
			st.Phase, s.taken.back, s.taken.cancel = to, false, nil
		}
	}); err != nil {
		httpx.Fail(c, err)
		return
	}
	if !right {
		httpx.Fail(c, errTakePhase)
		return
	}
	s.o.Audit.Record(ctx, httpx.User(c), action, "panel", st.Panel, nil)
	if fn != nil && !s.spawn(fn) {
		httpx.Fail(c, errClosing)
		return
	}
	httpx.OK(c, s.showTakeover(ctx, st))
}

func (s *Service) goTakeover(c *gin.Context) {
	s.next(c, "takeover.go", takeSwitching, []string{takeAsking}, s.switchOver)
}

func (s *Service) backTakeover(c *gin.Context) {
	t := &s.taken
	t.mu.Lock()
	running := t.state != nil && (t.state.Phase == takePreparing || t.state.Phase == takeSwitching)
	if running {
		t.back = true // whoever is at work brings everything back
		if t.cancel != nil {
			t.cancel()
		}
	}
	t.mu.Unlock()
	if running {
		s.o.Audit.Record(c.Request.Context(), httpx.User(c), "takeover.back", "panel", "", nil)
		httpx.OK(c, s.showTakeover(c.Request.Context(), t.state))
		return
	}
	s.next(c, "takeover.back", takeReturning, []string{takeAsking, takeLive, takeDone}, func() { s.giveBack(nil) })
}

func (s *Service) doneTakeover(c *gin.Context) {
	s.next(c, "takeover.done", takeDone, []string{takeLive}, nil)
}

// forgetTakeover deletes what was made here after the old panel is back, so that one can start again.
func (s *Service) forgetTakeover(c *gin.Context) {
	ctx := context.WithoutCancel(c.Request.Context())
	st, err := s.takeState(ctx)
	if err == nil && (st == nil || !slices.Contains([]string{takeReturned, takeFailed}, st.Phase)) {
		err = errTakePhase
	}
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	for _, i := range st.Items {
		if i.AppID == "" {
			continue
		}
		app, err := s.st.App(ctx, i.AppID)
		if errors.Is(err, core.ErrNotFound) {
			continue
		}
		if err == nil {
			err = s.Delete(ctx, app, true)
		}
		if err != nil {
			httpx.Fail(c, err)
			return
		}
	}
	s.taken.mu.Lock()
	s.taken.state = nil
	s.taken.mu.Unlock()
	if err := s.st.SetSetting(ctx, settingTakeover, takeState{}); err != nil {
		httpx.Fail(c, err)
		return
	}
	s.o.Proxy.Yield(false) // it asks for the ports from time to time, as any other installation does
	s.o.Audit.Record(ctx, httpx.User(c), "takeover.forget", "panel", st.Panel, nil)
	httpx.OK(c, nil)
}

// view is the state without what only we need.
func (st *takeState) view() gin.H {
	items := []gin.H{}
	for _, i := range st.Items {
		domains := []gin.H{}
		for _, d := range i.Domains {
			domains = append(domains, gin.H{"host": d.Host, "https": d.HTTPS, "ok": d.OK})
		}
		items = append(items, gin.H{"id": i.ID, "kind": i.Kind, "name": i.Name, "project": i.Project, "appId": i.AppID, "status": i.Status,
			"error": i.Error, "domains": domains, "notes": slices.Clone(notNil(i.Notes))})
	}
	return gin.H{"panel": st.Panel, "phase": st.Phase, "startedAt": st.StartedAt, "finishedAt": st.FinishedAt, "downFrom": st.DownFrom, "downTo": st.DownTo,
		"error": st.Error, "partly": st.Partly, "items": items, "commands": st.commands(), "keep": st.keep()}
}

// keep lists what lies in the folder of the old panel and is still needed.
func (st *takeState) keep() []string {
	out := []string{}
	if st.around != nil {
		out = append(out, st.around.Paths...)
	}
	for _, i := range st.moving() {
		out = append(out, i.Held.Paths...)
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// lookAround finds out what containers and apps use on this machine right now, before somebody is told what can be deleted.
// Apps that were here before the conversion count, and so does what a person changed after it.
func (s *Service) lookAround(ctx context.Context) {
	t := &s.taken
	t.mu.Lock()
	if t.state == nil || (t.state.Phase != takeLive && t.state.Phase != takeDone) {
		t.mu.Unlock()
		return
	}
	panel, names, services, moved := t.state.Panel, map[string]bool{}, map[string]bool{}, map[string]bool{}
	var volumes []string
	add := func(parts []oldPart) {
		for _, o := range parts {
			if o.Service {
				services[o.Name] = true
			} else {
				names[o.Name] = true
			}
		}
	}
	add(t.state.Panels)
	add(t.state.Fronts)
	for _, i := range t.state.Items {
		add(i.Old)
		moved[i.AppID] = true
		for _, c := range i.Copies {
			if c.From.Kind == core.MountVolume {
				volumes = append(volumes, c.From.Name)
			}
		}
	}
	t.mu.Unlock()

	held, err := s.usedAround(ctx, panel, volumes, moved, func(n core.Neighbor) bool {
		return n.AppID == "" && (n.Service != "" && services[n.Service] || n.Service == "" && names[n.Name])
	})
	if err != nil {
		slog.Warn("what is used on this machine could not be read, so nothing is offered for deletion", "err", err)
		held = movein.Held{Paths: []string{movein.Folder(panel)}, Volumes: volumes}
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.state != nil {
		t.state.around = &held
	}
}

// usedAround leaves out the containers that are old. volumes are the storage that somebody may be told to delete, and
// moved are the apps of the conversion.
func (s *Service) usedAround(ctx context.Context, panel string, volumes []string, moved map[string]bool, old func(core.Neighbor) bool) (movein.Held, error) {
	n, err := s.neighborhood(ctx)
	if err != nil {
		return movein.Held{}, err
	}
	all, err := n.MountsOfAll(ctx)
	if err != nil {
		return movein.Held{}, err
	}
	held := movein.Mounted(panel, slices.DeleteFunc(slices.Clone(all), old)...)
	apps, err := s.st.Apps(ctx)
	if err != nil {
		return held, err
	}
	for _, a := range apps {
		if !a.OnMachine() || (a.ServerID != "" && !slices.Contains(a.Others(), "")) {
			continue
		}
		text, err := s.st.ComposeText(ctx, a.ID)
		if err != nil && !errors.Is(err, core.ErrNotFound) {
			return held, err
		}
		env, err := s.st.Env(ctx, a.ID)
		if err != nil {
			return held, err
		}
		texts := []string{text, a.Compose.Folder, a.RunCmd, a.BeforeCmd, a.BuildCmd}
		for _, v := range env {
			texts = append(texts, v.Value)
		}
		held.Paths = append(held.Paths, movein.Uses(panel, texts...)...)
		if moved[a.ID] {
			continue // what it goes on with is known since its conversion
		}
		for _, name := range volumes {
			if slices.ContainsFunc(texts, func(t string) bool { return strings.Contains(t, name) }) {
				held.Volumes = append(held.Volumes, name)
			}
		}
		// Nobody can tell what one from a repository asks for while it has no container.
		if a.Driver == core.DriverCompose && text == "" && !slices.ContainsFunc(all, func(n core.Neighbor) bool { return n.AppID == a.ID }) {
			held.Paths, held.Volumes = append(held.Paths, movein.Folder(panel)), append(held.Volumes, volumes...)
		}
	}
	return held, nil
}

// commands remove the old panel. Only people run them, when they are sure.
func (st *takeState) commands() []gin.H {
	out := []gin.H{}
	if st.Phase != takeLive && st.Phase != takeDone {
		return out
	}
	var services, containers, volumes []string
	used := map[string]bool{} // storage that an app here goes on with, or one that stayed in the old panel
	if st.around != nil {
		for _, name := range st.around.Volumes {
			used[name] = true
		}
	}
	for _, i := range st.Items {
		for _, name := range i.Held.Volumes {
			used[name] = true
		}
		for _, c := range i.Copies {
			used[c.From.Name] = used[c.From.Name] || i.Status != itemLive
		}
	}
	add := func(parts []oldPart) {
		for _, o := range parts {
			if o.Service {
				services = append(services, o.Name)
			} else {
				containers = append(containers, o.Name)
			}
		}
	}
	add(st.Panels)
	add(st.Fronts)
	for _, i := range st.moving() {
		if i.Status != itemLive {
			continue
		}
		add(i.Old)
		for _, c := range i.Copies {
			if c.From.Kind == core.MountVolume && !used[c.From.Name] {
				volumes = append(volumes, c.From.Name)
			}
		}
	}
	say := func(title core.Text, command string, names []string) {
		if len(names) > 0 {
			slices.Sort(names)
			out = append(out, gin.H{"title": title, "command": command + " " + strings.Join(slices.Compact(names), " ")})
		}
	}
	say(core.T("Remove the services of the old panel", "Eski panelin servislerini kaldırın"), "sudo docker service rm", services)
	say(core.T("Remove its containers", "Konteynerlerini kaldırın"), "sudo docker rm -f", containers)
	if st.around == nil {
		return out
	}
	say(core.T("Delete the old copy of the data. After this there is no way back.", "Verilerin eski kopyasını silin. Bundan sonra geri dönüş yoktur."), "sudo docker volume rm", volumes)
	if len(st.keep()) > 0 || slices.ContainsFunc(st.Items, func(i *takeItem) bool { return i.Status != itemLive }) {
		return out // what stayed in the old panel can have its data in that folder
	}
	say(core.T("Delete its settings and backups", "Ayarlarını ve yedeklerini silin"), "sudo rm -rf", []string{movein.Folder(st.Panel)})
	return out
}
