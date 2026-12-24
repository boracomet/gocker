package scan

import (
	"bufio"
	"io"
	"path"
	"slices"
	"strings"

	"github.com/boracomet/gocker/internal/lazyre"
)

// The names osv.dev uses, https://ossf.github.io/osv-schema/#defined-ecosystems.
const (
	ecoGo       = "Go"
	ecoNPM      = "npm"
	ecoPyPI     = "PyPI"
	ecoCrates   = "crates.io"
	ecoComposer = "Packagist"
	ecoRuby     = "RubyGems"
	ecoNuGet    = "NuGet"

	goStdlib = "stdlib"
)

// pkg is one package in one lock file. The short names keep the stored report small.
type pkg struct {
	Eco     string `json:"e"`
	Name    string `json:"n"`
	Version string `json:"v"`
	File    string `json:"f"`
	Line    int    `json:"l,omitempty"`
	Dev     bool   `json:"d,omitempty"` // only used while developing or testing
}

type pkgID struct{ eco, name, version string }

func (p pkg) id() pkgID { return pkgID{p.Eco, p.Name, p.Version} }

// pkgSet holds at most max distinct packages.
type pkgSet struct {
	max  int
	full bool
	list []pkg
	ids  map[pkgID]bool
	at   map[pkg]int // file and package, without line and dev
}

func newPkgSet(most int) *pkgSet { return &pkgSet{max: most, ids: map[pkgID]bool{}, at: map[pkg]int{}} }

func (s *pkgSet) add(p pkg) {
	place := pkg{Eco: p.Eco, Name: p.Name, Version: p.Version, File: p.File}
	if i, ok := s.at[place]; ok {
		s.list[i].Dev = s.list[i].Dev && p.Dev
		return
	}
	// The same packages in many files of one repository must not add up without end either.
	if !s.ids[p.id()] && len(s.ids) >= s.max || len(s.list) >= 4*s.max {
		s.full = true
		return
	}
	s.ids[p.id()] = true
	s.at[place] = len(s.list)
	s.list = append(s.list, p)
}

// lockFile is what a parser gets: the text and where to put what it finds.
type lockFile struct {
	r     io.Reader
	name  string
	add   func(name, version string, line int, dev bool)
	loose int // packages without an exact version
}

type lockFormat struct {
	is    func(base string) bool
	eco   string
	parse func(*lockFile) error
}

func named(names ...string) func(string) bool {
	return func(base string) bool { return slices.Contains(names, base) }
}

var lockFormats = []lockFormat{
	{named("go.mod"), ecoGo, parseGoMod},
	{named("package-lock.json", "npm-shrinkwrap.json"), ecoNPM, parseNPM},
	{named("pnpm-lock.yaml"), ecoNPM, parsePNPM},
	{named("yarn.lock"), ecoNPM, parseYarn},
	{lazyre.New(`^(?:requirements|constraints)[\w.-]*\.txt$|^[\w.-]+[._-]requirements\.txt$`).MatchString, ecoPyPI, parseRequirements},
	{named("poetry.lock"), ecoPyPI, parsePoetry},
	{named("uv.lock"), ecoPyPI, parseUV},
	{named("cargo.lock"), ecoCrates, parseCargo},
	{named("composer.lock"), ecoComposer, parseComposer},
	{named("gemfile.lock", "gems.locked"), ecoRuby, parseGemfile},
	{named("packages.lock.json"), ecoNuGet, parseNuGet},
}

func lockFormatOf(name string) *lockFormat {
	base := strings.ToLower(path.Base(name))
	if strings.HasSuffix(base, ".txt") && strings.ToLower(path.Base(path.Dir(name))) == "requirements" {
		base = "requirements-" + base // requirements/base.txt
	}
	for i := range lockFormats {
		if lockFormats[i].is(base) {
			return &lockFormats[i]
		}
	}
	return nil
}

var (
	goodName    = lazyre.New(`^[@A-Za-z0-9_][A-Za-z0-9@._~/+-]{0,213}$`)
	goodVersion = lazyre.New(`^v?[0-9][0-9A-Za-z.+_!~-]{0,99}$`)
	pyDivider   = lazyre.New(`[-_.]+`)
)

// packages reads one lock file. shown is its name in the report.
func (s *scanner) packages(f *lockFormat, shown string, r io.Reader) {
	aside := isAside(shown)
	in := &lockFile{r: r, name: shown, add: func(name, version string, line int, dev bool) {
		// Whatever is not plainly a name and a version from a registry is not worth asking about.
		if !goodName.MatchString(name) || !goodVersion.MatchString(version) {
			return
		}
		if f.eco == ecoPyPI {
			name = strings.ToLower(pyDivider.ReplaceAllString(name, "-")) // PEP 503
		}
		s.pkgs.add(pkg{f.eco, name, version, shown, line, dev || aside})
	}}
	if err := f.parse(in); err != nil {
		s.broken = append(s.broken, shown)
	}
	s.loose += in.loose
}

// eachLine calls fn with every line, numbered from 1.
func (l *lockFile) eachLine(fn func(n int, line string)) error {
	sc := bufio.NewScanner(l.r)
	sc.Buffer(make([]byte, 0, 64<<10), 1<<20)
	n := 0
	for sc.Scan() {
		n++
		line := sc.Text()
		if n == 1 {
			line = strings.TrimPrefix(line, "\ufeff")
		}
		fn(n, line)
	}
	return sc.Err()
}

// graph finds out which packages are only there for development, in formats that list who needs whom.
type graph struct {
	needs map[string][]string
	roots []string
}

// used returns everything the roots need. ok is false when the file does not say enough to be sure.
func (g *graph) used() (all map[string]bool, ok bool) {
	if len(g.roots) == 0 {
		return nil, false
	}
	all = map[string]bool{}
	queue := slices.Clone(g.roots)
	for len(queue) > 0 {
		at := queue[len(queue)-1]
		queue = queue[:len(queue)-1]
		if all[at] {
			continue
		}
		next, known := g.needs[at]
		if !known {
			return nil, false
		}
		all[at] = true
		queue = append(queue, next...)
	}
	return all, true
}
