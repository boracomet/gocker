package gitsrc

import (
	"net"
	"net/url"
	"path"
	"strconv"
	"strings"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/lazyre"
)

const (
	providerGitHub = "github"
	providerGitLab = "gitlab"
	providerGitea  = "gitea" // and Forgejo
	providerGHE    = "ghe"   // GitHub on a server of one's own
	providerGit    = "git"   // any other Git server

	maxAddress = 500 // characters in a repository address
)

var (
	hostLabel  = lazyre.New(`^[a-z0-9]([a-z0-9_-]{0,61}[a-z0-9])?$`)
	githubName = lazyre.New(`^[A-Za-z0-9_][A-Za-z0-9_-]{0,99}/[A-Za-z0-9_.][A-Za-z0-9_.-]{0,99}$`)
	shaPattern = lazyre.New(`^([0-9a-f]{40}|[0-9a-f]{64})$`)
)

func validSHA(s string) bool { return shaPattern.MatchString(s) }

// address is a checked and normalised repository address.
type address struct {
	Provider string
	FullName string // owner/name
	URL      string // https without credentials and query, or an SSH address
}

func badAddress(code, en, tr string) error {
	return core.Bad("cloneUrl", code, core.T(en, tr))
}

// parseAddress accepts what people copy from a browser or from a "Clone" button.
func parseAddress(raw string) (address, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return address{}, badAddress("url_missing", "Please enter the address of the repository.", "Lütfen deponun adresini yazın.")
	}
	invalid := badAddress("url_invalid", "This does not look like a repository address. It should look like https://github.com/owner/name.", "Bu bir depo adresine benzemiyor. Şuna benzemeli: https://github.com/sahip/ad")
	if len(raw) > maxAddress || strings.HasPrefix(raw, "-") || strings.ContainsAny(raw, "\\ ") || hasControl(raw) {
		return address{}, invalid
	}
	if strings.HasPrefix(raw, "ssh://") || (!strings.Contains(raw, "://") && strings.Contains(raw, "@")) {
		a, ok := parseSSH(raw)
		if !ok {
			return address{}, badAddress("url_ssh", "This SSH address is not complete. It should look like git@example.com:owner/name.git.", "Bu SSH adresi eksik. Şuna benzemeli: git@example.com:sahip/ad.git")
		}
		return a, nil
	}
	if !strings.Contains(raw, "://") {
		raw = "https://" + raw
	}
	u, err := url.Parse(raw)
	if err != nil {
		return address{}, invalid // url.Error repeats the address, which may hold a password: drop it
	}
	if !strings.EqualFold(u.Scheme, "https") {
		return address{}, badAddress("url_not_https", "The address must start with https:// so that nobody can change the code on its way.", "Kod yolda değiştirilemesin diye adres https:// ile başlamalı.")
	}
	if u.User != nil {
		return address{}, badAddress("url_has_password", "Please remove the user name and password from the address. There is a field of its own for them.", "Lütfen adresteki kullanıcı adını ve parolayı kaldırın. Onlar için ayrı bir alan var.")
	}
	host, ok := cleanHost(u.Hostname(), u.Port())
	if !ok || u.Opaque != "" || strings.Contains(strings.ToLower(u.EscapedPath()), "%2f") {
		return address{}, invalid
	}
	segs := strings.Split(strings.Trim(u.Path, "/"), "/")
	for _, s := range segs {
		if s == "" || s == "." || s == ".." || s[0] == '-' || strings.Contains(s, "\\") || hasControl(s) {
			return address{}, invalid
		}
	}
	if host == "github.com" || host == "www.github.com" {
		if len(segs) < 2 {
			return address{}, invalid
		}
		// Links to a file or branch page work too: only the first two parts name the repository.
		full := segs[0] + "/" + strings.TrimSuffix(segs[1], ".git")
		if !validGitHubName(full) {
			return address{}, invalid
		}
		return address{Provider: providerGitHub, FullName: full, URL: githubURL(full)}, nil
	}
	clean := strings.Join(segs, "/")
	full := strings.TrimSuffix(clean, ".git")
	if full == "" || strings.HasSuffix(full, "/") {
		return address{}, invalid
	}
	return address{Provider: providerGit, FullName: full, URL: "https://" + host + (&url.URL{Path: "/" + clean}).EscapedPath()}, nil
}

func validGitHubName(full string) bool {
	_, name, _ := strings.Cut(full, "/")
	return githubName.MatchString(full) && name != "." && name != ".."
}

func githubURL(full string) string { return "https://github.com/" + full + ".git" }

// cleanHost checks a host name or IP address and drops the default port.
func cleanHost(host, port string) (string, bool) {
	host = strings.TrimSuffix(strings.ToLower(host), ".")
	if host == "" || len(host) > 253 {
		return "", false
	}
	if net.ParseIP(host) == nil {
		for l := range strings.SplitSeq(host, ".") {
			if !hostLabel.MatchString(l) {
				return "", false
			}
		}
	} else if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	if port == "" || port == "443" {
		return host, true
	}
	n, err := strconv.Atoi(port)
	if err != nil || n < 1 || n > 65535 {
		return "", false
	}
	return host + ":" + strconv.Itoa(n), true
}

// checkBranch applies Git's own rules for branch names.
func checkBranch(b string) error {
	bad := b == "" || len(b) > 250 || b == "@" || hasControl(b) ||
		strings.ContainsAny(b, " ~^:?*[\\") || strings.Contains(b, "..") || strings.Contains(b, "@{") || strings.Contains(b, "//") ||
		strings.HasPrefix(b, "-") || strings.HasPrefix(b, "/") || strings.HasSuffix(b, "/") || strings.HasSuffix(b, ".")
	for part := range strings.SplitSeq(b, "/") {
		bad = bad || strings.HasPrefix(part, ".") || strings.HasSuffix(part, ".lock")
	}
	if bad {
		return core.Bad("branch", "branch_invalid", core.T("This is not a valid branch name.", "Bu geçerli bir dal adı değil."))
	}
	return nil
}

// cleanDir checks a folder inside a repository; "" is the top.
func cleanDir(dir string) (string, error) {
	dir = strings.TrimSpace(dir)
	bad := core.Bad("dir", "dir_invalid", core.T("This folder name is not valid. Write it as it appears in the repository, for example apps/web.", "Bu klasör adı geçerli değil. Depoda göründüğü gibi yazın, örneğin apps/web."))
	if len(dir) > 200 || strings.HasPrefix(dir, "/") || strings.ContainsAny(dir, "\\:") || hasControl(dir) {
		return "", bad
	}
	for part := range strings.SplitSeq(dir, "/") {
		if part == ".." || strings.EqualFold(part, ".git") {
			return "", bad
		}
	}
	if dir = path.Clean(dir); dir == "." {
		return "", nil
	}
	return dir, nil
}

func hasControl(s string) bool {
	return strings.ContainsFunc(s, func(r rune) bool { return r < 0x20 || r == 0x7f || r == 0xfffd })
}

// oneLine makes text from outside safe to store and print: first line, no control characters, at most n letters.
func oneLine(s string, n int) string {
	s, _, _ = strings.Cut(strings.TrimSpace(s), "\n")
	s = strings.TrimSpace(strings.Map(func(r rune) rune {
		if r < 0x20 || (r >= 0x7f && r < 0xa0) {
			return -1
		}
		return r
	}, s))
	if r := []rune(s); len(r) > n {
		s = string(r[:n-1]) + "…"
	}
	return s
}

func short(sha string) string { return sha[:min(len(sha), 7)] }
