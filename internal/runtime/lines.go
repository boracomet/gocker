package runtime

import (
	"bytes"
	"io"
	"strings"
	"time"
	"unicode"

	"github.com/boracomet/gocker/internal/lazyre"
)

// maxLine bounds the input and output of a single log record. Keep it below the
// deploy masker's line buffer, leaving room for timestamps and service names.
const maxLine = 32 << 10

// ansi matches terminal colours, cursor movement and window titles.
var ansi = lazyre.New("\x1b(?:\\[[0-?]*[ -/]*[@-~]|\\][^\x07\x1b]*(?:\x07|\x1b\\\\)|[@-Z\\\\-_])")

// cleanLine turns raw program output into plain text for the panel.
func cleanLine(b []byte) string {
	b = bytes.TrimRight(b, "\r\n")
	if bytes.IndexByte(b, 0x1b) >= 0 {
		b = ansi.ReplaceAll(b, nil)
	}
	// Progress bars rewrite the line with \r: only the last state is worth reading.
	if i := bytes.LastIndexByte(b, '\r'); i >= 0 {
		b = b[i+1:]
	}
	s := strings.ToValidUTF8(string(b), "\uFFFD")
	return strings.Map(func(r rune) rune {
		if r != '\t' && unicode.IsControl(r) {
			return -1
		}
		return r
	}, s)
}

// lineWriter splits what is written into clean lines and hands them on one at a time.
type lineWriter struct {
	emit    func(line string) error
	buf     []byte
	skip    bool
	stamped bool
}

// toLines writes clean lines to w.
func toLines(w io.Writer) *lineWriter {
	return &lineWriter{emit: func(l string) error {
		_, err := io.WriteString(w, l+"\n")
		return err
	}}
}

func (l *lineWriter) Write(p []byte) (int, error) {
	n := len(p)
	for len(p) > 0 {
		i := bytes.IndexByte(p, '\n')
		part := p
		if i >= 0 {
			part, p = p[:i], p[i+1:]
		} else {
			p = nil
		}
		if !l.skip {
			room := maxLine - len(l.buf)
			l.buf = append(l.buf, part[:min(room, len(part))]...)
			l.skip = len(part) > room
		}
		if i >= 0 {
			if err := l.flush(); err != nil {
				return 0, err
			}
		}
	}
	return n, nil
}

func (l *lineWriter) flush() error {
	var stamp string
	b := l.buf
	if l.stamped {
		// Keep the engine's timestamp apart from the text, even if the
		// text is omitted or a carriage return rewrites it.
		if i := bytes.IndexByte(b, ' '); i >= 20 && i <= len(time.RFC3339Nano) {
			if _, err := time.Parse(time.RFC3339Nano, string(b[:i])); err == nil {
				stamp, b = string(b[:i+1]), b[i+1:]
			}
		}
	}
	line := "…"
	// An artificial newline (or a cut prefix) could expose part of a
	// secret before the downstream masker sees the whole value.
	if !l.skip {
		if clean := cleanLine(b); len(stamp)+len(clean) <= maxLine {
			line = clean
		}
	}
	l.buf, l.skip = l.buf[:0], false
	return l.emit(stamp + line)
}

// Flush hands on a last line that has no line end.
func (l *lineWriter) Flush() error {
	if len(l.buf) == 0 {
		return nil
	}
	return l.flush()
}
