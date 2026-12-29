// Package cli is the command line client of Gocker, for people and for scripts.
// It talks to the panel's API with an API key and shares no state with a panel on the same machine.
package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"

	"github.com/boracomet/gocker/internal/core"
)

// Exit codes.
const (
	exitFailed = 1
	exitUsage  = 2
)

// Env is everything a command gets from outside.
type Env struct {
	Args           []string // without the program's name
	Stdin          io.Reader
	Stdout, Stderr io.Writer
	Version        string
	// LocalToken returns the trusted running file and a new key for the panel on this machine.
	LocalToken func(ctx context.Context) (runningFile, token string, err error)
}

// ExitError carries the exit code. What went wrong was already printed, so the caller only has to exit.
type ExitError struct{ Code int }

func (e *ExitError) Error() string { return fmt.Sprintf("exit code %d", e.Code) }

// Run runs one command. handled is false for words that are not commands of this client.
// The error is an *ExitError, or nil.
func Run(ctx context.Context, env Env) (handled bool, err error) {
	return newSession(env).run(ctx)
}

// Commands lists the commands with one line each, in the language of the person.
func Commands() string { return summary(Locale()) }

// usageError is a command that was written in a way we do not understand.
type usageError struct{ text core.Text }

func (e *usageError) Error() string { return e.text.EN }

func misused(enFormat, trFormat string, args ...any) error {
	return &usageError{core.Tf(enFormat, trFormat, args...)}
}

// problem is an error of the client itself with a sentence for people.
func problem(code, enFormat, trFormat string, args ...any) *core.Error {
	return &core.Error{Code: code, Message: core.Tf(enFormat, trFormat, args...)}
}

func (s *session) run(ctx context.Context) (bool, error) {
	if len(s.Args) == 0 {
		return false, nil
	}
	all := commands()
	i := slices.IndexFunc(all, func(c command) bool { return c.name == s.Args[0] })
	if i < 0 {
		return false, nil
	}
	c := all[i]
	in, err := parse(c, s.Args[1:])
	switch {
	case err != nil:
	case in.help:
		s.write(s.out, c.help(s.locale))
	default:
		err = c.run(s, ctx, in)
	}
	if s.panel != nil {
		s.panel.http.CloseIdleConnections()
	}
	if err == nil && s.out.err != nil {
		err = s.outputError()
	}
	return true, s.report(c, err)
}

func (s *session) outputError() error {
	return problem("output", "The output could not be written. Is the disk full?", "Çıktı yazılamadı. Disk dolu olabilir mi?").With(s.out.err)
}

// report prints an error and turns it into the exit code.
func (s *session) report(c command, err error) error {
	var exit *ExitError
	var usage *usageError
	var known *core.Error
	switch {
	case err == nil:
		return nil
	case errors.As(err, &exit):
		return exit
	case errors.As(err, &usage):
		s.warn(usage.text)
		s.note(core.Tf("Usage: gocker %s\nMore:  gocker %s --help", "Kullanım: gocker %s\nAyrıntı:  gocker %s --help", c.usage, c.name))
		return &ExitError{exitUsage}
	case errors.As(err, &known) && !known.Message.IsZero():
		s.warn(known.Message)
	case errors.Is(err, context.Canceled):
		s.note(core.T("Stopped.", "Durduruldu."))
	default:
		s.warn(core.T("Something unexpected went wrong. Please try again.", "Beklenmeyen bir sorun oldu. Lütfen tekrar deneyin."))
	}
	return &ExitError{exitFailed}
}
