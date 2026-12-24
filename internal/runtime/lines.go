package runtime

import (
	"bytes"
	"io"
	"strings"
	"unicode"

	"github.com/boracomet/gocker/internal/lazyre"
)

// maxLine is where a line without an end is cut, so that no output can grow a buffer without limit.
const maxLine = 16 << 10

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
	emit func(line string) error
	buf  []byte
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
		if i < 0 {
			take := min(len(p), maxLine-len(l.buf))
			l.buf = append(l.buf, p[:take]...)
			p = p[take:]
			if len(l.buf) < maxLine {
				continue
			}
		} else {
			take := min(i, maxLine-len(l.buf))
			l.buf = append(l.buf, p[:take]...)
			p = p[take:]
			if take == i {
				p = p[1:]
			}
		}
		if err := l.flush(); err != nil {
			return 0, err
		}
	}
	return n, nil
}

func (l *lineWriter) flush() error {
	err := l.emit(cleanLine(l.buf))
	l.buf = l.buf[:0]
	return err
}

// Flush hands on a last line that has no line end.
func (l *lineWriter) Flush() error {
	if len(l.buf) == 0 {
		return nil
	}
	return l.flush()
}
