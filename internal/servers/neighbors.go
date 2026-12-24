package servers

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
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
