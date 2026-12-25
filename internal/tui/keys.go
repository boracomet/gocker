package tui

import (
	"net/http"
	"strconv"
	"strings"

	tea "charm.land/bubbletea/v2"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/lang"
)

func (m *model) maySee(p page) bool {
	switch p {
	case pageMachine:
		return m.can("monitoring.view")
	case pageSecurity:
		return m.can("security.view")
	}
	return true
}

func (m *model) show(to page) tea.Cmd {
	if !m.maySee(to) {
		return nil
	}
	m.home()
	m.page = to
	switch to {
	case pageMachine:
		return m.openMachine()
	case pageSecurity:
		return m.openSecurity(http.MethodGet, "/security")
	}
	return nil
}

func (m *model) nextPage(by int) tea.Cmd {
	to := m.page
	for range 3 {
		to = (to + page(by) + 3) % 3
		if m.maySee(to) {
			break
		}
	}
	return m.show(to)
}

// keys are the hints at the bottom, the most useful first.
func (m *model) keys() []hint {
	if m.dialog != nil {
		return nil
	}
	if m.filtering {
		return []hint{{"enter", m.t("done", "tamam")}, {"esc", m.t("show all", "hepsini göster")}}
	}
	last := []hint{{"?", m.t("help", "yardım")}, {"q", m.t("quit", "çık")}}
	switch {
	case m.page == pageMachine:
		return append([]hint{{"tab", m.t("next page", "sonraki sayfa")}}, last...)
	case m.page == pageSecurity:
		return append([]hint{{"c", m.t("copy command", "komutu kopyala")}, {"r", m.t("check again", "yeniden kontrol et")}, {"tab", m.t("next page", "sonraki sayfa")}}, last...)
	}
	a := m.current()
	if a == nil {
		return append([]hint{{"w", m.t("web panel", "web paneli")}}, last...)
	}
	var out []hint
	switch {
	case m.opened == "":
		out = append(out, hint{"enter", m.t("open", "aç")})
	default:
		out = append(out, hint{"esc", m.t("back", "geri")})
	}
	if a.mayUse() {
		switch {
		case m.shown != nil && pending(m.shown.Status):
			if a.mayApprove(*m.shown) {
				out = append(out, hint{"y", m.t("let it go live", "yayına al")})
			}
			out = append(out, hint{"x", m.t("cancel version", "sürümü iptal et")})
		case m.opened != "" && m.part == partVersions && m.shown == nil && len(m.versions) > 0:
			out = append(out, hint{"enter", m.t("log", "günlük")})
			if a.mayApprove(m.versions[m.version].Deployment) {
				out = append(out, hint{"y", m.t("let it go live", "yayına al")}, hint{"x", m.t("cancel version", "sürümü iptal et")})
			} else {
				out = append(out, hint{"b", m.t("go back to it", "bu sürüme dön")})
			}
		case m.opened != "" && m.part == partVars:
			out = append(out, hint{"a", m.t("add", "ekle")}, hint{"enter", m.t("change", "değiştir")}, hint{"x", m.t("delete", "sil")})
		}
		stop := m.t("stop", "durdur")
		if a.State == "stopped" {
			stop = m.t("start", "başlat")
		}
		out = append(out, hint{"d", m.t("publish", "yayınla")}, hint{"s", stop}, hint{"r", m.t("restart", "yeniden başlat")})
	}
	out = append(out, hint{"o", m.t("browser", "tarayıcı")})
	if a.Web && a.Level == "manage" {
		out = append(out, hint{"p", m.t("temporary address", "geçici adres")})
	}
	if m.opened == "" {
		out = append(out, hint{"/", m.t("search", "ara")})
	}
	return append(out, last...)
}

// typed takes text that was pasted.
func (m *model) typed(text string) tea.Cmd {
	switch {
	case m.dialog != nil && len(m.dialog.fields) > 0:
		if f := m.dialog.fields[m.dialog.at]; !f.flag {
			f.insert(text)
		}
	case m.filtering:
		m.filter.insert(one(text))
	}
	return nil
}

func (m *model) press(key, text string) tea.Cmd {
	if m.dialog != nil {
		return m.dialog.press(m, key, text)
	}
	if key == "ctrl+c" {
		return tea.Quit
	}
	if m.filtering {
		switch key {
		case "enter":
			m.filtering = false
		case "esc":
			m.filtering = false
			m.filter.set("")
		case "up", "down":
			return m.move(map[string]int{"up": -1, "down": 1}[key])
		default:
			m.filter.press(key, text)
		}
		return nil
	}
	switch key {
	case "q":
		return tea.Quit
	case "?":
		m.dialog = &dialog{title: m.t("Keys", "Tuşlar"), table: m.help()}
		return nil
	case "tab":
		if m.opened == "" {
			return m.nextPage(1)
		}
		return m.nextPart(1)
	case "shift+tab":
		if m.opened == "" {
			return m.nextPage(-1)
		}
		return m.nextPart(-1)
	case "1", "2", "3":
		return m.show(page(key[0] - '1'))
	case "up", "k":
		return m.move(-1)
	case "down", "j":
		return m.move(1)
	case "pgup":
		return m.move(-max(1, m.h-10))
	case "pgdown", "space":
		return m.move(max(1, m.h-10))
	case "home", "g":
		return m.move(-1 << 20)
	case "end", "G":
		return m.move(1 << 20)
	case "w":
		return m.browse(m.Address)
	case "m":
		m.mouse = !m.mouse
		if m.mouse {
			return m.say("", m.t("The mouse works in Gocker again.", "Fare yeniden Gocker'da çalışıyor."))
		}
		return m.say("", m.t("The mouse belongs to your terminal now, so you can select text. Press m to get it back.", "Fare artık terminalinizin: metin seçebilirsiniz. Geri almak için m tuşuna basın."))
	case "t":
		m.dark = !m.dark
		m.th = newTheme(m.dark)
		return nil
	case "l":
		return m.askLanguage()
	}
	switch m.page {
	case pageSecurity:
		switch key {
		case "c":
			return m.copy()
		case "r":
			m.turn++
			return m.openSecurity(http.MethodPost, "/security/run")
		}
	case pageApps:
		return m.appKey(key)
	}
	return nil
}

func (m *model) appKey(key string) tea.Cmd {
	switch key {
	case "/":
		if m.opened == "" {
			m.filtering = true
		}
		return nil
	case "esc", "backspace":
		if m.opened != "" {
			return m.back()
		}
		m.filter.set("")
		return nil
	case "right":
		if m.opened != "" {
			return m.nextPart(1)
		}
	case "left":
		if m.opened != "" {
			return m.nextPart(-1)
		}
	}
	found := m.current()
	if found == nil {
		return nil
	}
	a := *found
	if key == "o" {
		return m.browse(a.URL)
	}
	if key == "enter" && m.opened == "" {
		return m.open(a.ID)
	}
	if key == "p" && a.Web && a.Level == "manage" {
		return m.share(a)
	}
	if m.opened != "" && m.shown == nil && m.part == partVersions && len(m.versions) > 0 {
		switch key {
		case "enter":
			return m.openVersion(m.versions[m.version].Deployment)
		case "b":
			if a.mayUse() {
				return m.rollback(a, m.versions[m.version])
			}
		case "x":
			if v := m.versions[m.version]; a.mayUse() && pending(v.Status) {
				return m.stopVersion(v.Deployment)
			}
		case "y":
			if v := m.versions[m.version]; a.mayApprove(v.Deployment) {
				return m.approve(v.Deployment)
			}
		}
	}
	if m.opened != "" && m.part == partVars && a.Level == "manage" {
		switch {
		case key == "a":
			return m.editVar(core.EnvVar{})
		case key == "enter" && len(m.vars) > 0:
			return m.editVar(m.vars[m.variable])
		case (key == "x" || key == "delete") && len(m.vars) > 0:
			return m.dropVar(m.vars[m.variable])
		}
	}
	if !a.mayUse() {
		if strings.Contains("dsr", key) {
			return m.say("", m.t("Your role may only look at this app.", "Rolünüz bu uygulamaya yalnızca bakabilir."))
		}
		return nil
	}
	switch key {
	case "d":
		return m.deploy(a)
	case "s":
		return m.startOrStop(a)
	case "r":
		return m.restart(a)
	case "x":
		if m.shown != nil && pending(m.shown.Status) {
			return m.stopVersion(*m.shown)
		}
	case "y":
		if m.shown != nil && a.mayApprove(*m.shown) {
			return m.approve(*m.shown)
		}
	}
	return nil
}

func (m *model) nextPart(by int) tea.Cmd {
	to := (m.part + part(by) + parts) % parts
	if a := m.current(); to == partVars && (a == nil || a.Level != "manage") {
		to = (to + part(by) + parts) % parts
	}
	return m.turnTo(to)
}

func (m *model) wheel(by int) tea.Cmd {
	if m.dialog != nil {
		return nil
	}
	if m.logOpen() {
		by *= 3
	}
	return m.move(by)
}

func (m *model) logOpen() bool {
	return m.page == pageApps && m.opened != "" && (m.shown != nil || m.part == partLog)
}

// move goes down in what is on the screen, or up when by is negative.
func (m *model) move(by int) tea.Cmd {
	to := func(at, count int) int { return max(0, min(at+by, count-1)) }
	switch {
	case m.logOpen():
		m.log.scroll(-by)
	case m.page == pageSecurity && m.report != nil:
		m.check, m.copied = to(m.check, len(m.report.Items)), 0
	case m.page != pageApps:
	case m.opened == "":
		if list := m.listed(); len(list) > 0 {
			m.chosen = list[to(m.index(list), len(list))].ID
		}
	case m.part == partVersions:
		m.version = to(m.version, len(m.versions))
	case m.part == partVars:
		m.variable = to(m.variable, len(m.vars))
	}
	return nil
}

// help is a table of all keys.
func (m *model) help() []hint {
	return []hint{
		{"↑ ↓", m.t("move", "gezin")},
		{"enter", m.t("open", "aç")},
		{"esc", m.t("back", "geri")},
		{"tab", m.t("next page or tab, also 1 2 3", "sonraki sayfa ya da sekme, 1 2 3 de olur")},
		{"d", m.t("publish the newest version", "en yeni sürümü yayınla")},
		{"s", m.t("stop or start", "durdur ya da başlat")},
		{"r", m.t("restart", "yeniden başlat")},
		{"b", m.t("go back to the chosen version", "seçili sürüme dön")},
		{"y", m.t("let a version go live that waits for approval", "onay bekleyen bir sürümü yayına al")},
		{"x", m.t("cancel a version, delete a variable", "sürümü iptal et, değişkeni sil")},
		{"o", m.t("open the app in the browser", "uygulamayı tarayıcıda aç")},
		{"p", m.t("open or close a temporary address on the internet", "internette geçici bir adres aç ya da kapat")},
		{"w", m.t("open the web panel", "web panelini aç")},
		{"/", m.t("search an app", "uygulama ara")},
		{"m", m.t("mouse on or off, to select text", "metin seçmek için fareyi aç ya da kapat")},
		{"t", m.t("light or dark", "açık ya da koyu")},
		{"l", m.t("language", "dil")},
		{"q", m.t("quit", "çık")},
	}
}

// askLanguage lists the languages. A digit chooses one, and the next start remembers it.
func (m *model) askLanguage() tea.Cmd {
	d := &dialog{title: m.t("Language", "Dil"), choose: func(at int) tea.Cmd {
		if at >= len(lang.All) {
			return nil
		}
		m.dialog, m.Locale = nil, lang.All[at].Code
		if m.Speak == nil {
			return nil
		}
		speak, code := m.Speak, m.Locale
		return func() tea.Msg {
			if err := speak(code); err != nil {
				return answer(func() tea.Cmd { m.busy++; return m.fail(err) }) // answer takes one away
			}
			return nil
		}
	}}
	for i, l := range lang.All {
		d.table = append(d.table, hint{strconv.Itoa(i + 1), l.Name})
	}
	m.dialog = d
	return nil
}
