package core

import "strings"

// A name with a star, such as *.example.com, stands for every name with exactly one part in place of the star. That is
// also what a certificate for it covers.

// IsStar tells whether host is such a name.
func IsStar(host string) bool { return strings.HasPrefix(host, "*.") }

// DomainOf is the longest of the domains that a name belongs to, "" when it belongs to none.
func DomainOf(host string, domains []string) (best string) {
	for _, d := range domains {
		if (host == d || strings.HasSuffix(host, "."+d)) && len(d) > len(best) {
			best = d
		}
	}
	return best
}

// StarOf is the name with a star that covers host, "" when there can be none. Only names somebody could have are
// covered: the part comes from strangers and goes to the app.
func StarOf(host string) string {
	part, rest, ok := strings.Cut(host, ".")
	if !ok || part == "" || len(part) > 63 || !strings.Contains(rest, ".") || strings.ContainsFunc(part, func(r rune) bool {
		return r != '-' && r != '_' && (r < '0' || r > '9') && (r < 'a' || r > 'z')
	}) {
		return ""
	}
	return "*." + rest
}
