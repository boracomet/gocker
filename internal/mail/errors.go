package mail

import (
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"errors"
	"net"
	"net/textproto"
	"slices"
	"strconv"
	"strings"

	"github.com/boracomet/gocker/internal/core"
)

const maxDetail = 500

// permanent reports whether the server said that trying again will not help.
func permanent(err error) bool {
	p, ok := errors.AsType[*textproto.Error](err)
	return ok && p.Code >= 500 && p.Code < 600
}

// aboutAccount reports whether the error concerns the account or the connection and not this one mail.
func aboutAccount(err error) bool {
	if _, early := errors.AsType[accountError](err); early {
		return true
	}
	p, ok := errors.AsType[*textproto.Error](err)
	return ok && (signInCode(p.Code) || limitReached(p))
}

// refused reports whether the mail server itself said no, so that the next mail would hear the same.
func refused(err error) bool {
	_, ok := errors.AsType[*textproto.Error](err)
	return ok
}

// signInCode are the answers of RFC 4954 about signing in. Some servers send them only when the mail starts.
func signInCode(code int) bool { return code == 530 || code == 534 || code == 535 || code == 538 }

// limitReached recognises a used up sending limit. Gmail and others report it with a code that normally means
// "this mail is refused". Codes x.2.x and x.3.x are about the recipient's mailbox and the size of the mail.
func limitReached(p *textproto.Error) bool {
	msg := strings.ToLower(p.Msg)
	if len(msg) > 3 && (msg[1:4] == ".2." || msg[1:4] == ".3.") || strings.Contains(msg, "size") || strings.Contains(msg, "mailbox") {
		return false
	}
	for _, sign := range []string{"5.4.5", "sending limit", "daily limit", "rate limit", "limit exceeded"} {
		if strings.Contains(msg, sign) {
			return true
		}
	}
	return false
}

// noPasswords recognises Microsoft's answer to accounts that must not sign in with a password any more.
func noPasswords(p *textproto.Error) bool {
	return strings.Contains(p.Msg, "5.7.139") || strings.Contains(strings.ToLower(p.Msg), "basic authentication")
}

// detail is the raw answer of a mail server, a certificate check or a name server, shortened and without
// anything that could hold SMTP credentials. Every other error only says how a connection failed: that is
// already in the sentence, and the raw words would help somebody to explore an inside network.
func detail(err error, username, password string) string {
	raw := ""
	if p, ok := errors.AsType[*textproto.Error](err); ok {
		raw = strconv.Itoa(p.Code) + " " + p.Msg // as the server said it, without Go's quoting
	} else if d, ok := errors.AsType[*net.DNSError](err); ok {
		raw = d.Error()
	} else if t, ok := tlsError(err); ok {
		raw = t.Error()
	}
	if raw != "" {
		encode := func(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }
		var secrets []string
		if username != "" {
			secrets = append(secrets, username, encode(username))
		}
		if password != "" {
			secrets = append(secrets, password, encode(password), encode("\x00"+username+"\x00"+password))
		}
		// Match full credentials before any shorter ones that they contain.
		slices.SortFunc(secrets, func(a, b string) int { return len(b) - len(a) })
		var replacements []string
		for _, secret := range secrets {
			replacements = append(replacements, secret, "***")
		}
		raw = strings.NewReplacer(replacements...).Replace(raw)
	}
	d := strings.Join(strings.Fields(raw), " ")
	if len(d) > maxDetail {
		d = strings.ToValidUTF8(d[:maxDetail], "")
	}
	return d
}

func tlsError(err error) (error, bool) {
	if e, ok := errors.AsType[*tls.CertificateVerificationError](err); ok {
		return e, true
	}
	if e, ok := errors.AsType[tls.RecordHeaderError](err); ok {
		return e, true
	}
	e, ok := errors.AsType[*net.OpError](err)
	return e, ok && e.Op == "remote error" // the server ended the handshake and says why
}

// explain turns a failed delivery into words a beginner can act on.
func explain(err error, c config) core.Text {
	var (
		proto    *textproto.Error
		wrong    x509.HostnameError
		unknown  x509.UnknownAuthorityError
		invalid  x509.CertificateInvalidError
		record   tls.RecordHeaderError
		dns      *net.DNSError
		netError net.Error
	)
	gmail := strings.Contains(c.Host, "gmail") || strings.Contains(c.Host, "googlemail")
	switch {
	case errors.Is(err, errTooLate):
		return core.T("This mail waited too long: its link no longer works or its news is out of date, so Gocker did not send it. Fix the mail account; then ask for a new link if it is still needed.",
			"Bu ileti çok uzun süre bekledi: bağlantısı artık çalışmıyor ya da haberi eskidi, bu yüzden Gocker onu göndermedi. E-posta hesabını düzeltin; hâlâ gerekiyorsa sonra yeni bir bağlantı isteyin.")
	case errors.Is(err, errNoStartTLS):
		return core.T("The server does not offer STARTTLS on this port. Choose TLS with port 465, or check the port.",
			"Sunucu bu portta STARTTLS sunmuyor. 465 portuyla TLS seçin ya da portu kontrol edin.")
	case errors.Is(err, errNoAuth):
		return core.T("The server does not accept a user name and password here. Check the port and the encryption.",
			"Sunucu burada kullanıcı adı ve parola kabul etmiyor. Portu ve şifrelemeyi kontrol edin.")
	case errors.Is(err, errPlainPassword), errors.Is(err, errNotPrivate):
		return core.T("Gocker does not send without encryption to this server. Choose STARTTLS or TLS.",
			"Gocker bu sunucuya şifresiz gönderim yapmaz. STARTTLS ya da TLS seçin.")
	case errors.Is(err, errInside), errors.Is(err, errTalk):
		return core.T("This does not look like a mail server. Use the server name your mail provider shows for outgoing mail.",
			"Bu bir e-posta sunucusuna benzemiyor. E-posta sağlayıcınızın giden posta için gösterdiği sunucu adını kullanın.")
	case errors.As(err, &wrong):
		return core.T("The server's certificate belongs to another name. Use the server name exactly as your provider writes it.",
			"Sunucunun sertifikası başka bir ada ait. Sunucu adını sağlayıcınızın yazdığı gibi kullanın.")
	case errors.As(err, &unknown), errors.As(err, &invalid):
		return core.T("The server's certificate is expired or not trusted. Check the server name and this machine's clock.",
			"Sunucunun sertifikasının süresi dolmuş ya da güvenilir değil. Sunucu adını ve bu makinenin saatini kontrol edin.")
	case errors.As(err, &record):
		return core.T("This port does not speak TLS from the start. Choose STARTTLS (usually port 587).",
			"Bu port en baştan TLS konuşmuyor. STARTTLS seçin (genellikle 587 portu).")
	case errors.As(err, &proto):
		return explainAnswer(proto, gmail)
	case errors.As(err, &dns):
		return core.T("We could not find the server name. Check it for typing mistakes.",
			"Sunucu adını bulamadık. Yazım hatası olup olmadığını kontrol edin.")
	case core.Refused(err), errors.As(err, &netError) && netError.Timeout():
		return explainBlocked(c)
	}
	return core.T("The connection to the mail server failed. Check the server name, port and encryption.",
		"E-posta sunucusuna bağlantı başarısız oldu. Sunucu adını, portu ve şifrelemeyi kontrol edin.")
}

func explainBlocked(c config) core.Text {
	switch {
	case c.Port == 25:
		return core.T("No answer on port 25. Many hosting providers block it: use port 587 instead.",
			"25 portundan yanıt yok. Birçok sunucu sağlayıcısı bu portu engeller: yerine 587 portunu kullanın.")
	case c.Port == 465 && c.Security != securityTLS:
		return core.T("Port 465 needs TLS. Change the encryption to TLS.",
			"465 portu TLS ister. Şifrelemeyi TLS olarak değiştirin.")
	case c.Port == 587:
		return core.T("No answer on port 587. Your hosting provider or firewall may block outgoing mail: try port 465 with TLS, or ask them to open it.",
			"587 portundan yanıt yok. Sunucu sağlayıcınız ya da güvenlik duvarınız giden postayı engelliyor olabilir: TLS ile 465 portunu deneyin ya da açmalarını isteyin.")
	}
	return core.T("The mail server did not answer. Check the port; your hosting provider may block it.",
		"E-posta sunucusu yanıt vermedi. Portu kontrol edin; sunucu sağlayıcınız engelliyor olabilir.")
}

func explainAnswer(p *textproto.Error, gmail bool) core.Text {
	appPassword := strings.Contains(p.Msg, "5.7.9") || strings.Contains(strings.ToLower(p.Msg), "application-specific")
	switch {
	case noPasswords(p):
		return core.T("Microsoft no longer lets programs sign in to this account with a password, so it cannot be used here. Choose a mail service such as Brevo, Resend, Postmark or Amazon SES.",
			"Microsoft, programların bu hesaba parolayla girmesine artık izin vermiyor; bu yüzden hesap burada kullanılamaz. Brevo, Resend, Postmark ya da Amazon SES gibi bir e-posta servisi seçin.")
	case limitReached(p):
		return core.T("Your mail provider takes no more mail from this account for now, usually because a sending limit is reached. Waiting mails leave by themselves later. If this happens often, choose a provider with a higher limit.",
			"E-posta sağlayıcınız bu hesaptan şimdilik yeni ileti kabul etmiyor; genellikle bir gönderim sınırı dolmuştur. Bekleyen iletiler daha sonra kendiliğinden gönderilir. Bu sık oluyorsa sınırı daha yüksek bir sağlayıcı seçin.")
	case (p.Code == 534 || p.Code == 535) && (gmail || appPassword):
		return core.T("Gmail did not accept the password. It needs an app password: turn on 2-Step Verification in your Google account, create an app password and use it here.",
			"Gmail parolayı kabul etmedi. Uygulama şifresi gerekiyor: Google hesabınızda 2 Adımlı Doğrulama'yı açın, bir uygulama şifresi oluşturup burada kullanın.")
	case p.Code == 530 || p.Code == 534 || p.Code == 535:
		return core.T("The server did not accept the user name or password. Check both; some providers need a special app password or SMTP key.",
			"Sunucu kullanıcı adını ya da parolayı kabul etmedi. İkisini de kontrol edin; bazı sağlayıcılar özel bir uygulama şifresi ya da SMTP anahtarı ister.")
	case p.Code == 550 || p.Code == 553 || p.Code == 554:
		return core.T("The server refused this mail. Check that the sender address belongs to your account and that the recipient exists.",
			"Sunucu bu iletiyi reddetti. Gönderen adresinin hesabınıza ait olduğunu ve alıcının var olduğunu kontrol edin.")
	case p.Code >= 400 && p.Code < 500:
		return core.T("The server is busy or has a sending limit right now. Gocker will try again.",
			"Sunucu şu anda meşgul ya da gönderim sınırında. Gocker yeniden deneyecek.")
	}
	return core.T("The mail server refused the request. Its answer is in the technical details.",
		"E-posta sunucusu isteği reddetti. Yanıtı teknik ayrıntılarda bulabilirsiniz.")
}
