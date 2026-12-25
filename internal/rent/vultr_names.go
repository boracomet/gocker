package rent

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"

	"github.com/boracomet/gocker/internal/core"
)

// The DNS of Vultr, built from https://www.vultr.com/api/#tag/dns and https://docs.vultr.com/products/network/dns.
// Every record has an ID of its own there and is made and deleted alone, so nothing else is ever written back.

func vultrNames(k key, base string, c *http.Client) (book, error) {
	return vultrBook{&wire{name: "Vultr", base: base, http: c, sign: bearer(strings.TrimSpace(k["token"])), words: vultrNamesWords, means: vultrNamesMeans}}, nil
}

type vultrBook struct{ *wire }

func vultrNamesWords(_ int, body []byte) (code, said string) {
	var a struct{ Error string }
	_ = json.Unmarshal(body, &a) // what is no JSON has no words
	return "", a.Error
}

func vultrNamesMeans(status int, _, _ string) *core.Error {
	if status != http.StatusUnauthorized {
		return nil
	}
	return core.Bad("key", "bad_key", core.T("Vultr does not accept this key. Copy it again, and look under “API Access” at Vultr whether the “Access Control List” allows the address of this machine.",
		"Vultr bu anahtarı kabul etmiyor. Yeniden kopyalayın ve Vultr'da “API Access” altındaki “Access Control List” bölümünün bu makinenin adresine izin verip vermediğine bakın."))
}

// vultrNamesMeta leads to the next page of a list.
type vultrNamesMeta struct {
	Links struct{ Next string }
}

// vultrBookLine is a record as Vultr writes it. The name of the domain itself is empty.
type vultrBookLine struct {
	ID   string `json:"id,omitempty"`
	Type string `json:"type"`
	Name string `json:"name"`
	Data string `json:"data"`
	TTL  int    `json:"ttl,omitempty"`
}

func vultrNamesPath(zone string) string { return "/domains/" + url.PathEscape(zone) + "/records" }

// try asks for the domains, which takes the right to manage DNS. The old list of rights in /account is no help: the
// rights of a user can come from policies, and nothing says that these show up there.
func (v vultrBook) try(ctx context.Context) error {
	return v.do(ctx, "GET", "/domains", url.Values{"per_page": {"1"}}, nil, nil)
}

func (v vultrBook) zones(ctx context.Context) (all []string, err error) {
	q := url.Values{"per_page": {"500"}}
	for {
		var page struct {
			Domains []struct{ Domain string }
			Meta    vultrNamesMeta
		}
		if err := v.do(ctx, "GET", "/domains", q, nil, &page); err != nil {
			return nil, err
		}
		for _, d := range page.Domains {
			all = append(all, strings.ToLower(strings.TrimSuffix(d.Domain, ".")))
		}
		if page.Meta.Links.Next == "" {
			return all, nil
		}
		q.Set("cursor", page.Meta.Links.Next)
	}
}

func (v vultrBook) records(ctx context.Context, zone, name string) (out []record, err error) {
	q := url.Values{"per_page": {"500"}}
	for {
		var page struct {
			Records []vultrBookLine
			Meta    vultrNamesMeta
		}
		if err := v.do(ctx, "GET", vultrNamesPath(zone), q, nil, &page); err != nil {
			return nil, err
		}
		for _, l := range page.Records {
			r := record{Type: l.Type, Name: full(zone, l.Name), Value: l.Data, TTL: l.TTL, id: l.ID}
			if !strings.EqualFold(r.Name, name) {
				continue
			}
			switch r.Type {
			case "TXT":
				r.Value = unquoted(l.Data)
			case "CNAME":
				r.Value = strings.TrimSuffix(l.Data, ".")
			case "A", "AAAA":
			default:
				continue
			}
			out = append(out, r)
		}
		if page.Meta.Links.Next == "" {
			return out, nil
		}
		q.Set("cursor", page.Meta.Links.Next)
	}
}

func (v vultrBook) add(ctx context.Context, zone string, r record) error {
	l := vultrBookLine{Type: r.Type, Name: under(zone, r.Name, ""), Data: r.Value, TTL: r.TTL}
	if r.Type == "TXT" { // without the marks Vultr refuses it: "Record data must be enclosed in quotes"
		l.Data = `"` + strings.ReplaceAll(r.Value, `"`, `\"`) + `"`
	}
	return v.do(ctx, "POST", vultrNamesPath(zone), nil, l, nil)
}

// drop looks first, also when it was given an ID: somebody may have changed that line at Vultr since, and then it is
// no longer ours.
func (v vultrBook) drop(ctx context.Context, zone string, r record) error {
	all, err := v.records(ctx, zone, r.Name)
	if refused(err).Status == http.StatusNotFound {
		return nil // the domain is gone from this account, and all its records with it
	}
	if err != nil {
		return err
	}
	id := ""
	for _, x := range all {
		if x.same(r) && (id == "" || x.id == r.id) {
			id = x.id
		}
	}
	if id == "" {
		return nil
	}
	err = v.do(ctx, "DELETE", vultrNamesPath(zone)+"/"+url.PathEscape(id), nil, nil, nil)
	if refused(err).Status == http.StatusNotFound {
		return nil
	}
	return err
}
