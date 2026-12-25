package tunnel

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/boracomet/gocker/internal/auth"
	"github.com/boracomet/gocker/internal/core"
)

// box is a Linux server on which every program that changes something is a small script that writes down what it did.
type box struct {
	t               *testing.T
	root, home, bin string
}

func newBox(t *testing.T) *box {
	t.Helper()
	if _, err := exec.LookPath("sh"); err != nil || runtime.GOOS == "windows" {
		t.Skip("needs a shell")
	}
	b := &box{t, t.TempDir(), t.TempDir(), t.TempDir()}
	for _, dir := range []string{"run/systemd/system", "sys/class/net", "var/lib", "proc/net"} {
		if err := os.MkdirAll(filepath.Join(b.root, dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	b.program("uname", `echo Linux`)
	b.program("id", `echo "$FAKE_UID"`)
	b.program("sudo", `[ "$1" = -n ] && shift; FAKE_UID=0 exec "$@"`)
	b.program("wg", `case "$1" in
genkey) n=$(cat "$R/made" 2>/dev/null); n=$((${n:-0} + 1)); echo $n > "$R/made"; printf 'PRIVATE%036d=\n' $n ;;
pubkey) read -r k; case "$k" in *1=) echo "`+boxKeys[0]+`" ;; *) echo "`+boxKeys[1]+`" ;; esac ;;
show) [ ! -e "$NET" ] || sed -n 's/^ListenPort = //p' "$CONF" ;;
syncconf) [ ! -e "$R/stubborn" ] || exit 1; cp "$3" "$R/running" ;;
esac`)
	b.program("wg-quick", `case "$1" in strip) grep -v ^Address "$CONF" ;; down) rm -rf "$NET" ;; esac`)
	b.program("ip", `case "$*" in *route*) ;; *) [ ! -e "$NET" ] || echo "7: wg-gocker    inet $(cat "$NET/address") scope global wg-gocker"; [ ! -e "$R/panel" ] || echo "8: gocker    inet 10.77.5.1/24 scope global gocker" ;; esac`)
	b.program("systemctl", `case "$1" in
restart) [ ! -e "$R/stubborn" ] || exit 1; mkdir -p "$NET"; sed -n 's/^Address = //p' "$CONF" > "$NET/address"; cp "$CONF" "$R/running" ;;
disable) [ -e "$R/stubborn" ] || rm -rf "$NET" ;;
esac`)
	b.program("ufw", `[ "$1" != status ] || echo "Status: active"`)
	b.program("firewall-cmd", `[ "$1" != --state ]`)
	return b
}

var boxKeys = [2]string{"QUFBQUFBQUFBQUFBQUFBQUFBQUFBQUFBQUFBQUFBQUE=", "QkJCQkJCQkJCQkJCQkJCQkJCQkJCQkJCQkJCQkJCQkI="}

func (b *box) program(name, script string) {
	b.t.Helper()
	text := "#!/bin/sh\nR='" + b.root + "' NET='" + b.root + "/sys/class/net/wg-gocker' CONF='" + b.root + "/etc/wireguard/wg-gocker.conf'\necho \"" + name + " $*\" >> \"$R/log\"\n" + script + "\n"
	if err := os.WriteFile(filepath.Join(b.bin, name), []byte(text), 0o755); err != nil {
		b.t.Fatal(err)
	}
}

// shell runs a script as the panel does, with the paths of the system inside the box.
func (b *box) shell(ctx context.Context, uid, script string, out io.Writer) error {
	c := exec.CommandContext(ctx, "sh", "-s")
	c.Env = []string{"HOME=" + b.home, "PATH=" + b.bin + ":/usr/bin:/bin", "TMPDIR=" + b.home, "FAKE_UID=" + uid}
	c.Stdin, c.Stdout, c.Stderr = strings.NewReader(strings.ReplaceAll(script, ownPlace, "root='"+b.root+"'\n")), out, out
	return c.Run()
}

func (b *box) read(path string) string {
	raw, _ := os.ReadFile(filepath.Join(b.root, path))
	return string(raw)
}

func (b *box) touch(path, text string) {
	b.t.Helper()
	if err := os.WriteFile(filepath.Join(b.root, path), []byte(text), 0o644); err != nil {
		b.t.Fatal(err)
	}
}

func (b *box) conf() string { return b.read("etc/wireguard/wg-gocker.conf") }

func newOwn(t *testing.T, guest bool) (*doorsWorld, *box) {
	w, b := newDoors(t, "127.0.0.1:7878"), newBox(t)
	uid := "0"
	if guest {
		uid = "1000"
	}
	w.far.mu.Lock()
	w.far.guest = guest
	w.far.run = func(ctx context.Context, _, script string, out io.Writer) error {
		return b.shell(ctx, uid, script, out)
	}
	w.far.mu.Unlock()
	return w, b
}

type ownAnswered struct {
	Item          ownView
	Command, Link string
}

func (w *doorsWorld) own(id string) *ownView {
	w.t.Helper()
	for _, m := range w.view().Items {
		if m.ID == id {
			return m.Own
		}
	}
	return nil
}

// becomes waits for work that goes on in the background.
func (w *doorsWorld) becomes(id, state string) *ownView {
	w.t.Helper()
	var v *ownView
	for range 1200 {
		if v = w.own(id); v.State == state {
			return v
		}
		time.Sleep(50 * time.Millisecond)
	}
	w.t.Fatalf("it is %+v, and never %s", v, state)
	return nil
}

func (w *doorsWorld) until(what string, yes func() bool) {
	w.t.Helper()
	for range 1200 {
		if yes() {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	w.t.Fatal("never: " + what)
}

func (w *doorsWorld) device(id string) doorDevice {
	w.t.Helper()
	all := w.view().Devices
	return all[slices.IndexFunc(all, func(d doorDevice) bool { return d.ID == id })]
}

func TestOwnTunnel(t *testing.T) {
	w, b := newOwn(t, false)
	if v := w.own("srv_a"); v == nil || v.On || v.Endpoint != "203.0.113.7" || v.Port != 51820 || w.own("") != nil {
		t.Fatalf("before: %+v", v)
	}
	var a ownAnswered
	w.ok("POST", "/tunnel/servers/srv_a/own", obj{}, &a)
	if !a.Item.On || a.Command != "" || a.Item.Address != "10.77.5.194" || a.Item.SSH != 2222 {
		t.Errorf("%+v", a)
	}
	v := w.becomes("srv_a", ownRunning)
	if !v.Problem.IsZero() || !strings.Contains(v.Output, "Done.") || strings.Contains(v.Output, "PRIVATE") {
		t.Errorf("%+v", v)
	}
	log := b.read("log")
	for _, want := range []string{"ufw allow 51820/udp", "ufw allow in on wg-gocker", "systemctl enable wg-quick@wg-gocker", "systemctl restart wg-quick@wg-gocker"} {
		if !strings.Contains(log, want+"\n") {
			t.Errorf("%q was not done:\n%s", want, log)
		}
	}
	for _, f := range []string{"etc/wireguard/wg-gocker.conf", "etc/wireguard/wg-gocker.key"} {
		if i, err := os.Stat(filepath.Join(b.root, f)); err != nil || i.Mode().Perm() != 0o600 {
			t.Errorf("%s: %v %v", f, i, err)
		}
	}
	conf := b.conf()
	if !strings.HasPrefix(conf, "[Interface]\nPrivateKey = PRIVATE000000000000000000000000000000000001=\nAddress = 10.77.5.194/32\nListenPort = 51820\n\n# phone\n[Peer]\n") || strings.Contains(conf, "guest") || strings.Contains(conf, "PostUp") {
		t.Errorf("the settings there:\n%s", conf)
	}
	if !w.device(w.phone.ID).Renew || w.device(w.other.ID).Renew {
		t.Error("only the phone needs a new code")
	}

	// The new code leads there, with a key that only this device and this server have.
	var r peerAnswer
	w.ok("POST", "/tunnel/peers/"+w.phone.ID+"/renew", obj{"os": "ios"}, &r)
	if r.Item.ID != w.phone.ID || r.Item.Name != "phone" || !r.Item.Servers || r.Item.Address == w.phone.Address || r.FileName == deviceTunnel(w.phone.ID)+".conf" || r.QR == "" {
		t.Errorf("%+v", r.Item)
	}
	first, rest, two := strings.Cut(r.Config, "\n[Peer]\n")
	main, second, _ := strings.Cut(rest, "\n[Peer]\n")
	psk := field(t, second, "PresharedKey")
	if !two || !strings.Contains(first, "Address = "+r.Item.Address+"/32") || !strings.HasPrefix(second, "PublicKey = "+boxKeys[0]+"\n") ||
		!strings.Contains(second, "\nEndpoint = 203.0.113.7:51820\nAllowedIPs = 10.77.5.194/32\n") || psk == field(t, main, "PresharedKey") {
		t.Errorf("the file of the device:\n%s", r.Config)
	}
	want := fmt.Sprintf("# phone\n[Peer]\nPublicKey = %s\nPresharedKey = %s\nAllowedIPs = %s/32\n", publicOf(t, field(t, first, "PrivateKey")), psk, r.Item.Address)
	w.until("the server knows the new code", func() bool { return strings.HasSuffix(b.conf(), "\n\n"+want) })
	w.becomes("srv_a", ownRunning)
	if w.device(w.phone.ID).Renew {
		t.Error("it has a new code already")
	}
	if says(w.h.knock(w.phone.Address, "10.77.5.226:20022")) != "" || says(w.h.knock(r.Item.Address, "10.77.5.226:20022")) == "" {
		t.Error("the doors know the old address, or not the new one")
	}

	// Connections go on: no restart, the same key, and a way to the new address.
	log = b.read("log")
	if strings.Count(log, "restart") != 1 || strings.Count(log, "wg genkey") != 1 || !strings.Contains(log, "ip -4 route replace "+r.Item.Address+"/32 dev wg-gocker\n") || !strings.Contains(b.read("running"), r.Item.Address) || strings.Contains(b.read("running"), w.phone.Address+"/32") {
		t.Errorf("%s\n%s", log, b.read("running"))
	}

	// Nobody has to do anything when a device loses the right, or gets it, or goes; also while the doors are off.
	w.ok("PUT", "/tunnel/servers", obj{"on": false}, nil)
	w.ok("PATCH", "/tunnel/peers/"+w.phone.ID, obj{"servers": false}, nil)
	w.until("the phone is out", func() bool { return !strings.Contains(b.read("running"), "[Peer]") })
	var p struct{ Steps []Step }
	w.ok("PATCH", "/tunnel/peers/"+w.other.ID, obj{"servers": true}, &p)
	if text := flat(t, p.Steps); !strings.Contains(text, "new code") {
		t.Error(text)
	}
	w.until("the guest is in", func() bool { return strings.Contains(b.read("running"), w.other.Address+"/32") })
	w.ok("DELETE", "/tunnel/peers/"+w.other.ID, nil, nil)
	w.until("the guest is out", func() bool { return !strings.Contains(b.read("running"), "[Peer]") })
	w.becomes("srv_a", ownRunning)

	// The server cannot go while this is there.
	if err := w.s.OnServer(t.Context(), "srv_a"); !errors.Is(err, errOwnThere) || w.s.OnServer(t.Context(), "srv_b") != nil {
		t.Error(err)
	}
	var e struct {
		Command string
		Note    core.Text
	}
	w.ok("DELETE", "/tunnel/servers/srv_a/own", nil, &e)
	if e.Command != "" || !e.Note.IsZero() || w.s.OnServer(t.Context(), "srv_a") != nil || w.own("srv_a").On || b.conf() != "" || b.read("etc/wireguard/wg-gocker.key") != "" || b.read("var/lib/gocker-tunnel/state") != "" {
		t.Errorf("%+v", e)
	}
	if log := b.read("log"); !strings.Contains(log, "ufw delete allow 51820/udp\n") || !strings.Contains(log, "ufw delete allow in on wg-gocker\n") {
		t.Error("the port is still open")
	}
	w.refused(404, "not_found", "", "DELETE", "/tunnel/servers/srv_a/own", nil)
	if audit := w.audit(); !strings.Contains(audit, "tunnel.own.start") || !strings.Contains(audit, "tunnel.own.end") || !strings.Contains(audit, "tunnel.peer.renew") || strings.Contains(audit, psk) {
		t.Error(audit)
	}
}

// Without the rights of an administrator the panel leaves a script, and a person runs it.
func TestOwnByHand(t *testing.T) {
	w, b := newOwn(t, true)
	var a ownAnswered
	w.ok("POST", "/tunnel/servers/srv_b/own", obj{"endpoint": "b.example.com", "port": 51999}, &a)
	file := filepath.Join(b.home, ".gocker", "tunnel-srv_b.sh")
	if a.Command != `sudo sh "$HOME"/.gocker/tunnel-srv_b.sh` || !strings.HasSuffix(a.Link, "/#/servers/srv_b/terminal") || a.Item.State != ownUnknown {
		t.Errorf("%+v", a)
	}
	if i, err := os.Stat(file); err != nil || i.Mode().Perm() != 0o600 {
		t.Fatalf("%v %v", i, err)
	}
	if b.conf() != "" {
		t.Fatal("something was changed there")
	}
	byHand := func() string {
		t.Helper()
		var out strings.Builder
		if err := b.shell(t.Context(), "1000", a.Command+"\n", &out); err != nil {
			t.Fatalf("%v %s", err, out.String())
		}
		return out.String()
	}
	if out := byHand(); strings.Contains(out, "PRIVATE") {
		t.Error(out)
	}
	if _, err := os.Stat(file); err == nil {
		t.Error("the script with the keys is still there")
	}
	if v := w.own("srv_b"); v.State != ownRunning || v.Command != "" || !strings.Contains(b.conf(), "ListenPort = 51999\n") {
		t.Errorf("%+v", v)
	}

	// A removed device is still known there, and that is said.
	var d struct{ Steps []Step }
	w.ok("DELETE", "/tunnel/peers/"+w.phone.ID, nil, &d)
	if text := flat(t, d.Steps); !strings.Contains(text, "tunnel-srv_b.sh") || !strings.Contains(text, "name of srv_b") {
		t.Error(text)
	}
	w.until("the script waits", func() bool { return w.own("srv_b").Command == a.Command })
	if v := w.own("srv_b"); v.State != ownOutdated || !strings.Contains(v.Problem.EN, "can still connect") {
		t.Errorf("%+v", v)
	}
	byHand()
	if v := w.own("srv_b"); v.State != ownRunning || strings.Contains(b.conf(), "[Peer]") {
		t.Errorf("%+v\n%s", v, b.conf())
	}

	// Somebody switched it off over there.
	if err := os.RemoveAll(filepath.Join(b.root, "sys/class/net/wg-gocker")); err != nil {
		t.Fatal(err)
	}
	// The script is gone, so no line that needs it is shown before there is a new one.
	if v := w.own("srv_b"); v.State != ownFailed || v.Problem.EN != textOwnStopped.EN || v.Command != "" {
		t.Errorf("%+v", v)
	}
	w.ok("POST", "/tunnel/servers/srv_b/own", obj{"endpoint": "b.example.com", "port": 51999}, &a)
	if v := w.own("srv_b"); v.Command != a.Command || a.Command == "" {
		t.Errorf("%+v", v)
	}
	byHand()
	if v := w.own("srv_b"); v.State != ownRunning || v.Command != "" {
		t.Errorf("%+v", v)
	}

	var e struct {
		Command string
		Note    core.Text
	}
	w.ok("DELETE", "/tunnel/servers/srv_b/own", nil, &e)
	if !strings.HasPrefix(e.Command, "sudo sh -c '") || strings.Count(e.Command, "'") != 2 || strings.ContainsAny(e.Command, "\n") || strings.Contains(e.Command, "$root") || e.Note.IsZero() {
		t.Errorf("%+v", e)
	}
}

func TestOwnProblems(t *testing.T) {
	w, b := newOwn(t, false)
	try := func() *ownView {
		t.Helper()
		w.ok("POST", "/tunnel/servers/srv_a/own", obj{"port": 51821}, nil)
		return w.becomes("srv_a", ownFailed)
	}
	b.touch("proc/net/udp", "  sl  local_address rem_address\n  12: 00000000:CA6D 00000000:0000 07\n")
	if v := try(); !strings.Contains(v.Problem.EN, "51821") || b.conf() != "" {
		t.Errorf("a port in use: %+v", v)
	}
	b.touch("proc/net/udp", "  sl  local_address rem_address\n  12: 00000000:CA6C 00000000:CA6D 07\n")
	b.touch("panel", "")
	if v := try(); !strings.Contains(v.Problem.EN, "panel itself") {
		t.Errorf("the panel's machine: %+v", v)
	}
	_ = os.Remove(filepath.Join(b.root, "panel"))
	b.touch("stubborn", "")
	if v := try(); !strings.Contains(v.Problem.EN, "did not start") || w.device(w.phone.ID).Renew {
		t.Errorf("it does not start: %+v", v)
	}
	_ = os.Remove(filepath.Join(b.root, "stubborn"))
	if err := os.Remove(filepath.Join(b.root, "proc/net/udp")); err != nil {
		t.Fatal(err)
	}
	w.ok("POST", "/tunnel/servers/srv_a/own", obj{"port": 51821}, nil)
	w.becomes("srv_a", ownRunning)
	// Another port: the old one closes, and the devices need a new code.
	w.ok("POST", "/tunnel/servers/srv_a/own", obj{"port": 51900}, nil)
	w.until("the new port", func() bool { return strings.Contains(b.read("running"), "ListenPort = 51900") })
	w.becomes("srv_a", ownRunning)
	if log := b.read("log"); !strings.Contains(log, "ufw delete allow 51821/udp\n") || !w.device(w.phone.ID).Renew {
		t.Error(log)
	}
	// Two servers of the test share one box, so for srv_b this is the tunnel of another panel.
	before := b.conf()
	w.ok("POST", "/tunnel/servers/srv_b/own", obj{}, nil)
	if v := w.becomes("srv_b", ownFailed); !strings.Contains(v.Problem.EN, "Another Gocker panel") {
		t.Errorf("%+v", v)
	}
	w.ok("DELETE", "/tunnel/servers/srv_b/own", nil, nil)
	if b.conf() != before || w.own("srv_a").State != ownRunning {
		t.Error("the tunnel of somebody else was touched")
	}

	for field, in := range map[string]obj{"endpoint": {"endpoint": "a b"}, "port": {"port": 70000}} {
		w.refused(400, "bad_"+field, field, "POST", "/tunnel/servers/srv_a/own", in)
	}
	w.refused(400, "bad_endpoint", "endpoint", "POST", "/tunnel/servers/srv_a/own", obj{"endpoint": "10.77.5.194"})
	w.refused(404, "not_found", "", "POST", "/tunnel/servers/srv_x/own", obj{})
	w.refused(404, "not_found", "", "POST", "/tunnel/peers/peer_x/renew", obj{"os": "ios"})
	w.refused(400, "bad_os", "os", "POST", "/tunnel/peers/"+w.phone.ID+"/renew", obj{"os": "beos"})
}

// WireGuard is installed where it is missing.
func TestOwnInstalls(t *testing.T) {
	for _, dir := range []string{"/usr/sbin", "/usr/bin", "/sbin", "/bin"} { // where the script looks, too
		if _, err := os.Stat(filepath.Join(dir, "wg-quick")); err == nil {
			t.Skip("this machine has WireGuard")
		}
	}
	w, b := newOwn(t, false)
	quick := filepath.Join(b.bin, "wg-quick")
	if err := os.Rename(quick, quick+".later"); err != nil {
		t.Fatal(err)
	}
	b.program("apt-get", `[ "$1" != install ] || mv "`+quick+`.later" "`+quick+`"`)
	w.ok("POST", "/tunnel/servers/srv_a/own", obj{}, nil)
	w.becomes("srv_a", ownRunning)
	if !strings.Contains(b.read("log"), "apt-get install -y wireguard-tools\n") {
		t.Error(b.read("log"))
	}
}

// A try that failed waits longer and longer, but a device that is removed meanwhile does not wait with it.
func TestOwnTriesAgain(t *testing.T) {
	w, b := newOwn(t, false)
	w.ok("PATCH", "/tunnel/peers/"+w.other.ID, obj{"servers": true}, nil)
	w.ok("POST", "/tunnel/servers/srv_a/own", obj{}, nil)
	w.becomes("srv_a", ownRunning)
	b.touch("stubborn", "")
	w.ok("DELETE", "/tunnel/peers/"+w.phone.ID, nil, nil)
	if v := w.becomes("srv_a", ownFailed); !strings.Contains(v.Problem.EN, "can still connect") || !strings.Contains(v.Output, "problem=start") {
		t.Errorf("%+v", v)
	}
	runs := strings.Count(b.read("log"), "wg pubkey")
	_ = w.view()
	_ = w.view()
	if n := strings.Count(b.read("log"), "wg pubkey"); n != runs {
		t.Errorf("tried %d times at once", n-runs+1)
	}
	if err := os.Remove(filepath.Join(b.root, "stubborn")); err != nil {
		t.Fatal(err)
	}
	w.ok("DELETE", "/tunnel/peers/"+w.other.ID, nil, nil)
	w.becomes("srv_a", ownRunning)
	if strings.Contains(b.read("running"), "[Peer]") {
		t.Error(b.read("running"))
	}
}

// After a restart of the panel, and with a server that was away meanwhile.
func TestOwnCatchesUp(t *testing.T) {
	w, b := newOwn(t, false)
	w.ok("POST", "/tunnel/servers/srv_a/own", obj{}, nil)
	w.becomes("srv_a", ownRunning)
	w.stop()
	w.ok("DELETE", "/tunnel/peers/"+w.phone.ID, nil, nil)
	if !strings.Contains(b.conf(), "[Peer]") {
		t.Fatal("something ran although the panel is off")
	}
	w.open(w.s.o)
	w.begin()
	w.until("the server knows it", func() bool { return !strings.Contains(b.conf(), "[Peer]") })
}

// The panel's account is root there, but the script fails: the line has no sudo, which small systems lack.
func TestOwnEndFails(t *testing.T) {
	w, b := newOwn(t, false)
	w.ok("POST", "/tunnel/servers/srv_a/own", obj{}, nil)
	w.becomes("srv_a", ownRunning)
	b.program("systemctl", "")
	b.program("ip", "")
	var e struct {
		Command string
		Note    core.Text
	}
	w.ok("DELETE", "/tunnel/servers/srv_a/own", nil, &e)
	if !strings.HasPrefix(e.Command, "sh -c '") || e.Note.IsZero() {
		t.Errorf("%+v", e)
	}
	// The line can be run again, although the first try took the files away already.
	b.program("ip", `[ "$*" != "link del wg-gocker" ] || rm -rf "$NET"`)
	var out strings.Builder
	line := strings.NewReplacer(" /sys/", " "+b.root+"/sys/", " /etc/", " "+b.root+"/etc/", " /var/", " "+b.root+"/var/").Replace(e.Command)
	if err := b.shell(t.Context(), "0", line+"\n", &out); err != nil || !strings.Contains(out.String(), "Done.") {
		t.Errorf("%v %s", err, out.String())
	}
}

func TestOwnRights(t *testing.T) {
	w, _ := newOwn(t, false)
	routes := [][2]string{{"POST", "/tunnel/servers/srv_a/own"}, {"DELETE", "/tunnel/servers/srv_a/own"}, {"POST", "/tunnel/peers/" + w.phone.ID + "/renew"}}
	owner := w.user
	w.user = &core.Principal{UserID: "user_1", Caps: []core.Cap{core.CapNetwork}}
	for _, r := range routes {
		w.refused(403, "forbidden", "", r[0], r[1], obj{"os": "ios"})
	}
	key := *owner
	key.TokenID, key.Full = "tok_1", true
	w.user = &key
	w.s.o.Person = auth.RequirePerson()
	w.stop()
	w.open(w.s.o)
	for _, r := range routes {
		if code, body := w.call(r[0], r[1], obj{"os": "ios"}); code != 403 {
			t.Errorf("%v with a key: %d %s", r, code, body)
		}
	}
}

// A changed database must not add lines to a script that root runs or to a file of a device.
func TestDamagedOwn(t *testing.T) {
	w, _ := newOwn(t, false)
	w.ok("POST", "/tunnel/servers/srv_a/own", obj{}, nil)
	w.becomes("srv_a", ownRunning)
	w.stop()
	for _, set := range []string{"endpoint = 'a.example.com\nPostUp = reboot'", "port = 0", "public_key = 'x\nPostUp = reboot'"} {
		if _, err := w.s.o.Store.DB.Exec(`UPDATE tunnel_own SET endpoint = 'a.example.com', port = 51820, public_key = ?`, boxKeys[0]); err != nil {
			t.Fatal(err)
		}
		if _, err := w.s.o.Store.DB.Exec(`UPDATE tunnel_own SET ` + set); err != nil {
			t.Fatal(err)
		}
		if code, body := w.call("POST", "/tunnel/peers/"+w.phone.ID+"/renew", obj{"os": "ios"}); code != 500 || strings.Contains(string(body), "PostUp") {
			t.Errorf("%q: %d %s", set, code, body)
		}
		if _, script, _, err := w.s.ownScript(t.Context(), "srv_a"); err == nil || script != "" {
			t.Errorf("%q became a script", set)
		}
	}
	if _, err := w.s.o.Store.DB.Exec(`UPDATE tunnel_own SET server_id = 'x";reboot;"'`); err != nil {
		t.Fatal(err)
	}
	w.refused(404, "not_found", "", "DELETE", "/tunnel/servers/x%22%3Breboot%3B%22/own", nil)
}

func TestLongFileHasNoCode(t *testing.T) {
	for n, code := range map[int]bool{300: true, 1500: true, 1501: false, 20000: false} {
		got, err := qrDataURI(strings.Repeat("x", n))
		if err != nil || (got != "") != code {
			t.Errorf("%d characters: %v %v", n, got != "", err)
		}
	}
}

func TestPairKey(t *testing.T) {
	psk := newPresharedKey()
	a, err1 := pairKey(psk, "srv_a")
	b, err2 := pairKey(psk, "srv_b")
	if err1 != nil || err2 != nil || !validKey(a) || a == b || a == psk {
		t.Error(a, b, err1, err2)
	}
	if _, err := pairKey("x", "srv_a"); err == nil {
		t.Error("a damaged key was used")
	}
}

// The panel moved to a server that had a tunnel of its own.
func TestOwnTunnelHere(t *testing.T) {
	w := newDoors(t, "127.0.0.1:7878")
	if text := string(w.ok("GET", "/tunnel/server-config", nil, nil)); strings.Contains(text, "wg-gocker") {
		t.Error(text)
	}
	up, _ := w.s.interfaces()
	for name, list := range map[string][]iface{"before": nil, "after": up} {
		list = append(slices.Clone(list), iface{up: true, addrs: []netip.Prefix{netip.MustParsePrefix("10.77.5.194/32")}})
		w.stop()
		w.s.interfaces = func() ([]iface, error) { return list, nil }
		for _, path := range []string{"/tunnel/server-config", "/tunnel"} {
			if text := string(w.ok("GET", path, nil, nil)); strings.Count(text, "disable --now wg-quick@wg-gocker") != 1 {
				t.Errorf("%s the start, %s: %s", name, path, text)
			}
		}
	}
}

// Somebody made an interface with this name by hand. Neither the setup nor the end of a tunnel may touch it.
func TestOwnLeavesOthersAlone(t *testing.T) {
	w, b := newOwn(t, false)
	if err := os.MkdirAll(filepath.Join(b.root, "etc/wireguard"), 0o755); err != nil {
		t.Fatal(err)
	}
	b.touch("etc/wireguard/wg-gocker.conf", "mine")
	w.ok("POST", "/tunnel/servers/srv_a/own", obj{}, nil)
	if v := w.becomes("srv_a", ownFailed); !strings.Contains(v.Problem.EN, "End that tunnel first") {
		t.Errorf("%+v", v)
	}
	w.ok("DELETE", "/tunnel/servers/srv_a/own", nil, nil)
	if b.conf() != "mine" || strings.Contains(b.read("log"), "disable") {
		t.Errorf("%q\n%s", b.conf(), b.read("log"))
	}
}

// Started with wg-quick by hand, the interface does not end with its service.
func TestOwnEndsByHand(t *testing.T) {
	w, b := newOwn(t, false)
	w.ok("POST", "/tunnel/servers/srv_a/own", obj{}, nil)
	w.becomes("srv_a", ownRunning)
	b.program("systemctl", "")
	b.program("ip", `[ "$*" != "link del wg-gocker" ] || rm -rf "$NET"`)
	var e struct{ Command string }
	w.ok("DELETE", "/tunnel/servers/srv_a/own", nil, &e)
	if _, err := os.Stat(filepath.Join(b.root, "sys/class/net/wg-gocker")); err == nil || e.Command != "" {
		t.Errorf("the tunnel is still on: %q", e.Command)
	}
}

// The range of the tunnel cannot become so small that nobody could end these tunnels any more.
func TestOwnKeepsItsRoom(t *testing.T) {
	w, _ := newOwn(t, false)
	w.ok("DELETE", "/tunnel/peers/"+w.phone.ID, nil, nil)
	w.ok("DELETE", "/tunnel/peers/"+w.other.ID, nil, nil)
	w.ok("POST", "/tunnel/servers/srv_a/own", obj{}, nil)
	w.becomes("srv_a", ownRunning)
	small := obj{"endpoint": "8.8.8.8", "network": "10.78.5.0/28"}
	w.refused(409, "tunnel_too_small", "", "POST", "/tunnel", small)
	w.ok("DELETE", "/tunnel/servers/srv_a/own", nil, nil)
	w.ok("POST", "/tunnel", small, nil)
}

// A server that does not answer must not hold the person, nor the work on it, for ever.
func TestOwnByHandHasAnEnd(t *testing.T) {
	w, _ := newOwn(t, true)
	limited := make(chan bool, 9)
	w.far.mu.Lock()
	w.far.run = func(ctx context.Context, _, _ string, _ io.Writer) error {
		_, ok := ctx.Deadline()
		limited <- ok
		return errors.New("no answer")
	}
	w.far.mu.Unlock()
	w.ok("POST", "/tunnel/servers/srv_a/own", obj{}, nil)
	if !<-limited {
		t.Error("this could take for ever")
	}
}
