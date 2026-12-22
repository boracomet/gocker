package security

import (
	"context"
	"strings"

	"github.com/boracomet/gocker/internal/core"
)

const (
	idAppsMemory = "apps.memory"
	idAppsHTTPS  = "apps.https"
)

func names(list []core.App) string {
	const show = 5
	out := []string{}
	for _, a := range list[:min(len(list), show)] {
		out = append(out, a.Name)
	}
	s := strings.Join(out, ", ")
	if len(list) > show {
		s += ", …"
	}
	return s
}

// appChecks covers the apps this person may see.
func (s *Service) appChecks(ctx context.Context, p *core.Principal) ([]Check, error) {
	all, err := s.o.Store.Apps(ctx)
	if err != nil {
		return nil, err
	}
	domains, err := s.o.Store.Domains(ctx, "")
	if err != nil {
		return nil, err
	}
	plain := map[string]bool{}
	for _, d := range domains {
		if !d.HTTPS {
			plain[d.AppID] = true
		}
	}
	var unlimited, open []core.App
	for _, a := range all {
		if p.LevelOn(a) < core.LevelView {
			continue
		}
		if a.Driver == core.DriverDocker && a.Desired == core.StateRunning && a.CurrentID != "" && a.MemoryMB == 0 {
			unlimited = append(unlimited, a)
		}
		if plain[a.ID] {
			open = append(open, a)
		}
	}
	memory := okay(core.T("Running containers have a memory limit", "Çalışan kapsayıcıların bellek sınırı var"),
		core.T("One app cannot take all the memory from the others.", "Bir uygulama diğerlerinin belleğini tümüyle alamaz."))
	if len(unlimited) > 0 {
		list := names(unlimited)
		memory = warn(core.Tf("%d app(s) without a memory limit", "Bellek sınırı olmayan uygulama: %d", len(unlimited)),
			core.Tf("A mistake in one of them can use all the memory and stop the others: %s", "Birindeki bir hata tüm belleği tüketip diğerlerini durdurabilir: %s", list),
			core.T("Open the app and set a memory limit in its settings.", "Uygulamayı açıp ayarlarından bir bellek sınırı belirleyin.")).at("/apps/" + unlimited[0].ID)
	}
	secure := okay(core.T("App addresses use HTTPS", "Uygulama adresleri HTTPS kullanıyor"),
		core.T("Visitors' data is encrypted on the way.", "Ziyaretçilerin verileri yolda şifrelenir."))
	if len(open) > 0 {
		list := names(open)
		secure = warn(core.Tf("%d app(s) with an address without HTTPS", "HTTPS olmayan adresi bulunan uygulama: %d", len(open)),
			core.Tf("Passwords and data sent there can be read on the way: %s", "Oraya gönderilen şifre ve veriler yolda okunabilir: %s", list),
			core.T("Open the app's domains, remove the address and add it again with HTTPS turned on.", "Uygulamanın alan adlarını açın, adresi kaldırıp HTTPS açık olarak yeniden ekleyin.")).at("/apps/" + open[0].ID)
	}
	return []Check{
		check{id: idAppsMemory, group: groupApps, weight: 1}.finish(memory),
		check{id: idAppsHTTPS, group: groupApps, weight: 5}.finish(secure),
	}, nil
}
