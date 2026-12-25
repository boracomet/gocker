package cli

import (
	"context"
	"strings"

	"github.com/boracomet/gocker/internal/core"
)

// command describes one word of the command line. Its help is made from the same data as its parser.
type command struct {
	name     string
	usage    core.Text // without "gocker"
	about    core.Text // one line
	more     core.Text
	example  string
	options  []option
	min, max int  // words after the command; max < 0 = any number
	verbatim bool // what follows the first word is another command: its options are not ours
	run      func(*session, context.Context, input) error
}

type option struct {
	name  string // without dashes
	value string // what follows it, "" for a switch
	help  core.Text
}

// input is what was written after the command.
type input struct {
	words   []string
	options map[string]string
	help    bool
}

func (in input) has(option string) bool { _, ok := in.options[option]; return ok }

// parse accepts options before, between and after the words. It never repeats what was typed beyond the name
// of an option: a key or password may have ended up there by mistake.
func parse(c command, args []string) (input, error) {
	in := input{options: map[string]string{}}
	for len(args) > 0 {
		if c.verbatim && len(in.words) == 1 {
			if args[0] == "--" {
				args = args[1:]
			}
			in.words = append(in.words, args...)
			break
		}
		a := args[0]
		args = args[1:]
		if a == "--" {
			in.words = append(in.words, args...)
			break
		}
		if a == "-" || !strings.HasPrefix(a, "-") {
			in.words = append(in.words, a)
			continue
		}
		name, value, hasValue := strings.Cut(strings.TrimLeft(a, "-"), "=")
		if name == "help" || name == "h" {
			return input{help: true}, nil
		}
		o, ok := c.option(name)
		switch {
		case !ok:
			return in, misused("This command has no option called %s.", "Bu komutun %s adında bir seçeneği yok.", dashed(short(name, 20)))
		case o.value == "" && hasValue:
			return in, misused("%s takes no value.", "%s bir değer almaz.", dashed(name))
		case o.value != "" && !hasValue:
			if len(args) == 0 {
				return in, misused("Write a value after %s.", "%s seçeneğinden sonra bir değer yazın.", dashed(name))
			}
			value, args = args[0], args[1:]
		}
		in.options[name] = value
	}
	switch {
	case len(in.words) < c.min:
		return in, misused("Something is missing after “gocker %s”.", "“gocker %s” komutundan sonra bir şey eksik.", c.name)
	case c.max >= 0 && len(in.words) > c.max:
		return in, misused("There are more words than “gocker %s” understands.", "“gocker %s” komutunun anlayacağından fazla kelime var.", c.name)
	}
	return in, nil
}

func (c command) option(name string) (option, bool) {
	for _, o := range c.options {
		if o.name == name {
			return o, true
		}
	}
	return option{}, false
}

func dashed(name string) string {
	if len(name) == 1 {
		return "-" + name
	}
	return "--" + name
}
