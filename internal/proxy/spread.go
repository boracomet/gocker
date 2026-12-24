package proxy

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"io"
	"net"
	"net/http"
	"slices"
)

// An app can run several times. A visitor stays with one copy, because many programs keep sign-ins and half-filled
// forms in their own memory. When that copy does not answer, the next one does.

type otherCopies struct{} // the []string of addresses to try after the first one

// order sorts the copies of an app for one visitor. All visitors together are spread evenly, and when a copy goes away
// only its own visitors move to another one.
func order(targets []string, who string) []string {
	type place struct {
		target string
		weight [sha256.Size]byte
	}
	all := make([]place, len(targets))
	for i, t := range targets {
		all[i] = place{t, sha256.Sum256([]byte(who + "\n" + t))}
	}
	slices.SortFunc(all, func(a, b place) int { return bytes.Compare(a.weight[:], b.weight[:]) })
	out := make([]string, len(all))
	for i, a := range all {
		out[i] = a.target
	}
	return out
}

// who tells visitors apart as far as that is possible without a cookie: people who share an address often have another browser.
func (p *Proxy) who(r *http.Request) string {
	return p.home(p.visitor(r).addr).String() + "\n" + r.UserAgent()
}

// spread hands a request to the next copy when one cannot be reached.
type spread struct{ http.RoundTripper }

func (s spread) RoundTrip(r *http.Request) (*http.Response, error) {
	others, _ := r.Context().Value(otherCopies{}).([]string)
	r = r.WithContext(r.Context()) // a copy of our own
	if r.Body != nil && r.Body != http.NoBody {
		r.Body = kept{r.Body}
	}
	for {
		res, err := s.RoundTripper.RoundTrip(r)
		if err == nil || len(others) == 0 || !untouched(r, err) {
			return res, err
		}
		to := *r.URL
		to.Host, others = others[0], others[1:]
		r = r.WithContext(r.Context())
		r.URL = &to
	}
}

// kept stays open for the next try. The reverse proxy closes the real body in the end.
type kept struct{ io.Reader }

func (kept) Close() error { return nil }

// untouched tells that a request may be sent once more: the copy never got it, or it only asked for something and
// there was no answer. For the second case the kind of error says nothing: when a container ends, Go reports the same
// closed connection in several ways, one of them without a name to compare with.
func untouched(r *http.Request, err error) bool {
	if r.Context().Err() != nil {
		return false
	}
	var op *net.OpError
	if errors.As(err, &op) && op.Op == "dial" {
		return true
	}
	asks := r.Method == http.MethodGet || r.Method == http.MethodHead || r.Method == http.MethodOptions
	return asks && (r.Body == nil || r.Body == http.NoBody)
}

func withOthers(r *http.Request, others []string) *http.Request {
	return r.WithContext(context.WithValue(r.Context(), otherCopies{}, others))
}
