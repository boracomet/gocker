package auth

import (
	"net/http"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"
)

const (
	knownCookie = "gocker_known"
	knownFor    = rememberSeen
)

func knownScope(email string) string { return "known-browser:" + email }

// rememberBrowser leaves a sealed note in a browser that is signed in to an account.
// It opens nothing; it only keeps the attempts of strangers away from this browser, see entrance.
func (s *Service) rememberBrowser(c *gin.Context, email string) {
	putCookie(c, knownCookie, s.store.Box.Seal(knownScope(email), strconv.FormatInt(s.now().UnixMilli(), 10)), knownFor)
}

// knownBrowser reports whether this browser was signed in to the account in the last months.
func (s *Service) knownBrowser(r *http.Request, email string) bool {
	cookie, err := r.Cookie(cookieName(r, knownCookie))
	if err != nil {
		return false
	}
	at, err := s.store.Box.Open(knownScope(email), cookie.Value)
	if err != nil {
		return false
	}
	ms, err := strconv.ParseInt(at, 10, 64)
	return err == nil && s.now().Sub(time.UnixMilli(ms)) < knownFor
}

// entrance returns the limits for one attempt to get into an account, and the name the account is counted under.
// Anybody who knows an address can use up its attempts. So a known browser has a counter of its own, one per
// network: strangers cannot keep its person out, and copying the note does not give more guesses.
func (s *Service) entrance(c *gin.Context, g guard, email, account string) (guard, string) {
	if !s.knownBrowser(c.Request, email) {
		return g, account
	}
	return guard{account: g.account}, account + " " + network(c.RemoteIP())
}

// loginCounter names the counter for wrong passwords. A new password starts a new one, also when the command
// line set it: that is another process, which cannot reach the counters in this one.
func loginCounter(email string, changedAt int64) string {
	return email + " " + strconv.FormatInt(changedAt, 10)
}
