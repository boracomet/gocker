// Package service writes the files with which systemd and FreeBSD run Gocker in the background, and keeps the log
// where no system does that. The service library has templates of its own, but they lose or cut values (a folder
// with a space, every variable on FreeBSD) and leave all sites offline for two minutes after a crash.
package service

import (
	"fmt"
	"maps"
	"slices"
	"strings"
)

const openFiles = 65536

// Unit is what the files are made from.
type Unit struct {
	Description string
	Exe         string
	Own         bool              // for one user instead of the whole machine
	Env         map[string]string // what "gocker serve" sees
}

// Systemd returns the unit file. The library treats it as a template, so it must not contain "{{".
func (u Unit) Systemd() string {
	target := "multi-user.target"
	if u.Own {
		target = "default.target" // a person's own systemd does not know the other one
	}
	var env strings.Builder
	for _, k := range slices.Sorted(maps.Keys(u.Env)) {
		env.WriteString("Environment=" + systemdQuote(k+"="+u.Env[k]) + "\n")
	}
	return fmt.Sprintf(`[Unit]
Description=%s
ConditionFileIsExecutable=%s

[Service]
StartLimitInterval=5
StartLimitBurst=10
ExecStart=%s serve
LimitNOFILE=%d
Restart=always
RestartSec=2
KillMode=mixed
EnvironmentFile=-/etc/sysconfig/gocker
%s
[Install]
WantedBy=%s
`, u.Description, strings.ReplaceAll(u.Exe, "%", "%%"), systemdQuote(u.Exe), openFiles, env.String(), target)
}

// systemdQuote writes one word of a unit file, see systemd.syntax(7). "%" starts a specifier there.
func systemdQuote(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for i := range len(s) {
		switch c := s[i]; {
		case c == '%':
			b.WriteString("%%")
		case c == '"' || c == '\\':
			b.WriteByte('\\')
			b.WriteByte(c)
		case c < ' ' || c == 0x7f || c == '{': // "{" only because of the template
			fmt.Fprintf(&b, `\x%02x`, c)
		default:
			b.WriteByte(c)
		}
	}
	b.WriteByte('"')
	return b.String()
}

// FreeBSD returns the rc.d script. daemon(8) starts Gocker again when it ends. What Gocker prints before it opens
// its own log goes to FreeBSDOutput; standard output is left out, because the first sign-in code is printed there.
func (u Unit) FreeBSD() string {
	env := maps.Clone(u.Env)
	if env == nil {
		env = map[string]string{}
	}
	if env["PATH"] == "" { // service(8) and the start of the machine leave out the folders of git and docker
		env["PATH"] = "/sbin:/bin:/usr/sbin:/usr/bin:/usr/local/sbin:/usr/local/bin"
	}
	var export strings.Builder
	for _, k := range slices.Sorted(maps.Keys(env)) {
		export.WriteString("export " + k + "=" + ShellQuote(env[k]) + "\n")
	}
	// rc.subr reads command_args as shell text once more, so it is quoted twice.
	args := "-P /var/run/gocker.pid -r -t 'gocker: daemon' -m 2 -o " + FreeBSDOutput + " " + ShellQuote(u.Exe) + " serve"
	return `#!/bin/sh

# PROVIDE: gocker
# REQUIRE: SERVERS
# KEYWORD: shutdown

. /etc/rc.subr

name="gocker"
rcvar="gocker_enable"
load_rc_config $name
: ${gocker_enable:="YES"}
gocker_env="IS_DAEMON=1"
pidfile="/var/run/gocker.pid"
command="/usr/sbin/daemon"
command_args=` + ShellQuote(args) + `

` + export.String() + `
run_rc_command "$1"
`
}

// ShellQuote writes one word for sh. Plain words stay as they are.
func ShellQuote(s string) string {
	plain := func(r rune) bool {
		return r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("_-+=:,./@%", r)
	}
	if s != "" && strings.IndexFunc(s, func(r rune) bool { return !plain(r) }) < 0 {
		return s
	}
	// Two quotes behind each "{" change nothing for the shell, but "{{" would start a field of the template.
	return "'" + strings.NewReplacer("'", `'\''`, "{", "{''").Replace(s) + "'"
}
