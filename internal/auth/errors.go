package auth

import (
	"math"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/httpx"
)

var (
	errAlreadySetUp   = core.Conflict("already_set_up", core.T("Gocker is already set up. Please sign in.", "Gocker zaten kurulmuş. Lütfen giriş yapın."))
	errSetupToken     = core.Bad("token", "bad_setup_token", core.T("That setup code is not right. Copy it again from the terminal where Gocker was started.", "Kurulum kodu doğru değil. Gocker'ı başlattığınız terminalden yeniden kopyalayın."))
	errLogin          = core.Bad("", "bad_credentials", core.T("The e-mail address or the password is not right.", "E-posta adresi ya da parola doğru değil."))
	errDisabled       = &core.Error{Status: 403, Code: "account_disabled", Message: core.T("This account is turned off. Ask an administrator of this panel to turn it on again.", "Bu hesap kapatılmış. Bu panelin bir yöneticisinden yeniden açmasını isteyin.")}
	errTicket         = core.Bad("", "ticket_expired", core.T("This sign-in took too long or had too many wrong codes. Please start again with your password.", "Bu giriş çok uzun sürdü ya da çok fazla yanlış kod girildi. Lütfen parolanızla yeniden başlayın."))
	errCode           = core.Bad("code", "wrong_code", core.T("That code is not right or was already used. Wait for the next one and try again.", "Bu kod doğru değil ya da daha önce kullanılmış. Bir sonraki kodu bekleyip tekrar deneyin."))
	errCodeKey        = core.Unavailable("code_unreadable", core.T("We cannot check the codes from your phone, because the encryption key of this panel has changed. Use one of your recovery codes. If you have none, two-step sign-in can be turned off on the server with the command: gocker disable-2fa YOUR-E-MAIL", "Bu panelin şifreleme anahtarı değiştiği için telefonunuzdaki kodları denetleyemiyoruz. Kurtarma kodlarınızdan birini kullanın. Kodunuz yoksa iki adımlı giriş sunucuda şu komutla kapatılabilir: gocker disable-2fa E-POSTANIZ"))
	errWrongPassword  = core.Bad("password", "wrong_password", core.T("That password is not right.", "Parola doğru değil."))
	errSamePassword   = core.Bad("password", "same_password", core.T("Choose a password that is different from the current one.", "Şu ankinden farklı bir parola seçin."))
	errNoMail         = core.Unavailable("mail_not_configured", core.T("This panel cannot send e-mail yet. Ask an administrator to reset your password on the server with the gocker command.", "Bu panel henüz e-posta gönderemiyor. Bir yöneticiden parolanızı sunucuda gocker komutuyla sıfırlamasını isteyin."))
	errResetLink      = core.Bad("token", "reset_invalid", core.T("This link was already used or is too old. Ask for a new one on the sign-in page.", "Bu bağlantı kullanılmış ya da süresi dolmuş. Giriş sayfasından yenisini isteyin."))
	errInviteLink     = &core.Error{Status: 404, Code: "invite_invalid", Message: core.T("This invitation no longer works: it was used, is too old or was taken back. Ask the person who invited you for a new one.", "Bu davet artık geçerli değil: kullanılmış, süresi dolmuş ya da geri alınmış. Sizi davet eden kişiden yenisini isteyin.")}
	errMustTwoFactor  = &core.Error{Status: 403, Code: "two_factor_required", Message: core.T("This panel asks for two-step sign-in. Turn it on for your account to continue.", "Bu panel iki adımlı giriş istiyor. Devam etmek için hesabınızda iki adımlı girişi açın.")}
	errTwoFactorOn    = core.Conflict("two_factor_on", core.T("Two-step sign-in is already on. Turn it off first if you want to use another phone.", "İki adımlı giriş zaten açık. Başka bir telefon kullanmak istiyorsanız önce kapatın."))
	errTwoFactorOff   = core.Conflict("two_factor_off", core.T("Two-step sign-in is not on for this account.", "Bu hesapta iki adımlı giriş açık değil."))
	errTwoFactorStart = core.Conflict("two_factor_not_started", core.T("Scan the QR code first, then type the code from your phone.", "Önce QR kodu okutun, sonra telefonunuzdaki kodu yazın."))

	errPasskey        = core.Bad("", "passkey_refused", core.T("That did not work. Try again, or type a code instead.", "Olmadı. Yeniden deneyin ya da bunun yerine bir kod yazın."))
	errPasskeyAlone   = core.Bad("", "passkey_refused", core.T("Gocker does not know this fingerprint or key. Sign in with your password.", "Gocker bu parmak izini ya da anahtarı tanımıyor. Parolanızla girin."))
	errPasskeySecond  = &core.Error{Status: 403, Code: "passkey_second_step", Message: core.T("This fingerprint only works after your password. You can change that on your account page.", "Bu parmak izi yalnızca parolanızdan sonra çalışır. Bunu hesap sayfanızda değiştirebilirsiniz.")}
	errPasskeyNew     = core.Bad("", "passkey_refused", core.T("The answer of your device could not be used. Please try again, or use an authenticator app.", "Cihazınızın yanıtı kullanılamadı. Yeniden deneyin ya da bir doğrulama uygulaması kullanın."))
	errPasskeyLate    = core.Bad("", "ticket_expired", core.T("That took too long. Please try again.", "Bu işlem çok uzun sürdü. Lütfen yeniden deneyin."))
	errPasskeyAddress = core.Conflict("passkey_address", core.T("Browsers allow fingerprints only on an https address or on localhost, not on an address made of numbers.", "Tarayıcılar parmak izine yalnızca https adreslerinde ya da localhost üzerinde izin verir, rakamlardan oluşan adreslerde izin vermez."))
	errPasskeyLimit   = core.Conflict("too_many_passkeys", core.T("You already have 10 of them. Remove one you no longer use.", "Zaten 10 tane var. Artık kullanmadığınız birini kaldırın."))
	errPasskeyTwice   = core.Conflict("passkey_known", core.T("This device is already added.", "Bu cihaz zaten ekli."))
	errPasskeyLast    = core.Conflict("last_way", core.T("This is your only second step. Add another way first, or turn two-step sign-in off.", "Bu sizin tek ikinci adımınız. Önce başka bir yol ekleyin ya da iki adımlı girişi kapatın."))

	errOwnAccount    = &core.Error{Status: 403, Code: "own_account", Message: core.T("You cannot do this to your own account. Ask another administrator.", "Bunu kendi hesabınız için yapamazsınız. Başka bir yöneticiden isteyin.")}
	errOwnRole       = &core.Error{Status: 403, Code: "own_role", Message: core.T("You cannot change your own role. Ask another administrator.", "Kendi rolünüzü değiştiremezsiniz. Başka bir yöneticiden isteyin.")}
	errOnlyOwner     = &core.Error{Status: 403, Code: "only_owner", Message: core.T("Only an owner can do this to an owner or make somebody an owner.", "Bir sahibi yalnızca başka bir sahip değiştirebilir; sahip rolünü de yalnızca bir sahip verebilir.")}
	errMoreThanYou   = &core.Error{Status: 403, Code: "more_than_you_have", Message: core.T("This role may do things that your own role may not, so you cannot give, change or remove it.", "Bu rolün, sizin rolünüzde olmayan yetkileri var. Bu yüzden onu veremez, değiştiremez ya da kaldıramazsınız.")}
	errLastOwner     = core.Conflict("last_owner", core.T("This is the last active owner. Make somebody else an owner first.", "Bu, son etkin sahip. Önce başka birini sahip yapın."))
	errOwnerPassword = core.Conflict("no_password", core.T("This person has no password here, so an owner could be locked out by the sign-in provider. They have to choose one under “My account” first.", "Bu kişinin burada parolası yok; giriş sağlayıcısı bir sahibi dışarıda bırakabilirdi. Önce “Hesabım” bölümünden bir parola seçmesi gerekir."))
	errMember        = core.Conflict("already_member", core.T("Somebody with this e-mail address already has an account.", "Bu e-posta adresiyle zaten bir hesap var."))
	errUnknownRole   = core.Bad("roleId", "unknown_role", core.T("This role no longer exists. Choose another one.", "Bu rol artık yok. Başka bir rol seçin."))
	errBuiltinRole   = core.Conflict("builtin_role", core.T("Built-in roles cannot be changed. Create a new role instead.", "Hazır roller değiştirilemez. Bunun yerine yeni bir rol oluşturun."))
	errRoleInUse     = core.Conflict("role_in_use", core.T("People still have this role or are invited with it. Give them another role first.", "Bu role sahip ya da bu rolle davet edilmiş kişiler var. Önce onlara başka bir rol verin."))
	errRoleName      = &core.Error{Status: 409, Code: "name_taken", Field: "name", Message: core.T("There is already a role with this name.", "Bu adda bir rol zaten var.")}
	errGrantTarget   = &core.Error{Status: 404, Code: "not_found", Field: "grants", Message: core.T("One of the chosen apps or repositories was not found. Reload the page and choose again.", "Seçilen uygulamalardan ya da kod depolarından biri bulunamadı. Sayfayı yenileyip yeniden seçin.")}
	errTokenLimit    = core.Conflict("too_many_tokens", core.T("You already have 50 API tokens. Delete one you no longer use.", "Zaten 50 API anahtarınız var. Artık kullanmadığınız birini silin."))
	errNoOwner       = core.Conflict("not_set_up", core.T("This panel has no owner yet. Open it in your browser and create your account first.", "Bu panelin henüz bir sahibi yok. Önce paneli tarayıcınızda açıp hesabınızı oluşturun."))
	errNoSuchPerson  = &core.Error{Status: 404, Code: "not_found", Message: core.T("No account uses this e-mail address.", "Bu e-posta adresini kullanan bir hesap yok.")}
)

// guard is a pair of limits: per network address and per account. Either may be left out.
type guard struct{ ip, account rule }

var (
	guardSetup   = guard{ip: rule{"setup", 10, 5 * time.Second, 15 * time.Minute, time.Hour}}
	guardLogin   = guard{ip: rule{"login-ip", 20, 5 * time.Second, 15 * time.Minute, time.Hour}, account: rule{"login", 6, 5 * time.Second, 5 * time.Minute, time.Hour}}
	guardCode    = guard{ip: rule{"code-ip", 20, 5 * time.Second, 15 * time.Minute, time.Hour}, account: rule{"code", 6, 30 * time.Second, 30 * time.Minute, 24 * time.Hour}}
	guardConfirm = guard{ip: rule{"confirm-ip", 20, 5 * time.Second, 15 * time.Minute, time.Hour}, account: rule{"confirm", 6, 5 * time.Second, 5 * time.Minute, time.Hour}}
	guardForgot  = guard{ip: rule{"forgot-ip", 5, time.Minute, 30 * time.Minute, 2 * time.Hour}, account: rule{"forgot", 3, time.Minute, 30 * time.Minute, 2 * time.Hour}}
	guardSCIM    = guard{ip: rule{"scim", 10, 5 * time.Second, 15 * time.Minute, time.Hour}}
	guardReset   = guard{ip: rule{"reset", 10, 5 * time.Second, 15 * time.Minute, time.Hour}}
	guardInvite  = guard{ip: rule{"invite", 10, 5 * time.Second, 15 * time.Minute, time.Hour}}
	guardCheck   = guard{ip: rule{"check", 300, time.Second, 10 * time.Second, time.Minute}}
	ruleBreach   = rule{"breach", 30, 5 * time.Second, time.Minute, 5 * time.Minute}
	// Changes to one's own account need no rights, and each one is written to the activity list.
	ruleOwn = rule{"own", 40, 2 * time.Second, time.Minute, 10 * time.Minute}
	// The third wrong 2FA code within a day is reported to the person, once a day.
	ruleWrongCodes = rule{"wrong-codes", 2, 24 * time.Hour, 24 * time.Hour, 24 * time.Hour}
	ruleCodesTold  = rule{"codes-told", 1, 24 * time.Hour, 24 * time.Hour, 24 * time.Hour}
)

// slowDown bounds how often somebody may change their own account.
func (s *Service) slowDown(c *gin.Context) {
	if wait := s.limit.take(ruleOwn, httpx.User(c).UserID); wait > 0 {
		s.tooMany(c, wait)
	}
}

// allow counts an attempt. It answers the request itself and returns false when the caller has to wait.
// good takes the attempt back and is called when it turned out to be right.
func (s *Service) allow(c *gin.Context, g guard, account string) (good func(), ok bool) {
	ip := c.RemoteIP()
	who := network(ip)
	if isLoopback(ip) {
		// Everybody who comes through an SSH tunnel has this address, so one person must not lock out the rest.
		// The limit per account still holds.
		g.ip.max = min(g.ip.max, 10*time.Second)
	}
	var wait time.Duration
	if g.ip.free > 0 {
		wait = s.limit.take(g.ip, who)
	}
	if wait == 0 && account != "" {
		wait = s.limit.take(g.account, account)
	}
	if wait > 0 {
		s.tooMany(c, wait)
		return nil, false
	}
	return func() {
		s.limit.refund(g.ip, who)
		if account != "" {
			s.limit.refund(g.account, account)
		}
	}, true
}

func (s *Service) tooMany(c *gin.Context, wait time.Duration) {
	sec := int(math.Ceil(wait.Seconds()))
	c.Header("Retry-After", strconv.Itoa(sec))
	e := *core.ErrTooMany
	if sec <= 90 {
		e.Message = core.Tf("Too many attempts. Please try again in %d seconds.", "Çok fazla deneme. Lütfen %d saniye sonra tekrar deneyin.", sec)
	} else {
		e.Message = core.Tf("Too many attempts. Please try again in %d minutes.", "Çok fazla deneme. Lütfen %d dakika sonra tekrar deneyin.", (sec+59)/60)
	}
	httpx.Fail(c, &e)
}
