package backup

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"strings"
	"time"
	"unicode"

	"github.com/boracomet/gocker/internal/core"
)

var (
	errConfirm = &core.Error{Status: 403, Code: "confirm_required", Message: core.T(
		"Please type your password again to go on.",
		"Devam etmek için lütfen şifrenizi yeniden girin.")}
	errBusy = core.Conflict("backup_busy", core.T(
		"Another backup or restore is running. Please wait until it is done.",
		"Şu anda başka bir yedekleme ya da geri yükleme sürüyor. Lütfen bitmesini bekleyin."))
	errInUse = core.Conflict("backup_in_use", core.T(
		"This backup is being used right now. Please wait until that is done.",
		"Bu yedek şu anda kullanılıyor. Lütfen işlemin bitmesini bekleyin."))
	errClosing = core.Unavailable("shutting_down", core.T(
		"Gocker is restarting. Please try again in a moment.",
		"Gocker yeniden başlatılıyor. Lütfen birazdan tekrar deneyin."))
	errBadKind = core.Bad("kind", "bad_kind", core.T(
		"Choose what to back up: the panel or one app.",
		"Neyi yedekleyeceğinizi seçin: paneli ya da bir uygulamayı."))
	errNoStorage = core.Conflict("no_storage", core.T(
		"This app has no storage, so there is no data to copy. Its settings are part of the panel backup.",
		"Bu uygulamanın depolama alanı yok, bu yüzden kopyalanacak veri de yok. Ayarları panel yedeğinin içindedir."))
	errNothingStored = core.Conflict("nothing_stored", core.T(
		"This app has not stored anything yet, so there is nothing to copy.",
		"Bu uygulama henüz hiçbir şey saklamadı, bu yüzden kopyalanacak bir şey yok."))
	errNoDriver = core.Unavailable("driver_unavailable", core.T(
		"This machine cannot run this kind of app right now, so its data cannot be reached.",
		"Bu makine şu anda bu tür uygulamaları çalıştıramıyor, bu yüzden verilerine ulaşılamıyor."))
	errNotReady = core.Conflict("backup_not_ready", core.T(
		"This backup was not completed, so there is no file.",
		"Bu yedek tamamlanmadı, bu yüzden dosyası yok."))
	errFileMissing = &core.Error{Status: 404, Code: "file_missing", Message: core.T(
		"The file of this backup is no longer on this machine. You can delete the entry.",
		"Bu yedeğin dosyası artık bu makinede yok. Kaydı silebilirsiniz.")}
	errNotDeleted = &core.Error{Status: 500, Code: "not_deleted", Message: core.T(
		"The file could not be deleted. If somebody is downloading it, wait until that is done and try again.",
		"Dosya silinemedi. İndiren biri varsa bitmesini bekleyip yeniden deneyin.")}
	errPanelRestore = core.Conflict("panel_restore", core.T(
		"A panel backup is put back in the terminal of this machine: stop Gocker, then run “gocker restore” with the downloaded file.",
		"Panel yedeği bu makinenin terminalinden geri yüklenir: Gocker'ı durdurun, sonra indirdiğiniz dosyayla “gocker restore” komutunu çalıştırın."))
	errAppGone = core.Conflict("app_gone", core.T(
		"The app of this backup was deleted. You can put the data into another app that has storage with the same names, or download the backup.",
		"Bu yedeğin ait olduğu uygulama silinmiş. Verileri aynı adlarda depolama alanı olan başka bir uygulamaya geri yükleyebilir ya da yedeği indirebilirsiniz."))
	errDeploying = core.Conflict("deploying", core.T(
		"A new version of this app is being put live right now. Try again when that is done.",
		"Şu anda bu uygulamanın yeni bir sürümü yayına alınıyor. Bitince yeniden deneyin."))
	errNotStopped = &core.Error{Status: 500, Code: "stop_failed", Message: core.T(
		"The app could not be stopped.",
		"Uygulama durdurulamadı.")}
	errDisturbed = core.Conflict("app_started_meanwhile", core.T(
		"The app was started while its data was being copied, so the copy could not be trusted. Please try again.",
		"Verileri kopyalanırken uygulama başlatıldı, bu yüzden kopyaya güvenilemezdi. Lütfen yeniden deneyin."))
	errNoAnswer = core.Unavailable("no_answer", core.T(
		"The server of this app, or Docker on it, did not answer at the backup hour, nor in the hours after it. So its data was not copied.",
		"Bu uygulamanın sunucusu ya da oradaki Docker, yedek saatinde ve sonraki birkaç saatte yanıt vermedi. Bu yüzden verileri kopyalanmadı."))
	errUnreadable = core.Conflict("file_unreadable", core.T(
		"The file of this backup could not be read on this machine, so it cannot be sent. Delete it and make a new backup.",
		"Bu yedeğin dosyası bu makinede okunamadı, bu yüzden gönderilemiyor. Onu silip yeni bir yedek alın."))
	errNotWhole = core.Unavailable("storage_incomplete", core.T(
		"The storage did not keep the whole file.",
		"Depolama dosyanın tamamını saklamadı."))
	errStalled = core.Unavailable("copy_stalled", core.T(
		"No data arrived for several minutes, so the copy was given up. Check that Docker is working and try again.",
		"Dakikalarca hiç veri gelmediği için kopyalama bırakıldı. Docker'ın çalıştığını kontrol edip yeniden deneyin."))
	errDamaged = core.Conflict("backup_damaged", core.T(
		"This backup file is damaged or was changed, so nothing was put back.",
		"Bu yedek dosyası bozulmuş ya da değiştirilmiş, bu yüzden hiçbir şey geri yüklenmedi."))
	errOtherKind = core.Conflict("other_backup", core.T(
		"This file is another kind of backup. A panel backup goes back with “gocker restore”, the backup of an app on the Backups page.",
		"Bu dosya başka türde bir yedek. Panel yedeği “gocker restore” komutuyla, uygulama yedeği Yedekler sayfasından geri yüklenir."))
	errNewerFormat = core.Conflict("newer_backup", core.T(
		"This backup was made by a newer Gocker. Update Gocker first, then try again.",
		"Bu yedek daha yeni bir Gocker ile alınmış. Önce Gocker'ı güncelleyin, sonra yeniden deneyin."))
	errHalfBack = &core.Error{Status: 500, Code: "restore_half_done", Message: core.T(
		"Putting the data back stopped halfway and could not be undone. The app stays stopped so that nothing gets worse.",
		"Verileri geri yükleme yarıda kaldı ve geri alınamadı. Daha kötüsü olmasın diye uygulama kapalı bırakıldı.")}
	errNeeded = core.Conflict("backup_needed", core.T(
		"A restore of this app stopped halfway, and this backup is the only copy of the data from before. Put it back first; after that you can delete it.",
		"Bu uygulamanın geri yüklemesi yarıda kaldı ve önceki verilerin tek kopyası bu yedek. Önce onu geri yükleyin, sonra silebilirsiniz."))
	errTooMany = core.Conflict("too_many_backups", core.Tf(
		"There are already %d backups here that only you can delete. Delete some you no longer need, then try again.",
		"Burada yalnızca sizin silebileceğiniz %d yedek var. Artık gerekmeyen birkaçını silip yeniden deneyin.", maxByHand))
	errNotYourSchedule = &core.Error{Status: 403, Code: "forbidden", Message: core.T(
		"The hour, the number of copies, new apps and the panel backup can only be changed by somebody who may do everything. You can choose which of your apps are backed up.",
		"Saati, saklanacak kopya sayısını, yeni uygulamaları ve panel yedeğini yalnızca her şeye yetkisi olan biri değiştirebilir. Siz hangi uygulamalarınızın yedekleneceğini seçebilirsiniz.")}
	errUploadStopped = &core.Error{Status: 400, Code: "upload_stopped", Message: core.T(
		"The file did not arrive completely: the connection ended or nothing came for a minute. Please send it again.",
		"Dosyanın tamamı gelmedi: bağlantı kesildi ya da bir dakika boyunca hiç veri gelmedi. Lütfen yeniden gönderin.")}

	errRunning = core.Conflict("panel_running", core.T(
		"Gocker is running with this data folder. Stop it first.",
		"Gocker şu anda bu veri klasörüyle çalışıyor. Önce onu durdurun."))
	errNotAFile = core.Bad("", "not_a_file", core.T(
		"This is not a backup file.",
		"Bu bir yedek dosyası değil."))
	errNewerPanel = core.Conflict("bad_database", core.T(
		"The database in this backup cannot be opened. It is damaged, or a newer Gocker wrote it; then update Gocker first. Nothing was changed.",
		"Bu yedekteki veritabanı açılamıyor. Bozulmuş ya da daha yeni bir Gocker ile yazılmış olabilir; öyleyse önce Gocker'ı güncelleyin. Hiçbir şey değiştirilmedi."))
	errStagedDBSpace = core.Conflict("no_space", core.T(
		"The panel backup needs more free disk space to bring its database up to date. Free some space and try again. Nothing was changed.",
		"Panel yedeğinin veritabanını güncellemek için diskte daha fazla boş alan gerekiyor. Yer açıp yeniden deneyin. Hiçbir şey değiştirilmedi."))
	errNeedsPassphrase = core.Conflict("passphrase_needed", core.T(
		"This backup does not contain the encryption key, because that panel got it from the GOCKER_SECRET passphrase. Set GOCKER_SECRET to the same passphrase and run this again. Nothing was changed.",
		"Bu yedek şifreleme anahtarını içermiyor, çünkü o panel anahtarı GOCKER_SECRET parolasından alıyordu. GOCKER_SECRET değerini aynı parola yapıp komutu yeniden çalıştırın. Hiçbir şey değiştirilmedi."))
	errUnwantedPassphrase = core.Conflict("passphrase_not_wanted", core.T(
		"This backup brings its own encryption key, but GOCKER_SECRET is set to a different one. Remove GOCKER_SECRET, here and where Gocker is started, and run this again. Nothing was changed.",
		"Bu yedek kendi şifreleme anahtarıyla geliyor ama GOCKER_SECRET farklı bir anahtar veriyor. GOCKER_SECRET ayarını burada ve Gocker'ın başlatıldığı yerde kaldırıp komutu yeniden çalıştırın. Hiçbir şey değiştirilmedi."))
	errNotReplaced = &core.Error{Status: 500, Code: "not_replaced", Message: core.T(
		"The files in the data folder could not be replaced. Check that no program uses them and that you may write there.",
		"Veri klasöründeki dosyalar değiştirilemedi. Onları kullanan bir program olmadığını ve oraya yazma izniniz olduğunu kontrol edin.")}
)

var (
	textKeyMissing = core.T(
		"This copy does not contain the encryption key, because it comes from GOCKER_SECRET. Keep that passphrase too: without it the saved passwords and variables cannot be read.",
		"Bu kopya şifreleme anahtarını içermiyor, çünkü anahtar GOCKER_SECRET ayarından geliyor. O parolayı da saklayın: o olmadan kayıtlı şifreler ve değişkenler okunamaz.")
	textKeyInside = core.T(
		"This file contains the encryption key. Keep it as safe as a password.",
		"Bu dosya şifreleme anahtarını içerir. Onu bir parola gibi saklayın.")
	textVolumesNote = core.T(
		"The app was stopped while its files were copied, so the copy is consistent. Its settings and variables are not in here: they are part of the panel backup.",
		"Dosyaları kopyalanırken uygulama durdurulmuştu, bu yüzden kopya tutarlı. Ayarları ve değişkenleri burada değil, panel yedeğindedir.")
	textInterrupted = core.T(
		"Gocker was stopped before this backup was done. Please make a new one.",
		"Bu yedek bitmeden Gocker durduruldu. Lütfen yeni bir yedek alın.")
	textInterruptedAgain = core.T(
		"Gocker was stopped before this backup was done. It makes a new one by itself.",
		"Bu yedek bitmeden Gocker durduruldu. Yenisini kendiliğinden alır.")
	textFilesInstead = core.T(
		"The database did not write its data out, so the app was stopped while its files were copied. Often the password in the app's variables is not the right one any more; the details are in Gocker's log.",
		"Veritabanı verilerini dışarı yazmadı, bu yüzden dosyaları kopyalanırken uygulama durduruldu. Çoğu zaman uygulamanın değişkenlerindeki parola artık doğru değildir; ayrıntılar Gocker günlüğünde.")
	textNotBack = core.T(
		"The app was stopped for this and did not start again. Open the app and start it.",
		"Uygulama bunun için durdurulmuştu ve yeniden başlamadı. Uygulamanın sayfasını açıp başlatın.")
	textNoCopy = core.T(
		"Nothing was copied, because a copy of files that are still changing would not be reliable.",
		"Değişmekte olan dosyaların kopyası güvenilir olmayacağı için hiçbir şey kopyalanmadı.")
	textUnchanged = core.T(
		"The app's data was not changed.",
		"Uygulamanın verileri değişmedi.")
	textUndone = core.T(
		"The data from before was put back.",
		"Önceki veriler geri kondu.")
	textNotSaved = core.T(
		"The current data could not be saved first, so nothing was put back.",
		"Şimdiki veriler önce kaydedilemedi, bu yüzden hiçbir şey geri yüklenmedi.")
	textRestoreInterrupted = core.T(
		"Gocker was stopped before the data was put back. Nothing was changed; please try again.",
		"Veriler geri yüklenmeden Gocker durduruldu. Hiçbir şey değişmedi, lütfen yeniden deneyin.")
	textRestoreUndone = core.T(
		"Gocker was stopped while the data was being put back. The data from before is in place again; please restore once more.",
		"Veriler geri yüklenirken Gocker durduruldu. Önceki veriler yeniden yerinde; lütfen geri yüklemeyi tekrarlayın.")
	textRestoreAgain = core.T(
		"Please restore a backup of it once more.",
		"Lütfen bir yedeğini yeniden geri yükleyin.")
	textNotCopied = core.T(
		"Until then the daily backup leaves this app out, so that no good backup is replaced by a broken one.",
		"O zamana kadar günlük yedekleme bu uygulamayı atlar, böylece sağlam bir yedeğin yerini bozuk biri almaz.")
	textBeforeRestore = core.T(
		"Made by itself before a restore, with the data the app had until then.",
		"Bir geri yüklemeden önce kendiliğinden alındı; uygulamanın o ana kadarki verilerini içerir.")
	textFound = core.T(
		"This file was found in the backups folder.",
		"Bu dosya yedekler klasöründe bulundu.")
	textTwoEngines = core.T(
		"This machine already had apps in Docker, and so had the backup. Gocker keeps working with the containers and data of the panel that was here. The apps from the backup start without their stored data: put it back from their own backups on the Backups page.",
		"Bu makinede zaten Docker'da çalışan uygulamalar vardı, yedekte de var. Gocker buradaki panelin konteynerleri ve verileriyle çalışmaya devam eder. Yedekten gelen uygulamalar saklanan verileri olmadan başlar: verileri Yedekler sayfasında kendi yedeklerinden geri yükleyin.")
	textInternal = core.T(
		"Something went wrong on our side. The details are in Gocker's log.",
		"Bizim tarafımızda bir sorun oldu. Ayrıntılar Gocker günlüğünde.")
)

func errNoSpace(free, need uint64) error {
	return &core.Error{Status: 409, Code: "no_space", Message: core.Tf(
		"There is not enough free space on this machine: %s are free, about %s are needed. Delete old backups or other data first.",
		"Bu makinede yeterli boş alan yok: %s boş, yaklaşık %s gerekiyor. Önce eski yedekleri ya da başka verileri silin.",
		human(free), human(need))}
}

// errTooBig is about one app, so people do not look for the reason elsewhere.
func errTooBig(app string) error {
	return &core.Error{Status: 409, Code: "no_space", Message: core.Tf(
		"%s stores too much for the free space of this machine. While it is backed up its data lies there twice more. Delete something, or get a bigger disk.",
		"%s, bu makinedeki boş alan için fazla veri saklıyor. Yedeklenirken verileri orada iki kez daha yer kaplar. Bir şeyler silin ya da daha büyük bir disk alın.", app)}
}

// errVolumeMissing names the storage that only one side has.
func errVolumeMissing(inApp, inBackup []string) error {
	var what core.Text
	if len(inApp) > 0 {
		what = core.Tf(
			"This backup holds storage that the app does not have: %s. Add storage with that name to the app first, then restore.",
			"Bu yedekte uygulamada olmayan depolama alanı var: %s. Önce uygulamaya bu adla depolama ekleyin, sonra geri yükleyin.", strings.Join(inApp, ", "))
	}
	if len(inBackup) > 0 {
		what = join(what, core.Tf(
			"The app has storage that this backup of another app does not hold: %s. Its old data there would not fit the restored data.",
			"Uygulamada, başka bir uygulamaya ait bu yedekte olmayan depolama alanı var: %s. Oradaki eski veriler geri yüklenen verilerle uyuşmaz.", strings.Join(inBackup, ", ")))
	}
	return core.Conflict("volume_missing", what)
}

// textUploaded tells where a file that somebody sent comes from, as far as the file itself says so.
func textUploaded(m *manifest) core.Text {
	name := []rune(strings.Map(func(r rune) rune {
		if !unicode.IsPrint(r) {
			return -1
		}
		return r
	}, m.App.Name))
	if len(name) > 60 {
		name = append(name[:60], '…')
	}
	at, err := time.Parse(time.RFC3339, m.Time)
	if err != nil || len(name) == 0 {
		return core.T("Uploaded from a file.", "Bir dosyadan yüklendi.")
	}
	return core.Tf("Uploaded from a file: a backup of “%s” from %s.", "Bir dosyadan yüklendi: “%s” uygulamasının %s tarihli yedeği.", string(name), at.Local().Format("2006-01-02 15:04"))
}

// human rounds up to whole units, which read the same in both languages.
func human(n uint64) string {
	units := []string{"MB", "GB", "TB"}
	n = (n + 1<<20 - 1) >> 20
	i := 0
	for n >= 10<<10 && i < len(units)-1 {
		n = (n + 1023) >> 10
		i++
	}
	return fmt.Sprintf("%d %s", n, units[i])
}

// messageOf returns the sentence for people inside err.
func messageOf(err error) core.Text {
	var e *core.Error
	if errors.As(err, &e) {
		return e.Message
	}
	return textInternal
}

func join(a, b core.Text) core.Text {
	return core.Join(" ", a, b)
}

// explain puts a sentence behind the message of an error and keeps its cause for the log.
func explain(err error, more core.Text) error {
	code, status := "backup_failed", 500
	var e *core.Error
	if errors.As(err, &e) {
		code, status = e.Code, e.Status
	}
	return &core.Error{Status: status, Code: code, Message: join(messageOf(err), more), Err: err}
}

func hasCode(err error, code string) bool {
	var e *core.Error
	return errors.As(err, &e) && e.Code == code
}

// damaged turns a read error into errDamaged, unless the reading ended for another reason.
func damaged(ctx context.Context, err error) error {
	if cause := context.Cause(ctx); cause != nil {
		return cause
	}
	var known *core.Error
	var disk *fs.PathError // reading or writing a file failed, which says nothing about its content
	if errors.As(err, &known) || errors.As(err, &disk) {
		return err
	}
	return errDamaged.With(err)
}
