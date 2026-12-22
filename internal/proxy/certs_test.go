package proxy

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/boracomet/gocker/internal/core"
)

// news collects what OnCert is told.
type news struct {
	mu  sync.Mutex
	got []string
}

func (n *news) onCert(host string, err error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	word := "ok"
	var e *core.Error
	if errors.As(err, &e) {
		word = e.Code
	} else if err != nil {
		word = "not a core.Error: " + err.Error()
	}
	n.got = append(n.got, host+" "+word)
}

func (n *news) String() string {
	n.mu.Lock()
	defer n.mu.Unlock()
	return strings.Join(n.got, ", ")
}

func found(context.Context, string) ([]string, error) { return []string{"203.0.113.1"}, nil }

func TestCertificateFromStartToEnd(t *testing.T) {
	for _, kind := range []string{checkHTTP, checkTLS} {
		t.Run(kind, func(t *testing.T) {
			ca := newAuthority(t, kind)
			dir := filepath.Join(t.TempDir(), "certs")
			app := backend(t, func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.WriteString(w, r.Header.Get("X-Forwarded-Proto"))
			})
			run := func(n *news) (*Proxy, func()) {
				p := New(Options{
					HTTPAddr: "127.0.0.1:0", HTTPSAddr: "127.0.0.1:0", CertDir: dir, ACME: ca.client(), OnCert: n.onCert,
					Email: func() string { return "owner@example.com" }, PanelHost: func() string { return "panel.example.com" }, Panel: says("panel"),
				})
				p.certs.lookup = found
				addr := func(s *side) func() string { return func() string { return "127.0.0.1:" + s.port() } }
				ca.mu.Lock()
				ca.http, ca.https = addr(&p.http), addr(&p.https)
				ca.mu.Unlock()
				p.Apply([]core.Route{route("a", app, secure("a.example.com"), plain("plain.example.com"))})
				return p, start(t, p)
			}
			var first news
			p, stop := run(&first)
			// Nobody has to visit: the certificates arrive by themselves.
			eventually(t, "both certificates", func() bool {
				return slices.IndexFunc(p.Certificates(), func(c Certificate) bool { return c.ExpiresAt == 0 }) < 0
			})
			roots := x509.NewCertPool()
			roots.AddCert(ca.root)
			client := &http.Client{Transport: &http.Transport{
				ForceAttemptHTTP2: true, TLSClientConfig: &tls.Config{RootCAs: roots},
				DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
					return new(net.Dialer).DialContext(ctx, "tcp", "127.0.0.1:"+p.https.port())
				},
			}}
			defer client.CloseIdleConnections()
			for url, want := range map[string]string{"https://a.example.com/": "https", "https://panel.example.com/": "panel"} {
				res, err := client.Get(url)
				if err != nil {
					t.Fatal(err)
				}
				b, _ := io.ReadAll(res.Body)
				_ = res.Body.Close()
				if string(b) != want || res.ProtoMajor != 2 {
					t.Errorf("%s: %q over %s", url, b, res.Proto)
				}
			}
			for _, c := range []*tls.Config{
				{ServerName: "stranger.example.com"}, {ServerName: "plain.example.com"}, {}, // not ours, no https wanted, no name
				{ServerName: "a.example.com", MaxVersion: tls.VersionTLS11},
			} {
				c.InsecureSkipVerify = true
				if conn, err := tls.Dial("tcp", "127.0.0.1:"+p.https.port(), c); err == nil {
					_ = conn.Close()
					t.Errorf("a handshake for %q was accepted", c.ServerName)
				}
			}
			if ca.count() != 2 || len(ca.contacts) != 1 || ca.contacts[0] != "mailto:owner@example.com" {
				t.Errorf("orders %v, contacts %v", ca.orders, ca.contacts)
			}
			if first.String() != "a.example.com ok, panel.example.com ok" {
				t.Errorf("OnCert: %s", &first)
			}
			if runtime.GOOS != "windows" {
				if st, err := os.Stat(dir); err != nil || st.Mode().Perm() != 0o700 {
					t.Errorf("folder: %v %v", st, err)
				}
				if st, err := os.Stat(filepath.Join(dir, "a.example.com")); err != nil || st.Mode().Perm() != 0o600 {
					t.Errorf("file: %v %v", st, err)
				}
			}
			stop()

			// A new start takes them from the disk.
			var second news
			p, _ = run(&second)
			eventually(t, "the kept certificates", func() bool { return strings.Count(second.String(), "ok") == 2 })
			if ca.count() != 2 || p.Certificates()[0].Host != "a.example.com" {
				t.Errorf("orders after a restart: %v, list %+v", ca.orders, p.Certificates())
			}
		})
	}
}

// Strangers may ask for any token. The answer must not come from the disk or tell where it is.
func TestChallengeAnswersNothingElse(t *testing.T) {
	dir := t.TempDir()
	p := New(Options{HTTPAddr: ":80", HTTPSAddr: ":443", CertDir: dir})
	p.Apply([]core.Route{route("a", backend(t, says("app")), secure("a.example.com"), plain("plain.example.com"))})
	for _, name := range []string{"secret", "x+token", accountFile} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("secret"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, token := range []string{"secret", "x+token", "acme_account+key", "../acme_account+key", strings.Repeat("a", 5000)} {
		w := ask(p, "GET", "http://a.example.com/", func(r *http.Request) { r.URL.Path = challengePath + token })
		if b := w.Body.String(); w.Code != 404 || strings.Contains(b, "secret") || strings.Contains(b, dir) {
			t.Errorf("%.30q: %d %q", token, w.Code, b)
		}
	}
	// An app that gets its own certificate through plain http keeps that path.
	if w := ask(p, "GET", "http://plain.example.com"+challengePath+"x", nil); w.Body.String() != "app" {
		t.Errorf("plain host: %d %q", w.Code, w.Body)
	}
}
