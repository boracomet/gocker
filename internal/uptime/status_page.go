package uptime

import (
	"bytes"
	"fmt"
	"html/template"
	"log/slog"
	"math"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/lang"
)

// ServeStatus answers everybody who opens the name of the status page.
func (s *Service) ServeStatus(w http.ResponseWriter, r *http.Request) {
	h, locale := w.Header(), lang.Accept(r.Header.Values("Accept-Language"))
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Vary", "Accept-Language")
	say := func(status int, t core.Text) {
		h.Set("Cache-Control", "no-store")
		h.Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(t.In(locale) + "\n"))
	}
	switch {
	case r.Method != http.MethodGet && r.Method != http.MethodHead:
		h.Set("Allow", "GET, HEAD")
		say(http.StatusMethodNotAllowed, core.T("This page can only be read.", "Bu sayfa yalnızca okunabilir."))
		return
	case r.URL.Path != "/" || s.StatusHost() == "":
		say(http.StatusNotFound, core.T("There is nothing at this address.", "Bu adreste bir şey yok."))
		return
	}
	f, err := s.current(r.Context())
	var page []byte
	if err == nil {
		page, err = f.in(locale)
	}
	if err != nil {
		h.Set("Retry-After", "30")
		say(http.StatusServiceUnavailable, core.T("The status page cannot be shown right now. Please try again in a minute.", "Durum sayfası şu anda gösterilemiyor. Lütfen bir dakika sonra tekrar deneyin."))
		return
	}
	h.Set("Cache-Control", "public, max-age="+strconv.Itoa(int(fresh.Seconds())))
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Content-Length", strconv.Itoa(len(page)))
	h.Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; base-uri 'none'; frame-ancestors 'none'; form-action 'none'")
	h.Set("Referrer-Policy", "no-referrer")
	_, _ = w.Write(page)
}

func (f *facts) in(locale string) ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if p := f.pages[locale]; p != nil {
		return p, nil
	}
	var out bytes.Buffer
	if err := statusHTML().Execute(&out, f.words(locale)); err != nil {
		slog.Error("the status page cannot be written", "err", err)
		return nil, err
	}
	f.pages[locale] = out.Bytes()
	return out.Bytes(), nil
}

// line is one check on the page, trouble one outage.
type line struct {
	Name, Mood, State, Share string
	Good, Some, Bad, None    string // the days as shapes of an SVG
}

type trouble struct{ Name, When, Lasted string }

func (f *facts) words(locale string) map[string]any {
	say := func(t core.Text) string { return t.In(locale) }
	mood, sum := f.summary()
	lines := make([]line, 0, len(f.checks))
	for _, c := range f.checks {
		l := line{Name: c.name, Mood: c.state, State: say(stateWords(c.state)), Share: say(c.share())}
		for i, d := range c.days {
			bar := fmt.Sprintf("M%d 0h3v24h-3z", 4*i)
			switch {
			case d.total == 0:
				l.None += fmt.Sprintf("M%d 18h3v6h-3z", 4*i)
			case d.bad == 0:
				l.Good += fmt.Sprintf("M%d 6h3v18h-3z", 4*i)
			case 2*d.bad < d.total:
				l.Some += bar
			default:
				l.Bad += bar
			}
		}
		lines = append(lines, l)
	}
	troubles := make([]trouble, 0, len(f.outages))
	for _, o := range f.outages {
		t := trouble{Name: o.name, When: moment(o.began)}
		if o.end.IsZero() {
			t.Lasted = say(core.Tf("for %s, not over yet", "%s, hâlâ sürüyor", lasted(f.at.Sub(o.began))))
		} else {
			t.Lasted = say(lasted(o.end.Sub(o.began)))
		}
		troubles = append(troubles, t)
	}
	title := f.title
	if title == "" {
		title = say(core.T("Status", "Durum"))
	}
	typed := ""
	if f.message != "" {
		typed = say(core.Tf("Written on %s", "Yazıldığı zaman: %s", moment(f.typed)))
	}
	quiet := core.T("No outage was noticed today.", "Bugün fark edilen bir kesinti yok.")
	if n := f.oldest(); n > 1 {
		quiet = core.Tf("No outage was noticed in the last %d days.", "Son %d günde fark edilen bir kesinti yok.", n)
	}
	rest := ""
	if f.more {
		rest = say(core.Tf("Only the %d newest outages are shown.", "Yalnızca en yeni %d kesinti gösteriliyor.", maxShown))
	}
	return map[string]any{
		"Lang": lang.Tag(locale), "Title": title, "Mood": mood, "Sum": say(sum), "Message": f.message, "Typed": typed,
		"Checks": lines, "Width": 4*shownDays - 1, "Troubles": troubles, "Outages": say(core.T("Outages", "Kesintiler")),
		"Quiet": say(quiet), "Rest": rest,
		"Legend": say(core.Tf("One bar is one day, today on the right. Short green: every look worked. Tall yellow or red: some or most looks failed. Low grey: nobody looked.", "Her çubuk bir gündür, bugün en sağdadır. Kısa yeşil: her kontrol başarılı. Uzun sarı ya da kırmızı: kontrollerin bir kısmı ya da çoğu başarısız. Alçak gri: kontrol yapılmadı.")),
		"Asof":   say(core.Tf("As of %s. All times are in UTC.", "%s itibarıyla. Bütün saatler UTC'dir.", moment(f.at))),
	}
}

func (f *facts) summary() (mood string, sum core.Text) {
	n := map[string]int{}
	for _, c := range f.checks {
		n[c.state]++
	}
	switch {
	case n[statusDown] > 0:
		return statusDown, core.T("Something does not work right now.", "Şu anda çalışmayan bir şey var.")
	case len(f.checks) == 0:
		return statusNew, core.T("Nothing is shown here yet.", "Burada henüz bir şey gösterilmiyor.")
	case n[statusNew] > 0:
		return statusNew, core.T("Not everything could be checked just now.", "Şu anda her şey kontrol edilemedi.")
	}
	return statusUp, core.T("Everything works.", "Her şey çalışıyor.")
}

// oldest is how many days the page knows something about.
func (f *facts) oldest() int {
	n := 1
	for _, c := range f.checks {
		n = max(n, c.span())
	}
	return n
}

func (c *fact) span() int {
	for i, d := range c.days {
		if d.total > 0 {
			return shownDays - i
		}
	}
	return 0
}

func (c *fact) share() core.Text {
	var total, bad int64
	for _, d := range c.days {
		total, bad = total+d.total, bad+d.bad
	}
	if total == 0 {
		return core.T("Not checked yet", "Henüz kontrol edilmedi")
	}
	part, digits := math.Floor(1e4*float64(total-bad)/float64(total))/100, 2 // 99.996 is not 100
	if part == math.Trunc(part) {
		digits = 0
	}
	if n := c.span(); n > 1 {
		return core.Tf("%s %% reachable in the last %d days", "Son %[2]d günde erişilebilirlik: %%%[1]s", core.Number(part, digits), n)
	}
	return core.Tf("%s %% reachable today", "Bugün erişilebilirlik: %%%s", core.Number(part, digits))
}

func stateWords(state string) core.Text {
	switch state {
	case statusUp:
		return core.T("Works", "Çalışıyor")
	case statusDown:
		return core.T("Not reachable", "Açılmıyor")
	}
	return core.T("Not checked right now", "Şu anda kontrol edilmiyor")
}

func moment(t time.Time) string { return t.UTC().Format("2006-01-02 15:04") }

func lasted(d time.Duration) core.Text {
	m := max(1, int(d.Minutes()))
	switch {
	case m < 60:
		return core.Tf("%d min", "%d dk", m)
	case m < 24*60:
		return core.Tf("%d h %d min", "%d sa %d dk", m/60, m%60)
	}
	return core.Tf("%d d %d h", "%d gün %d sa", m/(24*60), m/60%24)
}

// Read when somebody opens the page for the first time.
var statusHTML = sync.OnceValue(func() *template.Template {
	return template.Must(template.New("status").Parse(strings.TrimSpace(`
<!doctype html>
<html lang="{{.Lang}}">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<meta name="color-scheme" content="light dark">
<title>{{.Title}}</title>
<style>
:root{--bg:#f6f8fa;--card:#fff;--line:#e2e8ee;--text:#17212b;--soft:#566573;--ok:#1a7f4b;--some:#b7791f;--bad:#b3261e;--none:#c3ccd4}
@media (prefers-color-scheme:dark){:root{--bg:#10161c;--card:#18212a;--line:#28343f;--text:#e8eef3;--soft:#a3b1bd;--ok:#5fd39a;--some:#f0c05a;--bad:#ff9d94;--none:#46535f}}
*{box-sizing:border-box}
body{margin:0;padding:32px 20px;background:var(--bg);color:var(--text);font:16px/1.55 system-ui,-apple-system,"Segoe UI",Roboto,sans-serif}
main{max-width:46rem;margin:0 auto;overflow-wrap:anywhere}
h1{margin:0 0 20px;font-size:1.5rem;line-height:1.25}
h2{margin:32px 0 12px;font-size:1.1rem}
p{margin:0}
ul{list-style:none;margin:0;padding:0}
.card{background:var(--card);border:1px solid var(--line);border-radius:14px}
.sum{padding:18px 20px;font-size:1.15rem;font-weight:600;border-left:6px solid var(--none)}
.sum.up{border-left-color:var(--ok)}
.sum.down{border-left-color:var(--bad)}
.say{margin-top:16px;padding:18px 20px}
.say p:first-child{white-space:pre-line}
.list{margin-top:16px}
li{padding:16px 20px;border-top:1px solid var(--line)}
li:first-child{border-top:0}
.row{display:flex;flex-wrap:wrap;justify-content:space-between;gap:4px 16px}
.up b{color:var(--ok)}
.down b{color:var(--bad)}
.new b{color:var(--soft)}
svg{display:block;width:100%;height:28px;margin:10px 0 6px}
.g{fill:var(--ok)}
.s{fill:var(--some)}
.b{fill:var(--bad)}
.n{fill:var(--none)}
.soft{color:var(--soft);font-size:.9rem}
footer{margin-top:24px}
</style>
</head>
<body><main>
<h1>{{.Title}}</h1>
<p class="card sum {{.Mood}}">{{.Sum}}</p>
{{with .Message}}<div class="card say"><p>{{.}}</p><p class="soft">{{$.Typed}}</p></div>
{{end}}{{if .Checks}}<ul class="card list">
{{range .Checks}}<li class="{{.Mood}}"><div class="row"><strong>{{.Name}}</strong><b>{{.State}}</b></div>
<svg viewBox="0 0 {{$.Width}} 24" preserveAspectRatio="none" aria-hidden="true"><path class="n" d="{{.None}}"/><path class="g" d="{{.Good}}"/><path class="s" d="{{.Some}}"/><path class="b" d="{{.Bad}}"/></svg>
<p class="soft">{{.Share}}</p></li>
{{end}}</ul>
<h2>{{.Outages}}</h2>
{{if .Troubles}}<ul class="card">
{{range .Troubles}}<li><div class="row"><strong>{{.Name}}</strong><span>{{.Lasted}}</span></div><p class="soft">{{.When}}</p></li>
{{end}}</ul>{{with .Rest}}<p class="soft">{{.}}</p>{{end}}{{else}}<p class="soft">{{.Quiet}}</p>{{end}}
<footer class="soft"><p>{{.Legend}}</p><p>{{.Asof}}</p></footer>{{else}}<footer class="soft"><p>{{.Asof}}</p></footer>{{end}}
</main></body>
</html>
`)))
})
