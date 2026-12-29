package mail

import (
	"context"
	"net/netip"
	"strings"

	"github.com/boracomet/gocker/internal/core"
)

const (
	settingsKey   = "mail.settings"
	usernameScope = "settings:mail.settings:usernameEnc"
	passwordScope = "settings:mail.settings:passwordEnc"

	securityStartTLS = "starttls"
	securityTLS      = "tls"
	securityNone     = "none"
)

// config is the stored form of the settings.
type config struct {
	Host        string `json:"host"`
	Port        int    `json:"port"`
	Security    string `json:"security"`
	Username    string `json:"-"` // opened for SMTP only
	UsernameEnc string `json:"usernameEnc,omitempty"`
	PasswordEnc string `json:"passwordEnc"`
	FromName    string `json:"fromName"`
	FromAddress string `json:"fromAddress"`
}

func (c *config) ready() bool { return c.Host != "" && c.FromAddress != "" }

// view reports whether credentials are set without revealing either one.
type view struct {
	Host        string `json:"host"`
	Port        int    `json:"port"`
	Security    string `json:"security"`
	HasUsername bool   `json:"hasUsername"`
	HasPassword bool   `json:"hasPassword"`
	FromName    string `json:"fromName"`
	FromAddress string `json:"fromAddress"`
}

func (c *config) view() view {
	return view{c.Host, c.Port, c.Security, c.UsernameEnc != "", c.PasswordEnc != "", c.FromName, c.FromAddress}
}

type settingsInput struct {
	Host        string  `json:"host"`
	Port        int     `json:"port"`
	Security    string  `json:"security"`
	Username    *string `json:"username"` // nil keeps the saved one
	Password    *string `json:"password"` // nil keeps the saved one
	FromName    string  `json:"fromName"`
	FromAddress string  `json:"fromAddress"`
}

// save checks and stores new settings. An empty server name turns mail off.
func (s *Service) save(ctx context.Context, in settingsInput) (config, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	old := s.cfg.Load()
	c := config{
		Host: strings.ToLower(strings.TrimSpace(in.Host)), Port: in.Port, Security: in.Security,
		Username: old.Username, UsernameEnc: old.UsernameEnc, PasswordEnc: old.PasswordEnc,
		FromName: strings.TrimSpace(in.FromName), FromAddress: strings.TrimSpace(in.FromAddress),
	}
	if in.Username != nil {
		c.Username = strings.TrimSpace(*in.Username)
	}
	if c.Host == "" {
		c = config{}
	} else if err := c.check(in, old); err != nil {
		return c, err
	}
	if c.Host != "" && in.Username != nil {
		c.UsernameEnc = ""
		if c.Username != "" {
			c.UsernameEnc = s.store.Box.Seal(usernameScope, c.Username)
		}
	}
	if c.Host != "" && in.Password != nil {
		c.PasswordEnc = ""
		if *in.Password != "" {
			c.PasswordEnc = s.store.Box.Seal(passwordScope, *in.Password)
		}
	}
	if c.Security == securityNone && c.PasswordEnc != "" {
		return c, core.Bad("security", "password_needs_encryption", core.T(
			"Gocker never sends a password without encryption. Choose STARTTLS or TLS, or clear the password.",
			"Gocker parolayı hiçbir zaman şifresiz göndermez. STARTTLS ya da TLS seçin veya parolayı silin."))
	}
	if err := s.store.SetSetting(ctx, settingsKey, c); err != nil {
		return c, err
	}
	s.cfg.Store(&c)
	s.hold.release()
	// Waiting mails may go through now: try them at once.
	if _, err := s.store.DB.ExecContext(context.WithoutCancel(ctx), `UPDATE outbox SET next_at=? WHERE status IN (?,?)`,
		s.now().UnixMilli(), statusQueued, statusRecovered); err != nil {
		return c, err
	}
	s.wakeUp()
	return c, nil
}

func (c *config) check(in settingsInput, old *config) error {
	if !validHost(c.Host) {
		return core.Bad("host", "bad_host", core.T("Write the server name only, for example smtp.example.com.", "Yalnızca sunucu adını yazın, örneğin smtp.example.com."))
	}
	if c.Port < 1 || c.Port > 65535 {
		return core.Bad("port", "bad_port", core.T("The port is a number between 1 and 65535. Most providers use 587.", "Port 1 ile 65535 arasında bir sayıdır. Çoğu sağlayıcı 587 kullanır."))
	}
	if c.Security != securityStartTLS && c.Security != securityTLS && c.Security != securityNone {
		return core.Bad("security", "bad_security", core.T("Choose the kind of encryption.", "Şifreleme türünü seçin."))
	}
	if ip, err := netip.ParseAddr(c.Host); c.Security == securityNone && err == nil && !privateAddr(ip) {
		return core.Bad("security", "encryption_required", core.T("Sending without encryption is only allowed to a server on this machine or your private network.", "Şifresiz gönderime yalnızca bu makinedeki ya da özel ağınızdaki bir sunucu için izin verilir."))
	}
	if in.Username != nil && (len(c.Username) > 256 || hasControl(c.Username)) {
		return core.Bad("username", "bad_username", core.T("The user name has characters we cannot use.", "Kullanıcı adında kullanamadığımız karakterler var."))
	}
	if p := in.Password; p != nil && (len(*p) > 512 || strings.ContainsAny(*p, "\r\n\x00")) {
		return core.Bad("password", "bad_password", core.T("The password is too long or has a line break in it. Copy it again.", "Parola çok uzun ya da içinde satır sonu var. Yeniden kopyalayın."))
	}
	// Saved credentials must never be forwarded to a different SMTP host.
	if in.Password == nil && old.PasswordEnc != "" && c.Host != old.Host {
		return core.Bad("password", "password_again", core.T("You changed the server. Please type the password again.", "Sunucuyu değiştirdiniz. Lütfen parolayı yeniden yazın."))
	}
	if in.Username == nil && old.UsernameEnc != "" && c.Host != old.Host {
		return core.Bad("username", "username_again", core.T("You changed the server. Please type the user name again.", "Sunucuyu değiştirdiniz. Lütfen kullanıcı adını yeniden yazın."))
	}
	if len(c.FromName) > 100 || hasControl(c.FromName) {
		return core.Bad("fromName", "bad_from_name", core.T("Choose a shorter sender name without special line breaks.", "Satır sonu içermeyen, daha kısa bir gönderen adı seçin."))
	}
	if !ValidAddress(c.FromAddress) {
		return core.Bad("fromAddress", "bad_address", core.T("Write the sender address like name@example.com.", "Gönderen adresini ad@example.com biçiminde yazın."))
	}
	return nil
}
