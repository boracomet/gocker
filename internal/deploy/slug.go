package deploy

import (
	"strconv"
	"strings"
	"unicode"
)

const maxSlug = 40

// reservedSlugs would clash with names that already mean something on this machine or in the apps' network.
var reservedSlugs = map[string]bool{
	"localhost": true, "gocker": true, "panel": true, "proxy": true, "docker": true,
	"host": true, "gateway": true, "broadcasthost": true,
}

// latin spells letters outside a-z the way people do in addresses.
var latin = strings.NewReplacer(
	"ç", "c", "ğ", "g", "ı", "i", "ö", "o", "ş", "s", "ü", "u",
	"à", "a", "á", "a", "â", "a", "ã", "a", "ä", "a", "å", "a", "æ", "ae",
	"è", "e", "é", "e", "ê", "e", "ë", "e", "ì", "i", "í", "i", "î", "i", "ï", "i",
	"ñ", "n", "ò", "o", "ó", "o", "ô", "o", "õ", "o", "ø", "o", "ß", "ss",
	"ù", "u", "ú", "u", "û", "u", "ý", "y", "ÿ", "y", "ə", "e", "&", " and ",
)

// slugFor makes a DNS label from a name: lower-case letters, digits and single dashes.
func slugFor(name string) string {
	s := strings.ToLower(strings.ReplaceAll(name, "İ", "i"))
	s = strings.Map(func(r rune) rune {
		if unicode.Is(unicode.Mn, r) { // the accent of a letter that is written in two parts
			return -1
		}
		return r
	}, latin.Replace(s))
	var b strings.Builder
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			b.WriteRune(r)
		case r == '\'' || r == '’': // "Ayşe'nin" stays one word
		case b.Len() > 0 && !strings.HasSuffix(b.String(), "-"):
			b.WriteByte('-')
		}
	}
	s = shorten(b.String(), maxSlug)
	if s == "" {
		return "app"
	}
	if reservedSlugs[s] {
		return s + "-app"
	}
	return s
}

// slugTry is the n-th suggestion: blog, blog-2, blog-3 …
func slugTry(base string, n int) string {
	if n == 1 {
		return base
	}
	end := "-" + strconv.Itoa(n)
	return shorten(base, maxSlug-len(end)) + end
}

func shorten(s string, n int) string {
	if len(s) > n {
		s = s[:n]
	}
	return strings.Trim(s, "-")
}
