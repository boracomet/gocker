package scan

import (
	"path"
	"strings"

	"github.com/boracomet/gocker/internal/lazyre"
)

var (
	pinned   = lazyre.New(`^([A-Za-z0-9][A-Za-z0-9._-]*)\s*(?:\[[^\]]*\])?\s*===?\s*([^\s;,#*]+)\s*(?:$|[;#]|--|\\)`)
	anyNeed  = lazyre.New(`^[A-Za-z0-9][A-Za-z0-9._-]*\s*(?:\[[^\]]*\])?\s*(?:$|[<>=!~;#@,(])`)
	devNamed = lazyre.New(`(?i)(?:^|[._-])(?:dev|develop|development|test|tests|testing|lint|docs|doc|ci|typing)(?:[._-]|$)`)
)

// parseRequirements reads pip's requirements files. Only "name==version" says exactly what is installed.
func parseRequirements(l *lockFile) error {
	dev := devNamed.MatchString(path.Base(l.name))
	more := false
	return l.eachLine(func(n int, line string) {
		line = strings.TrimSpace(line)
		cont := more
		more = strings.HasSuffix(line, `\`)
		if cont || line == "" || line[0] == '#' || line[0] == '-' {
			return // hashes on the following lines, comments and options
		}
		if m := pinned.FindStringSubmatch(line); m != nil {
			l.add(m[1], m[2], n, dev)
		} else if anyNeed.MatchString(line) && !strings.Contains(line, "://") {
			l.loose++
		}
	})
}

// tomlPackage is a [[package]] of the lock files Poetry, uv and Cargo write.
type tomlPackage struct {
	line                    int
	name, version, category string
	groups                  string
	source                  string // "" = the usual registry, otherwise how it is described
	needs                   []string
}

var tomlName = lazyre.New(`\bname = "([^"]+)"`)

// tomlPackages reads the small part of TOML that these tools write. fn gets every finished package.
func (l *lockFile) tomlPackages(fn func(tomlPackage)) error {
	var p *tomlPackage
	table, inNeeds := "", false
	done := func() {
		if p != nil {
			fn(*p)
			p = nil
		}
	}
	err := l.eachLine(func(n int, line string) {
		line = strings.TrimSpace(line)
		switch {
		case line == "" || line[0] == '#':
			return
		case line == "[[package]]":
			done()
			p, table, inNeeds = &tomlPackage{line: n}, "package", false
			return
		case line[0] == '[' && strings.HasSuffix(line, "]") && !inNeeds:
			table = strings.Trim(line, "[]")
			if !strings.HasPrefix(table, "package.") {
				done()
			}
			return
		}
		if p == nil {
			return
		}
		if inNeeds {
			if line[0] == ']' {
				inNeeds = false
			} else {
				p.need(line)
			}
			return
		}
		key, value, ok := strings.Cut(line, " = ")
		if !ok {
			return
		}
		text := strings.Trim(value, `"`)
		switch {
		case table == "package" && key == "name":
			p.name = text
		case table == "package" && key == "version":
			p.version = text
		case table == "package" && key == "category":
			p.category = text
		case table == "package" && key == "groups":
			p.groups = value
		case table == "package" && key == "source":
			p.source = text
		case table == "package.source" && key == "type":
			p.source = text
		case (table == "package" && key == "dependencies" || table == "package.optional-dependencies") && value[0] == '[':
			for _, item := range strings.SplitAfter(value, "}") {
				p.need(item)
			}
			inNeeds = !strings.HasSuffix(value, "]")
		}
	})
	done()
	return err
}

func (p *tomlPackage) need(item string) {
	if m := tomlName.FindStringSubmatch(item); m != nil {
		p.needs = append(p.needs, m[1])
	}
}

func parsePoetry(l *lockFile) error {
	return l.tomlPackages(func(p tomlPackage) {
		if p.source == "" || p.source == "legacy" { // legacy: another package index
			l.add(p.name, p.version, p.line, p.category == "dev" || p.groups != "" && !strings.Contains(p.groups, `"main"`))
		}
	})
}

// parseUV reads uv.lock. The project itself is in the list too, with what it needs outside of development.
func parseUV(l *lockFile) error {
	var list []tomlPackage
	g := graph{needs: map[string][]string{}}
	err := l.tomlPackages(func(p tomlPackage) {
		g.needs[p.name] = append(g.needs[p.name], p.needs...)
		if strings.HasPrefix(p.source, "{ registry") {
			list = append(list, p)
		} else if strings.HasPrefix(p.source, "{ virtual") || strings.HasPrefix(p.source, "{ editable") {
			g.roots = append(g.roots, p.name)
		}
	})
	used, sure := g.used()
	for _, p := range list {
		l.add(p.name, p.version, p.line, sure && !used[p.name])
	}
	return err
}

func parseCargo(l *lockFile) error {
	return l.tomlPackages(func(p tomlPackage) {
		if strings.Contains(p.source, "crates.io") { // others are our own folders or Git repositories
			l.add(p.name, p.version, p.line, false)
		}
	})
}
