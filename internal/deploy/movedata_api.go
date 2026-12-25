package deploy

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"path"
	"slices"
	"sync"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/httpx"
	"github.com/boracomet/gocker/internal/movein"
)

const nearTime = 20 * time.Second // for one machine to tell what runs there

// Whoever looks into the containers of a machine can read everything on it, so this takes more than moving in does.
func (s *Service) movedRoutes(api *gin.RouterGroup) {
	may := []gin.HandlerFunc{httpx.Need(core.CapSettings), httpx.Need(core.CapAppsCreate), httpx.Need(core.CapHostRun)}
	with := func(h gin.HandlerFunc) []gin.HandlerFunc { return append(slices.Clone(may), h) }
	api.GET("/movein/data", with(s.getMoved)...)
	api.POST("/movein/data/look", with(s.lookMoved)...)
	api.POST("/movein/data/copy", with(s.copyMoved)...)
	api.POST("/movein/data/stop", with(s.stopMoved)...)
	api.POST("/movein/data/forget", with(s.forgetMoved)...)
}

type nearView struct {
	ID     string    `json:"id"` // "" for the panel's machine
	Name   core.Text `json:"name"`
	Copies bool      `json:"copies"` // there is something Gocker can copy
}

// nearItem is what runs of an item on a machine we reach.
type nearItem struct {
	movein.Holding
	server string
	far    farMachine
}

// nearby looks for the items on every machine in the list. One that does not answer is left out.
func (s *Service) nearby(ctx context.Context, p *core.Principal, items []movein.Item) map[string]nearItem {
	out := map[string]nearItem{}
	if !p.Can(core.CapHostRun) || len(items) == 0 {
		return out
	}
	var mu sync.Mutex
	var wait sync.WaitGroup
	for place, drv := range s.o.Drivers.All() {
		server := core.ServerOf(place)
		far, ok := drv.(farMachine)
		if !ok || place != core.Place(core.DriverDocker, server) {
			continue
		}
		wait.Go(func() {
			ctx, cancel := context.WithTimeout(ctx, nearTime)
			defer cancel()
			all, err := far.Neighbors(ctx)
			var services []core.NeighborService
			if err == nil {
				services, err = far.NeighborServices(ctx)
			}
			if err != nil {
				slog.Info("a machine was not asked for apps of the old panel", "server", server, "err", err)
				return
			}
			for _, h := range movein.Afar(items, all, services) {
				if !h.Found() {
					continue
				}
				mu.Lock()
				if was, twice := out[h.ID]; !twice || was.Idle() && !h.Idle() {
					out[h.ID] = nearItem{h, server, far}
				}
				mu.Unlock()
			}
		})
	}
	wait.Wait()
	return out
}

// fromAfar makes the chosen items fit what runs of them on a machine we reach, and returns what there is to copy.
func (s *Service) fromAfar(ctx context.Context, p *core.Principal, items []movein.Item, chosen map[string]string) map[string]*movedItem {
	var want []movein.Item
	for _, i := range items {
		if _, ok := chosen[i.ID]; ok {
			want = append(want, i)
		}
	}
	near, out := s.nearby(ctx, p, want), map[string]*movedItem{}
	for n, i := range items {
		x, ok := near[i.ID]
		if !ok {
			continue
		}
		all := []movein.Holding{x.Holding}
		if err := movein.Settle(ctx, x.far, all); err != nil {
			slog.Warn("the storage of an app from another panel was not looked at", "app", i.Name, "err", err)
			continue
		}
		came, pieces := all[0].Come()
		if items[n] = came; i.Source == core.SourceGit && came.Source != core.SourceGit {
			chosen[i.ID] = "" // its compose file is kept here from now on
		}
		if len(pieces) == 0 {
			continue
		}
		m := &movedItem{Kind: i.Kind, Host: i.Host, Server: x.server, Status: dataWaiting}
		for _, piece := range pieces {
			m.Pieces = append(m.Pieces, &movedPiece{Piece: piece, Status: dataWaiting})
		}
		out[i.ID] = m
	}
	return out
}

// expectData writes down what the apps that were made still miss.
func (s *Service) expectData(made []moveResult, pieces map[string]*movedItem) {
	var came []*movedItem
	for n := range made {
		r := &made[n]
		if m := pieces[r.ID]; m != nil && r.AppID != "" {
			m.AppID, r.Copies = r.AppID, true
			came = append(came, m)
		}
	}
	if len(came) == 0 {
		return
	}
	if err := s.moved(func(d *movedData) { d.items = append(d.items, came...) }); err != nil {
		for n := range made {
			made[n].Copies = false // the commands are still there
		}
	}
}

type movedView struct {
	AppID  string           `json:"appId"`
	Name   string           `json:"name"`
	Kind   string           `json:"kind"`
	Server core.Text        `json:"server"`
	Status string           `json:"status"`
	Error  *core.Text       `json:"error"`
	Asks   bool             `json:"asks"` // copying replaces something: a person has to agree
	At     int64            `json:"at"`
	Pieces []movedPieceView `json:"pieces"`
}

type movedPieceView struct {
	Kind   string     `json:"kind"`
	Engine string     `json:"engine"`
	From   []string   `json:"from"` // the container, or the storage and folders
	To     string     `json:"to"`   // the service or the storage here
	Status string     `json:"status"`
	Error  *core.Text `json:"error"`
	Size   *int64     `json:"size"`
	Done   int64      `json:"done"`
	At     int64      `json:"at"`
}

func (s *Service) getMoved(c *gin.Context) { s.showMoved(c) }

// showMoved answers with everything the person may see. Apps that were deleted here are forgotten on the way.
func (s *Service) showMoved(c *gin.Context) {
	ctx, p := c.Request.Context(), httpx.User(c)
	out := []movedView{}
	there, err := s.st.Setting(ctx, settingMoved, &[]*movedItem{})
	if err != nil || !there {
		if err != nil {
			httpx.Fail(c, err)
			return
		}
		httpx.OK(c, gin.H{"items": out})
		return
	}
	all, err := s.st.Apps(ctx)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	apps := map[string]core.App{}
	for _, a := range all {
		apps[a.ID] = a
	}
	var gone []string
	show := func(d *movedData) {
		for _, i := range d.items {
			a, here := apps[i.AppID]
			if !here {
				gone = append(gone, i.AppID)
				continue
			}
			if p.LevelOn(a) < core.LevelView {
				continue
			}
			v := movedView{AppID: a.ID, Name: a.Name, Kind: i.Kind, Server: s.whereText(i.Server), Status: i.Status, Error: i.Error, Asks: i.asks(a, d.used(a, all)), At: i.At}
			for _, piece := range i.Pieces {
				v.Pieces = append(v.Pieces, piece.view())
			}
			out = append(out, v)
		}
	}
	if err := s.seen(show); err != nil {
		httpx.Fail(c, err)
		return
	}
	for _, id := range gone {
		if _, err := s.st.App(ctx, id); errors.Is(err, core.ErrNotFound) {
			_ = s.forgetMovedItem(id)
		}
	}
	httpx.OK(c, gin.H{"items": out})
}

func (p *movedPiece) view() movedPieceView {
	v := movedPieceView{Kind: p.Kind, Engine: p.Engine, From: []string{}, To: cmp.Or(p.Volume, p.Service), Status: p.Status, Error: p.Error, Size: p.Size, Done: p.Done, At: p.At}
	if p.Kind == movein.PieceDatabase {
		v.From = append(v.From, p.Name)
		return v
	}
	for _, c := range p.Copies {
		from := c.From.Name
		if c.From.Kind == core.MountBind {
			from = path.Clean(c.From.Source)
		}
		v.From = append(v.From, from)
	}
	return v
}

// asks tells whether copying what is still missing takes something away that was written here. used says whether other
// apps have reached the database.
func (i *movedItem) asks(app core.App, used bool) bool {
	if i.Status == dataDone && !i.Ran {
		return true
	}
	return slices.ContainsFunc(i.Pieces, func(p *movedPiece) bool {
		return p.Status != dataDone && (p.Kind == movein.PieceFiles && app.CurrentID != "" || p.Kind == movein.PieceDatabase && used)
	})
}

// used tells whether something here may have written into the database of an app: an app of its own containers, or
// another one at the same place that was published already.
func (d *movedData) used(app core.App, all []core.App) bool {
	if app.CurrentID == "" || app.Driver == core.DriverCompose {
		return app.CurrentID != ""
	}
	return slices.ContainsFunc(all, func(a core.App) bool {
		if a.CurrentID == "" || a.EnvironmentID != app.EnvironmentID || a.TemplateID != "" && !a.Web { // that is a ready-made database
			return false
		}
		i := d.item(a.ID)
		return a.ID != app.ID && (i == nil || i.Kind != movein.KindDatabase)
	})
}

type movedBody struct {
	Items   []string `json:"items"`   // apps
	Replace bool     `json:"replace"` // a person agreed that what the apps have stored here is replaced
	Again   bool     `json:"again"`   // the same, and what came already is copied once more
}

// movedApps reads which apps a request is about. The person must be allowed to change every one of them.
func (s *Service) movedApps(c *gin.Context) (b movedBody, apps map[string]core.App, ok bool) {
	if !httpx.Bind(c, &b) {
		return b, nil, false
	}
	apps = map[string]core.App{}
	for _, id := range b.Items {
		a, err := s.st.App(c.Request.Context(), id)
		if err == nil && httpx.User(c).LevelOn(a) < core.LevelManage {
			err = core.ErrNotFound
		}
		if err != nil {
			httpx.Fail(c, err)
			return b, nil, false
		}
		apps[id] = a
	}
	if len(apps) == 0 {
		httpx.Fail(c, core.Bad("items", "nothing_chosen", core.T("Choose at least one app.", "En az bir uygulama seçin.")))
		return b, nil, false
	}
	return b, apps, true
}

// copyMoved puts apps into the queue: all of them or, when one cannot, none.
func (s *Service) copyMoved(c *gin.Context) {
	b, apps, ok := s.movedApps(c)
	if !ok {
		return
	}
	all, err := s.st.Apps(c.Request.Context())
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	start := false
	if load := s.seen(func(d *movedData) {
		var items []*movedItem
		for id, a := range apps {
			i := d.item(id)
			switch {
			case i == nil:
				err = core.ErrNotFound
			case i.busy():
				err = errDataBusy
			case !b.Again && i.asks(a, d.used(a, all)) && (!b.Replace || i.Status == dataDone):
				err = errDataAgain
			}
			if err != nil {
				return
			}
			items = append(items, i)
		}
		slices.SortFunc(items, func(a, b *movedItem) int { // apps need their databases, so those come first
			if (a.Kind == movein.KindDatabase) != (b.Kind == movein.KindDatabase) {
				return map[bool]int{true: -1, false: 1}[a.Kind == movein.KindDatabase]
			}
			return cmp.Compare(apps[a.AppID].Name, apps[b.AppID].Name)
		})
		was := make([]movedItem, len(items))
		for n, i := range items {
			was[n] = *i
			i.Status, i.Error, i.Again, i.Agreed = dataQueued, nil, b.Again, b.Again || b.Replace
		}
		if err = s.saveMoved(d); err != nil {
			for n, i := range items {
				*i = was[n]
			}
			return
		}
		for _, i := range items {
			d.queue = append(d.queue, i.AppID)
		}
		start, d.working = !d.working, true
	}); load != nil {
		err = load
	}
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	for id, a := range apps {
		s.o.Audit.Record(c.Request.Context(), httpx.User(c), "app.data.copy", "app", id, map[string]any{"name": a.Name, "again": b.Again})
	}
	if start && !s.spawn(s.workMoved) {
		httpx.Fail(c, errClosing)
		return
	}
	s.showMoved(c)
}

func (s *Service) stopMoved(c *gin.Context) {
	b, _, ok := s.movedApps(c)
	if !ok {
		return
	}
	err := s.moved(func(d *movedData) {
		for _, id := range b.Items {
			if i := d.item(id); i != nil && i.Status == dataQueued && slices.Contains(d.queue, id) {
				d.queue = slices.DeleteFunc(d.queue, func(x string) bool { return x == id })
				i.Again, i.Status = false, i.settled()
			}
			if d.current == id && d.cancel != nil {
				d.cancel(errDataStopped)
			}
		}
	})
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	s.showMoved(c)
}

// forgetMoved takes apps off the list when nobody wants to copy them again. Nothing is deleted.
func (s *Service) forgetMoved(c *gin.Context) {
	b, _, ok := s.movedApps(c)
	if !ok {
		return
	}
	for _, id := range b.Items {
		if err := s.forgetMovedItem(id); err != nil {
			httpx.Fail(c, err)
			return
		}
	}
	s.showMoved(c)
}

func (s *Service) forgetMovedItem(id string) (err error) {
	save := s.moved(func(d *movedData) {
		if i := d.item(id); i != nil && i.busy() {
			err = errDataBusy
			return
		}
		d.items = slices.DeleteFunc(d.items, func(i *movedItem) bool { return i.AppID == id })
	})
	return cmp.Or(save, err)
}

// lookMoved measures what there is to copy.
func (s *Service) lookMoved(c *gin.Context) {
	b, _, ok := s.movedApps(c)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), moveTime)
	defer cancel()
	type job struct {
		server string
		pieces []*movedPiece
	}
	var jobs []job
	if err := s.seen(func(d *movedData) {
		for _, id := range b.Items {
			if i := d.item(id); i != nil && !i.busy() {
				jobs = append(jobs, job{i.Server, i.Pieces})
			}
		}
	}); err != nil {
		httpx.Fail(c, err)
		return
	}
	for _, j := range jobs {
		far, err := s.farMachine(j.server)
		if err != nil {
			continue // it says so when somebody wants to copy
		}
		for _, p := range j.pieces {
			if ctx.Err() == nil {
				s.measure(ctx, far, p)
			}
		}
	}
	_ = s.moved(func(*movedData) {})
	s.showMoved(c)
}
