package scan

import (
	"cmp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// The systems whose packages osv.dev knows. Their ecosystem carries the release: "Debian:12".
const (
	ecoDebian  = "Debian"
	ecoUbuntu  = "Ubuntu"
	ecoAlpine  = "Alpine"
	ecoWolfi   = "Wolfi"
	ecoChain   = "Chainguard"
	ecoRocky   = "Rocky Linux"
	ecoAlma    = "AlmaLinux"
	ecoRedHat  = "Red Hat"
	ubuntuLong = ":LTS"
)

// system is what /etc/os-release says about the system inside an image.
type system struct {
	id, version, name string
	until             string // the day its makers stop looking after it, when the file says so
}

// readSystem understands https://www.freedesktop.org/software/systemd/man/latest/os-release.html
func readSystem(text string) system {
	var s system
	for line := range strings.Lines(text) {
		key, value, _ := strings.Cut(strings.TrimSpace(line), "=")
		value = clean(strings.Trim(value, `"'`), 100)
		switch key {
		case "ID":
			s.id = strings.ToLower(value)
		case "VERSION_ID":
			s.version = value
		case "PRETTY_NAME":
			s.name = value
		case "SUPPORT_END":
			s.until = value
		}
	}
	s.name = cmp.Or(s.name, strings.TrimSpace(s.id+" "+s.version))
	return s
}

// release is the version with at most n numbers, "" when it is something else, such as "edge" or a test version.
func (s system) release(n int) string {
	parts := strings.Split(s.version, ".")
	for _, p := range parts {
		if _, err := strconv.ParseUint(p, 10, 16); err != nil {
			return ""
		}
	}
	return strings.Join(parts[:min(n, len(parts))], ".")
}

// ecosystems are the names under which osv.dev keeps the holes of this system. Without one nobody can tell us about them.
func (s system) ecosystems() []string {
	named := func(name, release string) []string {
		if release == "" {
			return nil
		}
		return []string{name + release}
	}
	switch s.id {
	case "debian":
		return named(ecoDebian+":", s.release(1))
	case "ubuntu":
		return named(ecoUbuntu+":", s.release(2))
	case "alpine":
		return named(ecoAlpine+":v", s.release(2))
	case "rocky":
		return named(ecoRocky+":", s.release(1))
	case "almalinux":
		return named(ecoAlma+":", s.release(1))
	case "wolfi":
		return []string{ecoWolfi}
	case "chainguard":
		return []string{ecoChain}
	case "rhel":
		if r := s.release(1); r == "8" || r == "9" { // from 10 on every small release has a list of its own
			return []string{ecoRedHat + ":enterprise_linux:" + r + "::baseos", ecoRedHat + ":enterprise_linux:" + r + "::appstream"}
		}
	}
	return nil
}

// ends holds the days on which the makers of a system stop repairing it for everybody, oldest release first. After that
// new holes are not even written down for it, so a scan would find less and less.
// Sources: wiki.debian.org/LTS, ubuntu.com/about/release-cycle, alpinelinux.org/releases, access.redhat.com/support/policy.
var ends = map[string][][2]string{
	"debian": {{"9", "2022-06-30"}, {"10", "2024-06-30"}, {"11", "2026-08-31"}, {"12", "2028-06-30"}, {"13", "2030-06-30"}},
	"ubuntu": {{"16.04", "2021-04-30"}, {"18.04", "2023-05-31"}, {"20.04", "2025-05-31"}, {"20.10", "2021-07-22"}, {"21.04", "2022-01-20"},
		{"21.10", "2022-07-14"}, {"22.04", "2027-06-01"}, {"22.10", "2023-07-20"}, {"23.04", "2024-01-20"}, {"23.10", "2024-07-12"},
		{"24.04", "2029-05-31"}, {"24.10", "2025-07-10"}, {"25.04", "2026-01-15"}, {"25.10", "2026-07-09"}, {"26.04", "2031-05-29"}, {"26.10", "2027-07-15"}},
	"alpine": {{"3.15", "2023-11-01"}, {"3.16", "2024-05-23"}, {"3.17", "2024-11-22"}, {"3.18", "2025-05-09"}, {"3.19", "2025-11-01"}, {"3.20", "2026-04-01"},
		{"3.21", "2026-11-01"}, {"3.22", "2027-05-01"}, {"3.23", "2027-11-01"}, {"3.24", "2028-06-01"}, {"3.25", "2028-11-01"}},
	"centos":    {{"7", "2024-06-30"}, {"8", "2024-05-31"}, {"9", "2027-05-31"}},
	"rhel":      {{"7", "2024-06-30"}, {"8", "2029-05-31"}, {"9", "2032-05-31"}, {"10", "2035-05-31"}},
	"rocky":     {{"8", "2029-05-31"}, {"9", "2032-05-31"}, {"10", "2035-05-31"}},
	"almalinux": {{"8", "2029-05-31"}, {"9", "2032-05-31"}, {"10", "2035-05-31"}},
}

// over tells whether nobody repairs this system any more. It says no when we do not know.
func (s system) over(now time.Time) bool {
	day := s.until
	if day == "" {
		list, digits := ends[s.id], 1
		if s.id == "ubuntu" || s.id == "alpine" {
			digits = 2
		}
		mine := s.release(digits)
		if mine == "" || len(list) == 0 {
			return false
		}
		if compareNumbers(mine, list[0][0]) < 0 {
			return true
		}
		if i := slices.IndexFunc(list, func(e [2]string) bool { return e[0] == mine }); i >= 0 {
			day = list[i][1]
		}
	}
	at, err := time.Parse(time.DateOnly, day)
	return err == nil && now.After(at.AddDate(0, 0, 1))
}

func compareNumbers(a, b string) int {
	x, y := strings.Split(a, "."), strings.Split(b, ".")
	return slices.CompareFunc(x, y, func(p, q string) int {
		m, _ := strconv.Atoi(p)
		n, _ := strconv.Atoi(q)
		return m - n
	})
}

// systemOrder returns how a system orders the versions of its packages, nil when eco is not one of these systems.
func systemOrder(eco string) func(a, b string) int {
	family, _, _ := strings.Cut(eco, ":")
	switch family {
	case ecoDebian, ecoUbuntu:
		return compareDeb
	case ecoAlpine, ecoWolfi, ecoChain:
		return compareApk
	case ecoRocky, ecoAlma, ecoRedHat:
		return compareRPM
	}
	return nil
}

// compareDeb follows the Debian Policy Manual, "Version": [epoch:]version[-revision].
func compareDeb(a, b string) int {
	split := func(v string) (epoch int, upstream, revision string) {
		if e, rest, ok := strings.Cut(v, ":"); ok {
			epoch, _ = strconv.Atoi(e)
			v = rest
		}
		if i := strings.LastIndexByte(v, '-'); i >= 0 {
			return epoch, v[:i], v[i+1:]
		}
		return epoch, v, ""
	}
	e1, u1, r1 := split(a)
	e2, u2, r2 := split(b)
	return cmp.Or(e1-e2, compareDebPart(u1, u2), compareDebPart(r1, r2))
}

func compareDebPart(a, b string) int {
	weight := func(s string, i int) int { // ~ comes before the end, the end before letters, letters before the rest
		switch {
		case i >= len(s) || isDigit(s[i]):
			return 0
		case s[i] == '~':
			return -1
		case s[i] >= 'a' && s[i] <= 'z' || s[i] >= 'A' && s[i] <= 'Z':
			return int(s[i])
		}
		return int(s[i]) + 256
	}
	for a != "" || b != "" {
		i := 0
		for (i < len(a) && !isDigit(a[i])) || (i < len(b) && !isDigit(b[i])) {
			if d := weight(a, i) - weight(b, i); d != 0 {
				return d
			}
			i++
		}
		var x, y string
		x, a = digitsOf(a[min(i, len(a)):])
		y, b = digitsOf(b[min(i, len(b)):])
		if d := compareDigits(x, y); d != 0 {
			return d
		}
	}
	return 0
}

func isDigit(c byte) bool { return c >= '0' && c <= '9' }

// digitsOf cuts the number off the front of s.
func digitsOf(s string) (number, rest string) {
	i := 0
	for i < len(s) && isDigit(s[i]) {
		i++
	}
	return s[:i], s[i:]
}

// compareDigits compares numbers of any length.
func compareDigits(a, b string) int {
	a, b = strings.TrimLeft(a, "0"), strings.TrimLeft(b, "0")
	return cmp.Or(len(a)-len(b), strings.Compare(a, b))
}

// compareRPM follows rpm-version(7): [epoch:]version-release.
func compareRPM(a, b string) int {
	split := func(v string) (epoch int, version, release string) {
		if e, rest, ok := strings.Cut(v, ":"); ok {
			epoch, _ = strconv.Atoi(e)
			v = rest
		}
		version, release, _ = strings.Cut(v, "-")
		return epoch, version, release
	}
	e1, v1, r1 := split(a)
	e2, v2, r2 := split(b)
	return cmp.Or(e1-e2, compareRPMPart(v1, v2), compareRPMPart(r1, r2))
}

func compareRPMPart(a, b string) int {
	letter := func(c byte) bool { return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' }
	divider := func(r rune) bool { return r != '~' && r != '^' && (r > 127 || !isDigit(byte(r)) && !letter(byte(r))) }
	first := func(s string) byte {
		if s == "" {
			return 0
		}
		return s[0]
	}
	for {
		a, b = strings.TrimLeftFunc(a, divider), strings.TrimLeftFunc(b, divider)
		x, y := first(a), first(b)
		switch {
		case x == '~' || y == '~': // before everything, also before the end
			if x != y {
				return map[bool]int{true: -1, false: 1}[x == '~']
			}
			a, b = a[1:], b[1:]
			continue
		case x == '^' || y == '^': // after the end, before everything else
			switch {
			case x == y:
				a, b = a[1:], b[1:]
				continue
			case x == '^' && y == 0, x != '^' && x != 0:
				return 1
			}
			return -1
		case x == 0 || y == 0:
			return len(a) - len(b)
		case isDigit(x) != isDigit(y):
			return map[bool]int{true: 1, false: -1}[isDigit(x)]
		}
		var p, q string
		if isDigit(x) {
			p, a = digitsOf(a)
			q, b = digitsOf(b)
			if d := compareDigits(p, q); d != 0 {
				return d
			}
			continue
		}
		word := func(s string) (string, string) {
			i := 0
			for i < len(s) && letter(s[i]) {
				i++
			}
			return s[:i], s[i:]
		}
		p, a = word(a)
		q, b = word(b)
		if d := strings.Compare(p, q); d != 0 {
			return d
		}
	}
}

var apkWords = []string{"alpha", "beta", "pre", "rc", "", "cvs", "svn", "git", "hg", "p"}

// compareApk follows apk-package(5): number{.number}[letter]{_suffix[number]}[-r#].
func compareApk(a, b string) int {
	type parsed struct {
		numbers  []string
		letter   string
		suffixes [][2]string
		build    string
	}
	read := func(v string) (p parsed) {
		if i := strings.LastIndex(v, "-r"); i >= 0 {
			v, p.build = v[:i], v[i+2:]
		}
		v, suffixes, _ := strings.Cut(v, "_")
		if n := len(v); n > 0 && v[n-1] >= 'a' && v[n-1] <= 'z' {
			v, p.letter = v[:n-1], v[n-1:]
		}
		p.numbers = strings.Split(v, ".")
		if suffixes != "" {
			for _, s := range strings.Split(suffixes, "_") {
				word := strings.TrimRight(s, "0123456789")
				p.suffixes = append(p.suffixes, [2]string{word, s[len(word):]})
			}
		}
		return p
	}
	x, y := read(a), read(b)
	for i := range min(len(x.numbers), len(y.numbers)) {
		p, q := x.numbers[i], y.numbers[i]
		if i > 0 && (strings.HasPrefix(p, "0") || strings.HasPrefix(q, "0")) { // like the digits after a decimal point
			if d := strings.Compare(p, q); d != 0 {
				return d
			}
		} else if d := compareDigits(p, q); d != 0 {
			return d
		}
	}
	if d := cmp.Or(len(x.numbers)-len(y.numbers), strings.Compare(x.letter, y.letter)); d != 0 {
		return d
	}
	at := func(list [][2]string, i int) [2]string {
		if i < len(list) {
			return list[i]
		}
		return [2]string{}
	}
	for i := range max(len(x.suffixes), len(y.suffixes)) {
		p, q := at(x.suffixes, i), at(y.suffixes, i)
		if d := cmp.Or(slices.Index(apkWords, p[0])-slices.Index(apkWords, q[0]), compareDigits(p[1], q[1])); d != 0 {
			return d
		}
	}
	return compareDigits(x.build, y.build)
}
