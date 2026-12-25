package servers

import (
	"bytes"
	"context"
	"errors"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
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
	if !strings.HasPrefix(script, "#!/bin/sh\n") || len(script) > 4<<10 || strings.ContainsAny(script, "@") && strings.Contains(script, "@/") || strings.Contains(script, "{key}") ||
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

	key, err := w.s.Key()
	must(t, err)
	f.write("root/.ssh/authorized_keys", key+"\n")
	wantCode(t, until(3), "server_unproven")
	f.write("root/.gocker-proof", "half\n")
	wantCode(t, until(3), "server_unproven")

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

func TestJoinRented(t *testing.T) {
	w, f := newWorld(t), newFresh(t)
	must(t, w.s.Free(" Rented "))
	wantCode(t, w.s.Free(""), "bad_name")
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			if err := w.s.Join(t.Context(), f.joining()); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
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

	w.open() // like after a restart
	must(t, w.s.Join(t.Context(), f.joining()))
	if len(w.s.list()) != 1 {
		t.Error(w.s.list())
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
