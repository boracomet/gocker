package alerts

import "github.com/boracomet/gocker/internal/core"

// amount writes a value the way each language does: "91%" and "%91"; load has no percent sign.
func amount(metric string, v float64) core.Text {
	switch metric {
	case metricLoad:
		return core.Number(v, 1)
	case metricSlow:
		return core.Tf("%.0f ms", "%.0f ms", v)
	}
	return core.Tf("%.0f%%", "%%%.0f", v)
}

func firingText(r rule, app string, v float64) (title, body core.Text) {
	now, limit, min := amount(r.Metric, v), amount(r.Metric, r.Threshold), r.ForSeconds/60
	var what, do core.Text
	switch {
	case app != "" && r.Metric == metricMemory:
		title = core.Tf("%s is running out of memory", "%s uygulamasının belleği tükeniyor", app)
		what = core.T("The app uses almost all the memory it may have, so it can stop unexpectedly.", "Uygulama kullanabileceği belleğin neredeyse tamamını kullanıyor; bu yüzden beklenmedik şekilde durabilir.")
		do = core.T("Open the app and raise its memory limit, or restart it.", "Uygulamayı açıp bellek sınırını yükseltin ya da uygulamayı yeniden başlatın.")
	case r.Metric == metricErrors:
		title = core.Tf("%s answers many visitors with an error", "%s birçok ziyaretçiye hata veriyor", app)
		what = core.T("These are errors of the app itself, not mistyped addresses.", "Bunlar yanlış yazılmış adresler değil, uygulamanın kendi hataları.")
		do = core.T("Open the app and look at its logs. If it began with the last version, go back to the one before.", "Uygulamayı açıp günlüklerine bakın. Son sürümle başladıysa bir öncekine dönün.")
	case r.Metric == metricSlow:
		title = core.Tf("%s answers slowly", "%s yavaş yanıt veriyor", app)
		what = core.T("Five of 100 visitors wait even longer than this.", "Her 100 ziyaretçiden beşi bundan da uzun bekliyor.")
		do = core.T("Open the app: under Visits you see which pages take longest.", "Uygulamayı açın: Ziyaretler bölümünde hangi sayfaların en uzun sürdüğünü görürsünüz.")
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
	now = core.Tf("It is now at %[1]s and stayed above %[2]s for %[3]d minutes.", "Şu anki değer %[1]s; %[3]d dakika boyunca %[2]s üstünde kaldı.", now, limit, min)
	return title, core.Join("\n\n", core.Join(" ", now, what), do)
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

func sleepText(app string) (title, body core.Text) {
	return core.Tf("%s sleeps, its warning is closed", "%s uyuyor, uyarısı kapatıldı", app),
		core.T("There is nothing to measure while nobody visits the app. You get a new warning if the problem comes back when it is awake.", "Uygulamayı kimse ziyaret etmezken ölçülecek bir şey yok. Uyandığında sorun tekrarlarsa yeni bir uyarı alırsınız.")
}

func resolvedText(r rule, app string, v float64) (title, body core.Text) {
	names := map[string]core.Text{
		metricCPU:    core.T("processor use", "işlemci kullanımı"),
		metricMemory: core.T("memory use", "bellek kullanımı"),
		metricDisk:   core.T("disk use", "disk kullanımı"),
		metricLoad:   core.T("waiting work", "bekleyen iş"),
		metricErrors: core.T("share of errors", "hata oranı"),
		metricSlow:   core.T("answer time", "yanıt süresi"),
	}
	n, now := names[r.Metric], amount(r.Metric, v)
	title = core.Tf("Back to normal: %s", "Normale döndü: %s", n)
	if app != "" {
		title = core.Tf("%s: %s is back to normal", "%s: %s normale döndü", app, n)
	}
	body = core.Tf("It is now at %s. You do not need to do anything.", "Şu anki değer %s. Bir şey yapmanız gerekmiyor.", now)
	return title, body
}
