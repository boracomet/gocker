package security

import (
	"context"
	"net"
	"net/netip"
	"slices"
	"strings"
	"time"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/store"
)

const (
	backupFresh = 7 * 24 * time.Hour
	backupNew   = 48 * time.Hour // so long an app may wait for its first one
)

func (s *Service) panelChecks() []check {
	return []check{
		{"panel.2fa", groupPanel, 8, core.T("Two-step sign-in", "İki adımlı giriş"), s.twoFactor},
		{"panel.https", groupPanel, 8, core.T("Encrypted connection to the panel", "Panele şifreli bağlantı"), s.https},
		{"panel.backup", groupPanel, 4, core.T("Panel backup", "Panel yedeği"), s.backup},
		{"panel.appbackup", groupPanel, 4, core.T("Backups of the apps", "Uygulamaların yedekleri"), s.appBackups},
		{"panel.root", groupPanel, 1, core.T("Account Gocker runs as", "Gocker'ın çalıştığı hesap"), s.root},
		{"panel.datadir", groupPanel, 6, core.T("Who can read Gocker's data", "Gocker'ın verilerini kim okuyabiliyor"), s.dataDir},
		{"panel.tokens", groupPanel, 2, core.T("API tokens", "API anahtarları"), s.tokens},
		{"panel.mail", groupPanel, 1, core.T("E-mail", "E-posta"), s.mail},
		{"panel.told", groupPanel, 2, core.T("Who hears of problems", "Sorunlardan kimin haberi oluyor"), s.told},
	}
}

// count runs a query that returns one number; ok is false when the database cannot answer.
func (s *Service) count(ctx context.Context, query string, args ...any) (int64, bool) {
	var n int64
	err := s.o.Store.DB.QueryRowContext(ctx, query, args...).Scan(&n)
	return n, err == nil
}

func unreadableDB(title core.Text) *Check {
	return unknown(title, core.T("Gocker could not read its own database just now.", "Gocker şu anda kendi veritabanını okuyamadı."),
		core.T("Run the check again. If it keeps happening, look at Gocker's log.", "Kontrolü yeniden çalıştırın. Sorun sürerse Gocker günlüğüne bakın."))
}

func (s *Service) twoFactor(ctx context.Context, _ *env) *Check {
	n, ok := s.count(ctx, `SELECT COUNT(*) FROM users u WHERE u.role_id IN ('owner','admin') AND u.disabled = 0 AND NOT `+store.TwoFactorOn)
	switch {
	case !ok:
		return unreadableDB(core.T("Two-step sign-in", "İki adımlı giriş"))
	case n == 0:
		return okay(core.T("Administrators use two-step sign-in", "Yöneticiler iki adımlı giriş kullanıyor"),
			core.T("A stolen password alone is not enough to get in.", "Çalınan bir şifre tek başına içeri girmeye yetmez."))
	}
	return bad(core.Tf("Administrators without two-step sign-in: %d", "İki adımlı girişi olmayan yönetici hesabı: %d", n),
		core.T("Whoever learns one of these passwords controls the whole server.", "Bu şifrelerden birini öğrenen kişi tüm sunucuyu yönetebilir."),
		core.T("Each administrator turns it on in their own profile. You can require it for everyone in the security settings.", "Her yönetici bunu kendi profilinden açar. Güvenlik ayarlarından herkes için zorunlu da yapabilirsiniz.")).at("/settings/profile")
}

func (s *Service) https(ctx context.Context, _ *env) *Check {
	title := core.T("Encrypted connection to the panel", "Panele şifreli bağlantı")
	if s.o.Access == nil {
		return unreadableDB(title)
	}
	if s.o.Access() != "public" {
		if s.o.Access() == "tunnel" && s.plainNetworks(ctx) {
			return warn(core.T("The panel is open to networks without encryption", "Panel bazı ağlara şifresiz açık"),
				core.T("Networks from the list reach the panel over plain http. Somebody in the same network could read a password on its way.", "Listedeki ağlar panele düz http ile ulaşıyor. Aynı ağdaki biri, şifreyi yolda okuyabilir."),
				core.T("Use the WireGuard tunnel, Tailscale or SSH instead and take these networks off the list.", "Bunun yerine WireGuard tünelini, Tailscale'i ya da SSH'yi kullanın ve bu ağları listeden çıkarın.")).at("/access")
		}
		return okay(core.T("The panel is not open to the internet", "Panel internete açık değil"),
			core.T("Only this machine or your private network can reach it.", "Panele yalnızca bu makineden veya özel ağınızdan ulaşılabilir."))
	}
	addr, https, err := s.listen()
	switch {
	case err != nil:
		return unknown(title, core.T("We could not read how the panel is started.", "Panelin nasıl başlatıldığını okuyamadık."),
			core.T("Make sure you open the panel with an address that starts with https://.", "Paneli https:// ile başlayan bir adresten açtığınızdan emin olun."))
	case !https:
		return bad(core.T("The panel is public without encryption", "Panel şifreleme olmadan herkese açık"),
			core.T("Passwords and sessions can be read on the way, because HTTPS is turned off.", "HTTPS kapalı olduğu için şifreler ve oturumlar yolda okunabilir."),
			core.T("Switch access back to private, or turn HTTPS on. Run this on the machine: sudo GOCKER_HTTPS=:443 gocker service install", "Erişimi yeniden özel yapın ya da HTTPS'i açın. Makinede bunu çalıştırın: sudo GOCKER_HTTPS=:443 gocker service install")).at("/access")
	}
	if host, _, err := net.SplitHostPort(addr); err == nil && !loopback(host) {
		return warn(core.T("The panel also answers without encryption", "Panel şifresiz bağlantıya da yanıt veriyor"),
			core.T("Besides HTTPS, the panel listens on a network address over plain HTTP.", "Panel HTTPS'in yanında bir ağ adresinde düz HTTP ile de dinliyor."),
			core.T("Block that port in the firewall, or run this on the machine: sudo GOCKER_ADDR=127.0.0.1:7878 gocker service install", "O portu güvenlik duvarında kapatın ya da makinede bunu çalıştırın: sudo GOCKER_ADDR=127.0.0.1:7878 gocker service install")).at("/access")
	}
	return okay(core.T("The public panel is offered over HTTPS", "Herkese açık panel HTTPS ile sunuluyor"),
		core.T("HTTPS is turned on. Always open the panel with https://.", "HTTPS açık. Paneli her zaman https:// ile açın."))
}

// private reads how the tunnel module lets people reach the panel, for the firewall commands.
func (s *Service) private(ctx context.Context) (p private, ok bool) {
	var tunnel struct {
		Port    int    `json:"port"`
		Network string `json:"network"`
	}
	var access struct {
		Allow []string `json:"allow"`
	}
	_, err := s.o.Store.Setting(ctx, "tunnel", &tunnel)
	if err != nil {
		return p, false
	}
	p.tunnel = tunnel.Port
	if s.o.Doors != nil && s.o.Doors() != "" {
		block, err := netip.ParsePrefix(s.o.Doors())
		network, bad := netip.ParsePrefix(tunnel.Network)
		if err != nil || bad != nil {
			return p, false
		}
		p.doors, p.devices = block.String(), network.Masked().String()
	}
	if s.o.Access == nil || s.o.Access() != "tunnel" {
		return p, s.o.Access != nil
	}
	if _, err = s.o.Store.Setting(ctx, "access", &access); err != nil {
		return p, false
	}
	addr, _, err := s.listen()
	if err != nil {
		return p, false
	}
	if _, p.panel, err = net.SplitHostPort(addr); err != nil {
		return p, false
	}
	for _, v := range append([]string{tunnel.Network}, access.Allow...) {
		// Read and written again, because it becomes part of a command.
		if n, err := netip.ParsePrefix(v); err == nil {
			p.networks = append(p.networks, n.Masked().String())
		}
	}
	return p, true
}

func loopback(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func (s *Service) backup(ctx context.Context, e *env) *Check {
	last, ok := s.count(ctx, `SELECT COALESCE(MAX(created_at),0) FROM backups WHERE kind = 'panel' AND status = 'done'`)
	if !ok {
		return unreadableDB(core.T("Panel backup", "Panel yedeği"))
	}
	if last > 0 && e.now().Sub(time.UnixMilli(last)) <= backupFresh {
		return okay(core.T("The panel was backed up recently", "Panel yakın zamanda yedeklendi"),
			core.T("You can get your settings and apps list back if something breaks.", "Bir şey bozulursa ayarlarınızı ve uygulama listenizi geri alabilirsiniz."))
	}
	return warn(core.T("No recent backup of the panel", "Panelin güncel bir yedeği yok"),
		core.T("Without one, a broken disk loses all your settings, people and app configuration.", "Yedek olmazsa bozulan bir disk tüm ayarlarınızı, kişileri ve uygulama yapılandırmalarını yok eder."),
		core.T("Make a panel backup, turn on the daily schedule and keep a copy somewhere else.", "Bir panel yedeği alın, günlük zamanlamayı açın ve bir kopyasını başka bir yerde saklayın.")).at("/backups")
}

func (s *Service) appBackups(ctx context.Context, e *env) *Check {
	const keeps = `SELECT COUNT(*) FROM apps a WHERE a.current_id <> '' AND a.preview = '' AND a.created_at < ?
		AND (a.driver = 'compose' OR EXISTS (SELECT 1 FROM app_volumes v WHERE v.app_id = a.id))
		AND NOT EXISTS (SELECT 1 FROM settings s WHERE s.key = 'backup.nothing.' || a.id)`
	since := e.now().Add(-backupNew).UnixMilli()
	all, ok := s.count(ctx, keeps, since)
	left, ok2 := s.count(ctx, keeps+` AND NOT EXISTS (SELECT 1 FROM backups b WHERE b.kind = 'app' AND b.app_id = a.id AND b.status = 'done' AND b.created_at >= ?)`,
		since, e.now().Add(-backupFresh).UnixMilli())
	switch {
	case !ok || !ok2:
		return unreadableDB(core.T("Backups of the apps", "Uygulamaların yedekleri"))
	case all == 0:
		return nil
	case left == 0:
		return okay(core.T("Every app that keeps data was backed up recently", "Veri saklayan her uygulama yakın zamanda yedeklendi"),
			core.T("You can get its data back if something breaks.", "Bir şey bozulursa verilerini geri alabilirsiniz."))
	}
	return warn(core.Tf("Apps that keep data without a recent backup: %d", "Veri saklayıp güncel yedeği olmayan uygulama: %d", left),
		core.T("Their data would be lost with a broken disk or a wrong command. A compose project counts until a daily backup has looked and found nothing stored.", "Bozulan bir disk ya da yanlış bir komutla verileri kaybolur. Bir compose projesi, günlük yedek bakıp saklanan veri bulamayana kadar sayılır."),
		core.T("Open the backups. They name the apps, and one switch takes in every new app as well.", "Yedekleri açın. Uygulamaların adı orada yazar ve tek bir anahtar her yeni uygulamayı da ekler.")).at("/backups")
}

func (s *Service) root(_ context.Context, e *env) *Check {
	if !e.admin {
		return okay(core.T("Gocker runs without administrator rights", "Gocker yönetici yetkisi olmadan çalışıyor"),
			core.T("A mistake in Gocker or an app can do less damage this way.", "Böylece Gocker'daki veya bir uygulamadaki hata daha az zarar verebilir."))
	}
	return warn(core.T("Gocker runs as administrator", "Gocker yönetici olarak çalışıyor"),
		core.T("This is needed for the usual web ports 80 and 443, but it means Gocker may change anything on the machine.", "Alışılmış 80 ve 443 web portları için gereklidir, ancak Gocker makinede her şeyi değiştirebilir demektir."),
		core.T("This is normal for a server. Keep Gocker up to date and protect the administrator accounts; you can ignore this item.", "Bir sunucu için bu normaldir. Gocker'ı güncel tutun ve yönetici hesaplarını koruyun; bu maddeyi yok sayabilirsiniz."))
}

// shellQuote makes a path safe to paste into a shell.
func shellQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

func (s *Service) dataDir(_ context.Context, e *env) *Check {
	title := core.T("Who can read Gocker's data", "Gocker'ın verilerini kim okuyabiliyor")
	if e.goos == "windows" || s.o.DataDir == "" {
		return unknown(title, core.T("We cannot read folder permissions on this system.", "Bu sistemde klasör izinlerini okuyamıyoruz."),
			core.T("Make sure only administrators and the account that runs Gocker can open its data folder.", "Gocker'ın veri klasörünü yalnızca yöneticilerin ve Gocker'ı çalıştıran hesabın açabildiğinden emin olun."))
	}
	i, err := e.stat(s.o.DataDir)
	if err != nil {
		return unknown(title, core.T("We could not look at the data folder.", "Veri klasörüne bakamadık."),
			core.T("Check that the folder exists and belongs to the account that runs Gocker.", "Klasörün var olduğunu ve Gocker'ı çalıştıran hesaba ait olduğunu kontrol edin."))
	}
	if i.Mode().Perm()&0o077 == 0 {
		return okay(core.T("Only Gocker's account can read its data", "Verileri yalnızca Gocker'ın hesabı okuyabiliyor"),
			core.T("Other accounts on the machine cannot open the database or keys.", "Makinedeki diğer hesaplar veritabanını ve anahtarları açamaz."))
	}
	return bad(core.T("Other accounts can read Gocker's data", "Diğer hesaplar Gocker'ın verilerini okuyabiliyor"),
		core.T("The folder holds the database and the key that protects your secrets.", "Bu klasörde veritabanı ve gizli bilgilerinizi koruyan anahtar bulunur."),
		core.T("Close the folder to everybody but its owner.", "Klasörü sahibi dışındaki herkese kapatın."),
		cmd("Close the folder (use sudo if it says permission denied)", "Klasörü kapatın (izin hatası alırsanız başına sudo ekleyin)", "chmod 700 "+shellQuote(s.o.DataDir)))
}

func (s *Service) tokens(ctx context.Context, _ *env) *Check {
	n, ok := s.count(ctx, `SELECT COUNT(*) FROM api_tokens WHERE expires_at = 0`)
	switch {
	case !ok:
		return unreadableDB(core.T("API tokens", "API anahtarları"))
	case n == 0:
		return okay(core.T("No API token lives forever", "Süresiz API anahtarı yok"),
			core.T("A leaked token stops working by itself.", "Sızan bir anahtar kendiliğinden geçersiz olur."))
	}
	return warn(core.Tf("API keys that never expire: %d", "Süresi hiç dolmayan API anahtarı: %d", n),
		core.T("If one leaks, it works until somebody notices.", "Biri sızarsa, fark edilene kadar çalışmaya devam eder."),
		core.T("Delete the ones you no longer use and create new ones with an end date.", "Artık kullanmadıklarınızı silin ve yenilerini bitiş tarihiyle oluşturun.")).at("/settings/profile")
}

func (s *Service) mail(_ context.Context, _ *env) *Check {
	switch {
	case s.o.MailReady == nil:
		return unknown(core.T("E-mail", "E-posta"), core.T("We did not check whether e-mail is set up.", "E-postanın kurulu olup olmadığını kontrol etmedik."),
			core.T("Open the mail settings and send a test message.", "E-posta ayarlarını açıp bir deneme iletisi gönderin.")).at("/notifications")
	case s.o.MailReady():
		return okay(core.T("E-mail is set up", "E-posta kurulu"), core.T("Gocker can send warnings and password reset links.", "Gocker uyarı ve şifre sıfırlama bağlantısı gönderebilir."))
	}
	return warn(core.T("E-mail is not set up", "E-posta kurulu değil"),
		core.T("Gocker cannot warn you by mail or send a password reset link.", "Gocker size e-postayla uyarı ya da şifre sıfırlama bağlantısı gönderemez."),
		core.T("Add your mail server in the mail settings.", "E-posta ayarlarına posta sunucunuzu ekleyin.")).at("/notifications")
}

func (s *Service) told(ctx context.Context, _ *env) *Check {
	n, ok := s.count(ctx, `SELECT COUNT(*) FROM channels WHERE enabled=1 AND events != '[]'`)
	switch {
	case !ok:
		return unreadableDB(core.T("Who hears of problems", "Sorunlardan kimin haberi oluyor"))
	case n > 0:
		return okay(core.T("Somebody hears when something breaks", "Bir şey bozulduğunda birine haber veriliyor"),
			core.T("Gocker sends its messages somewhere outside the panel.", "Gocker mesajlarını panelin dışında bir yere de gönderiyor."))
	}
	return warn(core.T("Nobody hears when something breaks", "Bir şey bozulduğunda kimseye haber verilmiyor"),
		core.T("When an app stops or a backup fails, it only stands in the panel. You may find out weeks later.", "Bir uygulama durduğunda ya da yedek alınamadığında bu yalnızca panelde yazar. Haftalar sonra fark edebilirsiniz."),
		core.T("Choose under Mail and alerts where Gocker shall tell you: by mail, in a chat or on your phone.", "E-posta ve bildirimler sayfasında nereye haber verileceğini seçin: e-posta, bir sohbet ya da telefonunuz.")).at("/notifications/channels")
}

// plainNetworks reports whether the allow list holds anything but Tailscale's range, which is encrypted.
func (s *Service) plainNetworks(ctx context.Context) bool {
	var access struct {
		Allow []string `json:"allow"`
	}
	_, _ = s.o.Store.Setting(ctx, "access", &access)
	tailscale := netip.MustParsePrefix("100.64.0.0/10")
	return slices.ContainsFunc(access.Allow, func(v string) bool {
		p, err := netip.ParsePrefix(v)
		return err == nil && (p.Bits() < tailscale.Bits() || !tailscale.Contains(p.Addr()))
	})
}
