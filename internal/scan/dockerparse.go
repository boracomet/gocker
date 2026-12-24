package scan

import (
	"path"
	"slices"
	"strings"

	"github.com/boracomet/gocker/internal/lazyre"
)

// isDockerfile: Dockerfile, Dockerfile.prod, web.Dockerfile, Containerfile; no templates.
func isDockerfile(name string) bool {
	base := strings.ToLower(path.Base(name))
	switch path.Ext(base) {
	case ".dockerignore", ".containerignore", ".tmpl", ".tpl", ".j2", ".erb", ".template", ".md":
		return false
	}
	return base == "dockerfile" || base == "containerfile" || strings.HasPrefix(base, "dockerfile.") ||
		strings.HasPrefix(base, "containerfile.") || strings.HasSuffix(base, ".dockerfile")
}

// instruction is one step of a Dockerfile, with its continued lines joined.
type instruction struct {
	line int // where it starts
	cmd  string
	args string
	docs []string // the texts of its heredocs
}

var (
	escapeLine = lazyre.New("(?i)^#\\s*escape\\s*=\\s*([\\\\`])\\s*$")
	directive  = lazyre.New(`^#\s*[A-Za-z]+\s*=`)
	heredoc    = lazyre.New(`(?:^|[^<\w])[0-9]*<<(-?)["']?([A-Za-z_]\w*)["']?`)
)

// parseDockerfile follows https://docs.docker.com/reference/dockerfile/ as far as the checks need it.
func parseDockerfile(text string) []instruction {
	lines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	escape := `\`
	for _, l := range lines { // parser directives come before anything else
		if m := escapeLine.FindStringSubmatch(l); m != nil {
			escape = m[1]
		}
		if !directive.MatchString(l) {
			break
		}
	}
	var out []instruction
	for i := 0; i < len(lines); i++ {
		if skipLine(lines[i]) {
			continue
		}
		in, parts := instruction{line: i + 1}, []string{}
		for ; i < len(lines); i++ {
			if len(parts) > 0 && skipLine(lines[i]) {
				continue // comments and empty lines may stand between continued lines
			}
			l, more := strings.CutSuffix(strings.TrimRight(lines[i], " \t"), escape)
			parts = append(parts, strings.TrimSpace(l))
			if !more {
				break
			}
		}
		all := strings.Join(parts, " ")
		if len(all) > 8 && strings.EqualFold(all[:8], "ONBUILD ") {
			all = strings.TrimSpace(all[8:])
		}
		cmd, args, _ := strings.Cut(strings.ReplaceAll(all, "\t", " "), " ")
		in.cmd, in.args = strings.ToUpper(cmd), strings.TrimSpace(args)
		if in.cmd == "RUN" || in.cmd == "COPY" || in.cmd == "ADD" {
			for _, m := range heredoc.FindAllStringSubmatch(in.args, -1) {
				end := slices.IndexFunc(lines[min(i+1, len(lines)):], func(l string) bool {
					if m[1] == "-" {
						l = strings.TrimLeft(l, "\t")
					}
					return l == m[2]
				})
				if end < 0 {
					break // it only looked like one
				}
				in.docs = append(in.docs, strings.Join(lines[i+1:i+1+end], "\n"))
				i += 1 + end
			}
		}
		out = append(out, in)
	}
	return out
}

func skipLine(l string) bool {
	l = strings.TrimSpace(l)
	return l == "" || l[0] == '#'
}

// splitWords splits like a shell: quotes keep spaces, a backslash keeps the next character.
func splitWords(s string) []string {
	var out []string
	var b strings.Builder
	var quote rune
	in, esc := false, false
	for _, r := range s {
		switch {
		case esc:
			b.WriteRune(r)
			esc = false
		case r == '\\' && quote != '\'':
			in, esc = true, true
		case quote != 0:
			if r == quote {
				quote = 0
			} else {
				b.WriteRune(r)
			}
		case r == '"' || r == '\'':
			quote, in = r, true
		case r == ' ' || r == '\t':
			if in {
				out = append(out, b.String())
				b.Reset()
				in = false
			}
		default:
			b.WriteRune(r)
			in = true
		}
	}
	if in {
		out = append(out, b.String())
	}
	return out
}
