package rent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/boracomet/gocker/internal/core"
)

const (
	answerTime = 30 * time.Second // for one request
	answerSize = 32 << 20         // some companies list a thousand sizes in one answer
)

// wire sends requests to the API of one company. A key only ever goes into a request, never into an error or a log.
type wire struct {
	name  string // of the company, for people
	base  string
	http  *http.Client
	sign  func(r *http.Request, body []byte) error          // puts the key on a request
	words func(status int, body []byte) (code, said string) // finds the company's own code and words in a refusal
	means func(status int, code, said string) *core.Error   // says it in our words, nil = as usual. May be nil
}

// refusal is an answer that says no.
type refusal struct {
	Status int
	Code   string // the company's own word for it, such as "resource_unavailable"
	Said   string
}

func (r *refusal) Error() string { return fmt.Sprintf("status %d %s: %s", r.Status, r.Code, r.Said) }

// refused returns the refusal in err, or an empty one.
func refused(err error) refusal {
	var r *refusal
	if errors.As(err, &r) {
		return *r
	}
	return refusal{}
}

// bearer signs with a token, as most companies want it.
func bearer(token string) func(*http.Request, []byte) error {
	return func(r *http.Request, _ []byte) error { r.Header.Set("Authorization", "Bearer "+token); return nil }
}

// do sends one request with in as JSON and reads the answer into out. Either may be nil. Every error it returns can be
// shown to people, and holds the refusal of the company.
func (w *wire) do(ctx context.Context, method, path string, q url.Values, in, out any) error {
	ctx, cancel := context.WithTimeout(ctx, answerTime)
	defer cancel()
	var body []byte
	if in != nil {
		var err error
		if body, err = json.Marshal(in); err != nil {
			return err
		}
	}
	target := w.base + path
	if len(q) > 0 {
		target += "?" + q.Encode()
	}
	r, err := http.NewRequestWithContext(ctx, method, target, bytes.NewReader(body))
	if err != nil {
		return err
	}
	if in != nil {
		r.Header.Set("Content-Type", "application/json")
	}
	r.Header.Set("Accept", "application/json")
	r.Header.Set("User-Agent", "gocker")
	if w.sign != nil {
		if err := w.sign(r, body); err != nil {
			return err
		}
	}
	res, err := w.http.Do(r)
	if err != nil {
		return errAway(w.name).With(withoutAddress(err))
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(res.Body, answerSize))
	if err != nil {
		return errAway(w.name).With(withoutAddress(err))
	}
	if res.StatusCode < 200 || res.StatusCode > 299 {
		return w.no(res.StatusCode, raw)
	}
	if out == nil || len(bytes.TrimSpace(raw)) == 0 {
		return nil
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return errAway(w.name).With(fmt.Errorf("status %d: %w", res.StatusCode, err))
	}
	return nil
}

// no turns a refusal into something people can use.
func (w *wire) no(status int, raw []byte) error {
	r := &refusal{Status: status}
	if w.words != nil {
		r.Code, r.Said = w.words(status, raw)
	}
	r.Said = strings.TrimSpace(r.Said)
	if words := []rune(r.Said); len(words) > 400 {
		r.Said = string(words[:400]) + "…"
	}
	if w.means != nil {
		if e := w.means(status, r.Code, r.Said); e != nil {
			return e.With(r)
		}
	}
	switch {
	case status == http.StatusUnauthorized:
		return errKey(w.name).With(r)
	case status == http.StatusForbidden:
		return errRights(w.name).With(r)
	case status == http.StatusPaymentRequired:
		return errUnpaid(w.name).With(r)
	case status < 400, status == http.StatusTooManyRequests, status >= 500:
		return errAway(w.name).With(r)
	}
	return errRefused(w.name, r.Said).With(r)
}

// client is what every company is asked with. It follows no redirect, because a key must not travel to another address.
func client() *http.Client {
	return &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

var pause = 3 * time.Second // between two questions whether something is done; tests are faster

// until asks again and again until something is done, went wrong or ctx ends.
func until(ctx context.Context, done func() (bool, error)) error {
	for {
		if ok, err := done(); ok || err != nil {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(pause):
		}
	}
}

// withoutAddress drops the address of a request from its error: with some companies it holds more than it should.
func withoutAddress(err error) error {
	var u *url.Error
	if errors.As(err, &u) {
		return u.Err
	}
	return err
}

func errKey(company string) *core.Error {
	return core.Bad("key", "bad_key", core.Tf("%s does not accept this key. Copy it again, or make a new one.", "%s bu anahtarı kabul etmiyor. Yeniden kopyalayın ya da yeni bir tane oluşturun.", company))
}

func errRights(company string) *core.Error {
	return core.Conflict("key_rights", core.Tf("The key for %s may not do this. Make a new one with the rights that are shown where you connect the account.", "%s anahtarının buna izni yok. Hesabı bağladığınız yerde gösterilen izinlerle yeni bir tane oluşturun.", company))
}

func errAway(company string) *core.Error {
	return core.Unavailable("company_away", core.Tf("%s does not answer right now. Please try again in a moment.", "%s şu anda yanıt vermiyor. Lütfen birazdan yeniden deneyin.", company))
}

func errUnpaid(company string) *core.Error {
	return core.Conflict("account_payment", core.Tf("%s wants a way to pay before it opens a server. Add one in your account there.", "%s sunucu açmadan önce bir ödeme yöntemi istiyor. Oradaki hesabınıza bir tane ekleyin.", company))
}

func errSoldOut(company string) *core.Error {
	return core.Conflict("sold_out", core.Tf("%s has no server of this size left at this place. Choose another size or another place.", "%s bu yerde bu boyutta sunucu bırakmamış. Başka bir boyut ya da yer seçin.", company))
}

func errLimit(company string) *core.Error {
	return core.Conflict("account_limit", core.Tf("%s allows no more servers in this account. Ask there for a higher limit, or delete a server you no longer need.", "%s bu hesapta daha fazla sunucuya izin vermiyor. Oradan sınırın yükseltilmesini isteyin ya da artık gerekmeyen bir sunucuyu silin.", company))
}

// errRefused passes on what the company said, in its own words.
func errRefused(company, said string) *core.Error {
	if said == "" {
		return core.Conflict("company_refused", core.Tf("%s refused this and did not say why.", "%s bunu reddetti ve nedenini söylemedi.", company))
	}
	return core.Conflict("company_refused", core.Tf("%s refused this: %s", "%s bunu reddetti: %s", company, said))
}
