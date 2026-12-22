//go:build darwin || linux

package cli

import (
	"context"
	"io"
	"os"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
	"golang.org/x/term"

	"github.com/boracomet/gocker/internal/core"
)

// A real terminal, because its line mode is what cut long values and gave the other lines of a paste to the shell.
func TestHiddenAnswerOnATerminal(t *testing.T) {
	long := strings.Repeat("0123456789abcdef", 1000) // macOS stops at 1024 bytes in a line, Linux at 4095
	for name, c := range map[string]struct {
		typed, want string
		err         bool
	}{
		"long value":          {long + "\r", long, false},
		"marked paste":        {pasted(pem+long) + "\r", pem + long, false},
		"paste without marks": {strings.ReplaceAll(pem+long, "\n", "\r"), "", true},
		"Ctrl+C":              {"abc\x03", "", true},
	} {
		t.Run(name, func(t *testing.T) {
			person, terminal := openTerminal(t)
			before, err := term.GetState(int(terminal.Fd()))
			if err != nil {
				t.Fatal(err)
			}
			t.Setenv("TERM", "xterm")
			s := newSession(Env{Stdin: terminal, Stdout: io.Discard, Stderr: terminal})
			if !s.keyboard {
				t.Fatal("this is a terminal")
			}
			screen := make(chan string, 1)
			go func() {
				var seen strings.Builder
				room := make([]byte, 4096)
				for typed := false; !strings.Contains(seen.String(), marksOff); {
					n, err := person.Read(room)
					if err != nil {
						break
					}
					seen.Write(room[:n])
					if !typed && strings.Contains(seen.String(), "Question?") {
						typed = true
						go func() { _, _ = io.WriteString(person, c.typed) }()
					}
				}
				screen <- seen.String()
				_, _ = io.Copy(io.Discard, person) // closing waits for a reader
			}()
			ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
			defer cancel()
			s.locale = "en"
			got, err := s.secret(ctx, core.T("Question?", ""), nil)
			if got != c.want || (err != nil) != c.err {
				t.Errorf("%d bytes, %v", len(got), err)
			}
			if arrives(terminal, 0) {
				t.Error("something is left for the shell")
			}
			if after, err := term.GetState(int(terminal.Fd())); err != nil || *after != *before {
				t.Errorf("the terminal is not as it was: %v", err)
			}
			if seen := <-screen; !strings.Contains(seen, marksOn) || strings.Contains(seen, "0123") || strings.Contains(seen, "BEGIN") {
				t.Errorf("the screen showed %.200q", seen)
			}
		})
	}
}

// openTerminal makes a pair: what is written to one end is typed at the other.
func openTerminal(t *testing.T) (person, terminal *os.File) {
	t.Helper()
	person, err := os.OpenFile("/dev/ptmx", os.O_RDWR, 0)
	if err != nil {
		t.Skip("no terminal can be made here: ", err)
	}
	t.Cleanup(func() { _ = person.Close() })
	name, err := terminalName(int(person.Fd()))
	if err != nil {
		t.Skip("no terminal can be made here: ", err)
	}
	if terminal, err = os.OpenFile(name, os.O_RDWR|unix.O_NOCTTY, 0); err != nil {
		t.Skip("no terminal can be made here: ", err)
	}
	t.Cleanup(func() { _ = terminal.Close() })
	return person, terminal
}
