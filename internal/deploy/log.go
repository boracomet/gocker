package deploy

import (
	"bufio"
	"bytes"
	"context"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/events"
	"github.com/boracomet/gocker/internal/lazyre"
)

const (
	maxLogFile = 5 << 20
	maxLine    = 16 << 10
	maskText   = "••••••"
	minMask    = 6 // shorter values would hide half of every log
)

// ansi matches the colour and cursor codes build tools write for terminals.
var ansi = lazyre.New(`\x1b(?:\[[0-9;:?<=>]*[ -/]*[@-~]|\][^\x07\x1b]*(?:\x07|\x1b\\)?|[@-Z\\-_])`)

// newMask hides the values of secret variables; nil when there are none.
func newMask(env []core.EnvVar) *strings.Replacer {
	var hide []string
	for _, v := range env {
		if !v.Secret {
			continue
		}
		for line := range strings.Lines(v.Value) { // logs come line by line
			if line = strings.TrimSpace(line); len(line) >= minMask {
				hide = append(hide, line)
			}
		}
	}
	if len(hide) == 0 {
		return nil
	}
	// The longest first, so a value that contains another one is hidden completely.
	slices.SortFunc(hide, func(a, b string) int { return len(b) - len(a) })
	pairs := make([]string, 0, 2*len(hide))
	for _, h := range hide {
		pairs = append(pairs, h, maskText)
	}
	return strings.NewReplacer(pairs...)
}

// lineWriter turns raw output into clean lines without secrets. Its memory is bounded.
type lineWriter struct {
	mask *strings.Replacer
	emit func(line string)
	buf  []byte
	skip bool // the rest of a line that was too long

	stamped bool      // every line starts with its time, which does not belong to the text
	at      time.Time // of the last line that had one
}

// lineRoom leaves space for a whole secret behind maxLine, so one that crosses the limit is recognised before the cut.
const lineRoom = maxLine + maxEnvValue

func (w *lineWriter) Write(p []byte) (int, error) {
	n := len(p)
	for len(p) > 0 {
		i := bytes.IndexByte(p, '\n')
		part := p
		if i >= 0 {
			part, p = p[:i], p[i+1:]
		} else {
			p = nil
		}
		if !w.skip {
			room := lineRoom - len(w.buf)
			w.buf = append(w.buf, part[:min(room, len(part))]...)
			w.skip = len(part) > room
		}
		if i >= 0 {
			w.flush()
		}
	}
	return n, nil
}

// flush emits what is there as a line.
func (w *lineWriter) flush() {
	if len(w.buf) > 0 || w.skip {
		w.emit(w.clean(string(w.buf)))
	}
	w.buf, w.skip = w.buf[:0], false
}

func (w *lineWriter) clean(s string) string {
	s = strings.TrimRight(s, "\r")
	s = s[strings.LastIndexByte(s, '\r')+1:] // a progress bar writes over itself: keep its last state
	s = ansi.ReplaceAllString(strings.ToValidUTF8(s, "\uFFFD"), "")
	s = strings.Map(func(r rune) rune {
		if r != '\t' && unicode.IsControl(r) {
			return -1
		}
		return r
	}, s)
	if w.stamped {
		s = w.cutStamp(s)
	}
	if w.mask != nil {
		s = w.mask.Replace(s)
	}
	if len(s) > maxLine {
		s = strings.ToValidUTF8(s[:maxLine], "") + "…"
	}
	return s
}

func (w *lineWriter) Close() error { w.flush(); return nil }

// Lines returns a writer for what a command prints inside an app: emit gets clean lines without the app's secrets.
func (s *Service) Lines(ctx context.Context, appID string, emit func(line string)) (io.WriteCloser, error) {
	mask, err := s.maskOf(ctx, appID)
	if err != nil {
		return nil, err
	}
	return &lineWriter{mask: mask, emit: emit}, nil
}

// logLine is one line of a live log.
type logLine struct {
	Line string `json:"line"`
}

// deployLog is the log of one deployment: a file, and a message for everybody who watches.
type deployLog struct {
	mu     sync.Mutex
	f      *os.File
	size   int
	full   bool
	locale string
	lines  lineWriter
	notify func(line string)
}

func (s *Service) logPath(deploymentID string) string {
	return filepath.Join(s.o.DataDir, "logs", "deploy", deploymentID+".log")
}

func (s *Service) removeLog(deploymentID string) {
	if err := os.Remove(s.logPath(deploymentID)); err != nil && !os.IsNotExist(err) {
		slog.Warn("old log not removed", "deployment", deploymentID, "err", err)
	}
}

func (s *Service) openLog(deploymentID, locale string, mask *strings.Replacer, more bool) (*deployLog, error) {
	path := s.logPath(deploymentID)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	how := os.O_CREATE | os.O_WRONLY | os.O_TRUNC
	if more { // the version waited after it was built
		how = os.O_CREATE | os.O_WRONLY | os.O_APPEND
	}
	f, err := os.OpenFile(path, how, 0o600)
	if err != nil {
		return nil, err
	}
	topic := events.DeployTopic(deploymentID)
	l := &deployLog{f: f, locale: locale, notify: func(line string) {
		s.o.Bus.Publish(topic, events.Message{Event: "log", Data: logLine{line}})
	}}
	l.lines = lineWriter{mask: mask, emit: l.add}
	return l, nil
}

// Write takes the raw output of a build.
func (l *deployLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.lines.Write(p)
}

// Say writes one of Gocker's own sentences, in the language of the person who deploys.
func (l *deployLog) Say(t core.Text) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.lines.flush()
	_, _ = l.lines.Write([]byte("» " + strings.ReplaceAll(t.In(l.locale), "\n", " ") + "\n"))
}

// copyTail copies the end of another log.
func (l *deployLog) copyTail(r io.Reader) {
	limited := &io.LimitedReader{R: r, N: 256 << 10}
	_, _ = io.Copy(l, limited)
	l.mu.Lock()
	defer l.mu.Unlock()
	if limited.N == 0 {
		// The byte limit may have left only part of a secret in the last line.
		l.lines.buf, l.lines.skip = l.lines.buf[:0], false
	}
	l.lines.flush()
}

func (l *deployLog) Close() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.lines.flush()
	if err := l.f.Close(); err != nil {
		slog.Warn("deployment log not closed", "err", err)
	}
}

// add stores a finished line. It runs with mu held.
func (l *deployLog) add(line string) {
	if l.full {
		return
	}
	if l.size+len(line)+1 > maxLogFile {
		l.full = true
		line = "» " + core.T("This log became too long, so the rest is not kept.", "Bu günlük çok uzadığı için devamı saklanmıyor.").In(l.locale)
	}
	n, err := l.f.WriteString(line + "\n")
	l.size += n
	if err != nil {
		l.full = true
		slog.Error("deployment log not written", "err", err)
		return
	}
	l.notify(line)
}

// readLogEnd returns whole lines from the last limit bytes of a deployment's log; "" when there is none.
func (s *Service) readLogEnd(deploymentID string, limit int64) (string, error) {
	f, err := os.Open(s.logPath(deploymentID))
	if os.IsNotExist(err) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return "", err
	}
	from := max(st.Size()-limit, 0)
	b, err := io.ReadAll(io.NewSectionReader(f, from, limit))
	if err != nil {
		return "", err
	}
	if from > 0 {
		b = b[bytes.IndexByte(b, '\n')+1:]
	}
	return string(b), nil
}

// follower reads a growing log file line by line and never returns a line twice.
type follower struct {
	path string
	f    *os.File
	pos  int64
}

// next calls line for every whole line that was added since the last call. It stops early when line returns false.
func (t *follower) next(line func(string) bool) (bool, error) {
	if t.f == nil {
		f, err := os.Open(t.path)
		if os.IsNotExist(err) {
			return true, nil // not started yet
		}
		if err != nil {
			return false, err
		}
		t.f = f
	}
	r := bufio.NewReaderSize(io.NewSectionReader(t.f, t.pos, maxLogFile+2*maxLine), 32<<10)
	for {
		s, err := r.ReadString('\n')
		if err != nil { // the end, or a line that is being written right now: next time
			if err == io.EOF {
				err = nil
			}
			return true, err
		}
		t.pos += int64(len(s))
		if !line(strings.TrimSuffix(s, "\n")) {
			return false, nil
		}
	}
}

func (t *follower) close() {
	if t.f != nil {
		_ = t.f.Close()
	}
}

// localeOf is the language somebody chose, English when unknown.
func (s *Service) localeOf(ctx context.Context, userID string) string {
	var locale string
	_ = s.st.DB.QueryRowContext(ctx, `SELECT locale FROM users WHERE id=?`, userID).Scan(&locale)
	return locale
}
