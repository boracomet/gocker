package scan

import (
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// ignoreRule is one line of a .gitignore file, see https://git-scm.com/docs/gitignore.
type ignoreRule struct {
	re      *regexp.Regexp // matches the whole path
	keep    bool           // a line that starts with "!"
	dirOnly bool
}

type ignoreRules []ignoreRule

// Every rule takes some kilobytes of memory, and a repository can hold one large file in thousands of folders for free.
const maxFileRules, maxRules = 1000, 5000

// match reports whether Git leaves the path out. The last line that matches decides.
func (rules ignoreRules) match(name string, dir bool) bool {
	for _, r := range slices.Backward(rules) {
		if (dir || !r.dirOnly) && r.re.MatchString(name) {
			return !r.keep
		}
	}
	return false
}

// readIgnore adds the rules of the folder's own .gitignore to those from above.
func (s *scanner) readIgnore(at folder) ignoreRules {
	name := filepath.FromSlash(path.Join(at.path, ".gitignore"))
	st, err := s.root.Lstat(name)
	if err != nil || !st.Mode().IsRegular() {
		return at.rules
	}
	if st.Size() > 64<<10 {
		s.manyRules++
		return at.rules
	}
	b, err := s.root.ReadFile(name)
	if err != nil {
		return at.rules
	}
	out := slices.Clip(at.rules)
	for line := range strings.Lines(string(b)) {
		if r, ok := parseIgnore(at.path, strings.TrimRight(line, "\r\n")); ok {
			out = append(out, r)
		}
		if n := len(out) - len(at.rules); n > maxFileRules || s.rules+n > maxRules {
			s.manyRules++
			return at.rules
		}
	}
	s.rules += len(out) - len(at.rules)
	return out
}

func parseIgnore(dir, line string) (r ignoreRule, ok bool) {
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
