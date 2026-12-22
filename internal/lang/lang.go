// Package lang holds the languages of Gocker. English and Turkish stand in the code itself, next to each other;
// every other language is one file that maps the English sentence to its translation. A file is only read when
// somebody uses that language, so more languages cost no memory. It imports only the standard library.
//
// To add a language, add it to All and put its file next to the others: "go test ./internal/lang" names what is missing.
package lang

import (
	"embed"
	"encoding/json"
	"log/slog"
	"strconv"
	"strings"
	"sync"
)

// Language is one language people can choose.
type Language struct {
	Code string // what Gocker stores: "de"
	Name string // what its speakers call it
}

// All is every language, the main one first.
var All = []Language{
	{"en", "English"},
	{"de", "Deutsch"},
	{"es", "Español"},
	{"fr", "Français"},
	{"pt", "Português (Brasil)"},
	{"tr", "Türkçe"},
	{"zh", "简体中文"},
	{"ja", "日本語"},
	{"ko", "한국어"},
}

//go:embed *.json
var files embed.FS

// Raw returns the file of a language, or nil for the ones that stand in the code.
func Raw(code string) []byte {
	if Match(code) != code || code == "" {
		return nil
	}
	b, err := files.ReadFile(code + ".json")
	if err != nil {
		return nil
	}
	return b
}

var (
	mu    sync.RWMutex
	books = map[string]map[string]string{}
)

func book(code string) map[string]string {
	mu.RLock()
	b, ok := books[code]
	mu.RUnlock()
	if ok {
		return b
	}
	b = map[string]string{}
	if raw := Raw(code); raw != nil {
		if err := json.Unmarshal(raw, &b); err != nil {
			slog.Error("a language file cannot be read", "language", code, "err", err)
		}
	}
	mu.Lock()
	books[code] = b
	mu.Unlock()
	return b
}

// Lookup returns the translation of an English sentence, or "" when there is none.
func Lookup(code, english string) string {
	if code == "" || code == "en" || code == "tr" || Match(code) != code {
		return ""
	}
	return book(code)[english]
}

// Match returns the code for a language tag such as "pt-BR", "zh_CN.UTF-8" or "DE", or "" when Gocker does not speak it.
func Match(tag string) string {
	base := strings.ToLower(tag)
	if i := strings.IndexAny(base, "-_.@"); i >= 0 {
		base = base[:i]
	}
	for _, l := range All {
		if l.Code == base {
			return l.Code
		}
	}
	return ""
}

// Accept picks a language from the Accept-Language headers of a browser: the one it ranks highest, else English.
func Accept(headers []string) string {
	best, rank := "en", 0.0
	for i, part := range strings.SplitN(strings.Join(headers, ","), ",", 21) {
		if i == 20 {
			break // nobody lists that many languages
		}
		tag, params, _ := strings.Cut(strings.TrimSpace(part), ";")
		code := Match(tag)
		if code == "" {
			continue
		}
		q := 1.0
		if v, ok := strings.CutPrefix(strings.ReplaceAll(params, " ", ""), "q="); ok {
			var err error
			if q, err = strconv.ParseFloat(v, 64); err != nil {
				continue
			}
		}
		if q > rank && q <= 1 {
			best, rank = code, q
		}
	}
	return best
}

// Tag is the full language tag for the lang attribute of a page.
func Tag(code string) string {
	switch code {
	case "pt":
		return "pt-BR"
	case "zh":
		return "zh-Hans"
	}
	return code
}
