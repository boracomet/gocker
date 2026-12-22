package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"
)

const esc = 0x1b

// clean removes everything that could take over a terminal or put text in another order than it was written.
// Line breaks and tabs stay. With colours it also keeps codes that only change how text looks, and ends them
// with the text, so one line cannot paint the next.
func clean(s string, colours bool) string {
	s = strings.ToValidUTF8(s, "\uFFFD")
	if strings.IndexFunc(s, unsafeRune) < 0 {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	painted := false
	for len(s) > 0 {
		r, n := utf8.DecodeRuneInString(s)
		switch {
		case r == esc || r >= 0x80 && r <= 0x9f:
			n = sequence(s)
			if colours && isColour(s[:n]) {
				b.WriteString(s[:n])
				painted = true
			}
		case !unsafeRune(r):
			b.WriteRune(r)
		}
		s = s[n:]
	}
	if painted {
		b.WriteString(reset)
	}
	return b.String()
}

func unsafeRune(r rune) bool {
	return r != '\n' && r != '\t' && (unicode.IsControl(r) || reorders(r))
}

// reorders reports the invisible characters that change the direction of text or break lines.
func reorders(r rune) bool {
	switch {
	case r >= 0x202a && r <= 0x202e, r >= 0x2066 && r <= 0x2069, r == 0x200e, r == 0x200f, r == 0x061c, r == 0x2028, r == 0x2029:
		return true
	}
	return false
}

// sequence is the length of the control sequence s starts with (ECMA-48). s starts with ESC or a C1 control.
func sequence(s string) int {
	kind, at := byte(0), 2
	if s[0] == esc {
		if len(s) == 1 {
			return 1
		}
		kind = s[1]
	} else {
		kind = s[1] - 0x40 // the one-character form: U+009B is ESC [
	}
	switch kind {
	case '[':
		for at < len(s) && s[at] >= 0x20 && s[at] <= 0x3f {
			at++
		}
		if at < len(s) && s[at] >= 0x40 && s[at] <= 0x7e {
			at++
		}
		return at
	case ']', 'P', 'X', '^', '_': // a text for the terminal itself: a title, the clipboard, a link
		for i := at; i < len(s); i++ {
			switch {
			case s[i] == 0x07:
				return i + 1
			case s[i] == esc && i+1 < len(s) && s[i+1] == '\\', s[i] == 0xc2 && i+1 < len(s) && s[i+1] == 0x9c:
				return i + 2
			}
		}
		return at // never ended: drop only its start
	}
	if s[0] != esc {
		return 2
	}
	at = 1
	for at < len(s) && s[at] >= 0x20 && s[at] <= 0x2f {
		at++
	}
	if at < len(s) && s[at] >= 0x30 && s[at] <= 0x7e {
		at++
	}
	return at
}

// isColour accepts ESC [ digits m and nothing else.
func isColour(seq string) bool {
	return len(seq) >= 3 && len(seq) <= 40 && seq[0] == esc && seq[1] == '[' && seq[len(seq)-1] == 'm' &&
		strings.Trim(seq[2:len(seq)-1], "0123456789;:") == ""
}

// word makes one line out of a name or value that goes into a sentence.
func word(s string) string {
	return strings.Join(strings.Fields(clean(s, false)), " ")
}

const maxDepth = 20 // the panel's answers have fewer than 10 levels

var errTooDeep = errors.New("too many levels")

// cleanJSON indents an answer. JSON itself escapes most control characters; the rest is escaped here.
func cleanJSON(raw []byte) (string, error) {
	if depth(raw) > maxDepth {
		return "", errTooDeep // every level adds spaces to every line below it: a small answer could fill the memory
	}
	var b bytes.Buffer
	if err := json.Indent(&b, bytes.TrimSpace(raw), "", "  "); err != nil {
		return "", err
	}
	return escapeUnsafe(b.String()), nil
}

// depth is how many levels JSON has.
func depth(raw []byte) int {
	most, now, text := 0, 0, false
	for i := 0; i < len(raw); i++ {
		switch c := raw[i]; {
		case text && c == '\\':
			i++
		case c == '"':
			text = !text
		case text:
		case c == '{' || c == '[':
			now++
			most = max(most, now)
		case c == '}' || c == ']':
			now--
		}
	}
	return most
}

func escapeUnsafe(s string) string {
	s = strings.ToValidUTF8(s, "\uFFFD")
	if strings.IndexFunc(s, unsafeRune) < 0 {
		return s
	}
	var b strings.Builder
	for _, r := range s {
		if unsafeRune(r) {
			fmt.Fprintf(&b, `\u%04x`, r)
		} else {
			b.WriteRune(r)
		}
	}
	return b.String()
}
