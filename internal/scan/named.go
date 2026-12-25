package scan

import "strings"

// LooksSecret tells whether a variable that nobody marked as a secret seems to be one: by its name, or because a
// password or a private key stands in its value.
func LooksSecret(name, value string) bool {
	if value == "" {
		return false
	}
	if secretName(name) || strings.Contains(value, "PRIVATE KEY-----") {
		return true
	}
	for rest := value; ; {
		_, after, found := strings.Cut(rest, "://")
		if !found {
			return false
		}
		if loginAt.MatchString(after) {
			return true
		}
		rest = after
	}
}
