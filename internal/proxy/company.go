package proxy

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"time"

	"github.com/boracomet/gocker/internal/core"
)

// Visitors who open an app with their account at the provider of the company. They are sent there, come back to an
// address on the name of the app, and get a pass for this app alone.

const (
	backPath     = core.CompanyBack
	wayCookie    = "gocker_way_" // and the beginning of the state: people open several pages at once
	wayTime      = 10 * time.Minute
	memberCookie = "gocker_member"
	memberTime   = 12 * time.Hour // a working day: afterwards the provider has to say again that they still belong there
	maxBack      = 1500           // of the address they wanted to see: browsers drop a cookie that is too big
)

type memberKey struct{}

// member is what a pass says about its owner, and what the app gets to know.
type member struct {
	ID    string `json:"i"`
	Email string `json:"e,omitempty"`
}

// signedIn tells whether a visitor has shown an account that is on the list. If not, it sends him to the provider, or
// reads what he brings back from there.
func (p *Proxy) signedIn(w *answer, r *http.Request, to *app, v visitor, home netip.Addr, coming bool) bool {
	people := to.guard.People
	m, known := readMember(r, people, to.id)
	switch {
	case coming && known: // the same answer once more, for example with the back button
		sendTo(w, r, v, to.folder())
	case coming:
		p.comesBack(w, r, to, v, home)
	case known:
		*r = *r.WithContext(context.WithValue(r.Context(), memberKey{}, m))
		return true
	case !opensPage(r):
		showPage(w, r, page{status: http.StatusUnauthorized, again: r.Method == http.MethodPost,
			title: core.T("Please sign in again", "Lütfen yeniden giriş yapın"),
			what:  core.T("This site opens only for people who are signed in, and your sign-in has ended.", "Bu site yalnızca giriş yapmış kişilere açılır ve girişinizin süresi doldu."),
			todo:  core.T("Open the site again in a new window. What you just sent did not arrive.", "Siteyi yeni bir pencerede yeniden açın. Az önce gönderdiğiniz bilgi ulaşmadı."),
		})
	default:
		p.sendOff(w, r, to, v)
	}
	return false
}

// opensPage tells that a person opens a page. A script of the page could not follow to the provider.
func opensPage(r *http.Request) bool {
	mode := r.Header.Get("Sec-Fetch-Mode")
	return (r.Method == http.MethodGet || r.Method == http.MethodHead) && (mode == "navigate" || mode == "" && strings.Contains(r.Header.Get("Accept"), "text/html"))
}

func (p *Proxy) sendOff(w *answer, r *http.Request, to *app, v visitor) {
	if p.o.Company == nil {
		showPage(w, r, pageNoCompany())
		return
	}
	want := r.URL.EscapedPath()
	if r.URL.RawQuery != "" {
		want += "?" + r.URL.RawQuery
	}
	if len(want) > maxBack {
		want = to.folder()
	}
	url, state, trip, err := p.o.Company.SendOff(r.Context(), hostURL(r, v)+to.back(), to.id+"\n"+want, to.guard.People.ByGroup())
	if err != nil {
		slog.Warn("visitors cannot sign in", "app", to.name, "err", err)
		showPage(w, r, pageNoCompany())
		return
	}
	http.SetCookie(w, wayBack(to, state, trip, v, wayTime))
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Location", url)
	w.WriteHeader(http.StatusSeeOther)
}

// wayBack is the cookie of one trip. It goes nowhere but to the address the visitor comes back to.
func wayBack(to *app, state, trip string, v visitor, life time.Duration) *http.Cookie {
	_, secret, _ := strings.Cut(state, ".")
	return &http.Cookie{Name: wayCookie + secret[:min(len(secret), 12)], Value: trip, Path: to.back(), MaxAge: int(life / time.Second), HttpOnly: true, Secure: v.secure, SameSite: http.SameSiteLaxMode}
}

// comesBack reads the answer of the provider.
func (p *Proxy) comesBack(w *answer, r *http.Request, to *app, v visitor, home netip.Addr) {
	q := r.URL.Query()
	trip, err := r.Cookie(wayBack(to, q.Get("state"), "", v, 0).Name)
	if err != nil || p.o.Company == nil {
		showPage(w, r, pageLostWay())
		return
	}
	who, tries := caller{app: to.id, from: home, wrong: true}, wrongTries
	if !home.IsValid() {
		tries *= 10
	}
	if p.visits.full(who, tries, wrongSpan) { // each try is a question to the provider
		showPage(w, r, pageTooFast())
		return
	}
	http.SetCookie(w, wayBack(to, q.Get("state"), "", v, -time.Second))
	m, note, err := p.o.Company.Welcome(r.Context(), trip.Value, q)
	app, want, _ := strings.Cut(note, "\n")
	if err != nil || app != to.id {
		slog.Info("a visitor could not sign in", "app", to.name, "err", err)
		p.visits.take(who, tries, wrongSpan)
		showPage(w, r, pageLostWay())
		return
	}
	if !to.guard.People.Let(m) {
		showPage(w, r, pageNotListed(m))
		return
	}
	http.SetCookie(w, &http.Cookie{Name: memberCookie, Value: newMember(to.guard.People, to.id, member{m.ID, m.Email}), Path: to.folder(), MaxAge: int(memberTime / time.Second), HttpOnly: true, Secure: v.secure, SameSite: http.SameSiteLaxMode})
	sendTo(w, r, v, want)
}

func newMember(l *core.People, appID string, m member) string {
	raw, _ := json.Marshal(m)
	text := strconv.FormatInt(time.Now().Add(memberTime).Unix(), 10) + "." + base64.RawURLEncoding.EncodeToString(raw)
	return text + "." + l.Sign("member", appID+"\n"+text)
}

func readMember(r *http.Request, l *core.People, appID string) (m member, ok bool) {
	if l.Key == "" { // it could not be read, and everybody knows how an empty key signs
		return m, false
	}
	for _, c := range r.CookiesNamed(memberCookie) {
		end := strings.LastIndexByte(c.Value, '.')
		if end < 0 || !same(c.Value[end+1:], l.Sign("member", appID+"\n"+c.Value[:end])) {
			continue
		}
		until, text, _ := strings.Cut(c.Value[:end], ".")
		if n, err := strconv.ParseInt(until, 10, 64); err != nil || time.Now().Unix() >= n {
			continue
		}
		raw, err := base64.RawURLEncoding.DecodeString(text)
		if err == nil && json.Unmarshal(raw, &m) == nil {
			return m, true
		}
	}
	return m, false
}

// tellMember lets the app know who is there. What a visitor wrote into these headers himself is gone by now, see
// dropClaims.
func tellMember(in *http.Request, out http.Header) {
	m, ok := in.Context().Value(memberKey{}).(member)
	if !ok {
		return
	}
	out.Set("X-Forwarded-User", m.ID)
	if m.Email != "" {
		out.Set("X-Forwarded-User", m.Email)
		out.Set("X-Forwarded-Email", m.Email)
	}
}

func hostURL(r *http.Request, v visitor) string {
	if v.secure {
		return "https://" + r.Host
	}
	return "http://" + r.Host
}

// sendTo opens another page of the same site.
func sendTo(w *answer, r *http.Request, v visitor, page string) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Location", hostURL(r, v)+page)
	w.WriteHeader(http.StatusSeeOther)
}

func pageNoCompany() page {
	return page{status: http.StatusServiceUnavailable, again: true,
		title: core.T("You cannot sign in right now", "Şu anda giriş yapılamıyor"),
		what:  core.T("This site opens only for people with an account at its company, and the page where they sign in cannot be reached.", "Bu site yalnızca şirkette hesabı olanlara açılır ve giriş yapılan sayfaya ulaşılamıyor."),
		todo:  core.T("Wait a minute and try again. If it stays like this, tell the owner of the site.", "Bir dakika bekleyip tekrar deneyin. Düzelmezse sitenin sahibine haber verin."),
	}
}

func pageLostWay() page {
	return page{status: http.StatusBadRequest, again: true, home: true,
		title: core.T("The sign-in did not work", "Giriş yapılamadı"),
		what:  core.T("It took too long, was stopped, or began in another browser.", "Çok uzun sürdü, yarıda bırakıldı ya da başka bir tarayıcıda başladı."),
		todo:  core.T("Start again. If it stays like this, tell the owner of the site.", "Yeniden başlayın. Düzelmezse sitenin sahibine haber verin."),
	}
}

func pageNotListed(m core.Member) page {
	p := page{status: http.StatusForbidden,
		title: core.T("This site is not open to you", "Bu site size açık değil"),
		what:  core.T("You are signed in, but your account is not on the list of this site.", "Giriş yaptınız ama hesabınız bu sitenin listesinde değil."),
		todo:  core.T("If you should be able to open it, ask the owner of the site.", "Açabilmeniz gerekiyorsa sitenin sahibine başvurun."),
	}
	if m.Email != "" {
		p.what = core.Tf("You are signed in as %s, but this account is not on the list of this site.", "%s olarak giriş yaptınız ama bu hesap bu sitenin listesinde değil.", m.Email)
	}
	return p
}
