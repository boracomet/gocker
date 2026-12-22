package cli

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/boracomet/gocker/internal/core"
)

type securityView struct {
	Score     int   `json:"score"`
	CheckedAt int64 `json:"checkedAt"`
	Items     []struct {
		Status   string    `json:"status"`
		Title    core.Text `json:"title"`
		Why      core.Text `json:"why"`
		Fix      core.Text `json:"fix"`
		Commands []struct {
			Label   core.Text `json:"label"`
			Command string    `json:"command"`
		} `json:"commands"`
	} `json:"items"`
}

func (v securityView) count(status string) int {
	n := 0
	for _, c := range v.Items {
		if c.Status == status {
			n++
		}
	}
	return n
}

func (s *session) security(ctx context.Context, in input) error {
	if err := s.signedIn(); err != nil {
		return err
	}
	var v securityView
	raw, err := s.panel.call(ctx, http.MethodPost, "/security/run", nil, &v)
	var known *core.Error
	if errors.As(err, &known) && known.Status == http.StatusForbidden { // a key that may only look
		if raw, err = s.panel.get(ctx, "/security", &v); err == nil {
			s.note(core.T("Your key may only look, so this result can be up to 10 minutes old. “Check again” in the panel gets a new one.", "Anahtarınız yalnızca bakabildiği için bu sonuç 10 dakika öncesine ait olabilir. Paneldeki “Yeniden kontrol et” düğmesi yenisini getirir."))
		}
	}
	if err != nil {
		return err
	}
	if in.has("json") {
		return s.writeJSON(raw)
	}
	s.put(s.out, bold, fmt.Sprintf(s.text("Security: %d of 100 (checked %s)", "Güvenlik: 100 üzerinden %d (kontrol: %s)"), v.Score, when(v.CheckedAt)))
	commands := false
	for _, group := range []struct{ status, name, style string }{
		{"bad", s.text("Fix this", "Düzeltin"), red},
		{"warn", s.text("Better to fix", "Düzeltmek iyi olur"), yellow},
		{"unknown", s.text("Could not check", "Kontrol edilemedi"), faint},
	} {
		for _, c := range v.Items {
			if c.Status != group.status {
				continue
			}
			s.write(s.out, "\n"+s.out.paint(group.style, group.name+":")+" "+s.out.paint(bold, word(c.Title.In(s.locale))))
			s.indented(c.Why.In(s.locale))
			s.indented(c.Fix.In(s.locale))
			for _, cmd := range c.Commands {
				commands = true
				s.indented(cmd.Label.In(s.locale))
				for line := range strings.Lines(strings.TrimSpace(cmd.Command)) {
					s.put(s.out, green, "      "+strings.TrimRight(line, "\r\n"))
				}
			}
		}
	}
	s.write(s.out, "")
	rest := fmt.Sprintf(s.text("Good: %d", "İyi: %d"), v.count("ok"))
	if n := v.count("ignored"); n > 0 {
		rest += fmt.Sprintf(s.text(" · Ignored: %d", " · Yok sayılan: %d"), n)
	}
	s.put(s.out, faint, rest)
	if commands {
		s.note(core.T("Gocker changes nothing by itself. Run the commands on the server.", "Gocker kendi başına bir şey değiştirmez. Komutları sunucuda siz çalıştırın."))
	}
	return nil
}

// indented prints a sentence below a heading and nothing for an empty one.
func (s *session) indented(text string) {
	if text = strings.TrimSpace(text); text != "" {
		s.put(s.out, "", "  "+strings.ReplaceAll(text, "\n", "\n  "))
	}
}
