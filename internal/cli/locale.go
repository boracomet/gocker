package cli

import (
	"cmp"
	"os"

	"github.com/boracomet/gocker/internal/lang"
)

// Locale is the language at the terminal: GOCKER_LANG, then the one of the last sign-in or the one chosen in
// "gocker tui", else English.
func Locale() string {
	if v := os.Getenv("GOCKER_LANG"); v != "" {
		return cmp.Or(lang.Match(v), "en")
	}
	v, _ := load()
	return cmp.Or(lang.Match(v.Locale), "en")
}

// remember keeps a language that was chosen in the full-screen view.
func remember(code string) error {
	v, err := load()
	if err != nil {
		return err
	}
	v.Locale = code
	return save(v)
}
