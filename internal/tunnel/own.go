package tunnel

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/httpx"
	"github.com/boracomet/gocker/internal/lazyre"
)

// A server can have a tunnel of its own beside the doors: WireGuard runs there, and devices reach it without this
// machine. Every device that may use the doors is in it. Where Gocker is an administrator it keeps the settings there
// up to date, elsewhere it leaves a script for a person.

const (
	ownTime  = 15 * time.Minute // installing WireGuard may take a while
	lookTime = 5 * time.Second
	handTime = time.Minute // for leaving or removing something there while a person waits
	ownAgain = time.Minute // until the next try; it doubles every time
	ownRest  = time.Hour
)

type ownTunnel struct {
	serverID  string
	endpoint  string
	port      int
	publicKey string // "" until it was set up
	applied   string // the fingerprint of the settings the server has
	address   netip.Addr
}

var serverID = lazyre.New(`^[A-Za-z0-9_]{1,64}$`)

// word stands for this tunnel in what a device knows. It is another one when the device needs a new code.
func (o ownTunnel) word() string {
	return o.serverID + ":" + fingerprint(fmt.Sprintf("%s %s %d %s", o.publicKey, o.endpoint, o.port, o.address))
}

// owns are the tunnels of servers that are in the list, checked again before they become part of a file or a script.
func (s *Service) owns(ctx context.Context, network netip.Prefix) ([]ownTunnel, error) {
	places, err := s.places(ctx)
	if err != nil {
		return nil, err
	}
	rows, err := s.o.Store.DB.QueryContext(ctx, `SELECT server_id, endpoint, port, public_key, applied FROM tunnel_own ORDER BY server_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	block, _ := ownBlock(network)
	ids := s.machineIDs()
	var out []ownTunnel
	for rows.Next() {
		var o ownTunnel
		if err := rows.Scan(&o.serverID, &o.endpoint, &o.port, &o.publicKey, &o.applied); err != nil {
			return nil, err
		}
		place := places[o.serverID]
		if o.serverID == "" || place == 0 || !block.IsValid() || !slices.Contains(ids, o.serverID) {
			continue
		}
		endpoint, ok := parseEndpoint(o.endpoint)
		if !ok || !serverID.MatchString(o.serverID) || place < 0 || place > maxPlaces || o.port < 1 || o.port > maxPort || o.publicKey != "" && !validKey(o.publicKey) {
			return nil, fmt.Errorf("the stored tunnel of the server %q is damaged", o.serverID)
		}
		o.endpoint, o.address = endpoint, placeAddr(block, place)
		out = append(out, o)
	}
	return out, rows.Err()
}

// readyOwns are those a device can use.
func (s *Service) readyOwns(ctx context.Context, t tunnelSettings) ([]ownTunnel, error) {
	network, err := netip.ParsePrefix(t.Network)
	if err != nil {
		return nil, err
	}
	all, err := s.owns(ctx, network)
	return slices.DeleteFunc(all, func(o ownTunnel) bool { return o.publicKey == "" }), err
}

func (s *Service) hasOwn(ctx context.Context) bool {
	var one int
	return s.o.Store.DB.QueryRowContext(ctx, `SELECT 1 FROM tunnel_own LIMIT 1`).Scan(&one) == nil
}

// OnServer tells that a server cannot be taken out of the list, because it has a tunnel that nobody would end.
func (s *Service) OnServer(ctx context.Context, id string) error {
	var n int
	err := s.o.Store.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM tunnel_own WHERE server_id = ?`, id).Scan(&n)
	if err == nil && n > 0 {
		return errOwnThere
	}
	return err
}

// ownWant is what a server should have: the settings behind the private key.
func ownWant(o ownTunnel, all []serverPeer) (settings, mark string, peers []serverPeer, err error) {
	for _, p := range all {
		if !p.servers {
			continue
		}
		if p.preshared, err = pairKey(p.preshared, o.serverID); err != nil {
			return "", "", nil, err
		}
		peers = append(peers, p)
	}
	settings = ownFile(o.address, o.port, peers)
	return settings, fingerprint(settings), peers, nil
}

// ownCare is what this process knows about the tunnel of a server.
type ownCare struct {
	busy    bool
	out     *ownOutput // of the last try
	problem core.Text  // why it failed
	wait    time.Duration
	again   time.Time
	tried   string // the fingerprint that failed; other settings do not wait
	placed  string // the fingerprint of the script that waits there for a person

	seen bool // the server answered when somebody last asked
	up   bool
}

type ownOutput struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (o *ownOutput) Write(p []byte) (int, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.b.Write(p)
	if over := o.b.Len() - 64<<10; over > 0 {
		o.b.Next(over)
	}
	return len(p), nil
}

func (o *ownOutput) String() string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return strings.ToValidUTF8(o.b.String(), "")
}

// care changes or reads what is known about a server.
func (s *Service) care(id string, f func(c *ownCare)) {
	s.caresMu.Lock()
	defer s.caresMu.Unlock()
	c := s.cares[id]
	if c == nil {
		c = &ownCare{}
		s.cares[id] = c
	}
	f(c)
}

// take lets one piece of work at a time go on for a server.
func (s *Service) take(id string) (ok bool) {
	s.care(id, func(c *ownCare) { ok, c.busy = !c.busy, true })
	return ok
}

// account tells whether the panel can reach a server now, and whether it is an administrator there.
func (s *Service) account(id string) (online, root bool) {
	_, online = s.Machines.Machine(id)
	system, root := s.Machines.Account(id)
	return online, root && system == "Linux"
}

// tendOwns brings the servers up to date that are not. It returns when to look again, 0 when nobody waits.
func (s *Service) tendOwns(ctx context.Context) time.Duration {
	if s.Machines == nil || !s.hasOwn(ctx) {
		return 0
	}
	network := s.inside.Load().network
	owns, err := s.owns(ctx, network)
	var peers []serverPeer
	if err == nil && len(owns) > 0 {
		peers, err = s.serverPeers(ctx, network)
	}
	if err != nil {
		if ctx.Err() == nil {
			slog.Error("the tunnels of the servers were not looked at", "err", err)
		}
		return ownRest
	}
	var next time.Duration
	for _, o := range owns {
		_, mark, _, err := ownWant(o, peers)
		if err != nil {
			slog.Error("the tunnel of a server was not looked at", "server", o.serverID, "err", err)
			continue
		}
		online, root := s.account(o.serverID)
		wait := time.Duration(0)
		s.care(o.serverID, func(c *ownCare) {
			if mark != o.applied && !c.busy && (root || c.placed != mark) {
				if c.tried == mark {
					wait = max(time.Until(c.again), 0)
				}
			} else {
				wait = -1
			}
		})
		switch {
		case wait < 0:
			continue
		case !online:
			wait = ownAgain
		case wait == 0:
			s.beginOwn(o.serverID)
			continue // it wakes us when it ends
		}
		if next == 0 || wait < next {
			next = wait
		}
	}
	return next
}

// beginOwn works on a server in the background.
func (s *Service) beginOwn(id string) bool {
	b := &s.lobby
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.run == nil || b.run.Err() != nil || !s.take(id) {
		return false
	}
	ctx := b.run
	b.wg.Go(func() {
		ctx, cancel := context.WithTimeout(ctx, ownTime)
		defer cancel()
		s.applyOwn(ctx, id)
		s.wakeDoors()
	})
	return true
}

func (s *Service) wakeDoors() {
	select {
	case s.doorsWake <- struct{}{}:
	default:
	}
}

// applyOwn gives a server its settings, or leaves the script there for a person. The caller took the server.
func (s *Service) applyOwn(ctx context.Context, id string) {
	var done string
	_, root := s.account(id)
	out := &ownOutput{}
	s.care(id, func(c *ownCare) { c.out = out })
	o, script, mark, err := s.ownScript(ctx, id)
	switch {
	case err != nil:
	case !root:
		if err = s.Machines.Script(ctx, id, putFile(id, script), out); err == nil {
			done = mark
		}
	default:
		if err = s.Machines.Script(ctx, id, asRoot(script), out); err == nil {
			err = s.learnOwn(ctx, o, ownAnswer(out.String(), "gocker-"))
		}
	}
	if err != nil && ctx.Err() == nil {
		slog.Warn("the tunnel of a server was not brought up to date", "server", id, "err", err)
	}
	s.care(id, func(c *ownCare) {
		c.busy = false
		if err == nil {
			c.problem, c.wait, c.again, c.placed = core.Text{}, 0, time.Time{}, done
			if root {
				c.seen, c.up = true, true
			}
			return
		}
		c.problem = ownProblem(ownAnswer(out.String(), "gocker-")["problem"], o.port, err)
		c.wait = min(max(2*c.wait, ownAgain), ownRest)
		c.again, c.tried = time.Now().Add(c.wait), mark
	})
}

// ownScript is the script for a server with everything in it as it is now.
func (s *Service) ownScript(ctx context.Context, id string) (o ownTunnel, script, mark string, err error) {
	network := s.inside.Load().network
	owns, err := s.owns(ctx, network)
	if err != nil {
		return o, "", "", err
	}
	i := slices.IndexFunc(owns, func(o ownTunnel) bool { return o.serverID == id })
	if i < 0 {
		return o, "", "", core.ErrNotFound
	}
	peers, err := s.serverPeers(ctx, network)
	if err != nil {
		return o, "", "", err
	}
	o = owns[i]
	settings, mark, peers, err := ownWant(o, peers)
	return o, ownScript(id, mark, settings, serverAddr(network), o, peers), mark, err
}

// learnOwn stores what a server said about its tunnel.
func (s *Service) learnOwn(ctx context.Context, o ownTunnel, said map[string]string) error {
	key, mark := said["key"], said["mark"]
	if !validKey(key) {
		return errors.New("the server did not tell its key")
	}
	if len(mark) > 64 {
		mark = ""
	}
	if mark == "" { // it was not set up to the end, so no device can use the key yet
		key = o.publicKey
	}
	if key == o.publicKey && mark == o.applied {
		return nil
	}
	_, err := s.o.Store.DB.ExecContext(ctx, `UPDATE tunnel_own SET public_key = ?, applied = ? WHERE server_id = ?`, key, mark, o.serverID)
	return err
}

// lookAtOwns asks the servers how their tunnels are. Somebody has the page open.
func (s *Service) lookAtOwns(ctx context.Context) error {
	if s.Machines == nil || !s.hasOwn(ctx) {
		return nil
	}
	owns, err := s.owns(ctx, s.inside.Load().network)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, lookTime)
	defer cancel()
	var wg sync.WaitGroup
	for _, o := range owns {
		online, _ := s.account(o.serverID)
		var busy bool
		s.care(o.serverID, func(c *ownCare) { busy = c.busy })
		if !online || busy {
			continue
		}
		wg.Go(func() {
			out := &ownOutput{}
			if err := s.Machines.Script(ctx, o.serverID, ownLook(o.serverID), out); err != nil {
				s.care(o.serverID, func(c *ownCare) { c.seen = false })
				return
			}
			said := ownAnswer(out.String(), "")
			mine := said["owner"] == o.serverID
			var busy bool
			s.care(o.serverID, func(c *ownCare) {
				if busy = c.busy; !busy {
					c.seen, c.up = true, mine && said["up"] == "1"
					if said["waits"] == "" { // the script ran and removed itself
						c.placed = ""
					}
				}
			})
			if mine && !busy {
				if err := s.learnOwn(ctx, o, said); err != nil && ctx.Err() == nil {
					slog.Warn("the answer of a server about its tunnel was not stored", "server", o.serverID, "err", err)
				}
			}
		})
	}
	wg.Wait()
	s.wakeDoors() // one may have older settings than we thought
	return nil
}

const (
	ownRunning  = "running"
	ownWorking  = "working"
	ownOutdated = "outdated"
	ownUnknown  = "unknown"
	ownFailed   = "failed"
)

type ownView struct {
	On       bool      `json:"on"`
	Address  string    `json:"address"`
	Endpoint string    `json:"endpoint"` // a suggestion while it is off
	Port     int       `json:"port"`
	SSH      int       `json:"ssh"`   // the port of its SSH server
	State    string    `json:"state"` // "" while it is off
	Problem  core.Text `json:"problem"`
	Output   string    `json:"output"`
	Command  string    `json:"command"` // for a person, when Gocker may not do it there
}

// ownViews shows the tunnel of every server, also of those that have none yet.
func (s *Service) ownViews(ctx context.Context, network netip.Prefix) (map[string]*ownView, []ownTunnel, error) {
	views := map[string]*ownView{}
	for _, id := range s.machineIDs()[1:] {
		host, ssh := s.Machines.Host(id)
		host, _ = parseEndpoint(host)
		views[id] = &ownView{Endpoint: host, Port: defaultPort, SSH: ssh}
	}
	owns, err := s.owns(ctx, network)
	if err != nil || len(owns) == 0 {
		return views, nil, err
	}
	peers, err := s.serverPeers(ctx, network)
	if err != nil {
		return nil, nil, err
	}
	for _, o := range owns {
		_, mark, _, err := ownWant(o, peers)
		if err != nil {
			return nil, nil, err
		}
		v := s.ownView(o, mark)
		v.SSH, views[o.serverID] = views[o.serverID].SSH, v
	}
	return views, owns, nil
}

func (s *Service) ownView(o ownTunnel, want string) *ownView {
	online, root := s.account(o.serverID)
	v := &ownView{On: true, Address: o.address.String(), Endpoint: o.endpoint, Port: o.port}
	s.care(o.serverID, func(c *ownCare) {
		if c.out != nil {
			v.Output = c.out.String()
		}
		seen := online && c.seen
		if !root && c.placed != "" && (o.applied != want || seen && !c.up) {
			v.Command = `sudo sh ` + ownFileAt(o.serverID)
		}
		switch {
		case c.busy && root:
			v.State = ownWorking
		case !c.problem.IsZero():
			v.State, v.Problem = ownFailed, c.problem
			if o.publicKey != "" && o.applied != want {
				v.Problem = core.Join(" ", c.problem, textOwnOutdated)
			}
		case o.publicKey == "" && v.Command != "":
			v.State, v.Problem = ownUnknown, textOwnWaits
		case o.publicKey == "":
			v.State, v.Problem = ownUnknown, textOwnNotYet
		case seen && !c.up:
			v.State, v.Problem = ownFailed, textOwnStopped
		case o.applied != want:
			v.State, v.Problem = ownOutdated, textOwnOutdated
		case !seen:
			v.State, v.Problem = ownUnknown, textOwnUnseen
		default:
			v.State = ownRunning
		}
	})
	return v
}

// needsCode reports whether a device cannot use every tunnel it may.
func needsCode(p peer, owns []ownTunnel) bool {
	knows := strings.Fields(p.knows)
	return p.Servers && slices.ContainsFunc(owns, func(o ownTunnel) bool { return o.publicKey != "" && !slices.Contains(knows, o.word()) })
}

// tellOwnSteps is for servers where a person has to bring the devices up to date.
func (s *Service) tellOwnSteps(ctx context.Context, concerned bool) []Step {
	if !concerned || s.Machines == nil {
		return nil
	}
	owns, err := s.owns(ctx, s.inside.Load().network)
	if err != nil {
		return nil // the page of the servers tells it
	}
	var commands []Command
	for _, o := range owns {
		if _, root := s.account(o.serverID); !root {
			on := core.Tf("On the server %[1]s", "%[1]s sunucusunda", s.Machines.Name(o.serverID))
			commands = append(commands, Command{Label: on, Command: `sudo sh ` + ownFileAt(o.serverID), OS: osLinux})
		}
	}
	if len(commands) == 0 {
		return nil
	}
	return []Step{step(core.T("Tell the servers with a tunnel of their own", "Kendi tüneli olan sunuculara bildirin"), core.T(
		"The panel is not an administrator there. Sign in on each of these servers and run its line. Until then the server does not know about this change.",
		"Panel orada yönetici değil. Bu sunucuların her birinde oturum açıp kendi satırını çalıştırın. O zamana kadar sunucu bu değişikliği bilmez."), commands...)}
}

func (s *Service) startOwn(c *gin.Context) {
	var in struct {
		Endpoint string `json:"endpoint"`
		Port     int    `json:"port"`
	}
	if !httpx.Bind(c, &in) {
		return
	}
	id := c.Param("id")
	if err := s.saveOwn(c, id, in.Endpoint, in.Port); err != nil {
		httpx.Fail(c, err)
		return
	}
	ctx, link := c.Request.Context(), ""
	if _, root := s.account(id); root {
		s.beginOwn(id)
	} else if s.take(id) { // the line for the person is worth nothing before the file is there
		work, cancel := context.WithTimeout(context.WithoutCancel(ctx), handTime)
		s.applyOwn(work, id)
		cancel()
		link = pageLink(c, "/servers/"+id+"/terminal")
	}
	views, _, err := s.ownViews(ctx, s.inside.Load().network)
	if err == nil && views[id] == nil {
		err = core.ErrNotFound
	}
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, gin.H{"item": views[id], "command": views[id].Command, "link": link})
}

func (s *Service) saveOwn(c *gin.Context, id, endpoint string, port int) error {
	ctx := c.Request.Context()
	if err := s.canHaveDoors(ctx); err != nil {
		return err
	}
	if id == "" || !serverID.MatchString(id) || !slices.Contains(s.machineIDs(), id) {
		return core.ErrNotFound
	}
	if system, _ := s.Machines.Account(id); system != "" && system != "Linux" {
		return errOwnLinux
	}
	if online, _ := s.account(id); !online {
		return errOwnAway
	}
	host, _ := s.Machines.Host(id)
	endpoint = cmp.Or(strings.TrimSpace(endpoint), host)
	at, ok := parseEndpoint(endpoint)
	if !ok {
		return orSpelling(endpoint, errEndpoint)
	}
	if ip, err := netip.ParseAddr(at); err == nil && s.inside.Load().network.Contains(ip) {
		return errEndpoint
	}
	if port = cmp.Or(port, defaultPort); port < 1 || port > maxPort {
		return errPort
	}

	s.lobby.look.Lock()
	defer s.lobby.look.Unlock()
	if err := s.reconcile(ctx); err != nil {
		return err
	}
	places, err := s.places(ctx)
	if err != nil {
		return err
	}
	if places[id] == 0 {
		return errTooManyServers
	}
	var busy bool
	s.care(id, func(c *ownCare) { busy = c.busy })
	if busy {
		return errOwnBusy
	}
	// Without what was applied before, the script runs in any case.
	if _, err := s.o.Store.DB.ExecContext(ctx, `INSERT INTO tunnel_own (server_id, endpoint, port) VALUES (?,?,?) ON CONFLICT (server_id) DO UPDATE SET endpoint = excluded.endpoint, port = excluded.port, applied = ''`, id, at, port); err != nil {
		return err
	}
	s.care(id, func(c *ownCare) { c.problem, c.out, c.wait, c.again, c.placed = core.Text{}, nil, 0, time.Time{}, "" })
	s.o.Audit.Record(ctx, httpx.User(c), "tunnel.own.start", "server", id, map[string]any{"name": s.Machines.Name(id), "endpoint": at, "port": port})
	return nil
}

// endOwn takes the tunnel of a server away. When the panel cannot do it there, the answer has the line for a person.
func (s *Service) endOwn(c *gin.Context) {
	ctx, id := context.WithoutCancel(c.Request.Context()), c.Param("id")
	if err := s.OnServer(ctx, id); err == nil {
		httpx.Fail(c, core.ErrNotFound)
		return
	} else if !errors.Is(err, errOwnThere) {
		httpx.Fail(c, err)
		return
	}
	if !serverID.MatchString(id) { // it becomes part of a line for an administrator
		httpx.Fail(c, core.ErrNotFound)
		return
	}
	if !s.take(id) {
		httpx.Fail(c, errOwnBusy)
		return
	}
	defer s.care(id, func(c *ownCare) { *c = ownCare{} })
	name := id
	if s.Machines != nil {
		name = cmp.Or(s.Machines.Name(id), id)
	}
	command, note := s.takeDown(ctx, id)
	if _, err := s.o.Store.DB.ExecContext(ctx, `DELETE FROM tunnel_own WHERE server_id = ?`, id); err != nil {
		httpx.Fail(c, err)
		return
	}
	s.o.Audit.Record(ctx, httpx.User(c), "tunnel.own.end", "server", id, map[string]any{"name": name, "done": command == ""})
	httpx.OK(c, gin.H{"command": command, "note": note})
}

func (s *Service) takeDown(ctx context.Context, id string) (command string, note core.Text) {
	line := "sudo " + endLine(id)
	if s.Machines == nil || !slices.Contains(s.machineIDs(), id) {
		return line, textOwnLeft
	}
	if s.Machines.User(id) == "root" { // small systems have no sudo
		line = endLine(id)
	}
	ctx, cancel := context.WithTimeout(ctx, handTime)
	defer cancel()
	online, root := s.account(id)
	if online && !root {
		_ = s.Machines.Script(ctx, id, "rm -f "+ownFileAt(id), &ownOutput{}) // it holds keys
	}
	if !online || !root {
		return line, textOwnLeft
	}
	if err := s.Machines.Script(ctx, id, asRoot(endScript(id)), &ownOutput{}); err != nil {
		slog.Warn("the tunnel of a server was not ended there", "server", id, "err", err)
		return line, textOwnLeft
	}
	return "", core.Text{}
}

var (
	textOwnWaits    = core.T("Run the line below on the server as an administrator. Then press \"Check again\".", "Aşağıdaki satırı sunucuda yönetici olarak çalıştırın. Sonra \"Yeniden denetle\" düğmesine basın.")
	textOwnNotYet   = core.T("It is not set up on the server yet.", "Sunucuda henüz kurulmadı.")
	textOwnOutdated = core.T("This server does not know the newest devices yet. A device that you removed can still connect to it.", "Bu sunucu en yeni cihazları henüz bilmiyor. Kaldırdığınız bir cihaz ona hâlâ bağlanabilir.")
	textOwnStopped  = core.T("The tunnel does not run on the server at the moment. Set it up again.", "Tünel şu anda sunucuda çalışmıyor. Yeniden kurun.")
	textOwnUnseen   = core.T("The panel cannot ask this server at the moment, so nobody knows whether its tunnel runs.", "Panel bu sunucuya şu anda soramıyor, bu yüzden tünelin çalışıp çalışmadığı bilinmiyor.")
	textOwnLeft     = core.T("The panel could not end the tunnel on the server itself. Until somebody runs this line there as an administrator, the devices can still connect to it.", "Panel tüneli sunucunun kendisinde kaldıramadı. Biri bu satırı orada yönetici olarak çalıştırana kadar cihazlar ona hâlâ bağlanabilir.")
)

// ownProblem is the sentence for what the script said, or for why it did not run.
func ownProblem(what string, port int, err error) core.Text {
	switch what {
	case "system":
		return errOwnLinux.Message
	case "other":
		return core.T("Another Gocker panel made a tunnel on this server, or there are settings named wg-gocker already. End that tunnel first.", "Bu sunucuda başka bir Gocker paneli tünel kurmuş ya da wg-gocker adlı ayarlar zaten var. Önce o tüneli kaldırın.")
	case "panel":
		return core.T("The tunnel of the panel itself runs on this server, so it cannot have a second one. Your devices reach it already.", "Panelin kendi tüneli bu sunucuda çalışıyor, bu yüzden ikincisi kurulamaz. Cihazlarınız ona zaten ulaşıyor.")
	case "init":
		return core.T("This server starts its programs in a way Gocker does not know. It needs systemd or OpenRC.", "Bu sunucu programlarını Gocker'ın bilmediği bir yolla başlatıyor. systemd ya da OpenRC gerekiyor.")
	case "install":
		return core.T("WireGuard could not be installed there. Install it by hand as shown on wireguard.com/install, then try again.", "WireGuard orada kurulamadı. wireguard.com/install sayfasında gösterildiği gibi elle kurun, sonra yeniden deneyin.")
	case "port":
		return core.Tf("Another program on the server already uses UDP port %[1]s. Choose another one, for example 51821.", "Sunucudaki başka bir program UDP %[1]s portunu zaten kullanıyor. Başka bir port seçin, örneğin 51821.", strconv.Itoa(port))
	case "start":
		return core.T("WireGuard did not start on the server. Some rented servers do not allow it. The output below says more.", "WireGuard sunucuda başlamadı. Bazı kiralık sunucular buna izin vermez. Aşağıdaki çıktı daha fazlasını söyler.")
	}
	var told *core.Error
	if errors.As(err, &told) {
		return told.Message
	}
	return core.T("The tunnel could not be set up on the server. The output below says more.", "Tünel sunucuda kurulamadı. Aşağıdaki çıktı daha fazlasını söyler.")
}
