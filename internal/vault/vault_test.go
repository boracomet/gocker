package vault

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestCleanAddress(t *testing.T) {
	for in, want := range map[string]string{
		"https://vault.example.com:8200/":   "https://vault.example.com:8200",
		" https://vault.example.com/v1/ ":   "https://vault.example.com",
		"HTTPS://example.com/vault":         "https://example.com/vault",
		"http://127.0.0.1:8200":             "http://127.0.0.1:8200",
		"http://vault:8200":                 "http://vault:8200",
		"http://10.1.2.3:8200":              "http://10.1.2.3:8200",
		"http://vault.internal":             "http://vault.internal",
		"http://vault.example.com":          "",
		"http://203.0.113.7":                "",
		"vault.example.com":                 "",
		"ftp://vault.example.com":           "",
		"https://me:pw@vault.example.com":   "",
		"https://vault.example.com?x=1":     "",
		"https://vault.example.com/#secret": "",
		"":                                  "",
	} {
		if got, err := CleanAddress(in); got != want || (err == nil) != (want != "") {
			t.Errorf("%q: %q %v", in, got, err)
		}
	}
	if _, err := CleanAddress("http://vault.example.com"); !errors.Is(err, ErrPlain) {
		t.Error(err)
	}
}

func TestSplit(t *testing.T) {
	for in, want := range map[string][2]string{
		"secret/blog#password": {"secret/blog", "password"},
		" /secret/a/b/#x ":     {"secret/a/b", "x"},
		"secret/blog#odd#name": {"secret/blog", "odd#name"},
		"secret/blog":          {},
		"secret#password":      {},
		"secret/blog#":         {},
		"secret/../sys/x#y":    {},
		"secret//blog#y":       {},
		"secret/./blog#y":      {},
	} {
		path, field, err := Split(in)
		if path != want[0] || field != want[1] || (err == nil) != (want[0] != "") {
			t.Errorf("%q: %q %q %v", in, path, field, err)
		}
	}
}

func TestRead(t *testing.T) {
	mux := http.NewServeMux()
	say := func(path, body string) {
		mux.HandleFunc("GET /v1/"+path, func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("X-Vault-Token") != "tok" || r.Header.Get("X-Vault-Namespace") != "admin" {
				w.WriteHeader(403)
				return
			}
			_, _ = w.Write([]byte(body))
		})
	}
	newer := `{"data":{"data":{"password":"p w","port":5432,"on":true,"none":null},"metadata":{"version":3}}}`
	say("secret/data/blog", newer)
	say("team/kv/data/shop", newer)
	say("old/blog", `{"data":{"password":"older","data":"a field of that name"}}`)
	say("secret/data/gone", `{"data":{"data":null,"metadata":{"deletion_time":"2026-01-01T00:00:00Z"}}}`)
	mux.HandleFunc("GET /v1/secret/data/closed", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(403) })
	mux.HandleFunc("GET /v1/secret/nowhere", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(403) }) // the token is only for secret/data/…
	mux.HandleFunc("GET /v1/secret/data/sealed", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(503) })
	mux.HandleFunc("GET /v1/secret/data/away", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/v1/secret/data/blog", http.StatusTemporaryRedirect)
	})
	mux.HandleFunc("GET /v1/db/data/creds", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(405) }) // no store of that kind
	say("db/creds", `{"data":{"password":"made"}}`)
	mux.HandleFunc("GET /v1/db/data/roles", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(400) })
	say("auth/token/lookup-self", `{"data":{"ttl":3600,"renewable":true}}`)
	srv := httptest.NewServer(mux)
	defer srv.Close()
	c, ctx := Client{Kind: HashiCorp, Address: srv.URL, Namespace: "admin", Token: "tok"}, context.Background()

	for path, want := range map[string]string{"secret/blog": "p w", "secret/data/blog": "p w", "team/kv/data/shop": "p w", "old/blog": "older", "db/creds": "made"} {
		got, err := c.Read(ctx, path)
		if err != nil || got["password"] != want {
			t.Errorf("%s: %v %v", path, got, err)
		}
	}
	got, err := c.Read(ctx, "secret/blog")
	if _, there := got["none"]; err != nil || got["port"] != "5432" || got["on"] != "true" || there {
		t.Errorf("%v %v", got, err)
	}
	for path, want := range map[string]error{"secret/nothing": ErrMissing, "secret/nowhere": ErrMissing, "secret/gone": ErrMissing, "db/roles": ErrMissing, "secret/closed": ErrDenied} {
		if _, err := c.Read(ctx, path); !errors.Is(err, want) {
			t.Errorf("%s: %v", path, err)
		}
	}
	for _, path := range []string{"secret/sealed", "secret/away"} { // the token follows nobody to another address
		if _, err := c.Read(ctx, path); err == nil || errors.Is(err, ErrMissing) || errors.Is(err, ErrDenied) {
			t.Errorf("%s: %v", path, err)
		}
	}
	if l, err := c.Look(ctx); err != nil || l != (Life{time.Hour, true}) {
		t.Errorf("%+v %v", l, err)
	}
	c.Token = "wrong"
	if _, err := c.Look(ctx); !errors.Is(err, ErrDenied) {
		t.Error(err)
	}
}
