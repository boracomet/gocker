// Package ignore understands .gitignore files, see https://git-scm.com/docs/gitignore.
package ignore

import (
	"regexp"
	"slices"
	"strings"
)

// Rule is one line of a .gitignore file.
type Rule struct {
	re      *regexp.Regexp // matches the whole path
	keep    bool           // a line that starts with "!"
	dirOnly bool
}

// Rules are the lines of all files that count for a path, those of upper folders first.
type Rules []Rule

// Match reports whether Git leaves the path out. The last line that matches decides.
func (rules Rules) Match(name string, dir bool) bool {
	for _, r := range slices.Backward(rules) {
		if (dir || !r.dirOnly) && r.re.MatchString(name) {
			return !r.keep
		}
	}
	return false
}

// Parse reads one line of the file in the folder dir, "." for the top.
func Parse(dir, line string) (r Rule, ok bool) {
	if !strings.HasSuffix(line, `\ `) {
		line = strings.TrimRight(line, " \t")
	}
	if line == "" || line[0] == '#' {
		return r, false
	}
	if line[0] == '!' {
		r.keep, line = true, line[1:]
	}
	if strings.HasSuffix(line, "/") {
		r.dirOnly, line = true, strings.TrimSuffix(line, "/")
	}
	anchored := strings.Contains(line, "/")
	line = strings.TrimPrefix(line, "/")
	if line == "" {
		return r, false
	}
	var b strings.Builder
	b.WriteString("^")
	if dir != "." {
		b.WriteString(regexp.QuoteMeta(dir) + "/")
	}
	if !anchored {
		b.WriteString("(?:.*/)?")
	}
	for i := 0; i < len(line); i++ {
		rest := line[i:]
		switch c := line[i]; {
		case strings.HasPrefix(rest, "**/") && (i == 0 || line[i-1] == '/'):
			b.WriteString("(?:.*/)?")
			i += 2
		case rest == "**" && i > 0 && line[i-1] == '/':
			b.WriteString(".+")
			i++
		case c == '*':
			b.WriteString("[^/]*")
		case c == '?':
			b.WriteString("[^/]")
		case c == '[' && strings.Contains(rest[1:], "]"):
			end := i + 1 + strings.Index(rest[1:], "]")
			set := strings.ReplaceAll(line[i+1:end], `\`, `\\`)
			if strings.HasPrefix(set, "!") {
				set = "^" + set[1:]
			}
			b.WriteString("[" + set + "]")
			i = end
		case c == '\\' && i+1 < len(line):
			i++
			b.WriteString(regexp.QuoteMeta(line[i : i+1]))
		default:
			b.WriteString(regexp.QuoteMeta(line[i : i+1]))
		}
	}
	re, err := regexp.Compile(b.String() + "$")
	r.re = re
	return r, err == nil
}
