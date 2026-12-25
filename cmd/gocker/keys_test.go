package main

import (
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A key with full control does everything an owner does with their apps. The terminal and the files of the machines
// stay closed to it: they reach as far as the account that Gocker runs as.
func TestKeysStayOutOfTheMachines(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	secret := filepath.Join(home, "secret.txt")
	if err := os.WriteFile(secret, []byte("only for people"), 0o600); err != nil {
		t.Fatal(err)
	}
	where := filepath.ToSlash(secret)
	if !strings.HasPrefix(where, "/") {
		where = "/" + where // C:/Users
	}
	folder := where[:strings.LastIndex(where, "/")]
	_, b := startGocker(t)
	b.call("PUT", "/files/machine", m{"machine": true}, nil, 200)
	b.call("PUT", "/terminal", m{"machine": true}, nil, 200)
	b.call("GET", "/files?"+url.Values{"path": {folder}}.Encode(), nil, nil, 200) // the person sees it

	var key struct {
		Token string
		Item  struct{ Full bool }
	}
	b.call("POST", "/me/tokens", m{"name": "everything", "full": true, "days": 1}, &key, 200)
	if !key.Item.Full {
		t.Fatal("the key has no full control")
	}
	ask := func(method, path string, in m) (int, string) {
		t.Helper()
		var body string
		if in != nil {
			body = string(must(json.Marshal(in)))
		}
		req, err := http.NewRequest(method, b.base+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+key.Token)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		var a struct{ Error struct{ Code string } }
		_ = json.NewDecoder(res.Body).Decode(&a)
		return res.StatusCode, a.Error.Code
	}
	if code, why := ask("GET", "/users", nil); code != 200 {
		t.Fatal("the key does not work: ", code, why)
	}
	for _, c := range []struct {
		method, path string
		in           m
	}{
		{"GET", "/files?" + url.Values{"path": {folder}}.Encode(), nil},
		{"GET", "/files/machine", nil},
		{"PUT", "/files/machine", m{"machine": true}},
		{"GET", "/files/content?" + url.Values{"path": {where}}.Encode(), nil},
		{"POST", "/files/content?" + url.Values{"dir": {folder}, "name": {"new.txt"}}.Encode(), m{"a": 1}},
		{"POST", "/files/folders", m{"path": folder, "name": "new"}},
		{"POST", "/files/rename", m{"path": where, "name": "other.txt"}},
		{"POST", "/files/trash", m{"paths": []string{where}}},
		{"GET", "/files/transfers", nil},
		{"POST", "/files/transfers", m{"paths": []string{where}, "dir": folder, "conflict": "both"}},
		{"DELETE", "/files/transfers/x", nil},
		{"PUT", "/terminal", m{"machine": true}},
		{"POST", "/terminal/tickets", m{}},
		{"POST", "/rent/accounts", m{}}, // these cost money
		{"POST", "/rent/orders", m{}},
		{"POST", "/rent/orders/x/retry", m{}},
		{"DELETE", "/rent/orders/x", m{}},
	} {
		if code, why := ask(c.method, c.path, c.in); code != 403 || why != "token_not_allowed" {
			t.Errorf("%s %s with a key: %d %s", c.method, c.path, code, why)
		}
	}
	if left, err := os.ReadDir(home); err != nil || len(left) != 1 || left[0].Name() != "secret.txt" {
		t.Errorf("%v %v", left, err)
	}
}
