package auth

import (
	"errors"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/boracomet/gocker/internal/core"
)

// The SHA-1 vectors of RFC 6238, appendix B, shortened to 6 digits.
func TestTOTPVectors(t *testing.T) {
	key := []byte("12345678901234567890")
	for at, want := range map[int64]string{59: "287082", 1111111109: "081804", 1111111111: "050471", 1234567890: "005924", 2000000000: "279037", 20000000000: "353130"} {
		if got := totpAt(key, at/totpPeriod); got != want {
			t.Errorf("at %d: %s, want %s", at, got, want)
		}
	}
}

func TestMatchTOTPWindow(t *testing.T) {
	secret := totpEncoding.EncodeToString([]byte("12345678901234567890"))
	now := time.Unix(1234567890, 0)
	step := now.Unix() / totpPeriod
	key := []byte("12345678901234567890")
	for off, want := range map[int64]bool{-2: false, -1: true, 0: true, 1: true, 2: false} {
		got, ok := matchTOTP(secret, totpAt(key, step+off), now)
		if ok != want || ok && got != step+off {
			t.Errorf("offset %d: %d %v", off, got, ok)
		}
	}
	if _, ok := matchTOTP("", totpAt(nil, step), now); ok {
		t.Error("an empty secret matched")
	}
}

func TestLimiterGrowsForgetsAndStaysSmall(t *testing.T) {
	clock := &fakeClock{t: time.Unix(1e9, 0)}
	l := newLimiter(clock.now)
	r := rule{"x", 3, time.Second, 5 * time.Second, time.Minute}
	for i := range 3 {
		if w := l.take(r, "a"); w != 0 {
			t.Fatalf("attempt %d waits %v", i, w)
		}
	}
	for _, want := range []time.Duration{1, 2, 4, 5, 5} {
		want *= time.Second
		if w := l.take(r, "a"); w != want {
			t.Fatalf("wait %v, want %v", w, want)
		}
		clock.add(want)
		if w := l.take(r, "a"); w != 0 {
			t.Fatalf("still waiting %v", w)
		}
	}
	if l.take(r, "b") != 0 || l.take(rule{"y", 1, time.Second, time.Second, time.Minute}, "a") != 0 {
		t.Error("another person or another rule was held back")
	}
	clock.add(2 * time.Minute)
	if l.take(r, "a") != 0 || l.take(r, "a") != 0 {
		t.Error("old attempts were not forgotten")
	}
	for range 3 {
		l.take(r, "held")
	}
	for i := range 3 * maxBuckets {
		l.take(r, strconv.Itoa(i))
	}
	if len(l.m) > maxBuckets {
		t.Errorf("%d counters kept", len(l.m))
	}
	if l.take(r, "held") == 0 {
		t.Error("a flood of other keys freed somebody who has to wait")
	}
}

func TestLimiterCountsParallelAttempts(t *testing.T) {
	l := newLimiter(time.Now)
	r := rule{"x", 5, time.Hour, time.Hour, 2 * time.Hour}
	var wg sync.WaitGroup
	var mu sync.Mutex
	through := 0
	for range 40 {
		wg.Go(func() {
			if l.take(r, "a") == 0 {
				mu.Lock()
				through++
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	if through != 5 {
		t.Errorf("%d attempts got through, want 5", through)
	}
}

func TestTicket(t *testing.T) {
	clock := &fakeClock{t: time.Unix(1e9, 0)}
	b := newTicketBox(clock.now)
	raw := b.issue(forSignIn, person{id: "u", changedAt: 7})
	for i := range ticketTries {
		if tk, ok := b.use(forSignIn, raw); !ok || tk.userID != "u" || tk.changedAt != 7 {
			t.Fatalf("try %d refused", i)
		}
	}
	if _, ok := b.use(forSignIn, raw); ok {
		t.Error("a sixth try was allowed")
	}
	raw = b.issue(forSignIn, person{id: "u", changedAt: 7})
	clock.add(ticketLife)
	if _, ok := b.use(forSignIn, raw); ok {
		t.Error("an expired ticket worked")
	}
	for range maxTickets + 10 {
		raw = b.issue(forSignIn, person{id: "u", changedAt: 7})
	}
	if len(b.m) > maxTickets {
		t.Errorf("%d tickets kept", len(b.m))
	}
	if !b.redeem(raw) || b.redeem(raw) {
		t.Error("a ticket must be redeemed exactly once")
	}
}

func TestNetwork(t *testing.T) {
	for in, want := range map[string]string{"192.0.2.7": "192.0.2.7", "::ffff:192.0.2.7": "192.0.2.7", "2001:db8:1:2:3::9": "2001:db8:1:2::/64", "": ""} {
		if got := network(in); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
}

func TestDeviceName(t *testing.T) {
	for ua, want := range map[string]string{
		"Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/18.1 Safari/605.1.15":                   "Safari · macOS",
		"Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/130.0.0.0 Safari/537.36 Edg/130.0.0.0":           "Edge · Windows",
		"Mozilla/5.0 (X11; FreeBSD amd64; rv:130.0) Gecko/20100101 Firefox/130.0":                                                                 "Firefox · FreeBSD",
		"Mozilla/5.0 (Linux; Android 14) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/130.0.0.0 Mobile Safari/537.36":                            "Chrome · Android",
		"Mozilla/5.0 (iPhone; CPU iPhone OS 18_0 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/18.0 Mobile/15E148 Safari/604.1": "Safari · iOS",
		"curl/8.7.1":                "curl",
		"<b>x</b>":                  "?",
		"":                          "?",
		"kube-probe/1.2 (+http://)": "kube-probe",
	} {
		if got := deviceName(ua); got != want {
			t.Errorf("%s: %q, want %q", ua, got, want)
		}
	}
}

func TestValidate(t *testing.T) {
	for in, want := range map[string]string{" Ayse@Example.COM ": "ayse@example.com", "a@localhost": "a@localhost", "a b@example.com": "", "a@b@c": "", "ayşe@example.com": "", "a@example.com\r\nBcc: x@y.z": "", strings.Repeat("a", 65) + "@example.com": "", "@example.com": ""} {
		if got, err := validEmail(in); got != want || (err == nil) != (want != "") {
			t.Errorf("%q: %q %v", in, got, err)
		}
	}
	for in, ok := range map[string]bool{
		"Ayşe Işık": true, " ": false, "a\nb": false, "a\u202eb": false, strings.Repeat("ş", 80): true, strings.Repeat("a", 81): false,
		// Nobody sees these, so a name could be empty or look exactly like another one.
		"\u200b": false, "\u200e\u200f": false, "Developers\u200b": false, "Dev\u00adelopers": false, "\ufeffDevelopers": false, "Developers\u2060": false, "\u061cDevelopers": false, "\u3164": false,
		// U+200D joins the parts of one emoji and is as invisible as the others everywhere else.
		"Dev 👩\u200d💻": true, "Dev 👩🏽\u200d💻": true, "❤\ufe0f\u200d🔥": true, "\u200d": false, "Developers\u200d": false, "Dev\u200delopers": false, "👩\u200d": false,
	} {
		if _, err := validName(in); (err == nil) != ok {
			t.Errorf("name %q: %v", in, err)
		}
	}
	var e *core.Error
	if _, err := validName("Ayşe\u200b"); !errors.As(err, &e) || e.Code != "bad_name" || e.Field != "name" || !strings.Contains(e.Message.EN, "cannot be seen") || e.Message.TR == "" {
		t.Errorf("the message does not say what is wrong with a name that looks right: %v", err)
	}
}

func TestEveryCapabilityIsExplained(t *testing.T) {
	risky := map[core.Cap]bool{core.CapHostRun: true, core.CapUsersManage: true, core.CapBackups: true, core.CapSettings: true, core.CapNetwork: true, core.CapServers: true}
	if len(capOptions) != len(core.AllCaps) {
		t.Fatalf("%d explained, %d exist", len(capOptions), len(core.AllCaps))
	}
	for i, o := range capOptions {
		if o.ID != core.AllCaps[i] || o.Name.EN == "" || o.Name.TR == "" || o.Help.EN == "" || o.Help.TR == "" || o.Risky != risky[o.ID] {
			t.Errorf("%+v", o)
		}
	}
}
