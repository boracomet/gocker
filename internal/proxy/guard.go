package proxy

import (
	"crypto/hmac"
	"io"
	"net/http"
	"net/netip"
	"net/url"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/boracomet/gocker/internal/core"
)

const (
	passCookie = "gocker_pass"
	passParam  = "gocker-enter" // marks the address the password is sent to, so that it never reaches the app
	passField  = "password"
	passTime   = 30 * 24 * time.Hour
	ownTime    = 2 * time.Minute

	// Wrong passwords: this many at once, afterwards one per minute.
	wrongTries = 10
	wrongSpan  = wrongTries * time.Minute

	maxPassForm = 4 << 10
)

// refuses keeps out whoever may not open an app. It returns true when it has answered the request itself.
func (p *Proxy) refuses(w *answer, r *http.Request, to *app) bool {
	g := to.guard
	if g == nil || g.Empty() || p.ownCheck(r, to.id) {
		return false
	}
	v := p.visitor(r)
	home := p.home(v.addr)
	if core.Within(g.Blocked, v.addr) {
		showPage(w, r, pageKeptOut(v.addr))
		return true
	}
	if g.PerMinute > 0 && home.IsValid() && !p.visits.take(caller{app: to.id, from: home}, g.PerMinute, time.Minute) {
		showPage(w, r, pageTooFast())
		return true
	}
	entering := r.Method == http.MethodPost && strings.Contains(r.URL.RawQuery, passParam+"=")
	coming := g.People != nil && r.URL.Path == to.back()
	if isOpen(g.Open, to.inner(r.URL)) && !entering && !coming {
		return false
	}
	inside := core.Within(g.From, v.addr)
	if len(g.From) > 0 && !inside && (!g.Asks() || g.Both) {
		showPage(w, r, pageKeptOut(v.addr))
		return true
	}
	if g.Lock != nil && (entering || g.Both || !inside) && !p.knows(w, r, to, v, home, entering) {
		return true
	}
	if g.People != nil && (coming || g.Both || !inside) && !p.signedIn(w, r, to, v, home, coming) {
		return true
	}
	w.private = g.Asks() || len(g.From) > 0
	return false
}

// knows tells whether a visitor has shown the password. If not, it asks for it, or reads the answer to that.
func (p *Proxy) knows(w *answer, r *http.Request, to *app, v visitor, home netip.Addr, entering bool) bool {
	lock := to.guard.Lock
	if !entering && passes(r, *lock, "pass", to.id) {
		return true
	}
	word, given := "", entering
	if !entering && r.Header.Get("Sec-Fetch-Mode") == "" { // a browser sends what the app itself asked for
		_, word, given = r.BasicAuth()
	}
	if !given {
		askPassword(w, r, core.Text{})
		return false
	}
	who, tries := caller{app: to.id, from: home, wrong: true}, wrongTries
	if !home.IsValid() {
		tries *= 10 // many people at once, for example behind a web server that does not tell who they are
	}
	if p.visits.full(who, tries, wrongSpan) { // also the right one: otherwise trying on would pay off
		w.wrong = true
		showPage(w, r, pageTooManyTries())
		return false
	}
	if entering {
		word = p.readPassword(w, r)
	}
	if !lock.Fits(word) {
		p.visits.take(who, tries, wrongSpan)
		w.wrong = true
		askPassword(w, r, core.T("This password is not right.", "Bu parola doğru değil."))
		return false
	}
	if !entering {
		r.Header.Del("Authorization") // it was meant for us
		return true
	}
	http.SetCookie(w, &http.Cookie{Name: passCookie, Value: newPass(*lock, "pass", to.id, passTime), Path: to.folder(), MaxAge: int(passTime / time.Second), HttpOnly: true, Secure: v.secure, SameSite: http.SameSiteLaxMode})
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Location", backTo(r, v))
	w.WriteHeader(http.StatusSeeOther)
	return false
}

// readPassword reads the form. A visitor who sends it slowly or sends more than a password gets nowhere.
func (p *Proxy) readPassword(w *answer, r *http.Request) string {
	_ = w.ctl.SetReadDeadline(time.Now().Add(p.stall))
	raw, err := io.ReadAll(io.LimitReader(r.Body, maxPassForm))
	_ = w.ctl.SetReadDeadline(time.Time{})
	if err != nil {
		return ""
	}
	form, err := url.ParseQuery(string(raw))
	if err != nil {
		return ""
	}
	return form.Get(passField)
}

// backTo is the page the visitor wanted to see. The host is in it because a path may begin with two slashes.
func backTo(r *http.Request, v visitor) string {
	u := hostURL(r, v) + r.URL.EscapedPath()
	if rest := withoutPassParam(r.URL.RawQuery); rest != "" {
		u += "?" + rest
	}
	return u
}

func withoutPassParam(query string) string {
	var kept []string
	for _, part := range strings.Split(query, "&") {
		if part != "" && !strings.HasPrefix(part, passParam+"=") {
			kept = append(kept, part)
		}
	}
	return strings.Join(kept, "&")
}

// newPass is a proof that somebody may enter one app for some time.
func newPass(l core.Lock, kind, appID string, life time.Duration) string {
	until := strconv.FormatInt(time.Now().Add(life).Unix(), 10)
	return until + "." + l.Sign(kind, appID+"\n"+until)
}

func passes(r *http.Request, l core.Lock, kind, appID string) bool {
	if l.Key == "" { // it could not be read, and everybody knows how an empty key signs
		return false
	}
	for _, c := range r.CookiesNamed(passCookie) {
		until, sign, _ := strings.Cut(c.Value, ".")
		if n, err := strconv.ParseInt(until, 10, 64); err != nil || time.Now().Unix() >= n {
			continue
		}
		if same(sign, l.Sign(kind, appID+"\n"+until)) {
			return true
		}
	}
	return false
}

func same(a, b string) bool { return hmac.Equal([]byte(a), []byte(b)) }

// OwnPass lets Gocker look for itself whether a site works that is not open to everybody, closed for work or may sleep. It is nil for all other names.
func (p *Proxy) OwnPass(host, path string) *http.Cookie {
	to := p.place(cleanHost(host)).at(path)
	if to == nil || to.redirect != nil {
		return nil
	}
	if g, n := to.app.guard, to.app.notice; to.app.doze == nil && (g == nil || g.Empty()) && (n == nil || !n.On) {
		return nil
	}
	return &http.Cookie{Name: passCookie, Value: newPass(p.own, "own", to.app.id, ownTime)}
}

func (p *Proxy) ownCheck(r *http.Request, appID string) bool {
	return (r.Method == http.MethodGet || r.Method == http.MethodHead) && passes(r, p.own, "own", appID)
}

// isOpen tells whether everybody may open a page. An address that an app could read in another way than we do, such
// as /hooks/../admin, is never open.
func isOpen(open []string, u *url.URL) bool {
	if len(open) == 0 || u.RawPath != "" || strings.ContainsAny(u.Path, "\\;") || path.Clean(u.Path) != strings.TrimSuffix(u.Path, "/") && u.Path != "/" {
		return false
	}
	for _, o := range open {
		if folder, ok := strings.CutSuffix(o, "*"); ok && strings.HasPrefix(u.Path, folder) || u.Path == o {
			return true
		}
	}
	return false
}

// keepPrivate asks browsers to keep an answer for this visitor alone, and shared caches such as Cloudflare's not at all.
func keepPrivate(h http.Header) {
	kept := []string{"private"}
	for _, part := range strings.Split(strings.Join(h.Values("Cache-Control"), ","), ",") {
		part = strings.TrimSpace(part)
		switch name, _, _ := strings.Cut(strings.ToLower(part), "="); name {
		case "", "public", "private", "s-maxage", "proxy-revalidate":
		default:
			kept = append(kept, part)
		}
	}
	h.Set("Cache-Control", strings.Join(kept, ", "))
	for _, k := range []string{"Cdn-Cache-Control", "Cloudflare-Cdn-Cache-Control", "Surrogate-Control"} {
		h.Del(k)
	}
}

// passForm is what the page needs to ask for a password.
type passForm struct {
	Action string
	Field  string
	Max    int
	wrong  core.Text
}

func askPassword(w *answer, r *http.Request, wrong core.Text) {
	action := "?" + passParam + "=1"
	if rest := withoutPassParam(r.URL.RawQuery); rest != "" {
		action = "?" + rest + "&" + passParam + "=1"
	}
	if r.Header.Get("Sec-Fetch-Mode") == "" && !strings.Contains(r.Header.Get("Accept"), "text/html") {
		w.Header().Set("WWW-Authenticate", `Basic realm="Gocker", charset="UTF-8"`) // tells programs how; a browser would open a window of its own
	}
	showPage(w, r, page{status: http.StatusUnauthorized, form: &passForm{Action: action, Field: passField, Max: 72, wrong: wrong},
		title: core.T("This site asks for a password", "Bu site parola istiyor"),
		what:  core.T("Its owner opens it only to people who know the password.", "Sahibi bu siteyi yalnızca parolayı bilenlere açıyor."),
		todo:  core.T("If you do not have it, ask the owner of the site.", "Parolayı bilmiyorsanız sitenin sahibine sorun."),
	})
}

func pageKeptOut(from netip.Addr) page {
	p := page{status: http.StatusForbidden,
		title: core.T("This site is not open to you", "Bu site size açık değil"),
		what:  core.T("Its owner decides from which internet addresses it can be opened.", "Hangi internet adreslerinden açılabileceğine sitenin sahibi karar veriyor."),
		todo:  core.T("If you should be able to open it, ask the owner of the site.", "Açabilmeniz gerekiyorsa sitenin sahibine başvurun."),
	}
	if from.IsValid() {
		p.todo = core.Tf("If you should be able to open it, tell the owner of the site your address: %s", "Açabilmeniz gerekiyorsa sitenin sahibine adresinizi bildirin: %s", from.String())
	}
	return p
}

func pageTooFast() page {
	return page{status: http.StatusTooManyRequests, again: true,
		title: core.T("Too many requests from your address", "Adresinizden çok fazla istek geldi"),
		what:  core.T("This site answers each visitor only a certain number of times per minute.", "Bu site her ziyaretçiye dakikada yalnızca belirli sayıda yanıt verir."),
		todo:  core.T("Wait a minute and try again.", "Bir dakika bekleyip tekrar deneyin."),
	}
}

func pageTooManyTries() page {
	return page{status: http.StatusTooManyRequests,
		title: core.T("Too many wrong passwords", "Çok fazla yanlış parola"),
		what:  core.T("For safety, no password is accepted from your address at the moment, not even the right one.", "Güvenlik için şu anda adresinizden hiçbir parola kabul edilmiyor, doğrusu bile."),
		todo:  core.T("Wait a minute and try again.", "Bir dakika bekleyip tekrar deneyin."),
	}
}
