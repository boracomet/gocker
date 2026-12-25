package proxy

import (
	"crypto/x509"
	"errors"
	"io/fs"
	"net"
	"net/url"
	"os"
	"slices"
	"strings"
	"time"

	"golang.org/x/crypto/acme"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/lazyre"
)

// Reasons why a host has no certificate, in words for the owner.
var (
	errNoName = core.Unavailable("name_not_found", core.T(
		"This name does not lead anywhere yet. Create it at your domain provider and let it point to this server. We try again by ourselves.",
		"Bu ad henüz bir yere götürmüyor. Alan adı sağlayıcınızda oluşturup bu sunucuya yönlendirin. Kendiliğinden yeniden denenir."))
	errNotReached = core.Unavailable("name_not_verified", core.T(
		"Let's Encrypt could not reach this server under this name. Check that the name leads to this server and that ports 80 and 443 are open in your firewall or router. We try again by ourselves.",
		"Let's Encrypt bu ad üzerinden bu sunucuya ulaşamadı. Adın bu sunucuya götürdüğünü ve 80 ile 443 numaralı portların güvenlik duvarınızda ya da modeminizde açık olduğunu kontrol edin. Kendiliğinden yeniden denenir."))
	errStar = core.Unavailable("star_needs_dns", core.T(
		"A certificate for a name with a star needs a DNS record that Gocker makes itself. Connect the account that looks after this domain in the settings, under Domains, or add the names one by one.",
		"Yıldızlı bir adın sertifikası, Gocker'ın kendisinin oluşturacağı bir DNS kaydı ister. Ayarların Alan adları bölümünden bu alan adına bakan hesabı bağlayın ya da adları tek tek ekleyin."))
	errRecord = core.Unavailable("record_not_confirmed", core.T(
		"Let's Encrypt did not find the DNS record that Gocker made for this certificate. Perhaps another company looks after the DNS of this domain, or its DNSSEC has errors. See in the settings, under Domains, whether the right account is connected. We try again by ourselves.",
		"Let's Encrypt, Gocker'ın bu sertifika için oluşturduğu DNS kaydını bulamadı. Bu alan adının DNS'ine başka bir şirket bakıyor ya da DNSSEC ayarında hata var olabilir. Ayarların Alan adları bölümünde doğru hesabın bağlı olduğunu kontrol edin. Kendiliğinden yeniden denenir."))
	errCAA = core.Unavailable("caa_forbids", core.T(
		"The settings of this domain only allow another authority to give it certificates. At your domain provider, delete the record of type CAA or add one for letsencrypt.org. We try again by ourselves.",
		"Bu alan adının ayarları sertifikayı yalnızca başka bir kurumun vermesine izin veriyor. Alan adı sağlayıcınızda CAA türündeki kaydı silin ya da letsencrypt.org için bir kayıt ekleyin. Kendiliğinden yeniden denenir."))
	errDNS = core.Unavailable("name_not_resolved", core.T(
		"Let's Encrypt could not look up this name. At your domain provider, check that it has a record of type A or AAAA with the address of this server. If DNSSEC is on, check that it has no errors. We try again by ourselves.",
		"Let's Encrypt bu adı sorgulayamadı. Alan adı sağlayıcınızda, bu sunucunun adresini gösteren A ya da AAAA türünde bir kayıt olduğunu kontrol edin. DNSSEC açıksa hatasız olduğundan emin olun. Kendiliğinden yeniden denenir."))
	errLimited = core.Unavailable("too_many_certificates", core.T(
		"Let's Encrypt asks us to wait, because there were too many requests for this name. You do not have to do anything, we try again later.",
		"Bu ad için çok fazla istek yapıldığından Let's Encrypt beklememizi istiyor. Bir şey yapmanız gerekmiyor, daha sonra yeniden denenir."))
	errRefused = core.Unavailable("name_refused", core.T(
		"Let's Encrypt does not give certificates for this name. Check the spelling, or use another name.",
		"Let's Encrypt bu ada sertifika vermiyor. Yazımını kontrol edin ya da başka bir ad kullanın."))
	errOffline = core.Unavailable("authority_unreachable", core.T(
		"This server could not reach Let's Encrypt, which gives out certificates. Check that it can open pages on the internet. We try again by ourselves.",
		"Bu sunucu, sertifikaları veren Let's Encrypt'e ulaşamadı. Sunucunun internete çıkabildiğini kontrol edin. Kendiliğinden yeniden denenir."))
	errClock = core.Unavailable("wrong_clock", core.T(
		"The clock of this server seems to be wrong, so it cannot talk to Let's Encrypt safely. Correct the date and time and let the system set them automatically. We try again by ourselves.",
		"Bu sunucunun saati yanlış görünüyor, bu yüzden Let's Encrypt ile güvenle konuşamıyor. Tarihi ve saati düzeltin, sistemin bunları otomatik ayarlamasını sağlayın. Kendiliğinden yeniden denenir."))
	errDisk = core.Unavailable("certificate_folder", core.T(
		"Gocker could not use its folder for certificates. The disk may be full, or Gocker may not write there. Free some space or correct the rights of its data folder. We try again by ourselves.",
		"Gocker sertifika klasörünü kullanamadı. Disk dolmuş olabilir ya da Gocker'ın oraya yazma izni yoktur. Yer açın ya da veri klasörünün izinlerini düzeltin. Kendiliğinden yeniden denenir."))
	errNoCert = core.Unavailable("no_certificate", core.T(
		"We could not get a certificate for this name. The details are in Gocker's log. We try again by ourselves.",
		"Bu ad için sertifika alınamadı. Ayrıntılar Gocker günlüğünde. Kendiliğinden yeniden denenir."))
	// These come with the reason, see because.
	errExpired = core.Unavailable("certificate_expired", core.T(
		"The certificate has ended and could not be renewed, so browsers warn visitors.",
		"Sertifikanın süresi doldu ve yenilenemedi, bu yüzden tarayıcılar ziyaretçileri uyarıyor."))
	errNotRenewed = core.Unavailable("certificate_not_renewed", core.T(
		"The certificate ends soon and could not be renewed yet.",
		"Sertifikanın süresi yakında doluyor ve henüz yenilenemedi."))
	errNotSaved = core.Unavailable("certificate_not_saved", core.T(
		"The certificate works but could not be saved. The disk may be full, or Gocker may not write to its data folder. Free some space or correct the rights, otherwise it is lost at the next start.",
		"Sertifika çalışıyor ama kaydedilemedi. Disk dolmuş olabilir ya da Gocker'ın veri klasörüne yazma izni yoktur. Yer açın ya da izinleri düzeltin, yoksa bir sonraki açılışta kaybolur."))
)

// because adds the reason to a problem of a certificate we have.
func because(e, cause *core.Error) *core.Error {
	why := core.T("We try again by ourselves.", "Kendiliğinden yeniden denenir.")
	if cause != nil {
		why = cause.Message
	}
	full := *e
	full.Message = core.Join(" ", e.Message, why)
	return &full
}

// isCheap tells that a try used up nothing at the authority, so the next one may come soon.
func isCheap(e *core.Error) bool {
	return slices.ContainsFunc([]*core.Error{errNoName, errStar, errOffline, errDisk, errClock}, func(c *core.Error) bool { return c.Code == e.Code })
}

// explainCert turns the error of a try into words. wait is how long the authority wants us to stay away.
func explainCert(err error) (e *core.Error, wait time.Duration) {
	if errors.As(err, &e) {
		return e, 0
	}
	var no *acme.AuthorizationError
	if errors.As(err, &no) {
		return explainCheck(no).With(err), 0
	}
	var a *acme.Error
	var o *acme.OrderError
	if errors.As(err, &o) {
		a = o.Problem
	}
	if a != nil || errors.As(err, &a) {
		return explainAnswer(a, err)
	}
	var clock x509.CertificateInvalidError
	if errors.As(err, &clock) && clock.Reason == x509.Expired { // theirs is surely in order
		return errClock.With(err), 0
	}
	// Before net.Error: the errors of the disk look like one, because they also know Timeout.
	var file *fs.PathError
	var move *os.LinkError
	if errors.As(err, &file) || errors.As(err, &move) {
		return errDisk.With(err), 0
	}
	var u *url.Error
	var n net.Error
	if errors.As(err, &u) || errors.As(err, &n) {
		return errOffline.With(err), 0
	}
	return errNoCert.With(err), 0
}

// explainCheck is for a name the authority looked at.
func explainCheck(no *acme.AuthorizationError) *core.Error {
	for _, err := range no.Errors {
		var a *acme.Error
		if errors.As(err, &a) {
			switch kindOf(a) {
			case "caa":
				return errCAA
			case "dns":
				return errDNS
			}
		}
	}
	return errNotReached
}

// explainAnswer is for a request the authority refused.
func explainAnswer(a *acme.Error, err error) (*core.Error, time.Duration) {
	switch kindOf(a) {
	case "ratelimited":
		if link := unlockLink(a.Detail); link != "" {
			return core.Unavailable("name_paused", core.Tf(
				"Let's Encrypt has locked this name because too many checks failed. First make sure that the name leads to this server and that ports 80 and 443 are open. Then unlock it on this page and have the name checked again: %s",
				"Çok fazla kontrol başarısız olduğu için Let's Encrypt bu adı kilitledi. Önce adın bu sunucuya götürdüğünden ve 80 ile 443 numaralı portların açık olduğundan emin olun. Sonra kilidi bu sayfada açıp adı yeniden kontrol ettirin: %s", link)).With(err), 0
		}
		d, _ := acme.RateLimit(a)
		if d <= 0 {
			d = time.Hour
		}
		return errLimited.With(err), min(max(d, time.Minute), 7*24*time.Hour)
	case "caa":
		return errCAA.With(err), 0
	case "dns":
		return errDNS.With(err), 0
	case "rejectedidentifier", "unsupportedidentifier":
		return errRefused.With(err), 0
	}
	return errNoCert.With(err), 0
}

// kindOf is the last word of a problem type such as urn:ietf:params:acme:error:rateLimited.
func kindOf(a *acme.Error) string {
	return strings.ToLower(a.ProblemType[strings.LastIndexByte(a.ProblemType, ':')+1:])
}

var anyLink = lazyre.New(`https://[^\s"'<>]+`)

// unlockLink finds the page where the owner can unlock a name after too many failures. Let's Encrypt only
// sends it inside a sentence, and waiting does not help without it.
func unlockLink(detail string) string {
	if !strings.Contains(detail, "temporarily prevented") {
		return ""
	}
	return strings.TrimRight(anyLink.FindString(detail), ".,)")
}
