package rent

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/boracomet/gocker/internal/core"
)

const (
	gcoreNamesTTL  = 120  // seconds, the least a free account may have there
	gcoreNamesPage = 1000 // sets of records in one answer
)

// gcoreNamesTurn lets one change after the other through. Gcore only replaces all values of a name at once and has
// nothing against two writers, and two certificates are often proven under one name at the same moment.
var gcoreNamesTurn = make(chan struct{}, 1)

// gcoreNames needs only the field "token".
func gcoreNames(k key, base string, c *http.Client) (book, error) {
	token := strings.TrimSpace(k["token"])
	return &gcoreBook{wire{name: "Gcore", base: base, http: c, words: gcoreNamesWords,
		sign: func(r *http.Request, _ []byte) error { r.Header.Set("Authorization", "APIKey "+token); return nil }}}, nil
}

func gcoreNamesWords(_ int, body []byte) (code, said string) {
	var no struct{ Error, Message string }
	_ = json.Unmarshal(body, &no)
	if no.Error == "" {
		no.Error = no.Message
	}
	return "", no.Error
}

type gcoreBook struct{ wire }

// gcoreBookSet is all values of one name and kind, with every setting that has to be sent back when one of them changes.
type gcoreBookSet struct {
	TTL     json.RawMessage `json:"ttl,omitempty"`
	Meta    json.RawMessage `json:"meta,omitempty"` // holds the link to their CDN, among others
	Pickers json.RawMessage `json:"pickers,omitempty"`
	Lines   []gcoreBookLine `json:"resource_records"`
}

type gcoreBookLine struct {
	Content []json.RawMessage `json:"content"`
	Enabled *bool             `json:"enabled,omitempty"` // none = yes
	Meta    json.RawMessage   `json:"meta,omitempty"`
}

func (l gcoreBookLine) off() bool { return l.Enabled != nil && !*l.Enabled }

// values returns what a line says. One line may hold several addresses, but the pieces of a text are one text.
func (l gcoreBookLine) values(kind string) (all []string) {
	for _, c := range l.Content {
		var v string
		if json.Unmarshal(c, &v) == nil {
			all = append(all, gcoreBookPlain(kind, v))
		}
	}
	if kind == "TXT" && len(all) > 1 {
		return []string{strings.Join(all, "")}
	}
	return all
}

// without takes one value out of a line. A line that then says nothing has no content.
func (l gcoreBookLine) without(kind, value string) gcoreBookLine {
	if kind == "TXT" {
		if slices.Contains(l.values(kind), value) {
			l.Content = nil
		}
		return l
	}
	l.Content = slices.DeleteFunc(slices.Clone(l.Content), func(c json.RawMessage) bool {
		var v string
		return json.Unmarshal(c, &v) == nil && gcoreBookPlain(kind, v) == value
	})
	return l
}

// gcoreBookPlain writes a value the way it is compared.
func gcoreBookPlain(kind, v string) string {
	switch kind {
	case "TXT":
		return unquoted(v)
	case "CNAME":
		return strings.ToLower(strings.TrimSuffix(v, "."))
	}
	if ip, err := netip.ParseAddr(v); err == nil {
		return ip.String()
	}
	return v
}

type gcoreBookPage struct {
	Zones []struct{ Name string }
	Sets  []struct{ Name, Type string } `json:"rrsets"`
	Total int                           `json:"total_amount"`
}

// pages reads a list to its end. Which page is the last tells the total, because the company may send fewer than asked for.
func (b *gcoreBook) pages(ctx context.Context, path string, q url.Values, take func(gcoreBookPage)) error {
	q.Set("limit", strconv.Itoa(gcoreNamesPage))
	for got := 0; ; {
		q.Set("offset", strconv.Itoa(got))
		var p gcoreBookPage
		if err := b.do(ctx, http.MethodGet, path, q, nil, &p); err != nil {
			return err
		}
		take(p)
		n := len(p.Zones) + len(p.Sets)
		if got += n; n == 0 || got >= p.Total {
			return nil
		}
	}
}

func (b *gcoreBook) try(ctx context.Context) error {
	return b.do(ctx, http.MethodGet, "/dns/v2/zones", url.Values{"limit": {"1"}}, nil, nil)
}

// zones leaves out what is switched off there and copies of domains that are kept elsewhere: those cannot be changed.
func (b *gcoreBook) zones(ctx context.Context) (all []string, err error) {
	err = b.pages(ctx, "/dns/v2/zones", url.Values{"is_secondary": {"false"}, "enabled": {"true"}}, func(p gcoreBookPage) {
		for _, z := range p.Zones {
			all = append(all, strings.ToLower(strings.TrimSuffix(z.Name, ".")))
		}
	})
	return all, err
}

// kinds tells which kinds of records stand under one name.
func (b *gcoreBook) kinds(ctx context.Context, zone, name string) (all []string, err error) {
	err = b.pages(ctx, "/dns/v2/zones/"+url.PathEscape(zone)+"/rrsets", url.Values{}, func(p gcoreBookPage) {
		for _, s := range p.Sets {
			if strings.EqualFold(full(zone, s.Name), name) {
				all = append(all, s.Type)
			}
		}
	})
	return all, err
}

func gcoreBookPath(zone, name, kind string) string {
	return "/dns/v2/zones/" + url.PathEscape(zone) + "/" + strings.ReplaceAll(url.PathEscape(strings.ToLower(name)), "%2A", "*") + "/" + kind
}

// set reads all values of one name and kind, nil = there are none. Only this answer may be written back: the list of a
// domain leaves out settings and values in the documentation. The documentation names only the status 400 for a
// refusal, so whether that means "not there" tells the list.
func (b *gcoreBook) set(ctx context.Context, zone, name, kind string, listed bool) (*gcoreBookSet, error) {
	var s gcoreBookSet
	err := b.do(ctx, http.MethodGet, gcoreBookPath(zone, name, kind), nil, nil, &s)
	no := refused(err).Status
	switch {
	case no == http.StatusNotFound, !listed && (no == http.StatusBadRequest || err == nil && len(s.Lines) == 0):
		return nil, nil
	case err == nil && len(s.Lines) == 0:
		return nil, errAway(b.name).With(errors.New("a set of records without records"))
	}
	return &s, err
}

func (b *gcoreBook) records(ctx context.Context, zone, name string) (all []record, err error) {
	kinds, err := b.kinds(ctx, zone, name)
	if err != nil {
		return nil, err
	}
	for _, kind := range kinds {
		if !slices.Contains([]string{"A", "AAAA", "CNAME", "TXT"}, kind) {
			continue
		}
		s, err := b.set(ctx, zone, name, kind, true)
		if err != nil {
			return nil, err
		}
		if s == nil { // gone since
			continue
		}
		ttl, _ := strconv.Atoi(string(s.TTL))
		for _, l := range s.Lines {
			if l.off() {
				continue
			}
			for _, v := range l.values(kind) {
				all = append(all, record{Type: kind, Name: strings.ToLower(name), Value: v, TTL: ttl})
			}
		}
	}
	return all, nil
}

func (b *gcoreBook) add(ctx context.Context, zone string, r record) error {
	value := gcoreBookPlain(r.Type, r.Value)
	return b.change(ctx, zone, r, func(s *gcoreBookSet, kinds []string) (bool, error) {
		for _, l := range s.Lines {
			if !l.off() && slices.Contains(l.values(r.Type), value) {
				return false, nil
			}
		}
		gcoreBookDrop(s, r.Type, value) // the same line, switched off
		// Beside a CNAME nothing may stand, and Gcore documents a refusal only for the domain itself. The NS and SOA there may stay.
		if len(s.Lines) > 0 && r.Type == "CNAME" || slices.ContainsFunc(kinds, func(k string) bool {
			return k != r.Type && (k == "CNAME" || r.Type == "CNAME" && k != "NS" && k != "SOA")
		}) {
			return false, core.Conflict("record_exists", core.Tf("At Gcore %s already has a record that cannot stand beside the new one. Delete it there first.", "Gcore'da %s için yeni kayıtla yan yana duramayan bir kayıt zaten var. Önce onu oradan silin.", r.Name))
		}
		if r.Type == "CNAME" {
			value += "."
		}
		raw, err := json.Marshal(value)
		s.Lines = append(s.Lines, gcoreBookLine{Content: []json.RawMessage{raw}})
		return true, err
	})
}

func (b *gcoreBook) drop(ctx context.Context, zone string, r record) error {
	return b.change(ctx, zone, r, func(s *gcoreBookSet, _ []string) (bool, error) {
		return gcoreBookDrop(s, r.Type, gcoreBookPlain(r.Type, r.Value)), nil
	})
}

// gcoreBookDrop takes one value out of a set and tells whether it was there.
func gcoreBookDrop(s *gcoreBookSet, kind, value string) (was bool) {
	var left []gcoreBookLine
	for _, l := range s.Lines {
		less := l.without(kind, value)
		if len(less.Content) == len(l.Content) {
			left = append(left, l)
			continue
		}
		was = true
		if len(less.Content) > 0 {
			left = append(left, less)
		}
	}
	s.Lines = left
	return was
}

// change reads the set a record belongs to and writes it back with one line more or less. edit tells whether there is
// something to do. When the company says no, somebody else may have been faster, so it looks once more.
func (b *gcoreBook) change(ctx context.Context, zone string, r record, edit func(s *gcoreBookSet, kinds []string) (bool, error)) error {
	select {
	case gcoreNamesTurn <- struct{}{}:
		defer func() { <-gcoreNamesTurn }()
	case <-ctx.Done():
		return ctx.Err()
	}
	var no error
	for range 2 {
		kinds, err := b.kinds(ctx, zone, r.Name)
		if err != nil {
			return err
		}
		// Read last, so that little time is left for others before it is written back.
		set, err := b.set(ctx, zone, r.Name, r.Type, slices.Contains(kinds, r.Type))
		if err != nil {
			return err
		}
		method := http.MethodPut
		if set == nil {
			set, method = &gcoreBookSet{TTL: json.RawMessage(strconv.Itoa(max(r.TTL, gcoreNamesTTL)))}, http.MethodPost
		}
		if todo, err := edit(set, kinds); err != nil || !todo {
			return err
		}
		var in any = set
		if len(set.Lines) == 0 {
			in, method = nil, http.MethodDelete
		}
		no = b.do(ctx, method, gcoreBookPath(zone, r.Name, r.Type), nil, in, nil)
		if s := refused(no).Status; s != http.StatusBadRequest && s != http.StatusNotFound && s != http.StatusConflict {
			return no
		}
	}
	return no
}
