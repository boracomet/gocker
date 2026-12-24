package scan

import (
	"cmp"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// compareVersions orders two versions the way their ecosystem does. ok is false when one of them
// cannot be read with certainty: saying nothing is better than saying something wrong.
func compareVersions(eco, a, b string) (order int, ok bool) {
	if a == b {
		return 0, true
	}
	if order := systemOrder(eco); order != nil {
		return order(a, b), true
	}
	parse := versionParsers[eco]
	if parse == nil {
		return 0, false
	}
	x, okX := parse(a)
	y, okY := parse(b)
	if !okX || !okY {
		return 0, false
	}
	return comparePieces(x, y), true
}

var versionParsers = map[string]func(string) ([]piece, bool){
	ecoGo: semverPieces, ecoNPM: semverPieces, ecoCrates: semverPieces, ecoNuGet: nugetPieces,
	ecoPyPI: pythonPieces, ecoRuby: rubyPieces, ecoComposer: composerPieces,
}

// piece is a number or a word. Lists of pieces are compared one by one; a missing piece counts as the number 0.
type piece struct {
	n    int64
	word string // words come before numbers
}

func num(n int64) piece { return piece{n: n} }

func comparePieces(a, b []piece) int {
	for i := range max(len(a), len(b)) {
		var x, y piece
		if i < len(a) {
			x = a[i]
		}
		if i < len(b) {
			y = b[i]
		}
		switch {
		case x.word == "" && y.word == "":
			if d := cmp.Compare(x.n, y.n); d != 0 {
				return d
			}
		case x.word == "":
			return 1
		case y.word == "":
			return -1
		default:
			if d := cmp.Compare(x.word, y.word); d != 0 {
				return d
			}
		}
	}
	return 0
}

// numbers reads "1.2.3" and fills up to at least size.
func numbers(s string, size int) ([]piece, bool) {
	var out []piece
	for part := range strings.SplitSeq(strings.Trim(s, "."), ".") {
		n, err := strconv.ParseInt(part, 10, 64)
		if err != nil || n < 0 {
			return nil, false
		}
		out = append(out, num(n))
	}
	for len(out) < size {
		out = append(out, num(0))
	}
	return out, true
}

// beforeAll and afterAll stand for a part that is missing, where that part would come first or last.
const (
	beforeAll = math.MinInt64
	afterAll  = math.MaxInt64
)

var semver = regexp.MustCompile(`^v?([0-9]+(?:\.[0-9]+){0,3})(?:-([0-9A-Za-z.-]+))?(?:\+[0-9A-Za-z.-]+)?$`)

// semverPieces follows https://semver.org/#spec-item-11.
func semverPieces(v string) ([]piece, bool) {
	m := semver.FindStringSubmatch(v)
	if m == nil {
		return nil, false
	}
	out, ok := numbers(m[1], 4)
	if !ok {
		return nil, false
	}
	if m[2] == "" {
		return append(out, num(1)), true // a release comes after its previews
	}
	out = append(out, num(0))
	// Here numbers come before words, and the shorter list first. So each part gets a rank in front.
	for part := range strings.SplitSeq(m[2], ".") {
		if strings.Trim(part, "0123456789") != "" {
			out = append(out, num(2), piece{word: part})
			continue
		}
		n, err := strconv.ParseInt(part, 10, 64)
		if err != nil {
			return nil, false
		}
		out = append(out, num(1), num(n))
	}
	return out, true
}

// nugetPieces is the same without regard to upper and lower case.
func nugetPieces(v string) ([]piece, bool) { return semverPieces(strings.ToLower(v)) }

var python = regexp.MustCompile(`^v?(?:([0-9]+)!)?([0-9]+(?:\.[0-9]+)*)(?:[-_.]?(alpha|beta|preview|pre|a|b|c|rc)[-_.]?([0-9]*))?(?:-([0-9]+)|[-_.]?(post|rev|r)[-_.]?([0-9]*))?(?:[-_.]?(dev)[-_.]?([0-9]*))?$`)

// pythonPieces follows PEP 440. Local versions ("1.0+cu118") are left out: nobody compares them for certain.
func pythonPieces(v string) ([]piece, bool) {
	m := python.FindStringSubmatch(strings.ToLower(v))
	if m == nil {
		return nil, false
	}
	n := func(s string) int64 { x, _ := strconv.ParseInt(s, 10, 64); return x }
	release, ok := numbers(m[2], 0)
	if !ok || len(release) > 12 {
		return nil, false
	}
	stage, stageN := num(4), num(0)
	switch m[3] {
	case "a", "alpha":
		stage, stageN = num(1), num(n(m[4]))
	case "b", "beta":
		stage, stageN = num(2), num(n(m[4]))
	case "c", "rc", "pre", "preview":
		stage, stageN = num(3), num(n(m[4]))
	default:
		if m[8] != "" && m[5] == "" && m[6] == "" {
			stage = num(0) // 1.0.dev1 comes before 1.0a1
		}
	}
	post, dev := num(beforeAll), num(afterAll)
	if m[5] != "" || m[6] != "" {
		post = num(n(m[5] + m[7]))
	}
	if m[8] != "" {
		dev = num(n(m[9]))
	}
	out := []piece{num(n(m[1]))}
	out = append(out, release...)
	for len(out) < 13 {
		out = append(out, num(0))
	}
	return append(out, stage, stageN, post, dev), true
}

var (
	ruby      = regexp.MustCompile(`^[0-9]+(?:\.[0-9A-Za-z]+)*$`)
	rubyParts = regexp.MustCompile(`[0-9]+|[A-Za-z]+`)
)

// rubyPieces follows Gem::Version: words come before numbers, so 1.0.rc1 is older than 1.0.
func rubyPieces(v string) ([]piece, bool) {
	if !ruby.MatchString(v) {
		return nil, false
	}
	var out []piece
	for _, part := range rubyParts.FindAllString(v, -1) {
		if n, err := strconv.ParseInt(part, 10, 64); err == nil {
			out = append(out, num(n))
		} else if part[0] >= '0' && part[0] <= '9' {
			return nil, false // too long for a number
		} else {
			// Zeros before a word do not count: 1.0.rc1 is 1.rc1.
			for len(out) > 0 && out[len(out)-1] == num(0) {
				out = out[:len(out)-1]
			}
			out = append(out, piece{word: part})
		}
	}
	return out, true
}

var (
	composer       = regexp.MustCompile(`^v?([0-9]+(?:\.[0-9]+){0,3})(?:[-_.]?(alpha|a|beta|b|rc|patch|pl|p)[-.]?([0-9]*))?$`)
	composerStages = [][]string{{"alpha", "a"}, {"beta", "b"}, {"rc"}, {""}, {"patch", "pl", "p"}}
)

// composerPieces follows Composer: alpha, beta, RC, the release, then patches.
func composerPieces(v string) ([]piece, bool) {
	m := composer.FindStringSubmatch(strings.ToLower(v))
	if m == nil {
		return nil, false
	}
	out, ok := numbers(m[1], 4)
	n, _ := strconv.ParseInt(m[3], 10, 64)
	stage := slices.IndexFunc(composerStages, func(names []string) bool { return slices.Contains(names, m[2]) })
	return append(out, num(int64(stage)), num(n)), ok
}
