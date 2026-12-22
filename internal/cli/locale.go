package cli

import (
	"os"
	"strings"
)

// Locale is the language of the person at the terminal, "tr" or "en".
// The first variable that is set decides, as everywhere on Unix.
func Locale() string {
	for _, name := range []string{"LC_ALL", "LC_MESSAGES", "LANG"} {
		if v := os.Getenv(name); v != "" {
			return language(v)
		}
	}
	return language(systemLanguage())
}

func language(tag string) string {
	if strings.HasPrefix(strings.ToLower(tag), "tr") {
		return "tr"
	}
	return "en"
}
