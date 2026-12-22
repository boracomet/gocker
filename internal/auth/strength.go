package auth

import (
	_ "embed"
	"math"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"

	"github.com/boracomet/gocker/internal/core"
)

const minPassword = 10

// verdict is the answer of the password check.
type verdict struct {
	Score    int         `json:"score"` // 0 (guessed at once) to 4 (very strong)
	OK       bool        `json:"ok"`
	Problems []core.Text `json:"problems"`
	Tips     []core.Text `json:"tips"`
}

func (v *verdict) refuse(t core.Text) {
	v.OK, v.Score = false, min(v.Score, 1)
	v.Problems = append(v.Problems, t)
}

//go:embed common.txt
var commonText string

// commonWords holds the bases of the passwords people use most, folded: "Şifre123" is found through "sifre".
var commonWords = sync.OnceValue(func() map[string]bool {
	m := map[string]bool{}
	for w := range strings.FieldsSeq(commonText) {
		m[string(fold(w))] = true
	}
	return m
})

const maxCommonLen = 16

// keyRows are the runs a hand makes without thinking: alphabet, digits, the Q and F keyboards, zigzags.
var keyRows = sync.OnceValue(func() []string {
	rows := []string{
		"abcdefghijklmnopqrstuvwxyz", "012345678901234567890",
		"qwertyuiopgu", "asdfghjklsi", "zxcvbnmoc", "azertyuiop", "qsdfghjklm", "qwertzuiop",
		"fggiodrnhpqw", "uieautkmlysx", "jovcczsb",
		"1q2w3e4r5t6y7u8i9o0p", "1qaz2wsx3edc4rfv5tgb6yhn7ujm8ik", "qazwsxedcrfvtgbyhnujmikolp",
	}
	for _, r := range rows[:len(rows):len(rows)] {
		b := []byte(r)
		for i, j := 0, len(b)-1; i < j; i, j = i+1, j-1 {
			b[i], b[j] = b[j], b[i]
		}
		rows = append(rows, string(b))
	}
	return rows
})

// fold makes one ASCII byte per character: lower case, Turkish and accented letters to their plain form.
// Characters without one become 0, which matches nothing.
func fold(s string) []byte {
	out := make([]byte, 0, len(s))
	for _, r := range s {
		r = unicode.ToLower(r)
		switch r {
		case 'ı', 'î', 'í', 'ì', 'ï':
			r = 'i'
		case 'ş':
			r = 's'
		case 'ğ':
			r = 'g'
		case 'ü', 'û', 'ú', 'ù':
			r = 'u'
		case 'ö', 'ô', 'ó', 'ò':
			r = 'o'
		case 'ç':
			r = 'c'
		case 'â', 'á', 'à', 'ä', 'ã', 'å':
			r = 'a'
		case 'é', 'è', 'ê', 'ë':
			r = 'e'
		case 'ñ':
			r = 'n'
		}
		if r > unicode.MaxASCII {
			r = 0
		}
		out = append(out, byte(r))
	}
	return out
}

// unleet turns look-alike signs back into letters. "1" stands for both i and l, so the caller tries both.
func unleet(f []byte, one byte) []byte {
	out := make([]byte, len(f))
	for i, c := range f {
		switch c {
		case '0':
			c = 'o'
		case '1', '!', '|':
			c = one
		case '3':
			c = 'e'
		case '4', '@':
			c = 'a'
		case '5', '$':
			c = 's'
		case '7', '+':
			c = 't'
		case '8':
			c = 'b'
		case '9':
			c = 'g'
		}
		out[i] = c
	}
	return out
}

func isLetter(c byte) bool { return c >= 'a' && c <= 'z' || c == 0 }

func trimEnd(f []byte) []byte {
	for len(f) > 0 && !isLetter(f[len(f)-1]) {
		f = f[:len(f)-1]
	}
	return f
}

func trimStart(f []byte) []byte {
	for len(f) > 0 && !isLetter(f[0]) {
		f = f[1:]
	}
	return f
}

// isCommon reports whether the password is a well-known one with signs swapped or digits put around it.
func isCommon(f []byte) bool {
	words := commonWords()
	for _, v := range [][]byte{f, trimEnd(f), trimStart(trimEnd(f))} {
		if words[string(v)] || words[string(unleet(v, 'i'))] || words[string(unleet(v, 'l'))] {
			return true
		}
	}
	return false
}

// personalWords are the parts of the person's own e-mail address and name.
func personalWords(email, name string) []string {
	var out []string
	add := func(s string) {
		for w := range strings.FieldsFuncSeq(s, func(r rune) bool { return !unicode.IsLetter(r) }) {
			if f := string(fold(w)); len(f) >= 3 && !strings.ContainsRune(f, 0) {
				out = append(out, f)
			}
		}
	}
	local, domain, _ := strings.Cut(email, "@")
	domain, _, _ = strings.Cut(domain, ".")
	add(local)
	add(domain)
	add(name)
	return out
}

// isPersonal reports whether little is left of the password once the person's own words are taken out.
func isPersonal(f []byte, own []string) bool {
	rest := string(unleet(f, 'i'))
	base := string(trimEnd(f))
	found := false
	for _, w := range own {
		if base == w {
			return true
		}
		// Three letters turn up in any word, so short names only count on their own.
		if len(w) >= 4 && strings.Contains(rest, w) {
			rest, found = strings.ReplaceAll(rest, w, ""), true
		}
	}
	return found && len(rest) < 8
}

// isRepeat finds "aaaaaaaaaa", "1212121212" and "sifresifre".
func isRepeat(runes []rune) bool {
	seen := map[rune]bool{}
	for _, r := range runes {
		seen[r] = true
	}
	if len(seen) < 5 {
		return true
	}
	n := len(runes)
	for unit := 1; unit <= n/2 && unit < minPassword; unit++ {
		same := true
		for i := unit; i < n && same; i++ {
			same = runes[i] == runes[i-unit]
		}
		if same {
			return true
		}
	}
	return false
}

// runAt is the length of the keyboard, alphabet or digit run (or repeated character) that starts at i.
func runAt(f []byte, i int) int {
	best := 1
	for best < len(f)-i && f[i] != 0 && f[i+best] == f[i] {
		best++
	}
	for _, row := range keyRows() {
		for best < len(f)-i && best < len(row) && strings.Contains(row, string(f[i:i+best+1])) {
			best++
		}
	}
	return best
}

func isRun(f []byte) bool {
	covered := 0
	for i := 0; i < len(f); {
		n := runAt(f, i)
		if n >= 4 {
			covered += n
		}
		i += n
	}
	return covered*2 > len(f)
}

// guessBits estimates how many guesses (as a power of two) somebody needs who tries well-known words,
// runs and years before single characters.
func guessBits(password string, own []string) (bits float64, usesCommon bool) {
	f := fold(password)
	li, ll := unleet(f, 'i'), unleet(f, 'l')
	runes := []rune(password)
	words := commonWords()
	wordAt := func(i int) int {
		for n := min(maxCommonLen, len(f)-i); n >= 4; n-- {
			if words[string(f[i:i+n])] || words[string(li[i:i+n])] || words[string(ll[i:i+n])] {
				return n
			}
		}
		for _, w := range own {
			if len(w) >= 4 && strings.HasPrefix(string(li[i:]), w) {
				return len(w)
			}
		}
		return 0
	}
	for i := 0; i < len(f); {
		if n := wordAt(i); n > 0 {
			bits, usesCommon = bits+9, true
			i += n
			continue
		}
		if n := runAt(f, i); n >= 3 {
			bits += 4 + math.Log2(float64(n))
			i += n
			continue
		}
		if i+4 <= len(f) && isYear(f[i:i+4]) {
			bits += 6
			i += 4
			continue
		}
		bits += charBits(runes, i)
		i++
	}
	return bits, usesCommon
}

func isYear(b []byte) bool {
	return (string(b[:2]) == "19" || string(b[:2]) == "20") && b[2] >= '0' && b[2] <= '9' && b[3] >= '0' && b[3] <= '9'
}

func charBits(runes []rune, i int) float64 {
	r := runes[i]
	switch {
	case unicode.IsLetter(r):
		// Inside a word the next letter is easier to guess than a random one.
		if i > 0 && unicode.IsLetter(runes[i-1]) && unicode.IsUpper(r) == unicode.IsUpper(runes[i-1]) {
			return 3
		}
		return 4.7
	case unicode.IsDigit(r):
		return 3.3
	case unicode.IsSpace(r):
		return 1.5
	}
	return 5
}

// judge checks a password without any network. The breach check is added by the caller.
func judge(password, email, name string) verdict {
	v := verdict{OK: true, Problems: []core.Text{}, Tips: []core.Text{}}
	if len(password) > maxPassword {
		v.refuse(core.T("This password is too long. Use at most 256 characters; letters such as ş and ğ count double.", "Bu parola çok uzun. En fazla 256 karakter kullanın; ş ve ğ gibi harfler iki karakter sayılır."))
		return v
	}
	own := personalWords(email, name)
	bits, usesCommon := guessBits(password, own)
	for _, limit := range []float64{30, 40, 52, 66} {
		if bits >= limit {
			v.Score++
		}
	}
	f := fold(password)
	if utf8.RuneCountInString(password) < minPassword {
		v.refuse(core.T("Use at least 10 characters.", "En az 10 karakter kullanın."))
	}
	switch {
	case password == "":
	case isCommon(f):
		v.refuse(core.T("This is one of the most used passwords; attackers try those first. Choose something only you would think of.", "Bu, en çok kullanılan parolalardan biri; saldırganlar önce bunları dener. Yalnızca sizin aklınıza gelecek bir şey seçin."))
	case isPersonal(f, own):
		v.refuse(core.T("Do not build the password from your name or e-mail address.", "Parolayı adınızdan ya da e-posta adresinizden oluşturmayın."))
	case isRepeat([]rune(strings.ToLower(password))):
		v.refuse(core.T("The same characters repeat too often. Mix in different ones.", "Aynı karakterler çok sık tekrar ediyor. Farklı karakterler ekleyin."))
	case isRun(f):
		v.refuse(core.T("Rows such as 12345, abcde or qwerty are guessed at once. Avoid them.", "12345, abcde ya da qwerty gibi sıralar hemen tahmin edilir. Bunlardan kaçının."))
	case v.OK && v.Score == 0:
		v.refuse(core.T("This password is too easy to guess. Make it longer or less predictable.", "Bu parolayı tahmin etmek çok kolay. Daha uzun ya da daha az tahmin edilebilir yapın."))
	}
	v.Tips = append(v.Tips, tipsFor(password, v.Score, usesCommon)...)
	return v
}

func tipsFor(password string, score int, usesCommon bool) []core.Text {
	if score >= 4 {
		return nil
	}
	var out []core.Text
	if utf8.RuneCountInString(password) < 16 {
		out = append(out, core.T("Longer is stronger: four words that have nothing to do with each other are easy to remember and hard to guess.", "Uzun olan daha güçlüdür: birbiriyle ilgisi olmayan dört kelimeyi hatırlamak kolay, tahmin etmek zordur."))
	}
	if usesCommon {
		out = append(out, core.T("Replace well-known words and names with something less expected.", "Çok bilinen kelime ve isimlerin yerine daha beklenmedik bir şey koyun."))
	}
	return append(out, core.T("A password manager can create and remember a strong password for you.", "Bir parola yöneticisi sizin için güçlü bir parola oluşturup hatırlayabilir."))
}
