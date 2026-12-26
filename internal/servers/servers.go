// Package servers runs apps on other machines from one panel. A server needs nothing but SSH and Docker: the panel
// reaches both through one connection, and no program of its own has to be installed there.
package servers

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"encoding/pem"
	"errors"
	"log/slog"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	"golang.org/x/crypto/ssh"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/runtime"
	"github.com/boracomet/gocker/internal/store"
)

const (
	settingKey = "servers.key" // sealed: the private key the panel signs in with

	restTime   = time.Minute      // between two looks when nobody watches
	watchTime  = 10 * time.Second // while somebody has the page open
	watching   = 40 * time.Second // so long after the last question the page counts as open
	missedMax  = 2                // looks in a row that fail before people are told
	keepPoints = 90
)

var errGone = core.Bad("serverId", "no_server", core.T("This server is not in the list any more.", "Bu sunucu artık listede yok."))

// Options is what New needs.
type Options struct {
	Store   *store.Store
	Audit   core.Auditor
	Notify  core.Notifier
	Drivers *core.Drivers // gets a place for every server
	Local   *runtime.Docker
	DataDir string
	Logins  func(context.Context) []runtime.Login
	Email   func() string // for certificates
	Confirm gin.HandlerFunc

	Pair      func(host string) *core.KeptCert // the certificate people brought along for a name, nil without; may be nil
	Authority func() core.Authority            // who gives out all others; may be nil
}

// Service implements httpx.Module and core.Fronts.
type Service struct {
	o  Options
	st *store.Store

	// Changed is called when visitors of a server take another way from now on. Set it before Run.
	Changed func(context.Context)

	mu     sync.Mutex
	all    map[string]*server
	signer ssh.Signer
	run    context.Context // while Run works
	wg     sync.WaitGroup
	looked time.Time  // when somebody last had the page open
	joins  sync.Mutex // one server joins at a time

	turn int // see core.SettingTurn

	// Where tells at which address of this machine an app answers, "" when it does not. Set it before Run.
	Where func(appID string) string
	banks map[string]*bank // by server, "" is this machine

	// Shelter knows who is to be kept away from sites on servers that receive their visitors themselves, nil = nobody.
	// Set it before Run.
	Shelter core.Shelter

	// Visits keeps the visits those servers counted, nil = nobody wants to know. It needs Shelter. Set it before Run.
	Visits core.Counter

	// Needed says why a server has to stay in the list, although no app runs there. Set it before Run.
	Needed func(ctx context.Context, server string) error
	build  func(server string) builder
}

// Row is a server as it is stored.
type Row struct {
	ID        string   `json:"id"`
	Name      string   `json:"name"`
	Host      string   `json:"host"`
	Port      int      `json:"port"`
	User      string   `json:"user"`
	HostKey   string   `json:"-"`
	Direct    bool     `json:"direct"` // visitors come to the server itself, not through this machine
	Addrs     []string `json:"addrs"`  // public addresses
	CreatedAt int64    `json:"createdAt"`
}

type server struct {
	link *link
	drv  *runtime.Docker
	wake chan struct{}
	stop context.CancelFunc

	running context.Context // while the server is looked after, guarded by Service.mu

	mu      sync.Mutex
	row     Row
	checked int64 // 0 = not yet
	online  bool
	problem core.Text
	missed  int
	told    bool // people know that it is away
	facts   facts
	cpu     float64 // percent of all cores, -1 = unknown
	engine  core.DriverStatus
	points  []point
	job     *job

	barred    chan struct{} // like wake, but only for new bans
	front     front
	designing sync.Mutex // one configuration at a time
	routes    []core.Route
	routed    bool   // somebody said which they are
	want      []byte // configuration of the front, nil = nobody said yet, empty = none
	plain     []byte // the same without protection against attackers
	have      []byte
	applied   bool // have is true
	bare      bool // it took only plain
	frontErr  core.Text
	retryAt   time.Time
	shelter   shelterState

	state    runtime.FrontState // at the last look
	gone     bool               // it was away although nobody took it away
	goneTold bool
	renewed  time.Time // when somebody last looked for a newer one
	stale    core.Text // why there is still the old one
}

// front is the web server of a server, a part of runtime.Docker.
type front interface {
	Front(ctx context.Context, config []byte) error
	RemoveFront(ctx context.Context) error
	FrontState(ctx context.Context) (runtime.FrontState, error)
	RenewFront(ctx context.Context) (changed bool, err error)
	InFront(ctx context.Context, s core.ExecSpec) (int, error)
}

type point struct {
	At  int64   `json:"at"`
	CPU float64 `json:"cpu"`
	Mem uint64  `json:"mem"`
}

// New reads the servers, so that apps on them can be looked after from the first moment.
func New(o Options) (*Service, error) {
	s := &Service{o: o, st: o.Store, all: map[string]*server{}, banks: map[string]*bank{}}
	if _, err := s.st.Setting(context.Background(), core.SettingTurn, &s.turn); err != nil {
		return nil, err
	}
	rows, err := s.rows(context.Background())
	if err != nil {
		return nil, err
	}
	for _, r := range rows {
		s.add(r)
	}
	return s, nil
}

func (s *Service) rows(ctx context.Context) ([]Row, error) {
	q, err := s.st.DB.QueryContext(ctx, `SELECT id, name, host, port, username, host_key, direct, addrs, created_at FROM servers ORDER BY created_at`)
	if err != nil {
		return nil, err
	}
	defer q.Close()
	var out []Row
	for q.Next() {
		var r Row
		var addrs string
		if err := q.Scan(&r.ID, &r.Name, &r.Host, &r.Port, &r.User, &r.HostKey, &r.Direct, &addrs, &r.CreatedAt); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(addrs), &r.Addrs); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, q.Err()
}

func (r Row) target() target { return target{r.Host, r.Port, r.User, r.HostKey} }

// add makes a server usable.
func (s *Service) add(r Row) *server {
	v := &server{row: r, cpu: -1, wake: make(chan struct{}, 1), barred: make(chan struct{}, 1)}
	v.link = newLink(r.target(), v.name, s.key)
	s.mu.Lock()
	v.link.turn = s.turn
	s.mu.Unlock()
	v.drv = runtime.NewDocker(runtime.DockerOptions{
		Dir: filepath.Join(s.o.DataDir, "servers", r.ID), Logins: s.o.Logins,
		Dial: v.link.dialEngine, Panel: s.o.Local.PanelName, Forward: v.link.forward, Socket: v.link.engineSocket, Look: v.link.lookFolder,
	})
	v.front = v.drv
	s.o.Drivers.Set(core.Place(core.DriverDocker, r.ID), v.drv)
	s.o.Drivers.Set(core.Place(core.DriverCompose, r.ID), runtime.NewCompose(runtime.ComposeOptions{Docker: v.drv, Dir: filepath.Join(s.o.DataDir, "compose"), Store: s.st}))
	s.mu.Lock()
	defer s.mu.Unlock()
	s.all[r.ID] = v
	s.begin(v)
	return v
}

// begin looks after a server from now on, when Run works already. s.mu is held.
func (s *Service) begin(v *server) {
	if s.run == nil || s.run.Err() != nil {
		return
	}
	ctx, cancel := context.WithCancel(s.run)
	v.stop, v.running = cancel, ctx
	s.wg.Go(func() { s.tend(ctx, v) })
}

// Run looks after all servers until ctx ends.
func (s *Service) Run(ctx context.Context) {
	s.mu.Lock()
	s.run = ctx
	for _, v := range s.all {
		s.begin(v)
	}
	s.mu.Unlock()
	<-ctx.Done()
	s.mu.Lock() // whoever starts something holds it and looks at ctx, so nothing new begins after this
	s.mu.Unlock()
	s.wg.Wait()
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, v := range s.all {
		v.link.close()
	}
}

func (v *server) name() string {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.row.Name
}

func (v *server) poke() {
	select {
	case v.wake <- struct{}{}:
	default:
	}
}

func (s *Service) get(id string) *server {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.all[id]
}

// list returns the servers in the order in which they were added.
func (s *Service) list() []*server {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]*server, 0, len(s.all))
	for _, v := range s.all {
		out = append(out, v)
	}
	slices.SortFunc(out, func(a, b *server) int { return strings.Compare(order(a), order(b)) })
	return out
}

func order(v *server) string {
	v.mu.Lock()
	defer v.mu.Unlock()
	return time.UnixMilli(v.row.CreatedAt).UTC().Format(time.RFC3339Nano) + v.row.ID
}

// tend checks one server again and again and hands it its routes.
func (s *Service) tend(ctx context.Context, v *server) {
	for {
		s.check(ctx, v)
		if ctx.Err() != nil {
			return
		}
		s.upkeep(ctx, v)
		s.publish(ctx, v)
		s.tell(ctx, v)
		s.observe(ctx, v)
		wait := restTime
		s.mu.Lock()
		if time.Since(s.looked) < watching {
			wait = watchTime
		}
		s.mu.Unlock()
		s.rest(ctx, v, wait)
		if ctx.Err() != nil {
			return
		}
	}
}

// check asks a server how it is.
func (s *Service) check(ctx context.Context, v *server) {
	f, err := v.link.probe(ctx)
	var engine core.DriverStatus
	if err == nil && v.link.behind(f) {
		if err := v.link.claim(ctx); err != nil {
			slog.Warn("the server does not remember that this panel looks after it", "err", err)
		}
	}
	if err == nil {
		if f.socket == "" {
			engine = core.DriverStatus{Name: core.DriverDocker, Engine: "Docker", Problem: f.noEngine(v.name()).Message}
		} else {
			v.link.learned(f.socket)
			engine = v.drv.Status(ctx)
		}
	}
	if ctx.Err() != nil {
		return
	}
	now := core.Now()
	v.mu.Lock()
	v.checked = now
	var tell *core.Event
	if err != nil {
		v.online, v.problem = false, message(err)
		v.missed++
		if v.missed == missedMax && !v.told {
			v.told = true
			tell = &core.Event{Kind: core.EventServerDown, Severity: core.SeverityCritical, Link: "/servers", Key: v.row.ID,
				Title: core.Tf("The server %s cannot be reached", "%s sunucusuna ulaşılamıyor", v.row.Name), Body: v.problem}
		}
	} else {
		if v.told {
			tell = &core.Event{Kind: core.EventServerUp, Severity: core.SeverityInfo, Link: "/servers", Key: v.row.ID,
				Title: core.Tf("The server %s is back", "%s sunucusu yeniden erişilebilir", v.row.Name),
				Body:  core.T("The panel reaches it again.", "Panel sunucuya yeniden ulaşıyor.")}
		}
		v.cpu = -1
		if old := v.facts; f.cpuAll > old.cpuAll && old.cpuAll > 0 && f.cpuBusy >= old.cpuBusy {
			v.cpu = 100 * float64(f.cpuBusy-old.cpuBusy) / float64(f.cpuAll-old.cpuAll)
		}
		v.online, v.problem, v.missed, v.told, v.facts, v.engine = true, core.Text{}, 0, false, f, engine
		v.points = append(v.points, point{now, v.cpu, f.memUsed})
		v.points = v.points[max(0, len(v.points)-keepPoints):]
	}
	row := v.row
	v.mu.Unlock()
	if tell != nil && s.o.Notify != nil {
		s.o.Notify.Notify(ctx, *tell)
	}
	if err == nil {
		s.learnAddresses(ctx, v, row, f.addrs)
	}
}

func message(err error) core.Text {
	var e *core.Error
	if errors.As(err, &e) {
		return e.Message
	}
	slog.Warn("server not checked", "err", err)
	return core.T("The server gave an answer we do not understand.", "Sunucu anlaşılmayan bir yanıt verdi.")
}

// learnAddresses finds out where the visitors of a server have to go: the address the panel uses, when it is a public
// one, and what the server itself knows.
func (s *Service) learnAddresses(ctx context.Context, v *server, row Row, own []string) {
	var found []string
	if ip, err := netip.ParseAddr(row.Host); err == nil {
		if public(ip) {
			found = append(found, ip.String())
		}
	} else {
		lctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		ips, _ := net.DefaultResolver.LookupNetIP(lctx, "ip", row.Host)
		cancel()
		for _, ip := range ips {
			if ip = ip.Unmap(); public(ip) {
				found = append(found, ip.String())
			}
		}
	}
	for _, a := range own {
		if !slices.Contains(found, a) {
			found = append(found, a)
		}
	}
	if len(found) == 0 || slices.Equal(found, row.Addrs) {
		return
	}
	raw, _ := json.Marshal(found)
	if _, err := s.st.DB.ExecContext(ctx, `UPDATE servers SET addrs=? WHERE id=?`, string(raw), row.ID); err != nil {
		slog.Warn("addresses of a server not saved", "err", err)
		return
	}
	v.mu.Lock()
	v.row.Addrs = found
	v.mu.Unlock()
}

// key returns the panel's own key and makes it the first time.
func (s *Service) key() (ssh.Signer, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.signer != nil {
		return s.signer, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	raw, err := s.st.SecretSetting(ctx, settingKey)
	if err != nil {
		return nil, err
	}
	if raw == "" {
		_, private, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			return nil, err
		}
		block, err := ssh.MarshalPrivateKey(private, "gocker")
		if err != nil {
			return nil, err
		}
		raw = string(pem.EncodeToMemory(block))
		if err := s.st.SetSecretSetting(ctx, settingKey, raw); err != nil {
			return nil, err
		}
	}
	s.signer, err = ssh.ParsePrivateKey([]byte(raw))
	return s.signer, err
}

// publicKey is the line for authorized_keys.
func (s *Service) publicKey() (string, error) {
	k, err := s.key()
	if err != nil {
		return "", err
	}
	return string(bytes.TrimSpace(ssh.MarshalAuthorizedKey(k.PublicKey()))) + " gocker", nil
}

// Name implements core.Fronts.
func (s *Service) Name(id string) string {
	if v := s.get(id); v != nil {
		return v.name()
	}
	return ""
}

// Machine tells how a server was doing at the last look. ok is false when it did not answer then.
func (s *Service) Machine(id string) (m core.MachineState, ok bool) {
	v := s.get(id)
	if v == nil {
		return m, false
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	if !v.online {
		return m, false
	}
	return v.stateLocked(), true
}

// Machines tells it for every server. Of one that does not answer only the name and the cores are known.
func (s *Service) Machines() []core.MachineState {
	var out []core.MachineState
	for _, v := range s.list() {
		v.mu.Lock()
		m := core.MachineState{ID: v.row.ID, Name: v.row.Name, Cores: v.facts.cores, CPU: -1, Load: -1}
		if v.online {
			m = v.stateLocked()
		}
		v.mu.Unlock()
		out = append(out, m)
	}
	return out
}

func (v *server) stateLocked() core.MachineState {
	f := v.facts
	m := core.MachineState{ID: v.row.ID, Name: v.row.Name, System: f.os, Cores: f.cores, Uptime: time.Duration(f.uptime) * time.Second, CPU: v.cpu, Load: f.load, DiskUsed: f.diskUsed, DiskTotal: f.diskTotal}
	if f.memKnown {
		m.MemUsed, m.MemTotal = f.memUsed, f.memTotal
	}
	return m
}

// Direct implements core.Fronts.
func (s *Service) Direct(id string) bool {
	v := s.get(id)
	if v == nil {
		return false
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.row.Direct
}

// Addresses implements core.Fronts.
func (s *Service) Addresses(id string) []string {
	v := s.get(id)
	if v == nil {
		return nil
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	return slices.Clone(v.row.Addrs)
}

// forget ends everything about a server.
func (s *Service) forget(v *server) {
	s.mu.Lock()
	id := v.row.ID
	delete(s.all, id)
	delete(s.banks, id)
	stop := v.stop
	s.mu.Unlock()
	s.o.Drivers.Drop(core.Place(core.DriverDocker, id))
	s.o.Drivers.Drop(core.Place(core.DriverCompose, id))
	if stop != nil {
		stop()
	}
	v.link.close()
	if err := os.RemoveAll(filepath.Join(s.o.DataDir, "servers", id)); err != nil {
		slog.Warn("notes about a server not removed", "err", err)
	}
}

// quietShell starts the account's own shell as a login does, but without what a server says to everybody who signs in.
// On Ubuntu that is a whole screen, which would push our own summary out of sight, and its "last login" is always us.
// Not every shell knows -l; one that does not is started without it.
const quietShell = `exec sh -c 's=${SHELL:-/bin/sh}; case "${s##*/}" in bash|zsh|fish) ;; *) "$s" -l -c : </dev/null >/dev/null 2>&1 || exec "$s";; esac; exec "$s" -l'`

// Shell opens a terminal on a server. The account's own shell runs there.
func (s *Service) Shell(ctx context.Context, id string, spec core.ExecSpec) (int, error) {
	v := s.get(id)
	if v == nil {
		return -1, errGone
	}
	c, err := v.link.connect(ctx)
	if err != nil {
		return -1, err
	}
	se, err := c.NewSession()
	if err != nil {
		return -1, explain(err, v.name(), v.link.target())
	}
	defer se.Close()
	defer context.AfterFunc(ctx, func() { _ = se.Close() })()
	if err := se.RequestPty("xterm-256color", int(spec.Size.Rows), int(spec.Size.Cols), ssh.TerminalModes{}); err != nil {
		return -1, explain(err, v.name(), v.link.target())
	}
	in, err := se.StdinPipe() // not Stdin: the session would wait for its end
	if err != nil {
		return -1, err
	}
	se.Stdout, se.Stderr = spec.Stdout, spec.Stdout
	if err := se.Start(quietShell); err != nil {
		return -1, explain(err, v.name(), v.link.target())
	}
	over := make(chan struct{})
	defer close(over)
	go func() {
		buf := make([]byte, 4<<10)
		for {
			n, err := spec.Stdin.Read(buf)
			if n > 0 {
				if _, werr := in.Write(buf[:n]); werr != nil {
					return
				}
			}
			if err != nil {
				_ = in.Close()
				return
			}
		}
	}()
	go func() {
		for {
			select {
			case size, ok := <-spec.Resize:
				if !ok {
					return
				}
				_ = se.WindowChange(int(size.Rows), int(size.Cols))
			case <-over:
				return
			}
		}
	}()
	err = se.Wait()
	var ended *ssh.ExitError
	switch {
	case ctx.Err() != nil:
		return -1, context.Cause(ctx)
	case errors.As(err, &ended):
		return ended.ExitStatus(), nil
	case err != nil:
		return -1, offline("server_away", core.T("The connection to the server broke off.", "Sunucuyla bağlantı koptu.")).With(err)
	}
	return 0, nil
}
