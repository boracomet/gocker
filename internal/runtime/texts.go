// Package runtime runs apps: in containers (Docker or Podman) or as plain processes.
package runtime

import (
	"errors"
	"path"
	"strings"
	"unicode"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/lazyre"
)

var (
	errBuildFailed = &core.Error{Status: 409, Code: "build_failed", Message: core.T(
		"The build did not finish. The last lines of the log show what went wrong.",
		"Derleme tamamlanamadı. Neyin ters gittiğini günlüğün son satırlarında görebilirsiniz.")}
	errNeedsBuildKit = &core.Error{Status: 409, Code: "needs_buildkit", Message: core.T(
		"This Dockerfile uses newer features that need Docker's buildx add-on. Install buildx on this machine and publish again.",
		"Bu Dockerfile, Docker'ın buildx eklentisini gerektiren yeni özellikler kullanıyor. Bu makineye buildx kurup yeniden yayınlayın.")}
	errSecretsNeedBuildKit = &core.Error{Status: 409, Code: "secrets_need_buildkit", Message: core.T(
		"This app needs a secret while it is built. Only Docker with its buildx add-on can pass one on without leaving it in the image. Install buildx on this machine and publish again, or turn off “While building too” in the app's variables.",
		"Bu uygulama hazırlanırken gizli bir değere ihtiyaç duyuyor. Bunu imajda iz bırakmadan yalnızca buildx eklentisi olan Docker yapabilir. Bu makineye buildx kurup yeniden yayınlayın ya da uygulamanın değişkenlerinde “Hazırlanırken de” seçeneğini kapatın.")}
	errArtifactMissing = core.Conflict("artifact_missing", core.T(
		"This version is no longer stored on this machine. Publish the app again.",
		"Bu sürüm artık bu makinede yok. Uygulamayı yeniden yayınlayın."))
	errArtifactInUse = core.Conflict("artifact_in_use", core.T(
		"This version is still in use, so it was not deleted.",
		"Bu sürüm hâlâ kullanılıyor, bu yüzden silinmedi."))
	errVolumeInUse = core.Conflict("volume_in_use", core.T(
		"This storage is still in use. Stop the app first.",
		"Bu depolama alanı hâlâ kullanılıyor. Önce uygulamayı durdurun."))
	errStartFailed = &core.Error{Status: 409, Code: "start_failed", Message: core.T(
		"The app could not be started. Check its start command and settings, then publish again.",
		"Uygulama başlatılamadı. Başlatma komutunu ve ayarlarını kontrol edip yeniden yayınlayın.")}
	errCommandMissing = &core.Error{Status: 409, Code: "command_not_found", Message: core.T(
		"The start command was not found inside the app. Check the start command in the app's settings.",
		"Başlatma komutu uygulamanın içinde bulunamadı. Uygulamanın ayarlarındaki başlatma komutunu kontrol edin.")}
	errNoShell = &core.Error{Status: 409, Code: "no_shell", Message: core.T(
		"This version has no shell inside, so no command can run in it before it starts. Empty the field “Command before a new version”.",
		"Bu sürümün içinde komut çalıştıracak bir kabuk (shell) yok, bu yüzden başlamadan önce içinde komut çalıştırılamaz. “Yeni sürümden önceki komut” alanını boşaltın.")}
	errBadImage = core.Bad("image", "bad_image", core.T(
		"This is not a valid image name. Use a name like nginx:1.29 or ghcr.io/owner/app:1.0.",
		"Bu geçerli bir imaj adı değil. nginx:1.29 ya da ghcr.io/sahip/uygulama:1.0 gibi bir ad yazın."))
	errImageReserved = core.Bad("image", "image_reserved", core.T(
		"This name stands for images that Gocker builds itself for its apps. Please choose another image.",
		"Bu ad, Gocker'ın uygulamalar için kendisinin hazırladığı imajlara ayrılmıştır. Lütfen başka bir imaj seçin."))
	errImageMissing = core.Bad("image", "image_not_found", core.T(
		"We could not find this image. Check the name and the version. If it is a private one, an administrator adds its registry under Settings → Private images first.",
		"Bu imajı bulamadık. Adını ve sürümünü kontrol edin. Özel bir imajsa bir yönetici önce deposunu Ayarlar → Özel imajlar bölümüne ekler."))
	errImagePlatform = core.Bad("image", "image_wrong_platform", core.T(
		"This image is not made for this machine's processor. Choose another version of it.",
		"Bu imaj bu makinenin işlemcisi için hazırlanmamış. Başka bir sürümünü seçin."))
	errPullLimit = &core.Error{Status: 503, Code: "registry_limit", Message: core.T(
		"The image registry does not allow more downloads right now. Try again in an hour. With a sign-in for it under Settings → Private images, more is usually allowed.",
		"İmaj deposu şu anda daha fazla indirmeye izin vermiyor. Bir saat sonra tekrar deneyin. Ayarlar → Özel imajlar bölümüne bu deponun hesabını eklerseniz genellikle daha fazlasına izin verilir.")}
	errPullFailed = &core.Error{Status: 503, Code: "pull_failed", Message: core.T(
		"The image could not be downloaded. Check this machine's internet connection and try again.",
		"İmaj indirilemedi. Bu makinenin internet bağlantısını kontrol edip tekrar deneyin.")}
	errNeedsContainers = core.Bad("driver", "needs_containers", core.T(
		"Ready-made images need Docker or Podman. Install one of them, or publish an app from a repository.",
		"Hazır imajlar için Docker ya da Podman gerekir. Birini kurun ya da bir depodan uygulama yayınlayın."))
	errStaticMissing = &core.Error{Status: 409, Code: "pages_missing", Message: core.T(
		"The build finished, but the folder with the web pages is not there. Check the build command.",
		"Derleme bitti ama web sayfalarının klasörü ortada yok. Derleme komutunu kontrol edin.")}
	errBadVolume = core.Bad("volumes", "bad_volume", core.T(
		"The storage settings are not valid. Use a simple name like data and a full path like /data.",
		"Depolama ayarları geçerli değil. data gibi basit bir ad ve /data gibi tam bir yol yazın."))
	errForeignVolume = core.Conflict("volume_foreign", core.T(
		"There is already storage with this name that belongs to another Gocker panel or program, so it was not touched.",
		"Bu adla başka bir Gocker paneline ya da programa ait bir depolama alanı zaten var, bu yüzden ona dokunulmadı."))
	errVolumeFailed = &core.Error{Status: 500, Code: "volume_failed", Message: core.T(
		"The stored data could not be copied. Check that this machine has enough free disk space and try again.",
		"Kayıtlı veriler kopyalanamadı. Bu makinede yeterli boş disk alanı olduğunu kontrol edip tekrar deneyin.")}
	errBadEnv = core.Bad("env", "bad_variable", core.T(
		"A variable's name is not valid. Use letters, digits and _ only, and do not start with a digit.",
		"Bir değişkenin adı geçerli değil. Yalnızca harf, rakam ve _ kullanın; rakamla başlamayın."))
	errPanelFile = core.Unavailable("docker_state_damaged", core.T(
		"Gocker cannot read the file it knows its containers by (docker.json in the data folder). Restore that file from a backup.",
		"Gocker, konteynerlerini tanıdığı dosyayı (veri klasöründeki docker.json) okuyamıyor. Bu dosyayı bir yedekten geri yükleyin."))
	errBadArchive = core.Bad("", "bad_archive", core.T(
		"This backup file is damaged or is not a storage backup. The stored data was not changed.",
		"Bu yedek dosyası bozuk ya da bir depolama yedeği değil. Kayıtlı veriler değiştirilmedi."))
)

// Everything that ends up in a name, a label or a path is checked against these, wherever it came from.
var (
	idPattern     = lazyre.New(`^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$`)
	slugPattern   = lazyre.New(`^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$`)
	volumePattern = lazyre.New(`^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$`)
	envPattern    = lazyre.New(`^[A-Za-z_][A-Za-z0-9_.-]{0,127}$`)
)

var errInvalidSpec = errors.New("the app, deployment or limits are not valid")

const (
	defaultTail = 200
	maxTail     = 10000
)

func tailOf(o core.LogOptions) int {
	if o.New {
		return 0
	}
	if o.Tail <= 0 {
		return defaultTail
	}
	return min(o.Tail, maxTail)
}

// checkSpec validates what both drivers need to start an app.
func checkSpec(s core.InstanceSpec) error {
	if !idPattern.MatchString(s.App.ID) || !idPattern.MatchString(s.DeploymentID) || !slugPattern.MatchString(s.App.Slug) ||
		s.App.Port < 0 || s.App.Port > 65535 || s.App.MemoryMB < 0 || s.App.CPUMilli < 0 {
		return errStartFailed.With(errInvalidSpec)
	}
	for _, e := range s.Env {
		if !envPattern.MatchString(e.Key) {
			return errBadEnv
		}
	}
	seen := map[string]bool{}
	for _, v := range s.Volumes {
		if !volumePattern.MatchString(v.Name) || !validMount(v.Path) || seen["n:"+v.Name] || seen["p:"+v.Path] {
			return errBadVolume
		}
		seen["n:"+v.Name], seen["p:"+v.Path] = true, true
	}
	for _, f := range s.Folders {
		if !validMount(f.Path) || seen["p:"+f.Path] || f.Real == "" || f.ServerID != s.App.ServerID {
			return errBadVolume
		}
		seen["p:"+f.Path] = true
	}
	for _, f := range s.Files {
		if !goodConfig(f.Path) || s.App.Driver == core.DriverProcess && f.Path[0] == '/' {
			return errStartFailed.With(errInvalidSpec)
		}
	}
	return nil
}

// validMount checks where storage appears inside a container. System folders would break the container.
func validMount(p string) bool {
	if len(p) < 2 || len(p) > 255 || p != path.Clean(p) || p[0] != '/' || strings.ContainsFunc(p, func(r rune) bool { return unicode.IsControl(r) || r == ':' || r == '\\' || r == ',' }) {
		return false
	}
	top, _, _ := strings.Cut(p[1:], "/")
	switch top {
	case "proc", "sys", "dev":
		return false
	}
	switch p {
	case "/etc", "/bin", "/sbin", "/lib", "/lib64", "/usr", "/usr/bin", "/usr/lib":
		return false
	}
	return true
}
