package auth

import (
	"context"
	"crypto/sha1"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/argon2"

	"github.com/boracomet/gocker/internal/core"
)

func TestJudge(t *testing.T) {
	const email, name = "mehmet.yilmaz@acmeco.com", "Mehmet Yılmaz"
	cases := []struct {
		password string
		ok       bool
		minScore int
		problem  string // part of the first English problem
	}{
		{"", false, 0, "at least 10"},
		{"k9#Vq2!xT", false, 0, "at least 10"},
		{"Password2024!", false, 0, "most used"},
		{"P@ssw0rd123", false, 0, "most used"},
		{"galatasaray1905", false, 0, "most used"},
		{"Fenerbahçe1907", false, 0, "most used"},
		{"Şifre123456", false, 0, "most used"},
		{"sifre123", false, 0, "at least 10"},
		{"İSTANBUL34!!", false, 0, "most used"},
		{"istanbul34", false, 0, "most used"},
		{"mehmetyilmaz1985", false, 0, "your name"},
		{"Yılmaz--1985", false, 0, "your name"},
		{"acmeco-2024", false, 0, "your name"},
		{"aaaaaaaaaaaa", false, 0, "repeat"},
		{"121212121212", false, 0, "repeat"},
		{"kedim7kedim7", false, 0, "repeat"},
		{"1234567890", false, 0, "Rows"},
		{"abcdefghijkl", false, 0, "Rows"},
		{"poiuytrewq", false, 0, "Rows"},
		{"1qaz2wsx3edc", false, 0, "most used"},
		{"asdfghjklşi9", false, 0, "Rows"},
		{"galatasaray password", false, 0, "too easy"},
		{strings.Repeat("aB3$xY9!", 40), false, 0, "too long"},
		{"kırmızı masa on dokuz bulutlu", true, 4, ""},
		{"v8#Kq!2mZr$7Lp", true, 3, ""},
		{"mehmet v8#Kq!2mZr", true, 2, ""}, // enough is left without the name
		{goodPassword, true, 3, ""},
	}
	for _, c := range cases {
		v := judge(c.password, email, name)
		if v.OK != c.ok || v.Score < c.minScore || v.Score > 4 || v.OK != (len(v.Problems) == 0) {
			t.Errorf("%q: %+v", c.password, v)
			continue
		}
		if !c.ok && (v.Score > 1 || !strings.Contains(v.Problems[0].EN, c.problem) || v.Problems[0].TR == "") {
			t.Errorf("%q: score %d, problems %v, want %q", c.password, v.Score, v.Problems, c.problem)
		}
	}
}

func TestCommonListIsLongEnoughAndFolded(t *testing.T) {
	words := commonWords()
	if len(words) < 400 {
		t.Errorf("only %d words", len(words))
	}
	for w := range words {
		if len(w) > maxCommonLen {
			t.Errorf("%q is longer than guessBits looks for", w)
		}
	}
}

func TestHashRoundTripAndRenewal(t *testing.T) {
	h, ctx := newHasher(), context.Background()
	phc := goodHash()
	if !strings.HasPrefix(phc, "$argon2id$v=19$m=19456,t=2,p=1$") {
		t.Errorf("unexpected format %s", phc)
	}
	if ok, stale, err := h.verify(ctx, goodPassword, phc); !ok || stale || err != nil {
		t.Errorf("right password: %v %v %v", ok, stale, err)
	}
	if ok, _, _ := h.verify(ctx, goodPassword+"x", phc); ok {
		t.Error("wrong password accepted")
	}
	weak := weakHash("x")
	if ok, stale, err := h.verify(ctx, "x", weak); !ok || !stale || err != nil {
		t.Errorf("old costs: %v %v %v", ok, stale, err)
	}
	long := strings.Repeat("a", maxPassword)
	if ok, _, _ := h.verify(ctx, long+"b", weakHash(long)); ok {
		t.Error("a password that is too long was cut and accepted")
	}
	if ok, _, err := h.verify(ctx, "", ""); ok || err != nil {
		t.Errorf("somebody without a password: %v %v", ok, err)
	}
	for _, bad := range []string{"x", "$argon2id$v=19$m=4194304,t=2,p=1$c2FsdHNhbHQ$" + strings.Repeat("A", 43), "$argon2i$v=19$m=8,t=1,p=1$c2FsdHNhbHQ$" + strings.Repeat("A", 43)} {
		if _, _, err := h.verify(ctx, "x", bad); err == nil {
			t.Errorf("%q was read as a hash", bad)
		}
	}
}

func weakHash(password string) string {
	p := argonParams{memory: 64, time: 1, threads: 1}
	salt := []byte("0123456789abcdef")
	return encodePHC(p, salt, argon2.IDKey([]byte(password), salt, p.time, p.memory, p.threads, keyLen))
}

func TestOnlyTwoHashesAtOnce(t *testing.T) {
	h := newHasher()
	h.wait = 5 * time.Millisecond
	h.slots <- struct{}{}
	if err := h.waste(context.Background(), "x"); err != nil {
		t.Fatalf("second hash refused: %v", err)
	}
	h.slots <- struct{}{}
	if _, err := h.hash(context.Background(), "x"); !errors.Is(err, core.ErrTooMany) {
		t.Errorf("third hash: %v", err)
	}
}

func TestBreachCheck(t *testing.T) {
	e := newEnv(t)
	const leaked, padded = "leaked Zürafa 4711", "padded Zürafa 4711"
	hash := func(p string) string {
		sum := sha1.Sum([]byte(p))
		return strings.ToUpper(hex.EncodeToString(sum[:]))
	}
	down := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if down {
			w.WriteHeader(503)
			return
		}
		prefix := strings.TrimPrefix(r.URL.Path, "/range/")
		if len(prefix) != 5 || r.Header.Get("Add-Padding") != "true" {
			t.Errorf("asked for %s", r.URL)
		}
		fmt.Fprintf(w, "0018A45C4D1DEF81644B54AB7F969B88D65:3\r\n%s:42\r\n%s:0\r\n", hash(leaked)[5:], hash(padded)[5:])
	}))
	defer srv.Close()
	e.s.breach.base = srv.URL
	ask := func(password string) reply {
		return e.visitor().want(200, "", "POST", "/auth/password-check", obj{"password": password, "email": "", "name": ""})
	}
	if r := ask(leaked); r.body["ok"] != true {
		t.Error("checked although the setting is off")
	}
	set := *e.s.settings.Load()
	set.CheckBreaches = true
	e.s.settings.Store(&set)
	if r := ask(leaked); r.body["ok"] != false || !strings.Contains(r.raw, "data leak") {
		t.Errorf("leaked password: %s", r.raw)
	}
	if r := ask(padded); r.body["ok"] != true || strings.Contains(r.raw, "could not compare") {
		t.Errorf("padding counted as a leak: %s", r.raw)
	}
	down = true
	if r := ask(leaked); r.body["ok"] != true || !strings.Contains(r.raw, "could not compare") {
		t.Errorf("an unreachable service must not block and must be mentioned: %s", r.raw)
	}
	if _, err := e.s.newPassword(context.Background(), leaked, "", ""); err != nil {
		t.Errorf("an unreachable service blocked a new password: %v", err)
	}
	down = false
	if _, err := e.s.newPassword(context.Background(), leaked, "", ""); err == nil {
		t.Error("a leaked password was stored")
	}
}
