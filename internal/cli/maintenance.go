package cli

import (
	"context"
	"net/http"
	"strings"

	"github.com/boracomet/gocker/internal/core"
)

// noticeState is the maintenance page of an app.
type noticeState struct {
	On    bool     `json:"on"`
	Title string   `json:"title"`
	Text  string   `json:"text"`
	From  []string `json:"from"`
}

// maintenance shows the maintenance page of an app, or changes what was written as options and leaves the rest.
func (s *session) maintenance(ctx context.Context, in input) error {
	change := map[string]any{}
	switch {
	case in.has("on") && in.has("off"):
		return misused("Write either --on or --off.", "--on ya da --off yazın, ikisini birden değil.")
	case in.has("on"):
		change["on"] = true
	case in.has("off"):
		change["on"] = false
	}
	for _, name := range []string{"title", "text"} {
		if text, ok := in.options[name]; ok {
			change[name] = text
		}
	}
	if text, ok := in.options["from"]; ok {
		change["from"] = addressList(text)
	}
	if in.has("json") && len(change) > 0 {
		return misused("--json only works when nothing is changed.", "--json yalnızca bir şey değiştirmeden bakarken kullanılır.")
	}
	app, err := s.findApp(ctx, in.words[0])
	if err != nil {
		return err
	}
	var now struct {
		Item noticeState `json:"item"`
	}
	path := appPath(app) + "/notice"
	if len(change) == 0 {
		raw, err := s.panel.get(ctx, path, &now)
		if err != nil {
			return err
		}
		if in.has("json") {
			return s.writeJSON(raw)
		}
	} else {
		if _, err := s.panel.call(ctx, http.MethodPatch, path, change, &now); err != nil {
			return err
		}
		s.good(core.T("Saved.", "Kaydedildi."))
	}
	n := now.Item
	state := s.text("the app", "uygulama")
	if n.On {
		state = s.text("the maintenance page", "bakım sayfası")
	}
	rows := [][]cell{{{s.text("Visitors see", "Ziyaretçilerin gördüğü"), bold}, {state, ""}}}
	add := func(name, value, without string) {
		if value == "" {
			value = without
		}
		rows = append(rows, []cell{{name, bold}, {value, ""}})
	}
	add(s.text("Heading", "Başlık"), n.Title, s.text("We will be right back", "Birazdan döneriz"))
	add(s.text("Text", "Yazı"), n.Text, s.text("(ready-made)", "(hazır metin)"))
	if len(n.From) > 0 {
		add(s.text("Still reach the app", "Uygulamayı açanlar"), strings.Join(n.From, ", "), "")
	}
	s.table([]string{"", ""}, rows)
	return nil
}
