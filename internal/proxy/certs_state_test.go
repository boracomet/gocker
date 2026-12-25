package proxy

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"golang.org/x/crypto/acme"

	"github.com/boracomet/gocker/internal/core"
)

// pair makes a certificate as it is kept on disk.
func pair(t *testing.T, host string, from, to time.Time) []byte {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tpl := &x509.Certificate{SerialNumber: big.NewInt(3), DNSNames: []string{host}, NotBefore: from, NotAfter: to}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	data, err := keyPEM(key)
	if err != nil {
		t.Fatal(err)
	}
	return append(data, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})...)
}

const life = 90 * 24 * time.Hour

// failure is what the issuer says after the authority made n checks of a name.
func failure(n int, kind string) error {
	return &checksFailed{n, &acme.AuthorizationError{Errors: []error{&acme.Error{ProblemType: "urn:ietf:params:acme:error:" + kind, Detail: "internal detail"}}}}
}

// bench is a certs without network and with a clock that is moved by hand.
type bench struct {
	*certs
	news  news
	clock time.Time
	tries atomic.Int32
	fail  error
	hosts []string
}

func newBench(t *testing.T, hosts ...string) *bench {
	b := &bench{clock: time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC), hosts: hosts}
	known := make(chan struct{})
	close(known)
	b.certs = newCerts(Options{CertDir: t.TempDir(), OnCert: b.news.onCert}, certNeeds{
		name: func(h string) string {
			if slices.Contains(b.hosts, h) {
				return h
			}
			return ""
		},
		hosts: func() []string { return b.hosts }, open: func() bool { return true }, known: known,
	})
	b.lookup, b.now = found, func() time.Time { return b.clock }
	b.issue = func(_ context.Context, host string) ([]byte, error) {
		b.tries.Add(1)
		if b.fail != nil {
			return nil, b.fail
		}
		return pair(t, host, b.clock, b.clock.Add(life)), nil
	}
	t.Cleanup(b.stop)
	return b
}

// after moves the clock and lets the certificates be looked at once. It returns how many tries that caused.
func (b *bench) after(t *testing.T, d time.Duration) int {
	b.clock = b.clock.Add(d)
	was := b.tries.Load()
	b.round(t.Context())
	b.busy.Wait() // the news is told a moment after the certificate is there
	return int(b.tries.Load() - was)
}

func TestFailingHostsWaitLongerAndLonger(t *testing.T) {
	b := newBench(t, "a.example.com")
	b.fail = failure(2, "connection")
	b.after(t, 0)
	for i, wait := range []time.Duration{time.Minute, 15 * time.Minute, 2 * time.Hour, 24 * time.Hour, 24 * time.Hour} {
		if b.after(t, wait-time.Second) != 0 {
			t.Fatalf("failure %d: tried again too early", i+1)
		}
		for range 20 { // visitors do not cause more tries either
			if _, err := b.obtain(t.Context(), "a.example.com"); !errors.Is(err, errNotReached) {
				t.Fatalf("while waiting: %v", err)
			}
		}
		if b.after(t, time.Second) != 1 {
			t.Fatalf("failure %d: no new try after %v", i+1, wait)
		}
		if next := time.UnixMilli(b.list()[0].NextTry); !next.After(b.clock) {
			t.Errorf("failure %d: the next try is said to be at %v, now it is %v", i+1, next, b.clock)
		}
	}
	if got := b.news.String(); got != "a.example.com name_not_verified" {
		t.Errorf("the same problem must be told once: %s", got)
	}
	if l := b.list(); len(l) != 1 || l[0].Error.EN != errNotReached.Message.EN || l[0].ExpiresAt != 0 {
		t.Errorf("list: %+v", l)
	}
	b.fail = nil
	b.after(t, 24*time.Hour)
	if got := b.news.String(); got != "a.example.com name_not_verified, a.example.com ok" {
		t.Errorf("after the repair: %s", got)
	}
	if l := b.list(); !l[0].Error.IsZero() || l[0].NextTry != 0 || l[0].ExpiresAt != b.clock.Add(life).UnixMilli() {
		t.Errorf("list: %+v", l)
	}
}

// Let's Encrypt allows 5 failed checks per hour, gives one back every 12 minutes, and locks a name after
// 1152 failures in a row. Neither may happen, not even when apps crash and the owner keeps asking.
func TestLimitsOfTheAuthorityAreKept(t *testing.T) {
	b := newBench(t, "a.example.com")
	left, at, checks := 5.0, b.clock, 0
	b.fail = failure(2, "connection")
	quick := b.issue
	b.issue = func(ctx context.Context, host string) ([]byte, error) {
		left, at = min(5, left+b.clock.Sub(at).Minutes()/12)-2, b.clock
		if checks += 2; left < 0 {
			t.Errorf("try %d breaks the limit", checks/2)
		}
		return quick(ctx, host)
	}
	for range 3 * 60 { // three hours in which somebody presses "check" every minute
		b.retry("a.example.com")
		b.after(t, time.Minute)
	}
	if checks < 14 {
		t.Errorf("only %d checks: the owner waits longer than he must", checks)
	}
	checks = 0
	for range 90 * 24 { // three months in which nobody looks
		b.after(t, time.Hour)
	}
	if checks > 200 {
		t.Errorf("%d checks in three months", checks)
	}
}

func TestTheOwnerCanCutAWaitShort(t *testing.T) {
	b := newBench(t, "a.example.com")
	b.fail = failure(1, "connection")
	for range 4 { // now it would wait a day
		b.after(t, 24*time.Hour)
	}
	b.wakeUp() // what Apply does
	if b.after(t, 2*time.Hour) != 0 {
		t.Error("a crashing app must not cause tries")
	}
	b.retry("a.example.com")
	if b.after(t, 0) != 1 {
		t.Error("the owner still has to wait")
	}
	if got := b.news.String(); strings.Count(got, "name_not_verified") != 2 {
		t.Errorf("whoever asked gets an answer, even the same one: %s", got)
	}

	b.fail = &acme.Error{ProblemType: "urn:ietf:params:acme:error:rateLimited", StatusCode: 429, Header: map[string][]string{"Retry-After": {"1800"}}}
	b.after(t, 24*time.Hour)
	if l := b.list(); l[0].Error.EN != errNotReached.Message.EN {
		t.Errorf("the useful reason is gone: %+v", l)
	}
	b.retry("a.example.com")
	if b.after(t, 29*time.Minute) != 0 {
		t.Error("when the authority asks us to wait, nothing may shorten it")
	}
	if b.after(t, time.Minute) != 1 {
		t.Error("waited longer than the authority asked for")
	}
}

func TestUnknownNamesNeverReachTheAuthority(t *testing.T) {
	b := newBench(t, "a.example.com")
	b.lookup = func(context.Context, string) ([]string, error) {
		return nil, &net.DNSError{Err: "no such host", IsNotFound: true}
	}
	if b.after(t, 0) != 0 || b.news.String() != "a.example.com name_not_found" {
		t.Errorf("%d tries, told %s", b.tries.Load(), &b.news)
	}
	b.lookup = found // the owner created the name and pressed "check"
	b.retry("a.example.com")
	if b.after(t, 0) != 1 || !strings.HasSuffix(b.news.String(), "a.example.com ok") {
		t.Errorf("%d tries, told %s", b.tries.Load(), &b.news)
	}
	b.lookup = func(context.Context, string) ([]string, error) {
		return nil, &net.DNSError{Err: "timeout", IsTimeout: true}
	}
	b.hosts = append(b.hosts, "b.example.com")
	b.after(t, 0)
	if !strings.HasSuffix(b.news.String(), "b.example.com ok") {
		t.Errorf("a slow name server is no proof that a name is missing: %s", &b.news)
	}
}

func TestVisitorsShareOneTry(t *testing.T) {
	b := newBench(t, "a.example.com")
	release := make(chan struct{})
	quick := b.issue
	b.issue = func(ctx context.Context, h string) ([]byte, error) { <-release; return quick(ctx, h) }
	left, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := b.obtain(left, "a.example.com"); !errors.Is(err, context.Canceled) {
		t.Errorf("a visitor who left: %v", err)
	}
	var wg sync.WaitGroup
	var served atomic.Int32
	for range 10 {
		wg.Go(func() {
			if c, err := b.obtain(t.Context(), "a.example.com"); err == nil && c != nil {
				served.Add(1)
			}
		})
	}
	close(release)
	wg.Wait()
	b.busy.Wait()
	if served.Load() != 10 || b.tries.Load() != 1 || b.news.String() != "a.example.com ok" {
		t.Errorf("%d of 10 served after %d tries, told %s", served.Load(), b.tries.Load(), &b.news)
	}
}

func TestCertificatesAreRenewed(t *testing.T) {
	b := newBench(t, "a.example.com")
	b.after(t, 0)
	end := b.clock.Add(life)
	if b.after(t, 59*24*time.Hour) != 0 {
		t.Error("renewed too early")
	}
	b.fail = failure(2, "caa")
	if b.after(t, 25*time.Hour) != 1 { // also after a long sleep, because the clock on the wall decides
		t.Fatal("not renewed 30 days before the end")
	}
	if l := b.list(); !l[0].Error.IsZero() || b.news.String() != "a.example.com ok" {
		t.Errorf("there is still a lot of time: %+v, told %s", l, &b.news)
	}
	b.clock = end.Add(-14 * 24 * time.Hour)
	b.after(t, 0)
	b.after(t, 0)
	if l := b.list(); l[0].ExpiresAt != end.UnixMilli() || !strings.HasPrefix(l[0].Error.EN, errNotRenewed.Message.EN) || !strings.HasSuffix(l[0].Error.TR, errCAA.Message.TR) {
		t.Errorf("shortly before the end: %+v", l)
	}
	b.clock = end.Add(time.Second)
	b.after(t, 0)
	if b.usable("a.example.com") {
		t.Error("visitors are still sent to an ended certificate")
	}
	if _, err := b.obtain(t.Context(), "a.example.com"); err != nil {
		t.Errorf("a warning of the browser is better than no answer: %v", err)
	}
	b.fail = nil
	b.retry("a.example.com") // the owner repaired it and pressed "check"
	if b.after(t, 36*time.Minute) != 1 || !b.usable("a.example.com") {
		t.Error("not renewed after the repair")
	}
	if got := b.news.String(); got != "a.example.com ok, a.example.com certificate_not_renewed, a.example.com certificate_expired, a.example.com certificate_expired, a.example.com ok" {
		t.Errorf("told %s", got)
	}
}

func TestRemovedNamesAreForgotten(t *testing.T) {
	b := newBench(t, "a.example.com")
	b.after(t, 0)
	b.hosts = nil
	if b.after(t, 80*24*time.Hour) != 0 || len(b.state) != 0 || len(b.list()) != 0 {
		t.Error("a removed name is still renewed or remembered")
	}
	b.clock = b.clock.Add(20 * 24 * time.Hour) // now the old certificate has ended
	b.hosts, b.fail = []string{"a.example.com"}, failure(1, "connection")
	b.after(t, 0)
	if b.usable("a.example.com") || !strings.HasSuffix(b.news.String(), "a.example.com name_not_verified") {
		t.Errorf("an ended certificate counts as a good one: told %s", &b.news)
	}
}

func TestAWrongClockDoesNotWasteCertificates(t *testing.T) {
	b := newBench(t, "a.example.com", "b.example.com")
	b.issue = func(_ context.Context, host string) ([]byte, error) {
		b.tries.Add(1)
		if host == "a.example.com" { // our clock is behind
			return pair(t, host, b.clock.Add(3*time.Hour), b.clock.Add(life)), nil
		}
		return pair(t, host, b.clock.Add(-70*24*time.Hour), b.clock.Add(20*24*time.Hour)), nil // ahead: it looks old at once
	}
	b.after(t, 0)
	if !b.usable("a.example.com") || !b.usable("b.example.com") {
		t.Error("a new certificate was thrown away")
	}
	if b.after(t, time.Hour) != 0 {
		t.Error("ordered again at once")
	}
	if b.files.cert("a.example.com", b.clock) == nil {
		t.Error("lost after a restart")
	}
	b.fail = nil
	b.clock = b.clock.Add(-365 * 24 * time.Hour) // corrected
	b.hosts = append(b.hosts, "c.example.com")
	b.state["c.example.com"] = &certState{cause: errNoCert, last: b.clock.Add(time.Hour), next: b.clock.Add(24 * time.Hour)}
	if b.after(t, 0) != 1 {
		t.Error("a wait from a wrong clock still counts")
	}
}

func TestAFullDiskDoesNotLoseCertificates(t *testing.T) {
	b := newBench(t, "a.example.com")
	dir := b.files
	file := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	b.files = certFiles(filepath.Join(file, "certs")) // cannot be created
	b.after(t, 0)
	if _, err := b.obtain(t.Context(), "a.example.com"); err != nil || b.news.String() != "a.example.com certificate_not_saved" {
		t.Errorf("%v, told %s", err, &b.news)
	}
	if b.after(t, time.Hour) != 0 {
		t.Error("another one was ordered")
	}
	b.files = dir
	b.after(t, 0)
	if b.files.cert("a.example.com", b.clock) == nil || !b.list()[0].Error.IsZero() || !strings.HasSuffix(b.news.String(), "a.example.com ok") {
		t.Errorf("not saved when the disk has room again, told %s", &b.news)
	}
}

func TestDamagedFilesAreReplaced(t *testing.T) {
	b := newBench(t, "a.example.com")
	key, err := b.files.account(accountFile)
	if err != nil {
		t.Fatal(err)
	}
	if again, err := b.files.account(accountFile); err != nil || !again.Equal(key) {
		t.Fatalf("the account key is not kept: %v", err)
	}
	good := pair(t, "other.example.com", b.clock, b.clock.Add(life))
	for name, data := range map[string][]byte{accountFile: nil, "a.example.com": good[:len(good)/2]} {
		if err := os.WriteFile(b.files.path(name), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if again, err := b.files.account(accountFile); err != nil || again.Equal(key) {
		t.Errorf("a damaged account key: %v", err)
	}
	if b.after(t, 0) != 1 || b.files.cert("a.example.com", b.clock) == nil {
		t.Error("a damaged certificate was not replaced")
	}
	for _, name := range []string{accountFile, "a.example.com"} {
		if _, err := os.Stat(b.files.path(name) + ".damaged"); err != nil {
			t.Error(err)
		}
	}
	if err := os.WriteFile(b.files.path("a.example.com"), good, 0o600); err != nil {
		t.Fatal(err)
	}
	if b.files.cert("a.example.com", b.clock) != nil {
		t.Error("the certificate of another name was accepted")
	}
}

// Some companies publish a record only after many minutes. The other names do not wait for that.
func TestASlowRecordHoldsUpNobody(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBench(t, "*.slow.example.com", "a.example.com")
		b.byDNS = func(host string) bool { return host == "*.slow.example.com" }
		quick := b.issue
		b.issue = func(ctx context.Context, host string) ([]byte, error) {
			if !b.byDNS(host) {
				return quick(ctx, host)
			}
			b.tries.Add(1)
			select {
			case <-time.After(20 * time.Minute):
				return quick(ctx, host)
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		begin := time.Now()
		b.round(t.Context())
		if b.files.cert("a.example.com", b.clock) == nil || time.Since(begin) > 6*time.Minute {
			t.Error("the other name waited", time.Since(begin))
		}
		begin = time.Now()
		if b.round(t.Context()); time.Since(begin) != 0 || b.tries.Load() != 2 {
			t.Error("the next round waits for it again", time.Since(begin), b.tries.Load())
		}
		b.busy.Wait()
		if b.files.cert("*.slow.example.com", b.clock) == nil {
			t.Error("the slow one was given up", b.news.String())
		}
	})
}

func TestStoppingIsNoFailure(t *testing.T) {
	b := newBench(t, "a.example.com")
	b.issue = func(ctx context.Context, _ string) ([]byte, error) { <-ctx.Done(); return nil, ctx.Err() }
	done := make(chan struct{})
	go func() { b.round(t.Context()); close(done) }()
	eventually(t, "the try", func() bool {
		b.mu.Lock()
		defer b.mu.Unlock()
		return b.state["a.example.com"] != nil && b.state["a.example.com"].running != nil
	})
	b.stop()
	<-done
	if got := b.news.String(); got != "" {
		t.Errorf("told %s", got)
	}
	if _, err := b.obtain(t.Context(), "a.example.com"); err == nil {
		t.Error("a try after the end")
	}
}

func TestCertificateProblemsAreExplained(t *testing.T) {
	answer := func(kind, detail string) error {
		return fmt.Errorf("order: %w", &acme.Error{ProblemType: "urn:ietf:params:acme:error:" + kind, Detail: detail})
	}
	const paused = "Your account is temporarily prevented from requesting certificates for a.example.com and possibly others. Please visit: https://portal.example/unpause?jwt=a.b.c"
	for _, c := range []struct {
		err  error
		code string
	}{
		{answer("rateLimited", "too many"), "too_many_certificates"},
		{answer("rateLimited", paused), "name_paused"},
		{answer("rejectedIdentifier", ""), "name_refused"},
		{answer("caa", ""), "caa_forbids"},
		{answer("serverInternal", ""), "no_certificate"},
		{&acme.OrderError{Problem: &acme.Error{ProblemType: "urn:ietf:params:acme:error:caa"}}, "caa_forbids"},
		{&acme.OrderError{}, "no_certificate"},
		{failure(1, "caa"), "caa_forbids"},
		{failure(1, "dns"), "name_not_resolved"},
		{failure(1, "unauthorized"), "name_not_verified"},
		{&url.Error{Op: "Get", URL: "https://ca.example/dir", Err: io.EOF}, "authority_unreachable"},
		{&url.Error{Op: "Get", URL: "https://ca.example/dir", Err: x509.CertificateInvalidError{Reason: x509.Expired}}, "wrong_clock"},
		{&os.PathError{Op: "open", Path: "x", Err: syscall.ENOSPC}, "certificate_folder"},
		{&os.LinkError{Op: "rename", Old: "x", New: "y", Err: syscall.EACCES}, "certificate_folder"},
		{errors.New("something else"), "no_certificate"},
		{errNoName.With(io.EOF), "name_not_found"},
	} {
		got, wait := explainCert(c.err)
		if got.Code != c.code || got.Err == nil {
			t.Errorf("%v: %v, want %s", c.err, got, c.code)
		}
		if (c.code == "too_many_certificates") != (wait > 0) {
			t.Errorf("%s: wait %v", c.code, wait)
		}
		if m := got.Message; m.EN == "" || m.TR == "" || m.EN == m.TR || strings.Contains(m.EN+m.TR, "%!") || strings.Contains(m.EN, "internal detail") {
			t.Errorf("%s: %+v", c.code, m)
		}
	}
	if e, _ := explainCert(answer("rateLimited", paused)); !strings.HasSuffix(e.Message.EN, "https://portal.example/unpause?jwt=a.b.c") {
		t.Errorf("the page to unlock the name is missing: %s", e.Message.EN)
	}
	for _, e := range []*core.Error{errNotSaved, because(errExpired, nil), because(errNotRenewed, errDNS)} {
		if e.Message.EN == "" || e.Message.TR == "" || e.Message.EN == e.Message.TR {
			t.Errorf("%s is not complete", e.Code)
		}
	}
}

// A panel that starts again and again must not use up what the authority allows.
func TestTheAuthorityIsLeftAloneAfterARestart(t *testing.T) {
	b := newBench(t, "a.example.com", "b.example.com")
	b.fail = failure(5, "connection")
	b.after(t, 0)
	next := newBench(t, "a.example.com", "b.example.com")
	next.files, next.pauses = b.files, b.files.pauses()
	if n := next.after(t, time.Minute); n != 0 {
		t.Fatalf("%d tries right after the restart", n)
	}
	if _, err := next.obtain(t.Context(), "a.example.com"); !errors.Is(err, errNotReached) {
		t.Errorf("the owner has to read what to repair: %v", err)
	}
	if l := next.list(); l[0].Error.TR != errNotReached.Message.TR {
		t.Errorf("%+v", l)
	}
	if n := next.after(t, forgivenIn*perTry); n != 2 {
		t.Errorf("%d tries when the authority has forgiven enough", n)
	}

	wrong := newBench(t, "a.example.com")
	wrong.fail = failure(2, "connection")
	wrong.pauses["a.example.com"] = pause{Asked: wrong.clock.AddDate(9, 0, 0)}
	wrong.after(t, 0)
	wrong.retry("a.example.com")
	if n := wrong.after(t, time.Hour); n != 1 {
		t.Errorf("%d tries: a wait from a clock that was wrong still counts", n)
	}
}
