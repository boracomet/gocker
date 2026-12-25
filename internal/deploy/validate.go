package deploy

import (
	"context"
	"net/url"
	"path"
	"runtime"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/boracomet/gocker/internal/compose"
	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/lazyre"
)

const (
	maxName     = 60
	maxPath     = 200
	maxCommand  = 1000
	maxEnv      = 200
	maxEnvValue = 32 << 10
	maxVolumes  = 20
	minMemoryMB = 64
	minCPUMilli = 50
)

var (
	envKey     = lazyre.New(`^[A-Za-z_][A-Za-z0-9_]{0,127}$`)
	volumeName = lazyre.New(`^[a-z0-9][a-z0-9_-]{0,31}$`)
	commitSHA  = lazyre.New(`^(?:[0-9a-f]{40}|[0-9a-f]{64})$`) // whole: a short one cannot be checked out

	// imageRef follows the grammar of the OCI distribution specification: [host[:port]/]path[:tag][@digest].
	imageRef = lazyre.New(`^(?:(?:[a-zA-Z0-9](?:[a-zA-Z0-9-]*[a-zA-Z0-9])?(?:\.[a-zA-Z0-9](?:[a-zA-Z0-9-]*[a-zA-Z0-9])?)*(?::[0-9]{1,5})?)/)?` +
		`[a-z0-9]+(?:(?:\.|_|__|-+)[a-z0-9]+)*(?:/[a-z0-9]+(?:(?:\.|_|__|-+)[a-z0-9]+)*)*` +
		`(?::[A-Za-z0-9_][A-Za-z0-9_.-]{0,127})?(?:@sha256:[0-9a-f]{64})?$`)
)

// checkApp cleans and checks everything a person can set on an app.
func checkApp(a *core.App) error {
	a.Name = strings.TrimSpace(a.Name)
	if n := utf8.RuneCountInString(a.Name); n == 0 || n > maxName || hasControl(a.Name) {
		return core.Bad("name", "bad_name", core.Tf("Please give the app a name of 1 to %d characters.", "Lütfen uygulamaya 1 ile %d karakter arasında bir ad verin.", maxName))
	}
	if a.Driver == core.DriverCompose {
		if err := checkCompose(a); err != nil {
			return err
		}
		return checkPort(a)
	}
	if a.HasCode() {
		if err := checkCode(a); err != nil {
			return err
		}
	} else if a.Image = strings.TrimSpace(a.Image); len(a.Image) > 255 || !imageRef.MatchString(a.Image) {
		return core.Bad("image", "bad_image", core.T(
			"This does not look like an image name. Write it like nginx:1.29 or ghcr.io/owner/app:1.0.",
			"Bu bir imaj adına benzemiyor. nginx:1.29 ya da ghcr.io/sahip/uygulama:1.0 gibi yazın."))
	}
	if !a.HasCode() && builtHere(a.Image) {
		return core.Bad("image", "image_reserved", core.T(
			"This name stands for images that Gocker builds itself for its apps. Please choose another image.",
			"Bu ad, Gocker'ın uygulamalar için kendisinin hazırladığı imajlara ayrılmıştır. Lütfen başka bir imaj seçin."))
	}
	for _, f := range []struct {
		name string
		cmd  *string
	}{{"buildCmd", &a.BuildCmd}, {"runCmd", &a.RunCmd}, {"beforeCmd", &a.BeforeCmd}} {
		*f.cmd = strings.TrimSpace(*f.cmd)
		if len(*f.cmd) > maxCommand || hasControl(*f.cmd) || !utf8.ValidString(*f.cmd) {
			return core.Bad(f.name, "bad_command", core.Tf(
				"A command must be one line of at most %d characters. Join several commands with &&.",
				"Komut tek satır ve en fazla %d karakter olmalı. Birden çok komutu && ile birleştirin.", maxCommand))
		}
	}
	return checkPort(a)
}

// builtHere recognises names an engine finds among the images built on this machine: gocker/<app>, however it is
// spelled, and sha256:<id>. With one of them somebody could run, and read, an app they have no right to.
func builtHere(image string) bool {
	image = strings.ToLower(image)
	for _, registry := range []string{"docker.io/", "index.docker.io/", "localhost/"} {
		image = strings.TrimPrefix(image, registry)
	}
	return strings.HasPrefix(image, "gocker/") || image == "sha256" || strings.HasPrefix(image, "sha256:") || strings.HasPrefix(image, "sha256@")
}

func checkPort(a *core.App) error {
	if a.Port < 0 || a.Port > 65535 {
		return core.Bad("port", "bad_port", core.T("A port is a number between 1 and 65535.", "Port 1 ile 65535 arasında bir sayıdır."))
	}
	if a.Web && a.Port == 0 {
		return core.Bad("port", "missing_port", core.T(
			"Which port does the app listen on? Often it is 3000, 8000 or 8080.",
			"Uygulama hangi portu dinliyor? Çoğu zaman 3000, 8000 ya da 8080'dir."))
	}
	if a.HealthPath == "" {
		return nil
	}
	u, err := url.ParseRequestURI(a.HealthPath)
	if err != nil || !strings.HasPrefix(a.HealthPath, "/") || strings.HasPrefix(a.HealthPath, "//") || u.Host != "" ||
		len(a.HealthPath) > maxPath || strings.ContainsAny(a.HealthPath, " #\\") || hasControl(a.HealthPath) {
		return core.Bad("healthPath", "bad_health_path", core.T(
			"The health check address must start with a slash, for example /health.",
			"Sağlık kontrolü adresi eğik çizgiyle başlamalı, örneğin /health."))
	}
	return nil
}

// checkCompose checks an app of several containers. What its file may ask for is looked at when it is built.
func checkCompose(a *core.App) error {
	a.BuildMethod, a.Dockerfile, a.BuildCmd, a.RunCmd, a.BeforeCmd, a.Image, a.MemoryMB, a.CPUMilli = "", "", "", "", "", "", 0, 0
	c := &a.Compose
	if a.HasCode() {
		if err := checkFolder(a); err != nil {
			return err
		}
		var ok bool
		if c.File, ok = insideRepo(c.File); !ok {
			return core.Bad("composeFile", "bad_compose_file", core.T(
				"The compose file must be inside the repository, for example deploy/compose.yaml.",
				"Compose dosyası deponun içinde olmalı, örneğin deploy/compose.yaml."))
		}
	} else {
		a.RepoID, a.Branch, a.TagPattern, a.RootDir, a.AutoDeploy, c.File = "", "", "", "", false, ""
	}
	switch c.Service = strings.TrimSpace(c.Service); {
	case c.Service == "":
		a.Port, a.Web = 0, false
	case !compose.ServiceName.MatchString(c.Service):
		return core.Bad("composeService", "bad_service", core.Tf("“%s” cannot be the name of a service.", "“%s” bir servis adı olamaz.", cut(c.Service, 40)))
	}
	return nil
}

// checkFolder checks where in the code the app lies.
func checkFolder(a *core.App) error {
	if a.Source != core.SourceGit {
		a.RepoID, a.Branch, a.TagPattern, a.AutoDeploy, a.Watch = "", "", "", false, ""
	} else if !validBranch(a.Branch) {
		return core.Bad("branch", "bad_branch", core.T(
			"This is not a valid branch name. Often it is main.",
			"Bu geçerli bir dal adı değil. Çoğu zaman main olur."))
	}
	a.TagPattern = strings.TrimSpace(a.TagPattern)
	if p := strings.ReplaceAll(a.TagPattern, "*", "0"); p != "" && (!validBranch(p) || strings.Contains(a.TagPattern, "**")) {
		return core.Bad("tagPattern", "bad_tag_pattern", core.T(
			"Write how the tags look, with a star for the part that changes, for example v*.",
			"Etiketlerin nasıl göründüğünü yazın; değişen kısım için yıldız koyun, örneğin v*."))
	}
	var ok bool
	if a.RootDir, ok = insideRepo(a.RootDir); !ok {
		return core.Bad("rootDir", "bad_folder", core.T(
			"The folder must be inside the repository, for example apps/web.",
			"Klasör deponun içinde olmalı, örneğin apps/web."))
	}
	return checkWatch(a)
}

const maxWatch = 20

// checkWatch checks what else in the repository the app is built from.
func checkWatch(a *core.App) error {
	list := []string{}
	for _, p := range a.Watch.List() {
		p, ok := insideRepo(p)
		if !ok || strings.ContainsAny(p, "*?") {
			return core.Bad("watch", "bad_watch", core.T(
				"Write folders or files inside the repository, for example packages/shared. Patterns with * are not known here; a folder counts with everything in it.",
				"Deponun içindeki klasörleri ya da dosyaları yazın, örneğin packages/shared. * içeren kalıplar burada geçmez; bir klasör, içindeki her şeyle birlikte sayılır."))
		}
		if p != "" && !slices.Contains(list, p) {
			list = append(list, p)
		}
	}
	if len(list) > maxWatch {
		return core.Bad("watch", "too_many_watched", core.Tf("At most %d folders or files fit here. Name a folder above them instead.", "Buraya en fazla %d klasör ya da dosya yazılabilir. Onların yerine bir üst klasörü yazın.", maxWatch))
	}
	slices.Sort(list)
	a.Watch = watchList(list)
	return nil
}

func watchList(list []string) core.Tags { return core.Tags(strings.Join(list, ",")) }

func checkCode(a *core.App) error {
	if err := checkFolder(a); err != nil {
		return err
	}
	var ok bool
	if a.Dockerfile, ok = insideRepo(a.Dockerfile); !ok {
		return core.Bad("dockerfile", "bad_dockerfile", core.T(
			"The Dockerfile must be inside the repository, for example docker/Dockerfile.",
			"Dockerfile deponun içinde olmalı, örneğin docker/Dockerfile."))
	}
	switch {
	case a.BuildMethod == "" && a.Driver == core.DriverProcess:
		a.BuildMethod = core.BuildCommand
	case a.BuildMethod == "":
		a.BuildMethod = core.BuildAuto
	}
	fits := a.BuildMethod == core.BuildAuto || a.BuildMethod == core.BuildDockerfile
	if a.Driver == core.DriverProcess {
		fits = a.BuildMethod == core.BuildCommand
	}
	if !fits {
		return core.Bad("buildMethod", "bad_build_method", core.T(
			"This way of building does not fit this kind of app.",
			"Bu hazırlama yöntemi bu tür uygulamaya uymuyor."))
	}
	if a.BuildMethod == core.BuildDockerfile && a.Dockerfile == "" {
		a.Dockerfile = "Dockerfile"
	}
	return nil
}

// validBranch follows the rules of git-check-ref-format.
func validBranch(b string) bool {
	if b == "" || len(b) > maxPath || !utf8.ValidString(b) || hasControl(b) || b == "@" ||
		strings.ContainsAny(b, " ~^:?*[\\") || strings.Contains(b, "..") || strings.Contains(b, "@{") ||
		strings.HasPrefix(b, "-") || strings.HasSuffix(b, ".") {
		return false
	}
	for part := range strings.SplitSeq(b, "/") {
		if part == "" || strings.HasPrefix(part, ".") || strings.HasSuffix(part, ".lock") {
			return false
		}
	}
	return true
}

// insideRepo cleans a path that must stay inside the checked-out repository on every operating system.
func insideRepo(p string) (string, bool) {
	p = strings.TrimSpace(p)
	if p == "" {
		return "", true
	}
	if len(p) > maxPath || !utf8.ValidString(p) || hasControl(p) || strings.ContainsAny(p, "\\:") || strings.HasPrefix(p, "/") || strings.HasPrefix(p, "-") {
		return "", false
	}
	for part := range strings.SplitSeq(p, "/") {
		if part == ".." || strings.EqualFold(part, ".git") {
			return "", false
		}
	}
	if p = path.Clean(p); p == "." {
		p = ""
	}
	return p, true
}

// checkLimits compares the limits with this machine.
func (s *Service) checkLimits(a core.App) error {
	if a.Driver == core.DriverProcess && (a.MemoryMB != 0 || a.CPUMilli != 0) {
		return core.Bad("memoryMb", "limits_need_container", core.T(
			"Limits only work for apps in a container. Write 0 for memory and processor, or run this app with Docker.",
			"Sınırlar yalnızca konteynerde çalışan uygulamalarda geçerlidir. Bellek ve işlemci için 0 yazın ya da bu uygulamayı Docker ile çalıştırın."))
	}
	total, cores := int(s.memTotal>>20), runtime.NumCPU()
	if a.ServerID != "" && (a.MemoryMB != 0 || a.CPUMilli != 0) {
		total, cores = 0, 1024 // when it does not answer: its engine lowers what is too much
		ctx, cancel := context.WithTimeout(s.base, 5*time.Second)
		defer cancel()
		if m, ok := s.o.Drivers.Get(a.Place()).(mover); ok {
			if is, err := m.Machine(ctx); err == nil && is.Memory > 0 && is.Cores > 0 {
				total, cores = int(is.Memory>>20), is.Cores
			}
		}
	}
	if a.MemoryMB != 0 && (a.MemoryMB < minMemoryMB || (total > 0 && a.MemoryMB > total)) {
		if total > 0 {
			return core.Bad("memoryMb", "bad_memory", core.Tf(
				"The memory limit must be between %d MB and the %d MB its machine has, or 0 for no limit.",
				"Bellek sınırı %d MB ile çalıştığı makinedeki %d MB arasında olmalı; sınır istemiyorsanız 0 yazın.", minMemoryMB, total))
		}
		return core.Bad("memoryMb", "bad_memory", core.Tf("The memory limit must be at least %d MB, or 0 for no limit.",
			"Bellek sınırı en az %d MB olmalı; sınır istemiyorsanız 0 yazın.", minMemoryMB))
	}
	if a.CPUMilli != 0 && (a.CPUMilli < minCPUMilli || a.CPUMilli > cores*1000) {
		return core.Bad("cpuMilli", "bad_cpu", core.Tf(
			"The processor limit must be between %d and %d (1000 is one core), or 0 for no limit.",
			"İşlemci sınırı %d ile %d arasında olmalı (1000 bir çekirdektir); sınır istemiyorsanız 0 yazın.", minCPUMilli, cores*1000))
	}
	return nil
}

func checkEnv(env []core.EnvVar) error {
	if len(env) > maxEnv {
		return core.Bad("env", "too_many_variables", core.Tf("An app can have at most %d variables.", "Bir uygulamanın en fazla %d değişkeni olabilir.", maxEnv))
	}
	seen := map[string]bool{}
	for _, v := range env {
		switch {
		case !envKey.MatchString(v.Key):
			return core.Bad("env", "bad_variable_name", core.Tf(
				"%q cannot be the name of a variable. Use letters, digits and _, and do not start with a digit.",
				"%q bir değişken adı olamaz. Harf, rakam ve _ kullanın, rakamla başlamayın.", cut(v.Key, 40)))
		case seen[v.Key]:
			return core.Bad("env", "double_variable", core.Tf("The variable %s is there twice.", "%s değişkeni iki kez yazılmış.", v.Key))
		case len(v.Value) > maxEnvValue:
			return core.Bad("env", "variable_too_long", core.Tf("The value of %s is too long. At most %d KB fit.", "%s değişkeninin değeri çok uzun. En fazla %d KB olabilir.", v.Key, maxEnvValue>>10))
		case strings.ContainsRune(v.Value, 0) || !utf8.ValidString(v.Value):
			return core.Bad("env", "bad_variable_value", core.Tf("The value of %s holds characters a variable cannot have.", "%s değişkeninin değerinde kullanılamayan karakterler var.", v.Key))
		}
		seen[v.Key] = true
	}
	return nil
}

const (
	maxTags   = 10
	maxTagLen = 30
)

var tagRule = lazyre.New(`^[\p{L}\p{N}][\p{L}\p{N} ._/:+-]*$`)

// checkTags sorts them and leaves out doubles, whatever their case.
func checkTags(list []string) (core.Tags, error) {
	out := []string{}
	for _, t := range list {
		t = strings.Join(strings.Fields(t), " ")
		if t == "" || slices.ContainsFunc(out, func(o string) bool { return strings.EqualFold(o, t) }) {
			continue
		}
		if utf8.RuneCountInString(t) > maxTagLen || !tagRule.MatchString(t) {
			return "", core.Bad("tags", "bad_tag", core.Tf("%q cannot be a tag. Use at most %d letters, digits, spaces and - _ . / : +", "%q bir etiket olamaz. En fazla %d harf, rakam, boşluk ve - _ . / : + kullanın.", cut(t, 40), maxTagLen))
		}
		out = append(out, t)
	}
	if len(out) > maxTags {
		return "", core.Bad("tags", "too_many_tags", core.Tf("An app can have at most %d tags.", "Bir uygulamanın en fazla %d etiketi olabilir.", maxTags))
	}
	slices.SortFunc(out, func(a, b string) int { return strings.Compare(strings.ToLower(a), strings.ToLower(b)) })
	return core.Tags(strings.Join(out, ",")), nil
}

// systemFolders hold the container's own files; storage on top of them breaks it.
var systemFolders = map[string]bool{
	"/": true, "/etc": true, "/bin": true, "/sbin": true, "/lib": true, "/lib64": true, "/usr": true, "/usr/bin": true, "/usr/sbin": true,
	"/usr/lib": true, "/usr/local": true, "/usr/local/bin": true, "/usr/local/lib": true, "/boot": true, "/run": true, "/var": true, "/var/run": true,
}

func checkVolumes(vols []core.Volume) error {
	if len(vols) > maxVolumes {
		return core.Bad("volumes", "too_many_volumes", core.Tf("An app can have at most %d storage folders.", "Bir uygulamanın en fazla %d depolama klasörü olabilir.", maxVolumes))
	}
	names, paths := map[string]bool{}, map[string]bool{}
	for i := range vols {
		v := &vols[i]
		if !volumeName.MatchString(v.Name) {
			return core.Bad("volumes", "bad_volume_name", core.T(
				"Give each storage folder a short name with lower-case letters, digits and dashes, for example data.",
				"Her depolama klasörüne küçük harf, rakam ve tireden oluşan kısa bir ad verin, örneğin data."))
		}
		if len(v.Path) > maxPath || !strings.HasPrefix(v.Path, "/") || !utf8.ValidString(v.Path) || hasControl(v.Path) || strings.ContainsAny(v.Path, `\:,"`) || climbs(v.Path) {
			return core.Bad("volumes", "bad_volume_path", core.T(
				"The place of a storage folder must be a full path inside the app, for example /data.",
				"Depolama klasörünün yeri uygulamanın içinde tam bir yol olmalı, örneğin /data."))
		}
		v.Path = path.Clean(v.Path)
		if systemFolders[v.Path] || below(v.Path, "/proc") || below(v.Path, "/sys") || below(v.Path, "/dev") {
			return core.Bad("volumes", "system_folder", core.Tf(
				"%s belongs to the system, so nothing can be stored there. Choose a folder such as /data.",
				"%s sisteme ait bir klasördür, orada veri saklanamaz. /data gibi bir klasör seçin.", v.Path))
		}
		if names[v.Name] || paths[v.Path] {
			return core.Bad("volumes", "double_volume", core.T("Two storage folders have the same name or place.", "İki depolama klasörünün adı ya da yeri aynı."))
		}
		names[v.Name], paths[v.Path] = true, true
	}
	return nil
}

// checkCodeFolder refuses to keep a folder that holds the code Gocker put there: the first version would stay for good. In an image with a Dockerfile of its own it may be anywhere.
func checkCodeFolder(a core.App, vols []core.Volume) error {
	if !a.HasCode() || a.Driver != core.DriverDocker || a.BuildMethod == core.BuildDockerfile {
		return nil
	}
	code := path.Join("/app", a.RootDir)
	for _, v := range vols {
		if below(code, v.Path) {
			return core.Bad("volumes", "code_folder", core.Tf(
				"%s holds the code of the app. If it stayed, new code would never arrive. Choose a folder for the data alone, such as /data.",
				"%s uygulamanın kodunu tutar. Saklanırsa yeni kod hiç ulaşmaz. Yalnızca veriler için bir klasör seçin, örneğin /data.", v.Path))
		}
	}
	return nil
}

func climbs(p string) bool {
	for part := range strings.SplitSeq(p, "/") {
		if part == ".." {
			return true
		}
	}
	return false
}

func below(p, dir string) bool { return p == dir || strings.HasPrefix(p, dir+"/") }

func hasControl(s string) bool { return strings.ContainsFunc(s, unicode.IsControl) }
