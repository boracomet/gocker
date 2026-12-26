package vault

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"testing"
	"time"
)

// TestRealVault asks a real Vault or OpenBao that was started only for this test, because it closes the vault at the end:
//
//	docker run -d -p 127.0.0.1:8200:8200 -e VAULT_DEV_ROOT_TOKEN_ID=gocker-test hashicorp/vault
//	GOCKER_VAULT_TEST=http://127.0.0.1:8200 go test -run TestRealVault ./internal/vault/
func TestRealVault(t *testing.T) {
	addr := os.Getenv("GOCKER_VAULT_TEST")
	if addr == "" {
		t.Skip("set GOCKER_VAULT_TEST to the address of a vault for tests")
	}
	const root = "gocker-test"
	ctx := context.Background()
	ask := func(method, path string, body any) (out struct {
		Auth struct {
			Token string `json:"client_token"`
		} `json:"auth"`
	}) {
		t.Helper()
		raw, _ := json.Marshal(body)
		req, err := http.NewRequestWithContext(ctx, method, addr+"/v1/"+path, bytes.NewReader(raw))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("X-Vault-Token", root)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		if res.StatusCode >= 300 {
			t.Fatalf("%s %s: %s", method, path, res.Status)
		}
		_ = json.NewDecoder(res.Body).Decode(&out)
		return out
	}
	type m = map[string]any
	// "secret" is there from the start, of the newer kind.
	ask("POST", "sys/mounts/old", m{"type": "kv", "options": m{"version": "1"}})
	ask("POST", "sys/mounts/team/kv", m{"type": "kv", "options": m{"version": "2"}})
	for i := 0; ; i++ { // a new store of the newer kind needs a moment
		if _, err := (&Client{Kind: HashiCorp, Address: addr, Token: root}).Read(ctx, "team/kv/data/shop"); errors.Is(err, ErrMissing) {
			break
		} else if i > 50 {
			t.Fatal(err)
		}
		time.Sleep(100 * time.Millisecond)
	}
	fields := m{"password": "p w", "port": 5432, "on": true}
	for _, path := range []string{"secret/data/blog", "secret/data/closed", "secret/data/gone", "secret/data/a b/ç", "team/kv/data/shop"} {
		ask("POST", path, m{"data": fields})
	}
	ask("POST", "old/blog", m{"password": "older", "data": "a field of that name"})
	ask("DELETE", "secret/data/gone", nil)
	ask("PUT", "sys/policies/acl/blog", m{"policy": `path "secret/data/blog" { capabilities = ["read"] }
		path "secret/data/nothing" { capabilities = ["read"] }
		path "team/kv/data/shop" { capabilities = ["read"] }
		path "old/blog" { capabilities = ["read"] }`})
	small := ask("POST", "auth/token/create", m{"policies": []string{"blog"}, "ttl": "1h", "renewable": true}).Auth.Token

	for name, c := range map[string]Client{"root": {Kind: HashiCorp, Address: addr, Token: root}, "a token for these places only": {Kind: HashiCorp, Address: addr, Token: small}} {
		for path, want := range map[string]string{"secret/blog": "p w", "secret/data/blog": "p w", "team/kv/data/shop": "p w", "old/blog": "older"} {
			if got, err := c.Read(ctx, path); err != nil || got["password"] != want {
				t.Errorf("%s, %s: %v %v", name, path, got, err)
			}
		}
		if got, err := c.Read(ctx, "secret/blog"); err != nil || got["port"] != "5432" || got["on"] != "true" {
			t.Errorf("%s: %v %v", name, got, err)
		}
		if _, err := c.Read(ctx, "secret/nothing"); !errors.Is(err, ErrMissing) {
			t.Errorf("%s, a place with nothing: %v", name, err)
		}
	}
	c := Client{Kind: HashiCorp, Address: addr, Token: root}
	if got, err := c.Read(ctx, "secret/a b/ç"); err != nil || got["password"] != "p w" {
		t.Errorf("a name with a space: %v %v", got, err)
	}
	for _, path := range []string{"secret/gone", "nowhere/blog"} {
		if _, err := c.Read(ctx, path); !errors.Is(err, ErrMissing) {
			t.Errorf("%s: %v", path, err)
		}
	}
	if l, err := c.Look(ctx); err != nil || l.Left != 0 {
		t.Errorf("root: %+v %v", l, err)
	}
	c.Token = small
	if _, err := c.Read(ctx, "secret/closed"); !errors.Is(err, ErrDenied) {
		t.Errorf("a closed place: %v", err)
	}
	if err := c.Renew(ctx); err != nil {
		t.Errorf("renew: %v", err)
	}
	if l, err := c.Look(ctx); err != nil || !l.Renewable || l.Left <= 0 || l.Left > time.Hour {
		t.Errorf("%+v %v", l, err)
	}
	c.Token = "wrong"
	if _, err := c.Look(ctx); !errors.Is(err, ErrDenied) {
		t.Errorf("a wrong token: %v", err)
	}
	ask("PUT", "sys/seal", nil)
	c.Token = root
	if _, err := c.Read(ctx, "secret/blog"); err == nil || errors.Is(err, ErrMissing) || errors.Is(err, ErrDenied) {
		t.Errorf("a closed vault: %v", err)
	}
}
