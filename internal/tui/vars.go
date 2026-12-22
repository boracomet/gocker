package tui

import (
	"fmt"
	"net/http"
	"slices"
	"strings"

	tea "charm.land/bubbletea/v2"

	"github.com/boracomet/gocker/internal/core"
)

// variables is the list of an app's settings as the panel sends it. It goes back unchanged, so it is not cleaned.
type variables struct {
	Items []core.EnvVar `json:"items"`
}

func (m *model) loadVars() tea.Cmd {
	return fetch(m, true, http.MethodGet, m.path("/env"), nil, func(v variables) tea.Cmd {
		m.vars = v.Items
		m.variable = max(0, min(m.variable, len(m.vars)-1))
		return nil
	})
}

func (m *model) drawVars(p *pane) {
	if len(m.vars) == 0 {
		p.text(m.th.faint, m.t("There are no variables. Passwords, keys and settings of the app go here. Press a to add one.", "Hiç değişken yok. Uygulamanın parolaları, anahtarları ve ayarları buraya yazılır. Eklemek için a tuşuna basın."))
		return
	}
	from := window(m.variable, len(m.vars), p.left())
	for i, v := range m.vars[from:min(len(m.vars), from+p.left())] {
		at := from + i
		value := cell{text: m.Clean(v.Value, false), c: m.th.soft}
		if v.Secret {
			value = cell{text: "•••••••• " + m.t("secret", "gizli"), c: m.th.faint}
		}
		p.row(at == m.variable, func() tea.Cmd {
			if m.variable == at {
				return m.editVar(v)
			}
			m.variable = at
			return nil
		}, cell{text: m.Clean(v.Key, false), bold: true}, value)
	}
}

func (m *model) editVar(old core.EnvVar) tea.Cmd {
	key := &input{label: m.t("Name", "Ad"), ghost: "DATABASE_URL"}
	value := &input{label: m.t("Value", "Değer")}
	secret := &input{label: m.t("Secret: nobody can read it again, not even you", "Gizli: siz dahil kimse yeniden okuyamaz"), flag: true, on: old.Key == "" || old.Secret}
	d := &dialog{title: m.t("New variable", "Yeni değişken"), yes: m.t("Save", "Kaydet"), fields: []*input{key, value, secret}}
	if old.Key != "" {
		d.title, d.fields, d.at = m.t("Change ", "Değiştir: ")+one(m.Clean(old.Key, false)), []*input{value, secret}, 0
		value.set(old.Value)
		if old.Secret {
			value.ghost = m.t(" leave empty to keep it", " aynı kalsın diyorsanız boş bırakın")
		}
	}
	d.do = func() tea.Cmd {
		name := old.Key
		if name == "" {
			name = strings.TrimSpace(string(key.text))
		}
		if name == "" {
			return m.say("bad", m.t("A variable needs a name.", "Değişkenin bir adı olmalı."))
		}
		if old.Secret && len(value.text) == 0 {
			if secret.on {
				return nil // nothing was changed
			}
			return m.say("bad", m.t("To make it readable, type the value again.", "Okunabilir yapmak için değeri yeniden yazın."))
		}
		text := string(value.text)
		return m.saveVar(name, &variableValue{Key: name, Value: &text, Secret: secret.on})
	}
	m.dialog = d
	return nil
}

// variableValue is what the panel takes. Without a value a secret keeps the one it has.
type variableValue struct {
	Key    string  `json:"key"`
	Value  *string `json:"value"`
	Secret bool    `json:"secret"`
}

// saveVar changes one variable, or deletes it. The list is read again first: somebody else may have changed another one.
func (m *model) saveVar(name string, to *variableValue) tea.Cmd {
	path := m.path("/env")
	return fetch(m, false, http.MethodGet, path, nil, func(v variables) tea.Cmd {
		items := []variableValue{}
		for _, e := range v.Items {
			item := variableValue{Key: e.Key, Secret: e.Secret}
			if !e.Secret {
				item.Value = &e.Value
			}
			items = append(items, item)
		}
		at := slices.IndexFunc(items, func(i variableValue) bool { return i.Key == name })
		switch {
		case to != nil && at >= 0:
			items[at] = *to
		case to != nil:
			items = append(items, *to)
		case at >= 0:
			items = slices.Delete(items, at, at+1)
		default:
			return m.loadVars()
		}
		return fetch(m, false, http.MethodPut, path, map[string]any{"items": items}, func(a struct {
			NeedsDeploy bool `json:"needsDeploy"`
		}) tea.Cmd {
			text := m.t("Saved.", "Kaydedildi.")
			if a.NeedsDeploy {
				text = m.t("Saved. The app uses it from the next version on. Press d to publish now.", "Kaydedildi. Uygulama bunu bir sonraki sürümde kullanır. Hemen yayınlamak için d tuşuna basın.")
			}
			cmds := []tea.Cmd{m.say("ok", text)}
			if m.part == partVars && m.opened != "" && m.path("/env") == path {
				cmds = append(cmds, m.loadVars())
			}
			return tea.Batch(cmds...)
		})
	})
}

func (m *model) dropVar(v core.EnvVar) tea.Cmd {
	m.ask(fmt.Sprintf(m.t("Delete %s?", "%s silinsin mi?"), one(m.Clean(v.Key, false))), m.t("Its value cannot be brought back.", "Değeri geri getirilemez."), m.t("Delete", "Sil"), true, func() tea.Cmd { return m.saveVar(v.Key, nil) })
	return nil
}
