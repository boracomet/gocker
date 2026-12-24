package deploy

import (
	"cmp"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/movein"
)

const (
	takeTime   = 6 * time.Hour // for a machine with a lot of data
	portTime   = 45 * time.Second
	checkTime  = 10 * time.Second
	againTick  = 20 * time.Second // how often an address that did not answer is asked once more
	againTime  = time.Hour
	takeAtOnce = 3 // apps that are stopped or copied at the same time
)

// prepare makes every app here and its first version, while the old ones go on. all are the apps of the old panel.
func (s *Service) prepareTakeover(p *core.Principal, found movein.Found, all []movein.Holding, choice map[string]takeChoice, acme []byte) {
	ctx, end := s.taken.begin(s.base)
	defer end()
	s.o.Proxy.Yield(true)
	if len(acme) > 0 {
		if n, err := s.o.Proxy.TakeCerts(movein.Certificates(acme)); err != nil {
			slog.Warn("the certificates of the old panel were not taken over; new ones are asked for", "err", err)
		} else {
			slog.Info("certificates of the old panel taken over", "count", n)
		}
	}

	items, chosen, trust := []movein.Item{}, map[string]string{}, map[string]bool{}
	byID := map[string]movein.Holding{}
	extra := map[string]core.Text{}
	for _, h := range all {
		byID[h.ID] = h
		if c, ok := choice[h.ID]; ok {
			repo := c.RepoID
			if h.Source == core.SourceGit && repo == "" {
				var note core.Text
				var err error
				repo, note, err = s.adoptRepo(ctx, p, h.Item)
				if err != nil {
					slog.Warn("a repository of the old panel was not connected", "app", h.Name, "err", err)
				}
				if err != nil || (!note.IsZero() && h.Kind == movein.KindCompose) {
					h, repo = withoutRepo(h), ""
					_ = s.note(func(st *takeState) { // its files lie elsewhere now
						if i := st.item(h.ID); i != nil {
							i.Copies, i.Adopt, i.Built, i.Held = h.Copies, h.Adopt, h.Built, h.Held(st.Panel)
						}
					})
				}
				if !note.IsZero() {
					extra[h.ID] = note
				}
			}
			chosen[h.ID], trust[h.ID] = repo, c.Trust
		}
		items = append(items, h.Item)
	}
	made := s.makeAll(ctx, p, found.Panel, items, chosen, trust)

	st, _ := s.takeState(ctx)
	var wait sync.WaitGroup
	for _, a := range made {
		i := st.item(a.ID)
		if i == nil {
			continue
		}
		_ = s.note(func(*takeState) {
			i.AppID, i.Name, i.Notes = a.app.ID, a.out.Name, notNil(a.out.Notes)
			if n, ok := extra[a.ID]; ok {
				i.Notes = append(i.Notes, n)
			}
			i.Domains = []takeDomain{}
			for _, d := range a.Domains {
				if slices.Contains(a.out.Domains, d.Host) {
					i.Domains = append(i.Domains, takeDomain{Host: d.Host, HTTPS: d.HTTPS})
				}
			}
			i.Status = itemPreparing
			if a.out.Error != nil {
				i.Status, i.Error = itemFailed, a.out.Error
			}
		})
		if a.out.Error != nil {
			continue
		}
		dep, err := s.Deploy(ctx, core.DeployRequest{AppID: a.app.ID, Trigger: core.TriggerTakeover, UserID: p.UserID})
		if err != nil {
			s.noteItem(i, itemFailed, err)
			continue
		}
		_ = s.note(func(*takeState) { i.Deployment = dep.ID })
		wait.Go(func() {
			d, err := s.await(ctx, dep.ID)
			switch {
			case err != nil:
				s.noteItem(i, itemFailed, err)
			case d.Status == core.DeployWaiting:
				s.noteItem(i, itemReady, nil)
			default:
				s.noteItem(i, itemFailed, &core.Error{Status: 500, Code: "not_ready", Message: d.Error})
			}
		})
	}
	wait.Wait()
	if s.base.Err() != nil {
		return // the next run of Gocker says that this one was interrupted
	}
	back, failed := false, false
	_ = s.note(func(st *takeState) {
		back = s.taken.back
		for _, i := range st.Items {
			failed = failed || i.Status == itemFailed
		}
		if failed && !back {
			st.Phase = takeAsking
		}
	})
	switch {
	case back:
		s.giveBack(nil)
	case !failed:
		s.switchOver()
	}
}

func (s *Service) adoptRepo(ctx context.Context, p *core.Principal, i movein.Item) (string, core.Text, error) {
	if s.o.Repos == nil {
		return "", core.Text{}, core.ErrNotFound
	}
	return s.o.Repos.Adopt(ctx, p, i.Repo, i.App.Branch, i.RepoKey)
}

// withoutRepo keeps an app whose repository cannot be connected: its compose file is kept here instead, and one of a single
// container goes on with the image it has.
func withoutRepo(h movein.Holding) movein.Holding {
	if h.Kind == movein.KindCompose {
		if typed, ok := h.Typed(); ok {
			return typed
		}
		h.Blocked = textNoFile
		return h
	}
	for _, o := range h.Old {
		if o.ID == h.Main {
			h.Source, h.Image, h.App.BeforeCmd, h.Built = core.SourceImage, o.Image, "", true
			h.Notes = append(slices.Clone(h.Notes), textNoRepo)
		}
	}
	return h
}

func (st *takeState) item(id string) *takeItem {
	for _, i := range st.Items {
		if i.ID == id {
			return i
		}
	}
	return nil
}

// moving are the items that come along.
func (st *takeState) moving() (out []*takeItem) {
	for _, i := range st.Items {
		if i.Status != itemLeft && i.Status != itemFailed && i.AppID != "" {
			out = append(out, i)
		}
	}
	return out
}

// switchOver is the time without the apps. Every step can be done again, so it goes on after a restart as well.
func (s *Service) switchOver() {
	ctx, end := s.taken.begin(s.base)
	defer end()
	n, err := s.neighborhood(ctx)
	if err != nil {
		s.giveBack(s.sayTake(err, "engine"))
		return
	}
	var items []*takeItem
	var panels, fronts []oldPart
	if err := s.note(func(st *takeState) {
		st.Phase, st.Touched = takeSwitching, true
		for _, i := range st.Items {
			if i.Status == itemFailed && i.Copied && i.AppID != "" { // it ran out of luck in an earlier run
				i.Status = itemStarting
			}
		}
		items, panels, fronts = st.moving(), st.Panels, st.Fronts
	}); err != nil {
		return // without writing down what is stopped nothing may be stopped
	}
	err = s.bringData(ctx, n, items, panels, fronts)
	if s.base.Err() != nil {
		return
	}
	if s.taken.wayBack() {
		s.giveBack(nil)
		return
	}
	if err != nil {
		s.giveBack(s.sayTake(err, "data"))
		return
	}

	// Databases first: the others look for them when they start.
	for _, first := range []bool{true, false} {
		var wait sync.WaitGroup
		for _, i := range items {
			if (i.Kind == movein.KindDatabase) == first {
				wait.Go(func() { s.startTaken(ctx, i) })
			}
		}
		wait.Wait()
	}
	if s.base.Err() != nil {
		return
	}
	s.reachable(ctx, items)
	if s.base.Err() != nil {
		return
	}
	back := false
	_ = s.note(func(st *takeState) {
		if back = s.taken.back; !back {
			st.Phase, st.DownTo, st.FinishedAt = takeLive, core.Now(), core.Now()
		}
	})
	if back {
		s.giveBack(nil)
		return
	}
	s.spawn(s.lookAgain)
}

// bringData stops the old apps, lets visitors come to us and copies what the apps have stored.
func (s *Service) bringData(ctx context.Context, n neighborhood, items []*takeItem, panels, fronts []oldPart) error {
	if err := rest(ctx, n, panels); err != nil { // first, so that it does not start its apps again
		return err
	}
	_ = s.note(func(st *takeState) { st.DownFrom = cmp.Or(st.DownFrom, core.Now()) })
	// Apps before their databases.
	for _, databases := range []bool{false, true} {
		if err := each(items, func(i *takeItem) error {
			if (i.Kind == movein.KindDatabase) != databases || i.Copied {
				return nil
			}
			s.noteItem(i, itemStopping, nil)
			return rest(ctx, n, i.Old)
		}); err != nil {
			return err
		}
	}
	if err := rest(ctx, n, fronts); err != nil {
		return err
	}
	s.o.Proxy.Yield(false) // who comes now sees that the app is about to start
	return each(items, func(i *takeItem) error {
		if i.Copied {
			return nil
		}
		s.noteItem(i, itemCopying, nil)
		for _, c := range i.Copies {
			if err := n.CopyFromNeighbor(ctx, c.From, i.AppID, c.Volume, c.Into); err != nil {
				return plain(err, "copy_failed", core.Tf("The data of “%s” could not be copied.", "“%s” uygulamasının verileri kopyalanamadı.", i.Name))
			}
		}
		if err := s.note(func(*takeState) { i.Copied = true }); err != nil {
			return err
		}
		s.taken.let(i.AppID, true)
		return nil
	})
}

// each runs fn for several items at the same time and returns the first error.
func each(items []*takeItem, fn func(*takeItem) error) error {
	slots, errs := make(chan struct{}, takeAtOnce), make([]error, len(items))
	var wait sync.WaitGroup
	for n, i := range items {
		wait.Go(func() {
			slots <- struct{}{}
			defer func() { <-slots }()
			errs[n] = fn(i)
		})
	}
	wait.Wait()
	return errors.Join(errs...)
}

func rest(ctx context.Context, n neighborhood, parts []oldPart) error {
	for _, o := range parts {
		var err error
		if o.Service {
			err = n.ScaleNeighbor(ctx, o.Name, 0)
		} else {
			err = n.RestNeighbor(ctx, o.ID)
		}
		if err != nil {
			return plain(err, "stop_failed", core.Tf("“%s” of the old panel could not be stopped.", "Eski panelin “%s” bölümü durdurulamadı.", o.Name))
		}
	}
	return nil
}

func wake(ctx context.Context, n neighborhood, parts []oldPart) (errs error) {
	for _, o := range parts {
		var err error
		if o.Service {
			err = n.ScaleNeighbor(ctx, o.Name, o.Replicas)
		} else {
			err = n.WakeNeighbor(ctx, o.ID, o.Restart, o.Running)
		}
		if err != nil {
			errs = errors.Join(errs, fmt.Errorf("%s: %w", o.Name, err))
		}
	}
	return errs
}

// startTaken puts the prepared version live. One that an earlier run of Gocker could not finish is made once more.
func (s *Service) startTaken(ctx context.Context, i *takeItem) {
	s.taken.let(i.AppID, true)
	s.noteItem(i, itemStarting, nil)
	err := func() error {
		d, err := s.await(ctx, i.Deployment)
		if err == nil && d.Status == core.DeployWaiting {
			l := s.lane(i.AppID)
			l.queue.Lock()
			d, err = s.goOn(ctx, l, d)
			l.queue.Unlock()
		} else if err == nil && d.Status != core.DeployLive && d.Status != core.DeployReplaced {
			var again *core.Deployment
			if again, err = s.Deploy(ctx, core.DeployRequest{AppID: i.AppID, Trigger: core.TriggerTakeover, UserID: d.CreatedBy}); err == nil {
				d = *again
				_ = s.note(func(*takeState) { i.Deployment = d.ID })
			}
		}
		if err != nil {
			return err
		}
		if d, err = s.await(ctx, d.ID); err != nil {
			return err
		}
		if d.Status != core.DeployLive && d.Status != core.DeployReplaced {
			return &core.Error{Status: 500, Code: "not_started", Message: d.Error}
		}
		return nil
	}()
	if err != nil {
		if ctx.Err() == nil {
			s.noteItem(i, itemFailed, err)
		}
		return
	}
	s.noteItem(i, itemLive, nil)
}

// reachable asks for every name the way a visitor does.
func (s *Service) reachable(ctx context.Context, items []*takeItem) {
	for end := time.Now().Add(portTime); !s.o.Proxy.Listening() && time.Now().Before(end) && ctx.Err() == nil; {
		time.Sleep(200 * time.Millisecond)
	}
	// A name that leads to no app gets an answer, too: our page that says so.
	leads := map[string]string{}
	routes, _, err := s.routes(ctx)
	if err != nil {
		slog.Warn("a conversion cannot see which names lead where", "err", err)
		return
	}
	for _, r := range routes {
		for _, h := range r.Hosts {
			leads[h.Host] = r.AppID
		}
	}
	_ = each(items, func(i *takeItem) error {
		for n := range i.Domains {
			s.taken.mu.Lock()
			live, d := i.Status == itemLive, i.Domains[n]
			s.taken.mu.Unlock()
			ok := live && leads[d.Host] == i.AppID && s.answers(ctx, d)
			if ctx.Err() != nil {
				return nil
			}
			_ = s.note(func(*takeState) { i.Domains[n].OK = &ok })
		}
		return nil
	})
}

// lookAgain asks the addresses that did not answer once more for some time: a certificate can take a while, and people
// repair things.
func (s *Service) lookAgain() {
	ctx, cancel := context.WithTimeout(s.base, againTime)
	defer cancel()
	tick := time.NewTicker(againTick)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		var items []*takeItem
		s.taken.mu.Lock()
		on := s.taken.state != nil && s.taken.state.Phase == takeLive
		if on {
			for _, i := range s.taken.state.Items {
				if i.Status == itemLive && slices.ContainsFunc(i.Domains, func(d takeDomain) bool { return d.OK == nil || !*d.OK }) {
					items = append(items, i)
				}
			}
		}
		s.taken.mu.Unlock()
		if !on || len(items) == 0 {
			return
		}
		s.reachable(ctx, items)
	}
}

func (s *Service) answers(ctx context.Context, d takeDomain) bool {
	st := s.o.Proxy.Status()
	scheme, addr := "http", st.HTTP
	if d.HTTPS && st.secure() {
		scheme, addr = "https", st.HTTPS
	}
	_, port, err := net.SplitHostPort(addr)
	if err != nil {
		return false
	}
	c := &http.Client{
		Timeout:       checkTime,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		Transport: &http.Transport{
			DisableKeepAlives: true,
			DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
				return (&net.Dialer{Timeout: checkTime}).DialContext(ctx, network, net.JoinHostPort("127.0.0.1", port))
			},
			TLSClientConfig: &tls.Config{InsecureSkipVerify: true}, // it is our own web server, and this is about the app behind it
		},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, scheme+"://"+strings.TrimPrefix(d.Host, "*.")+"/", nil)
	if err != nil {
		return false
	}
	res, err := c.Do(req)
	if err != nil {
		return false
	}
	_ = res.Body.Close()
	return !slices.Contains([]int{http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout}, res.StatusCode)
}

// giveBack starts the old panel again as it was. why is set when nobody asked for it.
func (s *Service) giveBack(why *core.Text) {
	ctx, cancel := context.WithTimeout(s.base, time.Hour)
	defer cancel()
	var items []*takeItem
	var panels, fronts []oldPart
	stopped := false
	if err := s.note(func(st *takeState) {
		st.Phase, st.Error = takeReturning, cmp.Or(why, st.Error)
		stopped = st.Touched
		items, panels, fronts = st.Items, st.Panels, st.Fronts
	}); err != nil {
		return
	}
	for _, databases := range []bool{false, true} {
		_ = each(items, func(i *takeItem) error {
			if i.AppID != "" && (i.Kind == movein.KindDatabase) == databases {
				s.taken.let(i.AppID, false)
				s.stopTaken(ctx, i)
			}
			return nil
		})
	}
	s.o.Proxy.Yield(true)
	var errs error
	if stopped {
		for end := time.Now().Add(checkTime); s.o.Proxy.Status().HTTPProblem.IsZero() && time.Now().Before(end); {
			time.Sleep(100 * time.Millisecond) // the ports have to be free
		}
		n, err := s.neighborhood(ctx)
		if err != nil {
			errs = err
		} else {
			errs = wake(ctx, n, fronts)
			for _, databases := range []bool{true, false} {
				errs = errors.Join(errs, each(items, func(i *takeItem) error {
					if (i.Kind == movein.KindDatabase) != databases {
						return nil
					}
					return wake(ctx, n, i.Old)
				}))
			}
			errs = errors.Join(errs, wake(ctx, n, panels))
		}
	}
	if s.base.Err() != nil {
		return
	}
	if errs != nil {
		slog.Error("the old panel did not come back completely", "err", errs)
	}
	_ = s.note(func(st *takeState) {
		st.Phase, st.FinishedAt = takeReturned, core.Now()
		if st.DownFrom > 0 && st.DownTo == 0 {
			st.DownTo = core.Now()
		}
		if st.Partly = errs != nil; st.Partly {
			said := textBackPartly
			if st.Error != nil {
				said = core.Join(" ", *st.Error, said)
			}
			st.Error = &said
		}
		for _, i := range st.Items {
			if i.Status != itemLeft && i.Status != itemFailed {
				i.Status = itemReturned
			}
		}
	})
}

// stopTaken ends an app here, whatever it does right now. Its data stays.
func (s *Service) stopTaken(ctx context.Context, i *takeItem) {
	if d, err := s.st.Deployment(ctx, i.Deployment); err == nil {
		switch d.Status {
		case core.DeployWaiting:
			err = s.dismiss(ctx, s.lane(i.AppID), d.ID)
		case core.DeployQueued, core.DeployBuilding, core.DeployStarting:
			if err = s.Cancel(ctx, d); err == nil {
				_, err = s.await(ctx, d.ID)
			}
		}
		if err != nil {
			slog.Warn("a prepared version was not put aside", "app", i.AppID, "err", err)
		}
	}
	var known *core.Error
	if err := s.Stop(ctx, i.AppID); err != nil && !(errors.As(err, &known) && known.Code == errNotDeployed.Code) {
		slog.Warn("an app was not stopped for the way back", "app", i.AppID, "err", err)
	}
	// An earlier version may still be finishing its last requests.
	app, err := s.st.App(ctx, i.AppID)
	if err != nil {
		return // it never got that far
	}
	drv, err := s.driver(ctx, app.Place())
	var all []core.Instance
	if err == nil {
		all, err = s.list(ctx, drv)
	}
	for _, in := range all {
		if in.AppID == i.AppID {
			err = errors.Join(err, s.halt(ctx, drv, in.ID, s.tm.dataGrace))
		}
	}
	if err != nil {
		slog.Warn("something of an app may still run after the way back", "app", i.AppID, "err", err)
	}
}
