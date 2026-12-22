package cli

import (
	"bytes"
	"context"
	"io"
	"os"
	"strings"
	"time"
	"unicode/utf8"

	"golang.org/x/term"
)

// Terminals mark a paste with these when they are asked to (bracketed paste, known from xterm).
const (
	marksOn    = "\x1b[?2004h"
	marksOff   = "\x1b[?2004l"
	pasteBegin = "[200~" // after ESC
	pasteEnd   = "\x1b[201~"

	pasteGap = 100 * time.Millisecond // the longest wait between two pieces of one paste
)

// Control characters of a terminal in raw mode.
const (
	ctrlC, ctrlD, ctrlH, ctrlU, backspace = 0x03, 0x04, 0x08, 0x15, 0x7f
)

// raw makes the terminal hand over every key at once and show none, until restore is called.
// Its line mode will not do for secrets: a line may only have 1024 bytes on macOS and 4095 on Linux, and the other
// lines of a paste would go to the shell, which runs them and keeps them in its history.
func (s *session) raw() (restore func(), err error) {
	f, ok := s.Stdin.(*os.File)
	if !ok {
		return func() {}, nil
	}
	state, err := term.MakeRaw(int(f.Fd()))
	if err != nil {
		return nil, err
	}
	screen, ok := s.Stderr.(*os.File)
	marks := ok && s.err.screen && understandsColour(screen)
	if marks {
		_, _ = io.WriteString(screen, marksOn)
	}
	return func() {
		if marks {
			_, _ = io.WriteString(screen, marksOff)
		}
		_ = term.Restore(int(f.Fd()), state)
	}, nil
}

// readTerminal reads a hidden answer from a terminal in raw mode.
func readTerminal(f *os.File) (string, error) {
	return readKeys(f, func() bool { return arrives(f, pasteGap) }, maxValue)
}

// keys reads a terminal in raw mode.
type keys struct {
	in    io.Reader
	more  func() bool // something is waiting, or comes within a moment
	limit int
	buf   []byte
	room  [4096]byte
}

// readKeys reads until Enter. A marked paste is taken as it is, with its line breaks.
func readKeys(in io.Reader, more func() bool, limit int) (string, error) {
	k := &keys{in: in, more: more, limit: limit}
	var value []byte
	long := false
	for {
		c, err := k.next()
		if err != nil {
			return "", err
		}
		switch {
		case c == '\r' || c == '\n':
			switch {
			case k.rest(): // a paste without marks: we cannot tell where it ends
				return "", errSeveralLines
			case long:
				return "", errTooLong
			}
			return strings.TrimSuffix(string(value), "\n"), nil // files end with a line break, values do not
		case c == ctrlC:
			k.rest()
			return "", context.Canceled
		case c == ctrlD && len(value) == 0:
			k.rest()
			return "", io.EOF
		case c == ctrlU:
			value, long = value[:0], false
		case c == backspace || c == ctrlH:
			_, n := utf8.DecodeLastRune(value)
			value = value[:len(value)-n]
		case c == esc:
			key, err := k.escape()
			if err == nil && key == pasteBegin {
				var text []byte
				text, err = k.paste()
				value = append(value, text...)
			}
			if err != nil {
				return "", err
			}
		case c >= ' ' || c == '\t':
			value = append(value, c)
		}
		if len(value) > limit {
			value, long = value[:limit], true // go on reading: the rest must not reach the shell
		}
	}
}

func (k *keys) fill() error {
	n, err := k.in.Read(k.room[:])
	k.buf = k.room[:n]
	if n > 0 {
		return nil
	}
	if err == nil {
		err = io.ErrNoProgress
	}
	return err
}

func (k *keys) next() (byte, error) {
	if len(k.buf) == 0 {
		if err := k.fill(); err != nil {
			return 0, err
		}
	}
	c := k.buf[0]
	k.buf = k.buf[1:]
	return c, nil
}

// rest throws away what is still waiting, because after us the shell would get it.
// It reports whether that was more than the end of a line.
func (k *keys) rest() (text bool) {
	for {
		text = text || len(bytes.Trim(k.buf, "\r\n")) > 0
		k.buf = nil
		if !k.more() || k.fill() != nil {
			return text
		}
	}
}

// escape reads what follows ESC: an arrow or another special key, or the mark of a paste (ECMA-48).
func (k *keys) escape() (string, error) {
	if len(k.buf) == 0 && !k.more() {
		return "", nil // the Esc key itself
	}
	c, err := k.next()
	if err != nil {
		return "", err
	}
	switch {
	case c < ' ': // Esc and then Enter or Ctrl+C
		k.buf = append([]byte{c}, k.buf...)
		return "", nil
	case c == 'O': // one more character follows
		c, err = k.next()
		return "O" + string(rune(c)), err
	case c != '[':
		return string(rune(c)), nil
	}
	key := []byte{c}
	for len(key) < 32 {
		if c, err = k.next(); err != nil {
			return "", err
		}
		key = append(key, c)
		if c >= '@' && c <= '~' && string(key) != "[[" { // the Linux console sends ESC [ [ A for F1
			break
		}
	}
	return string(key), nil
}

// paste reads up to the mark at the end. Terminals send the line breaks of a paste as the Enter key.
func (k *keys) paste() ([]byte, error) {
	var text []byte
	for !bytes.HasSuffix(text, []byte(pasteEnd)) {
		c, err := k.next()
		if err != nil {
			return nil, err
		}
		if text = append(text, c); len(text) > 2*k.limit+64 { // too long anyway: keep that fact and the end
			text = append(text[:k.limit*2+1], text[len(text)-len(pasteEnd):]...)
		}
	}
	text = bytes.TrimSuffix(text, []byte(pasteEnd))
	text = bytes.ReplaceAll(text, []byte("\r\n"), []byte("\n"))
	return bytes.ReplaceAll(text, []byte("\r"), []byte("\n")), nil
}
