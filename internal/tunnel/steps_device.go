package tunnel

import (
	"net"
	"net/netip"
	"path"
	"strconv"
	"strings"

	"github.com/boracomet/gocker/internal/core"
)

// peerSteps are for a device that was added a moment ago. The import comes first: its settings are
// on the screen only once. The server learns about the device before the tunnel is tried. name is what the
// tunnel is called on the device, link the page with the server's steps.
func (s *Service) peerSteps(os string, t tunnelSettings, name, link string, more []Step) []Step {
	steps := append([]Step{installDeviceStep(os), importStep(os, name), tellServerStep(link)}, more...)
	if s.Mode() == modeLocal {
		steps = append(steps, openPanelStep)
	}
	return append(steps, s.connectStep(os, t, name), undoDeviceStep(os, name))
}

// renewSteps are for a device with a new code. Until the server knows it, only the old tunnel leads to the panel.
func (s *Service) renewSteps(os string, t tunnelSettings, name, link string, more []Step) []Step {
	steps := append([]Step{importStep(os, name), tellServerStep(link)}, more...)
	old := core.T("Switch off the tunnel this device used until now, then delete it. Two of them at once get in each other's way.",
		"Bu cihazın şimdiye kadar kullandığı tüneli kapatın, sonra silin. İkisi aynı anda açıkken birbirini engeller.")
	if os == osLinux || os == osFreeBSD {
		old = join(old, core.Tf("\nIts file is in the folder %[1]s, and its name begins with %[2]s- too.", "\nDosyası %[1]s klasöründedir ve onun da adı %[2]s- ile başlar.", path.Dir(configPath(os)), tunnelName))
	}
	return append(steps, step(core.T("Delete the old tunnel on the device", "Cihazdaki eski tüneli silin"), old), s.connectStep(os, t, name), undoDeviceStep(os, name))
}

// newCodeStep is for devices whose file does not lead to every server with a tunnel of its own.
func newCodeStep(name string) Step {
	return step(core.T("Give the device a new code", "Cihaza yeni bir kod verin"), core.Tf(
		"%[1]s reaches the servers through this machine. For the servers with a tunnel of their own it needs a new code: press \"New code\" beside it.",
		"%[1]s sunuculara bu makine üzerinden ulaşır. Kendi tüneli olan sunucular için yeni bir kod gerekir: yanındaki \"Yeni kod\" düğmesine basın.", name))
}

func installDeviceStep(os string) Step {
	title := core.T("Install WireGuard on the device", "Cihaza WireGuard kurun")
	switch os {
	case osIOS:
		return step(title, core.T("Get the free WireGuard app from the App Store.", "Ücretsiz WireGuard uygulamasını App Store'dan yükleyin.")).at("https://apps.apple.com/app/wireguard/id1441195209")
	case osAndroid:
		return step(title, core.T("Get the free WireGuard app from Google Play.", "Ücretsiz WireGuard uygulamasını Google Play'den yükleyin.")).at("https://play.google.com/store/apps/details?id=com.wireguard.android")
	case osMac:
		return step(title, core.T("Get the free WireGuard app from the Mac App Store.", "Ücretsiz WireGuard uygulamasını Mac App Store'dan yükleyin.")).at("https://apps.apple.com/app/wireguard/id1451685025")
	case osWindows:
		return step(title, core.T("Download the Windows installer from the official page and open it.", "Windows kurulum dosyasını resmî sayfadan indirip açın.")).at(installPage)
	case osFreeBSD:
		return step(title, core.T("Open a terminal and become the administrator with the first line. Run the later commands in the same window.",
			"Bir terminal açın ve ilk satırla yönetici olun. Sonraki komutları da aynı pencerede çalıştırın."),
			cmd(os, "Become the administrator", "Yönetici olun", "su -"),
			cmd(os, "Install", "Kurun", "pkg install -y wireguard-tools")).at(installPage)
	}
	return step(title, core.T("Open a terminal and run only the line for your system.", "Bir terminal açın ve yalnızca sisteminize uyan satırı çalıştırın."),
		linuxInstall()...).at(installPage)
}

// exampleTunnel stands for the name of the tunnel in the guide, where there is no device yet.
const exampleTunnel = tunnelName + "-XXXX"

// downloads finds the browser's folder, which has another name on a desktop in another language.
const downloads = `"$(xdg-user-dir DOWNLOAD 2>/dev/null || echo ~/Downloads)/`

// importStep quotes the buttons of the official apps, which are translated.
func importStep(os, name string) Step {
	title := core.T("Bring the settings to the device", "Ayarları cihaza aktarın")
	fileName := name + ".conf"
	once := core.T("\nDo this before you close the window: the settings are shown only once. Keep the file and the QR code as safe as a password.",
		"\nBunu pencereyi kapatmadan yapın: ayarlar yalnızca bir kez gösterilir. Dosyayı ve QR kodu bir şifre gibi koruyun.")
	if name == exampleTunnel {
		once = join(once, core.Tf("\nXXXX in %[1]s stands for four characters: every device gets its own.", "\n%[1]s içindeki XXXX dört karakterin yerini tutar: her cihazınki farklıdır.", name))
	}
	switch os {
	case osIOS:
		return step(title, join(core.Tf(
			"In the app tap the plus sign → \"Create from QR code\" and point the camera at the code. Name it %[1]s and allow the VPN settings. If you are reading this on the same device, download the file and choose \"Create from file or archive\".",
			"Uygulamada artı işaretine → \"QR kodundan ekle\" (İngilizcesi \"Create from QR code\") seçeneğine dokunun ve kamerayı koda tutun. Adını %[1]s yapın ve VPN ayarlarına izin verin. Bunu aynı cihazda okuyorsanız dosyayı indirip \"Dosya veya arşivden ekle\" (\"Create from file or archive\") seçeneğini kullanın.", name), once))
	case osAndroid:
		return step(title, join(core.Tf(
			"In the app tap the plus sign → \"Scan from QR code\" and point the camera at the code. Name it %[1]s. If you are reading this on the same device, download the file and choose \"Import from file or archive\".",
			"Uygulamada artı işaretine → \"QR kodu okut\" (İngilizcesi \"Scan from QR code\") seçeneğine dokunun ve kamerayı koda tutun. Adını %[1]s yapın. Bunu aynı cihazda okuyorsanız dosyayı indirip \"Dosyadan veya arşivden içe aktar\" (\"Import from file or archive\") seçeneğini kullanın.", name), once))
	case osMac, osWindows:
		return step(title, join(core.Tf(
			"Download the file. In the WireGuard window choose \"Import tunnel(s) from file\" and pick %[1]s. Allow the VPN settings if you are asked, then delete the downloaded file.",
			"Dosyayı indirin. WireGuard penceresinde \"Tünelleri dosyadan içe aktar\" (İngilizcesi \"Import tunnel(s) from file\") seçeneğini açıp %[1]s dosyasını seçin. Sorulursa VPN ayarlarına izin verin, sonra indirilen dosyayı silin.", fileName), once))
	}
	file := deviceConfig(os, name)
	if os == osFreeBSD {
		from := "/home/YOU/Downloads/" + fileName // "su -" changes what ~ means
		return step(title, join(core.T("Download the file. The line below moves it from your Downloads folder to its place. Replace YOU with your user name, two times, and the name of the folder if yours is called differently.",
			"Dosyayı indirin. Aşağıdaki satır onu indirme klasörünüzden yerine taşır. YOU yerine iki kez kullanıcı adınızı yazın; klasörünüzün adı farklıysa (örneğin İndirilenler) Downloads yerine onu yazın."), once),
			cmd(os, "Move the file", "Dosyayı taşıyın", "mkdir -p -m 700 "+path.Dir(file)+" && install -m 600 "+from+" "+file+" && rm "+from))
	}
	from := downloads + fileName + `"`
	return step(title, join(core.T("Download the file. The line below moves it from your downloads folder to its place; change the path if it is elsewhere.",
		"Dosyayı indirin. Aşağıdaki satır onu indirme klasörünüzden yerine taşır; dosya başka yerdeyse yolu değiştirin."), once),
		cmd(os, "Move the file", "Dosyayı taşıyın", "sudo install -D -m 600 "+from+" "+file+" && rm "+from))
}

// deviceConfig is where a device's settings belong on systems that use wg-quick.
func deviceConfig(os, name string) string { return path.Join(path.Dir(configPath(os)), name+".conf") }

func (s *Service) connectStep(os string, t tunnelSettings, name string) Step {
	on := core.Tf("Switch %[1]s on in the WireGuard app.", "WireGuard uygulamasında %[1]s tünelini açın.", name)
	stay := core.T(" Other web sites do not use the tunnel, so you can leave it on.", " Diğer siteler tüneli kullanmaz, bu yüzden açık bırakabilirsiniz.")
	var commands []Command
	switch os {
	case osLinux, osFreeBSD:
		on = core.T("Turn the tunnel on with the line below.", "Aşağıdaki satırla tüneli açın.")
		stay = join(stay, core.T(" After a restart of the device run the line again.", " Cihaz yeniden başlarsa satırı tekrar çalıştırın."))
		commands = []Command{cmd(os, "Turn on", "Açın", root(os, "wg-quick up "+name)), cmd(os, "Turn off", "Kapatın", root(os, "wg-quick down "+name))}
	case osIOS, osAndroid:
		stay = join(stay, core.T(" A phone runs only one VPN at a time, though: this one switches off a company VPN, Tailscale or an ad blocker that works as a VPN, and they switch this one off.",
			" Yalnız, telefon aynı anda tek bir VPN çalıştırır: bu tünel şirket VPN'ini, Tailscale'i ya da VPN gibi çalışan bir reklam engelleyiciyi kapatır; onlar da bunu kapatır."))
	}
	hints := core.Tf(
		"\nNothing happens? Check in this order: the tunnel is still switched on here, the server has the new settings with this device in them, UDP port %[1]d is open there, and %[2]s really is the server's address. If that address has changed, change the line Endpoint in the tunnel's settings on this device, or remove the device in the panel and add it again.",
		"\nBir şey olmuyor mu? Sırayla denetleyin: tünel burada hâlâ açık mı, sunucuda bu cihazı da içeren yeni ayarlar var mı, orada UDP %[1]d portu açık mı ve %[2]s gerçekten sunucunun adresi mi? O adres değiştiyse bu cihazdaki tünel ayarlarında Endpoint satırını değiştirin ya da cihazı panelden kaldırıp yeniden ekleyin.", t.Port, t.Endpoint)
	if ip, err := netip.ParseAddr(t.Endpoint); err == nil && ip.Is6() {
		hints = join(hints, core.T("\nThe server has an IPv6 address, and some networks only know IPv4: they cannot reach it. Try another network, for example your phone's mobile data.",
			"\nSunucunun adresi IPv6'dır ve bazı ağlar yalnızca IPv4 bilir: onlar bu adrese ulaşamaz. Başka bir ağ deneyin, örneğin telefonunuzun mobil verisini."))
	}
	open := core.T(" Then open the address below in the browser of the device: the panel appears.", " Sonra cihazın tarayıcısında aşağıdaki adresi açın: panel görünür.")
	return step(core.T("Turn it on and try it", "Açın ve deneyin"), join(join(join(on, open), stay), hints), commands...).at(s.urlAt(t.server().String()))
}

// newEndpointStep is for devices that were added before the server's address or port changed.
func newEndpointStep(t tunnelSettings) Step {
	return step(core.T("Change the address on your devices", "Cihazlarınızdaki adresi değiştirin"), core.Tf(
		"The devices you already have still look for the server where it was. On each of them open the settings of the tunnel in the WireGuard app, press Edit and change one line to: Endpoint = %[1]s\nOr remove the device here and add it again.",
		"Mevcut cihazlarınız sunucuyu hâlâ eski yerinde arar. Her birinde WireGuard uygulamasında tünelin ayarlarını açın, \"Düzenle\" (\"Edit\") düğmesine basın ve bir satırı şöyle değiştirin: Endpoint = %[1]s\nYa da cihazı buradan kaldırıp yeniden ekleyin.", net.JoinHostPort(t.Endpoint, strconv.Itoa(t.Port))))
}

// widenStep is for devices whose file was made before there were doors.
func widenStep(names []string, allowed string) Step {
	return step(core.T("Change one line on older devices", "Eski cihazlarda bir satırı değiştirin"), core.Tf(
		"These devices only know the way to the panel: %[1]s. In the WireGuard app open the tunnel, press Edit and change Allowed IPs to: %[2]s\nOr remove the device here and add it again.",
		"Bu cihazlar yalnızca panele giden yolu biliyor: %[1]s. WireGuard uygulamasında tüneli açın, \"Düzenle\" (\"Edit\") düğmesine basın ve \"Allowed IPs\" (izin verilen IP adresleri) satırını şöyle değiştirin: %[2]s\nYa da cihazı buradan kaldırıp yeniden ekleyin.",
		strings.Join(names, ", "), allowed))
}

func undoDeviceStep(os, name string) Step {
	title := core.T("If the device is lost or no longer needed", "Cihaz kaybolursa ya da artık gerekmezse")
	body := core.T("Remove it in the panel under My devices and follow the step shown there on the server. After that its key opens nothing. On the device itself delete the tunnel in the WireGuard app.",
		"Panelde Cihazlarım bölümünden kaldırın ve orada gösterilen adımı sunucuda uygulayın. Bundan sonra anahtarı hiçbir şey açmaz. Cihazın kendisinde tüneli WireGuard uygulamasından silin.")
	if os != osLinux && os != osFreeBSD {
		return step(title, body)
	}
	return step(title, core.T("Remove it in the panel under My devices and follow the step shown there on the server. After that its key opens nothing. On the device itself run the line below.",
		"Panelde Cihazlarım bölümünden kaldırın ve orada gösterilen adımı sunucuda uygulayın. Bundan sonra anahtarı hiçbir şey açmaz. Cihazın kendisinde aşağıdaki satırı çalıştırın."),
		cmd(os, "Turn off and delete on the device", "Cihazda kapatın ve silin", root(os, "wg-quick down "+name)+"; "+root(os, "rm "+deviceConfig(os, name))))
}
