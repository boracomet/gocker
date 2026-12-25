package tui

import (
	"cmp"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
)

type usage struct {
	AppID       string  `json:"appId"`
	Name        string  `json:"name"`
	CPUPercent  float64 `json:"cpuPercent"`
	MemoryBytes float64 `json:"memoryBytes"`
	MemoryLimit float64 `json:"memoryLimit"`
}

func (m *model) openMachine() tea.Cmd {
	return tea.Batch(m.loadMachine(), m.watch("/metrics/stream"))
}

// loadMachine asks for what the live numbers do not hold, and again every minute while somebody looks.
func (m *model) loadMachine() tea.Cmd {
	turn := again(m.turn)
	return tea.Batch(
		fetch(m, true, http.MethodGet, "/system", nil, func(s system) tea.Cmd { m.system = &s; return nil }),
		fetch(m, true, http.MethodGet, "/metrics?range=1h", nil, func(a struct {
			Points []sample `json:"points"`
		}) tea.Cmd {
			m.history = a.Points
			return nil
		}),
		fetch(m, true, http.MethodGet, "/metrics/apps", nil, func(a struct {
			Items []usage `json:"items"`
		}) tea.Cmd {
			m.usage = a.Items
			slices.SortStableFunc(m.usage, func(a, b usage) int { return cmp.Compare(b.MemoryBytes, a.MemoryBytes) })
			return nil
		}),
		m.loadServers(),
		tea.Tick(time.Minute, func(time.Time) tea.Msg { return turn }),
	)
}

// server is another machine of the panel, as it was seen last.
type server struct {
	Name      string  `json:"name"`
	State     string  `json:"state"`
	CPU       float64 `json:"cpu"` // -1 = unknown
	MemTotal  uint64  `json:"memTotal"`
	MemUsed   uint64  `json:"memUsed"`
	MemKnown  bool    `json:"memKnown"`
	DiskTotal uint64  `json:"diskTotal"`
	DiskUsed  uint64  `json:"diskUsed"`
}

func (m *model) loadServers() tea.Cmd {
	if !m.can("servers.manage") {
		return nil
	}
	return fetch(m, true, http.MethodGet, "/servers", nil, func(a struct {
		Items []server `json:"items"`
	}) tea.Cmd {
		m.servers = a.Items
		return nil
	})
}

func (m *model) drawServers(p *pane) {
	if len(m.servers) == 0 {
		return
	}
	head := func(text string, w int) cell { return cell{text: text, c: m.th.faint, w: w} }
	row := func(cells ...cell) {
		if p.w < 76 { // no room for the disk
			cells = cells[:3]
		}
		p.row(false, nil, cells...)
	}
	row(head(m.t("Server", "Sunucu"), 0), head(m.t("CPU", "İşlemci"), 9), head(m.t("Memory", "Bellek"), 20), head(m.t("Disk", "Disk"), 20))
	for _, s := range m.servers {
		cpu, memory, disk, c := "-", "-", "-", m.th.ink
		if s.State == "away" || s.State == "new" { // what we know is old
			memory, c = m.t("does not answer", "yanıt vermiyor"), m.th.bad
			if s.State == "new" {
				memory, c = m.t("not looked at yet", "henüz bakılmadı"), m.th.faint
			}
		} else {
			if s.CPU >= 0 {
				cpu = fmt.Sprintf("%.0f%%", s.CPU)
			}
			if s.MemKnown {
				memory = size(float64(s.MemUsed)) + " / " + size(float64(s.MemTotal))
			}
			if s.DiskTotal > 0 {
				disk = size(float64(s.DiskUsed)) + " / " + size(float64(s.DiskTotal))
			}
		}
		row(cell{text: s.Name, bold: true}, cell{text: cpu, w: 9}, cell{text: memory, w: 20, c: c}, cell{text: disk, w: 20})
	}
	p.add("")
}

func (m *model) drawMachine(p *pane) {
	s := m.system
	if s == nil {
		p.add(paint(m.th.faint, m.t("One moment…", "Bir saniye…")))
		return
	}
	p.add(strong(m.th.ink, one(s.Hostname)) + paint(m.th.faint, fmt.Sprintf("   %s · %s · %d %s · %s %s", one(s.Platform), one(s.Arch), s.Cores, m.t("cores", "çekirdek"), m.t("running for", "açık kaldığı süre"), m.long(s.UptimeSeconds))))
	p.add("")
	wide := max(10, min(50, p.w-44))
	share := func(used, total uint64) float64 { return float64(used) / float64(max(total, 1)) }
	gauge := func(name string, part float64, text string) {
		p.add(paint(m.th.soft, fit(name, 10)) + m.bar(part, wide) + strong(m.th.ink, fmt.Sprintf(" %3.0f%%", part*100)) + paint(m.th.faint, "  "+text))
	}
	of := func(used, total uint64) string { return size(float64(used)) + " / " + size(float64(total)) }
	gauge(m.t("CPU", "İşlemci"), s.Now.CPU/100, "")
	gauge(m.t("Memory", "Bellek"), share(s.Now.MemUsed, s.MemoryTotal), of(s.Now.MemUsed, s.MemoryTotal))
	gauge(m.t("Disk", "Disk"), share(s.Now.DiskUsed, s.DiskTotal), of(s.Now.DiskUsed, s.DiskTotal))
	p.add(paint(m.th.soft, fit(m.t("Network", "Ağ"), 10)) + paint(m.th.ink, "↓ "+size(s.Now.NetRx)+"/s   ↑ "+size(s.Now.NetTx)+"/s"))
	p.add("")

	m.drawServers(p)
	if h := min(6, p.left()-3-min(6, len(m.usage))); h >= 2 && len(m.history) > 1 {
		w := (p.w - 4) / 2
		cpu, mem := make([]float64, len(m.history)), make([]float64, len(m.history))
		for i, x := range m.history {
			cpu[i], mem[i] = x.CPU, share(x.MemUsed, s.MemoryTotal)*100
		}
		title := func(name string) string {
			return paint(m.th.faint, fit(ansi.Truncate(name+m.t(", last hour", ", son bir saat"), w, "…"), w))
		}
		p.add(title(m.t("CPU", "İşlemci")) + "    " + title(m.t("Memory", "Bellek")))
		a, b := chart(m.th.sea, cpu, 100, w, h), chart(m.th.apricot, mem, 100, w, h)
		for i := range a {
			p.add(a[i] + "    " + b[i])
		}
		ground := paint(m.th.line, strings.Repeat("─", w))
		p.add(ground + "    " + ground)
	}
	if len(m.usage) == 0 {
		return
	}
	p.row(false, nil, cell{text: m.t("App", "Uygulama"), c: m.th.faint}, cell{text: m.t("CPU", "İşlemci"), c: m.th.faint, w: 9}, cell{text: m.t("Memory", "Bellek"), c: m.th.faint, w: 20})
	for _, u := range m.usage {
		memory := size(u.MemoryBytes)
		if u.MemoryLimit > 0 {
			memory += " / " + size(u.MemoryLimit)
		}
		p.row(false, func() tea.Cmd {
			if m.find(u.AppID) == nil {
				return nil
			}
			return tea.Batch(m.show(pageApps), m.open(u.AppID))
		}, cell{text: u.Name, bold: true}, cell{text: fmt.Sprintf("%.1f%%", u.CPUPercent), w: 9}, cell{text: memory, w: 20})
	}
}
