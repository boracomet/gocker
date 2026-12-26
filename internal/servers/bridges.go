package servers

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"maps"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/runtime"
)

// Apps reach each other by their short names as long as they run on the same machine. For an app that runs on another
// one there is a bridge: a small container that has its name there and passes every connection on to a door. The panel
// holds the doors open, on a server through its SSH connection, so nothing listens on any network, and it knows where
// the app runs at the moment.

const (
	bridgeLook  = 5 * time.Minute  // between two looks at bridges that stand
	bridgeSoon  = time.Second      // after the first failure: a door notices a broken connection before the connection does
	bridgeAgain = 10 * time.Second // after the next ones
	bridgeHold  = 15 * time.Minute // an app that is only just being started has a claim to its bridges
	bridgeTime  = 3 * time.Minute  // to build those of one machine; the first time an image is downloaded
	longestPath = 100              // of a socket, the systems allow a little more
)

// builder is the part of runtime.Docker that puts up the containers.
type builder interface {
	Status(ctx context.Context) core.DriverStatus
	SocketsReach(ctx context.Context) (bool, error)
	Lead(ctx context.Context, b runtime.Bridge) error
	Bridges(ctx context.Context) ([]string, error)
	EndBridge(ctx context.Context, name string) error
}

// builderOn returns that of a machine, nil when there is no such server any more.
func (s *Service) builderOn(id string) builder {
	if s.build != nil { // in tests
		return s.build(id)
	}
	if id == "" {
		return s.o.Local
	}
	if v := s.get(id); v != nil {
		return v.drv
	}
	return nil
}

// bank is one machine with the bridges that begin there.
type bank struct {
	id   string
	work chan struct{} // holds one token
	wake chan struct{}

	mu      sync.Mutex
	want    map[string]core.Bridge // by the app they lead to
	hold    map[string]time.Time   // until then they stay, even when nobody wants them
	doors   map[string]net.Listener
	strange bool // there may be bridges that nobody wants

	tended bool // guarded by Service.mu
}

// bank returns that of a server, nil when there is no such server.
func (s *Service) bank(id string) *bank {
	s.mu.Lock()
	defer s.mu.Unlock()
	if id != "" && s.all[id] == nil {
		return nil
	}
	b := s.banks[id]
	if b == nil {
		b = &bank{id: id, work: make(chan struct{}, 1), wake: make(chan struct{}, 1), want: map[string]core.Bridge{}, hold: map[string]time.Time{}, doors: map[string]net.Listener{}, strange: true}
		s.banks[id] = b
	}
	return b
}

func (b *bank) poke() {
	select {
	case b.wake <- struct{}{}:
	default:
	}
}

// Bridge implements core.Bridges.
func (s *Service) Bridge(all []core.Bridge) {
	by := map[string]map[string]core.Bridge{"": {}}
	for _, v := range s.list() {
		v.mu.Lock()
		by[v.row.ID] = map[string]core.Bridge{}
		v.mu.Unlock()
	}
	for _, x := range all {
		if by[x.Server] != nil {
			by[x.Server][x.AppID] = x
		}
	}
	for id, want := range by {
		b := s.bank(id)
		if b == nil {
			continue
		}
		b.mu.Lock()
		for app, x := range b.want {
			if until := b.hold[app]; want[app] != (core.Bridge{}) || time.Now().After(until) {
				delete(b.hold, app)
			} else {
				want[app] = x
			}
		}
		changed := !maps.Equal(b.want, want)
		b.want, b.strange = want, b.strange || changed
		b.mu.Unlock()
		s.tendBank(b, changed)
	}
}

// Cross implements core.Bridges.
func (s *Service) Cross(ctx context.Context, server string, need []core.Bridge) error {
	b := s.bank(server)
	if b == nil {
		return errGone
	}
	b.mu.Lock()
	want := maps.Clone(b.want)
	for _, x := range need {
		want[x.AppID] = x
		b.hold[x.AppID] = time.Now().Add(bridgeHold)
	}
	b.want = want
	b.mu.Unlock()
	s.tendBank(b, false)
	return s.span(ctx, b)
}

// Unhold implements core.Bridges.
func (s *Service) Unhold(apps []string) {
	s.mu.Lock()
	banks := slices.Collect(maps.Values(s.banks))
	s.mu.Unlock()
	for _, b := range banks {
		b.mu.Lock()
		for _, app := range apps {
			delete(b.hold, app)
		}
		b.mu.Unlock()
	}
}

// tendBank looks after a machine from the moment on when Run works.
func (s *Service) tendBank(b *bank, now bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if now {
		b.poke()
	}
	ctx := s.run
	if ctx == nil || ctx.Err() != nil { // that of a server ends a moment after this one
		return
	}
	if v := s.all[b.id]; v != nil {
		ctx = v.running
	}
	if ctx == nil || ctx.Err() != nil || b.tended {
		return
	}
	b.tended = true
	s.wg.Go(func() {
		defer func() {
			b.shut()
			s.mu.Lock()
			b.tended = false
			s.mu.Unlock()
		}()
		again := bridgeSoon
		for {
			wait := bridgeLook
			if err := s.span(ctx, b); err != nil && ctx.Err() == nil {
				slog.Warn("bridges to apps on other machines not ready, trying again", "server", b.id, "err", err)
				wait, again = again, bridgeAgain
			} else {
				again = bridgeSoon
			}
			t := time.NewTimer(wait)
			select {
			case <-ctx.Done():
				t.Stop()
				return
			case <-t.C:
			case <-b.wake:
				t.Stop()
			}
		}
	})
}

func (b *bank) shut() {
	b.mu.Lock()
	defer b.mu.Unlock()
	for app, l := range b.doors {
		_ = l.Close()
		delete(b.doors, app)
	}
}

// span makes the bridges of a machine what they should be. When one cannot be built the others still are.
func (s *Service) span(ctx context.Context, b *bank) error {
	select {
	case b.work <- struct{}{}:
		defer func() { <-b.work }()
	case <-ctx.Done():
		return ctx.Err()
	}
	ctx, cancel := context.WithTimeout(ctx, bridgeTime)
	defer cancel()
	b.mu.Lock()
	want, strange := maps.Clone(b.want), b.strange
	b.mu.Unlock()
	if len(want) == 0 && !strange {
		return nil
	}
	drv := s.builderOn(b.id)
	if drv == nil {
		return nil
	}
	if len(want) == 0 && !drv.Status(ctx).Available { // a machine without Docker has none
		return nil
	}
	var errs []error
	for _, app := range slices.Sorted(maps.Keys(want)) {
		if err := s.spanOne(ctx, b, drv, want[app]); err != nil {
			errs = append(errs, err)
		}
	}
	if strange {
		errs = append(errs, b.sweep(ctx, drv, want))
	}
	return errors.Join(errs...)
}

func (s *Service) spanOne(ctx context.Context, b *bank, drv builder, x core.Bridge) error {
	b.mu.Lock()
	open := b.doors[x.AppID] != nil
	b.mu.Unlock()
	to := runtime.Bridge{Name: x.Slug, Room: x.Room, Port: x.Port}
	var err error
	var l net.Listener
	if b.id == "" {
		l, err = s.doorHere(ctx, drv, x.AppID, open, &to)
	} else if v := s.get(b.id); v != nil {
		l, err = v.link.door(ctx, b.id, x.AppID, open, &to)
	} else {
		return errGone
	}
	if err != nil {
		return err
	}
	if l != nil {
		b.mu.Lock()
		b.doors[x.AppID] = l
		b.mu.Unlock()
		go func() {
			s.welcome(l, x.AppID)
			b.mu.Lock()
			lost := b.doors[x.AppID] == l
			if lost {
				delete(b.doors, x.AppID)
			}
			b.mu.Unlock()
			if lost { // the connection broke
				b.poke()
			}
		}()
	}
	return drv.Lead(ctx, to)
}

// sweep takes away what nobody wants any more.
func (b *bank) sweep(ctx context.Context, drv builder, want map[string]core.Bridge) error {
	there, err := drv.Bridges(ctx)
	if err != nil {
		return err
	}
	for _, name := range there {
		if !slices.ContainsFunc(slices.Collect(maps.Values(want)), func(x core.Bridge) bool { return x.Slug == name }) {
			if err := drv.EndBridge(ctx, name); err != nil {
				return err
			}
		}
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	for app, l := range b.doors {
		if _, yes := want[app]; !yes {
			delete(b.doors, app)
			_ = l.Close()
		}
	}
	b.strange = !maps.Equal(b.want, want) && b.strange
	return nil
}

// welcome takes everybody who comes through a door to the app, wherever it runs now, until the door is shut.
func (s *Service) welcome(l net.Listener, app string) {
	for {
		near, err := l.Accept()
		if err != nil {
			_ = l.Close()
			return
		}
		go func() {
			addr := ""
			if s.Where != nil {
				addr = s.Where(app)
			}
			if addr == "" {
				_ = near.Close()
				return
			}
			far, err := net.DialTimeout("tcp", addr, dialTime)
			if err != nil {
				_ = near.Close()
				return
			}
			runtime.Join(context.Background(), near, far)
		}()
	}
}

// doorHere opens a door on the panel's own machine, unless it is open already, and tells the bridge where it is.
func (s *Service) doorHere(ctx context.Context, drv builder, app string, open bool, to *runtime.Bridge) (net.Listener, error) {
	folder, err := filepath.Abs(filepath.Join(s.o.DataDir, "bridges"))
	if err != nil {
		return nil, err
	}
	sockets, err := drv.SocketsReach(ctx)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(folder, 0o700); err != nil {
		return nil, err
	}
	at := filepath.Join(folder, app)
	if sockets {
		if to.Folder, to.Door = folder, app; open {
			return nil, nil
		}
		if len(at) > longestPath {
			return nil, errors.New("the path of the data folder is too long for a socket: " + at)
		}
		if err := os.Remove(at); err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
		return net.Listen("unix", at)
	}
	// The port stays the same, so that the bridge does not have to be built again.
	raw, _ := os.ReadFile(at + ".port")
	to.Door = strings.TrimSpace(string(raw))
	if open {
		return nil, nil
	}
	if _, err := strconv.ParseUint(to.Door, 10, 16); err != nil {
		to.Door = "0"
	}
	l, err := net.Listen("tcp", "127.0.0.1:"+to.Door)
	if err != nil {
		if l, err = net.Listen("tcp", "127.0.0.1:0"); err != nil {
			return nil, err
		}
	}
	_, to.Door, _ = net.SplitHostPort(l.Addr().String())
	if err := os.WriteFile(at+".port", []byte(to.Door), 0o600); err != nil {
		_ = l.Close()
		return nil, err
	}
	return l, nil
}

// doorsFolder is where the sockets lie on a server, below the home of the account.
func doorsFolder(id string) string { return `"$HOME"/.gocker/` + id }

// door does the same on a server.
func (l *link) door(ctx context.Context, id, app string, open bool, to *runtime.Bridge) (net.Listener, error) {
	l.mu.Lock()
	folder, taken := l.doors, l.taken
	l.mu.Unlock()
	if taken != nil {
		return nil, taken
	}
	to.Folder, to.Door = folder, app
	if open && folder != "" {
		return nil, nil
	}
	var out bytes.Buffer
	d := doorsFolder(id)
	if err := l.run(ctx, "umask 077; mkdir -p "+d+" && cd "+d+" && rm -f ./"+app+" && pwd -P", &out); err != nil {
		return nil, err
	}
	folder = strings.TrimSpace(out.String())
	at := folder + "/" + app
	if !strings.HasPrefix(folder, "/") || len(at) > longestPath {
		return nil, errors.New("no place for a socket on the server: " + folder)
	}
	to.Folder = folder
	l.mu.Lock()
	l.doors = folder
	l.mu.Unlock()
	c, err := l.connect(ctx)
	if err != nil {
		return nil, err
	}
	in, err := c.ListenUnix(at)
	if err != nil && strings.Contains(err.Error(), "denied") {
		return nil, l.forbids(err)
	} else if err != nil {
		return nil, explain(err, l.name(), l.target())
	}
	return in, nil
}

// endBridges takes everything about bridges away from a server that is being removed.
func (s *Service) endBridges(ctx context.Context, v *server, id string) error {
	names, err := v.drv.Bridges(ctx)
	for _, name := range names {
		err = errors.Join(err, v.drv.EndBridge(ctx, name))
	}
	return errors.Join(err, v.link.run(ctx, "rm -rf "+doorsFolder(id)+`; rmdir "$HOME"/.gocker 2>/dev/null || true`, &bytes.Buffer{}))
}
