package catalog

import (
	"strings"
	"testing"
)

// What a description must not leave out, in English and in Turkish.
func TestDescriptionsSayWhatMatters(t *testing.T) {
	type words struct{ en, tr string }
	first := words{"right away", "hemen"} // whoever comes first becomes the administrator
	for id, want := range map[string][]words{
		"wordpress": {first}, "ghost": {first}, "matomo": {first}, "odoo": {first}, "immich": {first}, "glitchtip": {first},
		"jellyfin": {first, {"/media", "/media"}}, "audiobookshelf": {first}, "navidrome": {first, {"/music", "/music"}}, "actual": {first, {"https", "https"}},
		"umami": {{"at once", "hemen"}}, "mealie": {{"at once", "hemen"}}, "vikunja": {{"SIGN_UP", "SIGN_UP"}}, "uptime-kuma": {first}, "gitea": {first}, "memos": {first}, "freshrss": {first, {"SQLite", "SQLite"}},
		"n8n":         {first, {"N8N_WEBHOOK_URL", "N8N_WEBHOOK_URL"}, {"N8N_SECURE_COOKIE", "N8N_SECURE_COOKIE"}},
		"metabase":    {first, {"trying it out", "denemek"}, {"PostgreSQL", "PostgreSQL"}},
		"vaultwarden": {{"variable DOMAIN", "DOMAIN değişken"}, {"SIGNUPS_ALLOWED", "SIGNUPS_ALLOWED"}},
		"adminer":     {{"PostgreSQL, MySQL and MariaDB", "PostgreSQL, MySQL ve MariaDB"}, {"“System”", "“Sistem”"}},
		"mongodb":     {{"Raspberry Pi 4", "Raspberry Pi 4"}},
	} {
		tpl, ok := Get(id)
		if !ok {
			t.Errorf("no template %s", id)
		}
		for _, w := range want {
			if !strings.Contains(tpl.Description.EN, w.en) || !strings.Contains(tpl.Description.TR, w.tr) {
				t.Errorf("%s does not say %q / %q", id, w.en, w.tr)
			}
		}
	}
	// "Büyük harflerle" would promise capital letters.
	if page, _ := Get("static"); !strings.Contains(page.Fields[0].Help.TR, "Büyük puntoyla") {
		t.Errorf("title: %s", page.Fields[0].Help.TR)
	}
}
