package metrics

import (
	"context"

	"github.com/gin-gonic/gin"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/httpx"
	"github.com/boracomet/gocker/internal/prom"
)

// Export adds what other modules count to the page for monitoring programs. Call it before the first request.
func (s *Service) Export(more ...prom.Source) { s.sources = append(s.sources, more...) }

// export is the page that Prometheus and others fetch. It only holds what was measured: a missing line is not a zero.
func (s *Service) export(c *gin.Context) {
	ctx, u, page := c.Request.Context(), httpx.User(c), &prom.Page{}
	s.machine(page)
	if err := s.usage(ctx, u, page); err != nil {
		httpx.Fail(c, err)
		return
	}
	for _, add := range s.sources {
		if err := add(ctx, u, page); err != nil {
			httpx.Fail(c, err)
			return
		}
	}
	page.Answer(c.Writer)
}

func (s *Service) machine(page *prom.Page) {
	s.mu.Lock()
	r, mem, cpu := s.latest, s.selfMem, s.selfCPU
	s.mu.Unlock()
	if r.At == 0 {
		return
	}
	if r.CPUOK {
		page.Gauge("gocker_machine_cpu_ratio", "Used part of all processors, from 0 to 1.", r.CPU/100)
	}
	page.Gauge("gocker_machine_cpu_cores", "Processor cores of the machine.", float64(r.Cores))
	if r.LoadOK {
		page.Gauge("gocker_machine_load1", "Load average of one minute.", r.Load1)
	}
	if r.MemOK {
		page.Gauge("gocker_machine_memory_used_bytes", "Used memory.", float64(r.MemUsed))
		page.Gauge("gocker_machine_memory_total_bytes", "Memory of the machine.", float64(r.MemTotal))
	}
	if r.DiskOK {
		page.Gauge("gocker_machine_disk_used_bytes", "Used space on the disk that holds the data of Gocker, or of Docker when that one is fuller.", float64(r.DiskUsed))
		page.Gauge("gocker_machine_disk_total_bytes", "Size of that disk.", float64(r.DiskTotal))
	}
	if r.NetOK {
		page.Gauge("gocker_machine_network_receive_bytes_per_second", "Data that arrives.", float64(r.NetRx))
		page.Gauge("gocker_machine_network_transmit_bytes_per_second", "Data that is sent.", float64(r.NetTx))
	}
	if r.IOOK {
		page.Gauge("gocker_machine_disk_read_bytes_per_second", "Data read from all disks.", float64(r.DiskRead))
		page.Gauge("gocker_machine_disk_write_bytes_per_second", "Data written to all disks.", float64(r.DiskWrite))
	}
	if mem > 0 {
		page.Gauge("gocker_self_memory_bytes", "Memory of Gocker itself.", float64(mem))
		page.Gauge("gocker_self_cpu_cores", "Processor cores Gocker itself keeps busy.", cpu/100)
	}
}

func (s *Service) usage(ctx context.Context, u *core.Principal, page *prom.Page) error {
	apps, err := s.st.Apps(ctx)
	if err != nil {
		return err
	}
	byApp, oldest := map[string]AppUsage{}, s.now().Add(-3*appsEvery).UnixMilli()
	for _, x := range s.AppUsage() {
		if x.At >= oldest {
			byApp[x.AppID] = x
		}
	}
	for _, a := range apps {
		x, ok := byApp[a.ID]
		if !ok || u.LevelOn(a) < core.LevelView {
			continue
		}
		page.Gauge("gocker_app_cpu_cores", "Processor cores an app keeps busy, measured once a minute.", x.CPUPercent/100, "app", a.Slug)
		page.Gauge("gocker_app_memory_bytes", "Memory of an app.", float64(x.MemoryBytes), "app", a.Slug)
		if x.MemoryLimit > 0 {
			page.Gauge("gocker_app_memory_limit_bytes", "The most memory an app may use. Missing when there is no limit.", float64(x.MemoryLimit), "app", a.Slug)
		}
		if x.NoTraffic {
			continue
		}
		page.Gauge("gocker_app_network_receive_bytes_per_second", "Data that arrives at an app.", float64(x.NetRx), "app", a.Slug)
		page.Gauge("gocker_app_network_transmit_bytes_per_second", "Data an app sends.", float64(x.NetTx), "app", a.Slug)
		page.Gauge("gocker_app_disk_read_bytes_per_second", "Data an app reads from disks.", float64(x.DiskRead), "app", a.Slug)
		page.Gauge("gocker_app_disk_write_bytes_per_second", "Data an app writes to disks.", float64(x.DiskWrite), "app", a.Slug)
	}
	return nil
}
