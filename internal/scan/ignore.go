package scan

import (
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/boracomet/gocker/internal/ignore"
)

// Every rule takes some kilobytes of memory, and a repository can hold one large file in thousands of folders for free.
const maxFileRules, maxRules = 1000, 5000

// readIgnore adds the rules of the folder's own .gitignore to those from above.
func (s *scanner) readIgnore(at folder) ignore.Rules {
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
		if r, ok := ignore.Parse(at.path, strings.TrimRight(line, "\r\n")); ok {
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
