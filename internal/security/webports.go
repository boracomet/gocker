package security

import (
	"context"
	"slices"
	"strconv"
	"strings"

	"github.com/boracomet/gocker/internal/core"
)

// WebClosed tells people how to open ports 80 and 443 when the firewall of this machine keeps them closed. It is empty
// when they are open, and when we cannot tell. Another panel in containers needs no such rule, because the ports that
// Docker opens go around ufw and firewalld; Gocker listens on the machine itself and does need it.
func WebClosed(ctx context.Context) core.Text { return webClosed(ctx, hostEnv()) }

func webClosed(ctx context.Context, e *env) core.Text {
	if e.goos != "linux" {
		return core.Text{}
	}
	var name, command string
	if conf, err := e.read("/etc/ufw/ufw.conf"); err == nil && strings.EqualFold(assignments(conf)["enabled"], "yes") {
		rules, err := e.read("/etc/ufw/user.rules")
		if err != nil || ufwLetsIn(rules, 80) && ufwLetsIn(rules, 443) {
			return core.Text{}
		}
		name, command = "ufw", ufw.web
	} else if active(ctx, e, "firewalld") {
		out, code, err := e.run(ctx, "firewall-cmd", "--list-all")
		if err != nil || code != 0 || firewalldLetsIn(out, "http", 80) && firewalldLetsIn(out, "https", 443) {
			return core.Text{}
		}
		name, command = "firewalld", "firewall-cmd --permanent --add-service=http --add-service=https && firewall-cmd --reload"
		if !e.admin {
			command = "sh -c '" + command + "'"
		}
	} else {
		return core.Text{}
	}
	return core.Tf("The firewall of this machine (%s) does not let visitors in on ports 80 and 443. The old panel got around it through Docker; Gocker does not. Run this before you convert: %s",
		"Bu makinenin güvenlik duvarı (%s) ziyaretçileri 80 ve 443 portlarından içeri almıyor. Eski panel onu Docker üzerinden aşıyordu; Gocker aşmaz. Dönüştürmeden önce şunu çalıştırın: %s",
		name, asRoot(e, command))
}

// ufwLetsIn reads the lines in which ufw keeps its own rules, for example
// "### tuple ### allow tcp 80,443 0.0.0.0/0 any 0.0.0.0/0 in". The first rule that fits decides.
func ufwLetsIn(rules string, port int) bool {
	for line := range strings.Lines(rules) {
		rest, ok := strings.CutPrefix(strings.TrimSpace(line), "### tuple ### ")
		f := strings.Fields(rest)
		if !ok || len(f) < 6 || f[1] == "udp" || !holdsPort(f[2], port, ":") || f[5] != "0.0.0.0/0" || strings.HasPrefix(f[len(f)-1], "out") {
			continue
		}
		action, _, _ := strings.Cut(f[0], "_") // allow_log
		return action == "allow" || action == "limit"
	}
	return false
}

func firewalldLetsIn(all, service string, port int) bool {
	for line := range strings.Lines(all) {
		key, value, _ := strings.Cut(strings.TrimSpace(line), ":")
		switch words := strings.Fields(value); key {
		case "target":
			if strings.TrimSpace(value) == "ACCEPT" {
				return true
			}
		case "services":
			if slices.Contains(words, service) {
				return true
			}
		case "ports":
			if slices.ContainsFunc(words, func(w string) bool {
				p, ok := strings.CutSuffix(w, "/tcp")
				return ok && holdsPort(p, port, "-")
			}) {
				return true
			}
		}
	}
	return false
}

// holdsPort reads "any", "80", "80,443" and ranges such as "80:90".
func holdsPort(list string, port int, to string) bool {
	if list == "any" {
		return true
	}
	for part := range strings.SplitSeq(list, ",") {
		from, end, ranged := strings.Cut(part, to)
		if !ranged {
			end = from
		}
		a, err1 := strconv.Atoi(from)
		b, err2 := strconv.Atoi(end)
		if err1 == nil && err2 == nil && a <= port && port <= b {
			return true
		}
	}
	return false
}
