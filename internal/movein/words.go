package movein

import (
	"fmt"
	"math"
	"net/url"
	"path"
	"slices"
	"strconv"
	"strings"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/lazyre"
)

var envKey = lazyre.New(`^[A-Za-z_][A-Za-z0-9_]{0,127}$`)

// private recognises variables whose value should not be shown again.
func private(key, value string) bool {
	key = strings.ToUpper(key)
	for _, w := range []string{"PASS", "SECRET", "TOKEN", "PRIVATE", "CREDENTIAL", "_KEY", "APIKEY", "SALT", "PWD", "DSN"} {
		if strings.Contains(key, w) && !strings.Contains(key, "PUBLIC") {
			return true
		}
	}
	u, err := url.Parse(value)
	if err != nil || u.User == nil {
		return false
	}
	_, ok := u.User.Password()
	return ok
}

// setEnv keeps the variables that can have a place here and says which cannot.
func (i *Item) setEnv(all []core.EnvVar) {
	var odd, builder []string
	seen := map[string]int{}
	for _, v := range all {
		switch at, twice := seen[v.Key]; {
		case strings.HasPrefix(v.Key, "NIXPACKS_") || strings.HasPrefix(v.Key, "RAILPACK_") || strings.HasPrefix(v.Key, "COOLIFY_"):
			if !strings.HasPrefix(v.Key, "COOLIFY_") {
				builder = append(builder, v.Key)
			}
		case !envKey.MatchString(v.Key) || strings.ContainsRune(v.Value, 0):
			odd = append(odd, v.Key)
		case twice:
			i.Env[at] = v
		default:
			seen[v.Key] = len(i.Env)
			i.Env = append(i.Env, v)
		}
	}
	if len(odd) > 0 {
		i.note(core.Tf("These variables have names that do not work here and stay behind: %s.", "Şu değişkenlerin adları burada kullanılamıyor, gelmezler: %s.", some(odd)))
	}
	if len(builder) > 0 {
		i.note(core.Tf("Gocker builds in its own way. These settings of the old builder stay behind: %s.", "Gocker kendi yöntemiyle hazırlar. Eski hazırlayıcının şu ayarları gelmez: %s.", some(builder)))
	}
}

func some(names []string) string {
	if len(names) > 6 {
		return strings.Join(names[:6], ", ") + " …"
	}
	return strings.Join(names, ", ")
}

// parseEnv reads variables as people type them, one in a line. A value in quotes may go over several lines.
func parseEnv(s string) (out []core.EnvVar) {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	for s != "" {
		var line string
		line, s, _ = strings.Cut(s, "\n")
		key, value, ok := strings.Cut(strings.TrimPrefix(strings.TrimSpace(line), "export "), "=")
		if key = strings.TrimSpace(key); !ok || key == "" || strings.HasPrefix(key, "#") {
			continue
		}
		value = strings.TrimSpace(value)
		if value != "" && strings.ContainsRune("\"'`", rune(value[0])) {
			quote, all := value[0], value[1:]
			end := closing(all, quote)
			for rest := s; end < 0 && rest != ""; {
				var next string
				next, rest, _ = strings.Cut(rest, "\n")
				all += "\n" + next
				if end = closing(all, quote); end >= 0 {
					s = rest
				}
			}
			if end >= 0 {
				if value = all[:end]; quote == '"' {
					value = strings.NewReplacer(`\n`, "\n", `\r`, "\r", `\"`, `"`, `\\`, `\`).Replace(value)
				}
				out = append(out, core.EnvVar{Key: key, Value: value, Secret: private(key, value)})
				continue
			}
		}
		if at := strings.Index(value, " #"); at >= 0 {
			value = strings.TrimSpace(value[:at])
		}
		out = append(out, core.EnvVar{Key: key, Value: value, Secret: private(key, value)})
	}
	return out
}

func closing(s string, quote byte) int {
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && quote == '"' {
			i++
		} else if s[i] == quote {
			return i
		}
	}
	return -1
}

// memory turns a limit such as 512m, 1.5g or a number of bytes into megabytes.
func memory(s string) int {
	n, unit := number(s)
	switch strings.ToLower(strings.TrimSuffix(strings.TrimSuffix(strings.ToLower(unit), "b"), "i")) {
	case "g":
		n *= 1024
	case "m":
	case "k":
		n /= 1024
	case "":
		n /= 1 << 20
	default:
		return 0
	}
	if n <= 0 || n > 1<<30 {
		return 0
	}
	return max(int(math.Round(n)), 64)
}

// cores turns a limit such as 0.5, or billionths of a core, into thousandths.
func cores(s string) int {
	n, unit := number(s)
	if n >= 1e6 {
		n /= 1e9
	}
	if unit != "" || n <= 0 || n > 1024 {
		return 0
	}
	return max(int(math.Round(n*1000)), 50)
}

func number(s string) (float64, string) {
	s = strings.TrimSpace(s)
	end := strings.IndexFunc(s, func(r rune) bool { return (r < '0' || r > '9') && r != '.' })
	if end < 0 {
		end = len(s)
	}
	n, _ := strconv.ParseFloat(s[:end], 64)
	return n, strings.TrimSpace(s[end:])
}

// inside makes a folder or file of the repository out of a path that begins with a slash.
func inside(p string) string {
	if p = strings.TrimPrefix(path.Clean("/"+strings.TrimSpace(p)), "/"); p == "." {
		return ""
	}
	return p
}

// firstPort takes the first of a list such as 3000,8080 or 8080:3000.
func firstPort(s string) int {
	s, _, _ = strings.Cut(s, ",")
	if i := strings.LastIndex(s, ":"); i >= 0 {
		s = s[i+1:]
	}
	n, _ := strconv.Atoi(strings.TrimSpace(s))
	if n < 1 || n > 65535 {
		return 0
	}
	return n
}

// borrowed names belong to the old panel or carry the address of its machine.
var borrowed = lazyre.New(`(?i)(^|\.)(sslip\.io|nip\.io|traefik\.me|coolify\.io|localhost)$`)

// addDomains reads names such as https://a.example.com,https://b.example.com:3000/path. A port is the one inside the container.
func (i *Item) addDomains(list, service string) {
	for _, raw := range strings.Split(list, ",") {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			continue
		}
		if !strings.Contains(raw, "://") {
			raw = "https://" + raw
		}
		u, err := url.Parse(raw)
		if err != nil {
			continue
		}
		port, _ := strconv.Atoi(u.Port())
		i.addDomain(u.Hostname(), u.Path, service, port, u.Scheme == "https")
	}
}

func (i *Item) addDomain(host, path, service string, port int, secure bool) {
	host = strings.ToLower(strings.TrimSuffix(strings.TrimSpace(host), "."))
	if host == "" {
		return
	}
	i.App.Web = true
	if i.Kind == KindCompose && i.App.Compose.Service == "" {
		i.App.Compose.Service = service
	}
	if i.App.Port == 0 && (i.Kind != KindCompose || service == i.App.Compose.Service) {
		i.App.Port = port
	}
	if borrowed.MatchString(host) {
		return
	}
	if path != "" && path != "/" {
		i.note(core.Tf("%s led here only for the path %s. For now the whole name leads to the app. To change that, give the name to the other app and add it here again together with the path, under Addresses.",
			"%s yalnızca %s yolu için buraya geliyordu. Şimdilik adın tamamı uygulamaya gelir. Değiştirmek için adı öteki uygulamaya verin, sonra burada Adresler sayfasından yoluyla birlikte yeniden ekleyin.", host, path))
	}
	if slices.ContainsFunc(i.Domains, func(d core.Domain) bool { return d.Host == host }) {
		return
	}
	d := core.Domain{Host: host, HTTPS: secure}
	if i.Kind == KindCompose {
		d.Service, d.Port = service, port
	}
	i.Domains = append(i.Domains, d)
}

// addVolume gives a folder of the container storage. from is the folder of the old machine, "" for storage of the engine.
func (i *Item) addVolume(name, from, to string) {
	to = strings.TrimSpace(to)
	if !strings.HasPrefix(to, "/") || path.Clean(to) == "/" {
		return
	}
	if strings.HasSuffix(to, "docker.sock") {
		i.note(noteDocker)
		return
	}
	if to = path.Clean(to); slices.ContainsFunc(i.Volumes, func(v core.Volume) bool { return v.Path == to }) {
		return
	}
	i.Volumes = append(i.Volumes, core.Volume{Name: i.volumeName(name, to), Path: to})
	if from != "" {
		i.note(noteFolder(to, from))
	}
}

var notPlain = lazyre.New(`[^a-z0-9]+`)

func (i *Item) volumeName(name, to string) string {
	// Panels put a random part of their own in front or behind. The folder says more.
	base := strings.Trim(notPlain.ReplaceAllString(strings.ToLower(path.Base(to)), "-"), "-")
	if base == "" {
		base = strings.Trim(notPlain.ReplaceAllString(strings.ToLower(name), "-"), "-")
	}
	if base == "" {
		base = "data"
	}
	base = strings.TrimRight(base[:min(len(base), 28)], "-")
	for n := 1; ; n++ {
		try := base
		if n > 1 {
			try = fmt.Sprintf("%s-%d", base, n)
		}
		if !slices.ContainsFunc(i.Volumes, func(v core.Volume) bool { return v.Name == try }) {
			return try
		}
	}
}

// Words that both panels need.
var (
	noteData = core.T(
		"Its data stays in the old panel for now. Bring it along before you publish the apps that use it.",
		"Verileri şimdilik eski panelde kalır. Onu kullanan uygulamaları yayınlamadan önce verileri de taşıyın.")
	noteFiles = core.T(
		"Its stored files stay on the old machine for now. Copy them here before people use the app.",
		"Depoladığı dosyalar şimdilik eski makinede kalır. İnsanlar uygulamayı kullanmadan önce buraya kopyalayın.")
	noteProject = core.T(
		"Whatever its containers stored stays on the old machine, and Gocker has no commands for it. Copy it yourself before people use the app here.",
		"Konteynerlerinin depoladığı her şey eski makinede kalır ve Gocker bunlar için komut vermez. İnsanlar uygulamayı burada kullanmadan önce bunları kendiniz kopyalayın.")
	noteHidden = core.T(
		"This key may not read passwords, so they would be missing here. Make a key that may: in Coolify with the permission read:sensitive.",
		"Bu anahtarın parolaları okuma izni yok, bu yüzden burada eksik kalırlardı. Okuyabilen bir anahtar oluşturun: Coolify'da read:sensitive iznini verin.")
	notePassword = core.T(
		"Its password uses characters that do not work here, or could not be read. It gets a new one.",
		"Parolasında burada kullanılamayan karakterler var ya da parola okunamadı. Yeni bir tane alır.")
	noteCache = core.T(
		"What it holds stays in the old panel. It begins empty here, which is fine for a cache.",
		"İçindekiler eski panelde kalır. Burada boş başlar, önbellek için bu sorun olmaz.")
	noteLogin = core.T(
		"Visitors had to give a password. Set that again under Addresses → Who can open it.",
		"Ziyaretçilerden parola isteniyordu. Bunu Adresler → Kim açabilir bölümünden yeniden ayarlayın.")
	notePorts = core.T(
		"Ports it opened directly on the old machine stay closed here.",
		"Eski makinede doğrudan açtığı portlar burada kapalı kalır.")
	noteRegistry = core.T(
		"Its image needs a sign-in. Add that under Settings → Private images before you publish it.",
		"İmajı için giriş gerekiyor. Yayınlamadan önce bunu Ayarlar → Özel imajlar bölümüne ekleyin.")
	noteStatic = core.T(
		"It was a site of plain pages. Check the result after the first publishing.",
		"Düz sayfalardan oluşan bir siteydi. İlk yayından sonra sonuca bakın.")
	noteMade = core.T(
		"The old panel made some of its files. They stay behind: add them under Files before you publish it.",
		"Bazı dosyalarını eski panel oluşturmuş. Onlar gelmez: yayınlamadan önce Dosyalar bölümünden ekleyin.")
	noteDocker = core.T(
		"It could steer Docker itself on the old machine. An app here cannot.",
		"Eski makinede Docker'ın kendisini yönetebiliyordu. Buradaki bir uygulama bunu yapamaz.")
	blockedTyped = core.T(
		"Its Dockerfile was typed into the old panel. Put it into a folder or a repository and make a new app from that.",
		"Dockerfile'ı eski panele yazılmış. Onu bir klasöre ya da depoya koyup oradan yeni bir uygulama açın.")
	blockedSent = core.T(
		"Its code was sent to the old panel as a file. Make a new app here from the same folder.",
		"Kodu eski panele dosya olarak gönderilmiş. Aynı klasörden burada yeni bir uygulama açın.")
	blockedNoSource = core.T(
		"The old panel does not say where its code comes from.",
		"Eski panel, kodunun nereden geldiğini söylemiyor.")
)

func noteFolder(to, from string) core.Text {
	return core.Tf("%s was the folder %s of the old machine. Here it is storage of its own.", "%s, eski makinedeki %s klasörüydü. Burada kendi depolaması olur.", to, from)
}

func noteOpen(names []string) core.Text {
	return core.Tf("These variables point to values we could not find. Fill them in: %s.", "Şu değişkenler bulamadığımız değerlere işaret ediyor. Onları doldurun: %s.", some(names))
}

func blockedEngine(name string) core.Text {
	return core.Tf("Gocker has no ready-made %s. Make an app from its image instead.", "Gocker'da hazır %s yok. Bunun yerine imajından bir uygulama açın.", name)
}
