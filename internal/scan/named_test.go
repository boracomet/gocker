package scan

import "testing"

func TestLooksSecret(t *testing.T) {
	for _, v := range []struct {
		name, value string
		want        bool
	}{
		{"STRIPE_TOKEN", "x", true}, {"DB_PASSWORD", "", false}, {"LOG_LEVEL", "info", false}, {"NEXT_PUBLIC_API_KEY", "abc", false},
		{"DATABASE_URL", "postgres://app:hunter2@localhost/app", true}, {"DATABASE_URL", "postgres://localhost/app", false},
		{"ALL", "https://a.example.com,https://u:p@b.example.com", true}, {"CERT", "-----BEGIN PRIVATE KEY-----\nabc", true},
		{"CLOUD", "AKIA" + "Q3EGR7ZBNMWX2KLP", true}, {"PANEL", "gkr_" + "abcdefgh", true}, {"", "npm run clean", false},
	} {
		if got := LooksSecret(v.name, v.value); got != v.want {
			t.Errorf("%s=%s: %v", v.name, v.value, got)
		}
	}
}
