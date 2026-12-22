// Package scan looks through source code for secrets that were committed, packages with known
// vulnerabilities and risky Dockerfile lines. Dir works on any folder; Service does it for apps.
package scan

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"slices"
	"strings"
	"sync"
	"unicode"

	"github.com/boracomet/gocker/internal/core"
)

// Kinds of findings.
const (
	KindSecret     = "secret"
	KindPackage    = "package"
	KindDockerfile = "dockerfile"
)

// Severities, most serious first.
const (
	Critical = "critical"
	High     = "high"
	Medium   = "medium"
	Low      = "low"
)

var severities = []string{Critical, High, Medium, Low}

// Finding is one problem. For a secret it says which kind it is and where, never what it is.
type Finding struct {
	Key      string    `json:"key"` // the same between scans, also when the line moves
	Kind     string    `json:"kind"`
	Severity string    `json:"severity"`
	Title    core.Text `json:"title"`
	Detail   core.Text `json:"detail"`
	Fix      core.Text `json:"fix"`
	File     string    `json:"file"`
	Line     int       `json:"line"`
	Package  string    `json:"package"`
	Version  string    `json:"version"`
	FixedIn  string    `json:"fixedIn"`  // "" when unknown
	Advisory string    `json:"advisory"` // e.g. a GHSA or CVE number
	Link     string    `json:"link"`
	Ignored  bool      `json:"ignored"`
}

// Counts is the number of findings per severity.
type Counts struct {
	Critical int `json:"critical"`
	High     int `json:"high"`
	Medium   int `json:"medium"`
	Low      int `json:"low"`
}

func (c *Counts) add(severity string, n int) {
	switch severity {
	case Critical:
		c.Critical += n
	case High:
		c.High += n
	case Medium:
		c.Medium += n
	case Low:
		c.Low += n
	}
}

func count(list []Finding) (c Counts) {
	for _, f := range list {
		if !f.Ignored {
			c.add(f.Severity, 1)
		}
	}
	return c
}

// Report is the result of one scan.
type Report struct {
	Files     int         `json:"files"`     // text files that were read
	Packages  int         `json:"packages"`  // distinct packages with an exact version
	Online    bool        `json:"online"`    // osv.dev was asked about the packages; Notes tells when it did not answer
	Truncated bool        `json:"truncated"` // a limit ended the scan early, so more may be there; Notes says which
	Notes     []core.Text `json:"notes"`     // what was not looked at
	Counts    Counts      `json:"counts"`
	Findings  []Finding   `json:"findings"` // most serious first
}

// DirOptions chooses what Dir does besides reading files.
type DirOptions struct {
	Online bool // ask osv.dev about the packages; only their names and versions are sent
}

var publicOSV = sync.OnceValue(func() *osvClient { return newOSV(osvAddress) })

// Dir scans a folder. It reads nothing outside of it. When the folder is a Git working copy, files
// that .gitignore keeps out of Git are left out, because they never leave this machine.
func Dir(ctx context.Context, dir string, o DirOptions) (Report, error) {
	in := options{lim: defaultLimits}
	if o.Online {
		in.osv = publicOSV()
	}
	r, err := scanDir(ctx, dir, in)
	return r.Report, err
}

type options struct {
	prefix    string     // where dir is inside its repository, for the file names in findings
	committed bool       // dir is a checkout: everything in it is in Git, whatever .gitignore says
	osv       *osvClient // nil = do not ask
	lim       limits
}

type limits struct {
	files, dirs, entries int   // looked at in total, in total, and in one folder
	total, file, lock    int64 // bytes: all together, one file, one lock file
	packages, findings   int
}

var defaultLimits = limits{
	files: 20_000, dirs: 50_000, entries: 50_000,
	total: 200 << 20, file: 1 << 20, lock: 16 << 20, // real lock files are often larger than 1 MB
	packages: 5000, findings: 1000,
}

// maxHeld bounds the findings in memory. It is far above what a report shows, which then says that there are more.
const maxHeld = 20_000

// result is a report with what the panel keeps for later.
type result struct {
	Report
	base []core.Text // the notes that have nothing to do with osv.dev
	pkgs []pkg
	full bool // osv.dev answered about every package
}

func scanDir(ctx context.Context, dir string, o options) (result, error) {
	s, err := openScanner(dir, o)
	if err != nil {
		return result{}, err
	}
	defer s.root.Close()
	if err := s.walk(ctx); err != nil {
		return result{}, err
	}
	r := result{pkgs: s.pkgs.list, base: s.notes()}
	r.Files, r.Packages, r.Truncated = s.files, len(s.pkgs.ids), s.cut || s.pkgs.full
	r.Notes = r.base
	list := s.found.list()
	if o.osv != nil {
		r.Online, r.full = true, true
		if len(r.pkgs) > 0 {
			a, err := o.osv.lookup(ctx, r.pkgs)
			if err != nil {
				return result{}, err
			}
			r.full = a.missed == 0
			r.Notes = slices.Concat(r.base, a.notes())
			list = append(list, a.findings(r.pkgs)...)
		}
	}
	r.setFindings(list, o.lim.findings)
	return r, nil
}

// setFindings puts the most serious ones first and keeps at most limit of them.
func (r *Report) setFindings(list []Finding, limit int) {
	slices.SortFunc(list, func(a, b Finding) int {
		for _, d := range []int{
			slices.Index(severities, a.Severity) - slices.Index(severities, b.Severity),
			strings.Compare(b.Kind, a.Kind), // secrets, packages, Dockerfile
			strings.Compare(a.File, b.File), a.Line - b.Line, strings.Compare(a.Package, b.Package),
		} {
			if d != 0 {
				return d
			}
		}
		return strings.Compare(a.Key, b.Key)
	})
	if len(list) > limit {
		r.Truncated = true
		r.Notes = append(slices.Clip(r.Notes), core.Tf(
			"There are more findings than we can show. These are the %d most serious ones.",
			"Gösterebileceğimizden fazla bulgu var. Bunlar en ciddi %d tanesi.", limit))
		list = slices.Clone(list[:limit])
	}
	if list == nil {
		list = []Finding{}
	}
	r.Findings, r.Counts = list, count(list)
}

// findingKey names a finding by what it is about. The line is left out on purpose: it moves.
func findingKey(kind, rule, file, about string) string {
	sum := sha256.Sum256([]byte(strings.Join([]string{kind, rule, file, about}, "\x00")))
	return hex.EncodeToString(sum[:16])
}

// lower makes a severity less serious by some steps.
func lower(severity string, steps int) string {
	return severities[min(slices.Index(severities, severity)+steps, len(severities)-1)]
}

// collection gathers findings and joins those that share a key.
type collection struct {
	order []string
	byKey map[string]*Finding
	times map[string]int
}

func newCollection() *collection {
	return &collection{byKey: map[string]*Finding{}, times: map[string]int{}}
}

func (c *collection) add(rule, about string, f Finding) {
	f.Key = findingKey(f.Kind, rule, f.File, about)
	old := c.byKey[f.Key]
	if old == nil {
		if len(c.order) == maxHeld {
			return
		}
		c.byKey[f.Key] = &f
		c.order = append(c.order, f.Key)
		c.times[f.Key] = 1
		return
	}
	c.times[f.Key]++
	old.Line = min(old.Line, f.Line)
	if slices.Index(severities, f.Severity) < slices.Index(severities, old.Severity) {
		old.Severity = f.Severity
	}
}

func (c *collection) list() []Finding {
	out := make([]Finding, 0, len(c.order))
	for _, k := range c.order {
		f := *c.byKey[k]
		if n := c.times[k]; n > 1 {
			f.Detail = join(f.Detail, core.Tf(
				"It is in this file %d times; the line shown is the first one.",
				"Bu dosyada %d kez geçiyor; gösterilen satır ilki.", n))
		}
		out = append(out, f)
	}
	return out
}

// join puts two sentences after each other in both languages.
func join(a, b core.Text) core.Text {
	if a.IsZero() || b.IsZero() {
		return core.T(a.EN+b.EN, a.TR+b.TR)
	}
	return core.T(a.EN+" "+b.EN, a.TR+" "+b.TR)
}

// clean makes a text from outside safe to show: no control characters, which could steer a terminal, and not endless.
func clean(s string, most int) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.In(r, unicode.Cf) || r == unicode.ReplacementChar {
			return ' '
		}
		return r
	}, s)
	s = strings.TrimSpace(s)
	if r := []rune(s); len(r) > most {
		s = strings.TrimSpace(string(r[:most-1])) + "…"
	}
	return s
}
