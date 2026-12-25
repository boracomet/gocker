package tunnel

import (
	"context"
	"fmt"
	"net/netip"
	"strings"

	"github.com/boracomet/gocker/internal/core"
)

const installPage = "https://www.wireguard.com/install/"

// serverSteps sets up the machine Gocker runs on, from nothing to a tunnel that starts by itself. settings
// says where the person finds the settings to copy.
func (s *Service) serverSteps(os string, t tunnelSettings, settings core.Text) []Step {
	steps := append(s.endOwnHere(os), installServerStep(os), saveServerStep(os, settings), s.firewallStep(os, t))
	if in := s.inside.Load(); in.On {
		steps = append(steps, doorsFirewallStep(os, in)...)
	}
	if s.maybeAtHome(t) {
		steps = append(steps, atHomeStep(t))
	}
	return append(steps, startServerStep(os))
}

// endOwnHere is for a panel that moved to one of its servers: that server's own tunnel has ways to the same devices, and
// the answers of the panel would take them.
func (s *Service) endOwnHere(os string) []Step {
	own, ok := ownBlock(s.inside.Load().network)
	if !ok || os != s.host || len(s.ownAddrs(func(p netip.Prefix) bool { return own.Contains(p.Addr()) })) == 0 {
		return nil
	}
	line := endLine("")
	if os == osAlpine {
		line = strings.TrimPrefix(line, "sudo ")
	}
	return []Step{step(core.T("End the tunnel this machine had as a server", "Bu makinenin sunucuyken sahip olduğu tüneli kaldırın"), core.T(
		"The panel is on this machine now. The machine still has a tunnel of its own from before, and the two get in each other's way.",
		"Panel artık bu makinede. Makinede eskiden kalan kendi tüneli hâlâ duruyor ve ikisi birbirini engelliyor."), cmd(os, "End it", "Kaldırın", line))}
}

// maybeAtHome reports whether devices may meet a router in front of this machine: it does not have the
// address they look for, or that address does not work from outside.
func (s *Service) maybeAtHome(t tunnelSettings) bool {
	ip, err := netip.ParseAddr(t.Endpoint)
	if err != nil {
		return s.suggestEndpoint(context.Background()) == "" // a name
	}
	return t.insideOnly() || !s.up(ip)
}

func atHomeStep(t tunnelSettings) Step {
	first := core.T("Rented server? Skip this step.", "Kiralık sunucu mu? Bu adımı atlayın.")
	if t.insideOnly() {
		first = core.Tf("The address %[1]s works only inside this network. That is fine when all your devices stay in it; from anywhere else they need the address of your router.",
			"%[1]s adresi yalnızca bu ağın içinde çalışır. Tüm cihazlarınız bu ağda kalacaksa sorun yok; başka yerden bağlanmak için modeminizin adresi gerekir.", t.Endpoint)
	}
	return step(core.T("If this machine is at home or in an office", "Bu makine evde ya da ofisteyse"), join(first, core.Tf(
		"\nDevices outside reach your router first. Its settings page shows its internet address (WAN): that is the address to enter for this machine.\nOn the same page give this machine a fixed local address and forward UDP port %[1]d to it.\nIf the internet address changes now and then, use a dynamic DNS name; many routers offer one.\nDoes the internet address of the router start with 10, 192.168, 172.16–172.31 or 100.64–100.127? Then your provider shares one address between several customers and forwarding cannot work. Use Tailscale instead, under Other ways.",
		"\nDışarıdaki cihazlar önce modeminize ulaşır. Modemin ayar sayfası internet (WAN) adresini gösterir: bu makine için yazılacak adres odur.\nAynı sayfada bu makineye sabit bir yerel adres verin ve UDP %[1]d portunu ona yönlendirin.\nİnternet adresi ara sıra değişiyorsa dinamik DNS adı kullanın; birçok modem bunu sunar.\nModemin internet adresi 10, 192.168, 172.16–172.31 ya da 100.64–100.127 ile mi başlıyor? O zaman sağlayıcınız tek adresi birden çok müşteriyle paylaşıyor ve yönlendirme çalışmaz. Bunun yerine Diğer yollar bölümünden Tailscale'i kullanın.", t.Port)))
}

func installServerStep(os string) Step {
	title := core.T("Install WireGuard on this machine", "WireGuard'ı bu makineye kurun")
	switch os {
	case osWindows:
		return step(title, core.T(
			"Download the Windows installer from the official page and open it. When it is done, the WireGuard window opens.",
			"Windows kurulum dosyasını resmî sayfadan indirip açın. Bitince WireGuard penceresi açılır.")).at(installPage)
	case osMac:
		return step(title, core.T(
			"Open the Terminal app and paste this line. It uses Homebrew; if the command brew is not found, install it first from brew.sh.",
			"Terminal uygulamasını açın ve bu satırı yapıştırın. Homebrew kullanır; brew komutu bulunamazsa önce brew.sh adresinden kurun."),
			cmd(os, "Install", "Kurun", "brew install wireguard-tools")).at(installPage)
	case osFreeBSD:
		return step(title, core.T(
			"Open a terminal and become the administrator with the first line (it asks for the root password). Run every command below in the same window.",
			"Bir terminal açın ve ilk satırla yönetici olun (root şifresini sorar). Aşağıdaki tüm komutları aynı pencerede çalıştırın."),
			cmd(os, "Become the administrator", "Yönetici olun", "su -"),
			cmd(os, "Install", "Kurun", "pkg install -y wireguard-tools")).at(installPage)
	case osAlpine:
		return step(title, core.T(
			"Open a terminal on the machine as root (for a rented server: connect with SSH) and run this line. Run every command below in the same window.",
			"Makinede root olarak bir terminal açın (kiralık sunucuda SSH ile bağlanın) ve bu satırı çalıştırın. Aşağıdaki tüm komutları aynı pencerede çalıştırın."),
			cmd(os, "Install", "Kurun", "apk add wireguard-tools")).at(installPage)
	}
	return step(title, core.T(
		"Open a terminal on the machine (for a rented server: connect with SSH). Run only the line for your system; it may ask for your password, which stays invisible while you type.",
		"Makinede bir terminal açın (kiralık sunucuda SSH ile bağlanın). Yalnızca sisteminize uyan satırı çalıştırın; şifrenizi sorabilir, yazarken şifre görünmez."),
		linuxInstall()...).at(installPage)
}

// linuxInstall is for the machine and for devices: one line for each family of systems.
func linuxInstall() []Command {
	return []Command{
		cmd(osLinux, "Ubuntu, Debian", "Ubuntu, Debian", "sudo apt update && sudo apt install -y wireguard"),
		cmd(osLinux, "Fedora; Red Hat, AlmaLinux, Rocky 9 or newer", "Fedora; Red Hat, AlmaLinux, Rocky 9 ve sonrası", "sudo dnf install -y wireguard-tools"),
		cmd(osLinux, "AlmaLinux, Rocky 8", "AlmaLinux, Rocky 8", "sudo dnf install -y elrepo-release epel-release && sudo dnf install -y kmod-wireguard wireguard-tools"),
		cmd(osLinux, "Arch", "Arch", "sudo pacman -S wireguard-tools"),
		cmd(osLinux, "openSUSE", "openSUSE", "sudo zypper install wireguard-tools"),
		cmd(osLinux, "Alpine (as root)", "Alpine (root olarak)", "apk add wireguard-tools"),
	}
}

var keepSecret = core.T("\nThe settings hold this machine's private key. Do not send them to anybody.", "\nAyarlar bu makinenin özel anahtarını içerir. Kimseye göndermeyin.")

func saveServerStep(os string, settings core.Text) Step {
	if os == osWindows {
		return step(core.T("Put the settings into WireGuard", "Ayarları WireGuard'a ekleyin"), join(join(settings, core.Tf(
			"\nIn the WireGuard window click the small arrow next to \"Add Tunnel\" and choose \"Add empty tunnel…\". Type the name %[1]s, delete the text in the big box, paste the settings and press Save.\nIs there already a tunnel named %[1]s? Then select it, press Edit and replace its whole text instead.",
			"\nWireGuard penceresinde \"Tünel ekle\" (İngilizcesi \"Add Tunnel\") düğmesinin yanındaki küçük oka basıp \"Boş tünel ekle…\" (\"Add empty tunnel…\") seçeneğini seçin. Ad olarak %[1]s yazın, büyük kutudaki metni silin, ayarları yapıştırın ve \"Kaydet\" (\"Save\") düğmesine basın.\n%[1]s adlı bir tünel zaten var mı? O zaman onu seçip \"Düzenle\" (\"Edit\") düğmesine basın ve tüm metnini değiştirin.", tunnelName)), keepSecret))
	}
	return step(core.T("Save the settings", "Ayarları kaydedin"), join(join(settings, pasteSettings), keepSecret), saveCommand(os))
}

var pasteSettings = core.T(
	"\nThen run the command below. It may ask for your password, then it waits without a message. Paste the settings, press Enter once, then press Ctrl and D together.",
	"\nSonra aşağıdaki komutu çalıştırın. Şifrenizi sorabilir, sonra mesaj vermeden bekler. Ayarları yapıştırın, bir kez Enter'a, sonra Ctrl ile D tuşlarına birlikte basın.")

// firewallStep opens one UDP port to the internet. The panel's own port is opened only inside the
// tunnel: a firewall that refuses everything would otherwise stop the devices there.
func (s *Service) firewallStep(os string, t tunnelSettings) Step {
	server, panel := t.server(), s.listenPort
	body := core.Tf(
		"Only port %[1]d (UDP) opens to the internet, and WireGuard does not answer strangers there. The panel itself stays closed: its port opens only inside the tunnel.",
		"İnternete yalnızca %[1]d numaralı port (UDP) açılır ve WireGuard orada yabancılara yanıt vermez. Panelin kendisi kapalı kalır: onun portu yalnızca tünelin içinde açılır.", t.Port)
	elsewhere := core.Tf(
		"\nRented server: if your provider has a firewall on its own web page, open UDP %[1]d there too. Machine at home: forward UDP %[1]d to it in your router.",
		"\nKiralık sunucu: sağlayıcınızın web sayfasında ayrı bir güvenlik duvarı varsa UDP %[1]d portunu orada da açın. Evdeki makine: modeminizde UDP %[1]d portunu bu makineye yönlendirin.", t.Port)
	var commands []Command
	switch os {
	case osLinux, osAlpine:
		body = join(body, core.T(" Run the lines for the firewall you use; skip them if you have none.", " Kullandığınız güvenlik duvarının satırlarını çalıştırın; yoksa atlayın."))
		commands = []Command{
			cmd(os, "ufw (Ubuntu, Debian): open the tunnel's port", "ufw (Ubuntu, Debian): tünelin portunu açın", root(os, fmt.Sprintf("ufw allow %d/udp", t.Port))),
			cmd(os, "ufw: allow the panel inside the tunnel", "ufw: panele tünelin içinde izin verin", root(os, fmt.Sprintf("ufw allow in on %s to any port %s proto tcp", tunnelName, panel))),
		}
		if os == osLinux {
			commands = append(commands,
				cmd(os, "firewalld (Fedora, Red Hat, openSUSE): open the tunnel's port", "firewalld (Fedora, Red Hat, openSUSE): tünelin portunu açın", fmt.Sprintf("sudo firewall-cmd --permanent --add-port=%d/udp", t.Port)),
				cmd(os, "firewalld: allow the panel inside the tunnel, then apply", "firewalld: panele tünelin içinde izin verin, sonra uygulayın", fmt.Sprintf("sudo firewall-cmd --permanent --add-rich-rule='%s' && sudo firewall-cmd --reload", richRule(t, panel))))
		}
	case osFreeBSD:
		body = join(body, core.T(" Run these lines only if you use the pf firewall. The first one adds two rules to the end of its file, the second one checks and loads them.",
			" Bu satırları yalnızca pf güvenlik duvarını kullanıyorsanız çalıştırın. İlki dosyanın sonuna iki kural ekler, ikincisi onları denetleyip yükler."))
		commands = []Command{
			cmd(os, "pf: add the rules", "pf: kuralları ekleyin", fmt.Sprintf(`printf '%%s\n' 'pass in proto udp to any port %d' 'pass in on %s proto tcp to %s port %s' >> /etc/pf.conf`, t.Port, tunnelName, server, panel)),
			cmd(os, "pf: check and load them", "pf: denetleyip yükleyin", "pfctl -nf /etc/pf.conf && pfctl -f /etc/pf.conf"),
		}
	case osWindows:
		body = join(body, core.T(" Right-click the Start button, open Terminal (Admin) and run both lines.", " Başlat düğmesine sağ tıklayın, Terminal (Yönetici) seçeneğini açın ve iki satırı da çalıştırın."))
		commands = []Command{
			cmd(os, "Open the tunnel's port", "Tünelin portunu açın", fmt.Sprintf(`New-NetFirewallRule -DisplayName "Gocker tunnel" -Direction Inbound -Protocol UDP -LocalPort %d -Action Allow`, t.Port)),
			cmd(os, "Allow the panel inside the tunnel", "Panele tünelin içinde izin verin", fmt.Sprintf(`New-NetFirewallRule -DisplayName "Gocker panel in the tunnel" -Direction Inbound -Protocol TCP -LocalAddress %s -LocalPort %s -Action Allow`, server, panel)),
		}
	case osMac:
		body = join(body, core.T(" A Mac needs no command for this. If its firewall is on (System Settings → Network → Firewall), turn off \"Block all incoming connections\" and allow what it asks about.",
			" Mac'te bunun için komut gerekmez. Güvenlik duvarı açıksa (Sistem Ayarları → Ağ → Güvenlik Duvarı) \"Tüm gelen bağlantıları engelle\" seçeneğini kapatın ve sorduğu izinleri verin."))
	}
	return step(core.T("Open the door for the tunnel", "Tünel için kapıyı açın"), join(body, elsewhere), commands...)
}

func richRule(t tunnelSettings, panel string) string {
	return fmt.Sprintf(`rule family="ipv4" source address="%s" port port="%s" protocol="tcp" accept`, t.Network, panel)
}

func join(a, b core.Text) core.Text { return core.Join("", a, b) }

// startServerStep can be followed again at any time: every line also restarts a tunnel that is on, because
// "start" alone would leave the old settings in it.
func startServerStep(os string) Step {
	title := core.T("Turn the tunnel on", "Tüneli açın")
	always := core.T("The tunnel starts now and after every restart.", "Tünel şimdi ve her yeniden başlatmadan sonra açılır.")
	check := core.T("\nThen open My devices again: it says \"The tunnel is up\".", "\nSonra Cihazlarım bölümünü yeniden açın: \"Tünel açık\" yazar.")
	switch os {
	case osWindows:
		return step(title, join(core.Tf("In the WireGuard window select %[1]s and press Activate. It also comes back by itself after a restart.",
			"WireGuard penceresinde %[1]s satırını seçip \"Etkinleştir\" (\"Activate\") düğmesine basın. Yeniden başlatmadan sonra da kendiliğinden açılır.", tunnelName), check))
	case osMac:
		return step(title, join(core.T("Run this line. After a restart of the Mac run it again: macOS does not start the tunnel by itself.",
			"Bu satırı çalıştırın. Mac yeniden başlarsa tekrar çalıştırın: macOS tüneli kendiliğinden açmaz."), check),
			cmd(os, "Turn on", "Açın", "sudo wg-quick down "+configPath(os)+" 2>/dev/null; sudo wg-quick up "+configPath(os)))
	case osFreeBSD:
		// Not "service wireguard start": it would also touch tunnels that belong to something else.
		return step(title, join(always, check),
			cmd(os, "Turn on", "Açın", "sh -c 'sysrc wireguard_enable=YES wireguard_interfaces+="+tunnelName+"; wg-quick down "+tunnelName+" 2>/dev/null; wg-quick up "+tunnelName+"'"),
			cmd(os, "Check", "Denetleyin", "wg show "+tunnelName))
	case osAlpine:
		return step(title, join(always, check),
			cmd(os, "Turn on", "Açın", "ln -sf /etc/init.d/wg-quick "+alpineService+" && rc-update add wg-quick."+tunnelName+"; rc-service wg-quick."+tunnelName+" restart"),
			cmd(os, "Check", "Denetleyin", "wg show "+tunnelName))
	}
	return step(title, join(always, check),
		cmd(os, "Turn on", "Açın", "sudo systemctl enable wg-quick@"+tunnelName+" && sudo systemctl restart wg-quick@"+tunnelName),
		cmd(os, "Check", "Denetleyin", "sudo wg show "+tunnelName))
}

const alpineService = "/etc/init.d/wg-quick." + tunnelName

// refreshStep makes a running tunnel learn about devices that were added or removed. It comes with the settings.
func refreshStep(os string) Step {
	title := core.T("Give the running tunnel the new settings", "Çalışan tünele yeni ayarları verin")
	if os == osWindows {
		return step(title, join(join(settingsHere(os), core.Tf(
			"\nIn the WireGuard window select %[1]s, press Edit, replace the whole text with them and press Save. Then press Deactivate and Activate.",
			"\nWireGuard penceresinde %[1]s satırını seçin, \"Düzenle\" (\"Edit\") düğmesine basın, tüm metni bunlarla değiştirin ve \"Kaydet\" (\"Save\") düğmesine basın. Ardından \"Devre dışı bırak\" (\"Deactivate\") ve \"Etkinleştir\" (\"Activate\") düğmelerine basın.", tunnelName)), keepSecret))
	}
	// Only our own tunnel, and open connections go on. Without the settings nothing may be applied: an empty
	// answer would remove every device.
	apply := root(os, `sh -c 'f=$(mktemp) && wg-quick strip `+tunnelName+` > "$f" && wg syncconf `+tunnelName+` "$f"; rm -f "$f"'`)
	if os == osMac {
		apply = "sudo wg-quick down " + configPath(os) + "; sudo wg-quick up " + configPath(os)
	}
	body := join(join(settingsHere(os), pasteSettings), core.T(" The second line puts them to use.", " İkinci satır onları geçerli kılar."))
	if os == osFreeBSD || os == osAlpine {
		body = join(body, core.T(" Run both lines as root (su -).", " İki satırı da root olarak çalıştırın (su -)."))
	}
	return step(title, join(body, keepSecret), saveCommand(os), cmd(os, "Use the new settings", "Yeni ayarları kullanın", apply))
}

// refreshSteps is for a tunnel that runs here. New addresses need a restart: they are a setting of wg-quick, and the
// program that takes over new devices does not know it.
func (s *Service) refreshSteps(os string, t tunnelSettings) []Step {
	if !s.lacksDoors() {
		return []Step{refreshStep(os)}
	}
	firewall := doorsFirewallStep(os, s.inside.Load())
	if os == osWindows || os == osMac { // there the refresh is a restart
		return append(firewall, refreshStep(os))
	}
	return append(append([]Step{saveServerStep(os, settingsHere(os))}, firewall...), startServerStep(os))
}

// doorPorts are all numbers a door can have.
func doorPorts(between string) string { return fmt.Sprintf("%d%s%d", doorsFrom, between, maxPort) }

func (in *inside) ufwRule() string {
	return fmt.Sprintf("allow in on %s to %s port %s proto tcp", tunnelName, in.block, doorPorts(":"))
}

func (in *inside) richRule() string {
	return fmt.Sprintf(`rule family="ipv4" source address="%s" destination address="%s" port port="%s" protocol="tcp" accept`, in.network, in.block, doorPorts("-"))
}

const doorsRuleName = "Gocker doors in the tunnel" // in the firewall of Windows

// doorsFirewallStep has one line for all doors, also for those that come later. A Mac needs none: its firewall asks
// about programs, and the panel is allowed already.
func doorsFirewallStep(os string, in *inside) []Step {
	const en, tr = "allow the doors inside the tunnel", "kapılara tünelin içinde izin verin"
	var commands []Command
	switch os {
	case osLinux, osAlpine:
		commands = []Command{cmd(os, "ufw: "+en, "ufw: "+tr, root(os, "ufw "+in.ufwRule()))}
		if os == osLinux {
			commands = append(commands, cmd(os, "firewalld: "+en, "firewalld: "+tr, fmt.Sprintf("sudo firewall-cmd --permanent --add-rich-rule='%s' && sudo firewall-cmd --reload", in.richRule())))
		}
	case osFreeBSD:
		commands = []Command{cmd(os, "pf: "+en, "pf: "+tr, fmt.Sprintf(`printf '%%s\n' 'pass in on %s proto tcp to %s port %s' >> /etc/pf.conf && pfctl -nf /etc/pf.conf && pfctl -f /etc/pf.conf`, tunnelName, in.block, doorPorts(":")))}
	case osWindows:
		commands = []Command{cmd(os, "Allow the doors inside the tunnel", "Kapılara tünelin içinde izin verin",
			fmt.Sprintf(`New-NetFirewallRule -DisplayName "%s" -Direction Inbound -Protocol TCP -LocalAddress %s -LocalPort %s -Action Allow`, doorsRuleName, in.block, doorPorts("-")))}
	default:
		return nil
	}
	return []Step{step(core.T("Let your devices through to the doors", "Cihazlarınızın kapılardan geçmesine izin verin"), core.T(
		"Only if a firewall is on here. The line opens the doors inside the tunnel and nothing to the internet.",
		"Yalnızca burada bir güvenlik duvarı açıksa gerekir. Bu satır kapıları tünelin içinde açar, internete hiçbir şey açmaz."), commands...)}
}

// giveAddressesStep is for a tunnel from before the doors.
func giveAddressesStep(link string) Step {
	return step(core.T("Give the tunnel the addresses of your servers", "Tünele sunucularınızın adreslerini verin"), core.T(
		"The running tunnel does not know them yet. Open the page below, press \"Show the setup steps\" and follow them once. After that you can add servers and doors without touching it again.",
		"Çalışan tünel onları henüz bilmiyor. Aşağıdaki sayfayı açın, \"Kurulum adımlarını göster\" düğmesine basın ve adımları bir kez izleyin. Bundan sonra tünele hiç dokunmadan sunucu ve kapı ekleyebilirsiniz.")).at(link)
}

// tellServerStep leads to the page with the settings and the lines that belong to them.
func tellServerStep(link string) Step {
	return step(core.T("Tell the tunnel on the server", "Sunucudaki tünele bildirin"), core.T(
		"The server does not know about this change yet. Open the page below in a second tab, press \"Show the setup steps\" and follow them: they hold the new settings and the lines that put them to use.",
		"Sunucu bu değişikliği henüz bilmiyor. Aşağıdaki sayfayı ikinci bir sekmede açın, \"Kurulum adımlarını göster\" düğmesine basın ve adımları izleyin: yeni ayarlar ve onları geçerli kılan satırlar oradadır.")).at(link)
}

// afterRemoveStep is tellServerStep with the reason why it cannot wait.
func afterRemoveStep(link string) Step {
	s := tellServerStep(link)
	s.Body = join(core.T("The removed device can still connect until you do this.\n", "Bunu yapana kadar kaldırılan cihaz hâlâ bağlanabilir.\n"), s.Body)
	return s
}

func (s *Service) undoServerStep(os string, t tunnelSettings) Step {
	title := core.T("If you want to undo this", "Geri almak isterseniz")
	body := core.T(
		"First choose \"Only this machine\" under Who can open it. If you came through the tunnel, connect with SSH before that. Then turn the tunnel off and delete its settings.",
		"Önce Kim açabilir bölümünde \"Yalnızca bu makine\" seçeneğini seçin. Tünelden bağlandıysanız bundan önce SSH ile bağlanın. Sonra tüneli kapatıp ayarlarını silin.")
	file, in := configPath(os), s.inside.Load()
	closeUFW := root(os, fmt.Sprintf("ufw delete allow %d/udp; ", t.Port)) + root(os, fmt.Sprintf("ufw delete allow in on %s to any port %s proto tcp", tunnelName, s.listenPort))
	rules, names := "--remove-rich-rule='"+richRule(t, s.listenPort)+"'", `"Gocker tunnel","Gocker panel in the tunnel"`
	if in.block.IsValid() && in.ever {
		closeUFW += "; " + root(os, "ufw delete "+in.ufwRule())
		rules += " --remove-rich-rule='" + in.richRule() + "'"
		names += `,"` + doorsRuleName + `"`
	}
	ufw := cmd(os, "ufw: close the ports again", "ufw: portları yeniden kapatın", closeUFW)
	switch os {
	case osWindows:
		return step(title, join(body, core.Tf(" In the WireGuard window select %[1]s and press the delete button.", " WireGuard penceresinde %[1]s satırını seçip silme düğmesine basın.", tunnelName)),
			cmd(os, "Close the ports again (Terminal as administrator)", "Portları yeniden kapatın (yönetici Terminal)", `Remove-NetFirewallRule -DisplayName `+names))
	case osMac:
		return step(title, body, cmd(os, "Turn off and delete", "Kapatın ve silin", "sudo wg-quick down "+file+"; sudo rm "+file))
	case osFreeBSD:
		return step(title, join(body, core.T(" If you added rules to /etc/pf.conf, delete those lines there and run the second line, otherwise the ports stay open.",
			" /etc/pf.conf dosyasına kural eklediyseniz o satırları silip ikinci satırı çalıştırın, yoksa portlar açık kalır.")),
			cmd(os, "Turn off and delete", "Kapatın ve silin", "wg-quick down "+tunnelName+"; sysrc wireguard_interfaces-="+tunnelName+"; rm "+file),
			cmd(os, "pf: load the rules again", "pf: kuralları yeniden yükleyin", "pfctl -nf /etc/pf.conf && pfctl -f /etc/pf.conf"))
	case osAlpine:
		service := "wg-quick." + tunnelName
		return step(title, body,
			cmd(os, "Turn off and delete", "Kapatın ve silin", "rc-service "+service+" stop; rc-update del "+service+"; rm "+alpineService+" "+file), ufw)
	}
	return step(title, body,
		cmd(os, "Turn off and delete", "Kapatın ve silin", "sudo systemctl disable --now wg-quick@"+tunnelName+"; sudo rm "+file), ufw,
		cmd(os, "firewalld: close the ports again", "firewalld: portları yeniden kapatın",
			fmt.Sprintf("sudo firewall-cmd --permanent --remove-port=%d/udp %s && sudo firewall-cmd --reload", t.Port, rules)))
}
