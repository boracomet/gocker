package scan

import (
	"path"
	"strings"

	"github.com/boracomet/gocker/internal/lazyre"
)

// exampleWords mark a value somebody made up for documentation. They are long enough that a random key hardly ever holds one.
var exampleWords = []string{"example", "changeme", "change_me", "change-me", "placeholder", "redacted", "replace", "xxxx", "your_", "your-", "dummy", "sample", "foobar", "notreal", "not_real", "insert", "00000", "....", "****"}

// madeUp reports whether something with the shape of a random key was typed by a person as an example.
func madeUp(v string) bool {
	l := strings.ToLower(v)
	for _, w := range exampleWords {
		if strings.Contains(l, w) {
			return true
		}
	}
	return !varied(v) || longRow(v)
}

// varied: a random text of this length has many different characters.
func varied(v string) bool {
	seen := map[rune]bool{}
	for _, r := range v {
		seen[r] = true
	}
	return len(seen) >= min(10, len(v)/2)
}

// longRow finds "12345678" and "abcdefgh".
func longRow(v string) bool {
	run := 1
	for i := 1; i < len(v); i++ {
		if v[i] == v[i-1]+1 {
			run++
		} else {
			run = 1
		}
		if run >= 8 {
			return true
		}
	}
	return false
}

// mixed: upper and lower case letters and digits all occur.
func mixed(v string) bool {
	return strings.ContainsFunc(v, func(r rune) bool { return r >= 'a' && r <= 'z' }) &&
		strings.ContainsFunc(v, func(r rune) bool { return r >= 'A' && r <= 'Z' }) &&
		strings.ContainsFunc(v, func(r rune) bool { return r >= '0' && r <= '9' })
}

// plainWords are what people write where a password belongs. A password made only of them is an example or a default.
var plainWords = func() map[string]bool {
	m := map[string]bool{}
	for w := range strings.FieldsSeq(`a abc admin an and api app application at auth bar baz better bot bug change changeme changethis code
		database db debug default demo dev development docker dummy enter example fake fill foo for from generate generated guest here hidden
		hunter i in insecure insert is it jwt key laravel letmein local localhost long longer mariadb masked me mongo mongodb my mysecret mysql
		none not null of only or pass password passwd passphrase placeholder please postgres postgresql prod production put pw pwd qwerty random
		real redacted redis replace replaceme root sa safe sample secret secrets secure set server session some something staging string strong
		super supersecret table temp test testing that the then this to todo token toor true false undefined unsafe use user username value
		very welcome with word x xx xxx y you your z`) {
		m[w] = true
	}
	return m
}()

// placeholder reports whether a password is a variable, an example or a default everybody knows.
func placeholder(v string) bool {
	if strings.ContainsAny(v, "${}<>*%") && variable.MatchString(v) {
		return true
	}
	l := strings.ToLower(v)
	for _, w := range exampleWords {
		if strings.Contains(l, w) {
			return true
		}
	}
	letters := strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' {
			return r
		}
		return -1
	}, l)
	if letters == "" {
		return len(v) < 12 || longRow(v) || !varied(v) // 1234, 000000
	}
	return len(letters) <= 64 && allWords(letters)
}

var variable = lazyre.New(`\$\{|\$\(|\$[A-Za-z_]|\{\{|\{[A-Za-z_][\w.]*\}|<[^>]*>|\*\*\*|%[({]?[A-Za-z_]`)

// allWords splits s into plainWords.
func allWords(s string) bool {
	reach := make([]bool, len(s)+1)
	reach[0] = true
	for end := 1; end <= len(s); end++ {
		for start := max(0, end-16); start < end; start++ {
			if reach[start] && plainWords[s[start:end]] {
				reach[end] = true
				break
			}
		}
	}
	return reach[len(s)]
}

var asideDirs = map[string]bool{
	"test": true, "tests": true, "__tests__": true, "testdata": true, "spec": true, "specs": true, "fixtures": true, "__fixtures__": true, "fixture": true,
	"mocks": true, "__mocks__": true, "e2e": true, "cypress": true, "docs": true, "doc": true, "documentation": true,
	"example": true, "examples": true, "sample": true, "samples": true, "demo": true, "demos": true,
}

var asideFile = lazyre.New(`(?i)(?:^test_|[_.-](?:test|tests|spec|testing|ci|e2e)(?:[_.-]|$)|example|sample|\.(?:md|mdx|rst|adoc)$|^readme)`)

// isAside: tests, documentation and examples. What is found there rarely matters for the app that runs.
func isAside(file string) bool {
	dir, base := path.Split(file)
	for part := range strings.SplitSeq(strings.ToLower(dir), "/") {
		if asideDirs[part] {
			return true
		}
	}
	return asideFile.MatchString(base)
}
