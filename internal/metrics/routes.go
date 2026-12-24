package metrics

import (
	"context"
	"os"
	"runtime"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/shirou/gopsutil/v4/cpu"
	"github.com/shirou/gopsutil/v4/host"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/httpx"
)

// Routes implements httpx.Module.
func (s *Service) Routes(_, api *gin.RouterGroup) {
	api.GET("/system", httpx.Need(core.CapMonitoring), s.system)
	api.GET("/metrics", s.metrics)      // the needed right depends on ?app=
	api.GET("/metrics/apps", s.appList) // only what the person may see
	api.GET("/metrics/prometheus", httpx.Need(core.CapMonitoring), s.export)
	api.GET("/metrics/stream", httpx.Need(core.CapMonitoring), s.stream)
}

type systemInfo struct {
	Hostname      string  `json:"hostname"`
	OS            string  `json:"os"`
	Platform      string  `json:"platform"`
	Arch          string  `json:"arch"`
	CPUModel      string  `json:"cpuModel"`
	Cores         int     `json:"cores"`
	MemoryTotal   uint64  `json:"memoryTotal"`
	DiskTotal     uint64  `json:"diskTotal"`
	DiskPath      string  `json:"diskPath"`
	UptimeSeconds uint64  `json:"uptimeSeconds"`
	GockerMemory  uint64  `json:"gockerMemory"`
	GockerCPU     float64 `json:"gockerCpu"`
	Now           Sample  `json:"now"`
}

func (s *Service) system(c *gin.Context) {
	ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Second)
	defer cancel()
	out := systemInfo{OS: runtime.GOOS, Arch: runtime.GOARCH, Cores: runtime.NumCPU(), DiskPath: s.dataDir}
	out.Hostname, _ = os.Hostname()
	if p, _, v, err := host.PlatformInformationWithContext(ctx); err == nil {
		out.Platform = strings.TrimSpace(p + " " + v)
	}
	if i, err := cpu.InfoWithContext(ctx); err == nil && len(i) > 0 {
		out.CPUModel = i[0].ModelName
	}
	out.UptimeSeconds, _ = host.UptimeWithContext(ctx)
	s.mu.Lock()
	out.MemoryTotal, out.DiskTotal = s.latest.MemTotal, s.latest.DiskTotal
	out.GockerMemory, out.GockerCPU = s.selfMem, s.selfCPU
	out.Now = s.latest.Sample
	s.mu.Unlock()
	httpx.OK(c, out)
}

func (s *Service) metrics(c *gin.Context) {
	sp, ok := ranges[c.DefaultQuery("range", "1h")]
	if !ok {
		httpx.Fail(c, core.Bad("range", "bad_range", core.T("Choose 1 hour, 24 hours, 7 days or 30 days.", "1 saat, 24 saat, 7 gün veya 30 gün seçin.")))
		return
	}
	appID := c.Query("app")
	if appID == "" {
		if !httpx.User(c).Can(core.CapMonitoring) {
			httpx.Fail(c, core.ErrForbidden)
			return
		}
	} else {
		a, err := s.st.App(c.Request.Context(), appID)
		if err == nil && httpx.User(c).LevelOn(a) < core.LevelView {
			err = core.ErrNotFound
		}
		if err != nil {
			httpx.Fail(c, err)
			return
		}
	}
	step, points, err := s.history(c.Request.Context(), appID, sp)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	r, _ := s.Reading()
	if !httpx.User(c).Can(core.CapMonitoring) {
		r = Reading{} // seeing one app does not include the size of the machine
	}
	httpx.OK(c, gin.H{"stepSeconds": step, "memoryTotal": r.MemTotal, "diskTotal": r.DiskTotal, "points": points})
}

type appItem struct {
	AppID       string  `json:"appId"`
	Name        string  `json:"name"`
	CPUPercent  float64 `json:"cpuPercent"`
	MemoryBytes uint64  `json:"memoryBytes"`
	MemoryLimit uint64  `json:"memoryLimit"`
	NetRx       uint64  `json:"netRx"` // bytes per second, as the next three
	NetTx       uint64  `json:"netTx"`
	DiskRead    uint64  `json:"diskRead"`
	DiskWrite   uint64  `json:"diskWrite"`
}

func (s *Service) appList(c *gin.Context) {
	apps, err := s.st.Apps(c.Request.Context())
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	usage := map[string]AppUsage{}
	oldest, newest := s.now().Add(-3*appsEvery).UnixMilli(), int64(0)
	for _, u := range s.AppUsage() {
		newest = max(newest, u.At)
		if u.At >= oldest {
			usage[u.AppID] = u
		}
	}
	if newest < s.now().Add(-appsFresh).UnixMilli() {
		select {
		case s.look <- struct{}{}: // for the next request; nobody waits for the drivers
		default:
		}
	}
	p := httpx.User(c)
	items := []appItem{}
	for _, a := range apps {
		if u, ok := usage[a.ID]; ok && p.LevelOn(a) >= core.LevelView {
			items = append(items, appItem{a.ID, a.Name, u.CPUPercent, u.MemoryBytes, u.MemoryLimit, u.NetRx, u.NetTx, u.DiskRead, u.DiskWrite})
		}
	}
	httpx.OK(c, gin.H{"items": items})
}

func (s *Service) stream(c *gin.Context) {
	ch, done, err := s.watch(httpx.User(c).UserID)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	defer done()
	httpx.Stream(c, ch)
}
