package cloudflare

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/netip"
	"slices"
	"strings"
	"time"

	"github.com/boracomet/gocker/internal/core"
)

const mark = "Gocker " // begins the comment of every record we make; the panel's own sign follows

var (
	errNotCovered = core.Bad("host", "not_at_cloudflare", core.T(
		"This name belongs to no domain of the connected Cloudflare account.",
		"Bu ad, bağlı Cloudflare hesabındaki hiçbir alan adına ait değil."))
	errNoAddress = core.Conflict("no_public_address", core.T(
		"We cannot see a public address of this machine; it is probably behind a router. Choose the permanent tunnel instead.",
		"Bu makinenin dış adresi görülemiyor; büyük olasılıkla bir yönlendiricinin arkasında. Bunun yerine kalıcı tüneli seçin."))
)

// zoneOf finds the domain a name belongs to; the longest one wins.
func (s *Service) zoneOf(host string) (zone, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var best zone
	for _, z := range s.state.Zones {
		if (host == z.Name || strings.HasSuffix(host, "."+z.Name)) && len(z.Name) > len(best.Name) {
			best = z
		}
	}
	return best, best.ID != ""
}

// Covers tells whether a name belongs to a connected domain.
func (s *Service) Covers(host string) bool {
	_, ok := s.zoneOf(host)
	return ok
}

// Lead makes a name lead to IP addresses. A record that somebody else made is only replaced when that is wanted.
func (s *Service) Lead(ctx context.Context, host string, ips []string, replace bool) error {
	var want []record
	for _, text := range ips {
		ip, err := netip.ParseAddr(text)
		if err != nil {
			continue
		}
		kind := "A"
		if ip.Is6() {
			kind = "AAAA"
		}
		want = append(want, record{Type: kind, Content: ip.String()})
	}
	if len(want) == 0 {
		return errNoAddress
	}
	return s.settle(ctx, host, want, replace)
}

// settle brings the addresses of a name into the wanted form.
func (s *Service) settle(ctx context.Context, host string, want []record, replace bool) error {
	z, ok := s.zoneOf(host)
	c := s.client()
	if !ok || c == nil {
		return errNotCovered
	}
	s.records.Lock()
	defer s.records.Unlock()
	have, err := c.records(ctx, z.ID, host)
	if err != nil {
		return known(err)
	}
	var drop []record
	var strange []string
	for _, r := range have {
		if r.Type != "A" && r.Type != "AAAA" && r.Type != "CNAME" {
			continue // mail and the like is none of our business
		}
		if i := slices.IndexFunc(want, func(w record) bool {
			return w.Type == r.Type && strings.EqualFold(w.Content, r.Content) && w.Proxied == r.Proxied
		}); i >= 0 {
			want = slices.Delete(want, i, i+1)
			continue
		}
		drop = append(drop, r)
		if r.Comment != s.sign() {
			strange = append(strange, r.Content)
		}
	}
	if len(strange) > 0 && !replace {
		return core.Conflict("record_exists", core.Tf(
			"At Cloudflare this name already leads to %s. Replacing that takes whatever is there offline under this name.",
			"Cloudflare'de bu ad zaten %s adresine götürüyor. Değiştirirseniz orada ne varsa bu adla artık açılmaz.", strings.Join(strange, ", ")))
	}
	var add []record
	for _, r := range want {
		r.Name, r.TTL, r.Comment = host, 1, s.sign()
		i := slices.IndexFunc(drop, func(d record) bool { return d.Type == r.Type })
		if i < 0 {
			add = append(add, r)
			continue
		}
		if err := c.changeRecord(ctx, z.ID, drop[i].ID, r); err != nil {
			return known(err)
		}
		drop = slices.Delete(drop, i, i+1)
	}
	alias := func(r record) bool { return r.Type == "CNAME" }
	if !slices.ContainsFunc(add, alias) && !slices.ContainsFunc(drop, alias) {
		if err := c.addRecords(ctx, z.ID, add); err != nil {
			return known(err)
		}
		add = nil
	}
	for i, r := range drop {
		if err := c.dropRecord(ctx, z.ID, r.ID); err != nil {
			return known(errors.Join(err, c.putBack(ctx, z.ID, drop[:i])))
		}
	}
	// A CNAME stands alone, so here the old one had to go first.
	if err := c.addRecords(ctx, z.ID, add); err != nil {
		return known(errors.Join(err, c.putBack(ctx, z.ID, drop)))
	}
	return nil
}

func (c *client) addRecords(ctx context.Context, zone string, list []record) error {
	for _, r := range list {
		if _, err := c.addRecord(ctx, zone, r); err != nil {
			return err
		}
	}
	return nil
}

// putBack makes records again that were dropped for others that could not be made.
func (c *client) putBack(ctx context.Context, zone string, list []record) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	return c.addRecords(ctx, zone, list)
}

// Forget removes the records we made for a name. Others stay.
func (s *Service) Forget(ctx context.Context, host string) error {
	z, ok := s.zoneOf(host)
	c := s.client()
	if !ok || c == nil {
		return nil
	}
	s.records.Lock()
	defer s.records.Unlock()
	have, err := c.records(ctx, z.ID, host)
	if err != nil {
		return known(err)
	}
	for _, r := range have {
		if r.Comment == s.sign() {
			err = errors.Join(err, c.dropRecord(ctx, z.ID, r.ID))
		}
	}
	return err
}

// Prove shows a text under a name for as long as the certificate authority needs to see it.
func (s *Service) Prove(ctx context.Context, host, text string) (undo func(), err error) {
	z, ok := s.zoneOf(host)
	c := s.client()
	if !ok || c == nil {
		return nil, errNotCovered
	}
	name := "_acme-challenge." + strings.TrimPrefix(host, "*.") // the same for a name with a star
	id, err := c.addRecord(ctx, z.ID, record{Type: "TXT", Name: name, Content: `"` + text + `"`, TTL: 60, Comment: s.sign()})
	if err != nil {
		return nil, known(err)
	}
	undo = func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		if err := c.dropRecord(ctx, z.ID, id); err != nil {
			slog.Warn("a record for a certificate was not removed", "name", name, "err", err)
		}
	}
	// The authority asks only once, so it is not called before Cloudflare's own servers know the record.
	for end := time.Now().Add(s.tm.spread); time.Now().Before(end); {
		if s.visible(ctx, z.Servers, name, text) {
			return undo, nil
		}
		select {
		case <-ctx.Done():
			undo()
			return nil, ctx.Err()
		case <-time.After(s.tm.look):
		}
	}
	return undo, nil // perhaps this machine may not ask other name servers
}

// seen asks the name servers of a domain for a record. All of them have to know it.
func seen(ctx context.Context, servers []string, name, text string) bool {
	for _, server := range servers {
		r := net.Resolver{PreferGo: true, Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
			d := net.Dialer{Timeout: 3 * time.Second}
			return d.DialContext(ctx, network, net.JoinHostPort(server, "53"))
		}}
		ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		found, err := r.LookupTXT(ctx, name+".")
		cancel()
		if err != nil || !slices.Contains(found, text) {
			return false
		}
	}
	return len(servers) > 0
}

// known makes an error of the API readable.
func known(err error) error {
	var e *core.Error
	var a *apiError
	if err == nil || errors.As(err, &e) || !errors.As(err, &a) {
		return err
	}
	return core.Conflict("cloudflare_refused", core.Tf("Cloudflare refused this: %s", "Cloudflare bunu reddetti: %s", a.Text)).With(err)
}
