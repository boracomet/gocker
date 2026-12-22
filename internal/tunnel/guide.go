package tunnel

import (
	"net/netip"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/httpx"
)

type guide struct {
	Title core.Text `json:"title"`
	Intro core.Text `json:"intro"`
	Steps []Step    `json:"steps"`
}

func (s *Service) getGuide(c *gin.Context) {
	os := c.Query("os") // the device people sit at
	if os == "" {
		os = hostOS()
	}
	if !deviceOS(os) {
		httpx.Fail(c, errOS)
		return
	}
	t, enabled, err := s.tunnelConfig(c.Request.Context())
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	switch c.Query("method") {
	case "wireguard":
		httpx.OK(c, s.wireguardGuide(os, t, enabled, pageLink(c, devicesPage)))
	case "ssh":
		httpx.OK(c, s.sshGuide(os, s.serverName(c, t)))
	case "tailscale":
		httpx.OK(c, s.tailscaleGuide(s.host, os))
	default:
		httpx.Fail(c, errMethod)
	}
}

func (s *Service) wireguardGuide(os string, t tunnelSettings, enabled bool, link string) guide {
	g := guide{
		Title: core.T("Your own tunnel with WireGuard", "WireGuard ile kendi tüneliniz"),
		Intro: join(splitTunnel, core.T(" WireGuard is free, needs no account and no other company is involved.", " WireGuard ücretsizdir, hesap istemez ve araya başka bir şirket girmez.")),
	}
	if !enabled { // addresses and ports are not chosen yet, so commands would be wrong
		g.Steps = []Step{prepareStep, setUpHereStep}
	} else {
		g.Steps = s.serverSteps(s.host, t, settingsThere(s.host))
	}
	if s.Mode() == modeLocal {
		g.Steps = append(g.Steps, openPanelStep)
	}
	g.Steps = append(g.Steps, addDeviceStep, installDeviceStep(os))
	if enabled {
		g.Steps = append(g.Steps, importStep(os, exampleTunnel), tellServerStep(link), s.connectStep(os, t, exampleTunnel), undoDeviceStep(os, exampleTunnel), s.undoServerStep(s.host, t))
	}
	return g
}

// serverName is how this machine is reached with SSH, or a placeholder when Gocker does not know.
func (s *Service) serverName(c *gin.Context, t tunnelSettings) string {
	if t.Endpoint != "" {
		return t.Endpoint
	}
	if ip := s.suggestEndpoint(c.Request.Context()); ip != "" {
		return ip
	}
	return "SERVER"
}

func (s *Service) sshGuide(os, server string) guide {
	at := s.localAddr()
	// Without this option ssh only mutters when the port is taken here, and the link then opens whatever has
	// it: often the panel of another Gocker.
	forward := func(port string) string {
		return "ssh -o ExitOnForwardFailure=yes -L " + port + ":" + at + " user@" + server
	}
	other := "17878"
	if s.listenPort == other {
		other = "17879"
	}
	noName := core.Tf(" Does it not open? Write 127.0.0.1 instead of %[1]s.", " Açılmıyor mu? %[1]s yerine 127.0.0.1 yazın.", ownName)
	replace := core.T("Replace user with your user name on the server.", "user yerine sunucudaki kullanıcı adınızı yazın.")
	if server == "SERVER" {
		replace = core.T("Replace user with your user name on the server and SERVER with its address.", "user yerine sunucudaki kullanıcı adınızı, SERVER yerine sunucunun adresini yazın.")
	}
	g := guide{
		Title: core.T("Open the panel over SSH", "Paneli SSH ile açın"),
		Intro: core.T("If you can already sign in to the server with SSH, you need nothing else: one command brings the panel to your own computer. Only the panel uses this line, like in a split tunnel, and nothing changes on the server.",
			"Sunucuya SSH ile zaten giriş yapabiliyorsanız başka bir şeye gerek yok: tek bir komut paneli kendi bilgisayarınıza getirir. Bu hattı, bölünmüş tünelde olduğu gibi, yalnızca panel kullanır ve sunucuda hiçbir şey değişmez."),
	}
	if os == osIOS || os == osAndroid {
		g.Steps = []Step{
			step(core.T("On a phone, WireGuard is easier", "Telefonda WireGuard daha kolaydır"),
				core.T("Phones close SSH connections in the background, so the panel would often disappear. Choose WireGuard above: you scan one QR code and it stays on.",
					"Telefonlar arka plandaki SSH bağlantılarını kapatır, bu yüzden panel sık sık kaybolur. Yukarıdan WireGuard'ı seçin: tek bir QR kod okutursunuz ve açık kalır.")),
			step(core.T("If you still want SSH", "Yine de SSH isterseniz"),
				join(core.Tf("Use an SSH app that offers local port forwarding. Enter local port %[1]s, destination %[2]s and your server, connect, then open the address below in the browser.",
					"Yerel port yönlendirme (local port forwarding) sunan bir SSH uygulaması kullanın. Yerel port olarak %[1]s, hedef olarak %[2]s ve sunucunuzu yazın, bağlanın ve aşağıdaki adresi tarayıcıda açın.", s.listenPort, at), noName)).at(s.localURL()),
		}
		return g
	}

	open := core.T("Open the Terminal app and run this line. ", "Terminal uygulamasını açın ve bu satırı çalıştırın. ")
	if os == osWindows {
		open = core.T("Right-click the Start button, open Terminal and run this line. Windows 10 and 11 already have SSH. ", "Başlat düğmesine sağ tıklayın, Terminal'i açın ve bu satırı çalıştırın. Windows 10 ve 11'de SSH hazır gelir. ")
	}
	busy := core.Tf(" If it says that the address is already in use, port %[1]s is taken on your own computer, for example by a Gocker there. Use the second line then.",
		" Adresin zaten kullanıldığını (address already in use) söylerse %[1]s portu kendi bilgisayarınızda doludur, örneğin oradaki bir Gocker tarafından. O zaman ikinci satırı kullanın.", s.listenPort)
	busyCmd := cmd(os, "", "", forward(other))
	busyCmd.Label = core.Tf("Only if port %s is already in use here", "Yalnızca %s portu burada zaten kullanılıyorsa", s.listenPort)
	connect := []Command{
		cmd(os, "Connect", "Bağlanın", forward(s.listenPort)),
		busyCmd,
	}
	if os == osWindows {
		connect = append(connect, cmd(os, "Only if ssh is not found (Terminal as administrator)", "Yalnızca ssh bulunamazsa (yönetici Terminal)", "Add-WindowsCapability -Online -Name OpenSSH.Client~~~~0.0.1.0"))
	}
	g.Steps = []Step{
		step(core.T("Connect", "Bağlanın"), join(join(open, replace), busy), connect...),
		step(core.T("Open the panel", "Paneli açın"),
			join(join(core.T("Leave that window open and go to the address below. Closing the window or typing exit ends the connection.",
				"O pencereyi açık bırakın ve aşağıdaki adrese gidin. Pencereyi kapatmak ya da exit yazmak bağlantıyı bitirir."), noName),
				core.Tf("\nDid you use the second line? Then the address is http://%[1]s:%[2]s", "\nİkinci satırı mı kullandınız? O zaman adres http://%[1]s:%[2]s", ownName, other))).at(s.localURL()),
		step(core.T("Make it shorter (optional)", "Kısaltın (isteğe bağlı)"),
			join(core.Tf("The first line adds an entry called %[1]s to your SSH settings. From then on the second line is enough. ", "İlk satır SSH ayarlarınıza %[1]s adlı bir kayıt ekler. Bundan sonra ikinci satır yeter. ", tunnelName), replace),
			cmd(os, "Add the entry (once)", "Kaydı ekleyin (bir kez)", sshEntry(os, server, s.listenPort, at)),
			cmd(os, "Connect", "Bağlanın", "ssh "+tunnelName)),
		step(core.T("If you want to undo this", "Geri almak isterseniz"),
			core.Tf("There is nothing to undo on the server. If you added the entry, delete the lines under \"Host %[1]s\" in the file .ssh/config in your home folder.",
				"Sunucuda geri alınacak bir şey yok. Kaydı eklediyseniz ana klasörünüzdeki .ssh/config dosyasında \"Host %[1]s\" altındaki satırları silin.", tunnelName)),
	}
	return g
}

// sshEntry appends to the person's SSH settings and leaves what is there alone.
func sshEntry(os, server, port, at string) string {
	lines := []string{"", "Host " + tunnelName, "  HostName " + server, "  User user", "  LocalForward " + port + " " + at, "  ExitOnForwardFailure yes"}
	if os == osWindows {
		return `New-Item -ItemType Directory -Force "$HOME\.ssh" | Out-Null; Add-Content "$HOME\.ssh\config" "` + strings.Join(lines, "`n") + `"`
	}
	return `mkdir -p -m 700 ~/.ssh && printf '%s\n' '` + strings.Join(lines, `' '`) + `' >> ~/.ssh/config`
}

func (s *Service) tailscaleGuide(host, os string) guide {
	download := map[string]string{osMac: "mac", osWindows: "windows", osLinux: "linux", osAlpine: "linux", osIOS: "ios", osAndroid: "android"}
	page := func(os string) string {
		if p := download[os]; p != "" {
			return "https://tailscale.com/download/" + p
		}
		return "https://tailscale.com/download"
	}
	// Linux and FreeBSD use commands; Windows and macOS have an app with a window.
	install := core.T("Install the Tailscale app on the machine Gocker runs on and sign in.", "Gocker'ın çalıştığı makineye Tailscale uygulamasını kurun ve giriş yapın.")
	where := core.T("You see it in the Tailscale app there.", "Onu oradaki Tailscale uygulamasında görürsünüz.")
	setUp := tailscaleInstall(host)
	var show, off []Command
	if len(setUp) > 0 {
		install = core.T("Run these lines on the machine Gocker runs on. The last one shows a link: open it and sign in.", "Bu satırları Gocker'ın çalıştığı makinede çalıştırın. Sonuncusu bir bağlantı gösterir: onu açıp giriş yapın.")
		where = core.T("The line below shows it.", "Aşağıdaki satır onu gösterir.")
		show = []Command{cmd(host, "Show the server's address", "Sunucunun adresini gösterin", "tailscale ip -4")}
		off = []Command{cmd(host, "Switch it off", "Kapatın", root(host, "tailscale down"))}
	}
	find := step(core.T("Open the panel", "Paneli açın"), join(join(
		core.T("The server has an address in your Tailscale network that starts with 100. ", "Sunucunun Tailscale ağınızda 100 ile başlayan bir adresi vardır. "), where), core.Tf(
		" On your device open http://ADDRESS:%[1]s with it. After the previous step it can take half a minute until the panel answers there.",
		" Cihazınızda bu adresle http://ADRES:%[1]s sayfasını açın. Önceki adımdan sonra panelin orada yanıt vermesi yarım dakika sürebilir.", s.listenPort)), show...)
	if own := s.ownAddrs(func(a netip.Prefix) bool { return cgnat.Contains(a.Addr()) }); len(own) > 0 {
		find = find.at(s.urlAt(own[0].String()))
	}
	return guide{
		Title: core.T("Use Tailscale", "Tailscale kullanın"),
		Intro: join(splitTunnel, core.T(" Tailscale already works like this. It is the easiest way for several people, but needs an account at that company.", " Tailscale zaten böyle çalışır. Birkaç kişi için en kolay yoldur, ama o şirkette bir hesap ister.")),
		Steps: []Step{
			step(core.T("Install Tailscale on the server", "Sunucuya Tailscale kurun"), install, setUp...).at(page(host)),
			step(core.T("Keep the server signed in", "Sunucunun oturumu açık kalsın"),
				core.T("Tailscale asks every device to sign in again after 180 days. For a server that means: one day the panel is gone. Open the page below, find this server, open the menu at the end of its row and choose \"Disable Key Expiry\".",
					"Tailscale her cihazdan 180 gün sonra yeniden giriş ister. Bir sunucu için bu, panele bir gün ulaşılamaması demektir. Aşağıdaki sayfayı açın, bu sunucuyu bulun, satırının sonundaki menüden \"Disable Key Expiry\" seçeneğini seçin.")).at("https://login.tailscale.com/admin/machines"),
			step(core.T("Install it on your device", "Cihazınıza kurun"),
				core.T("Install Tailscale from its page and sign in with the same account.", "Tailscale'i kendi sayfasından kurun ve aynı hesapla giriş yapın.")).at(page(os)),
			step(core.T("Let the Tailscale network in", "Tailscale ağına izin verin"),
				core.T("In the panel open Private access → Who can open it, choose \"My devices, through a tunnel\", add this network under \"Also let in these networks\" and save. Everybody in your Tailscale network then sees the sign-in page.",
					"Panelde Özel erişim → Kim açabilir bölümünü açın, \"Cihazlarım, tünelden\" seçeneğini seçin, \"Şu ağlara da izin ver\" alanına bu ağı ekleyip kaydedin. Tailscale ağınızdaki herkes o zaman giriş sayfasını görür."),
				cmd(host, "The network", "Ağ", cgnat.String())),
			find,
			step(core.T("If you want to undo this", "Geri almak isterseniz"),
				core.Tf("Take %[1]s out of the list again and switch Tailscale off on the server.", "%[1]s ağını listeden çıkarın ve sunucuda Tailscale'i kapatın.", cgnat.String()), off...),
		},
	}
}

func tailscaleInstall(os string) []Command {
	switch os {
	case osLinux:
		return []Command{
			cmd(os, "Install", "Kurun", "curl -fsSL https://tailscale.com/install.sh | sh"),
			cmd(os, "Connect", "Bağlanın", "sudo tailscale up"),
		}
	case osAlpine:
		return []Command{
			cmd(os, "Install (as root)", "Kurun (root olarak)", "apk add tailscale && rc-update add tailscale; rc-service tailscale start"),
			cmd(os, "Connect", "Bağlanın", "tailscale up"),
		}
	case osFreeBSD:
		return []Command{
			cmd(os, "Install (as root)", "Kurun (root olarak)", "pkg install -y tailscale && sysrc tailscaled_enable=YES && service tailscaled start"),
			cmd(os, "Connect", "Bağlanın", "tailscale up"),
		}
	}
	return nil
}
