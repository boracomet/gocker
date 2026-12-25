package cli

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"

	"github.com/boracomet/gocker/internal/core"
)

type domainView struct {
	ID        string `json:"id"`
	Host      string `json:"host"`
	Path      string `json:"path"` // when only this part of the name leads to the app
	Status    string `json:"status"`
	LastError string `json:"lastError"` // a core.Text as JSON
}

// domain lists the names of an app, and adds or removes one.
func (s *session) domain(ctx context.Context, in input) error {
	if in.has("remove") && len(in.words) == 2 {
		return misused("Write the name either after the app or after --remove.", "Adı ya uygulamadan sonra ya da --remove seçeneğinden sonra yazın.")
	}
	app, err := s.findApp(ctx, in.words[0])
	if err != nil {
		return err
	}
	path := appPath(app) + "/domains"
	if len(in.words) == 2 {
		var made struct {
			Item domainView `json:"item"`
		}
		if _, err := s.panel.call(ctx, http.MethodPost, path, map[string]any{"host": in.words[1], "https": true}, &made); err != nil {
			return err
		}
		if made.Item.ID == "" {
			return errNotGocker
		}
		s.good(core.Tf("%s belongs to %s now.", "%s artık %s uygulamasının.", word(made.Item.Host+made.Item.Path), word(app.Name)))
		var look struct {
			OK      bool      `json:"ok"`
			Message core.Text `json:"message"`
		}
		if _, err := s.panel.call(ctx, http.MethodPost, path+"/"+url.PathEscape(made.Item.ID)+"/check", nil, &look); err != nil {
			return nil // it was added, and the panel goes on looking by itself
		}
		s.say(look.Message)
		return nil
	}
	var list struct {
		Items []domainView `json:"items"`
	}
	raw, err := s.panel.get(ctx, path, &list)
	switch {
	case err != nil:
		return err
	case in.has("json"):
		return s.writeJSON(raw)
	case in.has("remove"):
		for _, d := range list.Items {
			if fold(d.Host+d.Path) == fold(in.options["remove"]) {
				if _, err := s.panel.call(ctx, http.MethodDelete, path+"/"+url.PathEscape(d.ID), nil, nil); err != nil {
					return err
				}
				s.good(core.Tf("%s does not lead to %s any more.", "%s artık %s uygulamasına götürmüyor.", word(d.Host+d.Path), word(app.Name)))
				return nil
			}
		}
		return problem("no_domain", "%s has no domain %s. See all of them: gocker domain %s", "%s uygulamasının %s adında bir alan adı yok. Hepsini görmek için: gocker domain %s", word(app.Name), word(in.options["remove"]), word(app.Slug))
	case len(list.Items) == 0:
		s.say(core.Tf("%s has no domain. To add one: gocker domain %s www.example.com", "%s uygulamasının alan adı yok. Eklemek için: gocker domain %s www.example.com", word(app.Name), word(app.Slug)))
		return nil
	}
	rows := make([][]cell, 0, len(list.Items))
	for _, d := range list.Items {
		state, style := s.text("Waits for the DNS record", "DNS kaydını bekliyor"), yellow
		switch d.Status {
		case "active":
			state, style = s.text("Works", "Çalışıyor"), green
		case "error":
			state, style = s.text("Does not work", "Çalışmıyor"), red
			var why core.Text
			if json.Unmarshal([]byte(d.LastError), &why) == nil && !why.IsZero() {
				state = why.In(s.locale)
			}
		}
		rows = append(rows, []cell{{d.Host + d.Path, bold}, {state, style}})
	}
	s.table([]string{s.text("NAME", "AD"), s.text("STATE", "DURUM")}, rows)
	return nil
}
