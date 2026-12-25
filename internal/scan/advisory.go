package scan

import (
	"cmp"
	"slices"
	"strings"

	"github.com/boracomet/gocker/internal/core"
)

// osvEntry is the part of https://ossf.github.io/osv-schema/ we read.
type osvEntry struct {
	ID        string        `json:"id"`
	Aliases   []string      `json:"aliases"`
	Upstream  []string      `json:"upstream"` // of an entry of a system: the problems it is about
	Withdrawn string        `json:"withdrawn"`
	Summary   string        `json:"summary"`
	Details   string        `json:"details"`
	Severity  []osvSeverity `json:"severity"`
	Affected  []struct {
		Package  osvPackage    `json:"package"`
		Severity []osvSeverity `json:"severity"`
		Ranges   []struct {
			Type   string              `json:"type"`
			Events []map[string]string `json:"events"`
		} `json:"ranges"`
		Specific struct {
			Informational any `json:"informational"` // RustSec: not a vulnerability but e.g. "unmaintained"
		} `json:"database_specific"`
		System struct {
			Urgency any `json:"urgency"` // Debian: "unimportant" when it is a hole on paper only
		} `json:"ecosystem_specific"`
	} `json:"affected"`
	Specific struct {
		Severity any `json:"severity"`
	} `json:"database_specific"`
}

type osvSeverity struct {
	Type  string `json:"type"`
	Score string `json:"score"`
}

// advisory is an entry without everything we do not need, so many fit into memory.
type advisory struct {
	id        string
	names     []string // id and aliases
	about     []string // the CVE numbers an entry of a system stands for
	modified  string
	withdrawn bool
	summary   string
	severity  string // "" = the entry does not say
	rated     bool   // severity is the database's own word and not worked out from a score
	affected  []affected
}

type affected struct {
	eco, name string
	ranges    [][]event
}

type event struct{ kind, version string }

const maxAffected = 500 // packages kept of one entry

func (v *osvEntry) shorten(modified string) *advisory {
	a := &advisory{id: v.ID, modified: modified, withdrawn: v.Withdrawn != "", names: []string{v.ID}, summary: clean(v.Summary, 300)}
	for _, n := range v.Aliases {
		if vulnID.MatchString(n) && len(a.names) < 50 {
			a.names = append(a.names, n)
		}
	}
	for _, n := range v.Upstream {
		if strings.HasPrefix(n, "CVE-") && vulnID.MatchString(n) && len(a.about) < 200 {
			a.about = append(a.about, n)
		}
	}
	if len(a.about) == 1 { // the same problem has an entry for each system; people know it by this number
		a.names = append(a.names, a.about[0])
	}
	if a.summary == "" {
		for line := range strings.Lines(v.Details) {
			if a.summary = clean(strings.Trim(line, "# \r\n"), 300); a.summary != "" {
				break
			}
		}
	}
	scores, notice, onPaper := v.Severity, len(v.Affected) > 0, len(v.Affected) > 0
	for _, x := range v.Affected {
		scores = append(scores, x.Severity...)
		s, _ := x.Specific.Informational.(string)
		notice = notice && s != ""
		urgency, _ := x.System.Urgency.(string)
		onPaper = onPaper && urgency == "unimportant"
		if len(a.affected) == maxAffected {
			continue
		}
		eco := x.Package.Ecosystem
		if systemOrder(eco) != nil {
			eco = strings.TrimSuffix(eco, ubuntuLong) // each release has a fix of its own
		} else {
			eco, _, _ = strings.Cut(eco, ":")
		}
		one := affected{eco: eco, name: x.Package.Name}
		for _, r := range x.Ranges {
			if r.Type != "SEMVER" && r.Type != "ECOSYSTEM" {
				continue
			}
			var events []event
			for _, e := range r.Events {
				for kind, version := range e {
					events = append(events, event{kind, version})
				}
			}
			one.ranges = append(one.ranges, events)
		}
		a.affected = append(a.affected, one)
	}
	word, _ := v.Specific.Severity.(string)
	if word == "" {
		word = systemWord(v)
	}
	switch {
	case strings.HasPrefix(v.ID, harmful):
		a.severity, a.rated = Critical, true
	case strings.EqualFold(word, "MODERATE"):
		a.severity, a.rated = Medium, true
	case slices.Contains(severities, strings.ToLower(word)):
		a.severity, a.rated = strings.ToLower(word), true
	case notice, onPaper:
		a.severity, a.rated = Low, true
	default:
		best := -1.0
		for _, s := range scores {
			if x, ok := cvssBase(s.Score); ok && s.Type == "CVSS_V3" {
				best = max(best, x)
			}
		}
		if best >= 0 {
			a.severity = severityOfScore(best)
		}
	}
	return a
}

// systemWord is what the makers of a system say about how serious a problem is there: Ubuntu in a severity of its own
// kind, Red Hat's relatives in front of the title. "" when they say nothing.
func systemWord(v *osvEntry) string {
	if len(v.Affected) == 0 || systemOrder(v.Affected[0].Package.Ecosystem) == nil {
		return ""
	}
	word, _, _ := strings.Cut(v.Summary, ":")
	for _, s := range v.Severity {
		if s.Type == "Ubuntu" {
			word = s.Score
		}
	}
	switch strings.ToLower(word) {
	case "important":
		return High
	case "negligible":
		return Low
	case "moderate", Critical, High, Medium, Low:
		return word
	}
	return ""
}

// fixedIn is the smallest version after the used one in which this problem is gone, or "".
func (a *advisory) fixedIn(p pkgID) string {
	var ranges [][]event
	for _, x := range a.affected {
		if x.eco == p.eco && samePackage(p.eco, x.name, p.name) {
			ranges = append(ranges, x.ranges...)
		}
	}
	at := p.version
	for range len(ranges) + 1 { // the fix of one range can lie inside another one
		next, affected := "", false
		for _, r := range ranges {
			in, ok := inRange(p.eco, at, r)
			if !ok {
				return ""
			}
			affected = affected || in
			for _, e := range r {
				if d, ok := compareVersions(p.eco, e.version, at); !in || e.kind != "fixed" || !ok || d <= 0 {
					continue
				}
				if d, _ := compareVersions(p.eco, e.version, next); next == "" || d < 0 {
					next = e.version
				}
			}
		}
		if !affected && at != p.version {
			return at
		}
		if next == "" {
			return ""
		}
		at = next
	}
	return ""
}

func samePackage(eco, a, b string) bool {
	switch eco {
	case ecoPyPI:
		return strings.EqualFold(pyDivider.ReplaceAllString(a, "-"), b)
	case ecoNuGet, ecoComposer:
		return strings.EqualFold(a, b)
	}
	return a == b
}

// inRange follows the evaluation in the OSV schema. ok is false when a version cannot be compared.
func inRange(eco, version string, events []event) (in, ok bool) {
	ok = true
	sorted := slices.Clone(events)
	slices.SortStableFunc(sorted, func(a, b event) int {
		if a.version == b.version {
			return cmp.Compare(b.kind, a.kind) // introduced before fixed
		}
		if a.version == "0" {
			return -1
		}
		if b.version == "0" {
			return 1
		}
		d, sure := compareVersions(eco, a.version, b.version)
		ok = ok && sure
		return d
	})
	for _, e := range sorted {
		if e.kind == "limit" {
			continue // only for Git ranges
		}
		d := 1
		if e.version != "0" {
			var sure bool
			d, sure = compareVersions(eco, version, e.version)
			ok = ok && sure
		}
		switch {
		case e.kind == "introduced" && d >= 0:
			in = true
		case e.kind == "fixed" && d >= 0, e.kind == "last_affected" && d > 0:
			in = false
		}
	}
	return in, ok
}

// groups joins entries that describe the same problem under different numbers.
func groups(list []*advisory) [][]*advisory {
	var out [][]*advisory
	var names []map[string]bool
	for _, a := range list {
		group, all := []*advisory{a}, map[string]bool{}
		for _, n := range a.names {
			all[n] = true
		}
		for i := 0; i < len(out); {
			if !slices.ContainsFunc(a.names, func(n string) bool { return names[i][n] }) {
				i++
				continue
			}
			group = append(group, out[i]...)
			for n := range names[i] {
				all[n] = true
			}
			out, names = slices.Delete(out, i, i+1), slices.Delete(names, i, i+1)
		}
		out, names = append(out, group), append(names, all)
	}
	return out
}

// harmful marks entries about packages that were made to do harm.
const harmful = "MAL-"

// rank prefers GitHub's numbers: they exist from the first day, so a finding keeps its key when others are added.
func rank(id string) int {
	for i, p := range []string{harmful, "GHSA-", "CVE-"} {
		if strings.HasPrefix(id, p) {
			return i
		}
	}
	return 3
}

func byRank(a, b string) int { return cmp.Or(cmp.Compare(rank(a), rank(b)), cmp.Compare(a, b)) }

// findings turns the answers into one finding per file, package and problem.
func (a answers) findings(pkgs []pkg) []Finding {
	type spot struct{ file, eco, name, problem string }
	at := map[spot]int{}
	var out []Finding
	for _, p := range pkgs {
		for _, g := range groups(a.vulns[p.id()]) {
			f, problem := packageFinding(p, g)
			// npm can install two versions of one package. They share the finding, as they share its key.
			where := spot{p.File, p.Eco, p.Name, problem}
			if i, twice := at[where]; twice {
				old := &out[i]
				old.Version = addVersion(old.Version, f.Version)
				if old.FixedIn == "" || f.FixedIn == "" {
					old.FixedIn = ""
				} else {
					old.FixedIn = addVersion(old.FixedIn, f.FixedIn)
				}
				if slices.Index(severities, f.Severity) < slices.Index(severities, old.Severity) {
					old.Severity, old.Detail = f.Severity, f.Detail
				}
				old.describe(p)
				continue
			}
			if len(out) == maxHeld {
				return out
			}
			at[where] = len(out)
			out = append(out, f)
		}
	}
	return out
}

func addVersion(list, v string) string {
	if slices.Contains(strings.Split(list, ", "), v) {
		return list
	}
	return list + ", " + v
}

// worst is the highest severity in the group: of those the databases chose themselves, or of the others.
func worst(g []*advisory, rated bool) string {
	for _, s := range severities {
		if slices.ContainsFunc(g, func(a *advisory) bool { return a.rated == rated && a.severity == s }) {
			return s
		}
	}
	return ""
}

func packageFinding(p pkg, g []*advisory) (f Finding, problem string) {
	slices.SortFunc(g, func(a, b *advisory) int { return byRank(a.id, b.id) })
	problem = g[0].id
	severity := cmp.Or(worst(g, true), worst(g, false), Medium)
	summary, fixed := "", ""
	for _, a := range g {
		for _, n := range a.names {
			if byRank(n, problem) < 0 {
				problem = n
			}
		}
		summary = cmp.Or(summary, a.summary)
		fixed = cmp.Or(fixed, a.fixedIn(p.id()))
	}
	detail := core.T("The database of known problems gives no short description.", "Bilinen sorunlar veritabanında kısa bir açıklama yok.")
	if summary != "" {
		detail = core.Tf("From the database of known problems: %s", "Bilinen sorunlar veritabanından (İngilizce): %s", summary)
	}
	if p.Dev {
		severity = lower(severity, 1)
		detail = join(core.T("Only used while developing or testing, so it is less urgent.", "Yalnızca geliştirme ya da test sırasında kullanılıyor, bu yüzden daha az acil."), detail)
	}
	f = Finding{
		Key: findingKey(KindPackage, p.Eco, p.File, p.Name+"\x00"+problem), Kind: KindPackage, Severity: severity, Detail: detail,
		File: p.File, Line: p.Line, Package: p.Name, Version: p.Version, FixedIn: fixed,
		Advisory: problem, Link: "https://osv.dev/vulnerability/" + g[0].id,
	}
	f.describe(p)
	return f, problem
}

// describe writes title and fix from the versions.
func (f *Finding) describe(p pkg) {
	if strings.HasPrefix(f.Advisory, harmful) {
		f.Title = core.Tf("%s is a harmful package", "%s zararlı bir paket", f.Package)
		f.Fix = core.T(
			"Remove this package at once and scan again. Then replace every password and key that the app and the computers that installed it could read.",
			"Bu paketi hemen kaldırın ve yeniden tarayın. Sonra uygulamanın ve paketin kurulduğu bilgisayarların okuyabildiği her parolayı ve anahtarı yenileyin.")
		return
	}
	if p.Eco == ecoGo && p.Name == goStdlib {
		f.Title = core.Tf("Go %s has a known security hole", "Go %s sürümünde bilinen bir güvenlik açığı var", f.Version)
		f.Fix = core.T("Raise the version in the go line of go.mod to a newer release, then publish again.",
			"go.mod dosyasındaki go satırında daha yeni bir sürüm yazın, sonra yeniden yayına alın.")
		if f.FixedIn != "" {
			f.Fix = core.Tf("Raise the version in the go line of go.mod to %s or newer, then publish again. If your Dockerfile builds with a newer Go already, you are safe.",
				"go.mod dosyasındaki go satırında sürümü %s ya da daha yenisi yapın, sonra yeniden yayına alın. Dockerfile'ınız zaten daha yeni bir Go ile derliyorsa güvendesiniz.", f.FixedIn)
		}
		return
	}
	f.Title = core.Tf("%s %s has a known security hole", "%s %s sürümünde bilinen bir güvenlik açığı var", f.Package, f.Version)
	if f.FixedIn == "" {
		f.Fix = core.T("We do not know a version that fixes this. Open the link and see what is advised there. If nothing helps, look for another package.",
			"Bunu gideren bir sürüm bilmiyoruz. Bağlantıyı açıp orada ne önerildiğine bakın. Bir çözüm yoksa başka bir paket arayın.")
		return
	}
	f.Fix = core.Tf("Update %s to %s or newer, then publish again. If you did not add it yourself, update the package that needs it.",
		"%s paketini %s ya da daha yeni bir sürüme güncelleyin, sonra yeniden yayına alın. Onu siz eklemediyseniz, ona ihtiyaç duyan paketi güncelleyin.", f.Package, f.FixedIn)
}

// notes says when not every package was compared.
func (a answers) notes() []core.Text {
	if a.missed == 0 {
		return nil
	}
	if a.missed == 1 {
		return []core.Text{core.T(
			"osv.dev, the list of known security holes, did not answer about one package. It was not checked. Please scan again later.",
			"Bilinen güvenlik açıklarının listesi olan osv.dev, bir paket hakkında yanıt vermedi. Bu paket denetlenmedi. Lütfen daha sonra yeniden tarayın.")}
	}
	return []core.Text{core.Tf(
		"osv.dev, the list of known security holes, did not answer about %d packages. They were not checked. Please scan again later.",
		"Bilinen güvenlik açıklarının listesi olan osv.dev, %d paket hakkında yanıt vermedi. Bu paketler denetlenmedi. Lütfen daha sonra yeniden tarayın.", a.missed)}
}
