package scan

import "strings"

// LooksSecret tells whether a variable that nobody marked as a secret seems to be one: by its name, or because a
// password or a key stands in its value. Without a name it looks at any text, such as a command.
func LooksSecret(name, value string) bool {
	if value == "" {
		return false
	}
	if secretName(name) || strings.Contains(value, "gkr_") { // a key of a panel
		return true
	}
	text := []byte(value)
	for _, r := range secretRules {
		for _, start := range r.starts {
			for i := range occurrences(text, start) {
				if matchAt(r, text, i) != "" {
					return true
				}
			}
		}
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
