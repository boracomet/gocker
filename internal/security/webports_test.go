package security

import (
	"context"
	"strings"
	"testing"
)

func TestWebClosedByTheFirewall(t *testing.T) {
	const from = " 0.0.0.0/0 any 0.0.0.0/0 in\n"
	ufwOn := func(rules string) fake {
		return fake{goos: "linux", admin: true, programs: []string{"ufw"}, files: map[string]string{"/etc/ufw/ufw.conf": "ENABLED=yes\n", "/etc/ufw/user.rules": rules}}
	}
	firewalldOn := func(list string) fake {
		return fake{goos: "linux", admin: true, programs: []string{"systemctl"}, output: map[string]string{"systemctl is-active firewalld": "active\n", "firewall-cmd --list-all": list}}
	}
	for name, c := range map[string]struct {
		f      fake
		closed string
	}{
		"only ssh":           {ufwOn("### tuple ### allow tcp 22" + from), "ufw allow 80,443/tcp"},
		"both in one rule":   {ufwOn("### tuple ### allow tcp 22" + from + "### tuple ### allow tcp 80,443" + from), ""},
		"one each":           {ufwOn("### tuple ### allow any 80" + from + "### tuple ### allow tcp 443" + from), ""},
		"a range":            {ufwOn("### tuple ### allow tcp 80:500" + from), ""},
		"an app profile":     {ufwOn("### tuple ### allow tcp 80,443 0.0.0.0/0 any 0.0.0.0/0 Nginx%20Full - in\n"), ""},
		"only http":          {ufwOn("### tuple ### allow tcp 80" + from), "ufw allow 80,443/tcp"},
		"only for one place": {ufwOn("### tuple ### allow tcp 80,443 0.0.0.0/0 any 10.0.0.0/8 in\n"), "ufw allow 80,443/tcp"},
		"refused first":      {ufwOn("### tuple ### deny tcp 443" + from + "### tuple ### allow tcp 80,443" + from), "ufw allow 80,443/tcp"},
		"only outwards":      {ufwOn("### tuple ### allow tcp 80,443 0.0.0.0/0 any 0.0.0.0/0 out\n"), "ufw allow 80,443/tcp"},
		"rules not readable": {fake{goos: "linux", files: map[string]string{"/etc/ufw/ufw.conf": "ENABLED=yes\n"}}, ""},
		"off":                {fake{goos: "linux", files: map[string]string{"/etc/ufw/ufw.conf": "ENABLED=no\n", "/etc/ufw/user.rules": ""}}, ""},
		"firewalld closed":   {firewalldOn("public (active)\n  target: default\n  services: dhcpv6-client ssh\n  ports: \n"), "--add-service=https"},
		"firewalld services": {firewalldOn("public (active)\n  target: default\n  services: http https ssh\n  ports: \n"), ""},
		"firewalld ports":    {firewalldOn("public (active)\n  target: default\n  services: ssh\n  ports: 80/tcp 440-450/tcp\n"), ""},
		"another system":     {fake{goos: "darwin"}, ""},
	} {
		got := webClosed(context.Background(), c.f.env()).EN
		if (got == "") != (c.closed == "") || !strings.Contains(got, c.closed) {
			t.Errorf("%s: %q, want something with %q", name, got, c.closed)
		}
	}
}
