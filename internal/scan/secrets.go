package scan

import (
	"bytes"
	"iter"
	"strings"

	"github.com/boracomet/gocker/internal/lazyre"
)

const window = 700 // longest text a rule is tried on

// secrets looks for keys in one file. It returns the lines where it found one.
func (s *scanner) secrets(file string, text []byte) map[int]bool {
	lines, place := map[int]bool{}, lineFinder{text: text}
	add := func(r *secretRule, i int, severity string) {
		n := place.line(i)
		lines[n] = true
		s.addSecret(r, file, n, severity)
	}
	try := func(r *secretRule, i, random int) (end int) { // random: where the made-by-a-machine part starts
		v := matchAt(r, text, i)
		if v == "" || madeUp(v[random:]) {
			return 0
		}
		severity, ok := r.severity, true
		if r.check != nil {
			severity, ok = r.check(hit{r, text, i, v})
		}
		if ok {
			add(r, i, severity)
		}
		return i + len(v)
	}
	for _, r := range secretRules {
		for _, start := range r.starts {
			for i := range occurrences(text, start) {
				try(r, i, len(start))
			}
		}
	}
	for i := range occurrences(text, ":AA") { // 123456789:AA…
		start := i
		for start > 0 && i-start < 11 && text[start-1] >= '0' && text[start-1] <= '9' {
			start--
		}
		if !bytes.HasPrefix(text[start:], []byte("110201543:")) { // the one in Telegram's own guide
			try(telegramRule, start, i-start)
		}
	}
	for i := range occurrences(text, ".") { // <bot number>.<6 letters>.<rest>
		if i+7 >= len(text) || text[i+7] != '.' {
			continue
		}
		start := i
		for start > 0 && i-start < 30 && isWord(text[start-1]) {
			start--
		}
		try(discordRule, start, 0)
	}
	for i := range occurrences(text, "://") {
		if severity, ok := databaseURL(text, i); ok {
			add(databaseRule, i, severity)
		}
	}
	return lines
}

// occurrences yields every place where part starts.
func occurrences(text []byte, part string) iter.Seq[int] {
	return func(yield func(int) bool) {
		for from := 0; ; {
			i := bytes.Index(text[from:], []byte(part))
			if i < 0 || !yield(from+i) {
				return
			}
			from += i + len(part)
		}
	}
}

// lineFinder turns places in a text into line numbers. Asked in rising order it reads the text only once.
type lineFinder struct {
	text   []byte
	at, nl int
}

func (l *lineFinder) line(i int) int {
	if i < l.at {
		l.at, l.nl = 0, 0
	}
	l.nl += bytes.Count(l.text[l.at:i], []byte("\n"))
	l.at = i
	return l.nl + 1
}

// matchAt tries a rule at one place. A key must stand alone: letters right before or after it mean that
// it is a part of something else, such as a checksum.
func matchAt(r *secretRule, text []byte, i int) string {
	if i > 0 && isWord(text[i-1]) {
		return ""
	}
	v := r.re.Find(text[i:min(len(text), i+window)])
	if end := i + len(v); len(v) == 0 || !r.open && end < len(text) && isWord(text[end]) {
		return ""
	}
	return string(v)
}

func isWord(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '-'
}

// addSecret keeps the kind and the place, and nothing else.
func (s *scanner) addSecret(r *secretRule, file string, line int, severity string) {
	detail, fix := secretTexts(r)
	if r.id == "private-key" && severity != Critical {
		detail = join(detail, lockedDetail)
	}
	if isAside(file) {
		severity, detail = lower(severity, 2), join(detail, asideDetail)
	}
	s.found.add(r.id, "", Finding{Kind: KindSecret, Severity: severity, Title: r.title, Detail: detail, Fix: fix, File: file, Line: line})
}

var databases = map[string]bool{
	"postgres": true, "postgresql": true, "mysql": true, "mysql2": true, "mariadb": true, "mongodb": true,
	"redis": true, "rediss": true, "amqp": true, "amqps": true, "sqlserver": true, "mssql": true, "cockroachdb": true, "clickhouse": true,
}

var loginAt = lazyre.New(`^([^\s:@/"'<>\x60]*):([^\s@/"'<>\x60]+)@([^\s/?#"'<>,:\x60\\]+)`)

// databaseURL looks at the "://" at i: is it the address of a database with a real password in it?
func databaseURL(text []byte, i int) (severity string, ok bool) {
	start := i
	for start > 0 && i-start < 30 && (isWord(text[start-1]) || text[start-1] == '+') {
		start--
	}
	scheme, _, _ := strings.Cut(strings.ToLower(string(text[start:i])), "+") // postgresql+psycopg2, mongodb+srv
	if !databases[scheme[strings.LastIndexAny(scheme, "_-")+1:]] {
		return "", false
	}
	m := loginAt.FindSubmatch(text[i+3 : min(len(text), i+window)])
	if m == nil {
		return "", false
	}
	user, password, host := string(m[1]), string(m[2]), strings.ToLower(string(m[3]))
	if strings.EqualFold(user, password) || placeholder(password) || isLocalHost(host) || exampleHost(host) {
		return "", false
	}
	if !strings.Contains(host, ".") || strings.ContainsAny(host, "${%") {
		return Medium, true // a name inside a private network, or not known here
	}
	return High, true
}

func isLocalHost(host string) bool {
	return host == "localhost" || strings.HasPrefix(host, "127.") || strings.HasPrefix(host, "[") || host == "0.0.0.0" ||
		host == "host.docker.internal" || strings.HasSuffix(host, ".localhost") || strings.HasSuffix(host, ".local")
}

func exampleHost(host string) bool {
	for _, s := range []string{"example.com", "example.org", "example.net", ".example", ".test", ".invalid"} {
		if strings.HasSuffix(host, s) {
			return true
		}
	}
	return strings.HasPrefix(host, "example") || strings.HasPrefix(host, "your") || host == "host" || host == "hostname" || host == "server"
}
