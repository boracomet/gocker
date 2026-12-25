package notify

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"strings"
	"time"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/mail"
)

// offered are the events a channel can subscribe to. Account changes are missing on purpose:
// they concern one person and only ever go to that person's mail.
var offered = []struct {
	ID   string    `json:"id"`
	Name core.Text `json:"name"`
}{
	{core.EventDeployLive, core.T("A new version went live", "Yeni sürüm yayına girdi")},
	{core.EventDeployFailed, core.T("Publishing a new version failed", "Yeni sürüm yayınlanamadı")},
	{core.EventDeployWaiting, core.T("A new version waits for an approval", "Yeni bir sürüm onay bekliyor")},
	{core.EventNewerImage, core.T("A newer image is there for an app", "Bir uygulama için daha yeni bir imaj var")},
	{core.EventAppCrashed, core.T("An app stopped unexpectedly", "Bir uygulama beklenmedik şekilde durdu")},
	{core.EventAlertFiring, core.T("A warning started", "Bir uyarı başladı")},
	{core.EventAlertResolved, core.T("A warning ended", "Bir uyarı sona erdi")},
	{core.EventSignIn, core.T("Sign-in from a new device or address", "Yeni bir cihazdan ya da adresten giriş")},
	{core.EventSiteDown, core.T("A checked site cannot be reached, or the Cloudflare tunnel is down", "Kontrol edilen bir site açılmıyor ya da Cloudflare tüneli kapalı")},
	{core.EventSiteUp, core.T("A checked site or the Cloudflare tunnel works again", "Kontrol edilen bir site ya da Cloudflare tüneli yeniden çalışıyor")},
	{core.EventTaskFailed, core.T("A scheduled task failed, or logs cannot be sent", "Zamanlanmış bir görev başarısız oldu ya da günlükler gönderilemiyor")},
	{core.EventServerDown, core.T("A server cannot be reached", "Bir sunucuya ulaşılamıyor")},
	{core.EventServerUp, core.T("A server can be reached again", "Bir sunucu yeniden erişilebilir")},
	{core.EventServerOrder, core.T("A server opened at a company is ready or needs your help", "Bir şirkette açılan sunucu hazır ya da yardımınızı bekliyor")},
	{core.EventUpdate, core.T("A new version of Gocker is out or was installed", "Gocker'ın yeni bir sürümü çıktı ya da kuruldu")},
	{core.EventBackupFailed, core.T("A backup failed", "Bir yedekleme başarısız oldu")},
	{core.EventCertificate, core.T("A certificate could not be renewed or ends soon", "Bir sertifika yenilenemedi ya da süresi yakında doluyor")},
	{core.EventAttack, core.T("An app may be under attack, or the firewall does not work", "Bir uygulama saldırı altında olabilir ya da güvenlik duvarı çalışmıyor")},
	{core.EventScanFound, core.T("A serious problem was found in an app's code", "Bir uygulamanın kodunda ciddi bir sorun bulundu")},
}

func isOffered(id string) bool {
	for _, e := range offered {
		if e.ID == id {
			return true
		}
	}
	return false
}

// namesApps reports whether messages about this kind of event contain names of apps.
func namesApps(kind string) bool { return kind != core.EventSignIn && kind != core.EventUpdate }

// mailPerson hands the mail to the outbox and reports whether nothing went wrong.
func (s *Service) mailPerson(ctx context.Context, e core.Event) bool {
	if s.mail == nil || !s.mail.Configured() {
		return true
	}
	// The request that changed the account may be over already.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	var email, locale string
	var disabled bool
	err := s.store.DB.QueryRowContext(ctx, `SELECT email, locale, disabled FROM users WHERE id=?`, e.UserID).Scan(&email, &locale, &disabled)
	if errors.Is(err, sql.ErrNoRows) || err == nil && disabled {
		return true
	}
	if err == nil {
		err = s.mail.Send(ctx, s.asMail(e, email, locale))
	}
	if err != nil {
		slog.Warn("account mail not queued", "kind", e.Kind, "err", err)
	}
	return err == nil
}

func (s *Service) ownerLocale(ctx context.Context) string {
	locale := "en"
	err := s.store.DB.QueryRowContext(ctx, `SELECT locale FROM users WHERE role_id=? AND disabled=0 ORDER BY created_at LIMIT 1`, core.RoleOwner).Scan(&locale)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		slog.Warn("owner's language unknown", "err", err)
	}
	return locale
}

// link is the full address of a panel page, or "" when there is none that works on the reader's device.
func (s *Service) link(path string) string {
	if s.panelURL == nil || !strings.HasPrefix(path, "/") {
		return ""
	}
	base := strings.TrimRight(s.panelURL(), "/")
	if base == "" || mail.OnlyHere(base) {
		return ""
	}
	return base + "/#" + path
}

var openPanel = core.T("Open Gocker", "Gocker'ı aç")

func (s *Service) asMail(e core.Event, to, locale string) core.Mail {
	return core.Mail{To: to, Locale: locale, Subject: e.Title, Heading: e.Title, Body: e.Body,
		Button: openPanel, Link: s.link(e.Link)}
}
