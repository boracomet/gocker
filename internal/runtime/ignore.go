package runtime

import (
	"path"
	"regexp"
	"strings"
	"unicode/utf8"
)

// ignoreList is a .dockerignore file: one pattern per line, the last one that matches decides.
type ignoreList struct {
	rules  []ignoreRule
	negate bool // some rule brings files back, so ignored folders must still be looked at
}

type ignoreRule struct {
	re   *regexp.Regexp
	keep bool
}

const maxIgnoreRules = 1000

func parseIgnore(text string) ignoreList {
	var l ignoreList
	for line := range strings.Lines(strings.TrimPrefix(text, "\uFEFF")) {
		line = strings.TrimSpace(line)
		if line == "" || line[0] == '#' || len(l.rules) == maxIgnoreRules {
			continue
		}
		keep := line[0] == '!'
		if keep {
			line = strings.TrimSpace(line[1:])
		}
		line = strings.TrimPrefix(path.Clean(strings.ReplaceAll(line, "\\", "/")), "/")
		if line == "" || line == "." {
			continue
		}
		re, err := regexp.Compile(ignorePattern(line))
		if err != nil {
			continue // a broken pattern matches nothing
		}
		l.rules = append(l.rules, ignoreRule{re, keep})
		l.negate = l.negate || keep
	}
	return l
}

// ignorePattern translates a pattern: * and ? stay inside one folder, ** crosses folders.
// A match on a folder covers everything below it.
func ignorePattern(p string) string {
	var b strings.Builder
	b.WriteString("^")
	for i := 0; i < len(p); i++ {
		switch p[i] {
		case '*':
			if i+1 < len(p) && p[i+1] == '*' {
				i++
				if i+1 < len(p) && p[i+1] == '/' {
					i++
					b.WriteString("(?:.*/)?")
				} else {
					b.WriteString(".*")
				}
			} else {
				b.WriteString("[^/]*")
			}
		case '?':
			b.WriteString("[^/]")
		case '[':
			end := strings.IndexByte(p[i:], ']')
			if end < 2 {
				b.WriteString(`\[`)
				continue
			}
			set := p[i+1 : i+end]
			if set[0] == '!' {
				set = "^" + set[1:]
			}
			b.WriteString("[" + strings.ReplaceAll(set, "[", `\[`) + "]")
			i += end
		default: // a whole letter: ç and ş have more than one byte
			_, size := utf8.DecodeRuneInString(p[i:])
			b.WriteString(regexp.QuoteMeta(p[i : i+size]))
			i += size - 1
		}
	}
	b.WriteString("(?:/.*)?$")
	return b.String()
}

// match tells whether the file or folder at rel (with slashes) is left out.
func (l ignoreList) match(rel string) bool {
	out := false
	for _, r := range l.rules {
		if r.keep == out && r.re.MatchString(rel) {
			out = !r.keep
		}
	}
	return out
}
