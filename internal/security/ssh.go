package security

import (
	"context"
	"errors"
	"net"
	"path"
	"slices"
	"strings"

	"github.com/boracomet/gocker/internal/core"
)

// sshd is what sshd_config says. sshd itself keeps the first value it reads.
type sshd struct {
	file     string // the main file
	global   map[string]string
	match    map[string][]string // values that apply only inside "Match" blocks
	ports    []string            // from Port
	listen   []string            // from ListenAddress with a port
	plain    bool                // there is a ListenAddress without a port
	complete bool                // false when a file could not be read: unset keys are then unknown
	dropIns  bool                // the main file includes sshd_config.d
}

func sshDir(e *env) string {
	if e.goos == "windows" {
		return strings.ReplaceAll(e.getenv("ProgramData"), `\`, "/") + "/ssh"
	}
	if e.goos == "freebsd" || e.goos == "linux" || e.goos == "darwin" {
		return "/etc/ssh"
	}
	return ""
}

// readSSHD parses the server's settings; it returns fs.ErrNotExist when there are none.
func readSSHD(e *env) (*sshd, error) {
	c := &sshd{global: map[string]string{}, match: map[string][]string{}, complete: true}
	dir := sshDir(e)
	c.file = dir + "/sshd_config"
	text, err := e.read(c.file)
	if missing(err) && e.goos == "linux" {
		c.file = "/usr/etc/ssh/sshd_config" // openSUSE keeps the file of the package here
		text, err = e.read(c.file)
	}
	if err != nil {
		return nil, err
	}
	files := 0
	c.parse(e, dir, text, false, 0, &files)
	return c, nil
}

func (c *sshd) parse(e *env, dir, text string, inMatch bool, depth int, files *int) {
	for line := range strings.Lines(text) {
		f := strings.FieldsFunc(line, func(r rune) bool { return r == ' ' || r == '\t' || r == '=' || r == '\r' || r == '\n' })
		if len(f) < 2 || strings.HasPrefix(f[0], "#") {
			continue
		}
		key, value := strings.ToLower(f[0]), strings.ToLower(strings.Trim(f[1], `"`))
		switch {
		case key == "match":
			inMatch = value != "all"
		case key == "include":
			for _, pattern := range f[1:] {
				c.include(e, dir, strings.Trim(pattern, `"`), inMatch, depth, files)
			}
		case inMatch:
			c.match[key] = append(c.match[key], value)
		case key == "port":
			if p, ok := validPort(value); ok {
				c.ports = append(c.ports, p)
			}
		case key == "listenaddress":
			if _, port, err := net.SplitHostPort(value); err != nil {
				c.plain = true
			} else if p, ok := validPort(port); ok {
				c.listen = append(c.listen, p)
			}
		case !c.complete:
			// The file we could not read may have set this first, and the first value wins.
		default:
			if key == "challengeresponseauthentication" {
				key = "kbdinteractiveauthentication"
			}
			if _, ok := c.global[key]; !ok {
				c.global[key] = value
			}
		}
	}
}

func (c *sshd) include(e *env, dir, pattern string, inMatch bool, depth int, files *int) {
	if !path.IsAbs(pattern) && !strings.Contains(pattern, ":") {
		pattern = dir + "/" + pattern
	}
	if strings.Contains(pattern, "sshd_config.d") {
		c.dropIns = true
	}
	for _, file := range e.glob(pattern) {
		if *files++; depth >= 8 || *files > 64 {
			c.complete = false
			return
		}
		text, err := e.read(file)
		if err != nil {
			c.complete = false
			continue
		}
		c.parse(e, dir, text, inMatch, depth+1, files)
	}
}

// value is the setting in force; known is false when an unread file might set it.
func (c *sshd) value(key, def string) (v string, known bool) {
	if v, ok := c.global[key]; ok {
		return v, true
	}
	return def, c.complete
}

// What the settings let people do with passwords.
const (
	pwOn      = "on"
	pwMaybe   = "maybe"   // the system asks for something, and keys are part of a custom order
	pwSome    = "some"    // only for connections a Match section names
	pwOff     = "off"     // keys only
	pwUnknown = "unknown" // a file we could not read may decide it
)

func (c *sshd) passwords(e *env) string {
	password, pam := "yes", "no"
	if e.goos == "freebsd" {
		password, pam = "no", "yes" // FreeBSD ships sshd with its own defaults
	}
	pw, pwKnown := c.value("passwordauthentication", password)
	kbd, kbdKnown := c.value("kbdinteractiveauthentication", "yes")
	pam, pamKnown := c.value("usepam", pam)
	switch {
	case !pwKnown:
		return pwUnknown
	case pw != "no":
		return pwOn
	case !kbdKnown || !pamKnown:
		return pwUnknown
	case kbd != "no" && pam == "yes":
		if c.global["authenticationmethods"] != "" {
			return pwMaybe // often a key and then a one-time code
		}
		return pwOn // the system's sign-in asks for the password instead of sshd
	case slices.Contains(c.match["passwordauthentication"], "yes"):
		return pwSome
	}
	return pwOff
}

var (
	sshPasswordTitle = core.T("SSH password sign-in", "SSH ile şifreyle giriş")
	sshRootTitle     = core.T("SSH sign-in as root", "SSH ile root girişi")
	sshWarning       = core.T("First make sure you can sign in with a key. Keep your current SSH window open and test the new settings from a second one, so you cannot lock yourself out.", "Önce anahtarla giriş yapabildiğinizden emin olun. Kendinizi dışarıda bırakmamak için mevcut SSH pencerenizi açık tutup yeni ayarı ikinci bir pencereden deneyin.")
)

func sshUnsure(title core.Text, err error) *Check {
	why := core.T("Some SSH settings files cannot be read without administrator rights, so we are not sure.", "Bazı SSH ayar dosyaları yönetici yetkisi olmadan okunamadığı için emin değiliz.")
	if errors.Is(err, errNoSettings) {
		why = core.T("Something answers on the SSH port, but we did not find its settings.", "SSH portunda yanıt veren bir şey var, ancak ayarlarını bulamadık.")
	}
	return unknown(title, why, core.T("Ask the SSH server itself which settings are in force.", "Geçerli ayarları doğrudan SSH sunucusuna sorun."),
		cmd("Show the settings in force", "Geçerli ayarları gösterin", "sudo sshd -T"))
}

// sshCommands writes one setting in a way that is right for this system.
func sshCommands(e *env, c *sshd, file string, lines ...string) []Command {
	if e.goos == "windows" {
		return []Command{
			{Label: core.Tf("Edit the settings and add: %s", "Ayarları düzenleyip şunu ekleyin: %s", strings.Join(lines, ", ")), Command: `notepad $env:ProgramData\ssh\sshd_config`},
			cmd("Restart the SSH server (PowerShell as administrator)", "SSH sunucusunu yeniden başlatın (yönetici PowerShell)", "Restart-Service sshd"),
		}
	}
	var out []Command
	if c.dropIns {
		// The first value wins, so a file that sorts first overrides the others.
		tee := asRoot(e, "tee /etc/ssh/sshd_config.d/"+file)
		out = append(out, cmd("On your own computer: copy your key to the server (replace user@server)", "Kendi bilgisayarınızda: anahtarınızı sunucuya kopyalayın (user@server yerine kendinizinkini yazın)", "ssh-copy-id user@server"))
		out = append(out, Command{Label: rootLabel(e, core.T("Write the setting", "Ayarı yazın")), Command: "printf '%s\\n' '" + strings.Join(lines, "' '") + "' | " + tee})
	} else {
		out = append(out, Command{Label: rootLabel(e, core.Tf("Edit the settings and put these at the top: %s", "Ayarları düzenleyip en üste şunları yazın: %s", strings.Join(lines, ", "))), Command: asRoot(e, "vi "+c.file)})
	}
	out = append(out, rootCmd(e, "Check the settings for mistakes", "Ayarlarda hata var mı bakın", "sshd -t"))
	switch e.goos {
	case "linux":
		if packageManager(e) == "apk" {
			out = append(out, rootCmd(e, "Apply", "Uygulayın", "rc-service sshd reload"))
		} else {
			out = append(out, Command{Label: core.T("Apply", "Uygulayın"), Command: "sudo systemctl reload ssh || sudo systemctl reload sshd"})
		}
	case "freebsd":
		out = append(out, rootCmd(e, "Apply", "Uygulayın", "service sshd reload"))
	}
	return out
}

func sshPassword(ctx context.Context, e *env) *Check {
	c, err := sshServer(ctx, e)
	if err != nil {
		return sshUnsure(sshPasswordTitle, err)
	}
	if c == nil {
		return nil
	}
	why := core.T("Attackers try passwords against SSH all day; a key cannot be guessed.", "Saldırganlar SSH'ye gün boyu şifre dener; anahtar ise tahmin edilemez.")
	cmds := sshCommands(e, c, "00-gocker-passwords.conf", "PasswordAuthentication no", "KbdInteractiveAuthentication no")
	switch c.passwords(e) {
	case pwUnknown:
		return sshUnsure(sshPasswordTitle, nil)
	case pwOn:
		return bad(core.T("SSH accepts passwords", "SSH şifreyle girişe izin veriyor"), why, sshWarning, cmds...)
	case pwSome:
		return warn(core.T("SSH accepts passwords for some connections", "SSH bazı bağlantılarda şifre kabul ediyor"), why,
			core.T("A \"Match\" section in the SSH settings turns passwords on again. Remove it if you do not need it.", "SSH ayarlarındaki bir \"Match\" bölümü şifreyi yeniden açıyor. Gerekmiyorsa kaldırın."))
	case pwMaybe:
		return warn(core.T("SSH may still ask for a password", "SSH hâlâ şifre sorabilir"), why, sshWarning, cmds...)
	}
	return okay(core.T("SSH accepts only keys", "SSH yalnızca anahtar kabul ediyor"), why)
}

func sshRoot(ctx context.Context, e *env) *Check {
	if e.goos == "windows" {
		return nil
	}
	c, err := sshServer(ctx, e)
	if err != nil {
		return sshUnsure(sshRootTitle, err)
	}
	if c == nil {
		return nil
	}
	def := "prohibit-password"
	if e.goos == "freebsd" {
		def = "no"
	}
	v, known := c.value("permitrootlogin", def)
	passwords := c.passwords(e) // where nobody signs in with a password, root does not either
	why := core.T("\"root\" may do anything and every attacker knows the name.", "\"root\" her şeyi yapabilir ve her saldırgan bu adı bilir.")
	some := core.T("root may sign in with a password on some connections", "root bazı bağlantılarda şifreyle girebiliyor")
	switch {
	case passwords == pwOff:
	case !known || v == "yes" && passwords == pwUnknown:
		return sshUnsure(sshRootTitle, nil)
	case v == "yes" && passwords == pwSome:
		return warn(some, why, core.T("A \"Match\" section in the SSH settings turns passwords on again, and root may use them. Remove it if you do not need it.", "SSH ayarlarındaki bir \"Match\" bölümü şifreyi yeniden açıyor ve root da bunu kullanabiliyor. Gerekmiyorsa kaldırın."))
	case v == "yes" && passwords == pwMaybe:
		return warn(core.T("root may be able to sign in with a password", "root şifreyle giriş yapabiliyor olabilir"), why, sshWarning,
			sshCommands(e, c, "00-gocker-root.conf", "PermitRootLogin prohibit-password")...)
	case v == "yes":
		return bad(core.T("root can sign in over SSH with a password", "root, SSH ile şifreyle giriş yapabiliyor"), why, sshWarning,
			sshCommands(e, c, "00-gocker-root.conf", "PermitRootLogin prohibit-password")...)
	case slices.Contains(c.match["permitrootlogin"], "yes"):
		return warn(some, why, core.T("A \"Match\" section in the SSH settings allows it. Remove it if you do not need it.", "SSH ayarlarındaki bir \"Match\" bölümü buna izin veriyor. Gerekmiyorsa kaldırın."))
	}
	return okay(core.T("root cannot sign in with a password", "root şifreyle giriş yapamıyor"), why)
}
