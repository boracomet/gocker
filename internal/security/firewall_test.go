package security

import (
	"context"
	"slices"
	"strings"
	"testing"
)

func commands(c *Check) string {
	var out []string
	for _, x := range c.Commands {
		out = append(out, x.Command)
	}
	return strings.Join(out, "\n")
}

// A firewall command that is built from a guessed SSH port locks people out of their server.
func TestFirewallWithoutKnownSSHPort(t *testing.T) {
	const main, cloud = "/etc/ssh/sshd_config", "/etc/ssh/sshd_config.d/50-cloud-init.conf"
	at := func(ports ...uint32) (out []listener) {
		for _, p := range ports {
			out = append(out, listener{ip: "0.0.0.0", port: p})
		}
		return out
	}
	for name, c := range map[string]struct {
		f     fake
		allow string // "" = the port is not known
	}{
		"default":                   {fake{files: map[string]string{main: ""}, ports: at(22)}, "22"},
		"port after an unread file": {fake{files: map[string]string{main: "Include /etc/ssh/sshd_config.d/*.conf\nPort 2222\n"}, denied: []string{cloud}, ports: at(2222)}, "2222"},
		"port in an unread file":    {fake{files: map[string]string{main: "Include /etc/ssh/sshd_config.d/*.conf\n"}, denied: []string{cloud}, ports: at(2222)}, ""},
		"listen address":            {fake{files: map[string]string{main: "ListenAddress 0.0.0.0:2222\n"}, ports: at(2222)}, "2222"},
		"openSUSE":                  {fake{files: map[string]string{"/usr/etc/ssh/sshd_config": "Include /etc/ssh/sshd_config.d/*.conf\n", "/etc/ssh/sshd_config.d/port.conf": "Port 2222\n"}, ports: at(2222)}, "2222"},
		"systemd socket":            {fake{files: map[string]string{main: ""}, ports: at(2222)}, ""},
		"no settings found":         {fake{ports: at(22)}, ""},
		"seen running":              {fake{admin: true, ports: []listener{{ip: "::", port: 2200, process: "sshd"}, {ip: "127.0.0.1", port: 6010, process: "sshd"}}}, "2200"},
	} {
		c.f.goos = "linux"
		if c.f.admin {
			c.f.output = map[string]string{"nft list ruleset": ""}
		}
		c.f.files = withFile(c.f.files, "/etc/ufw/ufw.conf", "ENABLED=no\n")
		for on, prefix := range map[string]string{"systemctl enable --now firewalld": "firewall-offline-cmd --add-port=", "ufw enable": "ufw allow "} {
			c.f.programs = []string{"apt-get", "ufw"}
			if on != "ufw enable" {
				c.f.programs = []string{"dnf", "firewall-cmd"}
			}
			got := firewall(context.Background(), c.f.env())
			all, port := commands(got), c.allow
			if port == "" {
				port = "PORT"
			}
			if got.Status != "bad" || !strings.Contains(all, "sudo "+prefix+port+"/tcp") || strings.Contains(all, on) != (c.allow != "") {
				t.Errorf("%s, %s: %s\n%s", name, on, got.Status, all)
			}
			if c.allow == "" && (!strings.Contains(all, "SSH_CONNECTION") || strings.Contains(all, prefix+"22/tcp")) {
				t.Errorf("%s: no way to find the port\n%s", name, all)
			}
		}
	}
}

func withFile(files map[string]string, name, text string) map[string]string {
	out := map[string]string{name: text}
	for k, v := range files {
		out[k] = v
	}
	return out
}

func TestFirewallKeepsPrivateAccess(t *testing.T) {
	ctx := context.Background()
	f := fake{goos: "linux", programs: []string{"apt-get", "ufw"}, ports: anySSH, files: map[string]string{"/etc/ufw/ufw.conf": "", "/etc/ssh/sshd_config": ""},
		private: private{tunnel: 51820, panel: "7878", networks: []string{"10.77.0.0/24", "fd00::/64"}}}
	order := func(name string, c *Check, want ...string) {
		all := commands(c)
		at := -1
		for _, w := range want {
			i := strings.Index(all, w)
			if i <= at {
				t.Errorf("%s: %q is missing or comes too late in\n%s", name, w, all)
			}
			at = max(at, i)
		}
	}
	order("ufw", firewall(ctx, f.env()), "ufw allow 22/tcp", "ufw allow 51820/udp", "ufw allow from 10.77.0.0/24 to any port 7878 proto tcp", "ufw enable")
	f.programs = []string{"dnf", "firewall-cmd"}
	order("firewalld", firewall(ctx, f.env()), "--add-port=51820/udp", `family="ipv4" source address="10.77.0.0/24" port port="7878"`, `family="ipv6" source`, "enable --now firewalld")
	f.goos, f.files = "freebsd", map[string]string{"/etc/rc.conf": "sshd_enable=YES\n", "/etc/ssh/sshd_config": ""}
	order("pf", firewall(ctx, f.env()), "{ 22 } flags any", "proto udp to port 51820", "from 10.77.0.0/24 to port 7878", "service pf start")
	f.goos, f.output = "windows", map[string]string{`powershell.exe -NoProfile -NonInteractive -Command Get-NetFirewallProfile | ForEach-Object { "$($_.Name)=$($_.Enabled)" }`: "Public=False\r\n"}
	order("windows", firewall(ctx, f.env()), "-LocalPort 51820", "-RemoteAddress 10.77.0.0/24 -LocalPort 7878", "-Enabled True")

	// The doors to the servers stay open too, but only while there are any.
	for want, change := range map[string]func(){
		"ufw allow in on gocker to 10.77.0.224/27 port 20001:65535 proto tcp": func() {
			f.goos, f.programs, f.files = "linux", []string{"apt-get", "ufw"}, map[string]string{"/etc/ufw/ufw.conf": "", "/etc/ssh/sshd_config": ""}
		},
		`source address="10.77.0.0/24" destination address="10.77.0.224/27" port port="20001-65535" protocol="tcp" accept`: func() {
			f.goos, f.programs, f.files = "linux", []string{"dnf", "firewall-cmd"}, map[string]string{"/etc/ssh/sshd_config": ""}
		},
		"pass in on gocker proto tcp to 10.77.0.224/27 port 20001:65535": func() {
			f.goos, f.files = "freebsd", map[string]string{"/etc/rc.conf": "sshd_enable=YES\n", "/etc/ssh/sshd_config": ""}
		},
		"-LocalAddress 10.77.0.224/27 -LocalPort 20001-65535": func() { f.goos = "windows" },
	} {
		change()
		f.private.doors, f.private.devices = "", ""
		if all := commands(firewall(ctx, f.env())); strings.Contains(all, "20001") {
			t.Errorf("a way to servers nobody asked for:\n%s", all)
		}
		f.private.doors, f.private.devices = "10.77.0.224/27", "10.77.0.0/24"
		order(f.goos, firewall(ctx, f.env()), want)
	}

	// When the settings could not be read, a command may be missing: do not offer the last step.
	e := f.env()
	e.private = func(context.Context) (private, bool) { return private{}, false }
	if all := commands(firewall(ctx, e)); strings.Contains(all, "Set-NetFirewallProfile") {
		t.Error(all)
	}
}

func TestPrivateAccessSettings(t *testing.T) {
	s, ctx := newService(t), context.Background()
	mode := "local"
	s.o.Access = func() string { return mode }
	if p, ok := s.private(ctx); !ok || p.tunnel != 0 || len(p.networks) != 0 {
		t.Errorf("nothing set up: %+v %v", p, ok)
	}
	for key, v := range map[string]any{"tunnel": map[string]any{"endpoint": "x", "port": 51820, "network": "10.77.0.0/24", "publicKey": "k"},
		"access": map[string]any{"mode": "tunnel", "allow": []string{"192.168.1.0/24", "x; reboot"}}} {
		if err := s.o.Store.SetSetting(ctx, key, v); err != nil {
			t.Fatal(err)
		}
	}
	if p, ok := s.private(ctx); !ok || p.tunnel != 51820 || len(p.networks) != 0 {
		t.Errorf("local mode: %+v %v", p, ok)
	}
	mode = "tunnel"
	doors := "10.77.0.224/27"
	s.o.Doors = func() string { return doors }
	if p, ok := s.private(ctx); !ok || p.doors != doors || p.devices != "10.77.0.0/24" {
		t.Errorf("doors: %+v %v", p, ok)
	}
	doors = ""
	if p, ok := s.private(ctx); !ok || p.doors != "" {
		t.Errorf("no doors: %+v %v", p, ok)
	}
	if p, ok := s.private(ctx); !ok || p.panel != "7878" || !slices.Equal(p.networks, []string{"10.77.0.0/24", "192.168.1.0/24"}) {
		t.Errorf("tunnel mode: %+v %v", p, ok)
	}
}

const (
	debianEmpty = `table inet filter {
	chain input {
		type filter hook input priority filter; policy accept;
	}

	chain forward {
		type filter hook forward priority filter; policy drop;
	}
}
`
	fail2banOnly = `table inet f2b-table {
	set addr-set-sshd {
		type ipv4_addr
		elements = { 203.0.113.5,
			     203.0.113.6 }
	}

	chain f2b-chain {
		type filter hook input priority filter - 1; policy accept;
		tcp dport 22 ip saddr @addr-set-sshd reject with icmp port-unreachable
	}
}
`
	policyDrop = `table inet filter {
	chain input {
		type filter hook input priority filter; policy drop;
		ct state vmap { established : accept, related : accept, invalid : drop }
		tcp dport { 22, 80, 443 } accept
	}
}
`
	lastReject = `table inet firewalld {
	chain filter_INPUT {
		type filter hook input priority filter + 10; policy accept;
		iifname "lo" accept
		jump filter_INPUT_ZONES
		ct state invalid log prefix "STATE: " drop
		counter packets 3 bytes 180 log prefix "FINAL: " level info reject with icmpx admin-prohibited
	}

	chain filter_INPUT_ZONES {
		iifname "eth0" goto filter_IN_public
	}
}
`
	throughJump = `table ip filter {
	chain INPUT {
		type filter hook input priority filter; policy accept;
		counter packets 1 bytes 60 jump own
	}

	chain own {
		tcp dport 22 accept
		drop
	}
}
`
	otherTable = `table ip a {
	chain INPUT {
		type filter hook input priority filter; policy accept;
		jump own
	}

	chain own {
		tcp dport 22 accept
	}
}
table ip b {
	chain own {
		drop
	}
}
`
	acceptFirst = `table ip filter {
	chain INPUT {
		type filter hook input priority filter; policy drop;
		accept
	}
}
`
)

// Only rules that close the machine count as a firewall, not the word "drop" somewhere.
func TestFirewallRules(t *testing.T) {
	for name, c := range map[string]struct {
		nft, iptables string
		want          string
	}{
		"empty":            {"", "-P INPUT ACCEPT\n-P FORWARD DROP\n", "warn"},
		"debian's file":    {debianEmpty, "", "warn"},
		"fail2ban only":    {fail2banOnly + debianEmpty, "", "warn"},
		"policy drop":      {policyDrop + fail2banOnly, "", "ok"},
		"last rule":        {lastReject, "", "ok"},
		"through a jump":   {throughJump, "", "ok"},
		"another table":    {otherTable, "", "warn"},
		"accepts first":    {acceptFirst, "", "warn"},
		"iptables policy":  {"", "-P INPUT DROP\n-A INPUT -p tcp -m tcp --dport 22 -j ACCEPT\n", "ok"},
		"iptables reject":  {"", "-P INPUT ACCEPT\n-A INPUT -i lo -j ACCEPT\n-A INPUT -j REJECT --reject-with icmp-host-prohibited\n", "ok"},
		"iptables one ban": {"", "-P INPUT ACCEPT\n-N f2b\n-A INPUT -p tcp -j f2b\n-A f2b -s 203.0.113.5/32 -j REJECT\n-A f2b -j RETURN\n", "warn"},
		"iptables chains":  {"", "-P INPUT ACCEPT\n-N in\n-N no\n-A INPUT -m comment --comment \"my own\" -j in\n-A in -p tcp --dport 22 -j ACCEPT\n-A in -j LOG\n-A in -g no\n-A no -j DROP\n", "ok"},
	} {
		f := fake{goos: "linux", admin: true, programs: []string{"systemctl", "apt-get"}, output: map[string]string{
			"systemctl is-active nftables": "active\n", "nft list ruleset": c.nft,
		}}
		if c.iptables != "" {
			f.output["iptables -S"] = c.iptables
		}
		if got := firewall(context.Background(), f.env()); got.Status != c.want {
			t.Errorf("%s: %s, want %s", name, got.Status, c.want)
		}
	}
	// A service that loads rules says nothing about them, and a normal account cannot look.
	f := fake{goos: "linux", programs: []string{"systemctl"}, output: map[string]string{"systemctl is-active nftables": "active\n"}}
	if got := firewall(context.Background(), f.env()); got.Status != "unknown" {
		t.Error("not root:", got.Status)
	}
}

func TestFirewallOfOtherSystems(t *testing.T) {
	ctx := context.Background()
	bsd := fake{goos: "freebsd", files: map[string]string{"/etc/rc.conf": "firewall_enable=\"YES\"\nfirewall_type=\"open\"\n"}}
	if c := firewall(ctx, bsd.env()); c.Status != "bad" {
		t.Error("open ipfw", c.Status)
	}
	bsd.files["/etc/rc.conf.local"] = "firewall_type=\"workstation\"\n"
	if c := firewall(ctx, bsd.env()); c.Status != "ok" {
		t.Error("closed ipfw", c.Status)
	}
	// NixOS and others without a package manager we know: no commands for a ufw that is not there.
	nix := fake{goos: "linux", programs: []string{"systemctl"}, output: map[string]string{"systemctl is-active firewall": "active\n"}}
	if c := firewall(ctx, nix.env()); c.Status != "unknown" || strings.Contains(commands(c), "ufw") {
		t.Error(c.Status, commands(c))
	}
	nix.files = map[string]string{"/etc/NIXOS": ""}
	if c := firewall(ctx, nix.env()); c.Status != "ok" {
		t.Error("NixOS", c.Status)
	}
}
