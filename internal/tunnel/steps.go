package tunnel

import (
	"fmt"
	"os"
	"path"
	"runtime"
	"slices"

	"github.com/gin-gonic/gin"

	"github.com/boracomet/gocker/internal/core"
)

// Step is one instruction for a person. A line break in Body starts a new paragraph.
type Step struct {
	Title    core.Text `json:"title"`
	Body     core.Text `json:"body"`
	Commands []Command `json:"commands"`
	Link     string    `json:"link"`
}

// Command is something to copy into a terminal. It never holds a secret.
type Command struct {
	Label   core.Text `json:"label"`
	Command string    `json:"command"`
	OS      string    `json:"os"`
}

func step(title, body core.Text, commands ...Command) Step {
	return Step{Title: title, Body: body, Commands: append([]Command{}, commands...)} // never null in JSON
}

func (s Step) at(link string) Step { s.Link = link; return s }

func cmd(os, en, tr, command string) Command {
	if os == osAlpine {
		os = osLinux
	}
	return Command{Label: core.T(en, tr), Command: command, OS: os}
}

// The names the API uses for systems.
const (
	osMac     = "macos"
	osWindows = "windows"
	osLinux   = "linux"
	osFreeBSD = "freebsd"
	osIOS     = "ios"
	osAndroid = "android"

	osAlpine = "alpine" // never leaves this package: a Linux without systemd and usually without sudo
)

func hostOS() string {
	if runtime.GOOS == "darwin" {
		return osMac
	}
	return runtime.GOOS
}

// hostSystem is hostOS with the one Linux that needs other commands told apart.
func hostSystem() string {
	if _, err := os.Stat("/etc/alpine-release"); err == nil && runtime.GOOS == "linux" {
		return osAlpine
	}
	return hostOS()
}

// serverOS reads the system of the machine Gocker runs on; "" means this one.
func (s *Service) serverOS(v string) (string, bool) {
	if v == "" || v == osLinux && s.host == osAlpine {
		return s.host, true
	}
	return v, slices.Contains([]string{osLinux, osFreeBSD, osMac, osWindows}, v)
}

func deviceOS(v string) bool {
	return slices.Contains([]string{osMac, osWindows, osLinux, osFreeBSD, osIOS, osAndroid}, v)
}

// configPath is where the server's settings belong. wg-quick does not look into Homebrew's folder by
// itself, so the commands always name the whole path there.
func configPath(os string) string {
	switch os {
	case osWindows:
		return tunnelName + ".conf" // the WireGuard app keeps its own copy
	case osFreeBSD:
		return "/usr/local/etc/wireguard/" + tunnelName + ".conf"
	case osMac:
		if runtime.GOOS == "darwin" && runtime.GOARCH == "amd64" {
			return "/usr/local/etc/wireguard/" + tunnelName + ".conf"
		}
		return "/opt/homebrew/etc/wireguard/" + tunnelName + ".conf"
	}
	return "/etc/wireguard/" + tunnelName + ".conf"
}

// root puts sudo in front where people have it. On FreeBSD and Alpine the first step asks to become root instead.
func root(os, command string) string {
	if os == osFreeBSD || os == osAlpine {
		return command
	}
	return "sudo " + command
}

// saveCommand waits for the settings to be pasted, so the keys never appear in a command or its history.
func saveCommand(os string) Command {
	return cmd(os, "Save the settings", "Ayarları kaydedin", root(os, "sh -c '"+saveScript(configPath(os))+"'"))
}

// saveScript replaces the file only when settings really came: pasting nothing would otherwise empty a file
// that works, and nobody would notice before the next restart.
func saveScript(file string) string {
	return fmt.Sprintf(`umask 077; mkdir -p %[1]s; cat > %[2]s.new; if grep -qF "[Interface]" %[2]s.new; then mv -f %[2]s.new %[2]s; else rm -f %[2]s.new; echo "Nothing was saved. / Hiçbir şey kaydedilmedi."; fi`, path.Dir(file), file)
}

// settingsHere says where the settings are when they come together with the steps.
func settingsHere(os string) core.Text {
	return core.Tf("Below these steps there is a line named %[1]s. Open it and copy the settings in it.",
		"Bu adımların altında %[1]s adlı bir satır var. Onu açıp içindeki ayarları kopyalayın.", configPath(os))
}

// settingsThere is for the places that do not show the settings themselves.
func settingsThere(os string) core.Text {
	return core.Tf("In the panel open Private access → My devices and press \"Show the setup steps\". Below the steps there is a line named %[1]s: open it and copy the settings in it.",
		"Panelde Özel erişim → Cihazlarım bölümünü açıp \"Kurulum adımlarını göster\" düğmesine basın. Adımların altında %[1]s adlı bir satır var: onu açıp içindeki ayarları kopyalayın.", configPath(os))
}

const devicesPage = "/access/devices"

// pageLink is a page of the panel at the address the person has open right now. It opens in a second tab, so
// a window that shows something only once can stay open.
func pageLink(c *gin.Context, page string) string {
	scheme := "http"
	if c.Request.TLS != nil {
		scheme = "https"
	}
	return scheme + "://" + c.Request.Host + "/#" + page
}

// splitTunnel says what a split tunnel is and why it is good.
var splitTunnel = core.T(
	"A split tunnel is a private, encrypted line that carries only the panel, and your servers if you switch that on. Everything else your device does uses your normal internet at full speed and never passes through the server.",
	"Bölünmüş tünel (split tunnel), yalnızca paneli ve isterseniz sunucularınızı taşıyan özel ve şifreli bir hattır. Cihazınızın yaptığı diğer her şey normal internetinizi tam hızda kullanır ve sunucudan hiç geçmez.")

var prepareStep = step(
	core.T("Prepare the tunnel in the panel", "Tüneli panelde hazırlayın"),
	core.T("Open Private access → My devices (tunnel), enter the address of this machine and press \"Prepare the tunnel\". Gocker makes the keys and all settings.\nIs the machine at home or in an office? Then the address is the internet address of your router (WAN), which its own settings page shows.",
		"Özel erişim → Cihazlarım (tünel) bölümünü açın, bu makinenin adresini yazın ve \"Tüneli hazırla\" düğmesine basın. Anahtarları ve tüm ayarları Gocker oluşturur.\nMakine evde ya da ofiste mi? O zaman yazacağınız adres modeminizin internet (WAN) adresidir; modemin kendi ayar sayfasında görünür."))

// setUpHereStep takes the place of the server's steps while their addresses and ports are not chosen yet.
var setUpHereStep = step(
	core.T("Set this machine up", "Bu makineyi kurun"),
	core.T("Then press \"Show the setup steps\" on the same page. It lists every step with the right values for this machine: install WireGuard, save the settings, open one port and turn the tunnel on.",
		"Sonra aynı sayfada \"Kurulum adımlarını göster\" düğmesine basın. Her adım bu makineye uygun değerlerle sıralanır: WireGuard'ı kurun, ayarları kaydedin, tek bir port açın ve tüneli açın."))

var openPanelStep = step(
	core.T("Let your devices open the panel", "Cihazlarınızın paneli açmasına izin verin"),
	core.T("In the panel open Private access → Who can open it, choose \"My devices, through a tunnel\" and save. Until then the panel accepts only this machine.",
		"Panelde Özel erişim → Kim açabilir bölümünü açın, \"Cihazlarım, tünelden\" seçeneğini seçip kaydedin. O zamana kadar panel yalnızca bu makineyi kabul eder."))

var addDeviceStep = step(
	core.T("Add your phone or computer", "Telefonunuzu ya da bilgisayarınızı ekleyin"),
	core.T("Under My devices press \"Add a device\". You get a QR code and a file for it. Give every device its own entry, then you can remove a lost one without touching the others.",
		"Cihazlarım bölümünde \"Cihaz ekle\" düğmesine basın. Cihaz için bir QR kod ve bir dosya alırsınız. Her cihazı ayrı ekleyin; böylece kaybolan birini diğerlerine dokunmadan kaldırabilirsiniz."))

// nextSteps is what is still missing until the first device can open the panel.
func (s *Service) nextSteps(t tunnelSettings, running, outdated bool, peers int, link string) []Step {
	steps := []Step{}
	switch {
	case !running:
		steps = append(steps, s.serverSteps(s.host, t, settingsThere(s.host))...)
	case s.lacksDoors():
		steps = append(steps, giveAddressesStep(link))
	case outdated:
		steps = append(steps, tellServerStep(link))
	}
	if running {
		steps = append(steps, s.endOwnHere(s.host)...)
	}
	if s.Mode() == modeLocal {
		steps = append(steps, openPanelStep)
	}
	if peers == 0 {
		steps = append(steps, addDeviceStep)
	}
	return steps
}
