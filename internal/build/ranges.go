package build

import (
	"strconv"

	"github.com/boracomet/gocker/internal/lazyre"
)

// clause is one part of a version range, like ">=3.11". minor is -1 when it is missing or a wildcard.
type clause struct {
	op           string
	major, minor int
	patch        string // "", a number or a wildcard
}

var (
	rangePart    = lazyre.New(`(===|==|~=|!=|>=|<=|\^|~|>|<|=)?\s*v?(\d{1,3})(?:\.(\d{1,3}|[*xX]))?(?:\.(\d{1,3}|[*xX]))?[\w.+*-]*`)
	hyphenRange  = lazyre.New(`(\d[\w.]*)\s+-\s+(\d[\w.]*)`)
	alternatives = lazyre.New(`\|\|?`)
)

// fits tells whether ok accepts every clause of one of the alternatives in want. A text without versions, like
// "" or "lts/*", accepts everything.
func fits(want string, ok func(clause) bool) bool {
	want = hyphenRange.ReplaceAllString(want, ">=$1 <=$2")
	for _, alternative := range alternatives.Split(want, -1) {
		all := true
		for _, m := range rangePart.FindAllStringSubmatch(alternative, -1) {
			c := clause{op: m[1], minor: -1, patch: m[4]}
			c.major, _ = strconv.Atoi(m[2])
			if n, err := strconv.Atoi(m[3]); err == nil {
				c.minor = n
			}
			all = all && ok(c)
		}
		if all {
			return true
		}
	}
	return false
}

// nodeFits judges the newest release of a major version, because that is what the image holds.
func nodeFits(c clause, major int) bool {
	switch c.op {
	case ">=":
		return major >= c.major
	case ">":
		return major > c.major || (major == c.major && c.minor >= 0)
	case "<":
		return major < c.major
	case "<=":
		return major < c.major || (major == c.major && c.minor < 0)
	}
	return major == c.major
}

// pythonFits judges the newest release of 3.minor. As in Python's own rules, 3.12.7 is not "<=3.12".
func pythonFits(c clause, minor int) bool {
	switch {
	case c.op == "!=":
		return c.major != 3 || c.minor != minor || (c.patch != "*" && c.patch != "")
	case c.major < 3:
		return c.op == ">=" || c.op == ">"
	case c.major > 3:
		return c.op == "<" || c.op == "<="
	case c.minor < 0:
		return c.op != "<"
	}
	switch c.op {
	case ">=", ">", "^":
		return minor >= c.minor
	case "<", "<=":
		return minor < c.minor
	case "~=":
		return minor == c.minor || (c.patch == "" && minor > c.minor)
	}
	return minor == c.minor
}
