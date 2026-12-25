package deploy

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/events"
	"github.com/boracomet/gocker/internal/movein"
)

// A machine on which Coolify or Dokploy runs becomes one of ours in one go. First everything is made ready while the old
// apps go on. Then comes the switch: the old apps stop, their data is copied, the new ones start, and visitors come to us.
// Nothing of the old panel is changed or deleted, so all of it can be started again. What was done is written down before
// it is done, because Gocker or the machine may stop in the middle.

const settingTakeover = "panel.takeover"

// How far the conversion is.
const (
	takePreparing = "preparing"
	takeAsking    = "asking" // some apps could not be made ready, and a person decides
	takeSwitching = "switching"
	takeLive      = "live"
	takeDone      = "done"
	takeReturning = "returning"
	takeReturned  = "returned"
	takeFailed    = "failed" // before anything was stopped
)

// How far one app is.
const (
	itemWaiting   = "waiting"
	itemPreparing = "preparing"
	itemReady     = "ready"
	itemStopping  = "stopping"
	itemCopying   = "copying"
	itemStarting  = "starting"
	itemLive      = "live"
	itemFailed    = "failed"
	itemLeft      = "left" // it stays in the old panel
	itemReturned  = "returned"
)

// neighborhood is what the engine of this machine can do with containers that are not ours.
type neighborhood interface {
	movein.Engine
	MountsOfAll(ctx context.Context) ([]core.Neighbor, error)
	SizeOfNeighbor(ctx context.Context, m core.NeighborMount) (int64, error)
	Adopt(ctx context.Context, app core.App, neighborID, deploymentID string) (string, error)
	CopyFromNeighbor(ctx context.Context, m core.NeighborMount, appID, volume, into string) error
	RestNeighbor(ctx context.Context, id string) error
	WakeNeighbor(ctx context.Context, id, restart string, run bool) error
	ScaleNeighbor(ctx context.Context, service string, replicas int) error
}

// Adopter connects the repository of an app that comes from another panel.
type Adopter interface {
	Adopt(ctx context.Context, p *core.Principal, address, branch, key string) (repoID string, note core.Text, err error)
}

// takeover is the conversion as long as Gocker runs.
type takeover struct {
	mu     sync.Mutex
	loaded bool
	state  *takeState
	lets   map[string]bool // apps whose data is here
	busy   bool            // somebody looks or starts right now
	cancel func()          // ends what is on its way, because a person wants everything back
	back   bool            // that is so

	keyMu sync.Mutex // held while a key of ours is used in the old panel or taken back
	tidy  bool       // somebody is at work on taking keys back, under keyMu
}

// begin makes the work on the conversion one that a person can end.
func (t *takeover) begin(ctx context.Context) (context.Context, func()) {
	ctx, cancel := context.WithTimeout(ctx, takeTime)
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.cancel = cancel; t.back {
		cancel()
	}
	return ctx, cancel
}

// wayBack tells whether a person ended it.
func (t *takeover) wayBack() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.back
}

func (t *takeover) letsGo(appID string) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.lets[appID]
}

func (t *takeover) let(appID string, on bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.lets == nil {
		t.lets = map[string]bool{}
	}
	t.lets[appID] = on
}

// takeState is kept in the settings.
type takeState struct {
	Panel      string     `json:"panel"`
	Phase      string     `json:"phase"`
	StartedAt  int64      `json:"startedAt"`
	FinishedAt int64      `json:"finishedAt"`
	DownFrom   int64      `json:"downFrom"`
	DownTo     int64      `json:"downTo"`
	Error      *core.Text `json:"error"`
	By         string     `json:"by"`
	Touched    bool       `json:"touched"` // something of the old panel was stopped
	Partly     bool       `json:"partly"`  // not everything of the old panel came back

	around *movein.Held // what is used on this machine right now, nil while nobody has looked

	Panels []oldPart   `json:"panels"` // the old panel itself
	Fronts []oldPart   `json:"fronts"` // its web server
	Items  []*takeItem `json:"items"`
}

// oldPart is a container or a service of the old panel, as it was before we touched it.
type oldPart struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Service  bool   `json:"service"` // of Docker Swarm
	Running  bool   `json:"running"`
	Restart  string `json:"restart"`
	Replicas int    `json:"replicas"`
}

type takeItem struct {
	ID         string            `json:"id"`
	Kind       string            `json:"kind"`
	Name       string            `json:"name"`
	Project    string            `json:"project"`
	AppID      string            `json:"appId"`
	Deployment string            `json:"deployment"`
	Status     string            `json:"status"`
	Error      *core.Text        `json:"error"`
	Notes      []core.Text       `json:"notes"`
	Domains    []takeDomain      `json:"domains"`
	Old        []oldPart         `json:"old"`
	Main       string            `json:"main"`
	Adopt      map[string]string `json:"adopt"`
	Built      bool              `json:"built"`
	Copies     []movein.Copy     `json:"copies"`
	Copied     bool              `json:"copied"`
	Held       movein.Held       `json:"held"` // what of the old panel the app still needs
}

type takeDomain struct {
	Host  string `json:"host"`
	HTTPS bool   `json:"https"`
	OK    *bool  `json:"ok"`
}

func (st *takeState) active() bool {
	return st != nil && slices.Contains([]string{takePreparing, takeAsking, takeSwitching, takeReturning}, st.Phase)
}

// theirs tells whether the web server of the old panel should have the ports for visitors.
func (st *takeState) theirs() bool {
	return st != nil && slices.Contains([]string{takePreparing, takeAsking, takeReturning, takeReturned, takeFailed}, st.Phase)
}

// note changes the state, writes it down and shows it to everybody who watches.
func (s *Service) note(fn func(st *takeState)) error {
	t := &s.taken
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.state == nil {
		return errNoTakeover
	}
	fn(t.state)
	err := s.st.SetSetting(context.WithoutCancel(s.base), settingTakeover, t.state)
	if err != nil {
		slog.Error("the conversion of the old panel could not be written down", "err", err)
	}
	s.o.Bus.Publish(topicTakeover, events.Message{Event: "takeover", Data: t.state.view()})
	return err
}

const topicTakeover = "takeover"

func (s *Service) noteItem(i *takeItem, status string, err error) {
	_ = s.note(func(*takeState) {
		i.Status, i.Error = status, nil
		if err != nil {
			i.Error = s.sayTake(err, i.Name)
		}
	})
}

// sayTake turns an error into a sentence for people. What we did not foresee goes into the log.
func (s *Service) sayTake(err error, what string) *core.Text {
	if e := (*core.Error)(nil); errors.As(err, &e) {
		slog.Warn("conversion of the old panel", "what", what, "err", err)
		return &e.Message
	}
	slog.Error("conversion of the old panel", "what", what, "err", err)
	said := textTakeWrong
	return &said
}

// takeState returns what is known, from the settings the first time.
func (s *Service) takeState(ctx context.Context) (*takeState, error) {
	t := &s.taken
	t.mu.Lock()
	defer t.mu.Unlock()
	if !t.loaded {
		var st takeState
		there, err := s.st.Setting(ctx, settingTakeover, &st)
		if err != nil {
			return nil, err
		}
		if there && st.Phase != "" {
			t.state = &st
		}
		t.loaded = true
	}
	return t.state, nil
}

func (s *Service) neighborhood(ctx context.Context) (neighborhood, error) {
	drv, err := s.driver(ctx, core.DriverDocker)
	if err != nil {
		return nil, err
	}
	n, ok := drv.(neighborhood)
	if !ok {
		return nil, errNoTakeover
	}
	return n, nil
}

// takenFrom returns what an app of the conversion was in the old panel.
func (s *Service) takenFrom(appID string) *takeItem {
	s.taken.mu.Lock()
	defer s.taken.mu.Unlock()
	if s.taken.state != nil {
		for _, i := range s.taken.state.Items {
			if i.AppID == appID {
				return i
			}
		}
	}
	return nil
}

// adopt makes the first version of an app from the image it runs with in the old panel. Nothing is built again.
func (r *rollout) adopt(ctx context.Context) error {
	from := r.s.takenFrom(r.app.ID)
	n, ok := r.drv.(neighborhood)
	if from == nil || from.Main == "" || !ok {
		return errNoImageThere
	}
	r.say(core.T("Taking over the version that runs in the old panel.", "Eski panelde çalışan sürüm devralınıyor."))
	app, err := r.app, error(nil)
	if from.Built {
		app.Source = core.SourceGit // no registry has its image
	}
	if from.Kind != movein.KindDatabase {
		app.RunCmd = "" // the old container knows better how it starts; a database has its whole command there
	}
	r.d.Artifact, err = n.Adopt(ctx, app, from.Main, r.d.ID)
	return plain(err, "adopt_failed", errNoImageThere.Message)
}

// adopted names the containers of the old panel whose images a compose app takes over, by service.
func (r *rollout) adopted() map[string]string {
	if r.d.Trigger != core.TriggerTakeover {
		return nil
	}
	if from := r.s.takenFrom(r.app.ID); from != nil {
		return from.Adopt
	}
	return nil
}

// resumeTakeover goes on where an earlier run of Gocker ended.
func (s *Service) resumeTakeover(ctx context.Context) {
	s.taken.keyMu.Lock()
	s.tidyKeys(0)
	s.taken.keyMu.Unlock()
	st, err := s.takeState(ctx)
	if err != nil {
		slog.Error("the conversion of the old panel could not be read", "err", err)
		return
	}
	if st == nil {
		return
	}
	s.o.Proxy.Yield(st.theirs())
	for _, i := range st.Items {
		if i.Copied {
			s.taken.let(i.AppID, true)
		}
	}
	switch st.Phase {
	case takePreparing: // nothing was stopped yet
		_ = s.note(func(st *takeState) {
			st.Phase, st.FinishedAt, st.Error = takeFailed, core.Now(), &textTakeInterrupted
		})
	case takeSwitching:
		s.spawn(s.switchOver)
	case takeReturning:
		s.spawn(func() { s.giveBack(nil) })
	case takeLive:
		s.spawn(s.lookAgain)
	}
}

// await waits until a version has got as far as it can by itself, and until its app takes the next request.
func (s *Service) await(ctx context.Context, id string) (core.Deployment, error) {
	tick := time.NewTicker(s.tm.healthTick)
	defer tick.Stop()
	for {
		d, err := s.st.Deployment(ctx, id)
		if err != nil {
			return d, err
		}
		switch d.Status {
		case core.DeployQueued, core.DeployBuilding, core.DeployStarting:
		default:
			if !s.working(d) {
				return d, nil
			}
		}
		select {
		case <-ctx.Done():
			return d, ctx.Err()
		case <-tick.C:
		}
	}
}

// working tells whether the job of a version still holds its app: that ends a moment after its result is written down.
func (s *Service) working(d core.Deployment) bool {
	l := s.lane(d.AppID)
	s.mu.Lock()
	defer s.mu.Unlock()
	return l.running != nil && l.running.id == d.ID
}
