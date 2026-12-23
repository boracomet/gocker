package security

import (
	"context"
	"strconv"
	"strings"

	"github.com/boracomet/gocker/internal/core"
)

func (s *Service) dockerChecks() []check {
	return []check{
		{"docker.ports", groupNetwork, 3, core.T("Ports of containers", "Kapsayıcıların portları"), s.dockerPorts},
		{"docker.memory", groupApps, 2, core.T("Memory limits of containers", "Kapsayıcıların bellek sınırları"), s.dockerMemory},
	}
}

// dockerPorts: before version 28, Docker on Linux let neighbours in the same network reach ports that are
// published on 127.0.0.1 only (github.com/moby/moby/issues/45610).
func (s *Service) dockerPorts(ctx context.Context, e *env) *Check {
	d := s.o.Drivers.Get(core.DriverDocker)
	if d == nil || e.goos != "linux" {
		return nil
	}
	st := d.Status(ctx)
	version, _, _ := strings.Cut(st.Version, ".")
	major, err := strconv.Atoi(version)
	if !st.Available || st.Engine != "Docker" || err != nil {
		return nil
	}
	if major >= 28 {
		return okay(core.T("Ports of containers stay on this machine", "Kapsayıcıların portları bu makinede kalıyor"),
			core.T("Visitors reach your apps only through Gocker's proxy.", "Ziyaretçiler uygulamalarınıza yalnızca Gocker'ın vekil sunucusu üzerinden ulaşır."))
	}
	return warn(core.Tf("Docker %s is older than version 28", "Docker %s, 28 sürümünden eski", st.Version),
		core.T("With this version, other machines in the same network can reach apps and databases directly, although they are meant for this machine only.",
			"Bu sürümde aynı ağdaki diğer makineler, yalnızca bu makineye açık olması gereken uygulama ve veritabanlarına doğrudan ulaşabilir."),
		core.T("Update Docker to version 28 or newer.", "Docker'ı 28 ya da daha yeni bir sürüme güncelleyin."))
}

func (s *Service) dockerMemory(ctx context.Context, _ *env) *Check {
	d, ok := s.o.Drivers.Get(core.DriverDocker).(interface {
		LimitsMemory(context.Context) (bool, error)
	})
	if !ok {
		return nil
	}
	limits, err := d.LimitsMemory(ctx)
	if err != nil {
		return nil // no engine, nothing to say
	}
	if limits {
		return okay(core.T("This machine can limit the memory of apps", "Bu makine uygulamaların belleğini sınırlayabiliyor"),
			core.T("The limits in the apps' settings are in force.", "Uygulama ayarlarındaki sınırlar geçerli."))
	}
	return warn(core.T("Memory limits have no effect on this machine", "Bellek sınırları bu makinede etkisiz"),
		core.T("Linux was started without this ability, so one app can still use all the memory.", "Linux bu özellik olmadan başlatılmış; bu yüzden tek bir uygulama yine tüm belleği kullanabilir."),
		core.T("Turn on the memory controller in the start options of Linux and restart the machine. On a Raspberry Pi, add the text below to the end of the only line in /boot/firmware/cmdline.txt.",
			"Linux'un başlangıç seçeneklerinde bellek denetimini açıp makineyi yeniden başlatın. Raspberry Pi'de aşağıdaki metni /boot/firmware/cmdline.txt dosyasındaki tek satırın sonuna ekleyin."),
		cmd("Add to the line", "Satıra ekleyin", "cgroup_enable=memory cgroup_memory=1"))
}
