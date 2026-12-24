package rent

import (
	"context"
	"strings"
)

// Many companies that rent out servers, and those that sell names, also keep the DNS of a domain. With the key of such
// an account Gocker makes a name lead to an app, and proves to the certificate authority that the name is ours.

// book is the DNS of one account. It keeps nothing: which records are ours is written down by the caller.
type book interface {
	// try tells whether the key works and may change records. It changes nothing.
	try(ctx context.Context) error
	// zones lists the domains the account looks after, in small letters and without a point at the end: "example.com".
	zones(ctx context.Context) ([]string, error)
	// records returns what stands under exactly this full name, of the kinds A, AAAA, CNAME and TXT. Others are left out.
	records(ctx context.Context, zone, name string) ([]record, error)
	// add writes one record beside those that are there. Two texts under one name are usual: a certificate for a name
	// and one for all names below it are proven at the same moment.
	add(ctx context.Context, zone string, r record) error
	// drop deletes this one record and leaves all others alone, also those with the same name. When there is none, that
	// is no error.
	drop(ctx context.Context, zone string, r record) error
}

// record is one line in the DNS of a domain.
type record struct {
	Type  string // A, AAAA, CNAME or TXT
	Name  string // the full name: "shop.example.com", "example.com" itself or "*.example.com"
	Value string // an address, a name without a point at the end, or a text without quotation marks
	TTL   int    // seconds; where the company wants more, its least value counts
	id    string // what the company calls it, when it needs that to delete it
}

// same tells whether two records say the same, however long they are remembered.
func (r record) same(o record) bool {
	a, b := r.Value, o.Value
	if r.Type == "CNAME" {
		a, b = strings.TrimSuffix(a, "."), strings.TrimSuffix(b, ".")
	}
	return r.Type == o.Type && strings.EqualFold(r.Name, o.Name) && (a == b || r.Type != "TXT" && strings.EqualFold(a, b))
}

// under returns a full name as it stands inside its domain: "shop" for shop.example.com, and apex for the domain itself.
func under(zone, name, apex string) string {
	if strings.EqualFold(zone, name) {
		return apex
	}
	return strings.TrimSuffix(name, "."+zone)
}

// full is the other way round. It understands every way in which companies write the domain itself.
func full(zone, short string) string {
	short = strings.ToLower(strings.TrimSuffix(short, "."))
	switch {
	case short == "" || short == "@" || short == zone:
		return zone
	case strings.HasSuffix(short, "."+zone):
		return short
	}
	return short + "." + zone
}

// unquoted takes the quotation marks off a text record. A long text comes in several pieces.
func unquoted(v string) string {
	v = strings.TrimSpace(v)
	if len(v) < 2 || v[0] != '"' || v[len(v)-1] != '"' {
		return v
	}
	return strings.ReplaceAll(strings.Join(strings.Split(v[1:len(v)-1], `" "`), ""), `\"`, `"`)
}
