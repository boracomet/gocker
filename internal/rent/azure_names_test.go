package rent

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/boracomet/gocker/internal/core"
)

const azureNamesSub = "11112222-3333-4444-5555-666677778888"

var (
	azureNamesKind = &kind{ID: "azure", Name: "Microsoft Azure", Base: azureBookBase, names: azureNames, Fields: []Field{{ID: "tenant"}, {ID: "client"}, {ID: "secret", Secret: true}, {ID: "subscription"}}}
	azureNamesGood = key{"tenant": "aaaabbbb-0000-cccc-1111-dddd2222eeee", "client": "00001111-aaaa-2222-bbbb-3333cccc4444", "secret": "A1b~C2d+/&=", "subscription": azureNamesSub}
)

func azureNamesTrial(c *azureNamesCopy) namesTrial {
	wrong := key{"tenant": azureNamesGood["tenant"], "client": azureNamesGood["client"], "secret": "wrong~secret", "subscription": azureNamesSub}
	return namesTrial{kind: azureNamesKind, good: azureNamesGood, wrong: wrong, serve: func(*testing.T) namesReplica {
		if c != nil {
			return c
		}
		return newAzureNamesCopy()
	}}
}

func TestAzureNames(t *testing.T) { azureNamesTrial(nil).run(t) }

// azureNamesCopy answers as learn.microsoft.com/rest/api/dns (2018-05-01) and .../authorization/permissions show it.
type azureNamesCopy struct {
	mu     sync.Mutex
	zones  []*azureNamesZone
	rights map[string][]string // by scope: allowed actions, those after "!" are taken away. nil = may not ask
	etags  int
	first  func(r *http.Request) // runs before a change is looked at, without the lock
	no     string                // code with which every change is refused
	keep   bool                  // a lock of the kind CanNotDelete stands on every domain
	narrow bool                  // the list of a subscription is refused to a key that may read only single domains
	asked  []string
}

type azureNamesZone struct {
	id, name, kind string
	sets           map[string]*azureNamesSet // by "A/www"
}

type azureNamesSet struct {
	etag  string
	props map[string]any
}

func newAzureNamesCopy() *azureNamesCopy {
	c := &azureNamesCopy{rights: map[string][]string{}}
	com := c.zone("main", "example.com")
	c.zone("main", "example.org")
	c.allow("main", "Microsoft.Authorization/*/read", "Microsoft.Network/dnsZones/*")
	c.put(com, "MX/@", `{"TTL":3600,"MXRecords":[{"preference":10,"exchange":"mail.example.com"}]}`)
	c.put(com, "TXT/@", `{"TTL":3600,"TXTRecords":[{"value":["v=spf1 mx -all"]}]}`)
	c.put(com, "A/www", `{"TTL":3600,"ARecords":[{"ipv4Address":"203.0.113.9"}]}`)
	return c
}

func azureNamesGroup(g string) string {
	return "/subscriptions/" + azureNamesSub + "/resourceGroups/" + g
}

func (c *azureNamesCopy) allow(group string, actions ...string) {
	c.rights[strings.ToLower(azureNamesGroup(group))] = actions
}

func (c *azureNamesCopy) zone(group, name string) *azureNamesZone {
	z := &azureNamesZone{id: azureNamesGroup(group) + "/providers/Microsoft.Network/dnszones/" + name, name: name, kind: "Public", sets: map[string]*azureNamesSet{}}
	c.zones = append(c.zones, z)
	return z
}

func (c *azureNamesCopy) put(z *azureNamesZone, at, props string) {
	c.etags++
	s := &azureNamesSet{etag: fmt.Sprintf("etag-%d", c.etags)}
	if err := json.Unmarshal([]byte(props), &s.props); err != nil {
		panic(err)
	}
	z.sets[at] = s
}

func (c *azureNamesCopy) lines(zone string) (out []string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, z := range c.zones {
		if z.name != zone {
			continue
		}
		for at, s := range z.sets {
			kind, short, _ := strings.Cut(at, "/")
			for _, v := range azureNamesValues(kind, s.props) {
				out = append(out, full(zone, short)+" "+kind+" "+v)
			}
		}
	}
	return out
}

func azureNamesValues(kind string, props map[string]any) (out []string) {
	if one, ok := props["CNAMERecord"].(map[string]any); ok {
		return []string{one["cname"].(string)}
	}
	all, _ := props[kind+"Records"].([]any)
	for _, x := range all {
		switch x := x.(map[string]any); kind {
		case "A":
			out = append(out, x["ipv4Address"].(string))
		case "AAAA":
			out = append(out, x["ipv6Address"].(string))
		case "MX":
			out = append(out, fmt.Sprintf("%v %v", x["preference"], x["exchange"]))
		case "TXT":
			text := ""
			for _, part := range x["value"].([]any) {
				text += part.(string)
			}
			out = append(out, text)
		}
	}
	return out
}

func (c *azureNamesCopy) may(scope, action string) bool {
	scope = strings.ToLower(scope)
	for s, all := range c.rights {
		if scope != s && !strings.HasPrefix(scope, s+"/") {
			continue
		}
		yes, no := false, false
		for _, a := range all {
			a, not := strings.CutPrefix(a, "!")
			pre, post, star := strings.Cut(strings.ToLower(a), "*")
			fits := a == action || star && strings.HasPrefix(strings.ToLower(action), pre) && strings.HasSuffix(strings.ToLower(action), post)
			yes, no = yes || fits && !not, no || fits && not
		}
		if yes && !no {
			return true
		}
	}
	return false
}

func (c *azureNamesCopy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	say := func(status int, v any) {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(v)
	}
	no := func(status int, code, said string) {
		say(status, map[string]any{"error": map[string]any{"code": code, "message": said}})
	}
	if c.first != nil && (r.Method == http.MethodPut || r.Method == http.MethodDelete) {
		c.first(r)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.asked = append(c.asked, r.Method+" "+r.URL.Path)
	if r.URL.Path == "/"+azureNamesGood["tenant"]+"/oauth2/v2.0/token" {
		switch {
		case r.PostFormValue("grant_type") != "client_credentials", r.PostFormValue("scope") != "https://management.azure.com/.default":
			say(400, map[string]any{"error": "invalid_scope", "error_description": "AADSTS70011: The provided value for the input parameter 'scope' is not valid."})
		case r.PostFormValue("client_id") != azureNamesGood["client"], r.PostFormValue("client_secret") != azureNamesGood["secret"]:
			say(401, map[string]any{"error": "invalid_client", "error_description": "AADSTS7000215: Invalid client secret provided.\r\nTrace ID: 0"})
		default:
			say(200, map[string]any{"token_type": "Bearer", "expires_in": 3599, "access_token": "eyJ0"})
		}
		return
	}
	version := azureBookDNS
	if strings.HasSuffix(r.URL.Path, "/permissions") {
		version = azureBookRights
	} else if strings.HasPrefix(r.URL.Path, "/providers/Microsoft.ResourceGraph/") {
		version = "2021-03-01"
	}
	newer := r.URL.Query().Get("api-version") == "2023-07-01-preview" // the only one that knows links to Traffic Manager
	sub := "/subscriptions/" + azureNamesSub
	switch {
	case r.Header.Get("Authorization") != "Bearer eyJ0":
		no(401, "AuthenticationFailed", "Authentication failed.")
		return
	case r.URL.Query().Get("api-version") != version && !(newer && r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/dnszones/")):
		no(400, "InvalidApiVersionParameter", "The api-version is invalid.")
		return
	case r.Method == http.MethodPost && r.URL.Path == "/providers/Microsoft.ResourceGraph/resources":
		c.search(r, say, no)
		return
	case !strings.HasPrefix(r.URL.Path, sub+"/"):
		no(404, "SubscriptionNotFound", "The subscription could not be found.")
		return
	case r.URL.Path == sub+"/providers/Microsoft.Network/dnszones" && c.narrow && !c.may(sub, "Microsoft.Network/dnsZones/read"):
		no(403, "AuthorizationFailed", "The client does not have authorization to perform action 'Microsoft.Network/dnszones/read' over scope '"+sub+"'.")
		return
	case r.URL.Path == sub+"/providers/Microsoft.Network/dnszones":
		c.list(r, say)
		return
	}
	if scope, ok := strings.CutSuffix(r.URL.Path, "/providers/Microsoft.Authorization/permissions"); ok {
		if !c.may(scope, "Microsoft.Authorization/permissions/read") {
			no(403, "AuthorizationFailed", "The client does not have authorization to perform action 'Microsoft.Authorization/permissions/read'.")
			return
		}
		value := []any{}
		for s, all := range c.rights {
			if s != strings.ToLower(scope) && !strings.HasPrefix(strings.ToLower(scope), s+"/") {
				continue
			}
			yes, not := []string{}, []string{}
			for _, a := range all {
				if a, ok := strings.CutPrefix(a, "!"); ok {
					not = append(not, a)
				} else {
					yes = append(yes, a)
				}
			}
			value = append(value, map[string]any{"actions": yes, "notActions": not, "dataActions": []string{}, "notDataActions": []string{}})
		}
		say(200, map[string]any{"value": value})
		return
	}
	for _, z := range c.zones {
		if rest, ok := strings.CutPrefix(r.URL.Path, z.id+"/"); ok {
			c.set(r, z, rest, say, no)
			return
		}
	}
	no(404, "ResourceNotFound", "The Resource was not found.")
}

// list shows a hundred domains at a time, and only those the key may read.
func (c *azureNamesCopy) list(r *http.Request, say func(int, any)) {
	value, from := []any{}, 0
	if t := r.URL.Query().Get("$skipToken"); t != "" {
		from, _ = strconv.Atoi(t)
	}
	out := map[string]any{}
	for i := from; i < len(c.zones); i++ {
		if i == from+100 {
			out["nextLink"] = "https://management.azure.com" + r.URL.Path + "?" + url.Values{"api-version": {azureBookDNS}, "$skipToken": {strconv.Itoa(i)}}.Encode()
			break
		}
		if z := c.zones[i]; c.may(z.id, "Microsoft.Network/dnsZones/read") {
			value = append(value, map[string]any{"id": z.id, "name": z.name, "type": "Microsoft.Network/dnszones", "location": "global", "etag": "z", "properties": map[string]any{"zoneType": z.kind, "numberOfRecordSets": len(z.sets)}})
		}
	}
	out["value"] = value
	say(200, out)
}

// search is the Resource Graph: it shows what the key may read, and refuses when that is nothing.
func (c *azureNamesCopy) search(r *http.Request, say func(int, any), no func(int, string, string)) {
	var in struct {
		Subscriptions []string
		Query         string
		Options       map[string]int
	}
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil || !slices.Equal(in.Subscriptions, []string{azureNamesSub}) || !strings.HasPrefix(in.Query, "Resources | where type =~ 'Microsoft.Network/dnszones' | project ") || in.Options["$top"] != 1000 {
		no(400, "BadRequest", "Please provide below info when asking for support.")
		return
	}
	data := []any{}
	for _, z := range c.zones {
		if c.may(z.id, "Microsoft.Network/dnsZones/read") {
			data = append(data, map[string]any{"id": z.id, "name": z.name, "properties": map[string]any{"zoneType": z.kind}})
		}
	}
	if len(data) == 0 {
		no(403, "Forbidden", "No access to the subscriptions.")
		return
	}
	say(200, map[string]any{"totalRecords": len(data), "count": len(data), "resultTruncated": "false", "facets": []any{}, "data": data})
}

func (c *azureNamesCopy) set(r *http.Request, z *azureNamesZone, at string, say func(int, any), no func(int, string, string)) {
	kind, short, _ := strings.Cut(at, "/")
	verb := map[string]string{"GET": "read", "PUT": "write", "DELETE": "delete"}[r.Method]
	if !c.may(z.id, "Microsoft.Network/dnsZones/"+kind+"/"+verb) {
		no(403, "AuthorizationFailed", "The client does not have authorization to perform this action.")
		return
	}
	if strings.Contains(r.URL.EscapedPath(), "%2A") { // the description of the API says that this name is not encoded
		no(400, "BadRequest", "The name of the record set is invalid.")
		return
	}
	s := z.sets[at]
	show := func(status int, s *azureNamesSet) {
		props := map[string]any{"fqdn": full(z.name, short) + ".", "provisioningState": "Succeeded", "targetResource": map[string]any{}}
		for k, v := range s.props {
			if k != "trafficManagementProfile" || r.URL.Query().Get("api-version") != azureBookDNS {
				props[k] = v
			}
		}
		say(status, map[string]any{"id": z.id + "/" + at, "name": short, "type": "Microsoft.Network/dnszones/" + kind, "etag": s.etag, "properties": props})
	}
	if r.Method == http.MethodGet {
		if s == nil {
			no(404, "NotFound", "The resource record '"+short+"' does not exist.")
			return
		}
		show(200, s)
		return
	}
	match := r.Header.Get("If-Match")
	switch {
	case c.no != "":
		no(409, c.no, "The scope cannot perform this operation.")
		return
	case r.Method == http.MethodDelete && c.keep:
		no(409, "ScopeLocked", "The scope cannot perform delete operation because following scope(s) are locked.")
		return
	case r.Method == http.MethodDelete && s == nil:
		say(204, nil)
		return
	case match != "" && (s == nil || match != "*" && match != s.etag), r.Header.Get("If-None-Match") == "*" && s != nil:
		no(412, "PreconditionFailed", "The condition was not met.")
		return
	case r.Method == http.MethodDelete:
		delete(z.sets, at)
		say(200, nil)
		return
	}
	var in struct {
		Etag       string `json:"etag"`
		Properties struct {
			TTL            int64
			Metadata       map[string]string              `json:"metadata"`
			TargetResource *struct{ ID string }           `json:"targetResource"`
			ARecords       []struct{ Ipv4Address string } `json:"ARecords"`
			AAAARecords    []struct{ Ipv6Address string } `json:"AAAARecords"`
			CNAMERecord    *struct{ Cname string }        `json:"CNAMERecord"`
			TXTRecords     []struct{ Value []string }     `json:"TXTRecords"`
		}
	}
	var raw struct{ Properties map[string]any }
	body := new(bytes.Buffer)
	_, _ = body.ReadFrom(r.Body)
	d := json.NewDecoder(bytes.NewReader(body.Bytes()))
	d.DisallowUnknownFields()
	if err := errors.Join(d.Decode(&in), json.Unmarshal(body.Bytes(), &raw)); err != nil {
		no(400, "InvalidRequestContent", err.Error())
		return
	}
	p, bad := in.Properties, ""
	for _, a := range p.ARecords {
		if v, err := netip.ParseAddr(a.Ipv4Address); err != nil || !v.Is4() {
			bad = "The IPv4 address is invalid."
		}
	}
	for _, a := range p.AAAARecords {
		if v, err := netip.ParseAddr(a.Ipv6Address); err != nil || !v.Is6() {
			bad = "The IPv6 address is invalid."
		}
	}
	size := 0
	for _, x := range p.TXTRecords {
		for _, part := range x.Value {
			if size += len(part); len(part) > 255 {
				bad = "A string is longer than 255."
			}
		}
	}
	for other := range z.sets {
		k, name, _ := strings.Cut(other, "/")
		if name == short && k != kind && (k == "CNAME" || kind == "CNAME") {
			bad = "A CNAME record cannot stand beside other records with the same name."
		}
	}
	switch {
	case p.TTL < 1 || p.TTL > 2147483647:
		bad = "The TTL is invalid."
	case len(p.ARecords) > 20 || len(p.AAAARecords) > 20 || size > 4096:
		bad = "Too many records."
	case kind == "CNAME" && short == "@":
		bad = "A CNAME record cannot stand at the apex."
	}
	if bad != "" {
		no(400, "BadRequest", bad)
		return
	}
	c.etags++
	status := 200
	if s == nil {
		status = 201
	}
	s = &azureNamesSet{etag: fmt.Sprintf("etag-%d", c.etags), props: raw.Properties}
	z.sets[at] = s
	show(status, s)
}

func azureNamesOpen(t *testing.T, c *azureNamesCopy) book {
	t.Helper()
	b, _ := azureNamesTrial(c).open(t, azureNamesGood, nil)
	return b
}

func azureNamesCode(err error) string {
	var told *core.Error
	if errors.As(err, &told) {
		return told.Code
	}
	return fmt.Sprint(err)
}

func azureNamesOK(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// What others set stays: their values, how they are cut into pieces, the TTL and the notes on the set.
func TestAzureNamesKeepsTheRestOfASet(t *testing.T) {
	c := newAzureNamesCopy()
	z, b := c.zones[0], azureNamesOpen(t, c)
	c.put(z, "TXT/@", `{"TTL":7200,"metadata":{"owner":"mail team"},"TXTRecords":[{"value":["v=spf1 ","mx -all"]},{"value":["say \"hi\""]}]}`)
	was, _ := json.Marshal(z.sets["TXT/@"].props)
	r := record{Type: "TXT", Name: "example.com", Value: strings.Repeat("a", 254) + "ü" + strings.Repeat("b", 300), TTL: 60}
	azureNamesOK(t, b.add(t.Context(), "example.com", r))
	azureNamesOK(t, b.add(t.Context(), "example.com", r)) // the answer to the first was lost
	got, err := b.records(t.Context(), "example.com", "example.com")
	if err != nil || len(got) != 3 || !slices.ContainsFunc(got, r.same) || got[0].TTL != 7200 {
		t.Errorf("%+v %v", got, err)
	}
	azureNamesOK(t, b.drop(t.Context(), "example.com", r))
	props := z.sets["TXT/@"].props
	delete(props, "targetResource") // it was shown to us empty
	if now, _ := json.Marshal(props); !bytes.Equal(now, was) {
		t.Errorf("there stands\n%s\nwant\n%s", now, was)
	}
}

// Somebody else changes the same set between our reading and our writing.
func TestAzureNamesTwoWriters(t *testing.T) {
	c := newAzureNamesCopy()
	z, b := c.zones[0], azureNamesOpen(t, c)
	name := "_acme-challenge.example.com"
	ours := record{Type: "TXT", Name: name, Value: "ours", TTL: 60}
	step := func(props string, do func() error, want ...string) {
		t.Helper()
		once := false
		c.first = func(*http.Request) {
			c.mu.Lock()
			defer c.mu.Unlock()
			if !once {
				once = true
				c.put(z, "TXT/_acme-challenge", props)
			}
		}
		azureNamesOK(t, do())
		if got := azureNamesValues("TXT", z.sets["TXT/_acme-challenge"].props); !slices.Equal(got, want) {
			t.Errorf("%q, want %q", got, want)
		}
	}
	add := func() error { return b.add(t.Context(), "example.com", ours) }
	drop := func() error { return b.drop(t.Context(), "example.com", ours) }
	step(`{"TTL":60,"TXTRecords":[{"value":["one"]}]}`, add, "one", "ours")
	step(`{"TTL":60,"TXTRecords":[{"value":["two"]},{"value":["ours"]}]}`, drop, "two")
	step(`{"TTL":60,"TXTRecords":[{"value":["one"]},{"value":["two"]}]}`, add, "one", "two", "ours")
	c.put(z, "TXT/_acme-challenge", `{"TTL":60,"TXTRecords":[{"value":["ours"]}]}`)
	step(`{"TTL":60,"TXTRecords":[{"value":["ours"]},{"value":["late"]}]}`, drop, "late") // instead of deleting the set

	c.first = func(*http.Request) {
		c.mu.Lock()
		defer c.mu.Unlock()
		c.put(z, "TXT/_acme-challenge", `{"TTL":60,"TXTRecords":[{"value":["never quiet"]}]}`)
	}
	if err := add(); azureNamesCode(err) != "company_away" {
		t.Error(err)
	}
}

func TestAzureNamesDomains(t *testing.T) {
	c := newAzureNamesCopy()
	for i := range 130 {
		c.zone("main", fmt.Sprintf("d%d.example.net", i))
	}
	inner := c.zone("main", "shop.example.com")
	c.zone("main", "inside.example.com").kind = "Private"
	c.zone("other", "seen.example.com")
	c.allow("other", "*/read")
	single := c.zone("team (a)", "one.example.com")
	c.rights[strings.ToLower(single.id)] = []string{"Microsoft.Network/dnsZones/read", "Microsoft.Network/dnsZones/A/*", "Microsoft.Network/dnsZones/TXT/*", "Microsoft.Authorization/permissions/read"}
	quiet := c.zone("quiet", "quiet.example.com") // the key has the right but may not ask whether it has
	c.rights[strings.ToLower(quiet.id)] = []string{"Microsoft.Network/*"}
	c.zone("hidden", "hidden.example.com")
	b := azureNamesOpen(t, c)
	azureNamesOK(t, b.try(t.Context()))
	all, err := b.zones(t.Context())
	azureNamesOK(t, err)
	if len(all) != 135 {
		t.Errorf("%d domains: %v", len(all), all)
	}
	for name, want := range map[string]bool{"d129.example.net": true, "shop.example.com": true, "one.example.com": true, "quiet.example.com": true, "inside.example.com": false, "seen.example.com": false, "hidden.example.com": false} {
		if slices.Contains(all, name) != want {
			t.Errorf("%s: want %v", name, want)
		}
	}
	if n := len(c.asked); n > 20 {
		t.Errorf("%d questions", n)
	}
	for _, r := range []record{{Type: "A", Name: "*.a.b.shop.example.com", Value: "198.51.100.7"}, {Type: "A", Name: "shop.example.com", Value: "198.51.100.7"}} {
		azureNamesOK(t, b.add(t.Context(), "shop.example.com", r))
	}
	if inner.sets["A/*.a.b"] == nil || inner.sets["A/@"] == nil || len(c.zones[0].sets) != 3 {
		t.Errorf("%v %v", inner.sets, c.zones[0].sets)
	}
	azureNamesOK(t, b.add(t.Context(), "one.example.com", record{Type: "A", Name: "x.one.example.com", Value: "198.51.100.7"}))
	r := record{Type: "A", Name: "x.example.org", Value: "198.51.100.7"}
	if err := b.add(t.Context(), "hidden.example.com", r); azureNamesCode(err) != "zone_gone" {
		t.Error(err)
	}
	// A second zone of the same name that we may not change is no reason to stop, one that we may change is.
	c.zone("other", "example.org")
	azureNamesOK(t, b.add(t.Context(), "example.org", r))
	c.zone("main", "Example.org")
	if err := b.add(t.Context(), "example.org", r); azureNamesCode(err) != "zone_twice" {
		t.Error(err)
	}
}

func TestAzureNamesRefuses(t *testing.T) {
	c := newAzureNamesCopy()
	z, b, ctx := c.zones[0], azureNamesOpen(t, c), t.Context()
	c.put(z, "A/shop", `{"TTL":60,"targetResource":{"id":"/subscriptions/x/publicIPAddresses/y"}}`)
	c.put(z, "CNAME/blog", `{"TTL":60,"CNAMERecord":{"cname":"else.example.net."}}`)
	a := record{Type: "A", Name: "shop.example.com", Value: "198.51.100.7"}
	expect := func(want string, err error) {
		t.Helper()
		if got := azureNamesCode(err); got != want {
			t.Errorf("%v, want %s", err, want)
		}
	}
	expect("name_special", b.add(ctx, "example.com", a))
	c.put(z, "A/shop", `{"TTL":60,"trafficManagementProfile":{"id":"/subscriptions/x/trafficManagerProfiles/y"}}`)
	expect("name_special", b.add(ctx, "example.com", a)) // it looks like an empty set
	azureNamesOK(t, b.drop(ctx, "example.com", a))
	expect("record_exists", b.add(ctx, "example.com", record{Type: "CNAME", Name: "blog.example.com", Value: "shop.example.com"}))
	azureNamesOK(t, b.add(ctx, "example.com", record{Type: "CNAME", Name: "blog.example.com", Value: "else.example.net"}))
	expect("company_refused", b.add(ctx, "example.com", record{Type: "A", Name: "blog.example.com", Value: "198.51.100.7"}))
	if len(z.sets) != 5 || z.sets["A/shop"].props["trafficManagementProfile"] == nil {
		t.Errorf("%v", z.sets)
	}
	c.no = "ScopeLocked"
	expect("company_protected", b.drop(ctx, "example.com", record{Type: "A", Name: "www.example.com", Value: "203.0.113.9"}))
	c.no = ""

	c.put(z, "AAAA/www", `{"TTL":60,"AAAARecords":[{"ipv6Address":"2001:0db8:0:0:0:0:0:7"}]}`)
	azureNamesOK(t, b.drop(ctx, "example.com", record{Type: "AAAA", Name: "WWW.example.com", Value: "2001:db8::7"}))
	if z.sets["AAAA/www"] != nil {
		t.Error("an address in another spelling was not found")
	}

	c.allow("main", "*", "!Microsoft.Network/dnsZones/TXT/write")
	expect("key_rights", b.try(ctx))
	c.allow("main", "*/read")
	expect("key_rights", b.try(ctx))
	expect("key_rights", b.add(ctx, "example.com", record{Type: "A", Name: "new.example.com", Value: "198.51.100.7"}))

	k := key{}
	for id, v := range azureNamesGood {
		k[id] = v
	}
	k["subscription"] = "99998888-3333-4444-5555-666677778888"
	lost, _ := azureNamesTrial(c).open(t, k, nil)
	expect("no_subscription", lost.try(ctx))
}

// A lock against deleting a domain also keeps its record sets. They can still be emptied, so our lines do not stay.
func TestAzureNamesUnderALock(t *testing.T) {
	c := newAzureNamesCopy()
	z, b, ctx := c.zones[0], azureNamesOpen(t, c), t.Context()
	c.keep = true
	for _, r := range []record{{Type: "A", Name: "*.example.com", Value: "198.51.100.7"}, {Type: "CNAME", Name: "blog.example.com", Value: "shop.example.com"}, {Type: "TXT", Name: "_acme-challenge.example.com", Value: "ours"}} {
		for range 2 { // the second time the empty set is there
			azureNamesOK(t, b.add(ctx, "example.com", r))
			azureNamesOK(t, b.drop(ctx, "example.com", r))
			azureNamesOK(t, b.drop(ctx, "example.com", r))
			if got, err := b.records(ctx, "example.com", r.Name); err != nil || len(got) > 0 {
				t.Errorf("%+v %v", got, err)
			}
		}
	}
	if got := c.lines("example.com"); len(got) != 3 || len(z.sets) != 6 {
		t.Errorf("%v", got)
	}
}

// With a role on one domain only, the list of the subscription may be refused. The domain is found all the same.
func TestAzureNamesWithARoleOnOneDomain(t *testing.T) {
	c := newAzureNamesCopy()
	c.narrow = true
	c.rights = map[string][]string{strings.ToLower(c.zones[0].id): {"Microsoft.Network/dnsZones/read", "Microsoft.Network/dnsZones/A/*", "Microsoft.Network/dnsZones/TXT/*", "Microsoft.Authorization/permissions/read"}}
	b, ctx := azureNamesOpen(t, c), t.Context()
	azureNamesOK(t, b.try(ctx))
	if all, err := b.zones(ctx); err != nil || !slices.Equal(all, []string{"example.com"}) {
		t.Errorf("%v %v", all, err)
	}
	azureNamesOK(t, b.add(ctx, "example.com", record{Type: "A", Name: "shop.example.com", Value: "198.51.100.7"}))
	c.rights = nil
	if err := b.try(ctx); azureNamesCode(err) != "key_rights" {
		t.Error(err)
	}
}
