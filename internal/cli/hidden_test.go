package cli

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"testing/iotest"
)

const pem = "-----BEGIN TEST KEY-----\nMIIE\nabcd\n-----END TEST KEY-----\n"

func pasted(text string) string {
	return "\x1b[200~" + strings.ReplaceAll(text, "\n", "\r") + pasteEnd
}

func TestReadKeys(t *testing.T) {
	const most = 100
	for name, c := range map[string]struct {
		in, want string
		err      error
	}{
		"typed":                           {"hunter2\r", "hunter2", nil},
		"line feed":                       {"hunter2\n", "hunter2", nil},
		"nothing":                         {"\r", "", nil},
		"spaces and tabs stay":            {" a\tb \r", " a\tb ", nil},
		"corrected":                       {"abç\x7f\x7fx\x08y\r", "ay", nil},
		"started again":                   {"wrong\x15right\r", "right", nil},
		"arrows and function keys":        {"a\x1b[D\x1bOP\x1b[15~\x1b[[Ab\x1bxc\r", "abc", nil},
		"Esc and Enter":                   {"a\x1b\r", "a", nil},
		"other control characters":        {"a\x00\x01\x04b\r", "ab", nil},
		"marked paste":                    {pasted(pem) + "\r", strings.TrimSuffix(pem, "\n"), nil},
		"marked paste between typed text": {"x" + pasted("1\n2") + "y\r", "x1\n2y", nil},
		"Windows line breaks":             {"\x1b[200~a\r\nb" + pasteEnd + "\r", "a\nb", nil},
		"two pastes":                      {pasted("a") + pasted("b") + "\r", "ab", nil},
		"paste without marks":             {strings.ReplaceAll(pem, "\n", "\r"), "", errSeveralLines},
		"one line with its end":           {"key\r\n", "key", nil},
		"just short enough":               {strings.Repeat("x", most) + "\r", strings.Repeat("x", most), nil},
		"too long":                        {strings.Repeat("x", most+1) + "\r", "", errTooLong},
		"too long, one removed":           {strings.Repeat("x", most+2) + "\x7f\r", "", errTooLong},
		"paste a little too long":         {pasted(strings.Repeat("x", most+1)) + "\r", "", errTooLong},
		"paste far too long":              {pasted(strings.Repeat("x\n", 9000)) + "\r", "", errTooLong},
		"Ctrl+C":                          {"abc\x03", "", context.Canceled},
		"Ctrl+D":                          {"\x04", "", io.EOF},
		"terminal closed":                 {"abc", "", io.EOF},
	} {
		for way, slow := range map[string]bool{"at once": false, "byte by byte": true} {
			text := strings.NewReader(c.in)
			var in io.Reader = text
			if slow {
				in = iotest.OneByteReader(text)
			}
			got, err := readKeys(in, func() bool { return text.Len() > 0 }, most)
			if got != c.want || !errors.Is(err, c.err) || c.err == nil && err != nil {
				t.Errorf("%s, %s: %q, %v", name, way, got, err)
			}
			if text.Len() > 0 {
				t.Errorf("%s, %s: %d bytes are left for the shell", name, way, text.Len())
			}
		}
	}
}
