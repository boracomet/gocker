package auth

import (
	"strings"

	"github.com/boracomet/gocker/internal/lazyre"
)

// product is the first name in a User-Agent, for programs we do not know.
var product = lazyre.New(`^[A-Za-z][A-Za-z0-9 ._-]{0,29}`)

// deviceName turns a User-Agent into something a person recognises, e.g. "Safari · macOS".
// A program we do not know keeps the name it gives itself; "?" means that it gave none.
func deviceName(ua string) string {
	browser := firstMatch(ua, [][2]string{
		// Browsers also carry the names of the ones they descend from, so the special ones come first.
		{"Edg", "Edge"}, {"OPR/", "Opera"}, {"SamsungBrowser/", "Samsung Internet"}, {"YaBrowser/", "Yandex"},
		{"Firefox/", "Firefox"}, {"FxiOS/", "Firefox"}, {"CriOS/", "Chrome"}, {"Chrome/", "Chrome"}, {"Safari/", "Safari"},
	})
	system := firstMatch(ua, [][2]string{
		{"iPhone", "iOS"}, {"iPad", "iPadOS"}, {"Android", "Android"}, {"Windows", "Windows"}, {"Mac OS X", "macOS"},
		{"CrOS", "ChromeOS"}, {"FreeBSD", "FreeBSD"}, {"Linux", "Linux"},
	})
	if browser != "" && system != "" {
		return browser + " · " + system
	}
	if browser+system != "" {
		return browser + system
	}
	if name := strings.TrimSpace(product.FindString(ua)); name != "" {
		return name
	}
	return "?"
}

func firstMatch(ua string, names [][2]string) string {
	for _, n := range names {
		if strings.Contains(ua, n[0]) {
			return n[1]
		}
	}
	return ""
}

// cut shortens s to at most n bytes without splitting a character.
func cut(s string, n int) string {
	if len(s) > n {
		s = s[:n]
	}
	return strings.ToValidUTF8(s, "")
}
