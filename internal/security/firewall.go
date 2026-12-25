package security

import (
	"context"
	"errors"
	"io/fs"
	"strconv"
	"strings"

	"github.com/boracomet/gocker/internal/core"
)

var (
	fwTitle = core.T("Firewall", "Güvenlik duvarı")
	fwWhy   = core.T("A firewall keeps everything closed that you did not open on purpose.", "Güvenlik duvarı, bilerek açmadığınız her şeyi kapalı tutar.")
	fwFix   = core.T("Allow SSH first, then turn the firewall on, and keep your current SSH window open while you test.", "Önce SSH'ye izin verin, sonra güvenlik duvarını açın ve denerken mevcut SSH pencerenizi kapatmayın.")
	pfFix   = core.T("Allow SSH first, then turn the firewall on and test it with a second SSH window. Your current window may freeze at that moment; that is normal. If the second one does not connect, open your provider's console and run: service pf stop",
		"Önce SSH'ye izin verin, sonra güvenlik duvarını açıp ikinci bir SSH penceresiyle deneyin. Mevcut pencereniz o anda donabilir; bu normaldir. İkincisi bağlanamazsa sağlayıcınızın konsolunu açıp şunu çalıştırın: service pf stop")
)

// private is what a firewall must let in so that private access to the panel keeps working.
type private struct {
	tunnel   int      // the tunnel's UDP port, 0 = no tunnel
	panel    string   // the panel's TCP port
	networks []string // who may open the panel, e.g. 10.77.0.0/24
	doors    string   // where devices of the tunnel reach the servers, e.g. 10.77.0.224/27, "" = they do not
	devices  string   // the network of these devices
}

// The name and the ports are those of internal/tunnel.
const tunnelName, firstDoor, lastDoor = "gocker", "20001", "65535"

// plan is how to turn a firewall on without locking anybody out.
type plan struct {
	fix  core.Text
	cmds []Command
}

func firewallOn(name string) *Check {
	c := okay(core.Tf("A firewall is on (%s)", "Güvenlik duvarı açık (%s)", name), fwWhy)
	c.firewall = name
	return c
}

func firewallOff(p plan) *Check {
	return bad(core.T("The firewall is off", "Güvenlik duvarı kapalı"), fwWhy, p.fix, p.cmds...)
}

func firewallUnknown(p plan) *Check {
	fix := core.T("Check the rules yourself. Your server provider may also run a firewall in front of the machine.", "Kuralları kendiniz kontrol edin. Sunucu sağlayıcınız makinenin önünde bir güvenlik duvarı da işletiyor olabilir.")
	if !p.fix.IsZero() {
		fix = core.Join(" ", fix, p.fix)
	}
	return unknown(fwTitle, core.T("We could not see whether a firewall is on; reading the raw rules needs administrator rights.", "Güvenlik duvarının açık olup olmadığını göremedik; ham kuralları okumak yönetici yetkisi ister."), fix, p.cmds...)
}

// tool is a firewall program that is set up with one command per opening.
type tool struct {
	port func(port, proto string) string
	from func(network, port string) string
	door func(p private) string
	web  string
	on   string
}

var ufw = tool{
	port: func(port, proto string) string { return "ufw allow " + port + "/" + proto },
	from: func(network, port string) string {
		return "ufw allow from " + network + " to any port " + port + " proto tcp"
	},
	door: func(p private) string {
		return "ufw allow in on " + tunnelName + " to " + p.doors + " port " + firstDoor + ":" + lastDoor + " proto tcp"
	},
	web: "ufw allow 80,443/tcp",
	on:  "ufw enable",
}

var firewalld = tool{
	port: func(port, proto string) string { return "firewall-offline-cmd --add-port=" + port + "/" + proto },
	from: func(network, port string) string {
		family := "ipv4"
		if strings.Contains(network, ":") {
			family = "ipv6"
		}
		return `firewall-offline-cmd --add-rich-rule='rule family="` + family + `" source address="` + network + `" port port="` + port + `" protocol="tcp" accept'`
	},
	door: func(p private) string {
		return `firewall-offline-cmd --add-rich-rule='rule family="ipv4" source address="` + p.devices + `" destination address="` + p.doors + `" port port="` + firstDoor + "-" + lastDoor + `" protocol="tcp" accept'`
	},
	web: "firewall-offline-cmd --add-service=http --add-service=https",
	on:  "systemctl enable --now firewalld",
}

func (t tool) plan(ctx context.Context, e *env) plan {
	ports, cmds, known := sshOpenings(ctx, e)
	for _, p := range ports {
		cmds = append(cmds, rootCmd(e, "Allow SSH first", "Önce SSH'ye izin verin", t.port(p, "tcp")))
	}
	cmds = append(cmds, rootCmd(e, "Allow web traffic", "Web trafiğine izin verin", t.web))
	p, sure := e.private(ctx)
	if p.tunnel > 0 {
		cmds = append(cmds, rootCmd(e, "Keep your private tunnel working", "Özel tüneliniz çalışmaya devam etsin", t.port(strconv.Itoa(p.tunnel), "udp")))
	}
	for _, n := range p.networks {
		cmds = append(cmds, rootCmd(e, "Keep the panel open for your private network", "Panel özel ağınıza açık kalsın", t.from(n, p.panel)))
	}
	if p.doors != "" {
		cmds = append(cmds, rootCmd(e, keepDoorsEN, keepDoorsTR, t.door(p)))
	}
	return finishPlan(fwFix, cmds, known, sure, rootCmd(e, "Turn the firewall on", "Güvenlik duvarını açın", t.on))
}

const keepDoorsEN, keepDoorsTR = "Keep the way to your servers through the tunnel open", "Sunucularınıza tünelden giden yol açık kalsın"

// finishPlan adds the command that turns the firewall on, but only when nothing in front of it is a guess:
// people copy these lines one after the other, and a wrong one locks them out of their server.
func finishPlan(fix core.Text, cmds []Command, known, sure bool, on Command) plan {
	switch {
	case !known:
		return plan{core.Tf("Careful: we are not sure which port SSH uses here, and a firewall that does not let it in locks you out. Find the port with the first commands and write it instead of PORT. Only then turn the firewall on with: %s",
			"Dikkat: SSH'nin burada hangi portu kullandığından emin değiliz; ona izin vermeyen bir güvenlik duvarı sizi dışarıda bırakır. Önce ilk komutlarla portu bulup PORT yerine yazın. Güvenlik duvarını ancak bundan sonra şu komutla açın: %s", on.Command), cmds}
	case !sure:
		return plan{core.T("Do not turn the firewall on yet: we could not read how private access to the panel is set up, so a command may be missing here. Run the check again first.",
			"Güvenlik duvarını henüz açmayın: panele özel erişimin nasıl ayarlandığını okuyamadık, bu yüzden burada bir komut eksik olabilir. Önce kontrolü yeniden çalıştırın."), cmds}
	}
	return plan{fix, append(cmds, on)}
}

// sshOpenings returns the ports to open for SSH. When they are not known it returns a placeholder that every
// firewall refuses, and the commands that find the real port.
func sshOpenings(ctx context.Context, e *env) (ports []string, find []Command, known bool) {
	if ports, known = sshPorts(ctx, e); known {
		return ports, nil, true
	}
	return []string{"PORT"}, []Command{
		cmd("In your SSH window: show the port you came in through (nothing appears if you do not use SSH)", "SSH pencerenizde: bağlandığınız portu gösterin (SSH kullanmıyorsanız bir şey görünmez)", `echo "$SSH_CONNECTION" | cut -d' ' -f4`),
		rootCmd(e, "Or ask the SSH server", "Ya da SSH sunucusuna sorun", "sshd -T | grep -i -E '^(port|listenaddress)'"),
	}, false
}

func active(ctx context.Context, e *env, unit string) bool {
	if !e.has("systemctl") {
		_, code, err := e.run(ctx, "rc-service", unit, "status") // OpenRC
		return err == nil && code == 0
	}
	out, _, err := e.run(ctx, "systemctl", "is-active", unit)
	return err == nil && strings.TrimSpace(out) == "active"
}

func linuxFirewall(ctx context.Context, e *env) *Check {
	conf, err := e.read("/etc/ufw/ufw.conf")
	hasUFW := e.has("ufw")
	if hasUFW && err == nil && countLines(conf, func(l string) bool { return strings.EqualFold(strings.TrimSpace(l), "ENABLED=yes") }) > 0 {
		return firewallOn("ufw")
	}
	if active(ctx, e, "firewalld") {
		return firewallOn("firewalld")
	}
	if _, err := e.stat("/etc/NIXOS"); err == nil && active(ctx, e, "firewall") {
		return firewallOn("NixOS")
	}
	// Everything else is only as good as its rules: Debian's nftables service, for one, starts with a file that
	// blocks nothing. Only root can read them.
	show := rootCmd(e, "Show the rules in force", "Geçerli kuralları gösterin", "nft list ruleset")
	if e.admin {
		name, seen := closedBy(ctx, e)
		if name != "" {
			return firewallOn(name)
		}
		if !seen {
			return firewallUnknown(plan{})
		}
	} else {
		for _, unit := range []string{"nftables", "netfilter-persistent", "iptables"} {
			if active(ctx, e, unit) {
				return firewallUnknown(plan{cmds: []Command{show}})
			}
		}
	}
	if e.has("firewall-cmd") {
		return firewallOff(firewalld.plan(ctx, e))
	}
	if hasUFW && err == nil {
		return firewallOff(ufw.plan(ctx, e))
	}
	install := map[string]string{"apt": "apt install ufw", "dnf": "dnf install ufw", "zypper": "zypper install ufw", "apk": "apk add ufw", "pacman": "pacman -S ufw"}[packageManager(e)]
	var p plan
	if hasUFW || install != "" { // otherwise there is no ufw to give commands for
		p = ufw.plan(ctx, e)
	}
	if !hasUFW && install != "" {
		p.cmds = append([]Command{rootCmd(e, "Install ufw", "ufw'yi kurun", install)}, p.cmds...)
	}
	if !e.admin {
		p.cmds = append([]Command{show}, p.cmds...)
		return firewallUnknown(p)
	}
	if p.fix.IsZero() {
		p.fix = core.T("Turn on the firewall that belongs to your system, and allow SSH before you do.", "Sisteminizin kendi güvenlik duvarını açın; bundan önce SSH'ye izin verin.")
	}
	return warn(core.T("The machine lets in everything", "Makine her şeyi içeri alıyor"), core.Join(" ", fwWhy, core.T("Here no rule closes what you did not allow.", "Burada izin vermediklerinizi kapatan bir kural yok.")), p.fix, p.cmds...)
}

func firewall(ctx context.Context, e *env) *Check {
	switch e.goos {
	case "linux":
		return linuxFirewall(ctx, e)
	case "darwin":
		// The full path: as root nothing may run from a folder that a normal account can write to.
		out, code, err := e.run(ctx, "/usr/libexec/ApplicationFirewall/socketfilterfw", "--getglobalstate")
		switch {
		case err != nil || code != 0:
			return firewallUnknown(plan{})
		case strings.Contains(out, "State = 0"):
			return warn(core.T("The macOS firewall is off", "macOS güvenlik duvarı kapalı"), fwWhy,
				core.T("Turn it on in System Settings or with this command.", "Sistem Ayarları'ndan ya da bu komutla açın."),
				cmd("Turn the firewall on", "Güvenlik duvarını açın", "sudo /usr/libexec/ApplicationFirewall/socketfilterfw --setglobalstate on"))
		case strings.Contains(out, "enabled"):
			return firewallOn("macOS")
		}
		return firewallUnknown(plan{})
	case "freebsd":
		rc, err := rcConf(e)
		switch {
		case err != nil:
			return firewallUnknown(plan{})
		case rc["pf_enable"] == "yes":
			return firewallOn("pf")
		case rc["firewall_enable"] == "yes" && rc["firewall_type"] != "open":
			return firewallOn("ipfw")
		}
		c := firewallOff(pfPlan(ctx, e))
		if rc["firewall_enable"] == "yes" {
			c.Title = core.T("The firewall is on but blocks nothing", "Güvenlik duvarı açık ama hiçbir şeyi engellemiyor")
			c.Why = core.T(`In /etc/rc.conf firewall_type is "open", so ipfw lets everything in.`, `/etc/rc.conf dosyasında firewall_type "open" olduğu için ipfw her şeyi içeri alıyor.`)
		}
		return c
	case "windows":
		out, ok := powershell(ctx, e, `Get-NetFirewallProfile | ForEach-Object { "$($_.Name)=$($_.Enabled)" }`)
		if !ok || !strings.Contains(out, "=") {
			return firewallUnknown(plan{})
		}
		if !strings.Contains(out, "=False") {
			return firewallOn("Windows")
		}
		return firewallOff(windowsPlan(ctx, e))
	}
	return firewallUnknown(plan{})
}

func pfPlan(ctx context.Context, e *env) plan {
	ports, cmds, known := sshOpenings(ctx, e)
	p, sure := e.private(ctx)
	rules := []string{"set skip on lo", "block in", "pass out", "pass in inet6 proto icmp6",
		// "flags any" also lets in the packets of the SSH window that is open while pf starts.
		"pass in proto tcp to port { " + strings.Join(ports, ", ") + " } flags any", "pass in proto tcp to port { 80, 443 }"}
	if p.tunnel > 0 {
		rules = append(rules, "pass in proto udp to port "+strconv.Itoa(p.tunnel))
	}
	for _, n := range p.networks {
		rules = append(rules, "pass in proto tcp from "+n+" to port "+p.panel)
	}
	if p.doors != "" {
		rules = append(rules, "pass in on "+tunnelName+" proto tcp to "+p.doors+" port "+firstDoor+":"+lastDoor)
	}
	cmds = append(cmds,
		rootCmd(e, "Write a simple rule file, only if there is none", "Yalnızca dosya yoksa basit bir kural dosyası yazın", `test -e /etc/pf.conf || printf '%s\n' '`+strings.Join(rules, "' '")+`' > /etc/pf.conf`),
		rootCmd(e, "Check that SSH is allowed and there are no mistakes", "SSH'ye izin verildiğini ve hata olmadığını kontrol edin", "cat /etc/pf.conf && pfctl -nf /etc/pf.conf"))
	return finishPlan(pfFix, cmds, known, sure, rootCmd(e, "Turn the firewall on", "Güvenlik duvarını açın", "sysrc pf_enable=YES && service pf start"))
}

func windowsPlan(ctx context.Context, e *env) plan {
	cmds := []Command{cmd("If you use Remote Desktop, allow it first (PowerShell as administrator)", "Uzak Masaüstü kullanıyorsanız önce izin verin (yönetici PowerShell)", "Enable-NetFirewallRule -Name 'RemoteDesktop*'")}
	p, sure := e.private(ctx)
	if p.tunnel > 0 {
		cmds = append(cmds, cmd("Keep your private tunnel working", "Özel tüneliniz çalışmaya devam etsin",
			`New-NetFirewallRule -DisplayName "Gocker tunnel" -Direction Inbound -Protocol UDP -LocalPort `+strconv.Itoa(p.tunnel)+` -Action Allow`))
	}
	for _, n := range p.networks {
		cmds = append(cmds, cmd("Keep the panel open for your private network", "Panel özel ağınıza açık kalsın",
			`New-NetFirewallRule -DisplayName "Gocker panel in the tunnel" -Direction Inbound -Protocol TCP -RemoteAddress `+n+` -LocalPort `+p.panel+` -Action Allow`))
	}
	if p.doors != "" {
		cmds = append(cmds, cmd(keepDoorsEN, keepDoorsTR,
			`New-NetFirewallRule -DisplayName "Gocker doors in the tunnel" -Direction Inbound -Protocol TCP -LocalAddress `+p.doors+` -LocalPort `+firstDoor+"-"+lastDoor+` -Action Allow`))
	}
	return finishPlan(fwFix, cmds, true, sure, cmd("Turn the firewall on (PowerShell as administrator)", "Güvenlik duvarını açın (yönetici PowerShell)", "Set-NetFirewallProfile -Profile Domain,Private,Public -Enabled True"))
}

// rulesCommand shows what a firewall lets in.
func rulesCommand(e *env, name string) Command {
	const en, tr = "See what the firewall lets in", "Güvenlik duvarının neye izin verdiğini görün"
	switch name {
	case "ufw":
		return rootCmd(e, en, tr, "ufw status")
	case "firewalld":
		return rootCmd(e, en, tr, "firewall-cmd --list-all")
	case "iptables":
		return rootCmd(e, en, tr, "iptables -S")
	case "pf":
		return rootCmd(e, en, tr, "pfctl -sr")
	case "ipfw":
		return rootCmd(e, en, tr, "ipfw list")
	case "Windows":
		return cmd(en, tr, "Get-NetFirewallRule -Enabled True -Direction Inbound -Action Allow | Select-Object DisplayName")
	}
	return rootCmd(e, en, tr, "nft list ruleset")
}

// missing tells a file that is not there from one we may not read.
func missing(err error) bool { return errors.Is(err, fs.ErrNotExist) }
