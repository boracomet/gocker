package gitsrc

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
)

func TestParseAddress(t *testing.T) {
	good := []struct{ in, provider, full, url string }{
		{"https://github.com/acme/blog", "github", "acme/blog", "https://github.com/acme/blog.git"},
		{" github.com/acme/blog.git/ ", "github", "acme/blog", "https://github.com/acme/blog.git"},
		{"HTTPS://WWW.GitHub.com/acme/blog/tree/main/web?tab=readme#top", "github", "acme/blog", "https://github.com/acme/blog.git"},
		{"https://gitlab.com/group/sub/app.git", "git", "group/sub/app", "https://gitlab.com/group/sub/app.git"},
		{"https://Git.Example.com.:443/a/b", "git", "a/b", "https://git.example.com/a/b"},
		{"https://git.example.com:3000/a/b", "git", "a/b", "https://git.example.com:3000/a/b"},
		{"https://git.example.com/my%20group/b", "git", "my group/b", "https://git.example.com/my%20group/b"},
		{"git@github.com:acme/blog.git", "git", "acme/blog", "git@github.com:acme/blog.git"},
		{"me@Git.Example.com:projects/blog/", "git", "projects/blog", "me@git.example.com:projects/blog"},
		{"ssh://git@git.example.com:2222/acme/blog.git", "git", "acme/blog", "ssh://git@git.example.com:2222/acme/blog.git"},
		{"ssh://git.example.com:22/~/blog.git", "git", "blog", "ssh://git@git.example.com/~/blog.git"},
	}
	for _, c := range good {
		a, err := parseAddress(c.in)
		if err != nil || a.Provider != c.provider || a.FullName != c.full || a.URL != c.url {
			t.Errorf("%q gave %+v, %v", c.in, a, err)
		}
	}
	bad := map[string]string{
		"":                                      "url_missing",
		"http://github.com/acme/blog":           "url_not_https",
		"git://github.com/acme/blog":            "url_not_https",
		"file:///etc/passwd":                    "url_not_https",
		"ext::sh -c id":                         "url_invalid",
		"git@github.com:":                       "url_ssh",
		"git@github.com:../blog.git":            "url_ssh",
		"git@github.com:acme/bl'og.git":         "url_ssh",
		"git@-oProxyCommand=x:acme/blog":        "url_ssh",
		"ssh://-oProxy@github.com/acme/blog":    "url_ssh",
		"ssh://git:hunter2@github.com/a/b":      "url_ssh",
		"ssh://github.com":                      "url_ssh",
		"https://me:hunter2@github.com/a/b":     "url_has_password",
		"https://hunter2@github.com/a/b":        "url_has_password",
		"--upload-pack=touch /tmp/x":            "url_invalid",
		"https://-oProxy/a/b":                   "url_invalid",
		"https://git.example.com/-x/b":          "url_invalid",
		"https://git.example.com/a/../b":        "url_invalid",
		"https://git.example.com/a/%2e%2e/b":    "url_invalid",
		"https://git.example.com/a%2fb":         "url_invalid",
		"https://git.example.com/a%0ab":         "url_invalid",
		"https://git.example.com/a\\b":          "url_invalid",
		"https://git.example.com/":              "url_invalid",
		"https://git.example.com:0/a/b":         "url_invalid",
		"https://github.com/acme":               "url_invalid",
		"https://github.com/acme/..":            "url_invalid",
		"https://x/" + strings.Repeat("a", 600): "url_invalid",
	}
	for in, want := range bad {
		_, err := parseAddress(in)
		if code(err) != want {
			t.Errorf("%q gave %q, want %q", in, code(err), want)
		}
		if err != nil && strings.Contains(err.Error(), "hunter2") {
			t.Errorf("the error repeats the password: %v", err)
		}
	}
}

func TestBranchAndDirRules(t *testing.T) {
	for b, ok := range map[string]bool{
		"main": true, "feature/new-door": true, "v1.2": true, "ş": true,
		"": false, "-x": false, "a b": false, "a..b": false, "a.lock": false, "a/.b": false, "a//b": false, "/a": false, "a/": false,
		"a:b": false, "a@{1}": false, "@": false, "a\nb": false, "a\\b": false, "a*": false, strings.Repeat("a", 251): false,
	} {
		if (checkBranch(b) == nil) != ok {
			t.Errorf("branch %q: ok=%v", b, !ok)
		}
	}
	for d, want := range map[string]string{"": "", ".": "", "apps/web/": "apps/web", "./x": "x"} {
		if got, err := cleanDir(d); err != nil || got != want {
			t.Errorf("dir %q = %q, %v", d, got, err)
		}
	}
	for _, d := range []string{"/etc", "../x", "a/../../b", "a\\b", "C:x", ".git", "a\x00"} {
		if _, err := cleanDir(d); err == nil {
			t.Errorf("dir %q was accepted", d)
		}
	}
}

func TestPublicAddr(t *testing.T) {
	for _, s := range []string{"140.82.121.3", "2606:50c0:8000::153", "64:ff9b::8c52:7903", "::ffff:140.82.121.3"} {
		if !publicAddr(netip.MustParseAddr(s)) {
			t.Errorf("%s was blocked", s)
		}
	}
	for _, s := range []string{
		"127.0.0.1", "10.1.2.3", "172.16.0.1", "192.168.1.1", "169.254.169.254", "100.64.0.1", "0.0.0.0", "255.255.255.255", "224.0.0.1", "198.18.0.1",
		"::", "::1", "::127.0.0.1", "fe80::1%eth0", "fd00::1", "ff02::1", "::ffff:127.0.0.1", "::ffff:10.0.0.1",
		"64:ff9b::7f00:1", "64:ff9b::a9fe:a9fe", "2002:7f00:1::", "2001:0:1::1",
	} {
		if publicAddr(netip.MustParseAddr(s)) {
			t.Errorf("%s was let through", s)
		}
	}
	if publicAddr(netip.Addr{}) {
		t.Error("an empty address was let through")
	}
}

func TestGuardedTransportRefusesThisMachine(t *testing.T) {
	hits := 0
	srv := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hits++ }))
	defer srv.Close()
	g := newGitHost(guardedTransport(false), false, nil)
	if _, err := g.refs(context.Background(), srv.URL+"/a/b"); code(err) != "private_address" {
		t.Errorf("got %v", err)
	}
	if hits != 0 {
		t.Error("the request reached the server")
	}
	open := guardedTransport(true)
	open.TLSClientConfig = srv.Client().Transport.(*http.Transport).TLSClientConfig
	if _, err := newGitHost(open, true, nil).refs(context.Background(), srv.URL+"/a/b"); code(err) != "not_a_git_repository" || hits == 0 {
		t.Errorf("with private servers allowed: %v, %d hits", err, hits)
	}
}

func TestCloneChecksEveryAddressBeforeGitRuns(t *testing.T) {
	g := newGitHost(nil, false, func(context.Context, string, string) ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr("140.82.121.3"), netip.MustParseAddr("192.168.1.5")}, nil
	})
	if _, err := g.resolvePublic(context.Background(), "git.example.com"); !errors.Is(err, errPrivateAddress) {
		t.Errorf("one private address among public ones: %v", err)
	}
	if _, err := g.resolvePublic(context.Background(), "127.0.0.1"); !errors.Is(err, errPrivateAddress) {
		t.Errorf("literal: %v", err)
	}
}
