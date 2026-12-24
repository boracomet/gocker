package core

import (
	"context"
	"io"
)

// Execer is a Driver that can run a command inside a running instance.
type Execer interface {
	// Exec returns when the command has ended, with its exit code. When ctx ends first, the command is ended too.
	Exec(ctx context.Context, id string, s ExecSpec) (code int, err error)
}

// ExecSpec is one command. Nothing in it reaches a shell unless Cmd starts one.
type ExecSpec struct {
	Cmd  []string
	Env  []string // "KEY=value", on top of what the instance has
	User string   // "" is the user of the image

	Stdin          io.Reader // nil is empty. Not every system can tell the command where it ends, so send the length along.
	Stdout, Stderr io.Writer // nil drops the output

	TTY    bool     // a terminal: everything arrives on Stdout
	Size   TermSize // of the terminal at the start
	Resize <-chan TermSize
}

// Preparer is a Driver that can run a command in a new version before the version itself starts.
type Preparer interface {
	// Prepare runs cmd once with a shell and returns its exit code. The command has what the version will have: its
	// files, variables, folders and network. Nothing of it runs on afterwards, also when ctx ends first.
	Prepare(ctx context.Context, s InstanceSpec, cmd string, out io.Writer) (code int, err error)
}

// Sandboxer is a Driver that can start a copy of an app beside the real one, which does not notice it: without a
// network and with empty storage of its own.
type Sandboxer interface {
	// Sandbox returns the ID of the copy for Exec. drop removes it with everything in it, and can be called twice.
	Sandbox(ctx context.Context, s InstanceSpec) (id string, drop func(), err error)
}

// TermSize is the size of a terminal in characters.
type TermSize struct {
	Rows uint `json:"rows"`
	Cols uint `json:"cols"`
}
