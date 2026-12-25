package core

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"net/netip"
	"net/url"
	"slices"
	"strings"
)

// Guard decides who may open an app. The zero value lets everybody in.
type Guard struct {
	Lock   *Lock          // the password, nil when none is asked for
	People *People        // in place of the password: an account at the sign-in provider, nil when none is asked for
	From   []netip.Prefix // visitors from here need neither; without a password or an account, only they get in
	Both   bool           // visitors need both: one of these addresses, and the password or the account

	Blocked   []netip.Prefix // these never get in
	Open      []string       // pages everybody may open, "/health" or "/hooks/*"
	PerMinute int            // how many requests one visitor may send, 0 = as many as he likes
}

// GuardUser is the name that belongs to the password where a browser or program also asks for one.
const GuardUser = "guest"

// Empty tells that nobody is kept out.
func (g Guard) Empty() bool {
	return !g.Asks() && len(g.From) == 0 && len(g.Blocked) == 0 && g.PerMinute == 0
}

// Asks tells that visitors have to show something: the password or their account.
func (g Guard) Asks() bool { return g.Lock != nil || g.People != nil }

// AnyAccount on the list of an app lets everybody in who has an account at the provider of the company.
const AnyAccount = "*"

// People are those who may open an app with their account at the sign-in provider.
type People struct {
	Key string   `json:"key"` // signs their visits; every new list gets a new one, so that nobody stays who is no longer on it
	Who []string `json:"who"` // ada@example.com, @example.com for everybody there, a group at the provider, or AnyAccount
}

// Member is somebody as the sign-in provider knows them.
type Member struct {
	ID     string // never changes, says nothing to people
	Email  string // "" when the provider does not say that the address belongs to them
	Domain string // of the address, "" when somebody could still have it who left the company
	Groups []string
	World  bool // everybody in the world can make an account at this provider
}

// Let tells whether somebody is on the list.
func (p *People) Let(m Member) bool {
	return p.Key != "" && slices.ContainsFunc(p.Who, func(w string) bool {
		switch {
		case w == "":
			return false
		case w == AnyAccount:
			return !m.World
		case strings.Contains(w, "@"): // an address, also when a group is called like one
			return w == m.Email || m.Domain != "" && w == "@"+m.Domain
		}
		return slices.Contains(m.Groups, w)
	})
}

// ByGroup tells whether somebody may be on the list because of a group. Not every provider names groups unasked.
func (p *People) ByGroup() bool {
	return slices.ContainsFunc(p.Who, func(w string) bool { return w != AnyAccount && !strings.Contains(w, "@") })
}

// Sign proves later that a text came from here.
func (p *People) Sign(what, text string) string { return (&Lock{Key: p.Key}).Sign(what, text) }

// freeMail are domains where everybody can get an address.
var freeMail = []string{"gmail.com", "googlemail.com", "outlook.com", "hotmail.com", "live.com", "msn.com", "yahoo.com", "ymail.com", "icloud.com", "me.com",
	"aol.com", "gmx.com", "gmx.de", "gmx.net", "web.de", "mail.com", "mail.ru", "yandex.com", "yandex.ru", "proton.me", "protonmail.com", "zoho.com", "qq.com", "163.com"}

// FreeMail tells that a domain stands for no company: letting in everybody there would let in the world.
func FreeMail(domain string) bool { return slices.Contains(freeMail, domain) }

// CompanyBack is where the provider sends visitors back to, on the name of the app they opened. It has to be allowed there.
const CompanyBack = "/.well-known/gocker/signed-in"

// Company lets visitors of apps sign in at the provider of the company. The real one is in internal/auth.
type Company interface {
	// SendOff returns where the visitor signs in. The browser has to keep trip, and brings state back with the answer to
	// the address back. note comes out again in Welcome.
	SendOff(ctx context.Context, back, note string, groups bool) (to, state, trip string, err error)
	// Welcome reads the answer of the provider, which counts once.
	Welcome(ctx context.Context, trip string, answer url.Values) (m Member, note string, err error)
}

// Lock recognises a password without knowing it.
type Lock struct {
	Key    string `json:"key"` // made with the password, so that a new one ends every visit that began with the old
	Sum    string `json:"sum"`
	Bcrypt string `json:"bcrypt"` // the same for web servers that are not Gocker's own
}

// NewLock makes a lock for a password. Bcrypt is left to the caller.
func NewLock(password string) *Lock {
	l := &Lock{Key: rand.Text()}
	l.Sum = l.Sign("password", password)
	return l
}

// Fits tells whether a password is the right one. A lock that could not be read fits none.
func (l *Lock) Fits(password string) bool {
	return l.Key != "" && l.Sum != "" && hmac.Equal([]byte(l.Sum), []byte(l.Sign("password", password)))
}

// Sign proves later that a text came from here. what keeps texts for different purposes apart.
func (l *Lock) Sign(what, text string) string {
	h := hmac.New(sha256.New, []byte(l.Key))
	h.Write([]byte(what + "\n" + text))
	return hex.EncodeToString(h.Sum(nil))
}

// Within tells whether an address belongs to one of the networks. An unknown address belongs to none.
func Within(all []netip.Prefix, a netip.Addr) bool {
	a = a.Unmap().WithZone("")
	return a.IsValid() && slices.ContainsFunc(all, func(p netip.Prefix) bool { return p.Contains(a) })
}
