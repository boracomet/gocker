package scan

import (
	"path"
	"strings"

	"github.com/boracomet/gocker/internal/lazyre"
)

// isEnvFile: .env, .env.production, prod.env; not .env.example and not the encrypted .env.vault.
func isEnvFile(name string) bool {
	base := strings.ToLower(path.Base(name))
	if base != ".env" && !strings.HasPrefix(base, ".env.") && !strings.HasSuffix(base, ".env") {
		return false
	}
	for part := range strings.FieldsFuncSeq(base, func(r rune) bool { return r == '.' || r == '-' || r == '_' }) {
		switch part {
		case "example", "sample", "template", "tpl", "dist", "default", "defaults", "schema", "vault":
			return false
		}
	}
	return true
}

// secretWords are the ends of names whose values are meant to be secret.
var secretWords = []string{"SECRET", "TOKEN", "PASSWORD", "PASSWD", "PASSPHRASE", "PWD", "_PASS", "API_KEY", "APIKEY", "PRIVATE_KEY", "SECRET_KEY", "SECRETKEY",
	"SECRET_KEY_BASE", "ACCESS_KEY", "AUTH_KEY", "ENCRYPTION_KEY", "SIGNING_KEY", "MASTER_KEY", "APP_KEY", "CREDENTIALS"}

// publicPrefixes: tools put these variables into the web page, so they cannot be secrets.
var publicPrefixes = []string{"NEXT_PUBLIC_", "VITE_", "REACT_APP_", "PUBLIC_", "EXPO_PUBLIC_", "NUXT_PUBLIC_", "GATSBY_", "VUE_APP_"}

func secretName(name string) bool {
	name = strings.ToUpper(strings.ReplaceAll(name, "-", "_"))
	for _, p := range publicPrefixes {
		if strings.HasPrefix(name, p) {
			return false
		}
	}
	for _, w := range secretWords {
		if strings.HasSuffix(name, w) {
			return true
		}
	}
	return false
}

var notSecret = lazyre.New(`^(?:[./~]|[a-z][a-z0-9+.-]*://|(?:[sr]k|pk)_test_|test_|encrypted:|vault:|arn:|sha256:)|\s`)

// realSecret: would this value of a variable with a secret name open something?
func realSecret(v string) bool {
	return len(v) >= 8 && !notSecret.MatchString(v) && !placeholder(v) && !longRow(v) && varied(v)
}

// envFile reports a committed .env file once, at its first real value.
func (s *scanner) envFile(file string, text []byte) {
	n := 0
	for line := range strings.Lines(string(text)) {
		n++
		key, value, ok := strings.Cut(strings.TrimPrefix(strings.TrimSpace(line), "export "), "=")
		if !ok || strings.HasPrefix(key, "#") || !secretName(strings.TrimSpace(key)) {
			continue
		}
		if value = strings.TrimSpace(value); value == "" {
			continue
		}
		if q := value[0]; q == '"' || q == '\'' || q == '`' {
			value, _, _ = strings.Cut(value[1:], string(q))
		} else {
			value, _, _ = strings.Cut(value, " #")
		}
		if realSecret(strings.TrimSpace(value)) {
			s.addSecret(envRule, file, n, envRule.severity)
			return
		}
	}
}
