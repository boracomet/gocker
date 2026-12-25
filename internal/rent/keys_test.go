package rent

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/boracomet/gocker/internal/core"
)

// bothTrials are the companies that rent out servers and keep DNS too, each with the copies of its two APIs.
func bothTrials() map[string]struct {
	servers trial
	names   namesTrial
} {
	return map[string]struct {
		servers trial
		names   namesTrial
	}{
		"azure":        {azureTrial(newAzureCopy), azureNamesTrial(nil)},
		"digitalocean": {oceanTrial, digitaloceanNamesTrial(nil)},
		"gcore":        {gcoreTrial(nil), gcoreNamesTrial(gcoreNamesNew)},
		"google":       {googleTrial(nil), namesTrial{kind: googleCloud, good: googleNamesFile(googleNamesKeys()[0]), wrong: googleNamesFile(googleNamesKeys()[1]), serve: googleNamesServe}},
		"hetzner":      {hetznerTrial(func(t *testing.T) replica { return newHetznerCopy(t) }), hetznerNamesTrial},
		"linode":       {linodeTrial(), linodeBookTrial(newLinodeBookCopy())},
		"ovh":          {ovhTrial(nil), namesTrial{kind: ovh, good: ovhNamesKey, wrong: key{"app": "AAAAAAAAAAAAAAAA", "secret": "x", "consumer": "x", "where": "eu"}, serve: func(t *testing.T) namesReplica { return ovhNamesNew(t) }}},
		"scaleway":     {scwTrial(), scalewayNamesTrial},
		"vultr":        {vultrTrial, vultrNamesTrial(nil)},
	}
}

const (
	mayRent  = 1 << iota // the key may open servers
	mayNames             // it may change names
)

// oneKey is a company with one key whose rights a test can change. Everything else is the company as it is.
func oneKey(t *testing.T, servers trial, names namesTrial, may *atomic.Int32) *kind {
	web := func(h http.Handler) string {
		s := httptest.NewServer(h)
		t.Cleanup(s.Close)
		return s.URL
	}
	k, at, dns := *servers.kind, web(servers.serve(t)), web(names.serve(t))
	k.open = func(typed key, _ string, c *http.Client) (company, error) {
		use := key{}
		for id, v := range map[bool]key{true: servers.good, false: servers.wrong}[may.Load()&mayRent != 0] {
			use[id] = v
		}
		for _, f := range k.Fields {
			if f.Only != "" {
				use[f.ID] = typed[f.ID]
			}
		}
		return servers.kind.open(use, at, c)
	}
	k.names = func(_ key, _ string, c *http.Client) (book, error) {
		return names.kind.names(map[bool]key{true: names.good, false: names.wrong}[may.Load()&mayNames != 0], dns, c)
	}
	return &k
}

// A key may be for servers, for names or for both, and people connect it on the page for either.
func TestWhatAKeyCanDo(t *testing.T) {
	for id, x := range bothTrials() {
		t.Run(id, func(t *testing.T) {
			d := newDesk(t)
			d.who.Caps = append(d.who.Caps, core.CapSettings)
			var may atomic.Int32
			k := oneKey(t, x.servers, x.names, &may)
			d.s.kinds = append(d.s.kinds, k)
			all, short := form{}, form{} // a key with everything, and what is asked of somebody who only wants names
			for _, f := range k.Fields {
				all[f.ID] = x.servers.good[f.ID]
				if f.Only == "" {
					short[f.ID] = all[f.ID]
				}
			}
			for _, names := range []bool{false, true} {
				may.Store(0)
				d.want("POST", "/rent/accounts", form{"company": id, "names": names, "key": all}, nil, 400, "bad_key")
			}
			type answer struct {
				Item account
				Can  []core.Text
			}
			connect := func(names bool, rights int32, key form) (a answer) {
				t.Helper()
				may.Store(rights)
				d.want("POST", "/rent/accounts", form{"company": id, "names": names, "key": key}, &a, 200, "")
				return a
			}
			is := func(a answer, servers, names bool, said string) {
				t.Helper()
				if a.Item.Servers != servers || a.Item.Names != names || names != slices.Contains(a.Item.Zones, "example.com") {
					t.Errorf("servers %v, names %v: %+v", servers, names, a.Item)
				}
				var all []string
				for _, s := range a.Can {
					all = append(all, s.EN)
				}
				if got := strings.Join(all, " "); !strings.HasPrefix(got, said) || strings.Contains(got, "accept this key") != (len(all) > 2) {
					t.Errorf("people read %q", got)
				}
			}
			gone := func(a answer) { t.Helper(); d.want("DELETE", "/rent/accounts/"+a.Item.ID, nil, nil, 200, "") }

			for _, names := range []bool{false, true} {
				a := connect(names, mayRent|mayNames, all)
				is(a, true, true, "The key can open servers. The key can change the DNS")
				d.want("GET", "/rent/accounts/"+a.Item.ID+"/offers", nil, nil, 200, "")
				gone(a)
			}

			lone := "The key cannot open servers. The key can change"
			if len(short) < len(all) {
				lone = "The key can change" // nobody asked for what servers need, so nobody knows about them
			}
			a := connect(true, mayNames, short)
			is(a, false, true, lone)
			gone(a)

			a = connect(true, mayRent, all)
			is(a, true, false, "The key can open servers. The key cannot change the DNS of domains. "+a.Can[2].EN)
			gone(a)

			// An account for servers, as every one was before: names come when somebody asks after the company gave the right.
			a = connect(false, mayRent, all)
			is(a, true, false, "The key can open servers. The key cannot change")
			d.want("POST", "/rent/accounts/"+a.Item.ID+"/zones", nil, nil, 400, "bad_key")
			may.Store(mayRent | mayNames)
			var later answer
			d.want("POST", "/rent/accounts/"+a.Item.ID+"/zones", nil, &later, 200, "")
			is(later, true, true, "")
			gone(a)

			// The other way round.
			a = connect(false, mayNames, all)
			is(a, false, true, "The key cannot open servers. "+a.Can[1].EN+" The key can change")
			d.want("GET", "/rent/accounts/"+a.Item.ID+"/offers", nil, nil, 400, "bad_key")
			may.Store(mayRent | mayNames)
			d.want("GET", "/rent/accounts/"+a.Item.ID+"/offers", nil, nil, 200, "")
			if now, err := d.s.account(t.Context(), a.Item.ID); err != nil || !now.Servers || !now.Names {
				t.Errorf("%+v %v", now, err)
			}
			gone(a)

			if len(short) == len(all) {
				return
			}
			a = connect(true, mayRent|mayNames, short)
			is(a, false, true, lone)
			d.want("GET", "/rent/accounts/"+a.Item.ID+"/offers", nil, nil, 400, "key_missing")
			d.want("POST", "/rent/accounts", form{"company": id, "key": all}, nil, 409, "account_known")
			d.want("POST", "/rent/accounts", form{"company": id, "key": short}, nil, 400, "key_missing")
			d.want("PATCH", "/rent/accounts/"+a.Item.ID, form{"key": all}, &a, 200, "")
			is(a, true, true, "The key can open servers. The key can change")
			d.want("GET", "/rent/accounts/"+a.Item.ID+"/offers", nil, nil, 200, "")
		})
	}
}

// Whoever wants names reads nothing that is only for servers, and nobody reads the same step twice.
func TestStepsToAKey(t *testing.T) {
	for _, k := range companies {
		seen, count, before := map[string]bool{}, map[string]int{}, ""
		for _, s := range k.steps() {
			if before == forNames && s.Only == forServers { // Azure: "There" would be the page of a domain
				t.Errorf("%s: %q comes after a step for names", k.ID, s.Text.EN)
			}
			before = s.Only
			if seen[s.Text.EN] {
				t.Errorf("%s says twice: %s", k.ID, s.Text.EN)
			}
			seen[s.Text.EN] = true
			count[s.Only]++
			if k.open == nil || k.names == nil {
				continue
			}
			for _, list := range []struct {
				only  string
				steps []core.Text
			}{{forServers, k.Steps}, {forNames, k.NSteps}} {
				in := k.NSteps == nil || slices.ContainsFunc(list.steps, func(t core.Text) bool { return t.EN == s.Text.EN })
				if in != (s.Only == "" || s.Only == list.only) {
					t.Errorf("%s: %q is for %q", k.ID, s.Text.EN, s.Only)
				}
			}
		}
		if len(seen) != len(k.Steps)+count[forNames] || k.NSteps != nil && len(seen) != len(k.NSteps)+count[forServers] {
			t.Errorf("%s: %d steps, %v", k.ID, len(seen), count)
		}
	}
	for id := range bothTrials() {
		if i := slices.IndexFunc(companies, func(k *kind) bool { return k.ID == id }); i < 0 || companies[i].open == nil || companies[i].names == nil {
			t.Errorf("%s is not connected for both", id)
		}
	}
}

// newBoth is a desk with a company that does both: Acme rents out its servers, Zonery keeps its names.
func newBoth(t *testing.T) (*desk, *zonery) {
	t.Helper()
	d, z := newZones(t)
	for token := range acmeOwners {
		z.owns[token] = []string{"example.com"}
	}
	k := d.acme.kind()
	k.ID, k.Name, k.names, k.Fields[1].Only = "both", "Both", z.kind().names, forServers
	d.kinds = append(d.kinds, k)
	d.close()
	d.start(z)
	return d, z
}

func (d *desk) both(names bool, token string) (a account, said string) {
	d.t.Helper()
	var got struct {
		Item account
		Can  []core.Text
	}
	d.want("POST", "/rent/accounts", form{"company": "both", "names": names, "key": form{"token": token, "project": "7"}}, &got, 200, "")
	for _, s := range got.Can {
		said += s.EN + " "
	}
	return got.Item, strings.TrimSpace(said)
}

// What was not found out is not called a no, and a key is not kept as long as nobody knows about what it was meant for.
func TestAKeyNobodyKnowsYet(t *testing.T) {
	d, z := newBoth(t)
	in := form{"company": "both", "key": form{"token": "token-of-anna-1", "project": "7"}}
	d.acme.on("check", acmeFails(acmeCut))
	d.want("POST", "/rent/accounts", in, nil, 503, "company_away")
	d.acme.on("check", nil)
	z.on("try", acmeFails(acmeCut))
	in["names"] = true
	d.want("POST", "/rent/accounts", in, nil, 503, "company_away")
	a, said := d.both(false, "token-of-anna-1")
	is(t, "said", said, "The key can open servers. Whether the key can change the DNS of domains could not be checked.")
	z.on("try", nil)
	path := "/rent/accounts/" + a.ID
	d.want("POST", path+"/zones", nil, &struct{}{}, 200, "")

	// Another key takes nothing away that nobody looked at.
	z.on("try", acmeFails(acmeCut))
	d.want("PATCH", path, form{"key": form{"token": "token-of-anna-2", "project": "7"}}, nil, 200, "")
	d.acme.on("check", acmeFails(acmeCut))
	z.on("try", nil)
	d.want("PATCH", path, form{"names": true, "key": form{"token": "token-of-anna-1", "project": "7"}}, nil, 200, "")
	if now, err := d.s.account(t.Context(), a.ID); err != nil || !now.Servers || !now.Names || len(now.Zones) != 1 {
		t.Errorf("%+v %v", now, err)
	}
}

// An account from before looks after no domain until somebody wants it, however often domains are used.
func TestAccountFromBefore(t *testing.T) {
	d, z := newBoth(t)
	z.on("try", acmeFails(acmeNo(403, "")))
	a, _ := d.both(false, "token-of-anna-1")
	z.on("try", nil)
	before := z.called("zones")
	d.s.names.changed()
	if d.s.names.Covers("shop.example.com") || len(d.s.names.Zones()) != 0 {
		t.Error("it looks after domains")
	}
	d.s.names.mu.Lock()
	wanted := d.s.names.wanted
	d.s.names.mu.Unlock()
	if wanted || z.called("zones") != before {
		t.Error("the company was asked for domains by itself")
	}
	d.want("GET", "/rent/accounts/"+a.ID+"/offers", nil, nil, 200, "")

	// A key that may only look at domains gets none either.
	z.on("try", acmeFails(acmeNo(403, "")))
	d.want("POST", "/rent/accounts/"+a.ID+"/zones", nil, nil, 409, "key_rights")
	z.on("try", nil)
	d.want("POST", "/rent/accounts/"+a.ID+"/zones", nil, nil, 200, "")
	if !d.s.names.Covers("shop.example.com") {
		t.Error("it does not look after domains")
	}
}

// Records we made must not be left without a key, and neither must servers.
func TestAnotherKeyThatCanDoLess(t *testing.T) {
	d, z := newBoth(t)
	a, _ := d.both(true, "token-of-anna-1")
	path, next := "/rent/accounts/"+a.ID, form{"token": "token-of-anna-2", "project": "7"}
	if err := d.s.names.Lead(t.Context(), "shop.example.com", []string{"203.0.113.1"}, false); err != nil {
		t.Fatal(err)
	}
	z.on("try", acmeFails(acmeNo(403, "")))
	d.want("PATCH", path, form{"key": next}, nil, 409, "names_in_use")
	z.on("try", nil)
	if _, err := d.st.DB.Exec(`DELETE FROM rent_records`); err != nil {
		t.Fatal(err)
	}
	z.on("try", acmeFails(acmeNo(403, "")))
	d.want("PATCH", path, form{"key": next}, nil, 200, "")
	if d.s.names.Covers("shop.example.com") {
		t.Error("a key without the right still counts for its domains")
	}
	z.on("try", nil)
	d.want("PATCH", path, form{"names": true, "key": form{"token": "token-of-anna-1"}}, nil, 200, "")
	d.want("GET", path+"/offers", nil, nil, 400, "key_missing")
	d.want("PATCH", path, form{"key": next}, nil, 200, "")
	d.buy(a.ID, "shop")
	d.rest()
	d.want("PATCH", path, form{"names": true, "key": form{"token": "token-of-anna-1"}}, nil, 400, "key_missing")

	// It still sees the server and changes names, but could not delete the server any more.
	d.acme.on("check", acmeFails(acmeNo(403, "")))
	for _, names := range []bool{false, true} {
		d.want("PATCH", path, form{"names": names, "key": form{"token": "token-of-anna-1", "project": "7"}}, nil, 409, "key_rights")
	}
}

// A key for other domains leaves our records behind too. A domain that went away from the company holds nobody up.
func TestAnotherKeyForOtherDomains(t *testing.T) {
	d, z := newBoth(t)
	a, _ := d.both(true, "token-of-anna-1")
	path, next := "/rent/accounts/"+a.ID, form{"names": true, "key": form{"token": "token-of-anna-2", "project": "7"}}
	if err := d.s.names.Lead(t.Context(), "shop.example.com", []string{"203.0.113.1"}, false); err != nil {
		t.Fatal(err)
	}
	owns := func(token, zone string) { z.mu.Lock(); defer z.mu.Unlock(); z.owns[token] = []string{zone} }
	owns("token-of-anna-2", "example.org")
	d.want("PATCH", path, next, nil, 409, "names_in_use")
	owns("token-of-anna-1", "example.org")
	d.want("POST", path+"/zones", nil, nil, 200, "")
	d.want("PATCH", path, next, nil, 200, "")
}

// Whoever only looks after the settings connects names, and learns nothing about servers.
func TestNamesWithoutTheRightToServers(t *testing.T) {
	d, z := newBoth(t)
	d.who.Caps = []core.Cap{core.CapSettings}
	a, said := d.both(true, "token-of-anna-1")
	if a.Servers || !a.Names || said != "The key can change the DNS of your domains there." || d.acme.called("check") != 0 {
		t.Errorf("%+v %q", a, said)
	}
	z.on("try", acmeFails(acmeNo(403, "")))
	d.want("POST", "/rent/accounts", form{"company": "both", "names": true, "key": form{"token": "token-of-bert-1"}}, nil, 409, "key_rights")
	d.who.Caps = []core.Cap{core.CapServers}
	d.want("GET", "/rent/accounts/"+a.ID+"/offers", nil, nil, 200, "")

	// With a key that lacks the project it opens none, although nobody asked the company.
	d.who.Caps = []core.Cap{core.CapSettings}
	z.on("try", nil)
	d.want("PATCH", "/rent/accounts/"+a.ID, form{"key": form{"token": "token-of-anna-2"}}, nil, 200, "")
	if now, err := d.s.account(t.Context(), a.ID); err != nil || now.Servers {
		t.Errorf("%+v %v", now, err)
	}
}

// An account that is only for servers does not concern whoever only looks after the settings.
func TestServersWithoutTheRightToServers(t *testing.T) {
	d, z := newBoth(t)
	z.on("try", acmeFails(acmeNo(403, "")))
	a, _ := d.both(false, "token-of-anna-1")
	z.on("try", nil)
	d.who.Caps = []core.Cap{core.CapSettings}
	var got struct{ Accounts []account }
	d.want("GET", "/rent", nil, &got, 200, "")
	if len(got.Accounts) != 0 {
		t.Errorf("%+v", got.Accounts)
	}
	path := "/rent/accounts/" + a.ID
	d.want("PATCH", path, form{"name": "Mine"}, nil, 403, "forbidden")
	d.want("DELETE", path, nil, nil, 403, "forbidden")
	d.want("POST", path+"/zones", nil, nil, 404, "not_found")
	d.want("PUT", path+"/everyone", form{"on": true}, nil, 404, "not_found")
	d.who.Caps = []core.Cap{core.CapServers}
	d.want("POST", path+"/zones", nil, nil, 200, "")
	d.who.Caps = []core.Cap{core.CapSettings}
	d.want("PUT", path+"/everyone", form{"on": true}, nil, 200, "")
}
