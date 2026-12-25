package appfile

import (
	"reflect"
	"testing"
)

// Whatever people wrote somewhere must come back from the file letter by letter: a name that changes makes a second project.
func TestPanelKeepsEveryText(t *testing.T) {
	for _, text := range []string{"", " ", "~", "null", "yes", "No", "1", "01", "0x1f", "1e3", "1_000", ".5", ".inf", "2026-01-02", "12:30:00", "true", "a: b", "a #b", "#a", "- a", "-", "?", "? a", "[a", "{a}",
		"*a", "&a b", "!a", "!!str a", "|", ">", "%a", "@a", "`a`", `"a"`, "'a'", "it's", `a\nb`, " a", "a ", "a:", ":a", "a\nb", "a\n", "\na", "a\n\nb\n\n", " a\n  b", "a\tb", "a\n\tb  \nc", "çğıöşü İ", "👩‍👧 x", "é", "---", "...", "--- a", "=", "a,b", "a\n# b", "a\n---\nb", "a\u2028b", "a\u0085b", "\ufeffa", "a\\", "${A:-b}", "*/5 * * * *"} {
		p := Panel{Projects: map[string]Project{"p" + text: {Environments: map[string]Vars{text: {Env: map[string]Value{"A": Value(text)}}}}},
			Apps:   map[string]PanelApp{"a": {Name: &text, Start: &text, Tags: []string{text}, Volumes: map[string]string{"v": text}, Domains: []Domain{{Host: "h" + text}, {Host: "h" + text, Port: 1}}, Tasks: []Task{{Name: "n" + text, Schedule: "s" + text, Command: "c" + text}}}},
			Checks: []Check{{Name: "n", URL: "u" + text, Keyword: text}}}
		out, err := p.Text()
		if err != nil {
			t.Errorf("%q: %v", text, err)
			continue
		}
		if back, err := ParsePanel(out); err != nil || !reflect.DeepEqual(back, p) {
			t.Errorf("%q: %v\n%s", text, err, out)
		}
	}
}
