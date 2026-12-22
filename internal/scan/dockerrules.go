package scan

import (
	"regexp"
	"strings"

	"github.com/boracomet/gocker/internal/core"
)

var (
	// curl http://… | sh, and the forms sh -c "$(curl http://…)" and bash <(curl http://…)
	pipedShell = regexp.MustCompile(`\b(?:curl|wget)\b[^|\n]*?\bhttp://([^\s"'|;)/:]+)[^|\n]*\|\s*(?:sudo\s+(?:-\S+\s+)*)?(?:env\s+)?(?:/\S*/)?(?:sh|bash|dash|ash|zsh|ksh|python[0-9.]*|perl|ruby|node|php)\b`)
	calledBack = regexp.MustCompile(`\b(?:sh|bash|dash|ash|zsh|ksh|eval|source)\b[^|;\n]*?(?:\$\(|<\(|\x60)\s*(?:curl|wget)\b[^|)\n]*?\bhttp://([^\s"'|;)/:]+)`)
	openToAll  = regexp.MustCompile(`\bchmod\s+(?:-\S+\s+)*(?:0?777|a\+rwx|ugo\+rwx|a=rwx)\b`)
	chmodFlag  = regexp.MustCompile(`--chmod=0?777\b`)
	dropsRoot  = regexp.MustCompile(`\b(?:gosu|su-exec|setpriv)\b`)
	argRef     = regexp.MustCompile(`\$\{([A-Za-z_]\w*)(?::?-([^}]*))?\}|\$([A-Za-z_]\w*)`)
	nextStep   = regexp.MustCompile(`&&|\|\||;|\n`)
	shellOnly  = regexp.MustCompile(`^(?:/\S*/)?(?:sh|bash|dash|ash|zsh|ksh)?(?:\s+-\S+)*$`)
)

type dockerRule struct {
	id                 string
	severity           string
	title, detail, fix core.Text
}

var (
	ruleEnv = dockerRule{"env-secret", High,
		core.T("Password or key in the Dockerfile", "Dockerfile içinde parola ya da anahtar var"),
		core.T("Values set with ENV or ARG stay in the image. Everyone who gets the image or the repository can read them.",
			"ENV ya da ARG ile verilen değerler imajın içinde kalır. İmajı ya da depoyu alan herkes onları okuyabilir."),
		core.T("This value counts as public now. First replace it where it comes from. Then remove the line and enter the new value under Variables in the panel. Deleting the line is not enough, because Git's history still contains it.",
			"Bu değer artık herkese açık sayılır. Önce alındığı yerde yenileyin. Sonra satırı silin ve yeni değeri panelde Değişkenler bölümüne girin. Satırı silmek yetmez, çünkü Git geçmişinde kalmaya devam eder.")}
	rulePipe = dockerRule{"http-shell", High,
		core.T("Program from the internet is run without protection", "İnternetten alınan bir program korumasız çalıştırılıyor"),
		core.T("The Dockerfile downloads commands over http:// and runs them at once. Somebody on the way can change them without anyone noticing.",
			"Dockerfile komutları http:// ile indirip hemen çalıştırıyor. Yol üzerindeki biri, kimse fark etmeden bunları değiştirebilir."),
		core.T("Use the https:// address, or install the program with the package manager of the base image.",
			"https:// adresini kullanın ya da programı temel imajın paket yöneticisiyle kurun.")}
	ruleAdd = dockerRule{"http-add", Medium,
		core.T("File is downloaded without protection", "Bir dosya korumasız indiriliyor"),
		core.T("ADD gets this file over http://. Somebody on the way can change it without anyone noticing.",
			"ADD bu dosyayı http:// ile alıyor. Yol üzerindeki biri, kimse fark etmeden dosyayı değiştirebilir."),
		core.T("Use the https:// address, and add --checksum=sha256:… if you know the file's checksum.",
			"https:// adresini kullanın; dosyanın sağlama toplamını biliyorsanız --checksum=sha256:… ekleyin.")}
	ruleRoot = dockerRule{"root", Low,
		core.T("The app runs as administrator inside its container", "Uygulama kapsayıcının içinde yönetici olarak çalışıyor"),
		core.T("The Dockerfile does not choose a user, or chooses root. If somebody breaks into the app, they can do more damage that way.",
			"Dockerfile bir kullanıcı seçmiyor ya da root'u seçiyor. Biri uygulamaya sızarsa bu yüzden daha çok zarar verebilir."),
		core.T("Create a normal user in the Dockerfile and add a line such as USER app before CMD. Many base images already have one, for example node.",
			"Dockerfile'da normal bir kullanıcı oluşturun ve CMD satırından önce USER app gibi bir satır ekleyin. Birçok temel imajda hazır bir kullanıcı vardır, örneğin node.")}
	ruleTag = dockerRule{"base-version", Low,
		core.T("Base image without a fixed version", "Temel imajın sürümü belirtilmemiş"),
		core.T("Without a version the newest image is taken at every build. The app can then change or break although your code did not.",
			"Sürüm yazılmayınca her derlemede en yeni imaj alınır. Kodunuz değişmediği halde uygulama değişebilir ya da bozulabilir."),
		core.T("Write the version after the name, for example node:22-alpine instead of node or node:latest.",
			"Adın arkasına sürümü yazın; örneğin node ya da node:latest yerine node:22-alpine.")}
	ruleChmod = dockerRule{"chmod-777", Low,
		core.T("Files that everyone may change", "Herkesin değiştirebileceği dosyalar"),
		core.T("chmod 777 lets every program in the container change these files, also the ones that are run.",
			"chmod 777, kapsayıcıdaki her programın bu dosyaları değiştirmesine izin verir; çalıştırılan dosyalar da buna dahildir."),
		core.T("Give only what is needed, for example chmod 755 for programs, or change the owner with COPY --chown.",
			"Yalnızca gerekeni verin; örneğin programlar için chmod 755 kullanın ya da sahibini COPY --chown ile değiştirin.")}
)

// stage is one FROM and what we know about the user at its end.
type stage struct {
	line  int
	image string // "" when it starts from an earlier stage
	user  string // "" = not chosen here or in the stage it starts from
	at    int    // line of that USER
}

// dockerfile checks one Dockerfile. taken holds the lines where a known kind of key was already found.
func (s *scanner) dockerfile(file string, text []byte, taken map[int]bool) {
	add := func(r dockerRule, line int, about string) {
		sev := r.severity
		if isAside(file) {
			sev = lower(sev, 2)
		}
		s.found.add(r.id, about, Finding{Kind: KindDockerfile, Severity: sev, Title: r.title, Detail: r.detail, Fix: r.fix, File: file, Line: line})
	}
	args, stages, names := map[string]string{}, []stage{}, map[string]int{}
	switchesUser := false
	for _, in := range parseDockerfile(string(text)) {
		switch in.cmd {
		case "FROM":
			st, name, plain := parseFrom(in, args, stages, names)
			if plain {
				add(ruleTag, in.line, st.image)
			}
			stages = append(stages, st)
			if name != "" {
				names[name] = len(stages) - 1
			}
		case "ARG", "ENV":
			for _, kv := range assignments(in) {
				if len(stages) == 0 {
					args[kv[0]] = kv[1]
				}
				if secretName(kv[0]) && realSecret(kv[1]) && !taken[in.line] {
					add(ruleEnv, in.line, "")
				}
			}
		case "USER":
			if len(stages) > 0 {
				last := &stages[len(stages)-1]
				last.user, last.at = in.args, in.line
			}
		case "RUN", "ENTRYPOINT", "CMD":
			for _, script := range scripts(in) {
				if runsPlainHTTP(script) {
					add(rulePipe, in.line, "")
				}
				if openToAll.MatchString(script) {
					add(ruleChmod, in.line, "")
				}
				switchesUser = switchesUser || dropsRoot.MatchString(script)
			}
		case "ADD", "COPY":
			if chmodFlag.MatchString(in.args) {
				add(ruleChmod, in.line, "")
			}
			if in.cmd == "ADD" && !strings.Contains(in.args, "--checksum=") {
				for _, w := range splitWords(in.args) {
					if host, ok := strings.CutPrefix(strings.ToLower(w), "http://"); ok && !isLocalHost(host) {
						add(ruleAdd, in.line, "")
						break
					}
				}
			}
		}
	}
	if len(stages) == 0 || switchesUser {
		return
	}
	last := stages[len(stages)-1]
	user, _, _ := strings.Cut(strings.Trim(last.user, `"'`), ":")
	switch {
	case user == "root" || user == "0":
		add(ruleRoot, last.at, "")
	case user == "" && !unprivileged(last.image):
		add(ruleRoot, last.line, "")
	}
}

// runsPlainHTTP finds commands that are downloaded without protection and run at once.
func runsPlainHTTP(script string) bool {
	for _, step := range nextStep.Split(script, -1) {
		for _, re := range []*regexp.Regexp{pipedShell, calledBack} {
			if m := re.FindStringSubmatch(step); m != nil && !isLocalHost(m[1]) {
				return true
			}
		}
	}
	return false
}

// scripts returns the shell commands of an instruction. The text of a heredoc counts only when a shell runs it.
func scripts(in instruction) []string {
	out := []string{in.args}
	if len(in.docs) > 0 {
		rest := strings.TrimSpace(heredoc.ReplaceAllString(" "+in.args, " "))
		if in.cmd == "RUN" && shellOnly.MatchString(rest) {
			for _, d := range in.docs {
				out = append(out, strings.ReplaceAll(d, "\\\n", " "))
			}
		}
	}
	return out
}

// assignments reads "A=1 B=2" and the older "ENV A 1".
func assignments(in instruction) (out [][2]string) {
	words := splitWords(in.args)
	if len(words) == 0 {
		return nil
	}
	if !strings.Contains(words[0], "=") {
		if in.cmd == "ENV" && len(words) > 1 {
			return [][2]string{{words[0], strings.Join(words[1:], " ")}}
		}
		return nil
	}
	for _, w := range words {
		if k, v, ok := strings.Cut(w, "="); ok {
			out = append(out, [2]string{k, v})
		}
	}
	return out
}

// parseFrom reads "FROM [--platform=…] image [AS name]". plain tells that the image has no fixed version.
func parseFrom(in instruction, args map[string]string, stages []stage, names map[string]int) (st stage, name string, plain bool) {
	st.line = in.line
	words := strings.Fields(in.args)
	for len(words) > 0 && strings.HasPrefix(words[0], "--") {
		words = words[1:]
	}
	if len(words) == 0 {
		return st, "", false
	}
	if len(words) >= 3 && strings.EqualFold(words[1], "AS") {
		name = strings.ToLower(words[2])
	}
	image := argRef.ReplaceAllStringFunc(words[0], func(ref string) string {
		m := argRef.FindStringSubmatch(ref)
		if v := args[m[1]+m[3]]; v != "" {
			return v
		}
		if m[2] != "" {
			return m[2]
		}
		return ref
	})
	if i, ok := names[strings.ToLower(image)]; ok {
		st.user, st.at, st.image = stages[i].user, stages[i].at, stages[i].image
		return st, name, false
	}
	st.image = image
	if image == "scratch" || strings.ContainsAny(image, "$@") {
		return st, name, false // chosen while building, or pinned by its checksum
	}
	_, tag, _ := strings.Cut(image[strings.LastIndex(image, "/")+1:], ":")
	return st, name, tag == "" || tag == "latest"
}

// unprivileged: images that bring their own normal user, and ones we know too little about to complain.
func unprivileged(image string) bool {
	return strings.Contains(image, "nonroot") || strings.Contains(image, "unprivileged") || strings.Contains(image, "rootless") ||
		strings.Contains(image, "chainguard") || strings.Contains(image, "$")
}
