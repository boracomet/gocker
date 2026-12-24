package core

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"net/netip"
	"slices"
)

// Guard decides who may open an app. The zero value lets everybody in.
type Guard struct {
	Lock *Lock          // the password, nil when none is asked for
	From []netip.Prefix // visitors from here need no password; without a password, only they get in
	Both bool           // visitors need both: one of these addresses and the password

	Blocked   []netip.Prefix // these never get in
	Open      []string       // pages everybody may open, "/health" or "/hooks/*"
	PerMinute int            // how many requests one visitor may send, 0 = as many as he likes
}

// GuardUser is the name that belongs to the password where a browser or program also asks for one.
const GuardUser = "guest"

// Empty tells that nobody is kept out.
func (g Guard) Empty() bool {
	return g.Lock == nil && len(g.From) == 0 && len(g.Blocked) == 0 && g.PerMinute == 0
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
