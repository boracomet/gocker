package security

import (
	"context"
	"net"
	"time"

	"github.com/boracomet/gocker/internal/core"
)

// KeysScript keeps containers away from the addresses where a cloud company hands out the keys of a machine, also after
// a restart. It runs as root, on a machine that has no firewall of Gocker. Like that firewall it stops only TCP, and
// not DNS, because at some companies the same address also answers for names. What the machine itself asks for does not
// pass here.
const KeysScript = `printf "[Unit]\nDescription=Keep containers away from the keys of this machine\nBefore=docker.service\n[Service]\nType=oneshot\nRemainAfterExit=yes\n` +
	`ExecStart=-iptables -w -t raw -D ` + keysRule + `\nExecStart=iptables -w -t raw -I ` + keysRule + `\n[Install]\nWantedBy=multi-user.target\n" > /etc/systemd/system/` + keysUnit + `.service` +
	` && systemctl daemon-reload && systemctl enable --now ` + keysUnit

const (
	keysUnit = "gocker-keys"
	keysRule = "PREROUTING ! -i lo -d 169.254.0.0/16,100.100.100.200,168.63.129.16 -p tcp ! --dport 53 -m addrtype ! --dst-type LOCAL -j DROP"
	keysAt   = "169.254.169.254:80" // what most companies use
)

var keysTitle = core.T("Keys of this cloud machine", "Bu bulut makinesinin anahtarları")

// atCloud asks whether a cloud company answers inside this machine.
func atCloud(ctx context.Context) bool {
	c, err := (&net.Dialer{Timeout: time.Second}).DialContext(ctx, "tcp", keysAt)
	if err != nil {
		return false
	}
	_ = c.Close()
	return true
}

func cloudKeys(ctx context.Context, e *env) *Check {
	if e.goos != "linux" || !e.has("docker") && !e.has("podman") || !e.cloud(ctx) {
		return nil
	}
	why := core.T("At many cloud companies a machine can ask an address inside itself for its keys and its start script. An app with a hole, or the code of a preview, could do that too.",
		"Birçok bulut şirketinde makine, anahtarlarını ve başlangıç betiğini kendi içindeki bir adresten sorabilir. Açığı olan bir uygulama ya da bir önizlemenin kodu da bunu yapabilir.")
	if e.keysKept() || active(ctx, e, keysUnit) {
		return okay(core.T("Containers cannot ask for the keys of this machine", "Konteynerler bu makinenin anahtarlarını soramıyor"), why)
	}
	var cmds []Command
	if e.has("systemctl") {
		cmds = append(cmds, rootCmd(e, "Close the address for containers", "Adresi konteynerlere kapatın", "sh -c '"+KeysScript+"'"))
	}
	fix := core.T("Close this address for containers. Leave it open only when an app needs the role of the machine, for example to reach storage at AWS. If you closed it in another way, ignore this item.",
		"Bu adresi konteynerlere kapatın. Yalnızca bir uygulama makinenin rolüne ihtiyaç duyuyorsa açık bırakın, örneğin AWS deposuna ulaşmak için. Başka bir yolla kapattıysanız bu maddeyi yok sayın.")
	if !e.far {
		fix = core.Join(" ", fix, core.T("The firewall of Gocker does it too: open its page, then Ports, and choose what fits or look under More.",
			"Gocker'ın güvenlik duvarı da bunu yapar: sayfasını açın, Portlar'a geçin ve size uyanı seçin ya da Daha fazla altına bakın."))
	}
	c := warn(core.T("Apps may be able to ask for the keys of this machine", "Uygulamalar bu makinenin anahtarlarını sorabiliyor olabilir"), why, fix, cmds...)
	if !e.far {
		c.at("/firewall/ports")
	}
	return c
}
