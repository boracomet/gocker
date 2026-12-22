package alerts

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/boracomet/gocker/internal/core"
)

// amount writes a value the way each language does: "91%" and "%91"; load has no percent sign.
func amount(metric string, v float64) core.Text {
	if metric == metricLoad {
		n := strconv.FormatFloat(v, 'f', 1, 64)
		return core.T(n, strings.Replace(n, ".", ",", 1))
	}
	n := strconv.FormatFloat(v, 'f', 0, 64)
	return core.T(n+"%", "%"+n)
}

func firingText(r rule, app string, v float64) (title, body core.Text) {
	now, limit, min := amount(r.Metric, v), amount(r.Metric, r.Threshold), r.ForSeconds/60
	var what, do core.Text
	switch {
	case app != "" && r.Metric == metricMemory:
		title = core.Tf("%s is running out of memory", "%s uygulamasının belleği tükeniyor", app)
		what = core.T("The app uses almost all the memory it may have, so it can stop unexpectedly.", "Uygulama kullanabileceği belleğin neredeyse tamamını kullanıyor; bu yüzden beklenmedik şekilde durabilir.")
		do = core.T("Open the app and raise its memory limit, or restart it.", "Uygulamayı açıp bellek sınırını yükseltin ya da uygulamayı yeniden başlatın.")
	case app != "":
		title = core.Tf("%s is very busy", "%s çok yoğun çalışıyor", app)
		what = core.T("The app uses a lot of processor power and may answer slowly.", "Uygulama çok fazla işlemci gücü kullanıyor ve yavaş yanıt verebilir.")
		do = core.T("Open the app and look at its logs. If it is just busy, give it more processor power.", "Uygulamayı açıp günlüklerine bakın. Yalnızca yoğunsa ona daha fazla işlemci gücü verin.")
	case r.Metric == metricDisk:
		title = core.T("The disk is almost full", "Disk neredeyse dolu")
		what = core.T("When it is full, apps and deployments stop working.", "Disk tamamen dolarsa uygulamalar ve yayınlamalar çalışmaz.")
		do = core.T("Delete apps, data or backups you no longer need, or get a bigger disk. With Docker, this frees what old builds left behind: docker builder prune", "Artık gerekmeyen uygulamaları, verileri veya yedekleri silin ya da daha büyük bir disk alın. Docker kullanıyorsanız eski derlemelerin bıraktıklarını şu komut boşaltır: docker builder prune")
	case r.Metric == metricMemory:
		title = core.T("The machine is running out of memory", "Makinenin belleği tükeniyor")
		what = core.T("Apps may become slow or be stopped by the system.", "Uygulamalar yavaşlayabilir veya sistem tarafından durdurulabilir.")
		do = core.T("Open Resources to see which app uses the most, then restart or limit it, or add memory.", "Hangi uygulamanın en çok kullandığını görmek için Kaynaklar sayfasını açın; sonra onu yeniden başlatın, sınırlayın ya da bellek ekleyin.")
	case r.Metric == metricCPU:
		title = core.T("The processor is very busy", "İşlemci çok yoğun")
		what = core.T("Everything on the machine may answer slowly.", "Makinedeki her şey yavaş yanıt verebilir.")
		do = core.T("Open Resources to see which app is busy and check its logs.", "Hangi uygulamanın yoğun olduğunu görmek için Kaynaklar sayfasını açıp günlüklerine bakın.")
	default:
		title = core.T("The machine has more work than it can handle", "Makineye yetişebileceğinden fazla iş biniyor")
		what = core.T("Tasks are waiting in line for the processor, so things feel slow.", "İşler işlemci için sırada bekliyor, bu yüzden her şey yavaşlıyor.")
		do = core.T("Open Resources to see which app is busy, or move to a machine with more cores.", "Hangi uygulamanın yoğun olduğunu görmek için Kaynaklar sayfasını açın ya da daha çok çekirdekli bir makineye geçin.")
	}
	body = core.T(
		fmt.Sprintf("It is now at %s and stayed above %s for %d minutes. %s\n\n%s", now.EN, limit.EN, min, what.EN, do.EN),
		fmt.Sprintf("Şu anki değer %s; %d dakika boyunca %s üstünde kaldı. %s\n\n%s", now.TR, min, limit.TR, what.TR, do.TR))
	return title, body
}

// goneText closes a warning without a claim about the value: nobody knows it.
func goneText(app string, stopped bool) (title, body core.Text) {
	if stopped {
		return core.Tf("%s is stopped, its warning is closed", "%s durduruldu, uyarısı kapatıldı", app),
			core.T("There is nothing to measure while the app is stopped. You get a new warning if the problem comes back after you start it.", "Uygulama durdurulmuşken ölçülecek bir şey yok. Yeniden başlattıktan sonra sorun tekrarlarsa yeni bir uyarı alırsınız.")
	}
	return core.Tf("%s can no longer be measured, its warning is closed", "%s artık ölçülemiyor, uyarısı kapatıldı", app),
		core.T("Gocker has had no figures from the app for a while, so it does not know whether the problem is over. Open the app and see if it runs.", "Gocker bir süredir uygulamadan değer alamıyor; bu yüzden sorunun bitip bitmediğini bilmiyor. Uygulamayı açıp çalıştığından emin olun.")
}

func resolvedText(r rule, app string, v float64) (title, body core.Text) {
	names := map[string]core.Text{
		metricCPU:    core.T("processor use", "işlemci kullanımı"),
		metricMemory: core.T("memory use", "bellek kullanımı"),
		metricDisk:   core.T("disk use", "disk kullanımı"),
		metricLoad:   core.T("waiting work", "bekleyen iş"),
	}
	n, now := names[r.Metric], amount(r.Metric, v)
	title = core.T("Back to normal: "+n.EN, "Normale döndü: "+n.TR)
	if app != "" {
		title = core.T(app+": "+n.EN+" is back to normal", app+": "+n.TR+" normale döndü")
	}
	body = core.T(fmt.Sprintf("It is now at %s. You do not need to do anything.", now.EN), fmt.Sprintf("Şu anki değer %s. Bir şey yapmanız gerekmiyor.", now.TR))
	return title, body
}
