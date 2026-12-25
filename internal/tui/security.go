package tui

import (
	"cmp"
	"fmt"
	"image/color"
	"slices"
	"strings"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/boracomet/gocker/internal/core"
)

var urgency = map[string]int{"bad": 0, "warn": 1, "unknown": 2, "ok": 3, "ignored": 4}

func (m *model) openSecurity(method, path string) tea.Cmd {
	m.watch("")
	return fetch(m, true, method, path, nil, func(r report) tea.Cmd {
		for _, s := range r.Servers { // or people would run a command on the wrong machine
			for i, c := range r.Items {
				if c.Group == s.ID {
					r.Items[i].Title = core.Join(": ", core.Text{EN: s.Name, TR: s.Name}, c.Title)
				}
			}
		}
		slices.SortStableFunc(r.Items, func(a, b check) int { return cmp.Compare(urgency[a.Status], urgency[b.Status]) })
		m.report, m.copied = &r, 0
		m.check = max(0, min(m.check, len(r.Items)-1))
		return nil
	})
}

func (m *model) mark(status string) (sign, name string, c color.Color) {
	switch status {
	case "bad":
		return "✗", m.t("Fix this", "Düzeltin"), m.th.bad
	case "warn":
		return "!", m.t("Better to fix", "Düzeltmek iyi olur"), m.th.warn
	case "ok":
		return "✓", m.t("Good", "İyi"), m.th.good
	case "ignored":
		return "–", m.t("Ignored", "Yok sayıldı"), m.th.faint
	}
	return "?", m.t("Could not check", "Kontrol edilemedi"), m.th.faint
}

func (m *model) drawSecurity(p *pane) {
	r := m.report
	if r == nil {
		p.add(paint(m.th.faint, m.t("Looking at your machine…", "Makinenize bakılıyor…")))
		return
	}
	c, count := m.th.good, map[string]int{}
	for _, i := range r.Items {
		count[i.Status]++
	}
	switch {
	case r.Score < 50:
		c = m.th.bad
	case r.Score < 80:
		c = m.th.warn
	}
	p.add(strong(c, fmt.Sprintf("%d / 100", r.Score)) + "   " + paint(m.th.soft, m.tf("%d to fix, %d better to fix, %d good", "%d düzeltilmeli, %d düzeltilse iyi olur, %d iyi", count["bad"], count["warn"], count["ok"])) + paint(m.th.faint, "   "+m.ago(r.CheckedAt)))
	var away []string
	for _, s := range r.Servers {
		if s.CheckedAt == 0 {
			away = append(away, s.Name)
		}
	}
	if len(away) > 0 {
		p.text(m.th.soft, m.tf("Not checked: %s", "Kontrol edilmedi: %s", strings.Join(away, ", ")))
	}
	p.add("")
	if len(r.Items) == 0 {
		return
	}
	list, detail, join := p.split(0.45)
	from := window(m.check, len(r.Items), list.left())
	for i, item := range r.Items[from:min(len(r.Items), from+list.left())] {
		at := from + i
		sign, _, c := m.mark(item.Status)
		list.row(at == m.check, func() tea.Cmd { m.check, m.copied = at, 0; return nil }, cell{text: sign, c: c, bold: true, w: 1}, cell{text: item.Title.In(m.Locale)})
	}
	item := r.Items[m.check]
	_, name, c := m.mark(item.Status)
	detail.text(m.th.ink, item.Title.In(m.Locale))
	detail.add(strong(c, name))
	detail.add("")
	detail.text(m.th.soft, item.Why.In(m.Locale))
	if item.Status != "ok" {
		if fix := item.Fix.In(m.Locale); fix != "" {
			detail.add("")
			detail.text(m.th.ink, fix)
		}
		for i, k := range item.Commands {
			detail.add("")
			if label := k.Label.In(m.Locale); label != "" {
				detail.text(m.th.faint, label)
			}
			for _, l := range strings.Split(ansi.Hardwrap("$ "+one(k.Command), max(1, detail.w), true), "\n") {
				detail.add(strong(m.th.apricot, l), func() tea.Cmd { m.copied = i; return m.copy() })
			}
		}
	}
	join()
}

// copy puts the next command of the check into the clipboard.
func (m *model) copy() tea.Cmd {
	if m.report == nil || len(m.report.Items) == 0 {
		return nil
	}
	item := m.report.Items[m.check]
	if len(item.Commands) == 0 || item.Status == "ok" {
		return m.say("", m.t("There is no command to copy here.", "Burada kopyalanacak bir komut yok."))
	}
	k := item.Commands[m.copied%len(item.Commands)].Command
	m.copied++
	return tea.Batch(tea.SetClipboard(k), m.say("ok", m.t("Copied, if your terminal allows it: ", "Terminaliniz izin veriyorsa kopyalandı: ")+one(k)))
}
