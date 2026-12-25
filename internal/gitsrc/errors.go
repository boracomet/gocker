package gitsrc

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/boracomet/gocker/internal/core"
)

// need is the permission a fine-grained GitHub token must have for a request.
type need int

const (
	needMetadata need = iota // every token has it for the repositories it was given
	needContents
	needWebhooks
	needChanges
	needStatuses
)

// apiError is the technical side of a refused GitHub request. It is logged, never shown.
type apiError struct {
	Status  int
	Message string
	Until   time.Time // when to try again, only for rate limits
}

func (e *apiError) Error() string { return fmt.Sprintf("GitHub answered %d: %s", e.Status, e.Message) }

// apiStatus is GitHub's HTTP status behind err, or 0.
func apiStatus(err error) int {
	var e *apiError
	if errors.As(err, &e) {
		return e.Status
	}
	return 0
}

// retryAfter tells when GitHub will answer again; zero when err is not about a rate limit.
func retryAfter(err error) time.Time {
	var e *apiError
	if errors.As(err, &e) {
		return e.Until
	}
	return time.Time{}
}

var (
	errAccountGone = core.Conflict("git_account_missing", core.T(
		"The account of this private repository was removed. Connect the account again, then connect this repository again.",
		"Bu özel deponun hesabı kaldırılmış. Hesabı yeniden bağlayın, sonra bu depoyu yeniden bağlayın."))
	errTokenUnreadable = core.Conflict("git_token_unreadable", core.T(
		"Gocker cannot open the stored key of this account any more. Disconnect the account and connect it again.",
		"Gocker bu hesabın kayıtlı anahtarını artık açamıyor. Hesabın bağlantısını kesip yeniden bağlayın."))
	errTokenRejected = core.Conflict("github_token_rejected", core.T(
		"GitHub does not accept this token. It may have expired or been deleted. Create a new token on GitHub and connect the account again.",
		"GitHub bu anahtarı kabul etmiyor. Süresi dolmuş ya da silinmiş olabilir. GitHub'da yeni bir anahtar oluşturup hesabı yeniden bağlayın."))
	errGitHubNotFound = core.Conflict("github_not_found", core.T(
		"GitHub cannot find this repository, or the token is not allowed to see it. Check the name, and that the token includes this repository. If it belongs to an organisation, one of its owners may still have to approve the token.",
		"GitHub bu depoyu bulamıyor ya da anahtarın onu görme izni yok. Adı ve anahtarın bu depoyu kapsadığını kontrol edin. Depo bir kuruluşa aitse, kuruluşun bir sahibinin anahtarı onaylaması gerekiyor olabilir."))
	errAppTokenRejected = core.Conflict("github_token_rejected", core.T(
		"GitHub did not accept Gocker's access just now. Please try again in a minute.",
		"GitHub şu anda Gocker'ın erişimini kabul etmedi. Lütfen bir dakika sonra yeniden deneyin."))
	errAppNotFound = core.Conflict("github_not_found", core.T(
		"GitHub cannot find this repository, or you have not allowed Gocker to read it. Check the name, and add the repository with “Choose on GitHub” next to your account.",
		"GitHub bu depoyu bulamıyor ya da Gocker'a onu okuma izni vermediniz. Adı kontrol edin ve hesabınızın yanındaki “GitHub'da seç” ile bu depoyu ekleyin."))
	errGitHubDown = core.Unavailable("github_unreachable", core.T(
		"We could not reach GitHub. Check the internet connection of this machine and try again in a few minutes.",
		"GitHub'a ulaşamadık. Bu makinenin internet bağlantısını kontrol edip birkaç dakika sonra tekrar deneyin."))
	errGitHubOdd = core.Unavailable("github_unexpected", core.T(
		"GitHub gave an answer we did not expect. Please try again in a few minutes.",
		"GitHub beklemediğimiz bir yanıt verdi. Lütfen birkaç dakika sonra tekrar deneyin."))
	errOtherRepo = core.Conflict("repo_replaced", core.T(
		"The name of this repository now belongs to another repository on GitHub. Gocker does not publish from it, because it may be somebody else's code. If it is yours, connect it under a new app.",
		"Bu deponun adı GitHub'da artık başka bir depoya ait. Başkasının kodu olabileceği için Gocker oradan yayın yapmaz. O depo sizinse yeni bir uygulama olarak bağlayın."))
	errOldGit = core.Unavailable("git_too_old", core.T(
		"The program “git” on this machine is too old. Gocker needs version 2.37 or newer to download from here safely. Please update it.",
		"Bu makinedeki “git” programı çok eski. Gocker'ın buradan güvenle indirebilmesi için 2.37 ya da daha yeni bir sürüm gerekiyor. Lütfen güncelleyin."))
	errRepoEmpty = core.Conflict("repo_empty", core.T(
		"This repository has no code yet. Push your first commit and try again.",
		"Bu depoda henüz kod yok. İlk değişikliğinizi (commit) gönderip tekrar deneyin."))
	errPrivateHost = core.Bad("cloneUrl", "private_address", core.T(
		"This address leads into a private network, so Gocker does not open it. If this is your own Git server, allow it with this command on the machine of the panel: sudo GOCKER_ALLOW_PRIVATE_GIT=1 gocker service install",
		"Bu adres özel bir ağa çıkıyor, bu yüzden Gocker onu açmıyor. Bu sizin kendi Git sunucunuzsa panelin makinesinde şu komutla izin verin: sudo GOCKER_ALLOW_PRIVATE_GIT=1 gocker service install"))
)

func errBranchMissing(branch string) *core.Error {
	if tag, ok := strings.CutPrefix(branch, core.TagRef); ok {
		return core.Conflict("tag_not_found", core.Tf(
			"The tag “%s” is not in this repository any more. Publish the newest version instead.",
			"“%s” etiketi artık bu depoda yok. Bunun yerine en yeni sürümü yayınlayın.", tag))
	}
	return core.Conflict("branch_not_found", core.Tf(
		"The branch “%s” does not exist in this repository. Choose another branch in the app's settings.",
		"“%s” dalı bu depoda yok. Uygulamanın ayarlarından başka bir dal seçin.", branch))
}

func errCommitGone(sha, branch string) *core.Error {
	if tag, ok := strings.CutPrefix(branch, core.TagRef); ok {
		return core.Conflict("commit_not_on_branch", core.Tf(
			"The version %s does not belong to the tag “%s” any more. Publish the newest version instead.",
			"%s sürümü artık “%s” etiketine ait değil. Bunun yerine en yeni sürümü yayınlayın.", short(sha), tag))
	}
	return core.Conflict("commit_not_on_branch", core.Tf(
		"The version %s is not part of the branch “%s” any more. Publish the newest version instead.",
		"%s sürümü artık “%s” dalında yok. Bunun yerine en yeni sürümü yayınlayın.", short(sha), branch))
}

func permissionText(n need, token string) core.Text {
	if isAppToken(token) {
		if n == needWebhooks {
			return core.T(
				"This connection may not set up webhooks, because GitHub could not reach your panel when you made it. Gocker still checks the branch by itself. If you want webhooks, disconnect the account and connect GitHub again.",
				"Bu bağlantının webhook kurma izni yok, çünkü siz bağlarken GitHub panelinize ulaşamıyordu. Gocker dalı yine kendisi kontrol eder. Webhook istiyorsanız hesabın bağlantısını kesip GitHub'ı yeniden bağlayın.")
		}
		if n == needChanges {
			return core.T(
				"This connection may not see pull requests, because it was made before Gocker could show previews. Disconnect the account and connect GitHub again.",
				"Bu bağlantının pull request'leri görme izni yok, çünkü Gocker önizleme gösterebilmeden önce kuruldu. Hesabın bağlantısını kesip GitHub'ı yeniden bağlayın.")
		}
		if n == needStatuses {
			return errMarkRight.Message
		}
		return errAppNotFound.Message
	}
	switch n {
	case needStatuses:
		return core.T(
			"The GitHub token may not mark commits. Open the token on GitHub and set Repository permissions → Commit statuses to “Read and write”.",
			"GitHub anahtarının commit'leri işaretleme izni yok. GitHub'da anahtarı açıp Repository permissions → Commit statuses iznini “Read and write” yapın.")
	case needChanges:
		return core.T(
			"The GitHub token may not see the pull requests of this repository. Open the token on GitHub and set Repository permissions → Pull requests to “Read-only”.",
			"GitHub anahtarının bu deponun pull request'lerini görme izni yok. GitHub'da anahtarı açıp Repository permissions → Pull requests iznini “Read-only” yapın.")
	case needContents:
		return core.T(
			"The GitHub token may not read the code of this repository. Open the token on GitHub, set Repository permissions → Contents to “Read-only”, and make sure this repository is selected. If it belongs to an organisation, one of its owners may still have to approve the token.",
			"GitHub anahtarının bu deponun kodunu okuma izni yok. GitHub'da anahtarı açın, Repository permissions → Contents iznini “Read-only” yapın ve bu deponun seçili olduğundan emin olun. Depo bir kuruluşa aitse, kuruluşun bir sahibinin anahtarı onaylaması gerekiyor olabilir.")
	case needWebhooks:
		return core.T(
			"The GitHub token may not set up webhooks. Open the token on GitHub and set Repository permissions → Webhooks to “Read and write”. You must also be an administrator of the repository. Without a webhook Gocker still checks the branch by itself.",
			"GitHub anahtarının webhook kurma izni yok. GitHub'da anahtarı açıp Repository permissions → Webhooks iznini “Read and write” yapın. Ayrıca deponun yöneticisi olmanız gerekir. Webhook olmadan da Gocker dalı kendisi kontrol eder.")
	}
	return core.T(
		"The GitHub token may not see this. Open the token on GitHub and set Repository permissions → Metadata to “Read-only”.",
		"GitHub anahtarının bunu görme izni yok. GitHub'da anahtarı açıp Repository permissions → Metadata iznini “Read-only” yapın.")
}

// githubError explains a refused request.
func githubError(status int, h http.Header, body []byte, n need, token string, now time.Time) error {
	var b struct {
		Message string `json:"message"`
	}
	_ = json.Unmarshal(body, &b)
	cause := &apiError{Status: status, Message: oneLine(b.Message, 300)}
	if until, ok := rateLimit(status, h, b.Message, now); ok {
		cause.Until = until
		msg := core.T(
			"GitHub asks us to wait: there were too many requests.",
			"GitHub beklememizi istiyor: çok fazla istek yapıldı.")
		if token == "" {
			msg = core.T(
				"GitHub allows only a few requests per hour without an account. Connecting a GitHub account removes this limit.",
				"GitHub hesap bağlamadan saatte yalnızca birkaç isteğe izin veriyor. Bir GitHub hesabı bağlamak bu sınırı kaldırır.")
		}
		if n := int(until.Sub(now).Round(time.Minute) / time.Minute); n > 1 {
			msg = core.Join(" ", msg, core.Tf("Try again in about %d minutes.", "Yaklaşık %d dakika sonra tekrar deneyin.", n))
		} else {
			msg = core.Join(" ", msg, core.T("Try again in a minute.", "Bir dakika sonra tekrar deneyin."))
		}
		return (&core.Error{Status: http.StatusTooManyRequests, Code: "github_rate_limited", Message: msg}).With(cause)
	}
	switch {
	case status == http.StatusUnauthorized && isAppToken(token):
		return errAppTokenRejected.With(cause)
	case status == http.StatusUnauthorized:
		return errTokenRejected.With(cause)
	case status == http.StatusForbidden && h.Get("X-GitHub-SSO") != "":
		return core.Conflict("github_sso", core.T(
			"The organisation of this repository wants the token to be approved for its single sign-on. Open your tokens on GitHub, choose “Configure SSO” next to this one and approve the organisation.",
			"Bu deponun kuruluşu, anahtarın tek oturum açma (SSO) için onaylanmasını istiyor. GitHub'da anahtarlarınızı açın, bu anahtarın yanındaki “Configure SSO” ile kuruluşu onaylayın.")).With(cause)
	case status == http.StatusForbidden && organisationRule(b.Message):
		return core.Conflict("github_org_policy", core.Tf(
			"The organisation of this repository does not allow this token. GitHub says: “%s”. Create a token that follows its rules, for example one that ends within a year.",
			"Bu deponun kuruluşu bu anahtara izin vermiyor. GitHub'ın açıklaması: “%s”. Kuruluşun kurallarına uyan bir anahtar oluşturun; örneğin süresi bir yıldan kısa olsun.", cause.Message)).With(cause)
	case status == http.StatusForbidden:
		return core.Conflict("github_permission", permissionText(n, token)).With(cause)
	case status == http.StatusNotFound && isAppToken(token):
		return errAppNotFound.With(cause)
	case status == http.StatusNotFound:
		return errGitHubNotFound.With(cause)
	case status == http.StatusConflict && n == needContents:
		return errRepoEmpty.With(cause)
	case status >= 500:
		return errGitHubDown.With(cause)
	}
	return errGitHubOdd.With(cause)
}

// organisationRule recognises the refusals of an organisation that limits which tokens may be used.
func organisationRule(msg string) bool {
	msg = strings.ToLower(msg)
	return strings.Contains(msg, "forbids access") || strings.Contains(msg, "lifetime")
}

func rateLimit(status int, h http.Header, msg string, now time.Time) (time.Time, bool) {
	if status != http.StatusForbidden && status != http.StatusTooManyRequests {
		return time.Time{}, false
	}
	until := now.Add(time.Minute)
	if s, err := strconv.Atoi(h.Get("Retry-After")); err == nil && s >= 0 {
		until = now.Add(time.Duration(min(s, 86400)) * time.Second)
	} else if h.Get("X-RateLimit-Remaining") == "0" {
		if s, err := strconv.ParseInt(h.Get("X-RateLimit-Reset"), 10, 64); err == nil {
			until = time.Unix(s, 0)
		}
	} else if status == http.StatusForbidden && !strings.Contains(strings.ToLower(msg), "rate limit") {
		return time.Time{}, false
	}
	// Never trust a clock difference to block us for days.
	if limit := now.Add(24 * time.Hour); until.After(limit) {
		until = limit
	}
	if until.Before(now) {
		until = now.Add(time.Minute)
	}
	return until, true
}

// hostError explains why another Git host could not be reached.
func hostError(host string, err error) error {
	var known *core.Error
	var dns *net.DNSError
	var cert *tls.CertificateVerificationError
	switch {
	case errors.As(err, &known):
		return err
	case errors.Is(err, errPrivateAddress):
		return errPrivateHost.With(err)
	case errors.As(err, &dns) && dns.IsNotFound:
		return core.Bad("cloneUrl", "host_not_found", core.Tf("We could not find the server “%s”. Check the address for typing mistakes.", "“%s” sunucusunu bulamadık. Adreste yazım hatası olup olmadığını kontrol edin.", host)).With(err)
	case errors.As(err, &cert):
		return core.Unavailable("host_certificate", core.Tf("The security certificate of “%s” is not valid, so Gocker does not trust it.", "“%s” sunucusunun güvenlik sertifikası geçerli değil, bu yüzden Gocker ona güvenmiyor.", host)).With(err)
	case errors.Is(err, context.Canceled):
		return err
	}
	return core.Unavailable("host_unreachable", core.Tf("We could not reach “%s”. Check the address and the internet connection of this machine, then try again.", "“%s” sunucusuna ulaşamadık. Adresi ve bu makinenin internet bağlantısını kontrol edip tekrar deneyin.", host)).With(err)
}

// asText is the sentence people see for err.
func asText(err error) core.Text {
	var e *core.Error
	if errors.As(err, &e) {
		return e.Message
	}
	return core.T("The check did not finish because of a problem on our side. The details are in Gocker's log.", "Kontrol, bizim tarafımızdaki bir sorun yüzünden tamamlanamadı. Ayrıntılar Gocker günlüğünde.")
}
