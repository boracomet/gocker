package security

import (
	"context"
	"strings"

	"github.com/boracomet/gocker/internal/core"
)

var guardTitle = core.T("Protection against password guessing", "Şifre denemelerine karşı koruma")

// sshGuard looks for a tool that really blocks attackers. That its service runs is not enough:
// outside Debian and Ubuntu fail2ban starts without watching anything.
func sshGuard(ctx context.Context, e *env) *Check {
	if e.goos != "linux" && e.goos != "freebsd" {
		return nil
	}
	if c, err := sshServer(ctx, e); c == nil && err == nil {
		return nil
	}
	fail2ban, sshguard := false, false
	if e.goos == "freebsd" {
		rc, err := rcConf(e)
		if err != nil {
			return unknown(guardTitle, core.T("We could not read the start-up settings.", "Başlangıç ayarlarını okuyamadık."), core.Text{})
		}
		fail2ban, sshguard = rc["fail2ban_enable"] == "yes", rc["sshguard_enable"] == "yes"
	} else {
		fail2ban, sshguard = active(ctx, e, "fail2ban"), active(ctx, e, "sshguard")
	}
	good := okay(core.T("Repeated sign-in attempts get blocked", "Tekrarlanan giriş denemeleri engelleniyor"),
		core.T("A tool watches SSH and locks out addresses that keep failing.", "Bir araç SSH'yi izliyor ve sürekli başarısız olan adresleri engelliyor."))
	if sshguard && blocks(e) {
		return good
	}
	if fail2ban {
		out, code, err := e.run(ctx, "fail2ban-client", "status")
		_, jails, _ := strings.Cut(out, "Jail list:")
		switch {
		case err == nil && code == 0 && strings.Contains(jails, "ssh"):
			return good
		case !e.admin || err != nil:
			return unknown(guardTitle, core.T("fail2ban runs, but only an administrator can see whether it watches SSH.", "fail2ban çalışıyor, ancak SSH'yi izleyip izlemediğini yalnızca yönetici görebilir."),
				core.T("Ask it yourself. If the answer is that sshd does not exist, SSH is not watched yet.", "Kendiniz sorun. sshd bulunamadı yanıtını alırsanız SSH henüz izlenmiyor demektir."),
				rootCmd(e, "Does fail2ban watch SSH?", "fail2ban SSH'yi izliyor mu?", "fail2ban-client status sshd"))
		}
	}
	title := core.T("Nothing blocks password guessing", "Şifre denemelerini engelleyen bir şey yok")
	if fail2ban || sshguard {
		title = core.T("The tool against password guessing does not protect SSH yet", "Şifre denemelerine karşı kurulan araç SSH'yi henüz korumuyor")
	}
	return warn(title, core.T("Attackers can keep trying as long as they like.", "Saldırganlar istedikleri kadar deneme yapabilir."),
		core.T("Install fail2ban or sshguard and let it watch SSH. With key-only sign-in this matters much less.", "fail2ban veya sshguard kurup SSH'yi izlemesini sağlayın. Yalnızca anahtarla giriş açıksa bunun önemi çok azalır."), guardCommands(e, fail2ban)...)
}

// blocks reports whether sshguard is connected to a firewall. As installed on FreeBSD it is not.
func blocks(e *env) bool {
	for _, file := range []string{"/usr/local/etc/sshguard.conf", "/etc/sshguard/sshguard.conf", "/etc/sshguard.conf"} {
		conf, err := e.read(file)
		if err != nil {
			continue
		}
		backend := assignments(conf)["backend"]
		if strings.HasSuffix(backend, "/sshg-fw-pf") {
			// pf ignores the list of attackers until a rule uses it.
			rules, err := e.read("/etc/pf.conf")
			return err == nil && strings.Contains(rules, "<sshguard>")
		}
		return backend != "" && !strings.HasSuffix(backend, "null")
	}
	return false
}

func guardCommands(e *env, installed bool) []Command {
	if e.goos == "freebsd" {
		return []Command{
			rootCmd(e, "Install sshguard", "sshguard'ı kurun", "pkg install sshguard"),
			rootCmd(e, "Let the pf firewall drop the addresses it finds (turn pf on first, see Firewall)", "Bulduğu adresleri pf güvenlik duvarı engellesin (önce pf'yi açın, Güvenlik duvarı maddesine bakın)",
				`printf '%s\n' 'table <sshguard> persist' 'block in quick from <sshguard>' >> /etc/pf.conf && pfctl -nf /etc/pf.conf && service pf reload`),
			rootCmd(e, "Connect sshguard to pf and start it", "sshguard'ı pf'ye bağlayıp başlatın", "sysrc -f /usr/local/etc/sshguard.conf BACKEND=/usr/local/libexec/sshg-fw-pf && sysrc sshguard_enable=YES && service sshguard restart"),
		}
	}
	manager := packageManager(e)
	install := map[string]string{"apt": "apt install fail2ban", "dnf": "dnf install fail2ban", "zypper": "zypper install fail2ban", "apk": "apk add fail2ban", "pacman": "pacman -S fail2ban"}[manager]
	if install == "" {
		return nil
	}
	var out []Command
	if !installed {
		out = append(out, rootCmd(e, "Install fail2ban", "fail2ban'ı kurun", install))
		if manager == "apt" {
			return out // Debian and Ubuntu turn the SSH part on and start it
		}
	}
	start := "systemctl enable fail2ban && sudo systemctl restart fail2ban"
	if manager == "apk" {
		start = "rc-update add fail2ban; rc-service fail2ban restart"
	}
	return append(out,
		Command{Label: rootLabel(e, core.T("Let it watch SSH", "SSH'yi izlemesini sağlayın")), Command: `printf '%s\n' '[sshd]' 'enabled = true' | ` + asRoot(e, "tee /etc/fail2ban/jail.d/sshd.local")},
		rootCmd(e, "Start it", "Başlatın", start))
}
