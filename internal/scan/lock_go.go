package scan

import (
	"strings"

	"github.com/boracomet/gocker/internal/lazyre"
)

type goModule struct {
	path, version string
	line          int
}

var goRelease = lazyre.New(`^(?:go)?([0-9]+\.[0-9]+)(\.[0-9]+)?(?:(rc|beta)([0-9]+))?(?:-.*)?$`)

// parseGoMod reads https://go.dev/ref/mod#go-mod-file.
func parseGoMod(l *lockFile) error {
	var needs []goModule
	var language, tool goModule
	replaced, excluded := map[string][]string{}, map[string]bool{}
	block := ""
	err := l.eachLine(func(n int, line string) {
		line, _, _ = strings.Cut(line, "//")
		w := strings.Fields(line)
		if len(w) == 0 {
			return
		}
		if block != "" {
			if w[0] == ")" {
				block = ""
				return
			}
			w = append([]string{block}, w...)
		} else if len(w) == 2 && w[1] == "(" {
			block = w[0]
			return
		}
		for i := range w {
			w[i] = strings.Trim(w[i], "\"`")
		}
		switch {
		case w[0] == "go" && len(w) == 2:
			language = goModule{goStdlib, w[1], n}
		case w[0] == "toolchain" && len(w) == 2:
			tool = goModule{goStdlib, w[1], n}
		case w[0] == "require" && len(w) == 3:
			needs = append(needs, goModule{w[1], w[2], n})
		case w[0] == "exclude" && len(w) == 3:
			excluded[w[1]+"@"+w[2]] = true
		case w[0] == "replace" && len(w) >= 4:
			// old [version] => new [version]; without a version, new is a folder
			from, to := w[1], w[3:]
			if w[2] != "=>" {
				from, to = w[1]+"@"+w[2], w[4:]
			}
			replaced[from] = to
		}
	})
	if v, ok := releasedGo(tool.version); ok {
		l.add(goStdlib, v, tool.line, false)
	} else if v, ok := releasedGo(language.version); ok {
		l.add(goStdlib, v, language.line, false)
	}
	for _, m := range needs {
		if excluded[m.path+"@"+m.version] {
			continue // Go takes another version, and the file does not say which
		}
		to, ok := replaced[m.path+"@"+m.version]
		if !ok {
			to, ok = replaced[m.path]
		}
		if ok {
			if len(to) != 2 {
				continue // our own folder
			}
			m.path, m.version = to[0], to[1]
		}
		l.add(m.path, strings.TrimPrefix(m.version, "v"), m.line, false)
	}
	return err
}

// releasedGo turns "go1.22.5" into "1.22.5". "1.22" names a language version and not a release, so it is not exact.
func releasedGo(v string) (string, bool) {
	m := goRelease.FindStringSubmatch(v)
	if m == nil || m[2] == "" && m[3] == "" {
		return "", false
	}
	if m[2] == "" {
		m[2] = ".0"
	}
	if m[3] != "" {
		return m[1] + m[2] + "-" + m[3] + "." + m[4], true
	}
	return m[1] + m[2], true
}
