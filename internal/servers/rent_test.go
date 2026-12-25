package servers

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"errors"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/engine"
	"github.com/boracomet/gocker/internal/rent"
)

const secret16 = "it's a $ecret `x`"

// fresh is a server that was just ordered: its file system is a folder, and the programs that would change this
// machine only write down that they were called.
type fresh struct {
	*testing.T
	*sshd
	base string
}

func newFresh(t *testing.T) *fresh {
	t.Helper()
	pauses, ready, lock := meetPauses, readyPause, lockPause
	meetPauses, readyPause, lockPause = []time.Duration{10 * time.Millisecond}, 10*time.Millisecond, 10*time.Millisecond
	installScript = "echo no test installs anything; exit 1"
	keys := keysScript
	keysScript = `echo x >>"$HOME/keys"`
	t.Cleanup(func() { keysScript = keys })
	t.Cleanup(func() { meetPauses, readyPause, lockPause, installScript = pauses, ready, lock, engine.Prepare })
	base := shortDir(t)
	f := &fresh{T: t, sshd: newSSHD(t), base: base}
	f.home, f.tools, f.password = f.at("root"), f.at("tools"), ""
	for _, dir := range []string{"root", "tools", "etc/ssh", "etc/apt/apt.conf.d"} {
		must(t, os.MkdirAll(f.at(dir), 0o755))
	}
	f.write("etc/ssh/ssh_host_ed25519_key.pub", string(bytes.TrimSpace(ssh.MarshalAuthorizedKey(f.key)))+" root@fresh\n")
	for _, name := range []string{"sshd", "systemctl", "service", "ssh-keygen", "chage", "chown"} {
		f.write("tools/"+name, "#!/bin/sh\necho "+name+" \"$@\" >>"+f.at("calls")+"\n[ "+name+" != sshd ] || [ ! -e "+f.at("broken")+" ]\n")
	}
	if _, err := exec.LookPath("sha256sum"); err != nil {
		f.write("tools/sha256sum", "#!/bin/sh\nexec shasum -a 256\n")
	}
	return f
}

func (f *fresh) at(path string) string { return filepath.Join(f.base, path) }

func (f *fresh) write(path, text string) {
	f.Helper()
	must(f.T, os.MkdirAll(filepath.Dir(f.at(path)), 0o755))
	must(f.T, os.WriteFile(f.at(path), []byte(text), 0o755))
}

func (f *fresh) read(path string) string {
	raw, _ := os.ReadFile(f.at(path))
	return string(raw)
}

// start is the first start, with what a company may put before the script.
func (f *fresh) start(s *Service, before string) {
	f.Helper()
	key, err := s.Key()
	must(f.T, err)
	script, err := startScript(f.base, key, secret16)
	must(f.T, err)
	shell := "sh"
	if _, err := exec.LookPath("dash"); err == nil { // what sh is on Debian and Ubuntu
		shell = "dash"
	}
	cmd := exec.Command(shell)
	cmd.Env, cmd.Stdin = []string{"PATH=" + f.path()}, strings.NewReader(before+script)
	if out, err := cmd.CombinedOutput(); err != nil {
		f.Fatalf("%v: %s", err, out)
	}
}

func (f *fresh) meet(ctx context.Context, s *Service) (string, error) {
	return s.Meet(ctx, f.host, f.port, secret16)
}

// tries is how often somebody connected.
func (f *fresh) tries() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.conns)
}

func (f *fresh) join(s *Service) *server {
	f.Helper()
	must(f.T, s.Join(f.Context(), f.joining()))
	return s.get("srv_1")
}

func (f *fresh) joining() rent.Joining {
	return rent.Joining{ID: "srv_1", Name: "Rented", Host: f.host, Port: f.port, HostKey: string(ssh.MarshalAuthorizedKey(f.key)), Direct: true}
}

func wantCode(t *testing.T, err error, code string) {
	t.Helper()
	if !errors.Is(err, &core.Error{Code: code}) {
		t.Errorf("got %v, want %s", err, code)
	}
}

func TestFirstStart(t *testing.T) {
	w, f := newWorld(t), newFresh(t)
	key, err := w.s.Key()
	must(t, err)
	script, err := w.s.FirstStart(secret16)
	must(t, err)
	if !strings.HasPrefix(script, "#!/bin/sh\n") || len(script) > 4<<10 || strings.Contains(script, "@/") || strings.Contains(script, "{key}") ||
		!strings.Contains(script, "p=/root/.gocker-proof;") || !strings.Contains(script, "c=/etc/ssh/sshd_config.d/00-gocker.conf") {
		t.Errorf("%d bytes:\n%s", len(script), script)
	}
	if _, err := w.s.FirstStart("short"); err == nil {
		t.Error("a secret anybody can guess")
	}

	f.start(w.s, "") // there is no folder for keys yet
	if got := f.read("root/.ssh/authorized_keys"); got != key+"\n" {
		t.Errorf("%q", got)
	}
	for path, mode := range map[string]os.FileMode{"root/.ssh": 0o700, "root/.ssh/authorized_keys": 0o600, "root/.gocker-proof": 0o600, "etc/apt/apt.conf.d/90gocker": 0o644} {
		if i, err := os.Stat(f.at(path)); err != nil || i.Mode().Perm() != mode {
			t.Errorf("%s: %v %v", path, i, err)
		}
	}
	if got := f.read("etc/apt/apt.conf.d/90gocker"); got != "DPkg::Lock::Timeout \"600\";\n" {
		t.Errorf("%q", got)
	}
	if got := f.read("etc/ssh/sshd_config.d/00-gocker.conf"); !strings.Contains(got, "PermitRootLogin prohibit-password\n") || !strings.Contains(got, "\nPasswordAuthentication no\n") {
		t.Errorf("%q", got)
	}
	calls := f.read("calls")
	if !strings.Contains(calls, "chage -d 20") || !strings.Contains(calls, "chown 0:0 "+f.at("root/.ssh")) {
		t.Error(calls)
	}
	if keys, check, again := strings.Index(calls, "ssh-keygen -A"), strings.Index(calls, "sshd -t"), strings.Index(calls, "try-reload-or-restart ssh"); keys < 0 || check < keys || again < check {
		t.Error(calls)
	}

	// Once more, on an image that has a restriction before the same key, after lines that end at the first failure.
	other := "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIOMqqnkVzrm0SdG6UOoqKLsabgH5C9okWi0dh2l9GKJl somebody"
	f.write("root/.ssh/authorized_keys", `no-port-forwarding,command="echo 'Please login as the user ubuntu'" `+key+"\n"+other)
	proven := f.read("root/.gocker-proof")
	f.start(w.s, "set -eu\n")
	if got := f.read("root/.ssh/authorized_keys"); got != other+"\n"+key+"\n" {
		t.Errorf("%q", got)
	}
	if got := f.read("root/.gocker-proof"); got != proven || got != proof(secret16, string(bytes.TrimSpace(ssh.MarshalAuthorizedKey(f.key))))+"\n" {
		t.Errorf("%q", got)
	}

	// Settings that sshd does not take would lock everybody out.
	must(t, os.Remove(f.at("calls")))
	f.write("broken", "")
	f.start(w.s, "")
	if f.read("etc/ssh/sshd_config.d/00-gocker.conf") != "" || strings.Contains(f.read("calls"), "reload") || f.read("root/.gocker-proof") != proven {
		t.Error("bad settings stay", f.read("calls"))
	}

	// Without a host key there is nothing to prove.
	must(t, os.Remove(f.at("root/.gocker-proof")))
	must(t, os.Remove(f.at("etc/ssh/ssh_host_ed25519_key.pub")))
	f.start(w.s, "")
	if got := f.read("root/.gocker-proof"); got != "" {
		t.Errorf("%q", got)
	}
}

func TestMeet(t *testing.T) {
	w, f := newWorld(t), newFresh(t)
	key, err := w.s.Key()
	must(t, err)
	f.write("root/.ssh/authorized_keys", `command="echo 'Please login as the user ubuntu'" `+key+"\n")
	type answer struct {
		key string
		err error
	}
	got := make(chan answer, 1)
	go func() {
		k, err := f.meet(t.Context(), w.s)
		got <- answer{k, err}
	}()
	eventually(t, "a second look", func() bool { return f.tries() > 1 })
	f.start(w.s, "")
	a := <-got
	must(t, a.err)
	if a.key != string(bytes.TrimSpace(ssh.MarshalAuthorizedKey(f.key))) {
		t.Error(a.key)
	}
	// Whoever is stopped before the key is written down has to be able to ask again.
	if again, err := f.meet(t.Context(), w.s); err != nil || again != a.key {
		t.Error(again, err)
	}
}

// Somebody in between lets everybody in, but shows a host key of his own.
func TestMeetSomebodyElse(t *testing.T) {
	w, f, between := newWorld(t), newFresh(t), newFresh(t)
	f.start(w.s, "")
	key, err := w.s.Key()
	must(t, err)
	between.write("root/.ssh/authorized_keys", key+"\n")
	own := string(bytes.TrimSpace(ssh.MarshalAuthorizedKey(between.key)))
	for what, text := range map[string]string{"the proof of the real server": f.read("root/.gocker-proof"), "one with a guessed secret": proof("0123456789abcdef", own) + "\n"} {
		between.write("root/.gocker-proof", text)
		known, err := between.meet(t.Context(), w.s) // ends although nothing limits it
		wantCode(t, err, "server_impostor")
		if known != "" {
			t.Error(what, "was enough")
		}
	}
}

func TestMeetInVain(t *testing.T) {
	w, f := newWorld(t), newFresh(t)
	until := func(more int) error {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		over := make(chan error, 1)
		from := f.tries()
		go func() { _, err := f.meet(ctx, w.s); over <- err }()
		eventually(t, "more looks", func() bool { return f.tries() >= from+more })
		cancel()
		return <-over
	}
	err := until(3)
	wantCode(t, err, "server_refused")
	if !errors.Is(err, context.Canceled) {
		t.Error(err)
	}

	// Who is refused does not ask again at once, or a newer sshd shuts the panel out.
	pauses := meetPauses
	meetPauses = []time.Duration{0, 0, time.Hour}
	from := f.tries()
	soon, stop := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer stop()
	_, err = f.meet(soon, w.s)
	if n := f.tries() - from; err == nil || n > 1 {
		t.Error(n, "tries", err)
	}
	meetPauses = pauses

	key, err := w.s.Key()
	must(t, err)
	f.write("root/.ssh/authorized_keys", key+"\n")
	wantCode(t, until(3), "server_unproven")
	f.write("root/.gocker-proof", "half\n")
	wantCode(t, until(3), "server_unproven")

	// Somebody answers, but has only a host key of another kind so far.
	private, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	must(t, err)
	other, err := ssh.NewSignerFromKey(private)
	must(t, err)
	_, problem := meetOnce(t.Context(), target{Host: "127.0.0.1", Port: greeter(t, other), User: "root"}, other, secret16)
	wantCode(t, problem, "server_unproven")

	meetPauses = []time.Duration{time.Hour} // and no pause goes on after the end
	_ = until(1)

	l, err := net.Listen("tcp", "127.0.0.1:0")
	must(t, err)
	port := l.Addr().(*net.TCPAddr).Port
	must(t, l.Close())
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	_, err = w.s.Meet(ctx, "127.0.0.1", port, secret16)
	wantCode(t, err, "server_away")
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Error(err)
	}
	if _, err := w.s.Meet(t.Context(), "", 0, secret16); err == nil {
		t.Error("met nobody") // an empty address is this machine
	}
}

// greeter is an SSH server that lets nobody in.
func greeter(t *testing.T, key ssh.Signer) int {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	must(t, err)
	t.Cleanup(func() { _ = l.Close() })
	conf := &ssh.ServerConfig{PublicKeyCallback: func(ssh.ConnMetadata, ssh.PublicKey) (*ssh.Permissions, error) { return nil, errors.New("no") }}
	conf.AddHostKey(key)
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			_, _, _, _ = ssh.NewServerConn(c, conf)
			_ = c.Close()
		}
	}()
	return l.Addr().(*net.TCPAddr).Port
}

func TestJoinRented(t *testing.T) {
	w, f := newWorld(t), newFresh(t)
	must(t, w.s.Free(" Rented "))
	wantCode(t, w.s.Free(""), "bad_name")
	busy, err := w.st.DB.BeginTx(t.Context(), nil) // all of them come before the first one is written down
	must(t, err)
	_, err = busy.Exec(`UPDATE servers SET name=name`)
	must(t, err)
	var wg sync.WaitGroup
	joined := make([]*server, 8)
	for i := range joined {
		wg.Go(func() {
			if err := w.s.Join(t.Context(), f.joining()); err != nil {
				t.Error(err)
			}
			joined[i] = w.s.get("srv_1")
		})
	}
	time.Sleep(50 * time.Millisecond)
	must(t, busy.Rollback())
	wg.Wait()
	if len(slices.Compact(joined)) != 1 {
		t.Error("made more than once") // and one of them would be looked after for ever
	}
	f.start(w.s, "")
	v := w.s.get("srv_1")
	w.s.check(t.Context(), v)
	if got := v.view(0); len(w.s.list()) != 1 || got.State == "away" || got.User != "root" || !got.Direct || !w.s.Has("srv_1") {
		t.Errorf("%+v", got)
	}
	wantCode(t, w.s.Free("rented"), "name_taken")
	second := f.joining()
	second.ID = "srv_2"
	wantCode(t, w.s.Join(t.Context(), second), "name_taken")
	if w.s.Has("srv_2") {
		t.Error("in the list all the same")
	}
	second.Name, second.HostKey = "Other", "nothing"
	if err := w.s.Join(t.Context(), second); err == nil {
		t.Error("a server without an identity")
	}

	// The database wrote a server down, but its answer was lost.
	lost := f.joining()
	lost.ID, lost.Name = "srv_3", "Lost"
	must(t, w.s.insert(t.Context(), Row{ID: lost.ID, Name: lost.Name, Host: lost.Host, Port: lost.Port, User: "root", HostKey: lost.HostKey}))
	if err := w.s.Join(t.Context(), lost); err != nil || !w.s.Has("srv_3") {
		t.Error("never in the list:", err)
	}

	w.open() // like after a restart
	must(t, w.s.Join(t.Context(), f.joining()))
	if len(w.s.list()) != 2 {
		t.Error(w.s.list())
	}
}

// A server that was taken out of the list and added again by hand is still the one that was ordered, and so is the machine
// of the panel after a move to it.
func TestKnown(t *testing.T) {
	w := newWorld(t)
	before := HostKeyFiles
	t.Cleanup(func() { HostKeyFiles = before })
	HostKeyFiles = filepath.Join(w.dir, "own_*_key.pub")
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	must(t, err)
	key, err := ssh.NewPublicKey(pub)
	must(t, err)
	own := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(key)))
	must(t, os.WriteFile(filepath.Join(w.dir, "own_ed25519_key.pub"), []byte(own+" root@here\n"), 0o600))
	for _, r := range []Row{{ID: "a", Host: "203.0.113.1", HostKey: "ssh-ed25519 AAAAone root@a"}, {ID: "b", Host: "203.0.113.2", HostKey: "ssh-rsa AAAAtwo"}} {
		w.s.add(r)
	}
	for _, c := range []struct {
		key, address, id string
		yes              bool
	}{
		{"ssh-ed25519 AAAAone", "198.51.100.1", "a", true},
		{"ssh-ed25519 AAAAnew", "203.0.113.1", "", false}, // the address went to somebody else
		{"ssh-ed25519 AAAAnew", "203.0.113.2", "b", true},
		{"ssh-ed25519 AAAAnew", "", "", false},
		{own, "203.0.113.2", "", true},
	} {
		if id, yes := w.s.Known(c.key, c.address); id != c.id || yes != c.yes {
			t.Errorf("%+v: %q %v", c, id, yes)
		}
	}
}

func TestLeaveRented(t *testing.T) {
	w, f := newWorld(t), newFresh(t)
	f.join(w.s)
	f.drop() // it is away, and nobody asks it anything
	for _, app := range []core.App{{ID: "app_1", Slug: "a", Name: "A", CreatedBy: "u", ServerID: "srv_1"}, {ID: "app_2", Slug: "b", Name: "B", CreatedBy: "u", AlsoOn: "srv_1"}} {
		must(t, w.st.CreateApp(t.Context(), app, nil, nil))
		wantCode(t, w.s.Leave(t.Context(), "srv_1"), "server_in_use")
		_, err := w.st.DB.Exec(`DELETE FROM apps`)
		must(t, err)
	}
	w.s.Needed = func(context.Context, string) error {
		return core.Conflict("standby_there", core.T("Needed", "Gerekli"))
	}
	wantCode(t, w.s.Leave(t.Context(), "srv_1"), "standby_there")
	if !w.s.Has("srv_1") {
		t.Fatal("gone although it was refused")
	}
	w.s.Needed = func(ctx context.Context, _ string) error { // an app moves there at the last moment
		return w.st.CreateApp(ctx, core.App{ID: "app_3", Slug: "c", Name: "C", CreatedBy: "u", ServerID: "srv_1"}, nil, nil)
	}
	wantCode(t, w.s.Leave(t.Context(), "srv_1"), "server_in_use")
	if !w.s.Has("srv_1") {
		t.Fatal("gone under an app")
	}
	_, err := w.st.DB.Exec(`DELETE FROM apps`)
	must(t, err)
	w.s.Needed = nil
	tries := f.tries()
	must(t, w.s.Leave(t.Context(), "srv_1"))
	must(t, w.s.Leave(t.Context(), "srv_1"))
	if f.tries() != tries {
		t.Error("somebody asked the server")
	}
	must(t, w.s.Free("Rented"))
	w.open()
	if w.s.Has("srv_1") {
		t.Error("back after a restart")
	}
}

// withDocker lets an engine answer there.
func (f *fresh) withDocker() {
	f.Helper()
	must(f.T, os.MkdirAll(f.at("root/.docker/run"), 0o755))
	f.engine = f.at("root/.docker/run/docker.sock")
	l, err := net.Listen("unix", f.engine)
	must(f.T, err)
	h := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"Version":"29.1.0","ApiVersion":"1.50","MinAPIVersion":"1.24","Os":"linux"}`))
	})}
	go func() { _ = h.Serve(l) }()
	f.Cleanup(func() { _ = h.Close() })
}

func TestPrepareRented(t *testing.T) {
	w, f := newWorld(t), newFresh(t)
	wantCode(t, w.s.Prepare(t.Context(), "srv_1"), "no_server")
	f.start(w.s, "")
	v := f.join(w.s)

	installScript = "echo The disk is full; exit 1"
	wantCode(t, w.s.Prepare(t.Context(), "srv_1"), "server_not_prepared")
	if got := v.view(0).Job; got == nil || got.Running || got.OK || !strings.Contains(got.Output, "The disk is full") {
		t.Errorf("%+v", got)
	}
	if f.read("root/.gocker-proof") != "" {
		t.Error("the proof is still there")
	}

	// apt waited for its lock, got it and failed afterwards: another try changes nothing.
	installScript = `echo x >>"$HOME/waited"; echo "Waiting for cache lock: Could not get lock /var/lib/dpkg/lock-frontend. It is held by process 7 (apt-get)"
[ "$(wc -l <"$HOME/waited")" -lt 3 ] || exit 0; echo "E: No space left on device"; exit 100`
	wantCode(t, w.s.Prepare(t.Context(), "srv_1"), "server_not_prepared")
	if got := f.read("root/waited"); got != "x\n" {
		t.Errorf("%q", got)
	}

	// The installer is done, but Docker does not answer.
	f.engine = f.at("nothing")
	installScript = "echo Done."
	wantCode(t, w.s.Prepare(t.Context(), "srv_1"), "server_no_docker")

	// Another panel run, so that nothing remembers how it was a moment ago. The system updates itself at first.
	w.open()
	f.withDocker()
	installScript = `echo x >>"$HOME/tries"; [ "$(wc -l <"$HOME/tries")" -lt 3 ] || { echo Done.; exit 0; }
echo "E: Could not get lock /var/lib/apt/lists/lock. It is held by process 7 (apt-get)"; exit 100`
	must(t, w.s.Prepare(t.Context(), "srv_1"))
	if got := w.s.get("srv_1").view(0); got.State != "ready" || !got.Job.OK || !strings.Contains(got.Job.Output, "busy with an update") || strings.Count(f.read("root/tries"), "x") != 3 {
		t.Errorf("%+v %+v", got, got.Job)
	}
	if got := f.read("root/keys"); strings.Trim(got, "x\n") != "" || got == "" {
		t.Errorf("apps may ask for the keys of the machine: %q", got)
	}

	// The security check reaches it, and one that is away only has a name.
	far := w.s.Far()
	if len(far) != 1 || far[0].ID != "srv_1" || far[0].Run == nil {
		t.Fatalf("%+v", far)
	}
	var said strings.Builder
	must(t, far[0].Run(t.Context(), "echo here", &said))
	v = w.s.get("srv_1")
	v.mu.Lock()
	v.online = false
	v.mu.Unlock()
	if far = w.s.Far(); said.String() != "here\n" || far[0].Name == "" || far[0].Run != nil {
		t.Errorf("%q %+v", said.String(), far)
	}
}

func TestPrepareTwiceAtOnce(t *testing.T) {
	w, f := newWorld(t), newFresh(t)
	f.start(w.s, "")
	f.withDocker()
	f.join(w.s)
	installScript = `echo x >>"$HOME/tries"; while [ ! -e "$HOME/go" ]; do sleep 0.05; done`
	over := make(chan error, 2)
	go func() { over <- w.s.Prepare(t.Context(), "srv_1") }()
	eventually(t, "the installer", func() bool { return f.read("root/tries") != "" })
	w.refused("already_running", "POST", "/servers/srv_1/prepare", nil)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := w.s.Prepare(ctx, "srv_1"); !errors.Is(err, context.Canceled) {
		t.Error(err)
	}
	f.start(w.s, "") // a proof again: whoever only waits takes it away too
	go func() { over <- w.s.Prepare(t.Context(), "srv_1") }()
	eventually(t, "no proof", func() bool { return f.read("root/.gocker-proof") == "" })
	f.write("root/go", "")
	must(t, <-over)
	must(t, <-over)
	if n := strings.Count(f.read("root/tries"), "x"); n > 2 { // two when the second came after the end of the first
		t.Error(n)
	}

	// Nobody works on it while the service does not run, so nobody may wait for it either.
	w.ok("POST", "/servers/srv_1/prepare", nil)
	if w.s.get("srv_1").view(0).Job.Running {
		t.Error("runs forever")
	}
}

func TestPrepareEndsWithTheServer(t *testing.T) {
	w, f := newWorld(t), newFresh(t)
	f.start(w.s, "")
	f.join(w.s)
	installScript = `echo x >"$HOME/tries"; while [ ! -e "$HOME/go" ]; do sleep 0.05; done`
	defer f.write("root/go", "")
	over := make(chan error, 1)
	go func() { over <- w.s.Prepare(t.Context(), "srv_1") }()
	eventually(t, "the installer", func() bool { return f.read("root/tries") != "" })
	must(t, w.s.Leave(t.Context(), "srv_1"))
	wantCode(t, <-over, "no_server")
}
