package runtime

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

const someDigest = "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

// fakeRegistry hands out one image and writes down what it was asked.
type fakeRegistry struct {
	mu     sync.Mutex
	asked  []string
	wants  string // how one signs in: "", basic or bearer
	realm  string // another place than its own
	digest string
}

func (f *fakeRegistry) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	user, pass, signed := r.BasicAuth()
	f.asked = append(f.asked, r.Method+" "+r.URL.RequestURI()+" "+user)
	if r.URL.Path == "/token" {
		if signed && pass != "right" {
			w.WriteHeader(401)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]string{"token": "pass-" + user})
		return
	}
	if f.wants == "basic" && pass != "right" {
		w.Header().Set("WWW-Authenticate", `Basic realm="here"`)
		w.WriteHeader(401)
		return
	}
	if f.wants == "bearer" && !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer pass-") {
		realm := f.realm
		if realm == "" {
			realm = "http://" + r.Host + "/token"
		}
		w.Header().Set("WWW-Authenticate", `Bearer realm="`+realm+`",service="the registry",scope="repository:me/app:pull"`)
		w.WriteHeader(401)
		return
	}
	if r.Method != http.MethodHead || r.URL.Path != "/v2/me/app/manifests/1.2" || !strings.Contains(r.Header.Get("Accept"), "image.index") {
		w.WriteHeader(404)
		return
	}
	w.Header().Set("Docker-Content-Digest", f.digest)
}

func TestNewest(t *testing.T) {
	f := &fakeRegistry{digest: someDigest}
	srv := httptest.NewServer(f)
	defer srv.Close()
	host := strings.TrimPrefix(srv.URL, "http://")
	d := newFakeEngine(t).driver("")
	ask := func(name string) (string, error) { return d.Newest(bg, host+"/me/"+name) }

	if got, err := ask("app:1.2"); err != nil || got != someDigest {
		t.Fatalf("%q %v", got, err)
	}
	if !slices.Equal(f.asked, []string{"HEAD /v2/me/app/manifests/1.2 "}) {
		t.Errorf("more was asked than needed: %q", f.asked)
	}
	if got, err := ask("other:1.2"); err == nil {
		t.Errorf("an image that is not there: %q", got)
	}
	for _, bad := range []string{"nginx@" + someDigest, "gocker/app:1", "no name"} {
		if got, err := d.Newest(bg, bad); err == nil {
			t.Errorf("%s: %q", bad, got)
		}
	}

	f.wants, f.asked = "bearer", nil
	if got, err := ask("app:1.2"); err != nil || got != someDigest || len(f.asked) != 3 {
		t.Errorf("a public image with a pass for everybody: %q %v %q", got, err, f.asked)
	}
	if !strings.Contains(f.asked[1], "service=the+registry") || !strings.Contains(f.asked[1], "scope=repository%3Ame%2Fapp%3Apull") {
		t.Errorf("the pass was asked for wrongly: %q", f.asked[1])
	}

	d.opts.Logins = func(context.Context) []Login {
		return []Login{{"docker.io", "hubber", "hubpass"}, {host, "me", "right"}}
	}
	for _, kind := range []string{"basic", "bearer"} {
		f.wants, f.asked = kind, nil
		if got, err := ask("app:1.2"); err != nil || got != someDigest || !strings.HasSuffix(f.asked[1], " me") {
			t.Errorf("%s: %q %v %q", kind, got, err, f.asked)
		}
	}

	f.digest = "sha256:short"
	if got, err := ask("app:1.2"); err == nil {
		t.Errorf("a digest that is none: %q", got)
	}
}

// The name and password go to the address the registry names, so that has to be a safe one.
func TestPasswordsGoToNoOpenAddress(t *testing.T) {
	f := &fakeRegistry{digest: someDigest, wants: "bearer"}
	srv := httptest.NewTLSServer(f)
	defer srv.Close()
	a := asker{web: srv.Client(), base: srv.URL, path: "me/app", tag: "1.2", login: &Login{"x", "me", "right"}}
	if got, err := a.ask(bg); err == nil || len(f.asked) != 1 {
		t.Errorf("%q %q", got, f.asked)
	}
	// A registry on this machine may name an address without encryption, but only on this machine too.
	f.asked, f.realm, a.plain = nil, "http://registry.example/token", true
	if got, err := a.ask(bg); err == nil || !strings.Contains(err.Error(), "no safe address") {
		t.Errorf("%q %v", got, err)
	}
}

func TestOnlyHere(t *testing.T) {
	for image, want := range map[string]bool{"localhost:5000/app": true, "127.0.0.1:5000/a:1": true, "nginx": false, "ghcr.io/a/b": false, "10.0.0.5:5000/a": false} {
		if OnlyHere(image) != want {
			t.Error(image)
		}
	}
}

func TestDigests(t *testing.T) {
	f := newFakeEngine(t)
	d := f.driver("")
	f.images["nginx@"+someDigest] = &image{ID: "sha256:1", RepoDigests: []string{"nginx@" + someDigest, "nginx@sha256:other"}}
	if got, err := d.Digests(bg, "nginx@"+someDigest); err != nil || !slices.Equal(got, []string{someDigest, "sha256:other"}) {
		t.Errorf("%q %v", got, err)
	}
	if _, err := d.Digests(bg, "gone:1"); err == nil {
		t.Error("an image that is not there has digests")
	}
}

// A registry must not send the panel to the address where a cloud machine gets its keys: apps cannot go there themselves.
func TestRegistryLeadsToNoCloudKeys(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/pass" {
			http.Redirect(w, r, "http://169.254.169.254/latest", http.StatusFound)
			return
		}
		w.Header().Set("WWW-Authenticate", `Bearer realm="http://`+r.Host+`/pass"`)
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer srv.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	a := asker{web: registryWeb(), base: srv.URL, path: "me/app", tag: "1", plain: true}
	if _, err := a.ask(ctx); err == nil || !strings.Contains(err.Error(), "not allowed") {
		t.Errorf("the registry led us there: %v", err)
	}
}
