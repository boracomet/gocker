package security

import (
	"context"
	"encoding/json"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/boracomet/gocker/internal/core"
)

const staleLists = 14 * 24 * time.Hour

func machineChecks(dataDir string) []check {
	return []check{
		{"machine.updates", groupMachine, 6, core.T("System updates", "Sistem güncellemeleri"), updates},
		{"machine.autoupdates", groupMachine, 4, core.T("Automatic updates", "Otomatik güncellemeler"), autoUpdates},
		{"machine.encryption", groupMachine, 2, core.T("Disk encryption", "Disk şifreleme"), encryption},
		{"machine.disk", groupMachine, 5, core.T("Free disk space", "Boş disk alanı"), func(ctx context.Context, e *env) *Check { return freeDisk(ctx, e, dataDir) }},
		{"machine.clock", groupMachine, 3, core.T("Clock synchronisation", "Saat eşitleme"), clockSync},
	}
}

var updatesTitle = core.T("System updates", "Sistem güncellemeleri")

func powershell(ctx context.Context, e *env, script string) (string, bool) {
	out, code, err := e.run(ctx, "powershell.exe", "-NoProfile", "-NonInteractive", "-Command", script)
	return strings.TrimSpace(out), err == nil && code == 0
}

// countLines counts the lines that match.
func countLines(out string, match func(string) bool) (n int) {
	for line := range strings.Lines(out) {
		if match(strings.TrimRight(line, "\r\n")) {
			n++
		}
	}
	return n
}

func unknownUpdates(why core.Text, cmds ...Command) *Check {
	return unknown(updatesTitle, why, core.T("Refresh the package list and look for updates yourself.", "Paket listesini yenileyip güncellemelere kendiniz bakın."), cmds...)
}

var (
	notRead  = core.T("We could not ask the system which updates are waiting.", "Sistemden bekleyen güncellemeleri öğrenemedik.")
	oldLists = core.T("The list of available packages is old or missing, so it would not show new updates.", "Mevcut paket listesi eski ya da yok, bu yüzden yeni güncellemeleri göstermez.")
)

// pending turns a count into the finding, with the commands that install the updates.
func pending(n int, cmds ...Command) *Check {
	if n == 0 {
		return okay(core.T("No updates are waiting", "Bekleyen güncelleme yok"),
			core.T("According to the system's package list, everything is current.", "Sistemin paket listesine göre her şey güncel."))
	}
	return warn(core.Tf("%d update(s) waiting", "Bekleyen güncelleme: %d", n),
		core.T("Updates often close security holes that are already known to attackers.", "Güncellemeler çoğu zaman saldırganların bildiği güvenlik açıklarını kapatır."),
		core.T("Install them at a quiet time. Some need a restart.", "Sakin bir zamanda kurun. Bazıları yeniden başlatma gerektirir."), cmds...)
}

// none is the answer when the system knows of no update, which means nothing when its lists are old.
func none(oldList bool, cmds ...Command) *Check {
	if oldList {
		return unknownUpdates(oldLists, cmds...)
	}
	return pending(0, cmds...)
}

// old reports that a file is missing or was last written long ago.
func old(e *env, paths ...string) bool {
	for _, p := range paths {
		if i, err := e.stat(p); err == nil {
			return e.now().Sub(i.ModTime()) > staleLists
		}
	}
	return true
}

// stale is old for lists that are spread over many files. The newest one counts: tools touch only what they looked at.
func stale(e *env, patterns ...string) bool {
	var newest time.Time
	for _, pattern := range patterns {
		for _, file := range e.glob(pattern) {
			if i, err := e.stat(file); err == nil && i.ModTime().After(newest) {
				newest = i.ModTime()
			}
		}
	}
	return e.now().Sub(newest) > staleLists
}

// dnfLists finds the package lists dnf uses: a normal account has its own copy.
func dnfLists(e *env) []string {
	if !e.admin {
		for _, p := range []string{e.getenv("HOME") + "/.cache/libdnf5/*/repodata/*", "/var/tmp/dnf-*/*/repodata/*"} {
			if len(e.glob(p)) > 0 {
				return []string{p}
			}
		}
	}
	return []string{"/var/cache/libdnf5/*/repodata/*", "/var/cache/dnf/*/repodata/*"}
}

func updates(ctx context.Context, e *env) *Check {
	run := func(name string, args ...string) (string, int, bool) {
		out, code, err := e.run(ctx, name, args...)
		return out, code, err == nil
	}
	switch e.goos {
	case "darwin":
		install := []Command{cmd("See the updates", "Güncellemeleri görün", "softwareupdate --list"), cmd("Install the recommended ones", "Önerilenleri kurun", "sudo softwareupdate --install --recommended")}
		// Asking Apple takes minutes; macOS already remembers what it found last.
		out, code, ran := run("defaults", "read", "/Library/Preferences/com.apple.SoftwareUpdate", "LastUpdatesAvailable")
		n, err := strconv.Atoi(strings.TrimSpace(out))
		if !ran || code != 0 || err != nil {
			return unknownUpdates(notRead, install...)
		}
		return pending(n, install...)
	case "windows":
		open := cmd("Open Windows Update (PowerShell)", "Windows Update'i açın (PowerShell)", "Start-Process ms-settings:windowsupdate")
		out, ok := powershell(ctx, e, "(Get-Service wuauserv).StartType")
		switch {
		case !ok || out == "":
			return unknownUpdates(notRead, open)
		case strings.EqualFold(out, "Disabled"):
			return bad(core.T("Windows Update is turned off", "Windows Update kapalı"),
				core.T("The machine gets no security fixes.", "Makine güvenlik düzeltmelerini alamıyor."),
				core.T("Turn the service on and then check for updates.", "Hizmeti açın, sonra güncellemeleri denetleyin."),
				cmd("Turn on Windows Update (PowerShell as administrator)", "Windows Update'i açın (yönetici PowerShell)", "Set-Service wuauserv -StartupType Manual"), open)
		}
		return unknownUpdates(core.T("Windows Update is on, but we did not ask it which updates are waiting.", "Windows Update açık, ancak bekleyen güncellemeleri sormadık."), open)
	case "freebsd":
		cmds := []Command{rootCmd(e, "Update packages", "Paketleri güncelleyin", "pkg update && pkg upgrade"), rootCmd(e, "Update the base system", "Temel sistemi güncelleyin", "freebsd-update fetch install")}
		out, code, ran := run("pkg", "audit", "-q")
		if !ran || code > 1 || strings.Contains(out, "vulnxml") {
			return unknownUpdates(notRead, append([]Command{rootCmd(e, "Fetch the list of vulnerable packages", "Açığı olan paketlerin listesini indirin", "pkg audit -F")}, cmds...)...)
		}
		n := countLines(out, func(l string) bool { return l != "" })
		if code == 0 {
			return okay(core.T("No package with a known hole", "Bilinen açığı olan paket yok"),
				core.T("This covers installed packages, not the base system.", "Bu, kurulu paketleri kapsar; temel sistemi kapsamaz."))
		}
		return pending(max(n, 1), cmds...)
	case "linux":
		return linuxUpdates(e, run)
	}
	return unknownUpdates(notRead)
}

func linuxUpdates(e *env, run func(string, ...string) (string, int, bool)) *Check {
	upgrade := func(command string) Command { return rootCmd(e, "Install updates", "Güncellemeleri kurun", command) }
	starts := func(prefix string) func(string) bool {
		return func(l string) bool { return strings.HasPrefix(l, prefix) }
	}
	switch packageManager(e) {
	case "apt":
		c := upgrade("apt update && sudo apt upgrade")
		if old(e, "/var/lib/apt/periodic/update-success-stamp", "/var/lib/apt/lists/partial", "/var/lib/apt/lists") {
			return unknownUpdates(oldLists, c)
		}
		// -s only pretends; it needs no rights and changes nothing. A new kernel is a new package,
		// which apt-get leaves out unless it is told to act like "apt upgrade".
		out, code, ran := run("apt-get", "-s", "-o", "Debug::NoLocking=true", "--with-new-pkgs", "upgrade")
		if !ran || code != 0 {
			return unknownUpdates(notRead, c)
		}
		return pending(countLines(out, starts("Inst ")), c)
	case "dnf":
		c := upgrade("dnf upgrade")
		out, code, ran := run("dnf", "-q", "--cacheonly", "check-update")
		switch {
		case ran && code == 0:
			return none(stale(e, dnfLists(e)...), c)
		case ran && code == 100:
			return pending(max(1, countLines(out, func(l string) bool { return len(strings.Fields(l)) == 3 && strings.Contains(l, ".") })), c)
		}
		return unknownUpdates(notRead, c)
	case "zypper":
		install := "update"
		if id := osID(e); id == "opensuse-tumbleweed" || id == "opensuse-slowroll" {
			install = "dup" // these replace the whole system with the newest one
		}
		c := upgrade("zypper refresh && sudo zypper " + install)
		out, code, ran := run("zypper", "--non-interactive", "--no-refresh", "list-updates")
		if !ran || code != 0 {
			return unknownUpdates(notRead, c)
		}
		if n := countLines(out, starts("v ")); n > 0 {
			return pending(n, c)
		}
		return none(stale(e, "/var/cache/zypp/raw/*/repodata/repomd.xml", "/var/cache/zypp/raw/*/content", "/var/cache/zypp/raw/*/cookie"), c)
	case "apk":
		c := upgrade("apk update && apk upgrade")
		lists := []string{"/var/cache/apk/APKINDEX.*", "/etc/apk/cache/APKINDEX.*"}
		if len(e.glob(lists[0]))+len(e.glob(lists[1])) == 0 {
			return unknownUpdates(oldLists, c)
		}
		out, code, ran := run("apk", "version", "-l", "<")
		if !ran || code != 0 {
			return unknownUpdates(notRead, c)
		}
		if n := countLines(out, func(l string) bool { return strings.Contains(l, " < ") }); n > 0 {
			return pending(n, c)
		}
		return none(stale(e, lists...), c)
	case "pacman":
		c := upgrade("pacman -Syu")
		if old(e, "/var/lib/pacman/sync") {
			return unknownUpdates(oldLists, c)
		}
		out, code, ran := run("pacman", "-Qu")
		if !ran || code > 1 || code == 1 && strings.TrimSpace(out) != "" {
			return unknownUpdates(notRead, c)
		}
		return pending(countLines(out, func(l string) bool { return l != "" }), c)
	}
	return unknownUpdates(notRead)
}

var (
	autoTitle = core.T("Automatic updates", "Otomatik güncellemeler")
	autoOn    = core.T("Security updates install by themselves", "Güvenlik güncellemeleri kendiliğinden kuruluyor")
	autoOnWhy = core.T("Holes get closed even when nobody is looking.", "Kimse bakmasa da açıklar kapatılır.")
	autoOff   = core.T("Updates are not installed automatically", "Güncellemeler otomatik kurulmuyor")
	autoWhy   = core.T("A server nobody logs in to stays open to old holes.", "Kimsenin giriş yapmadığı bir sunucu eski açıklara karşı savunmasız kalır.")
	autoFix   = core.T("Turn on automatic security updates.", "Otomatik güvenlik güncellemelerini açın.")
)

func autoUpdates(ctx context.Context, e *env) *Check {
	switch e.goos {
	case "linux":
		return linuxAuto(ctx, e)
	case "darwin":
		off, seen := false, false
		for _, key := range []string{"CriticalUpdateInstall", "AutomaticallyInstallMacOSUpdates"} {
			out, code, err := e.run(ctx, "defaults", "read", "/Library/Preferences/com.apple.SoftwareUpdate", key)
			if err == nil && code == 0 {
				seen, off = true, off || strings.TrimSpace(out) == "0"
			}
		}
		open := cmd("Open Software Update settings", "Yazılım Güncelleme ayarlarını açın", "open 'x-apple.systempreferences:com.apple.Software-Update-Settings.extension'")
		switch {
		case off:
			return warn(autoOff, autoWhy, autoFix, open)
		case seen:
			return okay(autoOn, autoOnWhy)
		}
		return unknown(autoTitle, core.T("macOS did not tell us how updates are set.", "macOS güncelleme ayarını bize bildirmedi."),
			core.T("Look in System Settings under Software Update.", "Sistem Ayarları'nda Yazılım Güncelleme bölümüne bakın."), open)
	case "freebsd":
		crontab, err := e.read("/etc/crontab")
		if err != nil {
			return unknown(autoTitle, core.T("We could not read the task schedule.", "Zamanlanmış görevleri okuyamadık."), autoFix)
		}
		if countLines(crontab, func(l string) bool { return !strings.HasPrefix(l, "#") && strings.Contains(l, "freebsd-update") }) > 0 {
			return okay(core.T("FreeBSD looks for updates every day", "FreeBSD her gün güncelleme arıyor"),
				core.T("It downloads them and sends mail; you install them.", "Güncellemeleri indirir ve e-posta gönderir; kurulumu siz yaparsınız."))
		}
		return warn(core.T("Nothing looks for updates automatically", "Güncellemeleri otomatik arayan bir görev yok"), autoWhy,
			core.T("Add a daily task that fetches updates; install them when you get the mail.", "Güncellemeleri indiren günlük bir görev ekleyin; e-posta gelince kurun."),
			rootCmd(e, "Look for updates daily", "Güncellemeleri her gün arayın", "echo '@daily root freebsd-update cron' >> /etc/crontab"))
	}
	return nil // on Windows the update check covers it
}

func linuxAuto(ctx context.Context, e *env) *Check {
	switch packageManager(e) {
	case "apt":
		enabled := ""
		// Later files override earlier ones, as apt reads them.
		for _, f := range e.glob("/etc/apt/apt.conf.d/*") {
			text, err := e.read(f)
			if err != nil {
				continue
			}
			for line := range strings.Lines(text) {
				l := strings.TrimSpace(line)
				if v, ok := strings.CutPrefix(l, "APT::Periodic::Unattended-Upgrade "); ok {
					enabled = strings.Trim(v, ` ";`)
				}
			}
		}
		_, err := e.stat(path.Join("/usr/bin", "unattended-upgrade"))
		if err == nil && enabled != "" && enabled != "0" {
			return okay(autoOn, autoOnWhy)
		}
		return warn(autoOff, autoWhy, autoFix,
			rootCmd(e, "Install the updater", "Güncelleyiciyi kurun", "apt install unattended-upgrades"),
			rootCmd(e, "Turn it on", "Açın", "dpkg-reconfigure -plow unattended-upgrades"))
	case "dnf":
		on := func(unit string) bool {
			out, _, err := e.run(ctx, "systemctl", "is-enabled", unit)
			return err == nil && strings.TrimSpace(out) == "enabled"
		}
		conf, _ := e.read("/etc/dnf/automatic.conf")
		applies := countLines(conf, func(l string) bool { return strings.ReplaceAll(l, " ", "") == "apply_updates=yes" }) > 0
		if on("dnf-automatic-install.timer") || applies && (on("dnf-automatic.timer") || on("dnf5-automatic.timer")) {
			return okay(autoOn, autoOnWhy)
		}
		return warn(autoOff, autoWhy, core.T("Install dnf-automatic and turn on its install timer. On newer Fedora, set apply_updates = yes in /etc/dnf/automatic.conf and enable dnf5-automatic.timer instead.", "dnf-automatic paketini kurup kurulum zamanlayıcısını açın. Yeni Fedora sürümlerinde bunun yerine /etc/dnf/automatic.conf dosyasında apply_updates = yes yapıp dnf5-automatic.timer zamanlayıcısını açın."),
			rootCmd(e, "Install the updater", "Güncelleyiciyi kurun", "dnf install dnf-automatic"),
			rootCmd(e, "Turn it on", "Açın", "systemctl enable --now dnf-automatic-install.timer"))
	}
	return nil // the other distributions have no standard way
}

var encryptionTitle = core.T("Disk encryption", "Disk şifreleme")

func encryption(ctx context.Context, e *env) *Check {
	why := core.T("Without it, whoever takes the disk can read everything on it. On a rented server this matters less than on a computer that can be stolen.", "Şifreleme olmadan diski alan kişi her şeyi okuyabilir. Kiralık bir sunucuda bu, çalınabilecek bir bilgisayardakinden daha az önemlidir.")
	on := okay(core.T("The disk is encrypted", "Disk şifreli"), core.T("The data cannot be read if the disk is taken.", "Disk alınsa bile veriler okunamaz."))
	dunno := func(cmds ...Command) *Check {
		return unknown(encryptionTitle, core.T("We could not find out whether the disk is encrypted.", "Diskin şifreli olup olmadığını öğrenemedik."),
			core.T("Check it with the tools of your system or ask your server provider.", "Sisteminizin araçlarıyla kontrol edin ya da sunucu sağlayıcınıza sorun."), cmds...)
	}
	switch e.goos {
	case "darwin":
		out, _, err := e.run(ctx, "fdesetup", "status")
		switch {
		case err == nil && strings.Contains(out, "FileVault is On"):
			return on
		case err == nil && strings.Contains(out, "FileVault is Off"):
			return warn(core.T("FileVault is off", "FileVault kapalı"), why,
				core.T("Turn FileVault on and keep the recovery key somewhere safe: without it and your password the data is lost. After each restart the Mac then waits until somebody types the password, and until then your apps are offline. Do not turn this on for a Mac you cannot reach in person, unless it is an Apple silicon Mac with macOS 26 or later and Remote Login is on.",
					"FileVault'u açın ve kurtarma anahtarını güvenli bir yerde saklayın: o ve şifreniz olmazsa veriler kaybolur. Bundan sonra Mac her yeniden başlatmada biri şifreyi yazana kadar bekler ve o zamana kadar uygulamalarınız çevrimdışı kalır. Yanına gidemeyeceğiniz bir Mac'te bunu açmayın; tek istisna, macOS 26 veya sonrasını kullanan ve Uzaktan Giriş'i açık olan Apple silicon Mac'lerdir."),
				cmd("Turn on FileVault", "FileVault'u açın", "sudo fdesetup enable"))
		}
		return dunno(cmd("Show the FileVault state", "FileVault durumunu gösterin", "fdesetup status"))
	case "windows":
		out, ok := powershell(ctx, e, "(New-Object -ComObject Shell.Application).NameSpace($env:SystemDrive).Self.ExtendedProperty('System.Volume.BitLockerProtection')")
		switch {
		case ok && (out == "1" || out == "3"):
			return on
		case ok && (out == "2" || out == "5"):
			return warn(core.T("BitLocker is off or paused", "BitLocker kapalı veya duraklatılmış"), why,
				core.T("Turn BitLocker on and keep the recovery key somewhere safe.", "BitLocker'ı açın ve kurtarma anahtarını güvenli bir yerde saklayın."),
				cmd("Open BitLocker settings (PowerShell)", "BitLocker ayarlarını açın (PowerShell)", "control /name Microsoft.BitLockerDriveEncryption"))
		}
		return dunno(cmd("Show the BitLocker state (as administrator)", "BitLocker durumunu gösterin (yönetici olarak)", "manage-bde -status"))
	case "freebsd":
		if out, code, err := e.run(ctx, "geli", "status", "-s"); err == nil && code == 0 && strings.Contains(out, "ACTIVE") {
			return okay(core.T("Encrypted disks are in use", "Şifreli diskler kullanılıyor"), core.T("At least one disk is protected by GELI.", "En az bir disk GELI ile korunuyor."))
		}
		return dunno(cmd("List encrypted disks", "Şifreli diskleri listeleyin", "geli status"))
	case "linux":
		out, code, err := e.run(ctx, "lsblk", "-J", "-o", "TYPE,MOUNTPOINT")
		if err == nil && code == 0 {
			var tree struct{ Blockdevices []blockDevice }
			if json.Unmarshal([]byte(out), &tree) == nil {
				if found, crypt := rootDevice(tree.Blockdevices, false); found && crypt {
					return on
				} else if found {
					return warn(core.T("The system disk is not encrypted", "Sistem diski şifreli değil"), why,
						core.T("Encryption (LUKS) is chosen when the system is installed. If that does not matter for this server, ignore this item.", "Şifreleme (LUKS) sistem kurulurken seçilir. Bu sunucu için önemli değilse bu maddeyi yok sayın."))
				}
			}
		}
		return dunno(cmd("Show the disks", "Diskleri gösterin", "lsblk -f"))
	}
	return dunno()
}

type blockDevice struct {
	Type       string        `json:"type"`
	Mountpoint string        `json:"mountpoint"`
	Children   []blockDevice `json:"children"`
}

// rootDevice finds what holds "/" and whether an encrypted layer lies on the way to it.
func rootDevice(list []blockDevice, under bool) (found, crypt bool) {
	for _, d := range list {
		c := under || d.Type == "crypt"
		if d.Mountpoint == "/" {
			return true, c
		}
		if found, crypt = rootDevice(d.Children, c); found {
			return found, crypt
		}
	}
	return false, false
}

func freeDisk(ctx context.Context, e *env, dir string) *Check {
	free, total, err := e.diskSpace(ctx, dir)
	if err != nil || total == 0 {
		return unknown(core.T("Free disk space", "Boş disk alanı"), core.T("We could not measure the disk.", "Diski ölçemedik."),
			core.T("Look at the disk use on the Resources page.", "Kaynaklar sayfasından disk kullanımına bakın.")).at("/monitoring")
	}
	pct := int(float64(free) / float64(total) * 100)
	why := core.T("A full disk stops apps, databases and deployments.", "Dolu bir disk uygulamaları, veritabanlarını ve yayınlamaları durdurur.")
	fix := core.T("Delete apps, data or backups you no longer need, or get a bigger disk.", "Artık gerekmeyen uygulamaları, verileri veya yedekleri silin ya da daha büyük bir disk alın.")
	switch {
	case pct < 5:
		return bad(core.Tf("Only %d%% of the disk is free", "Diskin yalnızca %%%d kadarı boş", pct), why, fix).at("/monitoring")
	case pct < 15:
		return warn(core.Tf("Only %d%% of the disk is free", "Diskin yalnızca %%%d kadarı boş", pct), why, fix).at("/monitoring")
	}
	return okay(core.Tf("%d%% of the disk is free", "Diskin %%%d kadarı boş", pct), core.T("There is enough room for now.", "Şimdilik yeterince yer var."))
}

var clockTitle = core.T("Clock synchronisation", "Saat eşitleme")

func clockSync(ctx context.Context, e *env) *Check {
	why := core.T("A wrong clock breaks sign-in codes and certificates.", "Yanlış saat, giriş kodlarını ve sertifikaları bozar.")
	good := okay(core.T("The clock is kept correct", "Saat doğru tutuluyor"), why)
	off := func(cmds ...Command) *Check {
		return warn(core.T("The clock is not synchronised", "Saat eşitlenmiyor"), why, core.T("Turn on automatic time.", "Otomatik saati açın."), cmds...)
	}
	dunno := func(cmds ...Command) *Check {
		return unknown(clockTitle, core.T("We could not find out whether the clock is synchronised.", "Saatin eşitlenip eşitlenmediğini öğrenemedik."),
			core.T("Make sure automatic time is turned on.", "Otomatik saatin açık olduğundan emin olun."), cmds...)
	}
	ask := func(name string, args ...string) (string, bool) {
		out, code, err := e.run(ctx, name, args...)
		return strings.TrimSpace(out), err == nil && code == 0
	}
	switch e.goos {
	case "linux":
		enable := rootCmd(e, "Turn on time synchronisation", "Saat eşitlemeyi açın", "timedatectl set-ntp true")
		switch out, ok := ask("timedatectl", "show", "-p", "NTPSynchronized", "--value"); {
		case ok && out == "yes":
			return good
		case ok && out == "no":
			return off(enable)
		}
		return dunno()
	case "darwin":
		check := cmd("Show the setting", "Ayarı gösterin", "sudo systemsetup -getusingnetworktime")
		switch out, _ := ask("systemsetup", "-getusingnetworktime"); {
		case strings.HasSuffix(out, ": On"):
			return good
		case strings.HasSuffix(out, ": Off"):
			return off(cmd("Turn on automatic time", "Otomatik saati açın", "sudo systemsetup -setusingnetworktime on"))
		}
		return dunno(check)
	case "freebsd":
		if out, ok := ask("ntpq", "-pn"); ok && countLines(out, func(l string) bool { return strings.HasPrefix(l, "*") }) > 0 {
			return good
		}
		return dunno(rootCmd(e, "Turn on the time service", "Saat hizmetini açın", "sysrc ntpd_enable=YES && service ntpd start"))
	case "windows":
		switch out, ok := powershell(ctx, e, `(Get-ItemProperty 'HKLM:\SYSTEM\CurrentControlSet\Services\W32Time\Parameters').Type`); {
		case ok && strings.EqualFold(out, "NoSync"):
			return off(cmd("Use internet time (PowerShell as administrator)", "İnternet saatini kullanın (yönetici PowerShell)", "w32tm /config /syncfromflags:manual /manualpeerlist:time.windows.com /update"))
		case ok && out != "":
			return good
		}
		return dunno()
	}
	return dunno()
}
