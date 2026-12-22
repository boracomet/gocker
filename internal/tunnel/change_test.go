package tunnel

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/boracomet/gocker/internal/core"
)

type serverView struct {
	Config, Path string
	Steps        []Step
}

// Adding or removing a device changes nothing in a tunnel that runs, so the page must then show how to hand
// the new settings over. Installing and starting it a second time would do nothing.
func TestRunningTunnelLearnsAboutDevices(t *testing.T) {
	p := newPanel(t, "127.0.0.1:7878")
	p.ok("POST", "/tunnel", obj{"endpoint": "8.8.8.8", "network": "10.77.0.0/24"}, nil)
	p.ok("PUT", "/access", accessSettings{Mode: modeTunnel}, nil)
	var c serverView
	p.ok("GET", "/tunnel/server-config", nil, &c)
	if text := flat(t, c.Steps); !strings.Contains(text, "apt install") || strings.Contains(text, "syncconf") {
		t.Errorf("before the tunnel runs: %s", text)
	}

	p.s.interfaces, p.taken[51820] = ifs("127.0.0.1/8", "10.77.0.1/24"), true
	var a, b peerAnswer
	p.ok("POST", "/tunnel/peers", obj{"name": "phone", "os": "ios"}, &a)
	p.ok("POST", "/tunnel/peers", obj{"name": "lost", "os": "ios"}, &b)
	if text := flat(t, a.Steps); !strings.Contains(text, `"link":"http://localhost:7878/#/access/devices"`) || !strings.Contains(text, "second tab") {
		t.Errorf("a new device: %s", text)
	}
	p.ok("GET", "/tunnel/server-config", nil, &c)
	if text := flat(t, c.Steps); !strings.Contains(text, "wg syncconf gocker") || !strings.Contains(text, "cat > /etc/wireguard/gocker.conf") || strings.Contains(text, "apt install") || strings.Contains(text, "ufw allow") || strings.Contains(text, "restart wg-quick") {
		t.Errorf("a running tunnel: %s", text)
	}
	p.ok("GET", "/tunnel/server-config?os=windows", nil, &c) // the tunnel that runs is on another system
	if text := flat(t, c.Steps); !strings.Contains(text, "Download the Windows installer") {
		t.Errorf("another system: %s", text)
	}

	// Whoever may ask the tunnel sees at once that it does not know the changes yet.
	list := func() (v tunnelView) { p.ok("GET", "/tunnel", nil, &v); return v }
	keys := map[string]string{}
	peers, err := p.s.peers(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range peers {
		keys[d.Name] = d.publicKey
	}
	outdated := func(v tunnelView) bool {
		return strings.Contains(v.Status.Message.EN, "newest changes") && len(v.Steps) == 1 && strings.HasSuffix(v.Steps[0].Link, "/#/access/devices")
	}
	if v := list(); len(v.Steps) != 0 || outdated(v) {
		t.Errorf("not known: %+v", v)
	}
	p.live = map[string]int64{keys["phone"]: 1_700_000_000_000}
	if v := list(); !outdated(v) || v.Peers[0].LastHandshake+v.Peers[1].LastHandshake != 1_700_000_000_000 {
		t.Errorf("a device is missing: %+v", v)
	}
	p.live[keys["lost"]] = 0
	if v := list(); outdated(v) {
		t.Errorf("all devices are known: %+v", v)
	}
	var d struct{ Steps []Step }
	p.ok("DELETE", "/tunnel/peers/"+b.Item.ID, nil, &d)
	if v := list(); !outdated(v) || len(d.Steps) != 1 || d.Steps[0].Link == "" {
		t.Errorf("a removed device still gets in: %+v, %+v", v, d)
	}
	p.ok("POST", "/tunnel/peers", obj{"name": "new", "os": "ios"}, nil)
	if v := list(); !outdated(v) {
		t.Errorf("as many devices as before, but not the same ones: %+v", v)
	}
}

func TestParseHandshakes(t *testing.T) {
	keys := "wg0\tother=\ngocker\tours=\n"
	got, ok := parseHandshakes(keys, "wg0\tx=\t5\ngocker\ta=\t1700000000\ngocker\tb=\t0\n", "ours=")
	if !ok || len(got) != 2 || got["a="] != 1_700_000_000_000 || got["b="] != 0 {
		t.Errorf("%v %v", got, ok)
	}
	if got, ok := parseHandshakes(keys, "", "ours="); !ok || len(got) != 0 {
		t.Errorf("no devices: %v %v", got, ok)
	}
	for _, c := range [][2]string{{"", ""}, {"wg0\tother=\n", "wg0\tx=\t5\n"}, {keys, "gocker\ta=\tsoon\n"}} {
		if _, ok := parseHandshakes(c[0], c[1], "ours="); ok {
			t.Errorf("%q is no answer about our tunnel", c)
		}
	}
}

// Somebody with two servers uses both from one laptop.
func TestTwoServersOnOneDevice(t *testing.T) {
	networks, files := map[string]bool{}, map[string]bool{}
	for range 3 {
		p := newPanel(t, "127.0.0.1:7878")
		var v tunnelView
		p.ok("GET", "/tunnel", nil, &v)
		networks[v.Network] = true
		p.ok("POST", "/tunnel", obj{"endpoint": "8.8.8.8", "network": v.Network}, &v)
		for _, name := range []string{"laptop", "laptop-again"} {
			var a peerAnswer
			p.ok("POST", "/tunnel/peers", obj{"name": name, "os": "linux"}, &a)
			files[a.FileName] = true
			name := strings.TrimSuffix(a.FileName, ".conf")
			text := flat(t, a.Steps)
			if len(name) > 15 || !strings.Contains(text, "/etc/wireguard/"+a.FileName) || !strings.Contains(text, "wg-quick up "+name) || strings.Contains(text, "/gocker.conf") {
				t.Errorf("%s: %s", a.FileName, text)
			}
		}
	}
	if len(networks) != 3 || len(files) != 6 {
		t.Errorf("networks %v, files %v", networks, files)
	}
}

func TestPortInUse(t *testing.T) {
	p := newPanel(t, "127.0.0.1:7878")
	p.taken[51820], p.taken[51821] = true, true // for example wg0
	var v tunnelView
	if p.ok("GET", "/tunnel", nil, &v); v.Port != 51822 {
		t.Errorf("suggested port %d", v.Port)
	}
	p.refused(400, "port_in_use", "port", "POST", "/tunnel", obj{"endpoint": "8.8.8.8", "port": 51820})
	if p.ok("POST", "/tunnel", obj{"endpoint": "8.8.8.8"}, &v); v.Port != 51822 {
		t.Errorf("chosen port %d", v.Port)
	}
	p.taken[51822] = true // our own tunnel now
	p.ok("POST", "/tunnel", obj{"endpoint": "8.8.4.4", "port": 51822}, nil)
	p.refused(400, "port_in_use", "port", "POST", "/tunnel", obj{"endpoint": "8.8.4.4", "port": 51821})
}

// Links in mails follow the network, and every device trusts what answers at the endpoint.
func TestOnlyOwnersMoveTheTunnel(t *testing.T) {
	p := newPanel(t, "127.0.0.1:7878")
	p.ok("PUT", "/access", accessSettings{Mode: modeTunnel, Allow: []string{"192.168.1.0/24"}}, nil)
	owner, helper := p.user, &core.Principal{UserID: "user_2", Caps: []core.Cap{core.CapNetwork}}
	url := p.s.PanelURL()
	p.user = helper
	p.refused(403, "forbidden", "", "POST", "/tunnel", obj{"endpoint": "8.8.8.8", "network": "10.0.0.248/29"})
	p.user = owner
	p.ok("POST", "/tunnel", obj{"endpoint": "8.8.8.8", "network": "10.77.0.0/24"}, nil)
	p.user = helper
	p.refused(403, "forbidden", "", "POST", "/tunnel", obj{"endpoint": "8.8.8.8", "network": "10.0.0.248/29"})
	p.refused(403, "forbidden", "", "POST", "/tunnel", obj{"endpoint": "198.51.100.66"})
	p.ok("POST", "/tunnel", obj{"endpoint": "8.8.8.8", "port": 4500}, nil)
	p.ok("POST", "/tunnel/peers", obj{"name": "phone", "os": "ios"}, nil)
	if got := p.s.PanelURL(); url != "http://192.168.1.10:7878" || got != "http://10.77.0.1:7878" {
		t.Errorf("%s, %s", url, got)
	}
}

func TestSuggestedEndpoint(t *testing.T) {
	p := newPanel(t, "127.0.0.1:7878")
	for want, own := range map[string][]string{
		"":             {"192.168.1.10/24", "2a02:ff0:1:2:3df1:9ab2:7c11:9e02/64"}, // at home: that one is gone tomorrow
		"8.8.8.8":      {"10.0.0.5/16", "8.8.8.8/24", "2a00:1450::5/64"},
		"2a00:1450::5": {"2a00:1450::5/64"},
	} {
		p.s.interfaces = ifs(own...)
		var v tunnelView
		if p.ok("GET", "/tunnel", nil, &v); v.Endpoint != want {
			t.Errorf("%v: %q", own, v.Endpoint)
		}
		if want == "" {
			want = "SERVER"
		}
		if _, body := p.call("GET", "/tunnel/guide?method=ssh&os=linux", nil); !strings.Contains(string(body), " user@"+want+`"`) {
			t.Errorf("%v: the ssh guide does not name %s", own, want)
		}
	}
}

func TestMachineBehindRouter(t *testing.T) {
	const home = "If this machine is at home"
	for endpoint, want := range map[string]struct{ step, inside bool }{
		"192.168.1.10": {true, true}, "100.64.1.2": {true, true}, "198.18.0.1": {true, true},
		"8.8.4.4": {true, false}, "home.example.com": {true, false}, "8.8.8.8": {false, false},
	} {
		p := newPanel(t, "127.0.0.1:7878")
		if endpoint == "8.8.8.8" {
			p.s.interfaces = ifs("8.8.8.8/24")
		}
		var v tunnelView
		p.ok("POST", "/tunnel", obj{"endpoint": endpoint, "network": "10.77.0.0/24"}, &v)
		var c serverView
		p.ok("GET", "/tunnel/server-config", nil, &c)
		checkSteps(t, "endpoint "+endpoint, c.Steps)
		if text := flat(t, c.Steps); strings.Contains(text, home) != want.step || strings.Contains(text, "works only inside this network") != want.inside || strings.Contains(v.Status.Message.EN, "works only inside this network") != want.inside {
			t.Errorf("%s: %q\n%s", endpoint, v.Status.Message.EN, text)
		}
	}
}

// A new address or port must also reach the devices and the running tunnel.
func TestChangedEndpoint(t *testing.T) {
	p := newPanel(t, "127.0.0.1:7878")
	var v tunnelView
	p.ok("POST", "/tunnel", obj{"endpoint": "8.8.8.8", "network": "10.77.0.0/24"}, nil)
	p.ok("POST", "/tunnel/peers", obj{"name": "phone", "os": "ios"}, nil)
	p.s.interfaces, p.taken[51820] = ifs("127.0.0.1/8", "10.77.0.1/24"), true
	p.ok("POST", "/tunnel", obj{"endpoint": "vpn.example.com", "port": 4500}, &v)
	checkSteps(t, "changed", v.Steps)
	if text := flat(t, v.Steps); !strings.Contains(text, "Endpoint = vpn.example.com:4500") || !strings.Contains(v.Status.Message.EN, "newest changes") {
		t.Errorf("devices: %q %s", v.Status.Message.EN, text)
	}
	var c serverView
	p.ok("GET", "/tunnel/server-config", nil, &c)
	if text := flat(t, c.Steps); !strings.Contains(text, "ufw allow 4500/udp") || !strings.Contains(text, "syncconf") {
		t.Errorf("server: %s", text)
	}
	p.taken[4500] = true
	if p.ok("POST", "/tunnel", obj{"endpoint": "vpn.example.com", "port": 4500}, &v); strings.Contains(flat(t, v.Steps), "Endpoint = ") {
		t.Error("nothing changed for the devices")
	}
}

// Commands for one system: what they must do and what they must not touch.
func TestCommandsPerSystem(t *testing.T) {
	p := newPanel(t, "127.0.0.1:7878")
	set := tunnelSettings{Endpoint: "8.8.8.8", Port: 51820, Network: "10.77.0.0/24"}
	all := func(os string) (out string) {
		steps := append(p.s.serverSteps(os, set, settingsHere(os)), refreshStep(os), p.s.undoServerStep(os, set))
		checkSteps(t, "server "+os, steps)
		for _, st := range steps {
			for _, c := range st.Commands {
				if c.OS != osWindows && c.OS != osMac && c.OS != osLinux && c.OS != osFreeBSD {
					t.Errorf("%s: the page does not know %q", os, c.OS)
				}
				out += c.Command + "\n"
			}
		}
		return out
	}
	// The service of FreeBSD stands for all tunnels of the machine; stopping it could lock somebody out.
	if bsd := all(osFreeBSD); strings.Contains(bsd, "service wireguard") || !strings.Contains(bsd, "wg-quick up gocker") || !strings.Contains(bsd, "wg-quick down gocker; sysrc wireguard_interfaces-=gocker") || strings.Count(bsd, "pfctl -f") != 2 {
		t.Errorf("freebsd:\n%s", bsd)
	}
	// Starting again must also work for a tunnel that is on.
	if linux := all(osLinux); !strings.Contains(linux, "systemctl restart wg-quick@gocker") || strings.Contains(linux, "enable --now") {
		t.Errorf("linux:\n%s", linux)
	}
	alpine := all(osAlpine)
	for _, never := range []string{"sudo", "systemctl", "apt ", "firewall-cmd"} {
		if strings.Contains(alpine, never) {
			t.Errorf("alpine has no %s:\n%s", never, alpine)
		}
	}
	if !strings.Contains(alpine, "apk add wireguard-tools") || !strings.Contains(alpine, "rc-service wg-quick.gocker restart") {
		t.Errorf("alpine:\n%s", alpine)
	}
	p.s.host = osAlpine
	for _, v := range []string{"", osLinux} {
		if os, ok := p.s.serverOS(v); !ok || os != osAlpine {
			t.Errorf("%q on Alpine: %s", v, os)
		}
	}
	checkSteps(t, "tailscale on Alpine", p.s.tailscaleGuide(osAlpine, osIOS).Steps)
}

func TestSaveScript(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil || runtime.GOOS == "windows" {
		t.Skip("needs a shell")
	}
	file := filepath.Join(t.TempDir(), "wireguard", "gocker.conf")
	save := func(in string) string {
		c := exec.Command(sh, "-c", saveScript(file))
		c.Stdin = strings.NewReader(in)
		if out, err := c.CombinedOutput(); err != nil {
			t.Fatalf("%v %s", err, out)
		}
		b, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	const good = "# x\n[Interface]\nPrivateKey = a\n"
	if got := save(good); got != good {
		t.Fatalf("saved %q", got)
	}
	if err := os.Chmod(file, 0o644); err != nil {
		t.Fatal(err)
	}
	if got := save(""); got != good {
		t.Fatalf("pasting nothing left %q", got)
	}
	save(good + "ListenPort = 1\n")
	if i, err := os.Stat(file); err != nil || i.Mode().Perm() != 0o600 {
		t.Errorf("others can read it: %v %v", i.Mode(), err)
	}
	if left, _ := filepath.Glob(file + ".*"); len(left) != 0 {
		t.Errorf("left behind: %v", left)
	}

	// The downloads folder has another name on a Turkish desktop.
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "xdg-user-dir"), []byte("#!/bin/sh\necho \"/home/a/İndirilenler\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	for dir, want := range map[string]string{bin: "/home/a/İndirilenler/f", t.TempDir(): "/home/a/Downloads/f"} {
		c := exec.Command(sh, "-c", "echo "+downloads+`f"`)
		c.Env = []string{"HOME=/home/a", "PATH=" + dir}
		if out, err := c.Output(); err != nil || strings.TrimSpace(string(out)) != want {
			t.Errorf("%q %v, want %s", out, err, want)
		}
	}
}

func TestTexts(t *testing.T) {
	p := newPanel(t, "127.0.0.1:7878")
	set := tunnelSettings{Endpoint: "8.8.8.8", Port: 51820, Network: "10.77.0.0/24"}
	// The apps are translated, so the Turkish text needs the words on a Turkish screen.
	for os, want := range map[string][]string{
		osIOS: {"QR kodundan ekle", "Dosya veya arşivden ekle"}, osAndroid: {"QR kodu okut", "Dosyadan veya arşivden içe aktar"},
		osMac: {"Tünelleri dosyadan içe aktar"}, osWindows: {"Tünelleri dosyadan içe aktar"},
	} {
		for _, w := range want {
			if !strings.Contains(importStep(os, "gocker-ab12").Body.TR, w) {
				t.Errorf("%s: %q is missing", os, w)
			}
		}
	}
	windows := saveServerStep(osWindows, settingsHere(osWindows)).Body.TR + refreshStep(osWindows).Body.TR + startServerStep(osWindows).Body.TR
	for _, w := range []string{"Tünel ekle", "Boş tünel ekle…", "Kaydet", "Düzenle", "Etkinleştir", "Devre dışı bırak"} {
		if !strings.Contains(windows, `"`+w+`"`) {
			t.Errorf("windows server: %q is missing", w)
		}
	}
	connect := func(os string) string { return p.s.connectStep(os, set, "gocker-ab12").Body.EN }
	if !strings.Contains(connect(osIOS), "one VPN at a time") || !strings.Contains(connect(osAndroid), "one VPN at a time") || !strings.Contains(connect(osLinux), "After a restart") || strings.Contains(connect(osMac), "After a restart") {
		t.Error("what ends the tunnel on a device is not said")
	}
	if v6 := set; strings.Contains(connect(osMac), "IPv6") {
		t.Error("an IPv4 server needs no hint")
	} else if v6.Endpoint = "2a00:1450::5"; !strings.Contains(p.s.connectStep(osMac, v6, "x").Body.EN, "IPv6") {
		t.Error("a network without IPv6 is not mentioned")
	}
	if g := flat(t, p.s.tailscaleGuide(osLinux, osIOS).Steps); !strings.Contains(g, "Disable Key Expiry") {
		t.Error("the server would drop out of the network after 180 days")
	}
	ssh := flat(t, p.s.sshGuide(osLinux, "8.8.8.8").Steps)
	for _, w := range []string{"-L 17878:127.0.0.1:7878 user@8.8.8.8", "http://gocker.localhost:17878", "ExitOnForwardFailure yes"} {
		if !strings.Contains(ssh, w) {
			t.Errorf("ssh: %q is missing", w)
		}
	}
	// The guide shows no settings, so it must say where they are; before the setup nothing is certain yet.
	var g guide
	p.ok("GET", "/tunnel/guide?method=wireguard&os=ios", nil, &g)
	if slices.ContainsFunc(g.Steps, func(s Step) bool { return len(s.Commands) > 0 }) {
		t.Errorf("commands before the setup: %+v", g.Steps)
	}
	p.ok("POST", "/tunnel", obj{"endpoint": "8.8.8.8"}, nil)
	p.ok("GET", "/tunnel/guide?method=wireguard&os=ios", nil, &g)
	if text := flat(t, g.Steps); !strings.Contains(text, `Private access → My devices and press \"Show the setup steps\"`) || strings.Contains(text, "Below these steps") {
		t.Errorf("where are the settings? %s", text)
	}
}
