package service

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/boracomet/gocker/internal/lazyre"
)

// ErrManual says that this system has no way to keep a service that does not start with the machine.
var ErrManual = errors.New("this system cannot keep a service without starting it with the machine")

// Boot is about one question: does the installed service start together with the machine? Whether it runs at this
// moment is another one, and changing the answer here neither starts nor stops it.
type Boot struct {
	Platform string // as the service library calls it
	Own      bool   // the service belongs to one person
	UID      int
	Script   string // the rc.d script of today; an older one on FreeBSD does not know the question

	root string // tests keep the files of SysV and OpenRC in a folder of their own
	run  func(name string, args ...string) (string, error)
}

const (
	name    = "gocker"
	rcdFile = "/usr/local/etc/rc.d/gocker"
)

func (b Boot) do(command string, args ...string) (string, error) {
	if b.run != nil {
		return b.run(command, args...)
	}
	out, err := exec.Command(command, args...).CombinedOutput()
	if err != nil {
		err = fmt.Errorf("%s %s: %w: %s", command, strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return string(out), err
}

func (b Boot) systemctl(args ...string) (string, error) {
	if b.Own {
		args = append([]string{"--user"}, args...)
	}
	return b.do("systemctl", args...)
}

func (b Boot) domain() string {
	if b.Own {
		return fmt.Sprintf("user/%d", b.UID)
	}
	return "system"
}

// launchd keeps the answer apart from the file of the service: "gocker" => disabled, or true on older systems.
var switchedOff = lazyre.New(`"` + name + `" => (disabled|true)`)

// On tells whether the installed service starts with the machine.
func (b Boot) On() (bool, error) {
	switch b.Platform {
	case "darwin-launchd":
		out, err := b.do("launchctl", "print-disabled", b.domain())
		return !switchedOff.MatchString(out), err
	case "linux-systemd":
		out, err := b.systemctl("is-enabled", name+".service")
		switch strings.TrimSpace(out) { // it also answers with an exit code when the service is off
		case "enabled", "enabled-runtime", "linked", "alias", "static", "indirect", "generated":
			return true, nil
		case "disabled", "masked", "masked-runtime":
			return false, nil
		}
		return false, err
	case "freebsd":
		if !b.asks() {
			return true, nil
		}
		_, err := b.do("service", name, "enabled")
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			return false, nil
		}
		return err == nil, err
	case "linux-openrc":
		on, err := filepath.Glob(b.root + "/etc/runlevels/*/" + name)
		return len(on) > 0, err
	case "linux-procd":
		_, err := b.do("/etc/init.d/"+name, "enabled")
		return err == nil, nil
	case "unix-systemv":
		on, err := filepath.Glob(b.root + "/etc/rc[2-5].d/S[0-9][0-9]" + name)
		return len(on) > 0, err
	case "windows-service":
		return windowsOn()
	}
	return true, nil
}

// Set changes it.
func (b Boot) Set(on bool) error {
	pick := func(yes, no string) string {
		if on {
			return yes
		}
		return no
	}
	var err error
	switch b.Platform {
	case "darwin-launchd":
		_, err = b.do("launchctl", pick("enable", "disable"), b.domain()+"/"+name)
	case "linux-systemd":
		_, err = b.systemctl(pick("enable", "disable"), name+".service")
	case "freebsd":
		if !b.asks() {
			if on {
				return nil
			}
			if err := os.WriteFile(b.root+rcdFile, []byte(b.Script), 0o755); err != nil {
				return err
			}
		}
		_, err = b.do("service", name, pick("enable", "disable"))
	case "linux-openrc":
		if on {
			_, err = b.do("rc-update", "add", name, "default")
			break
		}
		in, _ := filepath.Glob(b.root + "/etc/runlevels/*/" + name)
		for _, f := range in { // "--all" removes it as well, but then counts every other level as a failure
			_, one := b.do("rc-update", "del", name, filepath.Base(filepath.Dir(f)))
			err = errors.Join(err, one)
		}
	case "linux-procd":
		_, err = b.do("/etc/init.d/"+name, pick("enable", "disable"))
	case "unix-systemv":
		err = b.links(on)
	case "windows-service":
		err = windowsSet(on)
	default:
		if !on {
			err = ErrManual
		}
	}
	return err
}

// asks reports whether the rc.d script looks at gocker_enable. Gocker 0.2 and before wrote one that always starts.
func (b Boot) asks() bool {
	raw, err := os.ReadFile(b.root + rcdFile)
	return err == nil && strings.Contains(string(raw), "rcvar=")
}

func (b Boot) links(on bool) error {
	old, err := filepath.Glob(b.root + "/etc/rc[2-5].d/S[0-9][0-9]" + name)
	if err != nil || on && len(old) > 0 {
		return err
	}
	for _, f := range old {
		err = errors.Join(err, os.Remove(f))
	}
	if !on {
		return err
	}
	made := 0
	for _, level := range []string{"2", "3", "4", "5"} { // not every system has all of them
		var one error
		if one = os.Symlink("/etc/init.d/"+name, b.root+"/etc/rc"+level+".d/S50"+name); one == nil {
			made++
		}
		err = errors.Join(err, one)
	}
	if made > 0 {
		return nil
	}
	return err
}

// Awake calls start, which starts the service, also when that does not start with the machine: launchd refuses a
// service that is switched off.
func (b Boot) Awake(start func() error) error {
	if b.Platform != "darwin-launchd" {
		return start()
	}
	if on, err := b.On(); err != nil || on {
		return start()
	}
	if err := b.Set(true); err != nil {
		return err
	}
	return errors.Join(start(), b.Set(false))
}

// Forget takes back what Set left behind outside of the service itself, before that is removed.
func (b Boot) Forget() {
	switch b.Platform {
	case "darwin-launchd":
		_ = b.Set(true)
	case "freebsd":
		_, _ = b.do("sysrc", "-x", name+"_enable") // it complains when nobody ever switched anything
	}
}

// ByHand is what starts, stops or restarts the service on a system whose own command would refuse while the service
// does not start with the machine. It is false where the service library does it well.
func (b Boot) ByHand(action string) (bool, error) {
	if b.Platform != "freebsd" {
		return false, nil
	}
	if b.run != nil {
		_, err := b.run("service", name, "one"+action)
		return true, err
	}
	// What this starts keeps the output open. With a pipe we would wait until Gocker ends, so it gets a file.
	said, err := os.CreateTemp("", "gocker-*")
	if err != nil {
		return true, err
	}
	defer func() { _, _ = said.Close(), os.Remove(said.Name()) }()
	c := exec.Command("service", name, "one"+action)
	c.Stderr = said
	if err := c.Run(); err != nil {
		text, _ := os.ReadFile(said.Name())
		return true, fmt.Errorf("service %s one%s: %w: %s", name, action, err, strings.TrimSpace(string(text)))
	}
	return true, nil
}
