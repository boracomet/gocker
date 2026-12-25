package proxy

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"math/rand/v2"
	"net"
	"net/http"
	"net/http/httputil"
	"net/netip"
	"slices"
	"strconv"
	"strings"

	"github.com/boracomet/gocker/internal/core"
)

// While two versions of an app run side by side, every visitor gets one of them and keeps it, so that a page and its
// parts always belong together. What he asked for himself with the link counts first, then his address, then chance.

const (
	trialCookie = "gocker_version"
	trialParam  = "gocker-try" // ?gocker-try=KEY leads to the second version, ?gocker-try=off back to the live one
	trialOff    = "off"
	trialDays   = 30
)

// trial is the second version of an app. The cookies only fit the key of this trial, those of an earlier one mean nothing.
type trial struct {
	*app
	key     string
	percent int
	from    []netip.Prefix

	guest string // the cookie of somebody who used the link; nobody else can know it
	leave string // the cookie of somebody who left with the link
	tail  string // ends the cookies of all others, after their number
}

func newTrial(second *app, t *core.Trial) *trial {
	x := &trial{app: second, key: t.Key, percent: t.Percent, from: t.From}
	mark := func(what string) string { return "." + hex.EncodeToString(x.hash(what)[:16]) }
	x.guest, x.tail = "in"+mark("guest"), mark("visitor")
	x.leave = "out" + x.tail
	return x
}

func (t *trial) hash(what string) []byte {
	h := hmac.New(sha256.New, []byte(t.key))
	h.Write([]byte(what))
	return h.Sum(nil)
}

// choose tells whether a visitor gets the second version, and the cookie to remember that by, "" when there is no need.
func (t *trial) choose(r *http.Request, v visitor, home netip.Addr) (second bool, remember string) {
	number := -1
	for _, c := range r.CookiesNamed(trialCookie) {
		switch {
		case hmac.Equal([]byte(c.Value), []byte(t.guest)):
			return true, ""
		case c.Value == t.leave:
			return false, ""
		}
		if n, ok := strings.CutSuffix(c.Value, t.tail); ok {
			if n, err := strconv.Atoi(n); err == nil && 0 <= n && n < 100 {
				number = n
			}
		}
	}
	if v.addr.IsValid() && slices.ContainsFunc(t.from, func(p netip.Prefix) bool { return p.Contains(v.addr.WithZone("")) }) {
		return true, ""
	}
	if t.percent <= 0 {
		return false, ""
	}
	if number < 0 {
		// Everybody has a number from 0 to 99, so a higher percentage adds people and moves nobody back. It comes from the
		// address and the browser: programs that keep no cookies, and the parts of the first page, get the same one again.
		number = rand.IntN(100)
		if home.IsValid() {
			number = int(binary.BigEndian.Uint32(t.hash("number\n"+home.String()+"\n"+r.UserAgent())) % 100)
		}
		// Only pages carry the cookie. Caches between here and the visitor would not keep pictures that set one.
		if strings.Contains(r.Header.Get("Accept"), "text/html") {
			remember = strconv.Itoa(number) + t.tail
		}
	}
	return number < t.percent, remember
}

// invited recognises the link. rest is the query without it.
func (t *trial) invited(r *http.Request) (remember, rest string, ok bool) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead || !strings.Contains(r.URL.RawQuery, trialParam+"=") {
		return "", "", false
	}
	parts := slices.DeleteFunc(strings.Split(r.URL.RawQuery, "&"), func(p string) bool {
		word, found := strings.CutPrefix(p, trialParam+"=")
		switch {
		case !found:
			return false
		case hmac.Equal([]byte(word), []byte(t.key)):
			remember = t.guest
		case word == trialOff:
			remember = t.leave
		default:
			return false // a wrong key, maybe of an earlier trial, changes nothing
		}
		return true
	})
	return remember, strings.Join(parts, "&"), remember != ""
}

type remembered struct{} // the *http.Cookie an answer should carry

// side picks the version of an app that answers a request. It returns nil when the visitor was sent on instead.
func (p *Proxy) side(w http.ResponseWriter, r *http.Request, live *app) (*app, *http.Request) {
	t, v := live.trial, p.visitor(r)
	cookie := func(value string) *http.Cookie {
		return &http.Cookie{Name: trialCookie, Value: value, Path: live.folder(), MaxAge: trialDays * 24 * 3600, HttpOnly: true, Secure: v.secure, SameSite: http.SameSiteLaxMode}
	}
	if remember, rest, ok := t.invited(r); ok {
		// The key goes out of the address at once, so that neither the app nor the next site gets to see it.
		u := "http://"
		if v.secure {
			u = "https://"
		}
		u += r.Host + r.URL.EscapedPath() // with the host: a path may begin with two slashes
		if rest != "" {
			u += "?" + rest
		}
		http.SetCookie(w, cookie(remember))
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Clear-Site-Data", `"cache"`) // pages of the other version
		http.Redirect(w, r, u, http.StatusSeeOther)
		return nil, r
	}
	second, remember := t.choose(r, v, p.home(v.addr))
	if remember != "" {
		r = r.WithContext(context.WithValue(r.Context(), remembered{}, cookie(remember)))
	}
	if second {
		return t.app, r
	}
	return live, r
}

// spare notes that the live version had to answer for the second one.
type spare struct{ used bool }

type spareKey struct{} // the *spare of a request

// instead asks the live version when the second one gives no answer: whoever got the new version by chance must not
// notice that it crashed. Nothing is done twice, only what surely never arrived or merely reads is asked again.
type instead struct {
	http.RoundTripper
	live string
}

func (t instead) RoundTrip(r *http.Request) (*http.Response, error) {
	res, err := t.RoundTripper.RoundTrip(r)
	if err == nil || r.Context().Err() != nil {
		return res, err
	}
	if _, streams := r.Body.(*upload); streams {
		return nil, err // it is closed by now
	}
	var op *net.OpError
	arrived := !errors.As(err, &op) || op.Op != "dial"
	if arrived && (r.Method != http.MethodGet && r.Method != http.MethodHead || r.ContentLength != 0) {
		return nil, err
	}
	if s, ok := r.Context().Value(spareKey{}).(*spare); ok {
		s.used = true
	}
	again := r.Clone(r.Context())
	again.URL.Host = t.live
	return t.RoundTripper.RoundTrip(again)
}

// remembers lets the answers of an app carry the cookie. It is added to the answer itself: what is set on the writer
// before gets lost when an app sends hints ahead of its answer.
func remembers(f *httputil.ReverseProxy) {
	next := f.ModifyResponse
	f.ModifyResponse = func(r *http.Response) error {
		if c, ok := r.Request.Context().Value(remembered{}).(*http.Cookie); ok {
			r.Header.Add("Set-Cookie", c.String())
		}
		if next != nil {
			return next(r)
		}
		return nil
	}
}
