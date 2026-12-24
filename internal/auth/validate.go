package auth

import (
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/lang"
	"github.com/boracomet/gocker/internal/lazyre"
)

// The rule browsers use for <input type="email"> (HTML standard). ASCII only, so look-alike letters cannot imitate somebody.
var emailRule = lazyre.New(`^[a-z0-9.!#$%&'*+/=?^_{|}~-]{1,64}@[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?(?:\.[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?)*$`)

// normalEmail is the form addresses are stored and compared in.
func normalEmail(s string) string { return strings.ToLower(strings.TrimSpace(s)) }

func validEmail(s string) (string, error) {
	s = normalEmail(s)
	if len(s) > 254 || !emailRule.MatchString(s) {
		return "", core.Bad("email", "bad_email", core.T("This does not look like an e-mail address. Example: ayse@example.com", "Bu bir e-posta adresine benzemiyor. Örnek: ayse@example.com"))
	}
	return s, nil
}

func validName(s string) (string, error) {
	return validLine("name", s, 80, core.T("Write a name of 1 to 80 characters.", "1 ile 80 karakter arasında bir ad yazın."))
}

// validLine checks one line of text. length is the message for an empty or too long one.
func validLine(field, s string, longest int, length core.Text) (string, error) {
	s = strings.TrimSpace(s)
	if s == "" || utf8.RuneCountInString(s) > longest {
		return "", core.Bad(field, "bad_"+field, length)
	}
	if hasHidden(s) {
		return "", core.Bad(field, "bad_"+field, core.T("This text contains a character that cannot be seen, such as a line break. Type it by hand instead of pasting it.",
			"Bu metinde satır sonu gibi görünmeyen bir karakter var. Yapıştırmak yerine elle yazın."))
	}
	return s, nil
}

const joiner = '\u200d' // holds the parts of one emoji together

// hasHidden finds characters nobody can see: control characters, marks that change the reading order, and everything
// else that would make two different names look the same.
func hasHidden(s string) bool {
	var before rune
	for _, r := range s {
		if r == joiner {
			if !unicode.In(before, unicode.So, unicode.Sk, unicode.Variation_Selector) {
				return true
			}
		} else if unicode.In(r, unicode.Cc, unicode.Cf, unicode.Zl, unicode.Zp, unicode.Other_Default_Ignorable_Code_Point) {
			return true
		}
		before = r
	}
	return before == joiner || !utf8.ValidString(s)
}

// validLocale accepts every language Gocker speaks, also with a region such as "tr-TR". Empty means English.
func validLocale(s string) (string, error) {
	if s == "" {
		return "en", nil
	}
	if code := lang.Match(s); code != "" {
		return code, nil
	}
	return "", core.Bad("locale", "bad_locale", core.T("Gocker does not speak this language yet.", "Gocker bu dili henüz bilmiyor."))
}
