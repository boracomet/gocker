package tunnel

import (
	"strings"
	"unicode"

	"github.com/boracomet/gocker/internal/core"
)

var (
	errConfirmMissing = &core.Error{Status: 403, Code: "confirm_required", Message: core.T("Please type your password again to continue.", "Devam etmek için lütfen şifrenizi yeniden yazın.")}

	errOwnersOnly = &core.Error{Status: 403, Code: "forbidden", Message: core.T("Only owners and administrators may change how the panel is opened, because links in mails point there. You can change the list of networks.", "Panelin nasıl açıldığını yalnızca sahipler ve yöneticiler değiştirebilir, çünkü e-postalardaki bağlantılar oraya gider. Siz ağ listesini değiştirebilirsiniz.")}

	errMode = core.Bad("mode", "bad_mode", core.T("Choose who may open the panel: this computer only, private access, or everyone.", "Paneli kimin açabileceğini seçin: yalnızca bu bilgisayar, özel erişim veya herkes."))

	errAllow = core.Bad("allow", "bad_allow", core.T("Write each network like 192.168.1.0/24 or a single address like 203.0.113.7, at most 64 of them. Public ranges must be /16 or smaller; to let everyone in, choose the whole internet instead.", "Her ağı 192.168.1.0/24, tek bir adresi 203.0.113.7 biçiminde yazın, en fazla 64 tane. Dış ağ aralıkları en çok /16 genişliğinde olabilir; herkese açmak için tüm internet seçeneğini kullanın."))

	errHosts = core.Bad("hosts", "bad_host", core.T("Write each name like panel.example.com, without http:// or a port, at most 32 of them. Names ending in .localhost belong to your apps.", "Her adı panel.ornek.com biçiminde, http:// ve port olmadan yazın, en fazla 32 tane. .localhost ile biten adlar uygulamalarınıza aittir."))

	errPanelHost = core.Bad("panelHost", "bad_panel_host", core.T("Write the panel's domain name like panel.example.com, without http:// or a port.", "Panelin alan adını panel.ornek.com biçiminde, http:// ve port olmadan yazın."))

	errPanelHostNeeded = core.Bad("panelHost", "panel_host_required", core.T("To open the panel to everyone, first enter a domain name for it that points to this server.", "Paneli herkese açmak için önce bu sunucuyu gösteren bir alan adı girin."))

	errTwoFactorNeeded = core.Conflict("two_factor_required", core.T("Turn on two-step sign-in for your own account first, then open the panel to everyone.", "Önce kendi hesabınız için iki adımlı girişi açın, sonra paneli herkese açın."))

	errLockOut = core.Conflict("would_lock_you_out", core.T("With these settings you could not open the panel any more from where you are now. Connect through the tunnel or over SSH first, then change this again.", "Bu ayarlarla paneli şu an bulunduğunuz yerden bir daha açamazdınız. Önce tünelden ya da SSH ile bağlanın, sonra bu ayarı yeniden değiştirin."))

	errEndpoint = core.Bad("endpoint", "bad_endpoint", core.T("Enter this server's public IP address or domain name, without http:// or a port.", "Bu sunucunun genel IP adresini veya alan adını http:// ve port olmadan girin."))

	errPort = core.Bad("port", "bad_port", core.T("The port must be a number between 1 and 65535. 51820 is the usual one.", "Port 1 ile 65535 arasında bir sayı olmalıdır. Genellikle 51820 kullanılır."))

	errPortUsed = core.Bad("port", "port_in_use", core.T("Another program on this machine already uses this port, often another WireGuard tunnel. Choose another one, for example 51821.", "Bu makinedeki başka bir program bu portu zaten kullanıyor; çoğu zaman bu, başka bir WireGuard tünelidir. Başka bir port seçin, örneğin 51821."))

	errOwnersTunnel = &core.Error{Status: 403, Code: "forbidden", Message: core.T("Only owners and administrators may set up the tunnel or change its address, because links in mails and every device follow it. You can add and remove devices.", "Tüneli yalnızca sahipler ve yöneticiler kurabilir ya da adresini değiştirebilir, çünkü e-postalardaki bağlantılar ve tüm cihazlar ona göre çalışır. Siz cihaz ekleyip kaldırabilirsiniz.")}

	errNetwork = core.Bad("network", "bad_network", core.T("Use a private range such as 10.77.0.0/24 (10.x, 172.16–31.x or 192.168.x, size /16 to /29).", "10.77.0.0/24 gibi özel bir aralık kullanın (10.x, 172.16–31.x veya 192.168.x; boyut /16 ile /29 arası)."))

	errNetworkOverlap = core.Bad("network", "network_in_use", core.T("This server already uses that address range for something else. Choose another one, for example 10.88.0.0/24.", "Bu sunucu o adres aralığını zaten başka bir şey için kullanıyor. Başka bir aralık seçin, örneğin 10.88.0.0/24."))

	errNetworkPeers = core.Conflict("network_has_devices", core.T("The address range cannot change while devices are connected to it. Remove the devices first.", "Cihazlar tanımlıyken adres aralığı değiştirilemez. Önce cihazları kaldırın."))

	errNotSetUp = core.Conflict("tunnel_not_set_up", core.T("Set up the private tunnel first.", "Önce özel tüneli kurun."))

	errPeerName = core.Bad("name", "bad_name", core.T("Give the device a short name with English letters, digits and dashes, for example ayse-phone.", "Cihaza İngilizce harfler, rakamlar ve tireden oluşan kısa bir ad verin, örneğin ayse-telefon."))

	errPeerExists = core.Bad("name", "name_taken", core.T("A device with this name already exists. Choose another name.", "Bu adda bir cihaz zaten var. Başka bir ad seçin."))

	errNoAddress = core.Conflict("no_free_address", core.T("There is no free address left for another device. Remove a device you no longer use.", "Yeni cihaz için boş adres kalmadı. Kullanmadığınız bir cihazı kaldırın."))

	errOS = core.Bad("os", "bad_os", core.T("Choose the operating system from the list.", "İşletim sistemini listeden seçin."))

	errMethod = core.Bad("method", "bad_method", core.T("Choose WireGuard, SSH or Tailscale.", "WireGuard, SSH veya Tailscale seçin."))
)

// errNameUsed is for a panel name that one of the apps already has.
func errNameUsed(field string) error {
	e := core.Conflict("name_in_use", core.T("This name already belongs to one of your apps. Choose another name for the panel.", "Bu ad uygulamalarınızdan birine ait. Panel için başka bir ad seçin."))
	e.Field = field
	return e
}

// orSpelling explains the one mistake people cannot guess: names with letters such as ü.
func orSpelling(value string, e *core.Error) error {
	if !strings.ContainsFunc(value, func(r rune) bool { return r > unicode.MaxASCII }) {
		return e
	}
	return core.Bad(e.Field, e.Code, core.T(
		"Names with letters such as ü or ş have a second spelling that starts with xn--. Your domain provider shows it; please type that one.",
		"ü ya da ş gibi harfler içeren adların xn-- ile başlayan ikinci bir yazımı vardır. Alan adı sağlayıcınız bunu gösterir; lütfen o yazımı girin."))
}
