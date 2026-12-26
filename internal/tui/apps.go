package tui

import (
	"fmt"
	"image/color"
	"net/http"
	"net/url"
	"slices"
	"strings"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/boracomet/gocker/internal/core"
)

// logView holds the newest lines of a log.
type logView struct {
	lines []string
	up    int    // how many lines the person scrolled back; 0 follows the end
	fresh bool   // the panel is about to send everything again
	note  string // what is wrong
}

const maxLines = 3000

func (l *logView) add(line string) {
	if l.fresh {
		l.lines, l.fresh = nil, false
	}
	l.lines = append(l.lines, line)
	if l.up > 0 {
		l.up++ // what is being read stays where it is
	}
	if len(l.lines) > maxLines {
		l.lines = append([]string(nil), l.lines[len(l.lines)-maxLines+500:]...)
	}
	l.up = min(l.up, len(l.lines)-1)
}

func (l *logView) scroll(by int) { l.up = max(0, min(l.up+by, len(l.lines)-1)) }

func (l *logView) draw(p *pane) {
	h := p.left()
	if l.note != "" {
		h -= 2
	}
	if l.up > 0 {
		h--
	}
	var out []string
	for i := len(l.lines) - 1 - l.up; i >= 0 && len(out) < h; i-- {
		rows := strings.Split(ansi.Hardwrap(l.lines[i], p.w, true), "\n")
		slices.Reverse(rows)
		out = append(out, rows...)
	}
	out = out[:max(0, min(len(out), h))]
	slices.Reverse(out)
	for _, row := range out {
		p.add(row + "\x1b[0m")
	}
	if len(out) == 0 && l.note == "" {
		p.add(paint(p.m.th.faint, p.m.t("Nothing was written yet.", "Henüz bir şey yazılmadı.")))
	}
	if l.up > 0 {
		p.add(paint(p.m.th.apricot, fmt.Sprintf(p.m.t("↓ %d newer lines (end)", "↓ %d yeni satır daha (end)"), l.up)), func() tea.Cmd { l.up = 0; return nil })
	}
	if l.note != "" {
		p.add("")
		p.add(paint(p.m.th.warn, one(l.note)))
	}
}

func (m *model) loadApps() tea.Cmd {
	return fetch(m, false, http.MethodGet, "/apps", nil, func(a struct {
		Items []app `json:"items"`
	}) tea.Cmd {
		m.apps, m.loaded = a.Items, true
		slices.SortStableFunc(m.apps, func(a, b app) int {
			return strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name))
		})
		if m.opened != "" && m.find(m.opened) == nil {
			m.home()
			return m.say("", m.t("This app was deleted.", "Bu uygulama silindi."))
		}
		return nil
	})
}

func (m *model) find(id string) *app {
	if i := slices.IndexFunc(m.apps, func(a app) bool { return a.ID == id }); i >= 0 {
		return &m.apps[i]
	}
	return nil
}

// listed are the apps that match what was typed after "/".
func (m *model) listed() []app {
	want := strings.ToLower(one(string(m.filter.text)))
	return slices.DeleteFunc(slices.Clone(m.apps), func(a app) bool {
		return !strings.Contains(strings.ToLower(a.Name+" "+a.Slug+" "+a.RepoName), want)
	})
}

// current is the app that keys act on.
func (m *model) current() *app {
	if m.opened != "" {
		return m.find(m.opened)
	}
	list := m.listed()
	if len(list) == 0 {
		return nil
	}
	return m.find(list[m.index(list)].ID)
}

func (m *model) index(list []app) int {
	return max(0, slices.IndexFunc(list, func(a app) bool { return a.ID == m.chosen }))
}

func (m *model) stateName(state string) string {
	switch state {
	case "running":
		return m.t("Running", "Çalışıyor")
	case "unchecked":
		return m.t("Cannot be checked", "Kontrol edilemiyor")
	case "sleeping":
		return m.t("Sleeping", "Uyuyor")
	case "stopped":
		return m.t("Stopped", "Durduruldu")
	case "deploying":
		return m.t("Publishing", "Yayınlanıyor")
	case "crashed":
		return m.t("Keeps crashing", "Sürekli çöküyor")
	case "failed":
		return m.t("Could not start", "Başlatılamadı")
	case "new":
		return m.t("Not published yet", "Henüz yayınlanmadı")
	}
	return state
}

func (m *model) statusName(status string) string {
	switch status {
	case core.DeployQueued:
		return m.t("Waiting", "Sırada")
	case core.DeployBuilding:
		return m.t("Building", "Hazırlanıyor")
	case core.DeployStarting:
		return m.t("Starting", "Başlatılıyor")
	case core.DeployWaiting:
		return m.t("Waits to go live", "Yayına girmeyi bekliyor")
	case core.DeployLive:
		return m.t("Live", "Yayında")
	case core.DeployTrial:
		return m.t("On trial", "Deneniyor")
	case core.DeployReplaced:
		return m.t("Earlier version", "Önceki sürüm")
	case core.DeployFailed:
		return m.t("Failed", "Başarısız")
	case core.DeployCanceled:
		return m.t("Canceled", "İptal edildi")
	case core.DeploySuperseded:
		return m.t("Skipped", "Atlandı")
	case core.DeploySkipped:
		return m.t("Not needed", "Gerekmedi")
	}
	return status
}

func (m *model) dot(state string) string {
	switch state {
	case "deploying", core.DeployQueued, core.DeployBuilding, core.DeployStarting:
		return m.spinner()
	case "running", core.DeployLive, core.DeployTrial:
		return "●"
	case "crashed", "failed":
		return "▲"
	}
	return "○"
}

func versionName(d *core.Deployment) string {
	if d == nil {
		return "-"
	}
	name := fmt.Sprintf("#%d", d.Number)
	if d.CommitSHA != "" {
		name += " " + d.CommitSHA[:min(7, len(d.CommitSHA))]
	}
	return name
}

func (m *model) drawApps(p *pane) {
	if m.opened != "" {
		if a := m.find(m.opened); a != nil {
			m.drawApp(p, a)
		}
		return
	}
	if !m.loaded {
		p.mascot()
		p.add(paint(m.th.faint, m.t("One moment…", "Bir saniye…")))
		return
	}
	if len(m.apps) == 0 {
		p.mascot()
		p.add(strong(m.th.ink, m.t("There is nothing on board yet.", "Gemide henüz bir şey yok.")))
		p.text(m.th.soft, m.t("Create your first app in the web panel, then manage it here. Press w to open the panel.", "İlk uygulamanızı web panelinde oluşturun, sonra buradan yönetin. Paneli açmak için w tuşuna basın."))
		return
	}
	if m.filtering || len(m.filter.text) > 0 {
		p.add(strong(m.th.apricot, "/ ") + m.filter.show(m, p.w-2, m.filtering))
	}
	list := m.listed()
	if len(list) == 0 {
		p.add(paint(m.th.faint, m.t("No app has this name.", "Bu adda bir uygulama yok.")))
		return
	}
	at := m.index(list)
	draw := func(q *pane, wide bool) {
		columns := func(name, state, version, address cell) []cell {
			name.w, state.w, version.w, address.w = 0, 20, 14, 0
			switch {
			case q.w < 60:
				return []cell{name, state}
			case !wide:
				return []cell{name, state, version}
			}
			return []cell{name, state, version, address}
		}
		title := func(en, tr string) cell { return cell{text: m.t(en, tr), c: m.th.faint} }
		q.row(false, nil, columns(title("Name", "Ad"), title("State", "Durum"), title("Version", "Sürüm"), title("Address", "Adres"))...)
		from := window(at, len(list), q.left())
		for i, a := range list[from:min(len(list), from+q.left())] {
			q.row(from+i == at, func() tea.Cmd {
				if m.chosen == a.ID {
					return m.open(a.ID)
				}
				m.chosen = a.ID
				return nil
			}, columns(cell{text: a.Name, bold: true}, cell{text: m.dot(a.shown()) + " " + m.stateName(a.shown()), c: m.th.state(a.shown())},
				cell{text: versionName(a.Current), c: m.th.soft}, cell{text: a.URL, c: m.th.info})...)
		}
	}
	if p.w < 100 {
		draw(p, true)
		return
	}
	left, right, join := p.split(0.56)
	draw(left, false)
	m.drawCard(right, list[at])
	join()
}

// drawCard shows the app under the cursor.
func (m *model) drawCard(p *pane, a app) {
	p.add(strong(m.th.ink, one(a.Name)))
	p.add(strong(m.th.state(a.shown()), m.dot(a.shown())+" "+m.stateName(a.shown())))
	if h := a.Health.In(m.Locale); h != "" {
		p.text(m.th.soft, h)
	}
	p.add("")
	line := func(name, value string, c color.Color) {
		if value != "" {
			p.add(paint(m.th.faint, fit(name, 12)) + paint(c, one(value)))
		}
	}
	line(m.t("Address", "Adres"), a.URL, m.th.info)
	line(m.t("Temporary", "Geçici"), m.shareText(a), m.th.info)
	line(m.t("Code", "Kod"), a.RepoName, m.th.ink)
	if a.RepoName != "" {
		line(m.t("Branch", "Dal"), a.Branch, m.th.ink)
	}
	line(m.t("Image", "İmaj"), a.Image, m.th.ink)
	line(m.t("Memory", "Bellek"), m.limit(a.MemoryMB), m.th.ink)
	if d := a.Current; d != nil {
		p.add("")
		p.add(strong(m.th.navy, m.t("Online now", "Şu an yayında")))
		p.add(paint(m.th.ink, versionName(d)) + paint(m.th.faint, "  "+m.ago(d.CreatedAt)))
		if d.CommitMessage != "" {
			p.text(m.th.soft, one(d.CommitMessage))
		}
	}
	if d := a.Latest; d != nil && d.Status == core.DeployFailed {
		p.add("")
		p.add(strong(m.th.bad, m.tf("Version %d did not go live", "%d numaralı sürüm yayına giremedi", d.Number)))
		p.text(m.th.soft, d.Error.In(m.Locale))
	}
}

// shareText is the temporary address of an app, or how far it is. "" when nobody asked for one.
func (m *model) shareText(a app) string {
	switch {
	case a.Share == nil:
		return ""
	case a.Share.Status == "failed":
		return a.Share.Problem.In(m.Locale)
	case a.Share.Status == "open":
		return a.Share.URL
	}
	return m.spinner() + " " + m.t("Connecting", "Bağlanıyor")
}

func (m *model) limit(mb int) string {
	if mb == 0 {
		return ""
	}
	return m.tf("at most %s", "en fazla %s", size(float64(mb)*(1<<20)))
}

func (m *model) drawApp(p *pane, a *app) {
	state := strong(m.th.state(a.shown()), m.dot(a.shown())+" "+m.stateName(a.shown()))
	p.add(paint(m.th.faint, "‹ ")+strong(m.th.ink, one(a.Name))+"   "+state+"   "+paint(m.th.info, one(a.URL)), m.back)
	if h := a.Health.In(m.Locale); h != "" && a.shown() != "running" {
		p.text(m.th.soft, h)
	}
	if text := m.shareText(*a); text != "" {
		p.add(paint(m.th.faint, m.t("Temporary address", "Geçici adres")+"  ") + paint(m.th.info, one(text)))
	}
	line, x := "", p.x
	for i, name := range []string{m.t("Log", "Günlük"), m.t("Versions", "Sürümler"), m.t("Variables", "Değişkenler")} {
		if part(i) == partVars && a.Level != "manage" {
			continue
		}
		style := lipgloss.NewStyle().Foreground(m.th.soft)
		if part(i) == m.part {
			style = lipgloss.NewStyle().Foreground(m.th.navy).Bold(true).Underline(true)
		}
		w := ansi.StringWidth(name)
		m.zones = append(m.zones, zone{x, p.y + len(p.lines) + 1, w, func() tea.Cmd { return m.turnTo(part(i)) }})
		line += style.Render(name) + "    "
		x += w + 4
	}
	p.add("")
	p.add(line)
	p.add("")
	switch {
	case m.shown != nil:
		d := m.shown
		p.add(strong(m.th.state(d.Status), m.dot(d.Status)+" "+versionName(d)+"  "+m.statusName(d.Status)) + paint(m.th.faint, "  "+one(d.CommitMessage)))
		if d.Status == core.DeployFailed && !d.Error.IsZero() {
			p.text(m.th.bad, d.Error.In(m.Locale))
		}
		p.add("")
		m.log.draw(p)
	case m.part == partLog:
		m.log.draw(p)
	case m.part == partVersions:
		m.drawVersions(p)
	case m.part == partVars:
		m.drawVars(p)
	}
}

func (m *model) drawVersions(p *pane) {
	if len(m.versions) == 0 {
		p.add(paint(m.th.faint, m.t("There is no version yet. Press d to publish the first one.", "Henüz bir sürüm yok. İlkini yayınlamak için d tuşuna basın.")))
		return
	}
	from := window(m.version, len(m.versions), p.left())
	for i, v := range m.versions[from:min(len(m.versions), from+p.left())] {
		at := from + i
		cells := []cell{{text: versionName(&v.Deployment), bold: true, w: 14}, {text: m.dot(v.Status) + " " + m.statusName(v.Status), c: m.th.state(v.Status), w: 18}, {text: m.ago(v.CreatedAt), c: m.th.faint, w: 14}, {text: v.CommitMessage, c: m.th.soft}}
		if p.w >= 100 {
			cells = append(cells, cell{text: v.CreatedByName, c: m.th.faint, w: 20})
		}
		p.row(at == m.version, func() tea.Cmd {
			if m.version == at {
				return m.openVersion(v.Deployment)
			}
			m.version = at
			return nil
		}, cells...)
	}
}

// home goes back to the list of apps.
func (m *model) home() {
	m.watch("")
	m.turn++
	m.opened, m.shown, m.part = "", nil, partLog
}

func (m *model) back() tea.Cmd {
	if m.shown != nil {
		return m.turnTo(partVersions)
	}
	m.home()
	return nil
}

func (m *model) open(id string) tea.Cmd {
	m.opened, m.chosen = id, id
	return m.turnTo(partLog)
}

func (m *model) turnTo(to part) tea.Cmd {
	m.turn++
	m.part, m.shown, m.version, m.variable = to, nil, 0, 0
	m.versions, m.vars = nil, nil
	switch to {
	case partVersions:
		m.watch("")
		return m.loadVersions()
	case partVars:
		m.watch("")
		return m.loadVars()
	}
	return m.openLog()
}

func (m *model) path(more string) string { return "/apps/" + url.PathEscape(m.opened) + more }

func (m *model) openLog() tea.Cmd {
	m.log = logView{}
	return m.watch(m.path("/logs?tail=300"))
}

func (m *model) loadVersions() tea.Cmd {
	return fetch(m, true, http.MethodGet, m.path("/deployments?limit=50"), nil, func(a struct {
		Items []version `json:"items"`
	}) tea.Cmd {
		m.versions = a.Items
		slices.SortStableFunc(m.versions, func(a, b version) int { return b.Number - a.Number })
		m.version = max(0, min(m.version, len(m.versions)-1))
		return nil
	})
}

// openVersion shows how a version was made, live while it is being made.
func (m *model) openVersion(d core.Deployment) tea.Cmd {
	m.turn++
	m.opened, m.chosen, m.part, m.shown = d.AppID, d.AppID, partVersions, &d
	m.log = logView{}
	return m.watch("/deployments/" + url.PathEscape(d.ID) + "/stream")
}

// published tells how a version ended that the person was watching.
func (m *model) published(d core.Deployment) tea.Cmd {
	m.watch("")
	if m.log.lines == nil {
		m.log.note = m.t("The log of this version is not kept any more.", "Bu sürümün günlüğü artık saklanmıyor.")
	}
	return nil
}

type started struct {
	Deployment core.Deployment `json:"deployment"`
}

func (m *model) deploy(a app) tea.Cmd {
	m.ask(m.t("Publish the newest version?", "En yeni sürüm yayınlansın mı?"),
		m.tf("The newest code or image of %s is prepared and then takes over. The version that is online now keeps running until then.", "%s uygulamasının en yeni kodu ya da imajı hazırlanır, sonra yayına geçer. O ana kadar şu anki sürüm çalışmaya devam eder.", one(a.Name)),
		m.t("Publish", "Yayınla"), false, func() tea.Cmd {
			return fetch(m, false, http.MethodPost, "/apps/"+url.PathEscape(a.ID)+"/deploy", struct{}{}, func(s started) tea.Cmd { return m.openVersion(s.Deployment) })
		})
	return nil
}

func (m *model) rollback(a app, v version) tea.Cmd {
	if !v.CanRollback {
		return m.say("", m.t("You cannot go back to this version: it is online now, never worked or is not kept any more.", "Bu sürüme dönülemez: şu an yayında, hiç çalışmadı ya da artık saklanmıyor."))
	}
	m.ask(m.tf("Go back to version %d?", "%d numaralı sürüme dönülsün mü?", v.Number),
		m.tf("%s runs the way it did then. Your stored data is not changed.", "%s o zamanki haliyle çalışır. Saklanan verileriniz değişmez.", one(a.Name)),
		m.t("Go back", "Geri dön"), false, func() tea.Cmd {
			return fetch(m, false, http.MethodPost, "/apps/"+url.PathEscape(a.ID)+"/rollback", map[string]string{"deploymentId": v.ID}, func(s started) tea.Cmd { return m.openVersion(s.Deployment) })
		})
	return nil
}

func (m *model) stopVersion(d core.Deployment) tea.Cmd {
	m.ask(m.tf("Cancel version %d?", "%d numaralı sürüm iptal edilsin mi?", d.Number), "", m.t("Cancel the version", "Sürümü iptal et"), true, func() tea.Cmd {
		return fetch(m, false, http.MethodPost, "/deployments/"+url.PathEscape(d.ID)+"/cancel", struct{}{}, func(struct{}) tea.Cmd { return nil })
	})
	return nil
}

func (m *model) approve(d core.Deployment) tea.Cmd {
	m.ask(m.tf("Let version %d go live?", "%d numaralı sürüm yayına alınsın mı?", d.Number),
		m.t("It takes the place of the version that is online now. At a time when no version may go live, it waits until that is over.", "Şu an yayında olan sürümün yerine geçer. Şu anda hiçbir sürüm yayına girmiyorsa o sürenin bitmesini bekler."),
		m.t("Let it go live", "Yayına al"), false, func() tea.Cmd {
			return fetch(m, false, http.MethodPost, "/deployments/"+url.PathEscape(d.ID)+"/approve", map[string]bool{"now": false}, func(s started) tea.Cmd { return m.openVersion(s.Deployment) })
		})
	return nil
}

func (m *model) act(a app, action, done string) tea.Cmd {
	return fetch(m, false, http.MethodPost, "/apps/"+url.PathEscape(a.ID)+"/"+action, struct{}{}, func(struct{}) tea.Cmd {
		return tea.Batch(m.say("ok", fmt.Sprintf(done, one(a.Name))), m.loadApps())
	})
}

func (m *model) startOrStop(a app) tea.Cmd {
	if a.State == "stopped" {
		return m.act(a, "start", m.t("%s was started.", "%s başlatıldı."))
	}
	m.ask(m.tf("Stop %s?", "%s durdurulsun mu?", one(a.Name)), m.t("Nobody can reach it until you start it again. Its data is kept.", "Yeniden başlatana kadar kimse ulaşamaz. Verileri saklanır."), m.t("Stop", "Durdur"), true, func() tea.Cmd {
		return m.act(a, "stop", m.t("%s was stopped. Its data is kept.", "%s durduruldu. Verileri saklanıyor."))
	})
	return nil
}

// share opens a temporary address on the internet, or closes it.
func (m *model) share(a app) tea.Cmd {
	path := "/apps/" + url.PathEscape(a.ID) + "/share"
	if a.Share != nil && a.Share.Status != "failed" {
		m.ask(m.t("Close the temporary address?", "Geçici adres kapatılsın mı?"), m.t("It stops working at once, and the next one is different.", "Hemen çalışmaz olur, sonraki adres farklı olur."), m.t("Close", "Kapat"), true, func() tea.Cmd {
			return fetch(m, false, http.MethodDelete, path, nil, func(struct{}) tea.Cmd {
				return tea.Batch(m.say("ok", m.t("The temporary address is closed", "Geçici adres kapatıldı")), m.loadApps())
			})
		})
		return nil
	}
	m.ask(m.t("Get a temporary address?", "Geçici adres alınsın mı?"),
		m.tf("Cloudflare gives %s a random address. Everybody who knows it can open the app, until you close it or Gocker restarts. The first time Gocker may have to fetch the program cloudflared.", "Cloudflare, %s uygulamasına rastgele bir adres verir. Siz kapatana ya da Gocker yeniden başlayana kadar adresi bilen herkes uygulamayı açabilir. İlk seferde Gocker'ın cloudflared programını alması gerekebilir.", one(a.Name)),
		m.t("Get the address", "Adresi al"), false, func() tea.Cmd {
			return fetch(m, false, http.MethodPost, path, struct{}{}, func(struct{}) tea.Cmd { return m.loadApps() })
		})
	return nil
}

func (m *model) restart(a app) tea.Cmd {
	m.ask(m.tf("Restart %s?", "%s yeniden başlatılsın mı?", one(a.Name)), m.t("It is not reachable for a few seconds.", "Birkaç saniye ulaşılamaz."), m.t("Restart", "Yeniden başlat"), false, func() tea.Cmd {
		return m.act(a, "restart", m.t("%s was restarted.", "%s yeniden başlatıldı."))
	})
	return nil
}

func (m *model) ask(title, text, yes string, danger bool, do func() tea.Cmd) {
	m.dialog = &dialog{title: title, text: text, yes: yes, danger: danger, do: do}
}

func (m *model) browse(address string) tea.Cmd {
	if address == "" {
		return m.say("", m.t("This app has no web address.", "Bu uygulamanın bir web adresi yok."))
	}
	open := m.Open
	return func() tea.Msg {
		err := open(address)
		return answer(func() tea.Cmd {
			m.busy++ // answer takes one away
			if err != nil {
				return m.say("", m.t("Open this address yourself: ", "Bu adresi kendiniz açın: ")+address)
			}
			return m.say("ok", m.t("Opened in your browser: ", "Tarayıcınızda açıldı: ")+address)
		})
	}
}
