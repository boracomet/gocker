package rent

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/boracomet/gocker/internal/core"
)

var desecKind = &kind{
	ID:   "desec",
	Name: desecName,
	Fields: []Field{{
		ID: "token", Secret: true,
		Label: core.T("Token", "Token"),
		Help:  core.T("deSEC shows it only once, right after you make it.", "deSEC onu yalnızca bir kez, oluşturduğunuz anda gösterir."),
	}},
	Make: "https://desec.io/tokens",
	Steps: []core.Text{
		core.T("Sign in at desec.io, open the token management and press the plus sign (Generate New Token).", "desec.io adresinde oturum açın, token yönetimini açın ve artı işaretine basın (Generate New Token)."),
		core.T("Give it the name gocker, leave \"Can create domains\", \"Can delete domains\" and \"Can manage tokens\" off, and press Save.", "Adını gocker yapın, \"Can create domains\", \"Can delete domains\" ve \"Can manage tokens\" seçeneklerini kapalı bırakın ve Save düğmesine basın."),
		core.T("Copy the secret value that appears and paste it here.", "Görünen gizli değeri kopyalayıp buraya yapıştırın."),
		core.T("To limit it to one domain, press the shield next to the token (Manage scoping policies). Create a first policy with empty fields and \"Can write\" off, then a second one with your domain and \"Can write\" on.", "Tek bir alan adıyla sınırlamak için token'ın yanındaki kalkana basın (Manage scoping policies). Önce alanları boş ve \"Can write\" kapalı bir kural, sonra alan adınızla ve \"Can write\" açık ikinci bir kural oluşturun."),
	},
	Note:  core.T("deSEC allows 15 changes per minute and 300 per day for each domain. A token always sees all domains of the account, also those it may not change.", "deSEC her alan adı için dakikada 15, günde 300 değişikliğe izin verir. Bir token, değiştiremedikleri de dahil hesaptaki tüm alan adlarını her zaman görür."),
	Base:  "https://desec.io/api/v1",
	names: desecNames,
}

const (
	desecName = "deSEC"
	desecMost = 86400 // seconds, the longest TTL there
	desecWait = 60    // seconds we wait when deSEC wants a pause; its limit for a minute is over by then
)

var (
	desecSecond = time.Second // tests are faster
	// deSEC replaces all values of a name at once and knows no version of them, so our own changes to a domain go one
	// by one. It holds a chan struct{} for each domain.
	desecTurns sync.Map
)

type desecBook struct{ wire wire }

// desecSet is all records of one name and type. They share one TTL.
type desecSet struct {
	Subname string   `json:"subname"`
	Type    string   `json:"type"`
	TTL     int      `json:"ttl"`
	Records []string `json:"records"`
}

func desecNames(k key, base string, c *http.Client) (book, error) {
	token := strings.TrimSpace(k["token"])
	if token == "" || strings.ContainsFunc(token, func(r rune) bool { return r <= ' ' || r > '~' }) {
		return nil, errKey(desecName)
	}
	return &desecBook{wire{
		name: desecName, base: base, http: c,
		sign: func(r *http.Request, _ []byte) error {
			r.Header.Set("Authorization", "Token "+token)
			return nil
		},
		words: desecWords,
		means: func(status int, _, _ string) *core.Error {
			if status != http.StatusTooManyRequests {
				return nil
			}
			return core.Unavailable("company_away", core.T("deSEC allows only so many requests in a minute, an hour and a day, and wants a longer pause now. Please try again later.", "deSEC dakikada, saatte ve günde belirli sayıda isteğe izin veriyor ve şimdi daha uzun bir ara istiyor. Lütfen daha sonra yeniden deneyin."))
		},
	}}, nil
}

// desecWords reads {"detail": "...", "code": "..."} as well as {"ttl": ["..."]}.
func desecWords(_ int, body []byte) (code, said string) {
	var m map[string]any
	if json.Unmarshal(body, &m) != nil {
		return "", ""
	}
	code, _ = m["code"].(string)
	if s, ok := m["detail"].(string); ok {
		return code, s
	}
	var out []string
	for _, field := range slices.Sorted(maps.Keys(m)) {
		list, ok := m[field].([]any)
		if !ok {
			list = []any{m[field]}
		}
		for _, x := range list {
			if field == "non_field_errors" {
				out = append(out, fmt.Sprint(x))
			} else {
				out = append(out, fmt.Sprintf("%s: %v", field, x))
			}
		}
	}
	return code, strings.Join(out, " ")
}

// desecTap keeps the header of an answer: the next page and the length of a pause stand only there.
type desecTap struct {
	next http.RoundTripper
	head http.Header
}

func (t *desecTap) RoundTrip(r *http.Request) (*http.Response, error) {
	res, err := t.next.RoundTrip(r)
	if err == nil {
		t.head = res.Header
	}
	return res, err
}

// desecLater is a refusal after which it is worth beginning again. The request has changed nothing.
type desecLater struct {
	error
	wait time.Duration
}

func (l desecLater) Unwrap() error { return l.error }

func (b *desecBook) ask(ctx context.Context, method, path string, q url.Values, in, out any) (http.Header, error) {
	tap, c, w := &desecTap{next: cmp.Or(b.wire.http.Transport, http.DefaultTransport)}, *b.wire.http, b.wire
	c.Transport, w.http = tap, &c
	err := w.do(ctx, method, path, q, in, out)
	if refused(err).Status == http.StatusTooManyRequests {
		if n, bad := strconv.Atoi(tap.head.Get("Retry-After")); bad == nil && n >= 0 && n <= desecWait {
			err = desecLater{err, time.Duration(n) * desecSecond}
		}
	}
	return tap.head, err
}

// desecPatient does something again from its beginning after a short pause. A change has to read again too: what it read
// before the pause may be old, and writing that back would undo what somebody else did meanwhile.
func desecPatient(ctx context.Context, do func() error) error {
	for tries := 1; ; tries++ {
		err := do()
		var l desecLater
		if !errors.As(err, &l) {
			return err
		}
		if tries == 3 {
			return l.error
		}
		select {
		case <-ctx.Done():
			return l.error
		case <-time.After(l.wait):
		}
	}
}

// try cannot find out whether the token may write: only one that manages tokens could read that.
func (b *desecBook) try(ctx context.Context) error {
	return desecPatient(ctx, func() error {
		_, err := b.ask(ctx, "GET", "/domains/", url.Values{"cursor": {""}}, nil, nil)
		return err
	})
}

func (b *desecBook) zones(ctx context.Context) ([]string, error) {
	var all []string
	for cursor := ""; ; {
		var page []struct{ Name string }
		var head http.Header
		if err := desecPatient(ctx, func() (err error) {
			head, err = b.ask(ctx, "GET", "/domains/", url.Values{"cursor": {cursor}}, nil, &page)
			return err
		}); err != nil {
			return nil, err
		}
		for _, d := range page {
			all = append(all, strings.ToLower(strings.TrimSuffix(d.Name, ".")))
		}
		next := desecNext(head)
		if next == "" || next == cursor {
			return all, nil
		}
		cursor = next
	}
}

// desecNext takes only the place of the next page out of its address, so that the token never goes anywhere else.
func desecNext(h http.Header) string {
	for _, link := range strings.Split(strings.Join(h.Values("Link"), ","), ",") {
		target, rel, _ := strings.Cut(link, ">")
		if !strings.Contains(rel, `rel="next"`) {
			continue
		}
		if u, err := url.Parse(strings.TrimLeft(target, " <")); err == nil {
			return u.Query().Get("cursor")
		}
	}
	return ""
}

// desecSub is a name inside of its domain, in the small letters deSEC wants.
func desecSub(zone, name, apex string) string { return under(zone, strings.ToLower(name), apex) }

// sets returns everything that stands under one name. The domain itself has an empty one.
func (b *desecBook) sets(ctx context.Context, zone, name string) ([]desecSet, error) {
	sub := desecSub(zone, name, "")
	var all []desecSet
	if _, err := b.ask(ctx, "GET", "/domains/"+url.PathEscape(zone)+"/rrsets/", url.Values{"subname": {sub}}, nil, &all); err != nil {
		return nil, desecNoZone(err)
	}
	return slices.DeleteFunc(all, func(s desecSet) bool { return s.Subname != sub }), nil
}

// set returns the one set a record belongs to, nil when there is none.
func (b *desecBook) set(ctx context.Context, zone string, r record) (*desecSet, error) {
	all, err := b.sets(ctx, zone, r.Name)
	if i := slices.IndexFunc(all, func(s desecSet) bool { return s.Type == r.Type }); i >= 0 {
		return &all[i], err
	}
	return nil, err
}

func desecNoZone(err error) error {
	if r := refused(err); r.Status == http.StatusNotFound {
		return core.Conflict("company_refused", core.T("This domain is not in your account at deSEC. Add it there, or connect the account it is in.", "Bu alan adı deSEC hesabınızda yok. Orada ekleyin ya da bulunduğu hesabı bağlayın.")).With(&r)
	}
	return err
}

func (b *desecBook) records(ctx context.Context, zone, name string) ([]record, error) {
	var all []desecSet
	err := desecPatient(ctx, func() (err error) {
		all, err = b.sets(ctx, zone, name)
		return err
	})
	var out []record
	for _, s := range all {
		if !slices.Contains([]string{"A", "AAAA", "CNAME", "TXT"}, s.Type) {
			continue
		}
		for _, v := range s.Records {
			out = append(out, desecRecord(s, name, v))
		}
	}
	return out, err
}

func desecRecord(s desecSet, name, v string) record {
	switch s.Type {
	case "TXT":
		v = desecText(v)
	case "CNAME":
		v = strings.TrimSuffix(v, ".")
	}
	return record{Type: s.Type, Name: name, Value: v, TTL: s.TTL}
}

// desecText reads a text as it stands in a zone file: in one or more pieces, with \" and with \195 for a byte.
func desecText(v string) string {
	var out []byte
	inside := false
	for i := 0; i < len(v); i++ {
		c := v[i]
		if c == '"' {
			inside = !inside
			continue
		}
		if c == '\\' && i+1 < len(v) {
			i++
			c = v[i]
			if i+2 < len(v) {
				if n, err := strconv.ParseUint(v[i:i+3], 10, 8); err == nil {
					c, i = byte(n), i+2
				}
			}
		} else if !inside {
			continue
		}
		out = append(out, c)
	}
	return string(out)
}

// desecValue writes a value the way deSEC keeps it.
func desecValue(r record) string {
	switch r.Type {
	case "TXT":
		out := []byte{'"'}
		for _, c := range []byte(r.Value) {
			switch {
			case c == '"' || c == '\\':
				out = append(out, '\\', c)
			case c < ' ' || c > '~':
				out = fmt.Appendf(out, `\%03d`, c)
			default:
				out = append(out, c)
			}
		}
		return string(append(out, '"'))
	case "CNAME":
		return strings.TrimSuffix(r.Value, ".") + "."
	}
	if a, err := netip.ParseAddr(r.Value); err == nil {
		return a.String()
	}
	return r.Value
}

// find returns the place of a record in its set, -1 when it is not there. Different lines can read alike ("ab" and
// "a" "b"), so the one that is written as ours counts first.
func (s desecSet) find(r record) int {
	if i := slices.Index(s.Records, desecValue(r)); i >= 0 {
		return i
	}
	return slices.IndexFunc(s.Records, func(v string) bool { return desecRecord(s, r.Name, v).same(r) })
}

func (b *desecBook) add(ctx context.Context, zone string, r record) error {
	return desecAlone(ctx, zone, func() error {
		s, err := b.set(ctx, zone, r)
		if err == nil && s == nil {
			said := b.create(ctx, zone, r)
			if refused(said).Status != http.StatusBadRequest {
				return said
			}
			// It also says so when somebody else made the set a moment ago.
			if s, err = b.set(ctx, zone, r); err == nil && s == nil {
				return said
			}
		}
		if err != nil || s.find(r) >= 0 {
			return err
		}
		return b.write(ctx, zone, r, append(s.Records, desecValue(r)))
	})
}

// create makes a set that must not be there yet, so nothing can be overwritten.
func (b *desecBook) create(ctx context.Context, zone string, r record) error {
	var d struct {
		Least int `json:"minimum_ttl"`
	}
	path := "/domains/" + url.PathEscape(zone) + "/"
	if _, err := b.ask(ctx, "GET", path, nil, nil, &d); err != nil {
		return desecNoZone(err)
	}
	s := desecSet{desecSub(zone, r.Name, ""), r.Type, min(max(r.TTL, d.Least, 1), desecMost), []string{desecValue(r)}}
	_, err := b.ask(ctx, "POST", path+"rrsets/", nil, s, nil)
	return err
}

// write replaces the values of a set and leaves its TTL alone. Without any value the set is gone.
func (b *desecBook) write(ctx context.Context, zone string, r record, values []string) error {
	path := fmt.Sprintf("/domains/%s/rrsets/%s/%s/", url.PathEscape(zone), url.PathEscape(desecSub(zone, r.Name, "@")), r.Type)
	_, err := b.ask(ctx, "PATCH", path, nil, map[string][]string{"records": values}, nil)
	if refused(err).Status == http.StatusNotFound { // somebody deleted the set since we read it
		return desecLater{error: err}
	}
	return err
}

func (b *desecBook) drop(ctx context.Context, zone string, r record) error {
	err := desecAlone(ctx, zone, func() error {
		s, err := b.set(ctx, zone, r)
		if err != nil || s == nil {
			return err
		}
		i := s.find(r)
		if i < 0 {
			return nil
		}
		return b.write(ctx, zone, r, slices.Delete(s.Records, i, i+1))
	})
	if refused(err).Status == http.StatusNotFound { // the whole domain is gone
		return nil
	}
	return err
}

func desecAlone(ctx context.Context, zone string, do func() error) error {
	x, _ := desecTurns.LoadOrStore(zone, make(chan struct{}, 1))
	turn := x.(chan struct{})
	select {
	case turn <- struct{}{}:
		defer func() { <-turn }()
		return desecPatient(ctx, do)
	case <-ctx.Done():
		return errAway(desecName).With(ctx.Err())
	}
}
