package security

import (
	"context"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/boracomet/gocker/internal/core"
)

func networkChecks() []check {
	return []check{
		{"network.firewall", groupNetwork, 7, core.T("Firewall", "Güvenlik duvarı"), firewall},
		{"network.ssh-password", groupNetwork, 7, sshPasswordTitle, sshPassword},
		{"network.ssh-root", groupNetwork, 5, sshRootTitle, sshRoot},
		{"network.ports", groupNetwork, 8, core.T("Open ports", "Açık portlar"), openPorts},
		{"network.ssh-guard", groupNetwork, 2, guardTitle, sshGuard},
		{"network.cloud-keys", groupNetwork, 3, keysTitle, cloudKeys},
	}
}

// risky ports belong to services that must never face the internet.
var risky = map[uint32]string{
	1433: "SQL Server", 2375: "Docker API", 3306: "MySQL", 5432: "PostgreSQL", 5672: "RabbitMQ", 5984: "CouchDB",
	6379: "Redis", 8086: "InfluxDB", 9042: "Cassandra", 9200: "Elasticsearch", 11211: "Memcached", 27017: "MongoDB",
}

// exposed reports whether an address can be reached from other machines through every card,
// or is a public one. Loopback and private addresses are chosen on purpose.
func exposed(ip string) bool {
	if ip == "" || ip == "*" {
		return true
	}
	a, err := netip.ParseAddr(ip)
	if err != nil {
		return false
	}
	a = a.Unmap()
	return a.IsUnspecified() || a.IsGlobalUnicast() && !a.IsPrivate() && !netip.MustParsePrefix("100.64.0.0/10").Contains(a)
}

func portCommand(e *env) Command {
	command := "sudo ss -tlnp"
	switch e.goos {
	case "darwin":
		command = "sudo lsof -nP -iTCP -sTCP:LISTEN"
	case "freebsd":
		command = "sockstat -46l"
	case "windows":
		command = "Get-NetTCPConnection -State Listen | Sort-Object LocalPort"
	}
	return cmd("See what listens", "Neyin dinlediğini görün", command)
}

// describe writes a port with what is known about it, e.g. "2375 (Docker API, dockerd)".
func describe(l listener) string {
	parts := []string{}
	if risky[l.port] != "" {
		parts = append(parts, risky[l.port])
	}
	// A program names itself, and people read this in a terminal too.
	if name := slices.DeleteFunc([]rune(l.process), unicode.IsControl); len(name) > 0 {
		parts = append(parts, string(name[:min(len(name), 30)]))
	}
	if len(parts) == 0 {
		return strconv.Itoa(int(l.port))
	}
	return strconv.Itoa(int(l.port)) + " (" + strings.Join(parts, ", ") + ")"
}

// guardedBy names a firewall that is known to close what nobody allowed. The one of macOS judges programs, not ports.
func guardedBy(ctx context.Context, e *env) string {
	if e.goos == "darwin" {
		return ""
	}
	return firewall(ctx, e).firewall
}

func openPorts(ctx context.Context, e *env) *Check {
	title := core.T("Open ports", "Açık portlar")
	list, err := e.listeners(ctx)
	if err != nil {
		return unknown(title, core.T("We could not list the open ports.", "Açık portları listeleyemedik."),
			core.T("Look yourself with this command.", "Bu komutla kendiniz bakın."), portCommand(e))
	}
	ssh, _ := sshPorts(ctx, e)
	expected := append([]string{"22", "80", "443"}, ssh...)
	list = slices.DeleteFunc(slices.Clone(list), func(l listener) bool { return !exposed(l.ip) || slices.Contains(expected, strconv.Itoa(int(l.port))) })
	slices.SortStableFunc(list, func(a, b listener) int { return int(a.port) - int(b.port) })
	list = slices.CompactFunc(list, func(a, b listener) bool { return a.port == b.port })
	wall := ""
	if len(list) > 0 {
		wall = guardedBy(ctx, e)
	}
	var dangerous, other, unsure, guarded []string
	for _, l := range list {
		switch {
		case wall != "" && l.process != "docker-proxy" && (risky[l.port] != "" || l.process == ""):
			unsure = append(unsure, describe(l))
		case wall != "" && l.process != "docker-proxy":
			guarded = append(guarded, describe(l))
		case risky[l.port] != "":
			dangerous = append(dangerous, describe(l))
		default:
			other = append(other, describe(l))
		}
	}
	const most = 15
	some := func(lists ...[]string) string {
		all := slices.Concat(lists...)
		return strings.Join(all[:min(len(all), most)], ", ")
	}
	fix := core.T("Make the service listen on 127.0.0.1 only, or block the port in the firewall.", "Hizmetin yalnızca 127.0.0.1 üzerinde dinlemesini sağlayın ya da portu güvenlik duvarında kapatın.")
	if e.goos == "linux" {
		fix = core.Join(" ", fix, core.T("Ports that Docker opens go around ufw and firewalld: publish those on 127.0.0.1.", "Docker'ın açtığı portlar ufw ve firewalld'yi atlar: onları 127.0.0.1 üzerinde yayınlayın."))
	}
	switch {
	case len(dangerous) > 0:
		all := some(dangerous, other)
		return bad(core.T("A database or control port is open to the network", "Bir veritabanı veya yönetim portu ağa açık"),
			core.Tf("These can be attacked directly and may give away all data or the whole machine: %s", "Bunlara doğrudan saldırılabilir; tüm veriler ya da makinenin kendisi ele geçirilebilir: %s", all), fix, portCommand(e))
	case len(other) > 0:
		all := some(other)
		return warn(core.T("Some ports are open to the network", "Bazı portlar ağa açık"),
			core.Tf("Check that you meant to open these: %s", "Bunları bilerek açtığınızdan emin olun: %s", all), fix, portCommand(e))
	case len(unsure) > 0:
		all := some(unsure)
		return warn(core.T("Some services rely on the firewall alone", "Bazı hizmetleri yalnızca güvenlik duvarı koruyor"),
			core.Tf("They listen on all addresses; your firewall may already block them: %s", "Tüm adreslerde dinliyorlar; güvenlik duvarınız onları zaten engelliyor olabilir: %s", all),
			core.T("Look at the rules and make sure they do not let these ports in. It is safer still when the service listens on 127.0.0.1 only.", "Kurallara bakın ve bu portlara izin vermediklerinden emin olun. Hizmetin yalnızca 127.0.0.1 üzerinde dinlemesi daha da güvenlidir."),
			rulesCommand(e, wall), portCommand(e))
	case !e.admin && !seesAll(e):
		return unknown(title, core.T("Without administrator rights we see only some programs, and none of those is a problem.", "Yönetici yetkisi olmadan programların yalnızca bir kısmını görebiliyoruz; gördüklerimizde sorun yok."),
			core.T("Look at the full list yourself.", "Tam listeye kendiniz bakın."), portCommand(e))
	case len(guarded) > 0:
		all := some(guarded)
		return okay(core.T("The firewall guards the other ports", "Diğer portları güvenlik duvarı koruyor"),
			core.Tf("These programs listen on all addresses, but the firewall lets in only what you allowed: %s", "Bu programlar tüm adreslerde dinliyor, ancak güvenlik duvarı yalnızca izin verdiklerinizi içeri alıyor: %s", all))
	}
	return okay(core.T("Only the expected ports are open", "Yalnızca beklenen portlar açık"),
		core.T("Besides SSH and the web, no program waits for TCP connections on all addresses. We did not look at UDP.", "SSH ve web dışında tüm adreslerde TCP bağlantısı bekleyen bir program yok. UDP'ye bakmadık."))
}

// seesAll reports whether a normal account sees every open port here. The other systems show it only its own programs.
func seesAll(e *env) bool { return e.goos == "linux" || e.goos == "windows" }
