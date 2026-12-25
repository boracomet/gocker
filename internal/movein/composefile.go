package movein

import (
	"slices"
	"strings"

	"github.com/goccy/go-yaml"

	"github.com/boracomet/gocker/internal/compose"
	"github.com/boracomet/gocker/internal/core"
)

// The networks of the panels themselves, which no other machine has.
var theirNetworks = []string{"dokploy-network", "coolify"}

// setCompose takes over a compose file. What only the old panel understands is taken out of it.
func (i *Item) setCompose(text string) {
	i.Kind, i.Source, i.App.Driver, i.Compose.Text = KindCompose, core.SourceCompose, core.DriverCompose, text
	var doc yaml.MapSlice
	if compose.Grows([]byte(text)) || yaml.UnmarshalWithOptions([]byte(text), &doc, yaml.UseOrderedMap()) != nil {
		return // the reader of compose files says what is wrong with it
	}
	files := false
	twice := once(doc)
	if !tidy(&doc, &files) && !twice {
		return
	}
	if files {
		i.note(noteMade)
	}
	if out, err := yaml.Marshal(doc); err == nil {
		i.Compose.Text = string(out)
	}
}

// once leaves one entry of each name. A part that takes over another one with "<<" has the names of both.
func once(v any) (changed bool) {
	switch v := v.(type) {
	case yaml.MapSlice:
		for n := range v {
			if m, ok := v[n].Value.(yaml.MapSlice); ok {
				last := map[any]any{}
				for _, x := range m {
					last[x.Key] = x.Value
				}
				kept := m[:0:0]
				for _, x := range m {
					if value, ok := last[x.Key]; ok {
						kept = append(kept, yaml.MapItem{Key: x.Key, Value: value})
						delete(last, x.Key)
					}
				}
				changed = changed || len(kept) != len(m)
				v[n].Value = kept
			}
			changed = once(v[n].Value) || changed
		}
	case []any:
		for n := range v {
			changed = once(v[n]) || changed
		}
	}
	return changed
}

// tidy reports whether it changed anything.
func tidy(doc *yaml.MapSlice, files *bool) (changed bool) {
	gone := map[string]bool{}
	drop := func(m *yaml.MapSlice, out func(yaml.MapItem) bool) {
		before := len(*m)
		*m = slices.DeleteFunc(*m, out)
		changed = changed || len(*m) != before
	}
	section := func(m yaml.MapSlice, key string, f func(any) any) {
		for n := range m {
			if m[n].Key == key {
				m[n].Value = f(m[n].Value)
			}
		}
	}
	section(*doc, "networks", func(v any) any {
		m, ok := v.(yaml.MapSlice)
		if !ok {
			return v
		}
		drop(&m, func(n yaml.MapItem) bool {
			name, _ := n.Key.(string)
			o, _ := n.Value.(yaml.MapSlice)
			real, external := name, false
			for _, x := range o {
				switch x.Key {
				case "name":
					real, _ = x.Value.(string)
				case "external":
					external = x.Value == true || x.Value == "true"
				}
			}
			gone[name] = external && slices.Contains(theirNetworks, real)
			return gone[name]
		})
		return m
	})
	section(*doc, "services", func(v any) any {
		all, ok := v.(yaml.MapSlice)
		if !ok {
			return v
		}
		for n := range all {
			s, ok := all[n].Value.(yaml.MapSlice)
			if !ok {
				continue
			}
			drop(&s, func(x yaml.MapItem) bool { return x.Key == "exclude_from_hc" })
			section(s, "networks", func(v any) any {
				switch v := v.(type) {
				case []any:
					before := len(v)
					v = slices.DeleteFunc(v, func(x any) bool { name, _ := x.(string); return gone[name] })
					changed = changed || len(v) != before
					return v
				case yaml.MapSlice:
					drop(&v, func(x yaml.MapItem) bool { name, _ := x.Key.(string); return gone[name] })
					return v
				}
				return v
			})
			section(s, "volumes", func(v any) any {
				list, _ := v.([]any)
				for at := range list {
					if m, ok := list[at].(yaml.MapSlice); ok {
						drop(&m, func(x yaml.MapItem) bool {
							if x.Key == "content" {
								*files = true
							}
							return x.Key == "content" || x.Key == "is_directory" || x.Key == "isDirectory"
						})
						list[at] = m
					} else if short, _ := list[at].(string); strings.HasPrefix(short, "../files/") {
						*files, changed = true, true
					}
				}
				return v
			})
			drop(&s, func(x yaml.MapItem) bool { return x.Key == "networks" && none(x.Value) })
			all[n].Value = s
		}
		return all
	})
	drop(doc, func(x yaml.MapItem) bool { return x.Key == "networks" && none(x.Value) })
	return changed
}

func none(v any) bool {
	switch v := v.(type) {
	case []any:
		return len(v) == 0
	case yaml.MapSlice:
		return len(v) == 0
	}
	return false
}

// hasTheirs tells whether a compose file in a repository asks for a network of the old panel. We cannot change that one.
func hasTheirs(text string) bool {
	return slices.ContainsFunc(theirNetworks, func(n string) bool {
		return strings.Contains(text, n+":") || strings.Contains(text, "- "+n+"\n")
	})
}

var noteTheirNetwork = core.T(
	"The compose file in its repository asks for a network of the old panel, which does not exist here. Take it out of the file before you publish it.",
	"Deposundaki compose dosyası eski panelin bir ağını istiyor; o ağ burada yok. Yayınlamadan önce dosyadan çıkarın.")
