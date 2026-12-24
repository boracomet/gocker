package shield

import (
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/lazyre"
)

var landCode = lazyre.New(`^[A-Z]{2}$`)

var (
	errStrength  = core.Bad("strength", "bad_strength", core.T("Choose calm, normal or strict.", "Gevşek, normal ya da sıkı seçeneklerinden birini seçin."))
	errCountries = core.Bad("countries", "bad_countries", core.T("Choose at least one country from the list.", "Listeden en az bir ülke seçin."))
	errCheck     = core.Bad("check", "bad_check", core.T("Choose when browsers are checked.", "Tarayıcıların ne zaman denetleneceğini seçin."))
	errPorts     = core.Bad("ports", "bad_ports", core.T("Write ports like 22, 80,443 or 8000-8010.", "Portları şöyle yazın: 22, 80,443 ya da 8000-8010."))
	errRules     = core.Bad("rules", "bad_rules", core.T("These rules are not complete or too many.", "Bu kurallar eksik ya da çok fazla."))
)

func errAddress(v string) error {
	return core.Bad("address", "bad_address", core.Tf("“%s” is not an IP address. It looks like 203.0.113.10, or 203.0.113.0/24 for a whole network.",
		"“%s” bir IP adresi değil. Şuna benzer: 203.0.113.10, bütün bir ağ için 203.0.113.0/24.", shorten(v)))
}

func shorten(v string) string {
	if utf8.RuneCountInString(v) > 60 {
		return string([]rune(v)[:60]) + "…"
	}
	return v
}

func (c *Countries) check() error {
	if c.List == nil {
		c.List = []string{}
	}
	if c.Mode == "" {
		c.Mode = countriesOff
	}
	slices.Sort(c.List)
	c.List = slices.Compact(c.List)
	bad := slices.ContainsFunc(c.List, func(code string) bool { return !landCode.MatchString(code) })
	if bad || len(c.List) > 260 || !slices.Contains([]string{countriesOff, countriesBlock, countriesOnly}, c.Mode) || c.Mode != countriesOff && len(c.List) == 0 {
		return errCountries
	}
	return nil
}

// check refuses what makes no sense and prepares the rest for quick use.
func (s *Settings) check() error {
	if _, ok := strengths[s.Strength]; !ok {
		return errStrength
	}
	if err := s.Countries.check(); err != nil {
		return err
	}
	if s.Always == nil {
		s.Always = []string{}
	}
	if s.Apps == nil {
		s.Apps = map[string]AppRule{}
	}
	if len(s.Always) > 200 || len(s.Apps) > 2000 {
		return errRules
	}
	s.always = nil
	for i, v := range s.Always {
		p, err := parseNet(v)
		if err != nil {
			return errAddress(v)
		}
		s.Always[i] = show(p)
		s.always = append(s.always, p)
	}
	s.lands = map[string]land{"": s.Countries.land()}
	for id, r := range s.Apps {
		if r.Check == "" {
			r.Check = checkAuto
		}
		if !slices.Contains([]string{checkAuto, checkAlways, checkNever}, r.Check) {
			return errCheck
		}
		if r.Countries != nil {
			if err := r.Countries.check(); err != nil {
				return err
			}
			s.lands[id] = r.Countries.land()
		}
		if s.Apps[id] = r; r.Countries == nil && r.Check == checkAuto {
			delete(s.Apps, id)
		}
	}
	return nil
}

func (w *Wall) check() error {
	if w.Rest == "" {
		w.Rest = restClosed
	}
	if w.Rules == nil {
		w.Rules = []Rule{}
	}
	if w.Rest != restClosed && w.Rest != restOpen || len(w.Rules) > maxRules {
		return errRules
	}
	for i := range w.Rules {
		if err := w.Rules[i].check(); err != nil {
			return err
		}
	}
	return nil
}

func (r *Rule) check() error {
	if r.Proto != "tcp" && r.Proto != "udp" || utf8.RuneCountInString(r.Note) > 60 || len(r.From) > 100 {
		return errRules
	}
	r.ports = nil
	for part := range strings.SplitSeq(strings.ReplaceAll(r.Ports, " ", ""), ",") {
		first, last, isRange := strings.Cut(part, "-")
		a, err := strconv.ParseUint(first, 10, 16)
		b := a
		if err == nil && isRange {
			b, err = strconv.ParseUint(last, 10, 16)
		}
		if err != nil || a == 0 || b < a || len(r.ports) == 50 {
			return errPorts
		}
		if part = strconv.FormatUint(a, 10); b > a {
			part += "-" + strconv.FormatUint(b, 10)
		}
		r.ports = append(r.ports, part)
	}
	r.Ports = strings.Join(r.ports, ",")
	c := Countries{Mode: countriesBlock, List: r.Countries}
	if len(r.Countries) > 0 && c.check() != nil {
		return errCountries
	}
	if r.Countries = c.List; r.Countries == nil {
		r.Countries = []string{}
	}
	if r.From == nil {
		r.From = []string{}
	}
	r.from = nil
	for i, v := range r.From {
		p, err := parseNet(v)
		if err != nil {
			return errAddress(v)
		}
		r.From[i] = show(p)
		r.from = append(r.from, p)
	}
	r.Note = strings.TrimSpace(r.Note)
	return nil
}
