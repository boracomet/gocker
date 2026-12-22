package security

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
)

// errNoSettings means that something answers for SSH, but its settings are not where we know them.
var errNoSettings = errors.New("no sshd_config found")

func isSSHD(l listener) bool { return l.process == "sshd" || l.process == "sshd.exe" }

// sshServer returns the settings of the SSH server that runs here, or nil and no error when there is none:
// settings that nobody uses are no danger. macOS always has the file, also with Remote Login turned off.
func sshServer(ctx context.Context, e *env) (*sshd, error) {
	c, err := readSSHD(e)
	ports := []string{"22"}
	if err == nil {
		ports = append(c.sshPorts(), ports...)
	}
	list, listErr := e.listeners(ctx)
	answers := slices.ContainsFunc(list, func(l listener) bool {
		return isSSHD(l) || !loopback(l.ip) && slices.Contains(ports, strconv.Itoa(int(l.port)))
	})
	switch {
	case answers && missing(err):
		return nil, errNoSettings
	case answers:
		return c, err
	case missing(err) || sshOff(ctx, e, listErr == nil):
		return nil, nil
	}
	return c, err
}

// sshOff reports whether the system says that no SSH server is on. It is asked when none was seen listening.
func sshOff(ctx context.Context, e *env, listed bool) bool {
	switch e.goos {
	case "darwin":
		_, code, err := e.run(ctx, "launchctl", "print", "system/com.openssh.sshd")
		return err == nil && code != 0
	case "freebsd":
		rc, err := rcConf(e)
		return err == nil && rc["sshd_enable"] != "yes"
	case "linux":
		return listed && !slices.ContainsFunc([]string{"ssh", "sshd", "ssh.socket", "sshd.socket"}, func(unit string) bool { return active(ctx, e, unit) })
	}
	return listed
}

// sshPorts returns the ports SSH uses here. known is false when they are only a guess: a firewall that is set up
// with a wrong port locks people out of their server.
func sshPorts(ctx context.Context, e *env) (ports []string, known bool) {
	complete := false
	if c, err := readSSHD(e); err == nil {
		complete = c.complete
		if ports = c.named(); complete {
			ports = c.sshPorts()
		}
	}
	list, err := e.listeners(ctx)
	var open, running []string
	for _, l := range list {
		if loopback(l.ip) {
			continue // for example a forwarded X11 display
		}
		p := strconv.Itoa(int(l.port))
		if open = append(open, p); isSSHD(l) {
			running = append(running, p)
		}
	}
	switch {
	case len(running) > 0:
		// What the server does counts, together with what it will do after its next start.
		ports, known = append(ports, running...), true
	case err == nil && (e.admin || seesAll(e)):
		// The file alone is not enough: systemd can open another port for SSH than the one it names.
		known = slices.ContainsFunc(ports, func(p string) bool { return slices.Contains(open, p) })
	default:
		known = complete
	}
	slices.Sort(ports)
	return slices.Compact(ports), known
}

// named returns the ports the settings mention.
func (c *sshd) named() []string { return slices.Concat(c.ports, c.listen) }

// sshPorts returns the ports the settings lead to: 22 unless they say otherwise.
func (c *sshd) sshPorts() []string {
	p := c.named()
	if len(c.ports) == 0 && (c.plain || len(c.listen) == 0) {
		p = append(p, "22")
	}
	slices.Sort(p)
	return slices.Compact(p)
}

// validPort returns a port as sshd understands it; the result becomes part of commands.
func validPort(s string) (string, bool) {
	n, err := strconv.Atoi(strings.TrimSpace(s))
	return strconv.Itoa(n), err == nil && n > 0 && n < 65536
}
