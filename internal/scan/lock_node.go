package scan

import (
	"strings"

	"github.com/boracomet/gocker/internal/lazyre"
)

// yamlLine splits the simple YAML these tools write into depth, key and value.
func yamlLine(line string) (depth int, key, value string, ok bool) {
	text := strings.TrimLeft(line, " ")
	if text == "" || text[0] == '#' {
		return 0, "", "", false
	}
	depth = len(line) - len(text)
	text = strings.TrimSpace(text)
	if q := text[0]; q == '"' || q == '\'' {
		end := strings.IndexByte(text[1:], q)
		if end < 0 {
			return 0, "", "", false
		}
		key, text = text[1:1+end], text[2+end:]
		value, ok = strings.CutPrefix(text, ":")
	} else if key, value, ok = strings.Cut(text, ": "); !ok {
		key, ok = strings.CutSuffix(text, ":")
	}
	return depth, key, strings.Trim(strings.TrimSpace(value), `'"`), ok
}

var pnpmMajor = lazyre.New(`^[0-9]+`)

// parsePNPM reads pnpm-lock.yaml. Up to version 6 a package says itself that it is only for development;
// since version 9 that follows from who needs whom.
func parsePNPM(l *lockFile) error {
	type entry struct {
		name, version string
		line          int
		dev           bool
	}
	var (
		list                  []entry
		g                     = graph{needs: map[string][]string{}}
		major, section, group string
		at                    string // snapshot or dependency we are in
		inPackage             bool
	)
	err := l.eachLine(func(n int, line string) {
		depth, key, value, ok := yamlLine(line)
		if !ok {
			return
		}
		if depth == 0 {
			section, group, at = key, "", ""
			if key == "lockfileVersion" {
				major = pnpmMajor.FindString(value)
			}
			return
		}
		switch section {
		case "packages":
			if depth == 2 {
				name, version := pnpmName(key, major)
				if inPackage = version != ""; inPackage {
					list = append(list, entry{name, version, n, false})
				}
			} else if depth == 4 && key == "dev" && inPackage {
				list[len(list)-1].dev = value == "true"
			}
		case "importers": // the projects of the repository and what they ask for
			switch depth {
			case 4:
				group = key
			case 6:
				at = key
			case 8:
				if key == "version" && (group == "dependencies" || group == "optionalDependencies") {
					g.roots = appendTarget(g.roots, at, value)
				}
			}
		case "snapshots":
			switch depth {
			case 2:
				at, group = key, ""
				g.needs[at] = []string{}
			case 4:
				group = key
			case 6:
				if group == "dependencies" || group == "optionalDependencies" {
					g.needs[at] = appendTarget(g.needs[at], key, value)
				}
			}
		}
	})
	used, sure := g.used()
	inUse := map[string]bool{}
	for k := range used {
		base, _, _ := strings.Cut(k, "(")
		inUse[base] = true
	}
	for _, e := range list {
		l.add(e.name, e.version, e.line, e.dev || sure && !inUse[e.name+"@"+e.version])
	}
	return err
}

// appendTarget adds the snapshot a dependency points at: "1.2.3(react@18.0.0)", or "other@1.2.3" under another name.
func appendTarget(list []string, name, version string) []string {
	if strings.HasPrefix(version, "link:") {
		return list // another project of the same repository
	}
	base, _, _ := strings.Cut(version, "(")
	if strings.LastIndex(base, "@") > 0 {
		return append(list, version)
	}
	return append(list, name+"@"+version)
}

// pnpmName reads "/name/1.2.3_peer@4" (up to 5), "/name@1.2.3(peer@4)" (6) and "name@1.2.3" (9).
func pnpmName(key, major string) (name, version string) {
	key = strings.TrimPrefix(key, "/")
	if len(major) == 1 && major <= "5" {
		i := strings.LastIndex(key, "/")
		if i < 1 {
			return "", ""
		}
		version, _, _ = strings.Cut(key[i+1:], "_")
		return key[:i], version
	}
	key, _, _ = strings.Cut(key, "(")
	return splitAt(key)
}

// parseYarn reads yarn.lock, both the first format and the YAML of newer versions.
func parseYarn(l *lockFile) error {
	var asked, version, resolution string
	start := 0
	flush := func() {
		if start == 0 {
			return
		}
		name := ""
		if resolution != "" {
			// "name@npm:1.2.3"; patched packages keep the version they started from
			at := strings.Index(resolution[1:], "@") + 1
			if at > 0 && (strings.HasPrefix(resolution[at:], "@npm:") || strings.HasPrefix(resolution[at:], "@patch:")) {
				name = resolution[:at]
			}
		} else {
			name = yarnName(asked)
		}
		l.add(name, version, start, false)
	}
	err := l.eachLine(func(n int, line string) {
		if line == "" || line[0] == '#' {
			return
		}
		if line[0] != ' ' {
			flush()
			asked, version, resolution, start = strings.TrimSuffix(strings.TrimSpace(line), ":"), "", "", n
			if asked == "__metadata" {
				start = 0
			}
			return
		}
		if len(line) < 3 || line[2] == ' ' {
			return // deeper than the fields we want
		}
		key, value, _ := strings.Cut(strings.TrimSpace(line), " ")
		value = strings.Trim(value, `"`)
		switch strings.TrimSuffix(key, ":") {
		case "version":
			version = value
		case "resolution":
			resolution = value
		}
	})
	flush()
	return err
}

// yarnName reads `"@scope/name@^1.0.0", "@scope/name@^1.2.0"`.
func yarnName(asked string) string {
	first, _, _ := strings.Cut(asked, ",")
	first = strings.Trim(strings.TrimSpace(first), `"`)
	if len(first) < 2 {
		return ""
	}
	i := strings.Index(first[1:], "@") + 1
	if i == 0 {
		return ""
	}
	name, wanted := first[:i], first[i+1:]
	if alias, ok := strings.CutPrefix(wanted, "npm:"); ok {
		if real, _ := splitAt(alias); real != "" && (real[0] == '@' || !strings.ContainsAny(real[:1], "^~<>=0123456789*")) {
			return real
		}
		return name
	}
	if strings.ContainsAny(wanted, ":/") {
		return "" // a folder, an address or a Git repository
	}
	return name
}
