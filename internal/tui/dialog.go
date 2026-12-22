package tui

import (
	"strings"
	"unicode"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
)

// input is a line that can be typed into.
type input struct {
	label  string
	text   []rune
	at     int
	hidden bool // like a password
	flag   bool // a yes or no instead of a text
	on     bool
	ghost  string // shown while it is empty
}

func (i *input) set(text string) { i.text = []rune(text); i.at = len(i.text) }

func (i *input) insert(text string) {
	add := []rune(strings.ReplaceAll(text, "\r\n", "\n"))
	if len(i.text)+len(add) > 32<<10 {
		return
	}
	i.text = append(i.text[:i.at:i.at], append(add, i.text[i.at:]...)...)
	i.at += len(add)
}

func (i *input) press(key, text string) {
	switch key {
	case "left":
		i.at = max(0, i.at-1)
	case "right":
		i.at = min(len(i.text), i.at+1)
	case "home", "ctrl+a":
		i.at = 0
	case "end", "ctrl+e":
		i.at = len(i.text)
	case "backspace", "ctrl+h":
		if i.at > 0 {
			i.text = append(i.text[:i.at-1:i.at-1], i.text[i.at:]...)
			i.at--
		}
	case "delete":
		if i.at < len(i.text) {
			i.text = append(i.text[:i.at:i.at], i.text[i.at+1:]...)
		}
	case "ctrl+u":
		i.set("")
	default:
		i.insert(text)
	}
}

// show draws the text around the cursor. Characters that would do something to the terminal become signs.
func (i *input) show(m *model, w int, active bool) string {
	if i.flag {
		box := "[ ] "
		if i.on {
			box = "[x] "
		}
		if active {
			return strong(m.th.apricot, box+i.label)
		}
		return paint(m.th.ink, box+i.label)
	}
	if len(i.text) == 0 && !active {
		return paint(m.th.faint, i.ghost)
	}
	from := max(0, i.at-w+2)
	var b strings.Builder
	for n, r := range append(i.text[from:len(i.text):len(i.text)], ' ') {
		if n >= w {
			break
		}
		end := from+n == len(i.text)
		switch {
		case end:
		case i.hidden:
			r = '•'
		case r == '\n':
			r = '↵'
		case !unicode.IsPrint(r):
			r = '·'
		}
		if active && from+n == i.at {
			b.WriteString(lipgloss.NewStyle().Reverse(true).Render(string(r)))
		} else {
			b.WriteString(paint(m.th.ink, string(r)))
		}
	}
	if len(i.text) == 0 && i.ghost != "" {
		b.WriteString(paint(m.th.faint, i.ghost))
	}
	return ansi.Truncate(b.String(), w, "") // wide letters
}

// dialog asks something before anything happens.
type dialog struct {
	title, text string
	yes         string // what the button says
	danger      bool
	table       []hint
	fields      []*input
	at          int
	do          func() tea.Cmd       // nil: there is nothing to decide
	choose      func(at int) tea.Cmd // a digit picks a line of the table
}

func (d *dialog) press(m *model, key, text string) tea.Cmd {
	switch key {
	case "esc", "ctrl+c":
		m.dialog = nil
		return nil
	case "enter":
		m.dialog = nil
		if d.do == nil {
			return nil
		}
		return d.do()
	}
	if d.choose != nil && len(key) == 1 && key[0] >= '1' && key[0] <= '9' {
		return d.choose(int(key[0] - '1'))
	}
	if len(d.fields) == 0 {
		switch key {
		case "y", "e": // yes, evet
			if d.do != nil {
				m.dialog = nil
				return d.do()
			}
		case "n", "h", "q", "?":
			m.dialog = nil
		}
		return nil
	}
	switch key {
	case "tab", "down":
		d.at = (d.at + 1) % len(d.fields)
	case "shift+tab", "up":
		d.at = (d.at + len(d.fields) - 1) % len(d.fields)
	default:
		if f := d.fields[d.at]; !f.flag {
			f.press(key, text)
		} else if key == "space" || text == " " {
			f.on = !f.on
		}
	}
	return nil
}

// over draws the dialog in the middle of what is behind it.
func (d *dialog) over(m *model, behind []string, at *pane) []string {
	w := min(72, at.w-4)
	p := &pane{m: m, w: w - 6, h: at.h - 4}
	head := m.th.navy
	if d.danger {
		head = m.th.bad
	}
	p.add(strong(head, d.title))
	p.add("")
	if d.text != "" {
		for _, l := range strings.Split(d.text, "\n") {
			p.text(m.th.ink, l)
		}
		p.add("")
	}
	for _, h := range d.table {
		p.add(strong(m.th.apricot, fit(h.key, 8)) + paint(m.th.ink, h.text))
	}
	if len(d.table) > 0 {
		p.add("")
	}
	spots := map[int]int{} // line → field
	for i, f := range d.fields {
		if !f.flag {
			p.add(paint(m.th.soft, f.label))
		}
		spots[len(p.lines)] = i
		if f.flag {
			p.add(f.show(m, p.w, i == d.at))
		} else {
			p.add(strong(m.th.apricot, "› ") + f.show(m, p.w-2, i == d.at))
		}
		p.add("")
	}
	yes, no := "", m.t("Close", "Kapat")
	if d.do != nil {
		yes, no = " "+d.yes+" ↵ ", m.t("Cancel", "Vazgeç")
	}
	no = " " + no + " esc "
	buttons := ""
	if yes != "" {
		buttons = lipgloss.NewStyle().Bold(true).Foreground(m.th.onNavy).Background(head).Render(yes) + "  "
	}
	p.add(buttons + paint(m.th.soft, no))

	x, y := (at.w-w)/2, max(0, (at.h-len(p.lines)-4)/2)
	line := func(s string) string { return paint(head, s) }
	box := []string{line("╭" + strings.Repeat("─", w-2) + "╮"), line("│") + strings.Repeat(" ", w-2) + line("│")}
	for _, l := range p.lines {
		box = append(box, line("│")+"  "+l+"  "+line("│"))
	}
	box = append(box, box[1], line("╰"+strings.Repeat("─", w-2)+"╯"))
	out := make([]string, len(behind))
	for i, l := range behind { // steps back while the question is open
		out[i] = paint(m.th.line, ansi.Strip(l))
	}
	for i, l := range box {
		if y+i < len(out) {
			b := out[y+i]
			out[y+i] = ansi.Cut(b, 0, x) + "\x1b[0m" + l + ansi.Cut(b, x+w, at.w)
		}
	}
	left, top := at.x+x+3, at.y+y+2
	for l, f := range spots {
		m.zones = append(m.zones, zone{left, top + l, p.w, func() tea.Cmd {
			if d.at == f || d.fields[f].flag {
				d.fields[f].on = !d.fields[f].on
			}
			d.at = f
			return nil
		}})
	}
	last := top + len(p.lines) - 1
	wide := ansi.StringWidth(yes)
	if yes != "" {
		m.zones = append(m.zones, zone{left, last, wide, func() tea.Cmd { return d.press(m, "enter", "") }})
		wide += 2
	}
	m.zones = append(m.zones, zone{left + wide, last, ansi.StringWidth(no), func() tea.Cmd { return d.press(m, "esc", "") }})
	return out
}
