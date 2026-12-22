package tui

import (
	"fmt"
	"image/color"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
)

// zone is a place that can be clicked.
type zone struct {
	x, y, w int
	do      func() tea.Cmd
}

func (m *model) click(x, y int) tea.Cmd {
	for i := len(m.zones) - 1; i >= 0; i-- { // what was drawn last lies on top
		if z := m.zones[i]; y == z.y && x >= z.x && x < z.x+z.w {
			return z.do()
		}
	}
	return nil
}

func paint(c color.Color, text string) string { return lipgloss.NewStyle().Foreground(c).Render(text) }
func strong(c color.Color, text string) string {
	return lipgloss.NewStyle().Foreground(c).Bold(true).Render(text)
}

// one makes a single line out of a text.
func one(text string) string { return strings.Join(strings.Fields(text), " ") }

// fit cuts a line or fills it up, so it is exactly w wide.
func fit(line string, w int) string {
	if w <= 0 {
		return ""
	}
	n := ansi.StringWidth(line)
	if n > w {
		line = ansi.Truncate(line, w, "…")
		n = ansi.StringWidth(line)
	}
	return line + strings.Repeat(" ", max(0, w-n))
}

// pane is a rectangle of the screen that is filled from the top.
type pane struct {
	m          *model
	x, y, w, h int
	lines      []string
}

func (p *pane) left() int { return p.h - len(p.lines) }

func (p *pane) add(line string, click ...func() tea.Cmd) {
	if p.left() <= 0 {
		return
	}
	if len(click) > 0 && click[0] != nil {
		p.m.zones = append(p.m.zones, zone{p.x, p.y + len(p.lines), p.w, click[0]})
	}
	p.lines = append(p.lines, fit(line, p.w))
}

// text adds a paragraph.
func (p *pane) text(c color.Color, text string) {
	for _, l := range strings.Split(ansi.Wrap(strings.TrimSpace(text), max(1, p.w-1), " "), "\n") {
		p.add(paint(c, l))
	}
}

// done returns exactly h lines.
func (p *pane) done() []string {
	for p.left() > 0 {
		p.add("")
	}
	return p.lines
}

// rest is the part below what is already there.
func (p *pane) rest() *pane { return &pane{m: p.m, x: p.x, y: p.y + len(p.lines), w: p.w, h: p.left()} }

// split makes two panes: next to each other on a wide screen, else one above the other.
func (p *pane) split(share float64) (a, b *pane, join func()) {
	r := p.rest()
	if r.w >= 100 {
		w := int(float64(r.w) * share)
		a = &pane{m: p.m, x: r.x, y: r.y, w: w, h: r.h}
		b = &pane{m: p.m, x: r.x + w + 3, y: r.y, w: r.w - w - 3, h: r.h}
		return a, b, func() {
			bar := paint(p.m.th.line, " │ ")
			right := b.done()
			for i, l := range a.done() {
				p.add(l + bar + right[i])
			}
		}
	}
	h := max(1, r.h/2)
	a = &pane{m: p.m, x: r.x, y: r.y, w: r.w, h: h}
	b = &pane{m: p.m, x: r.x, y: r.y + h + 1, w: r.w, h: max(0, r.h-h-1)}
	return a, b, func() {
		for _, l := range a.done() {
			p.add(l)
		}
		p.add(paint(p.m.th.line, strings.Repeat("─", p.w)))
		for _, l := range b.done() {
			p.add(l)
		}
	}
}

// cell is one column of a row. The one with width 0 takes what is left; a row can have two of them.
type cell struct {
	text string
	c    color.Color
	bold bool
	w    int
}

func (p *pane) row(chosen bool, click func() tea.Cmd, cells ...cell) {
	th, free, open := p.m.th, p.w-2, 0
	for _, c := range cells {
		free -= c.w + 1
		if c.w == 0 {
			open++
		}
	}
	base := lipgloss.NewStyle()
	mark := base.Foreground(th.apricot)
	line := "  "
	if chosen {
		base = base.Background(th.selected)
		line = mark.Background(th.selected).Render("▌ ")
	}
	for _, c := range cells {
		w := c.w
		if w == 0 {
			w = max(1, free/max(1, open))
		}
		if c.c == nil {
			c.c = th.ink
		}
		line += base.Foreground(c.c).Bold(c.bold).Render(fit(one(c.text), w)) + base.Render(" ")
	}
	p.add(line, click)
}

// window is the first row to draw so that the chosen one can be seen.
func window(chosen, count, height int) int { return max(0, min(chosen-height/2, count-height)) }

// hint is a key and what it does. It can be clicked too.
type hint struct{ key, text string }

func (m *model) View() tea.View {
	m.zones = m.zones[:0]
	v := tea.View{AltScreen: true, WindowTitle: "Gocker"}
	if m.mouse {
		v.MouseMode = tea.MouseModeCellMotion
	}
	if m.w < 40 || m.h < 12 {
		if m.w > 0 {
			v.Content = m.t("This window is too small for Gocker. Please make it larger.", "Bu pencere Gocker için çok küçük. Lütfen büyütün.")
			v.Content = ansi.Wrap(v.Content, m.w, " ")
		}
		return v
	}
	all := &pane{m: m, w: m.w, h: m.h}
	m.drawHead(all)
	notice := m.noticeLines()
	body := &pane{m: m, x: 1, y: 2, w: m.w - 2, h: m.h - 4 - len(notice)}
	switch m.page {
	case pageApps:
		m.drawApps(body)
	case pageMachine:
		m.drawMachine(body)
	case pageSecurity:
		m.drawSecurity(body)
	}
	lines := body.done()
	if m.dialog != nil {
		m.zones = m.zones[:0] // only the question can be answered now
		lines = m.dialog.over(m, lines, body)
	}
	for _, l := range lines {
		all.add(" " + l)
	}
	for _, l := range notice {
		all.add(l)
	}
	all.add(paint(m.th.line, strings.Repeat("─", m.w)))
	m.drawKeys(all)
	v.Content = strings.Join(all.done(), "\n")
	return v
}

func (m *model) drawHead(p *pane) {
	line, x := " "+strong(m.th.navy, "ʕ◔ϖ◔ʔ Gocker")+"  ", 16
	for i, name := range []string{m.t("Apps", "Uygulamalar"), m.t("Machine", "Makine"), m.t("Security", "Güvenlik")} {
		to := page(i)
		if !m.maySee(to) {
			continue
		}
		label := " " + name + " "
		style := lipgloss.NewStyle().Foreground(m.th.soft)
		if to == m.page {
			style = lipgloss.NewStyle().Foreground(m.th.onNavy).Background(m.th.navy).Bold(true)
		}
		w := ansi.StringWidth(label)
		m.zones = append(m.zones, zone{x, 0, w, func() tea.Cmd { return m.show(to) }})
		line += style.Render(label) + " "
		x += w + 1
	}
	right := paint(m.th.faint, one(m.Clean(m.Address, false)))
	if m.offline {
		right = strong(m.th.bad, m.t("● no connection", "● bağlantı yok"))
	} else if m.busy > 0 {
		right = paint(m.th.apricot, m.spinner()) + " " + right
	}
	if gap := m.w - ansi.StringWidth(line) - ansi.StringWidth(right) - 1; gap >= 0 {
		line += strings.Repeat(" ", gap) + right
	}
	p.add(line)
	p.add(paint(m.th.line, strings.Repeat("─", m.w)))
}

func (m *model) spinner() string { return string([]rune("⠋⠙⠹⠸⠼⠴⠦⠧⠇⠏")[m.spin%10]) }

func (m *model) noticeLines() []string {
	if m.notice == "" {
		return nil
	}
	c, sign := m.th.info, "›"
	switch m.mood {
	case "ok":
		c, sign = m.th.good, "✓"
	case "bad":
		c, sign = m.th.bad, "!"
	}
	var out []string
	for i, l := range strings.Split(ansi.Wrap(m.notice, m.w-5, " "), "\n") {
		if i == 5 {
			break
		}
		out = append(out, " "+strong(c, sign)+" "+paint(c, l))
		sign = " "
	}
	return out
}

func (m *model) drawKeys(p *pane) {
	line, x := " ", 1
	for _, h := range m.keys() {
		w := ansi.StringWidth(h.key) + 1 + ansi.StringWidth(h.text)
		if x+w > p.w {
			break
		}
		m.zones = append(m.zones, zone{x, p.y + len(p.lines), w, func() tea.Cmd { return m.press(h.key, "") }})
		line += strong(m.th.apricot, h.key) + " " + paint(m.th.soft, h.text) + "   "
		x += w + 3
	}
	p.add(line)
}

// bar shows a share between 0 and 1.
func (m *model) bar(share float64, w int) string {
	share = max(0, min(1, share))
	c := m.th.good
	switch {
	case share >= 0.9:
		c = m.th.bad
	case share >= 0.75:
		c = m.th.warn
	}
	full := int(share*float64(w) + 0.5)
	return paint(c, strings.Repeat("█", full)) + paint(m.th.line, strings.Repeat("░", w-full))
}

// chart draws values from 0 to top as columns, the newest on the right.
func chart(c color.Color, values []float64, top float64, w, h int) []string {
	if len(values) > w { // several values share a column: the highest is what matters
		short := make([]float64, w)
		for i, v := range values {
			at := i * w / len(values)
			short[at] = max(short[at], v)
		}
		values = short
	}
	const steps = " ▁▂▃▄▅▆▇█"
	out := make([]string, h)
	for y := range h {
		line := strings.Repeat(" ", w-len(values))
		for _, v := range values {
			filled := int(v/max(top, 1e-9)*float64(h*8) + 0.5)
			if v > 0 {
				filled = max(filled, 1)
			}
			line += string([]rune(steps)[max(0, min(8, filled-(h-1-y)*8))])
		}
		out[y] = paint(c, line)
	}
	return out
}

func size(b float64) string {
	unit := 0
	for b >= 1000 && unit < 5 { // so 1000 MB is already 1.0 GB
		b /= 1024
		unit++
	}
	name := []string{"B", "KB", "MB", "GB", "TB", "PB"}[unit]
	if b < 10 && unit > 0 {
		return fmt.Sprintf("%.1f %s", b, name)
	}
	return fmt.Sprintf("%.0f %s", b, name)
}

func (m *model) ago(ms int64) string {
	d := time.Since(time.UnixMilli(ms))
	switch {
	case ms == 0:
		return "-"
	case d < time.Minute:
		return m.t("just now", "az önce")
	case d < time.Hour:
		return fmt.Sprintf(m.t("%d min ago", "%d dk önce"), int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf(m.t("%d h ago", "%d sa önce"), int(d.Hours()))
	case d < 30*24*time.Hour:
		return fmt.Sprintf(m.t("%d days ago", "%d gün önce"), int(d.Hours()/24))
	}
	return time.UnixMilli(ms).Format("2006-01-02")
}

func (m *model) long(seconds uint64) string {
	d := time.Duration(seconds) * time.Second
	if d >= 48*time.Hour {
		return fmt.Sprintf(m.t("%d days", "%d gün"), int(d.Hours()/24))
	}
	return fmt.Sprintf(m.t("%d h %d min", "%d sa %d dk"), int(d.Hours()), int(d.Minutes())%60)
}

const whale = `        ʕ◔ϖ◔ʔ
    ___/|___|\____     __ __
   /   ·          \___/  V  \
  (                      __ /
   \___________________/
 ~~~~~~~~~~~~~~~~~~~~~~~~~~~~~~`

func (p *pane) mascot() {
	if p.left() < 14 || p.w < 40 {
		return
	}
	p.add("")
	for i, l := range strings.Split(whale, "\n") {
		c := p.m.th.sea
		if i == 0 {
			c = p.m.th.apricot
		}
		p.add("  " + strong(c, l))
	}
	p.add("")
}
