package deploy

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/boracomet/gocker/internal/core"
)

// When the server that receives the visitors cannot renew a certificate, people learn it before the visitors do.
func TestLocksElsewhere(t *testing.T) {
	b, _, _, _ := twoMachines(t)
	app := b.addApp(func(a *core.App) { a.ServerID = "srv_far" }, nil, nil)
	here := b.addApp(nil, nil, nil)
	for _, d := range [][3]string{{app.ID, "shop.example.com", "active"}, {app.ID, "new.example.com", "pending"}, {app.ID, "*.star.example.com", "active"}, {here.ID, "here.example.com", "active"}} {
		_, err := b.st.DB.Exec(`INSERT INTO domains (id, app_id, host, https, status, created_at) VALUES (?,?,?,?,?,1)`, core.NewID("dom"), d[0], d[1], true, d[2])
		b.must(err)
	}
	now := time.Now()
	var asked []string
	var l lock
	var fail error
	b.readLock = func(_ context.Context, host string) (lock, error) { asked = append(asked, host); return l, fail }
	status := func() (status, problem string) {
		t.Helper()
		b.must(b.st.DB.QueryRow(`SELECT status, last_error FROM domains WHERE host='shop.example.com'`).Scan(&status, &problem))
		return
	}
	told := func() (n int) {
		for _, k := range b.notes.kinds() {
			if k == core.EventCertificate {
				n++
			}
		}
		return n
	}

	l = lock{now.Add(-30 * 24 * time.Hour), now.Add(60 * 24 * time.Hour)}
	b.checkLocks()
	if s, p := status(); s != domainActive || p != "" || told() != 0 || strings.Join(asked, " ") != "shop.example.com" {
		t.Errorf("all is well: %s %s %v", s, p, asked)
	}
	l = lock{now.Add(-80 * 24 * time.Hour), now.Add(10 * 24 * time.Hour)}
	b.checkLocks()
	b.checkLocks()
	if s, p := status(); s != domainActive || !strings.Contains(p, "has not renewed") || told() != 1 {
		t.Errorf("a warning, once: %s %s %d", s, p, told())
	}
	fail = errors.New("no route to host")
	b.checkLocks()
	if s, p := status(); s != domainActive || !strings.Contains(p, "has not renewed") || told() != 1 {
		t.Errorf("a site that is away says nothing about its certificate: %s %s", s, p)
	}
	fail = &tls.CertificateVerificationError{Err: x509.CertificateInvalidError{Reason: x509.Expired}}
	b.checkLocks()
	b.checkLocks()
	if s, p := status(); s != domainError || !strings.Contains(p, "run out") || told() != 2 {
		t.Errorf("it ran out: %s %s %d", s, p, told())
	}
	own := &tls.Certificate{Leaf: &x509.Certificate{NotAfter: now.Add(time.Hour)}}
	b.o.Kept = func(string) *tls.Certificate { return own }
	there := false
	b.withOwn = func(context.Context, string) bool { return there }
	asked = nil
	b.checkLocks()
	if s, _ := status(); s != domainError || len(asked) != 0 {
		t.Errorf("one that people brought along is not there yet: %s %v", s, asked)
	}
	there = true
	b.checkLocks()
	if s, p := status(); s != domainActive || p != "" || told() != 2 {
		t.Errorf("it is there: %s %s", s, p)
	}
	own.Leaf.NotAfter = now.Add(-time.Hour)
	l, fail = lock{now, now.Add(6 * 24 * time.Hour)}, nil // some are only valid for days
	b.checkLocks()
	if s, p := status(); s != domainActive || p != "" || told() != 2 {
		t.Errorf("it works again: %s %s", s, p)
	}
}

// A record made by hand leads to the panel's machine, so it is no use for an app whose visitors go elsewhere.
func TestNoAddressElsewhere(t *testing.T) {
	w := newWeb(t)
	w.o.Fronts = &fakeFronts{}
	app := w.addApp(func(a *core.App) { a.Slug, a.Name, a.ServerID, a.Web, a.Port = "blog", "Blog", "srv_far", true, 80 }, nil, nil)
	r := w.ok("owner", "PUT", "/address", `{"host":"apps.example.org","existing":true}`)
	if left, _ := r["left"].([]any); len(left) != 1 || left[0] != "Blog" {
		t.Errorf("people have to know which app got none: %v", r)
	}
	b, err := w.baseName(bg)
	w.must(err)
	if !w.unreached(b, app) || w.unreached(baseName{Host: b.Host, Via: core.ViaRecord}, app) || w.unreached(baseName{}, app) {
		t.Error("only a record made by hand leads elsewhere")
	}
}
