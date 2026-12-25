package certs

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"math/big"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/httpx"
	"github.com/boracomet/gocker/internal/secret"
	"github.com/boracomet/gocker/internal/store"
	"github.com/boracomet/gocker/internal/store/storetest"
)

const day = 24 * time.Hour

var start = time.Now().Truncate(time.Second)

// company is an authority with one certificate between its root and the names.
type company struct {
	t     *testing.T
	key   *ecdsa.PrivateKey
	cert  *x509.Certificate
	chain string
}

func newKey(t *testing.T) *ecdsa.PrivateKey {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return key
}

func text(kind string, der []byte) string {
	return string(pem.EncodeToMemory(&pem.Block{Type: kind, Bytes: der}))
}

func newCompany(t *testing.T) *company {
	c := &company{t: t, key: newKey(t)}
	tpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "Example CA"}, NotBefore: start.Add(-day), NotAfter: start.Add(4000 * day), IsCA: true, BasicConstraintsValid: true}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &c.key.PublicKey, c.key)
	if err != nil {
		t.Fatal(err)
	}
	c.cert, _ = x509.ParseCertificate(der)
	c.chain = text("CERTIFICATE", der)
	return c
}

func (c *company) give(from, to time.Time, names ...string) (cert, key string) {
	c.t.Helper()
	k := newKey(c.t)
	der, err := x509.CreateCertificate(rand.Reader, &x509.Certificate{SerialNumber: big.NewInt(2), DNSNames: names, NotBefore: from, NotAfter: to}, c.cert, &k.PublicKey, c.key)
	if err != nil {
		c.t.Fatal(err)
	}
	raw, err := x509.MarshalPKCS8PrivateKey(k)
	if err != nil {
		c.t.Fatal(err)
	}
	return text("CERTIFICATE", der), text("PRIVATE KEY", raw)
}

type told struct{ all []core.Event }

func (n *told) Notify(_ context.Context, e core.Event) { n.all = append(n.all, e) }

type bench struct {
	*Service
	t       *testing.T
	st      *store.Store
	notes   told
	clock   time.Time
	changed int
	moved   int
	tried   []core.Authority
	refuse  error
	engine  *gin.Engine
}

func newBench(t *testing.T) *bench {
	box, err := secret.Open(t.TempDir(), "test")
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(storetest.Source(t, filepath.Join(t.TempDir(), "x.db")), box)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	b := &bench{t: t, st: st, clock: start}
	b.restart()
	return b
}

func (b *bench) restart() {
	s, err := New(Options{Store: b.st, Audit: b.st, Notify: &b.notes, Confirm: func(*gin.Context) {}})
	if err != nil {
		b.t.Fatal(err)
	}
	s.now = func() time.Time { return b.clock }
	s.Changed, s.Moved = func(context.Context) { b.changed++ }, func(context.Context) { b.moved++ }
	s.TryAuthority = func(_ context.Context, a core.Authority) error { b.tried = append(b.tried, a); return b.refuse }
	b.Service = s
	gin.SetMode(gin.TestMode)
	b.engine = gin.New()
	who := &core.Principal{UserID: "u", Caps: []core.Cap{core.CapSettings}}
	s.Routes(nil, b.engine.Group("", func(c *gin.Context) { httpx.SetUser(c, who) }))
}

func (b *bench) do(method, url string, body any) (int, string) {
	raw, _ := json.Marshal(body)
	rec := httptest.NewRecorder()
	b.engine.ServeHTTP(rec, httptest.NewRequest(method, url, strings.NewReader(string(raw))))
	return rec.Code, rec.Body.String()
}

func (b *bench) add(cert, key string) (int, string) {
	return b.do("POST", "/certificates", map[string]string{"certificate": cert, "key": key})
}

func TestOwnCertificates(t *testing.T) {
	b, ca := newBench(t), newCompany(t)
	cert, key := ca.give(start.Add(-day), start.Add(300*day), "Shop.example.com", "*.example.com")
	code, out := b.add(ca.chain+cert, key) // the wrong order
	if code != 200 || b.changed != 1 || !strings.Contains(out, `"names":["*.example.com","shop.example.com"]`) || !strings.Contains(out, `"issuer":"Example CA"`) {
		t.Fatalf("%d %s", code, out)
	}
	var raw string
	if err := b.st.DB.QueryRow(`SELECT chain || key_enc FROM certificates`).Scan(&raw); err != nil || strings.Contains(raw, "PRIVATE") {
		t.Errorf("the key lies open in the database: %v", err)
	}
	if _, out := b.do("GET", "/certificates", nil); strings.Contains(out, "PRIVATE") || strings.Contains(out, "BEGIN") {
		t.Errorf("the key is shown: %s", out)
	}
	b.restart()
	for host, want := range map[string]bool{"shop.example.com": true, "blog.example.com": true, "*.example.com": true, "a.b.example.com": false, "example.com": false, "*.example.org": false} {
		if got := b.Kept(host) != nil; got != want || (b.Pair(host) != nil) != want {
			t.Errorf("%s: %v", host, got)
		}
	}
	if p := b.Pair("shop.example.com"); strings.Count(p.Chain, "BEGIN CERTIFICATE") != 2 || !strings.HasPrefix(p.Chain, cert) || !strings.Contains(p.Key, "PRIVATE KEY") {
		t.Errorf("handed on: %s", p.Chain)
	}

	next, nextKey := ca.give(start.Add(-day), start.Add(400*day), "*.example.com", "shop.example.com")
	if code, out := b.add(next, nextKey); code != 200 || !strings.Contains(out, "a chain") {
		t.Errorf("%d %s", code, out)
	}
	if all := *b.all.Load(); len(all) != 1 || !b.Kept("shop.example.com").Leaf.NotAfter.Equal(start.Add(400*day)) {
		t.Errorf("the new one does not take the place of the old: %d", len(all))
	}
	id := (*b.all.Load())[0].id
	if code, _ := b.do("DELETE", "/certificates/"+id, nil); code != 200 || b.Kept("shop.example.com") != nil || b.changed != 3 {
		t.Errorf("not removed: %d", code)
	}
	if code, _ := b.do("DELETE", "/certificates/"+id, nil); code != 404 {
		t.Errorf("removed twice: %d", code)
	}
}

func TestWhatPeoplePaste(t *testing.T) {
	b, ca := newBench(t), newCompany(t)
	cert, key := ca.give(start.Add(-day), start.Add(90*day), "a.example.com")
	_, other := ca.give(start.Add(-day), start.Add(90*day), "a.example.com")
	old, oldKey := ca.give(start.Add(-90*day), start.Add(-day), "a.example.com")
	early, earlyKey := ca.give(start.Add(3*day), start.Add(90*day), "a.example.com")
	nameless, namelessKey := ca.give(start.Add(-day), start.Add(90*day))
	for name, c := range map[string][3]string{
		"nothing":     {"", "", "bad_certificate"},
		"no key":      {cert, "", "bad_key"},
		"words":       {"hello", key, "bad_certificate"},
		"broken":      {text("CERTIFICATE", []byte("x")), key, "bad_certificate"},
		"broken key":  {cert, text("PRIVATE KEY", []byte("x")), "key_mismatch"},
		"other key":   {cert, other, "key_mismatch"},
		"locked":      {cert, text("ENCRYPTED PRIVATE KEY", []byte("x")), "key_locked"},
		"locked, old": {cert, "-----BEGIN RSA PRIVATE KEY-----\nProc-Type: 4,ENCRYPTED\nDEK-Info: AES-128-CBC,00\n\neA==\n-----END RSA PRIVATE KEY-----\n", "key_locked"},
		"ended":       {old, oldKey, "certificate_ended"},
		"too early":   {early, earlyKey, "certificate_early"},
		"for nobody":  {nameless, namelessKey, "no_names"},
		"too long":    {cert + strings.Repeat("x", longest), key, "bad_certificate"},
	} {
		if code, out := b.add(c[0], c[1]); code != 400 || !strings.Contains(out, `"`+c[2]+`"`) || strings.Contains(out, "PRIVATE KEY-----\\n") {
			t.Errorf("%s: %d %s", name, code, out)
		}
	}
	if b.changed != 0 || len(*b.all.Load()) != 0 {
		t.Error("something was kept")
	}
	if code, out := b.add("some words\r\n"+strings.ReplaceAll(key+cert, "\n", "\r\n"), ""); code != 200 {
		t.Errorf("both in one field, from Windows: %d %s", code, out)
	}
}

// People hear of the end in time: a month before, in the last week and when it is there, each once.
func TestTheEndIsTold(t *testing.T) {
	b, ca := newBench(t), newCompany(t)
	cert, key := ca.give(start.Add(-day), start.Add(300*day), "a.example.com", "b.example.com")
	b.add(cert, key)
	b.changed = 0
	for _, c := range []struct {
		at      time.Duration
		told    int
		changed int
	}{{0, 0, 0}, {269 * day, 0, 0}, {271 * day, 1, 0}, {280 * day, 1, 0}, {294 * day, 2, 0}, {301 * day, 3, 1}, {302 * day, 3, 1}} {
		b.clock = start.Add(c.at)
		b.look(t.Context())
		b.restart() // nobody hears it twice because of that
		b.look(t.Context())
		if len(b.notes.all) != c.told || b.changed != c.changed {
			t.Errorf("after %v: told %d times, changed %d", c.at, len(b.notes.all), b.changed)
		}
	}
	if first := b.notes.all[0]; first.Severity != core.SeverityWarning || !strings.Contains(first.Title.EN, "a.example.com, b.example.com") || b.notes.all[2].Severity != core.SeverityCritical {
		t.Errorf("%+v", b.notes.all)
	}
	if b.Pair("a.example.com") != nil || b.Kept("a.example.com") == nil {
		t.Error("one that has ended is not handed on, but still known")
	}

	b.notes.all, b.clock = nil, start
	next, nextKey := ca.give(start.Add(-day), start.Add(900*day), "*.example.com")
	b.add(next, nextKey)
	cert, key = ca.give(start.Add(-day), start.Add(200*day), "a.example.com")
	b.add(cert, key)
	b.clock = start.Add(190 * day)
	b.look(t.Context())
	for _, e := range b.notes.all {
		if strings.Contains(e.Title.EN, "of a.example.com ends") {
			t.Errorf("another one covers the name: %s", e.Title.EN)
		}
	}
}

// Who has as many as can be kept must still be able to renew one.
func TestRenewWhenFull(t *testing.T) {
	b, ca := newBench(t), newCompany(t)
	cert, key := ca.give(start.Add(-day), start.Add(90*day), "a.example.com")
	b.add(cert, key)
	for i := range most - 1 {
		if _, err := b.st.DB.Exec(`INSERT INTO certificates (id, names, chain, key_enc, created_by, created_at) VALUES (?,?,'','','u',1)`, fmt.Sprint(i), fmt.Sprintf(`["%d.example.org"]`, i)); err != nil {
			t.Fatal(err)
		}
	}
	b.restart()
	if code, out := b.add(cert, key); code != 200 {
		t.Errorf("%d %s", code, out)
	}
	cert, key = ca.give(start.Add(-day), start.Add(90*day), "b.example.com")
	if code, _ := b.add(cert, key); code != 409 {
		t.Errorf("one more than can be kept: %d", code)
	}
}

// The end of one is handed on, also when the next one cannot be written down.
func TestTheEndWithABrokenDatabase(t *testing.T) {
	storetest.FileOnly(t)
	b, ca := newBench(t), newCompany(t)
	for _, name := range []string{"a.example.com", "b.example.com"} {
		cert, key := ca.give(start.Add(-day), start.Add(30*day), name)
		b.add(cert, key)
	}
	last := (*b.all.Load())[1].id
	if _, err := b.st.DB.Exec(`CREATE TRIGGER broken BEFORE UPDATE ON certificates WHEN OLD.id='` + last + `' BEGIN SELECT RAISE(ABORT, 'full'); END`); err != nil {
		t.Fatal(err)
	}
	b.changed, b.clock = 0, start.Add(31*day)
	b.look(t.Context())
	if len(b.notes.all) != 1 || b.changed != 1 {
		t.Errorf("told %d times, changed %d", len(b.notes.all), b.changed)
	}
}

func TestRunWaitsWithoutCertificates(t *testing.T) {
	b, ca := newBench(t), newCompany(t)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { b.Run(ctx); close(done) }()
	cert, key := ca.give(start.Add(-day), start.Add(90*day), "a.example.com")
	if code, out := b.add(cert, key); code != 200 {
		t.Errorf("%d %s", code, out)
	}
	cancel()
	<-done
}

func TestAnotherAuthority(t *testing.T) {
	b, ca := newBench(t), newCompany(t)
	put := func(body map[string]any) (int, string) { return b.do("PUT", "/certificates/authority", body) }
	const dir = "https://ca.example.net/dir"
	for _, c := range []struct {
		body map[string]any
		code string
	}{
		{map[string]any{"url": "http://ca.example.net/dir"}, "bad_address"},
		{map[string]any{"url": "ca.example.net"}, "bad_address"},
		{map[string]any{"url": dir, "keyId": "kid"}, "missing_key"},
		{map[string]any{"url": dir, "key": "bWFjLW1hYy1tYWM"}, "missing_key_id"},
		{map[string]any{"url": dir, "keyId": "kid", "key": "not a key!"}, "bad_account_key"},
		{map[string]any{"url": dir, "root": "words"}, "bad_certificate"},
	} {
		if code, out := put(c.body); code != 400 || !strings.Contains(out, `"`+c.code+`"`) || len(b.tried) != 0 {
			t.Errorf("%v: %d %s", c.body, code, out)
		}
	}
	good := map[string]any{"url": " " + dir + " ", "keyId": "kid", "key": "bWFjLW1hYy1tYWM=", "root": ca.chain}
	b.refuse = core.Unavailable("account_key_refused", core.T("no", "hayır"))
	if code, _ := put(good); code != 503 || b.Authority().URL != "" || b.moved != 0 {
		t.Errorf("a refused one is kept: %d", code)
	}
	b.refuse = nil
	if code, out := put(good); code != 200 || b.moved != 1 || strings.Contains(out, "bWFj") {
		t.Fatalf("%d %s", code, out)
	}
	b.restart()
	want := core.Authority{URL: dir, KeyID: "kid", Key: "bWFjLW1hYy1tYWM", Root: strings.TrimSpace(ca.chain)}
	if b.Authority() != want {
		t.Errorf("after a restart: %+v", b.Authority())
	}
	var raw string
	if err := b.st.DB.QueryRow(`SELECT value FROM settings WHERE key='proxy.authority'`).Scan(&raw); err != nil || strings.Contains(raw, "bWFj") {
		t.Errorf("the account key lies open: %s %v", raw, err)
	}
	if code, _ := put(map[string]any{"url": dir, "keyId": "kid", "key": nil}); code != 200 || b.Authority().Key != want.Key || b.Authority().Root != "" {
		t.Errorf("the key from before is lost: %d", code)
	}
	if code, out := put(map[string]any{"url": "https://other.example.net", "keyId": "kid", "key": nil}); code != 400 {
		t.Errorf("the key goes to somebody else: %d %s", code, out)
	}
	if code, _ := put(map[string]any{"url": ""}); code != 200 || b.Authority() != (core.Authority{}) {
		t.Errorf("not back to Let's Encrypt: %d", code)
	}
}
