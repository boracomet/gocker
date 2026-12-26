package deploy

import (
	"context"
	"errors"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/httpx"
)

// The apps of a project that is kept apart have a network of their own, their room. Every look at a machine tells in
// which rooms its containers are, and an app that is not where it belongs is brought there. So nothing has to be
// remembered: a restart in the middle and a server that was away are made good by the next look.

const (
	roomTime  = 2 * time.Minute // to bring the containers of one app into another network
	roomAgain = time.Minute     // before that is tried again
)

// roomer is a driver whose apps can change their network while they run.
type roomer interface {
	Rehouse(ctx context.Context, s core.InstanceSpec) error
}

// stay is an app that is not in the network where it belongs, on one machine.
type stay struct{ place, app, room string }

type stayed struct {
	next time.Time // the earliest moment for the next attempt
	why  core.Text // of the last one, empty while none failed
}

// house brings the apps on one machine into the network where they belong.
func (s *Service) house(place string, drv core.Driver, apps []core.App, found map[string][]core.Instance, gens map[string]int) {
	r, ok := drv.(roomer)
	if !ok {
		return
	}
	now := s.now()
	left := map[stay]bool{}
	for _, a := range apps {
		if core.Place(a.Driver, core.ServerOf(place)) != place || !slices.ContainsFunc(found[a.ID], func(in core.Instance) bool { return !a.AtHome(in.Rooms) }) {
			continue
		}
		k := stay{place, a.ID, a.Room}
		left[k] = true
		s.mu.Lock()
		wait := now.Before(s.strays[k].next)
		s.mu.Unlock()
		if !wait {
			s.spawn(func() { s.rehouse(r, a, k, gens[a.ID]) })
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	maps.DeleteFunc(s.strays, func(k stay, _ stayed) bool { return k.place == place && !left[k] })
}

func (s *Service) rehouse(r roomer, app core.App, k stay, gen int) {
	select {
	case s.hands <- struct{}{}:
		defer func() { <-s.hands }()
	case <-s.base.Done():
		return
	}
	l := s.lane(app.ID)
	if !s.takeOver(l, gen) { // somebody works on it; the next look comes back to this
		return
	}
	defer s.release(l)
	ctx, cancel := context.WithTimeout(s.base, roomTime)
	defer cancel()
	now, err := s.st.App(ctx, app.ID)
	if err != nil || now.Room != app.Room { // moved again, or deleted
		return
	}
	spec := core.InstanceSpec{App: now}
	if spec.Apart, err = s.st.Apart(ctx, now); err == nil {
		err = r.Rehouse(ctx, spec)
	}
	if s.base.Err() != nil {
		return
	}
	at := stayed{next: s.now().Add(roomAgain)}
	if err != nil {
		at.why = messageOf(err)
		slog.Warn("app not in the network of its project yet, trying again", "app", app.ID, "place", k.place, "err", err)
	}
	s.mu.Lock()
	s.strays[k] = at
	s.mu.Unlock()
	if err == nil {
		if p, ok := s.o.Proxy.(interface{ Forget() }); ok {
			p.Forget() // a kept connection would lead to where the app was, and a visitor would wait on it
		}
		s.checkSoon() // it may answer at another port now
	}
}

// tidyRooms removes networks that no app needs any more.
func (s *Service) tidyRooms(drv core.Driver) {
	t, ok := drv.(interface {
		TidyRooms(ctx context.Context) error
	})
	if !ok {
		return
	}
	s.spawn(func() {
		ctx, cancel := context.WithTimeout(s.base, roomTime)
		defer cancel()
		if err := t.TidyRooms(ctx); err != nil && s.base.Err() == nil {
			slog.Warn("networks of projects not tidied", "err", err)
		}
	})
}

// moveRooms sees to it that apps whose room is another one now get there soon, and that nobody keeps a way to them.
func (s *Service) moveRooms(ctx context.Context, apps []string) {
	if s.o.Bridges != nil {
		s.o.Bridges.Unhold(apps)
	}
	s.bridge(ctx)
	s.checkSoon()
}

func (s *Service) appsOf(ctx context.Context, projectID string) ([]core.App, error) {
	all, err := s.st.Apps(ctx)
	return slices.DeleteFunc(all, func(a core.App) bool { return a.ProjectID != projectID }), err
}

// placesOf lists the machines on which containers of these apps run, by the name of the Docker driver there.
func placesOf(apps []core.App) []string {
	at := map[string]bool{}
	for _, a := range apps {
		if a.Driver == core.DriverProcess {
			continue
		}
		for _, server := range append([]string{a.ServerID}, a.Others()...) {
			at[core.Place(core.DriverDocker, server)] = true
		}
	}
	return slices.Sorted(maps.Keys(at))
}

// makeRooms makes the network on every machine that answers. It fails when a machine cannot have one more.
func (s *Service) makeRooms(ctx context.Context, room string, apps []core.App) error {
	ctx, cancel := context.WithTimeout(ctx, s.tm.ask)
	defer cancel()
	places := placesOf(apps)
	errs := make([]error, len(places))
	var wg sync.WaitGroup
	for i, place := range places {
		m, ok := s.o.Drivers.Get(place).(interface {
			MakeRoom(ctx context.Context, room string) error
		})
		if !ok {
			continue
		}
		wg.Go(func() {
			err := m.MakeRoom(ctx, room)
			var e *core.Error
			if errors.As(err, &e) && (e.Code == "no_network_left" || e.Code == "podman_too_old") {
				errs[i] = &core.Error{Status: e.Status, Code: e.Code, Err: err, Message: join(core.Tf("On %s:", "%s üzerinde:", s.whereText(core.ServerOf(place))), e.Message)}
			} else if err != nil {
				slog.Warn("network of a project not made yet", "place", place, "err", err)
			}
		})
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) putApart(c *gin.Context) {
	var in struct {
		Apart *bool `json:"apart"`
	}
	if !httpx.Bind(c, &in) {
		return
	}
	if in.Apart == nil {
		httpx.Fail(c, core.Bad("apart", "missing_apart", core.T("Say whether the project is kept apart: true or false.", "Projenin ayrı tutulup tutulmayacağını belirtin: true ya da false.")))
		return
	}
	ctx, p := c.Request.Context(), httpx.User(c)
	g, changed, err := s.setApart(ctx, p, c.Param("id"), *in.Apart)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	if changed {
		s.o.Audit.Record(ctx, p, "project.apart", "project", g.project.ID, map[string]any{"name": g.project.Name, "apart": *in.Apart})
	}
	s.answerProject(c, g.project.ID)
}

func (s *Service) setApart(ctx context.Context, p *core.Principal, id string, apart bool) (g group, changed bool, err error) {
	if g, err = s.group(ctx, p, id, true, core.LevelManage); err != nil || g.project.Apart == apart {
		return g, false, err
	}
	apps, err := s.appsOf(ctx, id)
	if err != nil {
		return g, false, err
	}
	if apart {
		if err := s.makeRooms(ctx, id, apps); err != nil {
			return g, false, err
		}
	}
	s.saving.Lock()
	defer s.saving.Unlock()
	if err := s.st.SetApart(ctx, id, apart); err != nil {
		return g, false, err
	}
	ctx = context.WithoutCancel(ctx)
	if apps, err = s.appsOf(ctx, id); err != nil { // one may have come meanwhile
		return g, true, err
	}
	ids := make([]string, len(apps))
	for i, a := range apps {
		ids[i] = a.ID
	}
	s.moveRooms(ctx, ids)
	return g, true, nil
}

// apartView is what somebody should know before the switch is turned, and while it is on.
type apartView struct {
	Cuts    []border    `json:"cuts"`    // apps that name one on the other side
	Unseen  int         `json:"unseen"`  // more of them, with apps this person may not see
	Hosts   []string    `json:"hosts"`   // apps without a container: they cannot be kept apart
	Loose   bool        `json:"loose"`   // a machine does not keep networks apart completely
	Waiting []core.Text `json:"waiting"` // what is not done yet, and why
}

type border struct {
	From string `json:"from"`
	To   string `json:"to"`
}

func (s *Service) getApart(c *gin.Context) {
	ctx, p := c.Request.Context(), httpx.User(c)
	g, err := s.group(ctx, p, c.Param("id"), true, core.LevelView)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	v, err := s.apartView(ctx, p, g)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, gin.H{"item": v})
}

func (s *Service) apartView(ctx context.Context, p *core.Principal, g group) (apartView, error) {
	v := apartView{Cuts: []border{}, Hosts: []string{}, Waiting: []core.Text{}}
	all, err := s.st.Apps(ctx)
	if err != nil {
		return v, err
	}
	sees := func(a core.App) bool { return p.LevelOn(a) >= core.LevelView }
	inside := slices.DeleteFunc(slices.Clone(all), func(a core.App) bool { return !g.holds(a) })
	for _, a := range inside {
		if a.Driver == core.DriverProcess && sees(a) {
			v.Hosts = append(v.Hosts, a.Name)
		}
	}
	all = slices.DeleteFunc(all, func(a core.App) bool { return a.Driver == core.DriverProcess || a.Preview.Of != "" })
	if len(inside) > 0 {
		for _, a := range all {
			env, err := s.st.StartEnv(ctx, a)
			var spec core.InstanceSpec
			if err == nil {
				spec, err = s.complete(ctx, core.InstanceSpec{App: a, DeploymentID: a.CurrentID, Env: env})
			}
			if err != nil {
				return v, err
			}
			for _, b := range all {
				if g.holds(a) == g.holds(b) || !names(spec, b.Slug) {
					continue
				}
				if sees(a) && sees(b) {
					v.Cuts = append(v.Cuts, border{a.Name, b.Name})
				} else {
					v.Unseen++
				}
			}
		}
	}
	v.Loose = s.loose(ctx, inside)
	v.Waiting = append(v.Waiting, s.roomTroubles(g.project, inside, sees)...)
	return v, nil
}

// loose tells whether a machine with containers of these apps lets networks reach each other.
func (s *Service) loose(ctx context.Context, apps []core.App) bool {
	ctx, cancel := context.WithTimeout(ctx, s.tm.ask)
	defer cancel()
	composed := slices.ContainsFunc(apps, func(a core.App) bool { return a.Driver == core.DriverCompose })
	for _, place := range placesOf(apps) {
		drivers := []string{place}
		if composed {
			drivers = append(drivers, core.Place(core.DriverCompose, core.ServerOf(place)))
		}
		for _, name := range drivers {
			d, ok := s.o.Drivers.Get(name).(interface {
				KeepsApart(ctx context.Context) (bool, error)
			})
			if !ok {
				continue
			}
			if apart, err := d.KeepsApart(ctx); err == nil && !apart {
				return true
			}
		}
	}
	return false
}

// roomTroubles says which apps are not in the network where they belong yet.
func (s *Service) roomTroubles(pr core.Project, apps []core.App, sees func(core.App) bool) (out []core.Text) {
	s.mu.Lock()
	strays, down := maps.Clone(s.strays), maps.Clone(s.down)
	s.mu.Unlock()
	byID := map[string]core.App{}
	for _, a := range apps {
		byID[a.ID] = a
	}
	keys := slices.SortedFunc(maps.Keys(strays), func(a, b stay) int { return strings.Compare(a.app+a.place, b.app+b.place) })
	for _, k := range keys {
		if a, mine := byID[k.app]; mine && sees(a) && a.Room == k.room && !strays[k].why.IsZero() {
			out = append(out, join(core.Tf("%s has not changed its network yet. We try again every minute.", "%s henüz ağını değiştirmedi. Her dakika yeniden deniyoruz.", a.Name), strays[k].why))
		}
	}
	if !pr.Apart {
		return out
	}
	for _, place := range placesOf(apps) {
		if _, away := down[place]; away {
			out = append(out, core.Tf("Docker on %s does not answer. Apps there that are not kept apart yet follow as soon as it is back.",
				"%s üzerindeki Docker yanıt vermiyor. Oradaki henüz ayrılmamış uygulamalar, o geri gelir gelmez ayrılacak.", s.whereText(core.ServerOf(place))))
		}
	}
	return out
}
