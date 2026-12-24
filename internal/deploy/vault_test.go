package deploy

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/boracomet/gocker/internal/core"
)

// fakeVault holds one secret for the token "tok".
type fakeVault struct {
	*httptest.Server
	mu      sync.Mutex
	value   string
	down    bool
	renewed int
	ttl     int
	asked   int
}

func newVault(t *testing.T) *fakeVault {
	v := &fakeVault{value: "first-secret", ttl: 7200}
	v.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		v.mu.Lock()
		defer v.mu.Unlock()
		v.asked++
		switch {
		case v.down:
			w.WriteHeader(503)
		case r.Header.Get("X-Vault-Token") != "tok":
			w.WriteHeader(403)
		case r.URL.Path == "/v1/auth/token/lookup-self":
			_, _ = fmt.Fprintf(w, `{"data":{"ttl":%d,"renewable":true}}`, v.ttl)
		case r.URL.Path == "/v1/auth/token/renew-self" && r.Method == "POST":
			v.renewed++
			_, _ = w.Write([]byte(`{}`))
		case r.URL.Path == "/v1/secret/data/mail":
			_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"data": map[string]any{"password": v.value}, "metadata": map[string]any{}}})
		default:
			w.WriteHeader(404)
		}
	}))
	t.Cleanup(v.Close)
	return v
}

func (v *fakeVault) set(value string, down bool) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.value, v.down = value, down
}

func TestVault(t *testing.T) {
	w, v := newWeb(t), newVault(t)
	refuse := func(who, method, path, body, code string) {
		t.Helper()
		if status, got, _ := w.call(who, method, path, body); status < 400 || got != code {
			t.Errorf("%s %s %s as %s: %d %s", method, path, body, who, status, got)
		}
	}
	const place = `{"source":"secret/mail#password"}`
	for _, who := range []string{"dev", "viewer", "creator"} {
		refuse(who, "GET", "/vault", "", "forbidden")
		refuse(who, "PUT", "/vault", `{"address":"`+v.URL+`","token":"tok"}`, "forbidden")
		refuse(who, "PUT", "/variables/SMTP_PASS", place, "forbidden")
	}
	refuse("owner", "PUT", "/variables/SMTP_PASS", place, "no_vault")
	refuse("owner", "PUT", "/vault", `{"address":"`+v.URL+`"}`, "missing_token")
	refuse("owner", "PUT", "/vault", `{"address":"`+v.URL+`","token":"wrong"}`, "vault_denied")
	refuse("owner", "PUT", "/vault", `{"address":"http://vault.example.com","token":"tok"}`, "not_encrypted")
	if out := w.ok("owner", "GET", "/vault", ""); out["connected"] != false {
		t.Errorf("%v", out)
	}
	out := w.ok("owner", "PUT", "/vault", `{"address":"`+v.URL+`/","token":"tok"}`)
	if out["connected"] != true || out["renewable"] != true || out["runsOutAt"].(float64) == 0 || out["token"] != nil {
		t.Errorf("%v", out)
	}
	w.ok("owner", "PUT", "/vault", `{"address":"`+v.URL+`","token":""}`)
	refuse("owner", "PUT", "/vault", `{"address":"http://localhost:1","token":""}`, "missing_token") // the token stays with its vault

	refuse("owner", "PUT", "/variables/SMTP_PASS", `{"source":"secret/mail"}`, "bad_place")
	refuse("owner", "PUT", "/variables/SMTP_PASS", `{"source":"secret/mail#other"}`, "vault_missing")
	refuse("owner", "PUT", "/variables/SMTP_PASS", `{"source":"secret/none#x"}`, "vault_missing")
	got := w.ok("owner", "PUT", "/variables/SMTP_PASS", place)["item"].(map[string]any)
	if got["value"] != "" || got["secret"] != true || got["source"] != "secret/mail#password" || got["readAt"].(float64) == 0 {
		t.Errorf("%v", got)
	}
	refuse("owner", "DELETE", "/vault", "", "in_use")

	app := w.addApp(nil, nil, nil)
	w.ok("owner", "PUT", "/apps/"+app.ID+"/env", `{"items":[{"key":"MAIL_PASSWORD","shared":"SMTP_PASS"}]}`)
	started := func() string {
		t.Helper()
		w.live(app.ID)
		var env []core.EnvVar
		w.drv.with(func() { env = w.drv.specs[fmt.Sprintf("i%d", w.drv.n)].Env })
		for _, e := range env {
			if e.Key == "MAIL_PASSWORD" && e.Secret {
				return e.Value
			}
		}
		return ""
	}
	if got := started(); got != "first-secret" {
		t.Errorf("%q", got)
	}
	mark, err := w.st.BuildSecretsMark(bg, app)
	w.must(err)
	started()
	if again, err := w.st.BuildSecretsMark(bg, app); err != nil || again != mark {
		t.Error("the same value looks like a new one to the build", err)
	}
	v.set("second-secret", false)
	if got := started(); got != "second-secret" {
		t.Errorf("%q", got)
	}
	v.set("third-secret", true) // away: the last value counts, and the panel says so
	if got := started(); got != "second-secret" {
		t.Errorf("%q", got)
	}
	one := w.ok("owner", "GET", "/variables", "")["items"].([]any)[0].(map[string]any)
	if p := one["problem"].(map[string]any); !strings.Contains(p["en"].(string), "does not answer") {
		t.Errorf("%v", one)
	}
	if out := w.ok("owner", "GET", "/vault", ""); out["connected"] != true || out["problem"].(map[string]any)["en"] == "" {
		t.Errorf("%v", out)
	}
	v.set("third-secret", false)
	w.ok("owner", "PUT", "/variables/SMTP_PASS", `{"value":null,"secret":true}`) // a client that knows nothing of vaults
	if one = w.ok("owner", "GET", "/variables", "")["items"].([]any)[0].(map[string]any); one["source"] != "secret/mail#password" {
		t.Errorf("%v", one)
	}
	if again := w.keepVault(); again != time.Hour {
		t.Error(again)
	}
	if v.mu.Lock(); v.renewed != 1 {
		t.Error("the token was not renewed")
	}
	v.ttl = 1200 // it would run out before the next hour
	v.mu.Unlock()
	if again := w.keepVault(); again != 10*time.Minute {
		t.Error(again)
	}
	v.set("third-secret", true)
	if again := w.keepVault(); again != renewAgain {
		t.Error(again)
	}

	// While the vault is away, one question is enough for all places.
	for i := range 3 {
		w.must(w.st.SetSharedVar(bg, core.EnvVar{Key: fmt.Sprintf("S%d", i), Value: "old", Secret: true}, fmt.Sprintf("secret/s%d#x", i)))
	}
	w.must(w.st.SetEnv(bg, app.ID, []core.EnvVar{{Key: "A", Shared: "S0"}, {Key: "B", Shared: "S1"}, {Key: "C", Shared: "S2"}}))
	v.mu.Lock()
	before := v.asked
	v.mu.Unlock()
	if behind, err := w.readShared(bg, app.ID); err != nil || len(behind) != 3 {
		t.Error(behind, err)
	}
	if v.mu.Lock(); v.asked != before+1 {
		t.Errorf("asked %d times", v.asked-before)
	}
	v.mu.Unlock()
	w.must(w.st.SetEnv(bg, app.ID, []core.EnvVar{{Key: "MAIL_PASSWORD", Shared: "SMTP_PASS"}}))
	for i := range 3 {
		w.must(w.st.DeleteSharedVar(bg, fmt.Sprintf("S%d", i)))
	}
	v.set("third-secret", false)

	w.ok("owner", "PUT", "/variables/SMTP_PASS", `{"value":"by hand","source":"","secret":true}`)
	w.ok("owner", "DELETE", "/vault", "")
	if token, err := w.st.SecretSetting(bg, secretVault); err != nil || token != "" {
		t.Error("the token is still there", err)
	}
	if got := started(); got != "by hand" {
		t.Errorf("%q", got)
	}
}
