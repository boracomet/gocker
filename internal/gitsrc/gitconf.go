package gitsrc

import "strings"

// confValue is one value of a file in Git's own format, such as .gitmodules. Only what follows key may hold anything.
type confValue struct{ section, name, key, value string }

// parseConf reads such a file (git-config, "Syntax"). Lines that make no sense are left out: whoever wrote them sees
// from the result that something is missing.
func parseConf(text string) (out []confValue) {
	text = strings.ReplaceAll(strings.TrimPrefix(text, "\ufeff"), "\r\n", "\n")
	var section, name string
	for text != "" {
		text = strings.TrimLeft(text, " \t\n")
		switch {
		case text == "":
			return out
		case text[0] == '[':
			section, name, text = confSection(text[1:])
			continue
		case text[0] == '#' || text[0] == ';':
			_, text, _ = strings.Cut(text, "\n")
			continue
		}
		end := strings.IndexAny(text, "=\n")
		if end < 0 {
			end = len(text)
		}
		v := confValue{section: section, name: name, key: strings.ToLower(strings.TrimRight(text[:end], " \t")), value: "true"}
		if text = text[end:]; strings.HasPrefix(text, "=") {
			v.value, text = confText(text[1:])
		}
		if section != "" && !strings.ContainsAny(v.key, " \t#;\"") {
			out = append(out, v)
		}
	}
	return out
}

// confSection reads the rest of [section "name"].
func confSection(text string) (section, name, rest string) {
	i := 0
	for quoted := false; i < len(text) && text[i] != '\n' && (quoted || text[i] != ']'); i++ {
		switch {
		case text[i] == '"':
			quoted = !quoted
		case !quoted:
			section += string(text[i])
		case text[i] == '\\' && i+1 < len(text) && text[i+1] != '\n':
			i++
			fallthrough
		default:
			name += text[i : i+1]
		}
	}
	if i < len(text) {
		i++
	}
	return strings.ToLower(strings.TrimSpace(section)), name, text[i:]
}

// confText reads what follows "=": quotes keep blanks, a backslash at the end of a line continues it.
func confText(text string) (value, rest string) {
	var b strings.Builder
	keep, quoted := 0, false // blanks at the end only count within quotes
	i := 0
	for ; i < len(text) && text[i] != '\n'; i++ {
		c := text[i]
		switch {
		case c == '"':
			quoted = !quoted
			keep = b.Len()
			continue
		case c == '\\' && i+1 < len(text):
			i++
			switch text[i] {
			case '\n':
				continue
			case 'n':
				c = '\n'
			case 't':
				c = '\t'
			case 'b':
				c = '\b'
			default:
				c = text[i]
			}
			b.WriteByte(c)
			keep = b.Len()
			continue
		case !quoted && (c == '#' || c == ';'):
			_, rest, _ = strings.Cut(text[i:], "\n")
			return b.String()[:keep], rest
		case !quoted && (c == ' ' || c == '\t'):
			if b.Len() > 0 {
				b.WriteByte(c)
			}
			continue
		}
		b.WriteByte(c)
		keep = b.Len()
	}
	return b.String()[:keep], strings.TrimPrefix(text[i:], "\n")
}
