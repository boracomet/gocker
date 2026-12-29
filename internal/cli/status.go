package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/boracomet/gocker/internal/core"
)

type systemView struct {
	Hostname      string `json:"hostname"`
	Platform      string `json:"platform"`
	Cores         int    `json:"cores"`
	MemoryTotal   uint64 `json:"memoryTotal"`
	DiskTotal     uint64 `json:"diskTotal"`
	UptimeSeconds uint64 `json:"uptimeSeconds"`
	Now           struct {
		At       int64   `json:"at"`
		CPU      float64 `json:"cpu"`
		MemUsed  uint64  `json:"memUsed"`
		DiskUsed uint64  `json:"diskUsed"`
	} `json:"now"`
}

type alertView struct {
	Rules []struct {
		Metric string   `json:"metric"`
		AppID  string   `json:"appId"`
		Firing bool     `json:"firing"`
		Value  *float64 `json:"value"`

		Servers []struct {
			Name   string   `json:"name"`
			Firing bool     `json:"firing"`
			Value  *float64 `json:"value"`
		} `json:"servers"`
	} `json:"rules"`
}

// serverView is another machine of the panel, as it was seen last.
type serverView struct {
	Name      string  `json:"name"`
	State     string  `json:"state"`
	CPU       float64 `json:"cpu"` // -1 = unknown
	MemTotal  uint64  `json:"memTotal"`
	MemUsed   uint64  `json:"memUsed"`
	MemKnown  bool    `json:"memKnown"`
	DiskTotal uint64  `json:"diskTotal"`
	DiskUsed  uint64  `json:"diskUsed"`
	Apps      int     `json:"apps"`
}

type serverList struct {
	Items []serverView `json:"items"`
}

// part is one answer of the overview. A part the role may not see stays out of it.
type part struct {
	raw json.RawMessage
	err error
}

func (p part) hidden() bool {
	var known *core.Error
	return errors.As(p.err, &known) && known.Code == core.ErrForbidden.Code
}

// unknown is what a panel answers that is older than the question.
func (p part) unknown() bool {
	var known *core.Error
	return errors.As(p.err, &known) && known.Status == http.StatusNotFound
}

func (s *session) status(ctx context.Context, in input) error {
	if err := s.signedIn(); err != nil {
		return err
	}
	var (
		wg       sync.WaitGroup
		system   systemView
		apps     appList
		alerts   alertView
		security securityView
		servers  serverList
		parts    [5]part
	)
	for i, ask := range []struct {
		path string
		out  any
	}{{"/apps", &apps}, {"/system", &system}, {"/alerts", &alerts}, {"/security", &security}, {"/servers", &servers}} {
		wg.Go(func() { parts[i].raw, parts[i].err = s.panel.get(ctx, ask.path, ask.out) })
	}
	wg.Wait()
	if err := parts[0].err; err != nil { // everybody may list apps, so this one speaks for the connection
		return err
	}
	if in.has("json") {
		return s.statusJSON(parts)
	}
	s.put(s.out, faint, s.panel.address)
	s.machineLines(system, parts[1])
	s.serverLines(servers.Items, parts[4])
	s.appLines(apps.Items)
	s.alertLines(alerts, apps.Items, parts[2])
	if !parts[3].hidden() {
		s.fact(s.text("Security", "Güvenlik"), s.securityFact(security, parts[3].err))
	}
	return nil
}

// statusJSON joins the panel's answers. What the role may not see is missing; what failed is an error.
func (s *session) statusJSON(parts [5]part) error {
	for i, p := range parts {
		if p.err != nil && !p.hidden() && (i != 4 || !p.unknown()) {
			return p.err
		}
	}
	raw, err := json.Marshal(struct {
		System   json.RawMessage `json:"system,omitempty"`
		Apps     json.RawMessage `json:"apps"`
		Alerts   json.RawMessage `json:"alerts,omitempty"`
		Security json.RawMessage `json:"security,omitempty"`
		Servers  json.RawMessage `json:"servers,omitempty"`
	}{parts[1].raw, parts[0].raw, parts[2].raw, parts[3].raw, parts[4].raw})
	if err != nil {
		return errNotGocker.With(err)
	}
	return s.writeJSON(raw)
}

// fact prints "Name  what we know"; the names line up.
func (s *session) fact(name, value string) {
	name += strings.Repeat(" ", max(0, 11-width(name)))
	s.write(s.out, s.out.paint(bold, name)+" "+clean(value, false))
}

func (s *session) detail(style, text string) {
	s.put(s.out, style, strings.Repeat(" ", 12)+text)
}

func (s *session) unread() string {
	return s.text("could not be read right now", "şu anda okunamadı")
}

func (s *session) machineLines(m systemView, p part) {
	name := s.text("Machine", "Makine")
	switch {
	case p.hidden():
		return
	case p.err != nil:
		s.fact(name, s.unread())
		return
	}
	facts := []string{word(m.Hostname)}
	if m.Platform != "" {
		facts = append(facts, word(m.Platform))
	}
	if m.Cores > 0 {
		facts = append(facts, s.textf("%d cores", "%d çekirdek", m.Cores))
	}
	if m.UptimeSeconds > 0 {
		facts = append(facts, s.uptime(time.Duration(m.UptimeSeconds)*time.Second))
	}
	s.fact(name, strings.Join(facts, " · "))
	if m.Now.At == 0 {
		s.detail(faint, s.text("Not measured yet.", "Henüz ölçülmedi."))
		return
	}
	s.detail("", strings.Join([]string{
		s.text("processor ", "işlemci ") + s.percent(m.Now.CPU),
		s.text("memory ", "bellek ") + s.share(m.Now.MemUsed, m.MemoryTotal),
		s.text("disk ", "disk ") + s.share(m.Now.DiskUsed, m.DiskTotal),
	}, " · "))
}

// serverLines shows the other machines; most people have none.
func (s *session) serverLines(list []serverView, p part) {
	name := s.text("Servers", "Sunucular")
	switch {
	case p.hidden() || p.unknown() || p.err == nil && len(list) == 0:
		return
	case p.err != nil:
		s.fact(name, s.unread())
		return
	}
	s.fact(name, fmt.Sprint(len(list)))
	for _, x := range list {
		facts, style := []string{s.textf("apps: %d", "uygulama: %d", x.Apps)}, ""
		switch {
		case x.State == "new":
			facts, style = append(facts, s.text("not looked at yet", "henüz bakılmadı")), faint
		case x.State == "away":
			facts, style = append(facts, s.text("does not answer", "yanıt vermiyor")), red
		default:
			if x.State != "ready" {
				facts, style = append(facts, s.text("not ready for apps", "uygulamalar için hazır değil")), yellow
			}
			if x.CPU >= 0 {
				facts = append(facts, s.text("processor ", "işlemci ")+s.percent(x.CPU))
			}
			if x.MemKnown {
				facts = append(facts, s.text("memory ", "bellek ")+s.share(x.MemUsed, x.MemTotal))
			}
			if x.DiskTotal > 0 {
				facts = append(facts, s.text("disk ", "disk ")+s.share(x.DiskUsed, x.DiskTotal))
			}
		}
		s.detail(style, word(x.Name)+": "+strings.Join(facts, " · "))
	}
}

func (s *session) appLines(apps []appView) {
	count := map[string]int{}
	for _, a := range apps {
		count[a.shown()]++
	}
	facts := []string{fmt.Sprint(len(apps))}
	for _, state := range []string{"running", "unchecked", "deploying", "sleeping", "stopped", "crashed", "failed", "new"} {
		if n := count[state]; n > 0 {
			name, _ := s.stateName(state)
			facts = append(facts, fmt.Sprintf("%s: %d", name, n))
		}
	}
	s.fact(s.text("Apps", "Uygulama"), strings.Join(facts, " · "))
	for _, a := range apps {
		switch a.shown() {
		case "crashed", "failed":
			s.detail(red, word(a.Name)+": "+word(a.Health.In(s.locale)))
		case "unchecked":
			s.detail(yellow, word(a.Name)+": "+word(a.Health.In(s.locale)))
		}
	}
}

func (s *session) alertLines(list alertView, apps []appView, p part) {
	name := s.text("Warnings", "Uyarılar")
	switch {
	case p.hidden():
		return
	case p.err != nil:
		s.fact(name, s.unread())
		return
	}
	names := map[string]string{}
	for _, a := range apps {
		names[a.ID] = word(a.Name)
	}
	var open []string
	warn := func(metric, of string, v *float64) {
		line := s.metricName(metric)
		if of != "" {
			line = of + ": " + line
		}
		switch {
		case v == nil:
		case metric == "load":
			line += " (" + s.decimal(*v) + ")"
		case metric == "slow":
			line += fmt.Sprintf(" (%.0f ms)", *v)
		default:
			line += " (" + s.percent(*v) + ")"
		}
		open = append(open, line)
	}
	for _, r := range list.Rules {
		if r.Firing {
			warn(r.Metric, names[r.AppID], r.Value)
		}
		for _, m := range r.Servers {
			if m.Firing {
				warn(r.Metric, word(m.Name), m.Value)
			}
		}
	}
	if len(open) == 0 {
		s.fact(name, s.text("none", "yok"))
		return
	}
	s.fact(name, s.textf("%d open", "%d açık", len(open)))
	for _, line := range open {
		s.detail(yellow, line)
	}
}

func (s *session) metricName(metric string) string {
	switch metric {
	case "cpu":
		return s.text("processor use is high", "işlemci kullanımı yüksek")
	case "memory":
		return s.text("memory use is high", "bellek kullanımı yüksek")
	case "disk":
		return s.text("disk use is high", "disk kullanımı yüksek")
	case "load":
		return s.text("more work than the machine can handle", "makinenin yetişebileceğinden fazla iş var")
	case "errors":
		return s.text("many visitors get an error", "çok sayıda ziyaretçi hata alıyor")
	case "slow":
		return s.text("answers are slow", "yanıtlar yavaş")
	}
	return word(metric)
}

func (s *session) securityFact(v securityView, err error) string {
	if err != nil {
		return s.unread()
	}
	bad, warn := v.count("bad"), v.count("warn")
	fact := s.textf("%d of 100", "100 üzerinden %d", v.Score)
	if bad > 0 {
		fact += s.textf(" · %d to fix", " · düzeltilmesi gereken: %d", bad)
	}
	if warn > 0 {
		fact += s.textf(" · %d better to fix", " · düzeltilmesi iyi olur: %d", warn)
	}
	if bad+warn > 0 {
		fact += " · gocker security"
	}
	return fact
}

func (s *session) decimal(v float64) string {
	n := fmt.Sprintf("%.1f", v)
	switch s.locale {
	case "tr", "de", "es", "fr", "pt":
		n = strings.Replace(n, ".", ",", 1)
	}
	return n
}

func (s *session) percent(v float64) string {
	return s.textf("%.0f%%", "%%%.0f", v)
}

func (s *session) share(used, total uint64) string {
	if total == 0 {
		return s.text("not measured", "ölçülmedi")
	}
	return fmt.Sprintf("%s / %s (%s)", s.bytes(used), s.bytes(total), s.percent(100*float64(used)/float64(total)))
}

func (s *session) bytes(n uint64) string {
	v, unit := float64(n), 0
	units := []string{"B", "KB", "MB", "GB", "TB"}
	for v >= 1024 && unit < len(units)-1 {
		v, unit = v/1024, unit+1
	}
	if v >= 100 || unit == 0 {
		return fmt.Sprintf("%.0f %s", v, units[unit])
	}
	return s.decimal(v) + " " + units[unit]
}

func (s *session) uptime(d time.Duration) string {
	switch hours, minutes := int(d.Hours()), int(d.Minutes()); {
	case hours >= 48:
		return s.textf("up for %d days", "%d gündür açık", hours/24)
	case hours >= 24:
		return s.text("up for 1 day", "1 gündür açık")
	case hours >= 2:
		return s.textf("up for %d hours", "%d saattir açık", hours)
	case hours == 1:
		return s.text("up for 1 hour", "1 saattir açık")
	case minutes == 1:
		return s.text("up for 1 minute", "1 dakikadır açık")
	default:
		return s.textf("up for %d minutes", "%d dakikadır açık", minutes)
	}
}
