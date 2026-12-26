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

// What was saved before there was a choice of stores goes on without anybody doing anything.
func TestVaultFromBefore(t *testing.T) {
	w, v := newWeb(t), newVault(t)
	w.must(w.st.SetSetting(bg, settingVault, map[string]string{"address": v.URL, "namespace": ""}))
	w.must(w.st.SetSecretSetting(bg, secretVault, "tok"))
	w.must(w.st.SetSharedVar(bg, core.EnvVar{Key: "SMTP_PASS", Value: "old", Secret: true}, "secret/mail#password"))
	app := w.addApp(nil, nil, nil)
	w.must(w.st.SetEnv(bg, app.ID, []core.EnvVar{{Key: "MAIL_PASSWORD", Shared: "SMTP_PASS"}}))
	if behind, err := w.readShared(bg, app.ID); err != nil || len(behind) != 0 {
		t.Fatal(behind, err)
	}
	if all, err := w.sharedByKey(bg); err != nil || all["SMTP_PASS"].Value != "first-secret" {
		t.Errorf("%v %v", all, err)
	}
	if out := w.ok("owner", "GET", "/vault", ""); out["connected"] != true || out["kind"] != "vault" || out["address"] != v.URL {
		t.Errorf("%v", out)
	}
	w.keepVault()
	if v.renewed != 1 {
		t.Error("the token was not renewed")
	}
	w.ok("owner", "PUT", "/vault", `{"address":"`+v.URL+`","token":""}`) // a client that knows of no kinds
	if out := w.ok("owner", "GET", "/vault", ""); out["kind"] != "vault" {
		t.Errorf("%v", out)
	}
}

func TestVaultStore(t *testing.T) {
	w, old := newWeb(t), newVault(t)
	var mu sync.Mutex
	value, status, asked := `{"password":"first"}`, 200, 0
	set := func(v string, code int) { mu.Lock(); defer mu.Unlock(); value, status = v, code }
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		asked++
		var in struct{ ClientID, ClientSecret string }
		switch {
		case r.URL.Path == "/api/v1/auth/universal-auth/login":
			if _ = json.NewDecoder(r.Body).Decode(&in); in.ClientSecret != "client-secret" {
				rw.WriteHeader(401)
				_, _ = rw.Write([]byte(`{"statusCode":401,"message":"told-by-the-store"}`))
				return
			}
			_, _ = rw.Write([]byte(`{"accessToken":"pass"}`))
		case r.Header.Get("Authorization") != "Bearer pass":
			rw.WriteHeader(401)
		case r.URL.Path == "/api/v4/secrets/CLOSED":
			rw.WriteHeader(403)
		case r.URL.Path != "/api/v4/secrets/MAIL":
			rw.WriteHeader(404)
		default:
			rw.WriteHeader(status)
			_ = json.NewEncoder(rw).Encode(map[string]any{"secret": map[string]any{"secretValue": value}})
		}
	}))
	t.Cleanup(srv.Close)
	body := func(token, more string) string {
		return `{"kind":"infisical","address":"` + srv.URL + `","project":"p","environment":"prod","id":"i","token":"` + token + `"` + more + `}`
	}
	refuse := func(method, path, body, code string) {
		t.Helper()
		if status, got, _ := w.call("owner", method, path, body); status < 400 || got != code {
			t.Errorf("%s %s %s: %d %s", method, path, body, status, got)
		}
	}
	if status, got, _ := w.call("dev", "POST", "/vault/try", body("client-secret", "")); status != 403 {
		t.Error(status, got)
	}
	refuse("POST", "/vault/try", body("wrong", ""), "vault_key")
	refuse("POST", "/vault/try", body("client-secret", `,"source":"NONE"`), "vault_missing")
	refuse("POST", "/vault/try", body("client-secret", `,"source":"CLOSED"`), "vault_rights")
	refuse("POST", "/vault/try", body("client-secret", `,"source":"MAIL#user"`), "vault_field")
	refuse("POST", "/vault/try", body("client-secret", `,"source":"MAIL#"`), "bad_place")
	refuse("POST", "/vault/try", `{"kind":"infisical","address":"http://127.0.0.1:1","project":"p","environment":"prod","id":"i","token":"x"}`, "vault_away")
	refuse("POST", "/vault/try", `{"kind":"aws","region":"nowhere","id":"AKIDEXAMPLE1234567","token":"x"}`, "bad_region")
	refuse("POST", "/vault/try", `{"kind":"google","token":"x"}`, "bad_key")
	refuse("POST", "/vault/try", `{"kind":"other","token":"x"}`, "bad_kind")
	if out := w.ok("owner", "POST", "/vault/try", body("client-secret", `,"source":"MAIL#password"`)); out["read"] != true || len(out) != 1 {
		t.Errorf("%v", out)
	}
	if out := w.ok("owner", "POST", "/vault/try", body("client-secret", "")); out["read"] != false {
		t.Errorf("%v", out)
	}
	if out := w.ok("owner", "GET", "/vault", ""); out["connected"] != false {
		t.Error("trying saved something", out)
	}

	out := w.ok("owner", "PUT", "/vault", body("client-secret", ""))
	if raw, _ := json.Marshal(out); out["kind"] != "infisical" || out["id"] != "i" || out["connected"] != true || strings.Contains(string(raw), "client-secret") {
		t.Errorf("%s", raw)
	}
	var saved map[string]any
	if _, err := w.st.Setting(bg, settingVault, &saved); err != nil || strings.Contains(fmt.Sprint(saved), "client-secret") {
		t.Error("the key is not sealed", saved, err)
	}
	w.ok("owner", "PUT", "/vault", body("", ""))
	refuse("PUT", "/vault", strings.Replace(body("", ""), `"id":"i"`, `"id":"other"`, 1), "missing_token")
	w.ok("owner", "PUT", "/variables/SMTP_PASS", `{"source":"MAIL#password"}`)
	refuse("PUT", "/vault", `{"kind":"vault","address":"`+old.URL+`","token":"tok"}`, "in_use")

	app := w.addApp(nil, nil, nil)
	w.must(w.st.SetEnv(bg, app.ID, []core.EnvVar{{Key: "MAIL_PASSWORD", Shared: "SMTP_PASS"}}))
	read := func(want, problem string) {
		t.Helper()
		if behind, err := w.readShared(bg, app.ID); err != nil || (len(behind) != 0) != (problem != "") {
			t.Error(behind, err)
		}
		if v, err := w.sharedByKey(bg); err != nil || v["SMTP_PASS"].Value != want || v["SMTP_PASS"].Problem != problem {
			t.Errorf("%+v %v", v["SMTP_PASS"], err)
		}
	}
	set(`{"password":"second"}`, 200)
	read("second", "")
	set(`{"password":"third"}`, 503)
	read("second", vaultAway)
	set(`{"user":"third"}`, 200)
	read("second", vaultField)
	set(`{"password":"third"}`, 200)
	read("third", "")

	mu.Lock()
	before := asked
	mu.Unlock()
	if again := w.keepVault(); again != renewEvery {
		t.Error(again)
	}
	if mu.Lock(); asked != before {
		t.Error("a store whose key cannot be renewed was asked in the background")
	}
	mu.Unlock()
	w.ok("owner", "PUT", "/variables/SMTP_PASS", `{"value":"by hand","source":"","secret":true}`)
	w.ok("owner", "PUT", "/vault", `{"kind":"vault","address":"`+old.URL+`","token":"tok"}`)
}
