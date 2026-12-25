package servers

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/runtime"
)

const (
	dialTime  = 10 * time.Second
	pulseTime = 20 * time.Second // between two signs of life
	forgive   = 5 * time.Second  // for so long a failure is remembered, so that many callers do not each try
)

// link is the SSH connection to one server. It is made when somebody needs it and made again after it broke.
type link struct {
	name   func() string // what people call the server
	signer func() (ssh.Signer, error)
	via    func(ctx context.Context) (net.Conn, error) // the way to the server, nil = straight

	mu       sync.Mutex
	at       target
	client   *ssh.Client
	failure  error
	failedAt time.Time
	making   chan struct{} // holds one token
	socket   string        // of the engine there, once known
	doors    string        // the folder with the sockets of bridges there, once known
	entry    string        // where its SSH server answers, seen from there, once known
	ports    map[int]*forward
	closed   bool
	turn     int   // of this panel, see core.SettingTurn
	taken    error // another panel looks after the server

	files disk
}

// target is where a server is and how to know it again.
type target struct {
	Host    string
	Port    int
	User    string
	HostKey string // as in known_hosts: "ssh-ed25519 AAAA…"
}

func (t target) addr() string { return net.JoinHostPort(t.Host, strconv.Itoa(t.Port)) }

func newLink(t target, name func() string, signer func() (ssh.Signer, error)) *link {
	return &link{at: t, name: name, signer: signer, making: make(chan struct{}, 1), ports: map[int]*forward{}}
}

func offline(code string, why core.Text) *core.Error { return core.Unavailable(code, why) }

// hostKeyConfig makes a connection accept exactly one key.
func hostKeyConfig(line string) (ssh.HostKeyCallback, []string, error) {
	key, _, _, _, err := ssh.ParseAuthorizedKey([]byte(line))
	if err != nil {
		return nil, nil, err
	}
	algorithms := []string{key.Type()}
	if key.Type() == ssh.KeyAlgoRSA { // one kind of key, several ways to sign with it
		algorithms = []string{ssh.KeyAlgoRSASHA512, ssh.KeyAlgoRSASHA256}
	}
	return func(_ string, _ net.Addr, got ssh.PublicKey) error {
		if !bytes.Equal(got.Marshal(), key.Marshal()) {
			return errOtherKey
		}
		return nil
	}, algorithms, nil
}

var errOtherKey = errors.New("the server shows another key than before")

// open makes a connection. The time limit covers the greeting too: something else than SSH may listen there.
func open(ctx context.Context, t target, auth ...ssh.AuthMethod) (*ssh.Client, error) {
	check, algorithms, err := hostKeyConfig(t.HostKey)
	if err != nil {
		return nil, err
	}
	return openWith(ctx, t, check, algorithms, auth...)
}

func openWith(ctx context.Context, t target, check ssh.HostKeyCallback, algorithms []string, auth ...ssh.AuthMethod) (*ssh.Client, error) {
	ctx, cancel := context.WithTimeout(ctx, dialTime)
	defer cancel()
	conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", t.addr())
	if err != nil {
		return nil, err
	}
	return greet(ctx, conn, t, check, algorithms, auth...)
}

// greet begins SSH on a connection and closes it when that does not work.
func greet(ctx context.Context, conn net.Conn, t target, check ssh.HostKeyCallback, algorithms []string, auth ...ssh.AuthMethod) (*ssh.Client, error) {
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	c, chans, reqs, err := ssh.NewClientConn(conn, t.addr(), &ssh.ClientConfig{
		User: t.User, Auth: auth, HostKeyCallback: check, HostKeyAlgorithms: algorithms, ClientVersion: "SSH-2.0-Gocker",
	})
	if !stop() && err == nil {
		err = ctx.Err()
	}
	if err != nil {
		_ = conn.Close()
		return nil, err
	}
	return ssh.NewClient(c, chans, reqs), nil
}

// explain says in plain words why a server cannot be used.
func explain(err error, name string, t target) error {
	var told *core.Error
	if errors.As(err, &told) {
		return told
	}
	switch {
	case errors.Is(err, errOtherKey):
		return offline("server_changed", core.Tf(
			"The server %s identifies itself differently than when it was added. If you did not install it again, somebody may be in between: do not go on. Otherwise remove it here and add it again.",
			"%s sunucusu eklendiği zamankinden farklı bir kimlik gösteriyor. Sunucuyu yeniden kurmadıysanız araya biri girmiş olabilir: devam etmeyin. Kurduysanız buradan kaldırıp yeniden ekleyin.", name)).With(err)
	case strings.Contains(err.Error(), "unable to authenticate"):
		return offline("server_refused", core.Tf(
			"The server %s does not accept the panel's key for the account %s. Run the command from this page on the server.",
			"%s sunucusu %s hesabı için panelin anahtarını kabul etmiyor. Bu sayfadaki komutu sunucuda çalıştırın.", name, t.User)).With(err)
	}
	return offline("server_away", core.Tf(
		"The server %s cannot be reached at %s. Check that it is on, and that a firewall lets this machine in.",
		"%s sunucusuna %s adresinden ulaşılamıyor. Açık olduğunu ve güvenlik duvarının bu makineye izin verdiğini kontrol edin.", name, t.addr())).With(err)
}

// connect returns the connection and makes it when there is none.
func (l *link) connect(ctx context.Context) (*ssh.Client, error) {
	select {
	case l.making <- struct{}{}:
		defer func() { <-l.making }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	l.mu.Lock()
	c, t, failure, recent, closed := l.client, l.at, l.failure, time.Since(l.failedAt) < forgive, l.closed
	l.mu.Unlock()
	switch {
	case closed:
		return nil, errGone
	case c != nil:
		return c, nil
	case failure != nil && recent:
		return nil, failure
	}
	key, err := l.signer()
	if err != nil {
		return nil, err
	}
	if l.via != nil {
		c, err = l.openVia(ctx, t, ssh.PublicKeys(key))
	} else {
		c, err = open(ctx, t, ssh.PublicKeys(key))
	}
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		err = explain(err, l.name(), t)
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if err != nil {
		l.failure, l.failedAt = err, time.Now()
		return nil, err
	}
	if l.closed || l.at != t { // changed while we were on the way
		_ = c.Close()
		return nil, errGone
	}
	l.client, l.failure = c, nil
	go l.watch(c)
	return c, nil
}

// watch ends a connection that gives no sign of life: without this a server that vanished would be waited for
// for many minutes.
func (l *link) watch(c *ssh.Client) {
	over := make(chan struct{})
	go func() { _ = c.Wait(); close(over) }()
	tick := time.NewTicker(pulseTime)
	defer tick.Stop()
	for alive := true; alive; {
		select {
		case <-over:
			alive = false
		case <-tick.C:
			answer := make(chan error, 1)
			go func() { _, _, err := c.SendRequest("keepalive@openssh.com", true, nil); answer <- err }()
			select {
			case err := <-answer:
				alive = err == nil
			case <-time.After(dialTime):
				alive = false
			case <-over:
				alive = false
			}
		}
	}
	_ = c.Close()
	l.mu.Lock()
	if l.client == c {
		l.client = nil
	}
	l.mu.Unlock()
}

// reset forgets the connection and what was learned through it, for example after the address changed.
func (l *link) reset(t target) {
	l.mu.Lock()
	c := l.client
	l.at, l.client, l.failure, l.socket = t, nil, nil, ""
	l.doors, l.entry = "", ""
	l.mu.Unlock()
	if c != nil {
		_ = c.Close()
	}
}

func (l *link) close() {
	l.mu.Lock()
	l.closed = true
	c, ports := l.client, l.ports
	l.client, l.ports = nil, map[int]*forward{}
	l.mu.Unlock()
	for _, f := range ports {
		_ = f.l.Close()
	}
	if c != nil {
		_ = c.Close()
	}
}

func (l *link) learned(socket string) {
	l.mu.Lock()
	l.socket = socket
	l.mu.Unlock()
}

// engineSocket is where Docker listens on the server, "" as long as nobody asked it anything.
func (l *link) engineSocket() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.socket
}

// dialEngine opens a connection to Docker on the server.
func (l *link) dialEngine(ctx context.Context) (net.Conn, error) {
	c, err := l.connect(ctx)
	if err != nil {
		return nil, err
	}
	l.mu.Lock()
	socket, taken := l.socket, l.taken
	l.mu.Unlock()
	if taken != nil {
		return nil, taken
	}
	if socket == "" {
		f, err := l.probe(ctx)
		if err != nil {
			return nil, err
		}
		if socket = f.socket; socket == "" {
			return nil, f.noEngine(l.name())
		}
		l.learned(socket)
	}
	conn, err := dialOver(ctx, c, "unix", socket)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		var refused *ssh.OpenChannelError
		if errors.As(err, &refused) {
			l.learned("") // look again next time: Docker may have been installed or stopped
			if refused.Reason == ssh.Prohibited {
				return nil, l.forbids(err)
			}
			return nil, offline("server_engine_down", core.Tf(
				"Docker does not answer on the server %s. Check that it is running there.",
				"%s sunucusunda Docker yanıt vermiyor. Orada çalıştığını kontrol edin.", l.name())).With(err)
		}
		return nil, explain(err, l.name(), l.target())
	}
	return conn, nil
}

func (l *link) forbids(err error) error {
	return offline("server_no_forwarding", core.Tf(
		"The SSH settings of the server %s forbid forwarding. Set AllowTcpForwarding and AllowStreamLocalForwarding to yes in /etc/ssh/sshd_config there.",
		"%s sunucusunun SSH ayarları yönlendirmeye izin vermiyor. Orada /etc/ssh/sshd_config dosyasında AllowTcpForwarding ve AllowStreamLocalForwarding ayarlarını yes yapın.", l.name())).With(err)
}

func (l *link) target() target {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.at
}

// dialOver opens a channel. The library knows no deadlines on it, but HTTP code sets them.
func dialOver(ctx context.Context, c *ssh.Client, network, addr string) (net.Conn, error) {
	ctx, cancel := context.WithTimeout(ctx, dialTime)
	defer cancel()
	conn, err := c.DialContext(ctx, network, addr)
	if err != nil {
		return nil, err
	}
	return &channel{Conn: conn}, nil
}

type channel struct {
	net.Conn
	mu    sync.Mutex
	timer *time.Timer
}

func (c *channel) SetDeadline(t time.Time) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.timer != nil {
		c.timer.Stop()
		c.timer = nil
	}
	if !t.IsZero() {
		c.timer = time.AfterFunc(time.Until(t), func() { _ = c.Conn.Close() })
	}
	return nil
}

func (c *channel) SetReadDeadline(t time.Time) error  { return c.SetDeadline(t) }
func (c *channel) SetWriteDeadline(t time.Time) error { return c.SetDeadline(t) }

func (c *channel) Close() error {
	_ = c.SetDeadline(time.Time{})
	return c.Conn.Close()
}

func (c *channel) CloseWrite() error {
	if half, ok := c.Conn.(interface{ CloseWrite() error }); ok {
		return half.CloseWrite()
	}
	return nil
}

// forward is a port of this machine that leads to one of the server.
type forward struct {
	l    net.Listener
	used time.Time
}

const forwardTime = 10 * time.Minute // nobody asked for the port for so long: the container is gone

// forward returns an address on this machine that leads to addr on the server, or "" when that is impossible.
func (l *link) forward(addr string) string {
	_, p, err := net.SplitHostPort(addr)
	port, perr := strconv.Atoi(p)
	if err != nil || perr != nil {
		return ""
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed {
		return ""
	}
	for other, f := range l.ports {
		if other != port && time.Since(f.used) > forwardTime {
			_ = f.l.Close()
			delete(l.ports, other)
		}
	}
	f := l.ports[port]
	if f == nil {
		in, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			slog.Error("no port for an app of a server", "server", l.name(), "err", err)
			return ""
		}
		f = &forward{l: in}
		l.ports[port] = f
		go l.serve(in, net.JoinHostPort("127.0.0.1", p))
	}
	f.used = time.Now()
	return f.l.Addr().String()
}

func (l *link) serve(in net.Listener, addr string) {
	for {
		near, err := in.Accept()
		if err != nil {
			return
		}
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 2*dialTime)
			defer cancel()
			var far net.Conn
			c, err := l.connect(ctx)
			if err == nil {
				far, err = dialOver(ctx, c, "tcp", addr)
			}
			if err != nil {
				_ = near.Close()
				return
			}
			runtime.Join(context.Background(), near, far)
		}()
	}
}

// run gives a script to the shell of the server. It arrives as input: whatever shell the account has, sh reads it.
func (l *link) run(ctx context.Context, script string, out io.Writer) error {
	c, err := l.connect(ctx)
	if err != nil {
		return err
	}
	return runOn(ctx, c, script, out)
}

func runOn(ctx context.Context, c *ssh.Client, script string, out io.Writer) error {
	s, err := c.NewSession()
	if err != nil {
		return err
	}
	defer s.Close()
	defer context.AfterFunc(ctx, func() { _ = s.Close() })()
	var why bytes.Buffer
	// As a function the script is read to its end first, so that no program in it can swallow the rest.
	script = "main() {\n" + script + "\n}\nmain </dev/null\n"
	s.Stdin, s.Stdout, s.Stderr = strings.NewReader(script), out, &limited{w: &why, left: 4 << 10}
	if err := s.Run("exec sh -s"); err != nil {
		if ctx.Err() != nil {
			return context.Cause(ctx)
		}
		return fmt.Errorf("%w: %s", err, strings.TrimSpace(why.String()))
	}
	return nil
}

// limited keeps the beginning of what is written and drops the rest.
type limited struct {
	w    io.Writer
	left int
}

func (l *limited) Write(p []byte) (int, error) {
	if n := min(l.left, len(p)); n > 0 {
		l.left -= n
		if _, err := l.w.Write(p[:n]); err != nil {
			return 0, err
		}
	}
	return len(p), nil
}
