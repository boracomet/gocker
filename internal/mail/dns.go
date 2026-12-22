package mail

import (
	"context"
	"errors"
	"net"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/httpx"
)

const (
	dnsOK      = "ok"
	dnsWarn    = "warn"
	dnsBad     = "bad"
	dnsUnknown = "unknown"
)

type resolver interface {
	LookupMX(ctx context.Context, name string) ([]*net.MX, error)
	LookupTXT(ctx context.Context, name string) ([]string, error)
}

type record struct {
	Type  string `json:"type"`
	Name  string `json:"name"`
	Value string `json:"value"`
}

type dnsCheck struct {
	ID         string    `json:"id"`
	Status     string    `json:"status"`
	Found      []string  `json:"found"`
	Title      core.Text `json:"title"`
	Explain    core.Text `json:"explain"`
	Suggestion *record   `json:"suggestion"`
}

func (s *Service) getDNS(c *gin.Context) {
	domain := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(c.Query("domain")), "."))
	if !validDomain(domain) {
		httpx.Fail(c, core.Bad("domain", "bad_domain", core.T("Write a domain name such as example.com.", "example.com gibi bir alan adı yazın.")))
		return
	}
	selector := strings.ToLower(strings.TrimSpace(c.Query("selector")))
	if selector != "" && (len(selector) > 63 || !validHost(selector)) {
		httpx.Fail(c, core.Bad("selector", "bad_selector", core.T("A DKIM selector is a short name your mail provider shows you.", "DKIM seçicisi, e-posta sağlayıcınızın gösterdiği kısa bir addır.")))
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 8*time.Second)
	defer cancel()
	httpx.OK(c, gin.H{"items": s.checkDomain(ctx, domain, selector)})
}

func validDomain(d string) bool {
	dot := strings.LastIndexByte(d, '.')
	// The last label of a domain holds a letter; that also rules out IP addresses.
	return dot > 0 && validHost(d) && !strings.Contains(d, "_") && strings.ContainsAny(d[dot+1:], "abcdefghijklmnopqrstuvwxyz")
}

func (s *Service) checkDomain(ctx context.Context, domain, selector string) []dnsCheck {
	checks := make([]dnsCheck, 4)
	var wg sync.WaitGroup
	wg.Go(func() { checks[0] = s.checkMX(ctx, domain) })
	wg.Go(func() { checks[1] = s.checkSPF(ctx, domain) })
	wg.Go(func() { checks[2] = s.checkDKIM(ctx, domain, selector) })
	wg.Go(func() { checks[3] = s.checkDMARC(ctx, domain) })
	wg.Wait()
	return checks
}

// missing reports whether the name server answered that there is nothing.
func missing(err error) bool {
	var d *net.DNSError
	return errors.As(err, &d) && d.IsNotFound
}

func result(id string, title core.Text) dnsCheck {
	return dnsCheck{ID: id, Title: title, Found: []string{}}
}

func (d dnsCheck) set(status string, explain core.Text) dnsCheck {
	d.Status, d.Explain = status, explain
	return d
}

func (d dnsCheck) unknown() dnsCheck {
	return d.set(dnsUnknown, core.T("We could not ask the name server right now. Try again in a few minutes.",
		"Ad sunucusuna şu anda soramadık. Birkaç dakika sonra yeniden deneyin."))
}

func (s *Service) checkMX(ctx context.Context, domain string) dnsCheck {
	d := result("mx", core.T("Receiving mail (MX)", "E-posta alma (MX)"))
	mx, err := s.resolver.LookupMX(ctx, domain)
	for _, m := range mx {
		if m.Host != "." {
			d.Found = append(d.Found, strings.TrimSuffix(m.Host, "."))
		}
	}
	switch {
	case len(d.Found) > 0:
		return d.set(dnsOK, core.T("This domain can receive mail.", "Bu alan adı e-posta alabiliyor."))
	case err != nil && !missing(err):
		return d.unknown()
	}
	return d.set(dnsWarn, core.T("This domain cannot receive mail, so replies get lost and some providers trust it less. Your mail provider tells you which MX record to add.",
		"Bu alan adı e-posta alamıyor; yanıtlar kaybolur ve bazı sağlayıcılar ona daha az güvenir. Hangi MX kaydını ekleyeceğinizi e-posta sağlayıcınız söyler."))
}

// txt returns the records of a name that start with prefix; a missing name is an empty answer.
func (s *Service) txt(ctx context.Context, name, prefix string) ([]string, error) {
	all, err := s.resolver.LookupTXT(ctx, name)
	if err != nil && !missing(err) {
		return nil, err
	}
	found := []string{}
	for _, r := range all {
		if len(r) >= len(prefix) && strings.EqualFold(r[:len(prefix)], prefix) {
			found = append(found, r)
		}
	}
	return found, nil
}

// shown shortens records for the page.
func shown(records []string) []string {
	out := []string{}
	for _, r := range records {
		out = append(out, r[:min(len(r), 1000)])
	}
	return out
}

// tag reads one "name=value" pair of a DKIM or DMARC record.
func tag(record, name string) (string, bool) {
	for _, part := range strings.Split(record, ";") {
		k, v, ok := strings.Cut(part, "=")
		if ok && strings.EqualFold(strings.TrimSpace(k), name) {
			return strings.TrimSpace(v), true
		}
	}
	return "", false
}
