package tunnel

import (
	"encoding/json"
	"os/exec"
	"regexp"
	"strings"
	"testing"

	"github.com/boracomet/gocker/internal/core"
)

var (
	allOS     = []string{osMac, osWindows, osLinux, osFreeBSD, osIOS, osAndroid}
	serverOSs = []string{osLinux, osFreeBSD, osMac, osWindows}
	leftover  = regexp.MustCompile(`%!|%\[|%[sdv]`)
)

// checkSteps reads every instruction the way a person would and lets a shell check the commands.
func checkSteps(t *testing.T, where string, steps []Step) {
	t.Helper()
	if len(steps) == 0 {
		t.Errorf("%s: no steps", where)
	}
	full := func(x core.Text) bool {
		return strings.TrimSpace(x.EN) != "" && strings.TrimSpace(x.TR) != "" && !leftover.MatchString(x.EN+x.TR)
	}
	var script strings.Builder
	for _, s := range steps {
		if !full(s.Title) || !full(s.Body) || s.Commands == nil || s.Link != "" && !strings.HasPrefix(s.Link, "http") {
			t.Errorf("%s: %+v", where, s)
		}
		for _, c := range s.Commands {
			if !full(c.Label) || c.Command == "" || strings.ContainsAny(c.Command, "\r\n") {
				t.Errorf("%s: %+v", where, c)
			}
			if c.OS != osWindows {
				script.WriteString(c.Command + "\n")
			}
		}
	}
	if bash, err := exec.LookPath("bash"); err == nil && script.Len() > 0 {
		sh := exec.Command(bash, "-n")
		sh.Stdin = strings.NewReader(script.String())
		if out, err := sh.CombinedOutput(); err != nil {
			t.Errorf("%s: %v %s\n%s", where, err, out, script.String())
		}
	}
}

func TestSteps(t *testing.T) {
	p := newPanel(t, "127.0.0.1:9000")
	guides := func(when string) {
		for _, os := range allOS {
			for _, method := range []string{"wireguard", "ssh", "tailscale"} {
				var g guide
				if body := p.ok("GET", "/tunnel/guide?method="+method+"&os="+os, nil, &g); g.Title.TR == "" || g.Intro.TR == "" || strings.Contains(string(body), ":null") {
					t.Errorf("%s %s %s: %s", when, method, os, body)
				}
				checkSteps(t, when+" "+method+" "+os, g.Steps)
			}
		}
	}
	guides("before setup")
	p.refused(400, "bad_os", "os", "GET", "/tunnel/guide?method=ssh&os=x", nil)
	p.refused(400, "bad_method", "method", "GET", "/tunnel/guide?method=x", nil)

	p.ok("POST", "/tunnel", obj{"endpoint": "vpn.example.com", "port": 4500}, nil)
	guides("after setup")
	p.refused(400, "bad_os", "os", "GET", "/tunnel/server-config?os=ios", nil)
	for _, os := range serverOSs {
		var c struct {
			Path  string
			Steps []Step
		}
		p.ok("GET", "/tunnel/server-config?os="+os, nil, &c)
		checkSteps(t, "server "+os, c.Steps)
		checkSteps(t, "refresh "+os, append(doorsFirewallStep(os, p.s.inside.Load()), refreshStep(os), tellServerStep("http://x"), giveAddressesStep("http://x"), widenStep([]string{"a"}, "b")))
		text := flat(t, c.Steps)
		for _, want := range map[string][]string{
			osLinux:   {"sudo ufw allow 4500/udp", "--add-port=4500/udp", "in on gocker to any port 9000 proto tcp", "/etc/wireguard/gocker.conf", "wg-quick@gocker"},
			osFreeBSD: {"/usr/local/etc/wireguard/gocker.conf", "udp to any port 4500", "to 10.77.0.1 port 9000", "wireguard_enable=YES"},
			osMac:     {"brew install wireguard-tools", "/etc/wireguard/gocker.conf", "wg-quick up /"},
			osWindows: {"-Protocol UDP -LocalPort 4500", "-LocalAddress 10.77.0.1 -LocalPort 9000"},
		}[os] {
			if !strings.Contains(text, want) {
				t.Errorf("server %s: %q is missing", os, want)
			}
		}
		for _, never := range []string{"ip_forward", "MASQUERADE", "nat on", "PostUp"} {
			if strings.Contains(text, never) {
				t.Errorf("server %s: %q does not belong into a split tunnel", os, never)
			}
		}
	}
	for _, os := range allOS {
		var a peerAnswer
		p.ok("POST", "/tunnel/peers", obj{"name": "my-" + os, "os": os}, &a)
		checkSteps(t, "device "+os, a.Steps)
		if text := flat(t, a.Steps); !strings.Contains(text, "http://10.77.0.1:9000") || !strings.Contains(text, "vpn.example.com") {
			t.Errorf("device %s does not say what to open", os)
		}
	}
	if _, body := p.call("GET", "/tunnel/guide?method=ssh&os=linux", nil); !strings.Contains(string(body), "ssh -o ExitOnForwardFailure=yes -L 9000:127.0.0.1:9000 user@vpn.example.com") || !strings.Contains(string(body), "http://gocker.localhost:9000") || !strings.Contains(string(body), "127.0.0.1 instead of") {
		t.Errorf("ssh command: %s", body)
	}
	for _, host := range serverOSs {
		g := p.s.tailscaleGuide(host, osIOS)
		checkSteps(t, "tailscale on "+host, g.Steps)
		if text := flat(t, g.Steps); strings.Contains(text, "tailscale up") != (host == osLinux || host == osFreeBSD) || strings.Contains(text, "sudo") != (host == osLinux) {
			t.Errorf("tailscale on %s: %s", host, text)
		}
	}
	// With Tailscale running here, the guide already knows the address to open.
	p.s.interfaces = ifs("100.70.1.2/32")
	if _, body := p.call("GET", "/tunnel/guide?method=tailscale&os=ios", nil); !strings.Contains(string(body), "http://100.70.1.2:9000") || !strings.Contains(string(body), "100.64.0.0/10") {
		t.Errorf("tailscale: %s", body)
	}
}

func flat(t *testing.T, steps []Step) string {
	t.Helper()
	var b strings.Builder
	e := json.NewEncoder(&b)
	e.SetEscapeHTML(false)
	if err := e.Encode(steps); err != nil {
		t.Fatal(err)
	}
	return b.String()
}
