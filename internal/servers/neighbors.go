package servers

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/lazyre"
)

// The panel looks at itself from one of its servers: a standby there takes over when this machine fails, and has to
// reach it then. This implements backup.Neighbors.

var hostKeyKinds = []string{ssh.KeyAlgoED25519, ssh.KeyAlgoECDSA256, ssh.KeyAlgoECDSA384, ssh.KeyAlgoECDSA521, ssh.KeyAlgoRSASHA512, ssh.KeyAlgoRSASHA256}

// From opens a connection that begins on a server.
func (s *Service) From(ctx context.Context, server, addr string) (net.Conn, error) {
	v := s.get(server)
	if v == nil {
		return nil, errGone
	}
	c, err := v.link.connect(ctx)
	if err != nil {
		return nil, err
	}
	conn, err := dialOver(ctx, c, "tcp", addr)
	var refused *ssh.OpenChannelError
	if errors.As(err, &refused) && refused.Reason == ssh.Prohibited {
		return nil, v.link.forbids(err)
	}
	return conn, err
}

// IDs lists the servers in the order in which they were added.
func (s *Service) IDs() []string {
	all := s.list()
	out := make([]string, len(all))
	for i, v := range all {
		out[i] = v.row.ID
	}
	return out
}

// User is the account the panel uses on a server.
func (s *Service) User(id string) string {
	v := s.get(id)
	if v == nil {
		return ""
	}
	return v.link.target().User
}

// Host is where devices on the internet find a server: the address the panel uses, or a public one that the server
// knows. ssh is the port of its SSH server.
func (s *Service) Host(id string) (addr string, ssh int) {
	v := s.get(id)
	if v == nil {
		return "", 0
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	addr = v.row.Host
	if ip, err := netip.ParseAddr(addr); err == nil && !public(ip) && len(v.row.Addrs) > 0 {
		addr = v.row.Addrs[0]
	}
	return addr, v.row.Port
}

// Account tells which system a server has, "" when nobody knows yet, and whether the panel is an administrator there.
func (s *Service) Account(id string) (system string, root bool) {
	v := s.get(id)
	if v == nil {
		return "", false
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.facts.kernel, v.facts.root
}

// Script gives a script to the shell of a server. The error is a sentence when the script never ran, and an
// *ssh.ExitError when it ran and failed.
func (s *Service) Script(ctx context.Context, server, script string, out io.Writer) error {
	v := s.get(server)
	if v == nil {
		return errGone
	}
	l := v.link
	if _, err := l.connect(ctx); err != nil {
		return err
	}
	l.mu.Lock()
	taken := l.taken
	l.mu.Unlock()
	if taken != nil {
		return taken
	}
	err := l.run(ctx, script, out)
	var failed *ssh.ExitError
	if err == nil || ctx.Err() != nil || errors.As(err, &failed) {
		return err
	}
	return explain(err, l.name(), l.target())
}

// Reach is From for people: every error is a sentence, and a server that belongs to another panel now is left alone.
func (s *Service) Reach(ctx context.Context, server, addr string) (net.Conn, error) {
	v := s.get(server)
	if v == nil {
		return nil, errGone
	}
	return v.link.reach(ctx, addr)
}

func (l *link) reach(ctx context.Context, addr string) (net.Conn, error) {
	c, err := l.connect(ctx)
	if err != nil {
		return nil, err
	}
	l.mu.Lock()
	taken := l.taken
	l.mu.Unlock()
	if taken != nil {
		return nil, taken
	}
	conn, err := dialOver(ctx, c, "tcp", addr)
	var refused *ssh.OpenChannelError
	switch {
	case err == nil:
		return conn, nil
	case ctx.Err() != nil:
		return nil, ctx.Err()
	case errors.As(err, &refused) && refused.Reason == ssh.Prohibited:
		return nil, l.forbids(err)
	case refused != nil, errors.Is(err, context.DeadlineExceeded):
		return nil, offline("server_port_silent", core.Tf("Nothing answers at %s on the server %s.", "%[2]s sunucusunda %[1]s adresinde yanıt veren bir şey yok.", addr, l.name())).With(err)
	}
	return nil, explain(err, l.name(), l.target())
}

// SSH opens a connection to the SSH server of a server. It begins there, so that a wrong password counts against the
// server's own address and never shuts out the panel.
func (s *Service) SSH(ctx context.Context, server string) (net.Conn, error) {
	v := s.get(server)
	if v == nil {
		return nil, errGone
	}
	l := v.link
	l.mu.Lock()
	entry, port := l.entry, l.at.Port
	l.mu.Unlock()
	if entry == "" {
		// Where the panel came in, seen from there: behind a router that is not the address the panel knows.
		var out bytes.Buffer
		if err := l.run(ctx, `printf '%s' "${SSH_CONNECTION#* * }"`, &limited{w: &out, left: 256}); err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			return nil, explain(err, l.name(), l.target())
		}
		entry = net.JoinHostPort("127.0.0.1", strconv.Itoa(port))
		if f := strings.Fields(out.String()); len(f) == 2 {
			at, err := netip.ParseAddr(f[0])
			if n, bad := strconv.ParseUint(f[1], 10, 16); err == nil && bad == nil && n > 0 {
				entry = net.JoinHostPort(at.String(), f[1])
			}
		}
	}
	conn, err := l.reach(ctx, entry)
	if err != nil {
		entry = "" // its address may have changed
	}
	l.mu.Lock()
	l.entry = entry
	l.mu.Unlock()
	return conn, err
}

// SeenFrom tells with which address this machine arrives at a server.
func (s *Service) SeenFrom(ctx context.Context, server string) (string, error) {
	v := s.get(server)
	if v == nil {
		return "", errGone
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	var out bytes.Buffer
	if err := v.link.run(ctx, `printf '%s' "${SSH_CONNECTION%% *}"`, &limited{w: &out, left: 256}); err != nil {
		return "", explain(err, v.name(), v.link.target())
	}
	if ip := net.ParseIP(strings.TrimSpace(out.String())); ip != nil && !ip.IsLoopback() {
		return ip.String(), nil
	}
	return "", nil
}

// KeyCommand lets the panel in on the machine where somebody runs it.
func (s *Service) KeyCommand() (string, error) {
	key, err := s.publicKey()
	return keyCommand(key), err
}

// setupScript asks Gocker on a server for the code of a panel that has no account yet.
const setupScript = `g=$(command -v gocker) || g=/usr/local/bin/gocker; [ -x "$g" ] || g="$HOME/.local/bin/gocker"; [ -x "$g" ] || exit 0
"$g" setup-token 2>/dev/null && exit 0
[ "$(id -u)" = 0 ] || sudo -n "$g" setup-token 2>/dev/null
exit 0
`

var setupCode = lazyre.New(`setup\?token=([A-Za-z0-9_-]{8,128})`)

// SetupCode returns it, "" when Gocker is not there, is set up already or does not tell this account.
func (s *Service) SetupCode(ctx context.Context, server string) string {
	v := s.get(server)
	if v == nil {
		return ""
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	var out bytes.Buffer
	if err := v.link.run(ctx, setupScript, &limited{w: &out, left: 16 << 10}); err != nil {
		return ""
	}
	if m := setupCode.FindSubmatch(out.Bytes()); m != nil {
		return string(m[1])
	}
	return ""
}

func (l *link) openVia(ctx context.Context, t target, auth ...ssh.AuthMethod) (*ssh.Client, error) {
	check, algorithms, err := hostKeyConfig(t.HostKey)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, dialTime)
	defer cancel()
	conn, err := l.via(ctx)
	if err != nil {
		return nil, err
	}
	return greet(ctx, conn, t, check, algorithms, auth...)
}

// Mirror signs in to this machine from a server.
func (s *Service) Mirror(ctx context.Context, server, host string, port int, user string) (string, error) {
	if err := checkAddress(host, port); err != nil {
		return "", err
	}
	if err := checkUser(user); err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	t := target{Host: host, Port: port, User: user}
	silent := func(err error) error {
		var known *core.Error
		if errors.As(err, &known) {
			return known
		}
		return core.Bad("host", "mirror_away", core.Tf(
			"From that server this machine cannot be reached at %s. It needs an SSH server here, and a firewall that lets the other server in.",
			"O sunucudan bu makineye %s adresinden ulaşılamıyor. Burada çalışan bir SSH sunucusu ve öteki sunucuya izin veren bir güvenlik duvarı gerekiyor.", t.addr())).With(err)
	}
	conn, err := s.From(ctx, server, t.addr())
	if err != nil {
		return "", silent(err)
	}
	var key ssh.PublicKey
	seen, stop := context.WithTimeout(ctx, dialTime)
	_, err = greet(seen, conn, t, func(_ string, _ net.Addr, k ssh.PublicKey) error { key = k; return errSeen }, hostKeyKinds)
	stop()
	if key == nil {
		return "", silent(err)
	}
	t.HostKey = string(bytes.TrimSpace(ssh.MarshalAuthorizedKey(key)))
	if own := s.ownHostKeys(); len(own) > 0 && !slices.Contains(own, t.HostKey) {
		return "", errElsewhere
	}
	l := newLink(t, func() string { return host }, s.key)
	l.via = func(ctx context.Context) (net.Conn, error) { return s.From(ctx, server, t.addr()) }
	s.mu.Lock()
	l.turn = s.turn
	s.mu.Unlock()
	defer l.close()
	f, err := l.probe(ctx)
	if e := (*core.Error)(nil); errors.As(err, &e) && e.Code == "server_refused" {
		return "", core.Bad("user", "mirror_refused", core.Tf("This machine does not let the panel's key in for the account %s yet. Run the command shown here on this machine, then try again.",
			"Bu makine %s hesabı için panelin anahtarını henüz kabul etmiyor. Burada gösterilen komutu bu makinede çalıştırıp yeniden deneyin.", user)).With(err)
	}
	if err != nil {
		return "", err
	}
	here, err := s.o.Local.Machine(ctx)
	if err != nil || here.ID == "" {
		return t.HostKey, nil // without Docker here there is nothing to compare
	}
	if f.socket == "" {
		return "", core.Bad("user", "mirror_docker", core.Tf("The account %s cannot use Docker on this machine, so a standby could not look after the apps here.",
			"%s hesabı bu makinede Docker'ı kullanamıyor, bu yüzden yedek panel buradaki uygulamalara bakamaz.", user))
	}
	l.learned(f.socket)
	there, err := engineID(ctx, l)
	if err != nil {
		return "", err
	}
	if there != "" && there != here.ID {
		return "", errElsewhere
	}
	return t.HostKey, nil
}

var errElsewhere = core.Bad("host", "mirror_elsewhere", core.T(
	"This address leads to another machine, or to another Docker than the one the panel uses. Write the address at which that server reaches this machine.",
	"Bu adres başka bir makineye ya da panelin kullandığından başka bir Docker'a götürüyor. O sunucunun bu makineye ulaştığı adresi yazın."))

// HostKeyFiles is where the keys lie with which this machine shows itself. Tests look elsewhere.
var HostKeyFiles = "/etc/ssh/ssh_host_*_key.pub"

// ownHostKeys are the keys with which this machine shows itself, empty when they cannot be read.
func (s *Service) ownHostKeys() []string {
	files, _ := filepath.Glob(HostKeyFiles)
	var out []string
	for _, f := range files {
		raw, err := os.ReadFile(f)
		if err != nil {
			continue
		}
		if k, _, _, _, err := ssh.ParseAuthorizedKey(raw); err == nil {
			out = append(out, string(bytes.TrimSpace(ssh.MarshalAuthorizedKey(k))))
		}
	}
	return out
}

// engineID asks Docker at the end of a link who it is.
func engineID(ctx context.Context, l *link) (string, error) {
	client := http.Client{Transport: &http.Transport{DisableKeepAlives: true, DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) { return l.dialEngine(ctx) }}}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://docker/info", nil)
	if err != nil {
		return "", err
	}
	res, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer res.Body.Close()
	var info struct{ ID string }
	err = json.NewDecoder(res.Body).Decode(&info)
	return info.ID, err
}
