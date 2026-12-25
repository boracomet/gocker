package servers

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"io"
	"maps"
	"net"
	"slices"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/lazyre"
	"github.com/boracomet/gocker/internal/rent"
)

// What internal/rent needs of the servers it opens. The difficult part is the first contact: nobody has seen the new
// server yet, so we cannot know its host key. What we do know is a secret that only the company and we have, because it
// is in the script that the company gives to the server.
var _ rent.Machines = (*Service)(nil)

const (
	proofFile = ".gocker-proof" // in the home of root
	secretMin = 16
	tryTime   = 20 * time.Second // for one look at a server that is starting
)

// Tests are faster.
var (
	meetPauses  = []time.Duration{time.Second, 2 * time.Second, 3 * time.Second, 4 * time.Second, 5 * time.Second} // the last one again and again
	readyPause  = 2 * time.Second                                                                                  // before Docker is asked again
	errNoSecret = errors.New("servers: the secret for a first start is too short")
)

// Key implements rent.Machines.
func (s *Service) Key() (string, error) { return s.publicKey() }

// firstStart runs on systems nobody has seen, so no step stops the others, and all of them may run twice. @ stands for
// the root of the file system, which is another one in tests.
//
//   - Some images put our key behind a command that only says which account to use. The first line with a key counts.
//   - A password that a company set for root may have run out, and then sshd runs no command, not even with a key.
//   - In sshd_config.d the first value wins, and Debian and Ubuntu read that folder before their own settings. sshd -t
//     wants a folder that is missing as long as only its socket waits.
//   - The proof is a hash over the secret and the host key. The secret stands on both sides, so that nobody can lengthen it.
const firstStart = `#!/bin/sh
set +eux
umask 077
PATH=${PATH:+$PATH:}/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin; export PATH
d=@/root/.ssh; f=$d/authorized_keys
mkdir -p $d
{ grep -vF '{blob}' $f; echo '{key}'; } 2>/dev/null >$f.new && mv -f $f.new $f
chown 0:0 $d $f
chmod 700 $d; chmod 600 $f
chage -d "$(date +%F)" root
ssh-keygen -A
mkdir -p -m 755 @/run/sshd
c=@/etc/ssh/sshd_config.d/00-gocker.conf
mkdir -p -m 755 @/etc/ssh/sshd_config.d
printf '%s\n' 'PermitRootLogin prohibit-password' 'PubkeyAuthentication yes' 'PasswordAuthentication no' 'KbdInteractiveAuthentication no' >$c
if "$(command -v sshd)" -t; then
  systemctl --no-block try-reload-or-restart ssh || service ssh reload
else
  rm -f $c
fi
a=@/etc/apt/apt.conf.d
[ -d $a ] && echo 'DPkg::Lock::Timeout "600";' >$a/90gocker && chmod 644 $a/90gocker
p=@/root/{file}; s={secret}
h=$(cut -d' ' -f1,2 @/etc/ssh/ssh_host_ed25519_key.pub)
[ -n "$h" ] && printf '%s\n' "$s" "$h" "$s" | sha256sum | cut -d' ' -f1 >$p.new && mv -f $p.new $p
exit 0
`

// FirstStart implements rent.Machines.
func (s *Service) FirstStart(secret string) (string, error) {
	key, err := s.publicKey()
	if err != nil {
		return "", err
	}
	return startScript("", key, secret)
}

func startScript(root, key, secret string) (string, error) {
	if len(secret) < secretMin {
		return "", errNoSecret
	}
	quoted := "'" + strings.ReplaceAll(secret, "'", `'\''`) + "'"
	return strings.NewReplacer("@/", root+"/", "{key}", key, "{blob}", strings.Fields(key)[1], "{file}", proofFile, "{secret}", quoted).Replace(firstStart), nil
}

// proof is what that script makes of the secret and a host key.
func proof(secret, hostKey string) string {
	sum := sha256.Sum256([]byte(secret + "\n" + hostKey + "\n" + secret + "\n"))
	return hex.EncodeToString(sum[:])
}

// Meet implements rent.Machines.
//
// Nobody in between can pass this. We sign in with a key, and that signature holds only for the connection it was made
// on: it cannot be handed on to the real server to fetch the proof there. And a proof that was found some other way
// names the host key of the real server, while we compare it with the one that we saw.
func (s *Service) Meet(ctx context.Context, host string, port int, secret string) (string, error) {
	if port == 0 {
		port = 22
	}
	if err := checkAddress(host, port); err != nil {
		return "", err
	}
	if len(secret) < secretMin {
		return "", errNoSecret
	}
	key, err := s.key()
	if err != nil {
		return "", err
	}
	t := target{Host: host, Port: port, User: "root"}
	last := silent(t, nil)
	for n := 0; ; n++ {
		known, problem := meetOnce(ctx, t, key, secret)
		if problem == nil {
			return known, nil
		}
		if problem.Code == codeImpostor {
			return "", problem
		}
		if ctx.Err() == nil { // else it was only cut short
			last = problem
			if problem.Code == codeRefused {
				n = len(meetPauses) // newer systems shut out for a while who is refused too often
			}
			rest(ctx, meetPauses[min(n, len(meetPauses)-1)])
		}
		if ctx.Err() != nil {
			return "", last.With(errors.Join(context.Cause(ctx), ctx.Err(), last.Err))
		}
	}
}

const (
	codeRefused  = "server_refused"
	codeImpostor = "server_impostor"
)

func silent(t target, err error) *core.Error {
	return offline("server_away", core.Tf(
		"Nobody answers at %s yet. The server may still be starting, or a firewall is in the way.",
		"%s adresinde henüz yanıt veren yok. Sunucu hâlâ açılıyor olabilir ya da bir güvenlik duvarı bağlantıyı engelliyor olabilir.", t.addr())).With(err)
}

func unproven(t target, err error) *core.Error {
	return offline("server_unproven", core.Tf(
		"The server at %s has not proven yet that it is the one you ordered. Its first start may not be over, or the script for it did not run.",
		"%s adresindeki sunucu, sipariş ettiğiniz sunucu olduğunu henüz kanıtlamadı. İlk açılışı bitmemiş ya da açılış betiği çalışmamış olabilir.", t.addr())).With(err)
}

var proofPattern = lazyre.New(`(?m)^proof=([0-9a-f]{64})\r?$`)

// meetOnce looks at a server on a connection of its own: what an account may do is decided when it signs in.
func meetOnce(ctx context.Context, t target, key ssh.Signer, secret string) (string, *core.Error) {
	ctx, cancel := context.WithTimeout(ctx, tryTime)
	defer cancel()
	var seen ssh.PublicKey
	c, err := openWith(ctx, t, func(_ string, _ net.Addr, k ssh.PublicKey) error { seen = k; return nil }, []string{ssh.KeyAlgoED25519}, ssh.PublicKeys(key))
	if err != nil {
		if strings.Contains(err.Error(), "unable to authenticate") {
			return "", offline(codeRefused, core.Tf(
				"A server answers at %s, but it does not let the panel in yet. Its first start may not be over.",
				"%s adresinde bir sunucu yanıt veriyor ama paneli henüz içeri almıyor. İlk açılışı bitmemiş olabilir.", t.addr())).With(err)
		}
		if strings.Contains(err.Error(), "no common algorithm for host key") { // the script makes the missing key
			return "", unproven(t, err)
		}
		return "", silent(t, err)
	}
	defer c.Close()
	defer context.AfterFunc(ctx, func() { _ = c.Close() })()
	var out bytes.Buffer
	err = runOn(ctx, c, `printf 'proof=%s\n' "$(head -n 1 "$HOME/`+proofFile+`")"`, &limited{w: &out, left: 4 << 10})
	found := proofPattern.FindStringSubmatch(out.String())
	if found == nil {
		return "", unproven(t, err)
	}
	hostKey := string(bytes.TrimSpace(ssh.MarshalAuthorizedKey(seen)))
	if subtle.ConstantTimeCompare([]byte(found[1]), []byte(proof(secret, hostKey))) != 1 {
		return "", offline(codeImpostor, core.Tf(
			"What answers at %s is not the server you ordered: its proof is wrong. Somebody may be in between, so Gocker does not go on. Delete this server and order another one.",
			"%s adresinde yanıt veren, sipariş ettiğiniz sunucu değil: kanıtı yanlış. Araya biri girmiş olabilir, bu yüzden Gocker devam etmiyor. Bu sunucuyu silin ve yenisini sipariş edin.", t.addr()))
	}
	return hostKey, nil
}

// rest waits, but not longer than ctx.
func rest(ctx context.Context, d time.Duration) {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
	case <-t.C:
	}
}

// Free implements rent.Machines.
func (s *Service) Free(name string) error {
	name = strings.TrimSpace(name)
	if err := checkName(name); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var taken bool
	if err := s.st.DB.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM servers WHERE name=?)`, name).Scan(&taken); err != nil {
		return err
	}
	if taken {
		return errNameTaken
	}
	return nil
}

// Has implements rent.Machines.
func (s *Service) Has(id string) bool { return s.get(id) != nil }

// Known implements rent.Machines. The address only counts when the server is known here by another kind of key.
func (s *Service) Known(hostKey, address string) (id string, yes bool) {
	if slices.ContainsFunc(s.ownHostKeys(), func(k string) bool { return sameKey(k, hostKey) }) {
		return "", true
	}
	kind, _, _ := strings.Cut(hostKey, " ")
	s.mu.Lock()
	all := slices.Collect(maps.Values(s.all))
	s.mu.Unlock()
	for _, v := range all {
		v.mu.Lock()
		r := v.row
		v.mu.Unlock()
		if sameKey(r.HostKey, hostKey) {
			return r.ID, true
		}
		if r.Host == address && !strings.HasPrefix(r.HostKey, kind+" ") {
			id = r.ID
		}
	}
	return id, id != ""
}

func sameKey(a, b string) bool {
	x, y := strings.Fields(a), strings.Fields(b)
	return len(x) > 1 && len(y) > 1 && x[0] == y[0] && x[1] == y[1]
}

// Join implements rent.Machines.
func (s *Service) Join(ctx context.Context, j rent.Joining) error {
	r := Row{ID: j.ID, Name: strings.TrimSpace(j.Name), Host: j.Host, Port: j.Port, User: "root", HostKey: strings.TrimSpace(j.HostKey), Direct: j.Direct, Addrs: []string{}, CreatedAt: core.Now()}
	if r.Port == 0 {
		r.Port = 22
	}
	if r.ID == "" {
		return errors.New("servers: a server without an ID")
	}
	if _, _, err := hostKeyConfig(r.HostKey); err != nil {
		return err
	}
	if err := errors.Join(checkName(r.Name), checkAddress(r.Host, r.Port)); err != nil {
		return first(err)
	}
	s.joins.Lock()
	defer s.joins.Unlock()
	if s.Has(r.ID) {
		return nil
	}
	if err := s.insert(ctx, r); err != nil {
		// The row may be there all the same, when only the answer of the database was lost, now or the last time.
		again, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		if there, _ := s.stored(again, r.ID); !there {
			return err
		}
	}
	s.add(r)
	s.o.Audit.Record(ctx, nil, "server.add", "server", r.ID, map[string]any{"name": r.Name, "host": r.target().addr(), "user": r.User})
	return nil
}

// Leave implements rent.Machines. The server need not answer: it is about to be deleted, and the panel's key with it.
func (s *Service) Leave(ctx context.Context, id string) error {
	v := s.get(id)
	if v == nil {
		return nil
	}
	v.mu.Lock()
	r := v.row
	v.mu.Unlock()
	if err := s.letGo(ctx, r); err != nil && !errors.Is(err, core.ErrNotFound) {
		return err
	}
	s.forget(v)
	s.o.Audit.Record(ctx, nil, "server.delete", "server", r.ID, map[string]any{"name": r.Name})
	return nil
}

// Prepare implements rent.Machines.
func (s *Service) Prepare(ctx context.Context, id string) error {
	v := s.get(id)
	if v == nil {
		return errGone
	}
	j, mine := v.newJob()
	s.dropProof(ctx, v)
	if mine {
		s.install(ctx, v, j)
	}
	select {
	case <-j.over:
	case <-ctx.Done():
	}
	if ctx.Err() != nil {
		return context.Cause(ctx)
	}
	if s.get(id) != v {
		return errGone
	}
	if j.err != nil {
		var told *core.Error
		if errors.As(j.err, &told) {
			return told
		}
		return offline("server_not_prepared", core.Tf(
			"Docker could not be installed on the server %s. Look at the output on the page of the server, then try again.",
			"%s sunucusuna Docker kurulamadı. Sunucunun sayfasındaki çıktıya bakın, sonra yeniden deneyin.", v.name())).With(j.err)
	}
	s.shutKeys(ctx, v) // Docker is here, and with it iptables
	return s.ready(ctx, v)
}

// dropProof takes the proof away. That happens here and not in Meet, because the panel may be stopped before anybody
// wrote down whom it met, and then the server has to be able to prove itself again. sshd may be starting anew just now.
func (s *Service) dropProof(ctx context.Context, v *server) {
	for range 6 {
		err := v.link.run(ctx, `rm -f "$HOME/`+proofFile+`"`, io.Discard)
		if !errors.Is(err, &core.Error{Code: "server_away"}) || ctx.Err() != nil {
			return
		}
		rest(ctx, meetPauses[len(meetPauses)-1])
	}
}

// ready waits a moment for Docker to answer, and says why it does not.
func (s *Service) ready(ctx context.Context, v *server) error {
	for n := 0; ; n++ {
		v.mu.Lock()
		online, problem, engine := v.online, v.problem, v.engine
		v.mu.Unlock()
		switch {
		case ctx.Err() != nil:
			return context.Cause(ctx)
		case online && engine.Available:
			return nil
		case n == 5 && online:
			return offline("server_no_docker", engine.Problem)
		case n == 5:
			return offline("server_away", problem)
		}
		rest(ctx, readyPause)
		s.check(ctx, v)
	}
}
