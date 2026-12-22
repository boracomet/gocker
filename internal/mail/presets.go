package mail

import "github.com/boracomet/gocker/internal/core"

type preset struct {
	ID       string    `json:"id"`
	Name     string    `json:"name"`
	Host     string    `json:"host"`
	Port     int       `json:"port"`
	Security string    `json:"security"`
	Help     core.Text `json:"help"`
	URL      string    `json:"url"`
}

var presets = []preset{
	{"gmail", "Gmail", "smtp.gmail.com", 587, securityStartTLS, core.T(
		"Use your Gmail address as the user name and an app password, not your normal password. App passwords need 2-Step Verification.",
		"Kullanıcı adı olarak Gmail adresinizi, parola olarak normal parolanızı değil bir uygulama şifresini kullanın. Uygulama şifresi için 2 Adımlı Doğrulama açık olmalı."),
		"https://myaccount.google.com/apppasswords"},
	{"outlook", "Microsoft 365", "smtp.office365.com", 587, securityStartTLS, core.T(
		"Only for company accounts, and not for long: from the end of January 2027 Microsoft step by step stops passwords for sending mail. Personal Outlook.com and Hotmail accounts do not work here at all. For a setup that lasts, choose Brevo, Resend, Postmark or Amazon SES. Until then the user name is your full address, and your administrator must allow SMTP sign-in (SMTP AUTH) for the mailbox.",
		"Yalnızca şirket hesapları için ve uzun süreli değil: Microsoft, Ocak 2027 sonundan itibaren parolayla e-posta gönderimini adım adım kapatıyor. Kişisel Outlook.com ve Hotmail hesapları burada hiç çalışmaz. Kalıcı bir çözüm için Brevo, Resend, Postmark ya da Amazon SES seçin. O zamana kadar kullanıcı adı tam e-posta adresinizdir ve yöneticinizin bu posta kutusu için SMTP ile girişe (SMTP AUTH) izin vermesi gerekir."),
		"https://techcommunity.microsoft.com/blog/exchange/reminder-smtp-auth-basic-authentication-will-be-disabled-by-default-soon/4583078"},
	{"yandex", "Yandex", "smtp.yandex.com", 465, securityTLS, core.T(
		"Allow mail programs in your Yandex settings and create an app password for mail.",
		"Yandex ayarlarında e-posta programlarına izin verin ve posta için bir uygulama şifresi oluşturun."),
		"https://id.yandex.com/security/app-passwords"},
	{"brevo", "Brevo", "smtp-relay.brevo.com", 587, securityStartTLS, core.T(
		"Copy the SMTP login and an SMTP key from Brevo's SMTP page.",
		"Brevo'nun SMTP sayfasından SMTP kullanıcı adını ve bir SMTP anahtarını kopyalayın."),
		"https://app.brevo.com/settings/keys/smtp"},
	{"mailgun", "Mailgun", "smtp.mailgun.org", 587, securityStartTLS, core.T(
		"Use the SMTP user and password of your domain. For an EU domain change the server to smtp.eu.mailgun.org.",
		"Alan adınızın SMTP kullanıcısını ve parolasını kullanın. AB bölgesindeki alan adı için sunucuyu smtp.eu.mailgun.org yapın."),
		"https://app.mailgun.com/"},
	{"postmark", "Postmark", "smtp.postmarkapp.com", 587, securityStartTLS, core.T(
		"Use your Server API token both as the user name and as the password.",
		"Sunucu API anahtarınızı (Server API token) hem kullanıcı adı hem parola olarak kullanın."),
		"https://account.postmarkapp.com/servers"},
	{"resend", "Resend", "smtp.resend.com", 465, securityTLS, core.T(
		"The user name is the word resend and the password is an API key. Verify your domain first.",
		"Kullanıcı adı resend sözcüğü, parola ise bir API anahtarıdır. Önce alan adınızı doğrulayın."),
		"https://resend.com/api-keys"},
	{"ses", "Amazon SES", "email-smtp.eu-central-1.amazonaws.com", 587, securityStartTLS, core.T(
		"Create SMTP credentials in the SES console (not your AWS keys) and change the region in the server name to yours.",
		"SES panelinden SMTP kimlik bilgileri oluşturun (AWS anahtarlarınız değil) ve sunucu adındaki bölgeyi kendi bölgenizle değiştirin."),
		"https://console.aws.amazon.com/ses/"},
	{"zoho", "Zoho Mail", "smtp.zoho.com", 465, securityTLS, core.T(
		"Use your full address and an app password. This server is for free and personal accounts; paid plans with your own domain use smtppro.zoho.com. Accounts in the EU use smtp.zoho.eu or smtppro.zoho.eu. Zoho Mail shows the exact name in its settings under Mail Accounts, Server Configuration.",
		"Tam e-posta adresinizi ve bir uygulama şifresi kullanın. Bu sunucu ücretsiz ve kişisel hesaplar içindir; kendi alan adınızla ücretli bir planınız varsa smtppro.zoho.com yazın. AB'deki hesaplar smtp.zoho.eu ya da smtppro.zoho.eu kullanır. Tam adı Zoho Mail ayarlarında, Mail Accounts altındaki Server Configuration bölümünde görebilirsiniz."),
		"https://accounts.zoho.com/home#security/app_password"},
	{"custom", "SMTP", "", 587, securityStartTLS, core.T(
		"Ask your mail provider for the server name, port, user name and password of outgoing mail (SMTP).",
		"E-posta sağlayıcınızdan giden posta (SMTP) için sunucu adını, portu, kullanıcı adını ve parolayı isteyin."),
		""},
}
