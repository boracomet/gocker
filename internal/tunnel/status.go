package tunnel

import (
	"net/netip"
	"os"
	"os/exec"
	"runtime"
	"slices"

	"github.com/boracomet/gocker/internal/core"
)

type tunnelStatus struct {
	Installed bool      `json:"installed"`
	Running   bool      `json:"running"`
	Message   core.Text `json:"message"`
}

func (i iface) has(ip netip.Addr) bool {
	return ip.IsValid() && slices.ContainsFunc(i.addrs, func(a netip.Prefix) bool { return a.Addr() == ip })
}

// up looks without administrator rights: the tunnel is on when an active interface has the server's address.
func (s *Service) up(server netip.Addr) bool {
	ifs, err := s.interfaces()
	return err == nil && slices.ContainsFunc(ifs, func(i iface) bool { return i.up && i.has(server) })
}

// status describes the tunnel t, which is empty while it is not set up. outdated: see compare.
func (s *Service) status(t tunnelSettings, outdated bool) tunnelStatus {
	p := s.policy.Load()
	st := tunnelStatus{Running: s.up(t.server())}
	st.Installed = st.Running || wireguardInstalled()
	stranger := s.strangerAt()
	switch {
	case p.tunnelDamaged:
		st.Message = core.T("The saved tunnel settings could not be read. Prepare the tunnel again; your devices and their keys are still here.",
			"Kayıtlı tünel ayarları okunamadı. Tüneli yeniden hazırlayın; cihazlarınız ve anahtarları hâlâ burada.")
	case !t.server().IsValid():
		st.Message = core.T("The tunnel is not set up yet.", "Tünel henüz kurulmadı.")
	case stranger != "":
		st.Message = strangerText(stranger)
	case st.Running && s.lacksDoors():
		st.Message = core.T(
			"The running tunnel does not know the addresses of your servers yet. Press \"Show the setup steps\".",
			"Çalışan tünel sunucularınızın adreslerini henüz bilmiyor. \"Kurulum adımlarını göster\" düğmesine basın.")
	case st.Running && outdated:
		st.Message = core.T(
			"The running tunnel does not know the newest changes yet: a new device cannot connect, and a removed one still can. Press \"Show the setup steps\".",
			"Çalışan tünel son değişiklikleri henüz bilmiyor: yeni bir cihaz bağlanamaz, kaldırılan bir cihaz ise hâlâ bağlanabilir. \"Kurulum adımlarını göster\" düğmesine basın.")
	case st.Running && p.mode == modeLocal:
		st.Message = core.T(
			"The tunnel is up, but the panel still accepts only this machine. Under \"Who can open it\" choose \"My devices, through a tunnel\".",
			"Tünel açık, ama panel hâlâ yalnızca bu makineyi kabul ediyor. \"Kim açabilir\" bölümünde \"Cihazlarım, tünelden\" seçeneğini seçin.")
	case st.Running:
		st.Message = core.T(
			"Your devices can open the panel through it. WireGuard shows when a device last connected, in its app or with: sudo wg show",
			"Cihazlarınız paneli onun üzerinden açabilir. Bir cihazın en son ne zaman bağlandığını WireGuard uygulamasında ya da şu komutla görürsünüz: sudo wg show")
	case st.Installed:
		st.Message = core.T("WireGuard is installed, but the tunnel is not on. Follow the setup steps.", "WireGuard kurulu ama tünel açık değil. Kurulum adımlarını izleyin.")
	default:
		st.Message = core.T("WireGuard was not found on this machine. The setup steps show how to install it.", "Bu makinede WireGuard bulunamadı. Kurulum adımları nasıl kurulacağını gösterir.")
	}
	if t.insideOnly() {
		st.Message = join(st.Message, core.Tf(
			" The address %[1]s works only inside this network, not from anywhere else.",
			" %[1]s adresi yalnızca bu ağın içinde çalışır, başka yerden çalışmaz.", t.Endpoint))
	}
	return st
}

// insideOnly reports whether the endpoint is an address the internet cannot reach.
func (t tunnelSettings) insideOnly() bool {
	ip, err := netip.ParseAddr(t.Endpoint)
	return err == nil && !isPublic(ip)
}

// wireguardInstalled also checks the usual places, because a service often has a short PATH.
func wireguardInstalled() bool {
	if _, err := exec.LookPath("wg"); err == nil {
		return true
	}
	places := []string{"/usr/bin/wg", "/usr/local/bin/wg", "/opt/homebrew/bin/wg"}
	if runtime.GOOS == "windows" {
		places = []string{os.Getenv("ProgramFiles") + `\WireGuard\wireguard.exe`}
	}
	return slices.ContainsFunc(places, func(p string) bool { _, err := os.Stat(p); return err == nil })
}
