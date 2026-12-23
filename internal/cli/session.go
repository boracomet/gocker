package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"strings"
	"time"

	"golang.org/x/term"

	"github.com/boracomet/gocker/internal/core"
)

const (
	reset  = "\x1b[0m"
	bold   = "\x1b[1m"
	faint  = "\x1b[2m"
	red    = "\x1b[31m"
	green  = "\x1b[32m"
	yellow = "\x1b[33m"
)

// session is one run of a command.
type session struct {
	Env
	locale   string
	out, err *sink
	keyboard bool // somebody can answer questions
	sudo     bool // the sign-in of root is used, not the one of the person who typed sudo
	panel    *panel

	// Replaced in tests.
	readHidden func() (string, error)
	lookup     func(ctx context.Context, host string) ([]netip.Addr, error)
	dial       func(ctx context.Context, network, addr string) (net.Conn, error)
	links      func() ([]link, error)
	desktop    func() bool
	browse     func(address string) error
	pause      func(try int) time.Duration // before connecting again
	every      time.Duration               // between two questions about a temporary address
	settle     time.Duration               // a live log that is silent this long has sent its earlier lines
}

func newSession(env Env) *session {
	if env.Stdin == nil {
		env.Stdin = strings.NewReader("")
	}
	s := &session{
		Env: env, locale: Locale(), out: newSink(env.Stdout), err: newSink(env.Stderr), sudo: throughSudo(),
		dial: (&net.Dialer{Timeout: 10 * time.Second}).DialContext, links: links, desktop: hasDesktop, browse: browse, every: 2 * time.Second, settle: 500 * time.Millisecond,
		pause: func(try int) time.Duration { return min(500*time.Millisecond<<(try-1), 8*time.Second) },
		lookup: func(ctx context.Context, host string) ([]netip.Addr, error) {
			return net.DefaultResolver.LookupNetIP(ctx, "ip", host)
		},
	}
	if f, ok := env.Stdin.(*os.File); ok && term.IsTerminal(int(f.Fd())) {
		s.keyboard = true
		s.readHidden = func() (string, error) { return readTerminal(f) }
	}
	return s
}

// sink remembers the first write error, so a full disk does not look like success.
type sink struct {
	w      io.Writer
	screen bool // a terminal
	colour bool
	err    error
}

func newSink(w io.Writer) *sink {
	k := &sink{w: w}
	if f, ok := w.(*os.File); ok && term.IsTerminal(int(f.Fd())) {
		k.screen = true
		k.colour = os.Getenv("NO_COLOR") == "" && understandsColour(f)
	}
	return k
}

func (k *sink) line(text string) {
	if _, err := io.WriteString(k.w, text+"\n"); err != nil && k.err == nil {
		k.err = err
	}
}

func (k *sink) paint(style, text string) string {
	if !k.colour || style == "" || text == "" {
		return text
	}
	return style + text + reset
}

// write prints finished text of our own.
func (s *session) write(k *sink, text string) { k.line(s.hide(strings.TrimRight(text, "\n"))) }

// put prints text that may hold something from the panel or from an app.
func (s *session) put(k *sink, style, text string) { s.write(k, k.paint(style, clean(text, false))) }

func (s *session) say(t core.Text)  { s.put(s.out, "", t.In(s.locale)) }
func (s *session) good(t core.Text) { s.put(s.out, green, t.In(s.locale)) }
func (s *session) note(t core.Text) { s.put(s.err, faint, t.In(s.locale)) }
func (s *session) warn(t core.Text) { s.put(s.err, red, t.In(s.locale)) }

func (s *session) text(en, tr string) string { return core.T(en, tr).In(s.locale) }

func (s *session) textf(enFormat, trFormat string, args ...any) string {
	return core.Tf(enFormat, trFormat, args...).In(s.locale)
}

// hide keeps the API key out of everything that is printed, also when an app or a panel repeats it.
func (s *session) hide(text string) string {
	if s.panel == nil || s.panel.token == "" {
		return text
	}
	return strings.ReplaceAll(text, s.panel.token, "••••••")
}

// writeJSON prints an answer for scripts.
func (s *session) writeJSON(raw []byte) error {
	text, err := cleanJSON(raw)
	if err != nil {
		return errNotGocker.With(err)
	}
	s.write(s.out, text)
	return nil
}

// wait returns early with ctx's error. The reading goroutine cannot be interrupted: it ends with its input.
func wait(ctx context.Context, read func() (string, error)) (string, error) {
	type answer struct {
		text string
		err  error
	}
	got := make(chan answer, 1)
	go func() {
		text, err := read()
		got <- answer{text, err}
	}()
	select {
	case a := <-got:
		var known *core.Error
		if a.err == nil || errors.As(a.err, &known) || errors.Is(a.err, context.Canceled) {
			return a.text, a.err
		}
		return "", errNothingTyped.With(a.err)
	case <-ctx.Done():
		return "", ctx.Err()
	}
}

// ask reads one line that may be seen.
func (s *session) ask(ctx context.Context, question core.Text) (string, error) {
	_, _ = fmt.Fprint(s.Stderr, question.In(s.locale)+" ")
	line, err := wait(ctx, func() (string, error) { return readLine(s.Stdin, 4<<10) })
	return strings.TrimSpace(line), err
}

// secret reads something nobody should see: hidden from the keyboard, else from standard input.
func (s *session) secret(ctx context.Context, question core.Text, read func() (string, error)) (string, error) {
	if !s.keyboard {
		return wait(ctx, read)
	}
	restore, err := s.raw()
	if err != nil {
		return "", errNothingTyped.With(err) // it would be shown while somebody types
	}
	_, _ = fmt.Fprint(s.Stderr, question.In(s.locale)+" ")
	text, err := wait(ctx, s.readHidden)
	restore()
	_, _ = fmt.Fprintln(s.Stderr)
	return text, err
}

var (
	errNothingTyped       = problem("nothing_typed", "Nothing was entered.", "Hiçbir şey girilmedi.")
	errSeveralLines       = problem("several_lines", "What you pasted has several lines, so it was not used.", "Yapıştırdığınız metin birkaç satırdan oluşuyor, bu yüzden kullanılmadı.")
	errTooLong      error = problem("too_long", "What you entered is too long.", "Girdiğiniz metin çok uzun.")
)

// readLine reads byte by byte, so what follows the line stays for the next reader.
func readLine(r io.Reader, limit int) (string, error) {
	var line []byte
	one := make([]byte, 1)
	for len(line) < limit {
		n, err := r.Read(one)
		if n == 1 {
			if one[0] == '\n' {
				return strings.TrimSuffix(string(line), "\r"), nil
			}
			line = append(line, one[0])
		}
		if err == io.EOF && len(line) > 0 {
			return strings.TrimSuffix(string(line), "\r"), nil
		}
		if err != nil {
			return "", err
		}
	}
	return "", errTooLong
}
