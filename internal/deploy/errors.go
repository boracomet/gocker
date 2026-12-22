package deploy

import (
	"errors"

	"github.com/boracomet/gocker/internal/core"
)

// Reasons a deployment's context ends. They never reach a person.
var (
	errCanceled = errors.New("deploy: canceled by a person")
	errTooLong  = errors.New("deploy: took too long")
)

var (
	errConfirm = &core.Error{Status: 403, Code: "confirm_required", Message: core.T("Please type your password again to go on.", "Devam etmek için lütfen şifrenizi yeniden girin.")}
	errBusy    = core.Conflict("deploying", core.T(
		"A new version is being put live right now. Wait until it is done, or cancel it first.",
		"Şu anda yeni bir sürüm yayına alınıyor. Bitmesini bekleyin ya da önce onu iptal edin."))
	errNotDeployed = core.Conflict("not_deployed", core.T(
		"This app has not been live yet. Deploy it first.",
		"Bu uygulama henüz yayına girmedi. Önce yayına alın."))
	errStopped = core.Conflict("app_stopped", core.T(
		"This app is stopped, so new code is not put live by itself. Start it, then deploy.",
		"Bu uygulama durdurulmuş, bu yüzden yeni kod kendiliğinden yayına alınmıyor. Önce başlatın, sonra yayına alın."))
	errFinished = core.Conflict("already_finished", core.T(
		"This deployment is already over, so there is nothing to cancel.",
		"Bu yayına alma işlemi zaten bitti, iptal edilecek bir şey yok."))
	errNoRollback = core.Conflict("cannot_roll_back", core.T(
		"We no longer keep this version, so we cannot go back to it. Choose a newer one, or deploy again.",
		"Bu sürüm artık saklanmıyor, bu yüzden ona dönülemez. Daha yeni bir sürüm seçin ya da yeniden yayına alın."))
	errClosing = core.Unavailable("shutting_down", core.T(
		"Gocker is restarting. Please try again in a moment.",
		"Gocker yeniden başlatılıyor. Lütfen birazdan tekrar deneyin."))
)

var textInterrupted = core.T(
	"Gocker was stopped while this was running. Nothing was changed; please deploy again.",
	"Bu işlem sürerken Gocker durduruldu. Hiçbir şey değişmedi, lütfen yeniden yayına alın.")

// plain makes sure an error carries a sentence for people: its own when it has one, otherwise msg.
func plain(err error, code string, msg core.Text) error {
	var e *core.Error
	if err == nil || errors.As(err, &e) {
		return err
	}
	return &core.Error{Status: 500, Code: code, Message: msg, Err: err}
}

// messageOf returns the sentence for people inside err.
func messageOf(err error) core.Text {
	var e *core.Error
	if errors.As(err, &e) {
		return e.Message
	}
	return core.T("Something went wrong on our side. The details are in Gocker's log.", "Bizim tarafımızda bir sorun oldu. Ayrıntılar Gocker günlüğünde.")
}

// join puts two sentences after each other in both languages.
func join(a, b core.Text) core.Text {
	if a.IsZero() || b.IsZero() {
		return core.T(a.EN+b.EN, a.TR+b.TR)
	}
	return core.T(a.EN+" "+b.EN, a.TR+" "+b.TR)
}
