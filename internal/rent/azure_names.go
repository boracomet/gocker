package rent

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/boracomet/gocker/internal/core"
)

// The DNS zones of a subscription at Azure, with the same key that opens servers there. Built from
// https://learn.microsoft.com/rest/api/dns/record-sets, https://learn.microsoft.com/azure/dns/dns-zones-records,
// https://learn.microsoft.com/azure/dns/dns-protect-zones-recordsets, https://learn.microsoft.com/azure/governance/resource-graph
// and https://learn.microsoft.com/rest/api/authorization/permissions/list-for-resource.

// azureNamesSteps come after the steps for the app and its secret, azureNamesNote is what people should know before.
var (
	azureNamesSteps = []core.Text{
		core.T(`For domains, open your subscription and choose Access control (IAM), Add, Add custom role. Type a name such as Gocker DNS. On the tab JSON choose Edit, write "actions": ["Microsoft.Network/dnsZones/read", "Microsoft.Network/dnsZones/A/*", "Microsoft.Network/dnsZones/AAAA/*", "Microsoft.Network/dnsZones/CNAME/*", "Microsoft.Network/dnsZones/TXT/*", "Microsoft.Authorization/permissions/read"] in place of the empty actions, then choose Save, Review + create and Create. With this role the key cannot change where your mail goes (MX) or delete a domain. The built-in role DNS Zone Contributor works too, but may do both.`,
			`Alan adları için aboneliğinizi açın ve Access control (IAM), Add, Add custom role'ü seçin. Gocker DNS gibi bir ad yazın. JSON sekmesinde Edit'i seçin, boş actions yerine "actions": ["Microsoft.Network/dnsZones/read", "Microsoft.Network/dnsZones/A/*", "Microsoft.Network/dnsZones/AAAA/*", "Microsoft.Network/dnsZones/CNAME/*", "Microsoft.Network/dnsZones/TXT/*", "Microsoft.Authorization/permissions/read"] yazın, sonra Save, Review + create ve Create'i seçin. Bu rolle anahtar e-postalarınızın nereye gideceğini (MX) değiştiremez ve alan adı silemez. Hazır DNS Zone Contributor rolü de çalışır, ama ikisini de yapabilir.`),
		core.T("Search for DNS zones at the top and open your domain. There choose Access control (IAM), Add, Add role assignment, then the role you just made, and Next. With Select members look for the name of your app, choose it and Select, then choose Review + assign. The key then reaches only this domain. Repeat this for every other domain, or do it once on the resource group that holds them all. It can take ten minutes until this works.",
			"Üstteki arama kutusunda DNS zones'u arayın ve alan adınızı açın. Orada Access control (IAM), Add, Add role assignment'ı, ardından az önce oluşturduğunuz rolü ve Next'i seçin. Select members ile uygulamanızın adını arayın, onu ve Select'i seçin, sonra Review + assign'ı seçin. Böylece anahtar yalnızca bu alan adına erişir. Bunu diğer her alan adı için yineleyin ya da hepsinin bulunduğu kaynak grubunda bir kez yapın. Bunun geçerli olması on dakika sürebilir."),
	}
	azureNamesNote = core.T("This works with the worldwide Azure, not with Azure Government or Azure in China.", "Bu, dünya genelindeki Azure ile çalışır. Azure Government ve Çin'deki Azure ile çalışmaz.")
)

const (
	azureBookName   = "Microsoft Azure"
	azureBookBase   = "https://management.azure.com"
	azureBookDNS    = "2018-05-01" // the versions of the APIs
	azureBookRights = "2022-04-01"
	azureBookGraph  = "2021-03-01"
	azureBookLinks  = "2023-07-01-preview" // no other shows trafficManagementProfile
)

type azureBook struct {
	key        key
	arm, login wire

	mu    sync.Mutex
	token string
	until time.Time
}

func azureNames(k key, base string, c *http.Client) (book, error) {
	b := &azureBook{key: key{}}
	for id, v := range k {
		b.key[id] = strings.TrimSpace(v)
	}
	login := "https://login.microsoftonline.com"
	if base != azureBookBase {
		login = base
	}
	b.arm = wire{name: azureBookName, base: base, http: c, words: azureBookWords, means: azureBookMeans}
	b.login = wire{name: azureBookName, base: login, http: c, sign: b.form, words: azureBookLoginWords, means: azureBookLoginMeans}
	return b, nil
}

func azureBookWords(_ int, body []byte) (code, said string) {
	var x struct {
		Error struct{ Code, Message string }
	}
	_ = json.Unmarshal(body, &x) // what is no JSON has no words
	return x.Error.Code, x.Error.Message
}

func azureBookMeans(status int, code, said string) *core.Error {
	switch code {
	case "SubscriptionNotFound", "InvalidSubscriptionId", "InvalidAuthenticationTokenTenant":
		return core.Bad("subscription", "no_subscription", core.T("This key does not reach the subscription. Check its ID, and that the app has a role there under Access control (IAM).", "Bu anahtar aboneliğe ulaşamıyor. Abonelik kimliğini ve uygulamanın orada Access control (IAM) altında bir rolü olduğunu kontrol edin."))
	case "ScopeLocked":
		return core.Conflict("company_protected", core.T("A lock at Azure protects this domain or this name against changes. Remove it there under Locks and try again.", "Azure'daki bir kilit bu alan adını ya da bu adı değişikliğe karşı koruyor. Kilidi orada Locks altında kaldırıp yeniden deneyin."))
	case "ReadOnlyDisabledSubscription":
		return core.Conflict("account_payment", core.T("Azure has paused this subscription, so nothing in it can be changed. Look in your account there what is missing.", "Azure bu aboneliği durdurmuş, bu yüzden içinde hiçbir şey değiştirilemiyor. Neyin eksik olduğuna oradaki hesabınızda bakın."))
	case "RequestDisallowedByPolicy": // comes as 403, and is a rule of the organisation, not of the key
		return errRefused(azureBookName, said)
	}
	if status == http.StatusPreconditionFailed { // somebody else was faster, again and again
		return errAway(azureBookName)
	}
	return nil
}

func azureBookLoginWords(_ int, body []byte) (code, said string) {
	var x struct {
		Error string
		Said  string `json:"error_description"`
	}
	_ = json.Unmarshal(body, &x)
	said, _, _ = strings.Cut(x.Said, "\r\n")
	return x.Error, said
}

func azureBookLoginMeans(_ int, code, _ string) *core.Error {
	switch code {
	case "invalid_client", "unauthorized_client", "invalid_request": // the secret, the app or the tenant is wrong
		return errKey(azureBookName)
	}
	return nil
}

// form fills the request for a token. That one wants a form, not JSON.
func (b *azureBook) form(r *http.Request, _ []byte) error {
	form := url.Values{"grant_type": {"client_credentials"}, "client_id": {b.key["client"]}, "client_secret": {b.key["secret"]}, "scope": {azureBookBase + "/.default"}}.Encode()
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.ContentLength = int64(len(form))
	r.GetBody = func() (io.ReadCloser, error) { return io.NopCloser(strings.NewReader(form)), nil }
	r.Body, _ = r.GetBody()
	return nil
}

func (b *azureBook) sign(r *http.Request, body []byte) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if time.Now().After(b.until) {
		var got struct {
			Token string `json:"access_token"`
			Lasts int    `json:"expires_in"`
		}
		if err := b.login.do(r.Context(), http.MethodPost, "/"+url.PathEscape(b.key["tenant"])+"/oauth2/v2.0/token", nil, nil, &got); err != nil {
			return err
		}
		b.token, b.until = got.Token, time.Now().Add(time.Duration(got.Lasts)*time.Second-5*time.Minute)
	}
	return bearer(b.token)(r, body)
}

// do sends a request that holds only under a condition, "" = always.
func (b *azureBook) do(ctx context.Context, method, path string, q url.Values, header, value string, in, out any) error {
	w := b.arm
	w.sign = func(r *http.Request, body []byte) error {
		if header != "" {
			r.Header.Set(header, value)
		}
		return b.sign(r, body)
	}
	return w.do(ctx, method, path, q, in, out)
}

// azureBookPages reads a list to its end. The next page is asked at the address we know, wherever the answer points.
func azureBookPages[T any](ctx context.Context, b *azureBook, path, version string) (all []T, err error) {
	q := url.Values{"api-version": {version}}
	for {
		var page struct {
			Value    []T
			NextLink string
		}
		if err := b.do(ctx, http.MethodGet, path, q, "", "", nil, &page); err != nil {
			return nil, err
		}
		all = append(all, page.Value...)
		next, err := url.Parse(page.NextLink)
		if err != nil {
			return nil, errAway(azureBookName).With(err)
		}
		if next.RawQuery == "" {
			return all, nil
		}
		path, q = next.EscapedPath(), next.Query()
	}
}

type azureBookZone struct {
	ID, Name   string
	Properties struct{ ZoneType string }
}

// azureBookPath is the address of something by its ID, which may hold letters that an address cannot.
func azureBookPath(id string) string { return (&url.URL{Path: id}).EscapedPath() }

// list returns the domains the key can see. Private ones answer only inside a network at Azure.
func (b *azureBook) list(ctx context.Context) ([]azureBookZone, error) {
	all, err := azureBookPages[azureBookZone](ctx, b, "/subscriptions/"+url.PathEscape(b.key["subscription"])+"/providers/Microsoft.Network/dnszones", azureBookDNS)
	switch no := refused(err); {
	case no.Code == "MissingSubscriptionRegistration", no.Code == "SubscriptionNotRegistered": // nobody ever made a domain or a network there
		return nil, nil
	case no.Status == http.StatusForbidden:
		if found, e := b.search(ctx); len(found) > 0 || e != nil && refused(e).Status != http.StatusForbidden {
			all, err = found, e
		}
	}
	return slices.DeleteFunc(all, func(z azureBookZone) bool { return strings.EqualFold(z.Properties.ZoneType, "Private") }), err
}

// search asks the Resource Graph, which shows whatever the key may read. A key with a role on single domains only may be
// refused the list of the subscription.
func (b *azureBook) search(ctx context.Context) ([]azureBookZone, error) {
	var got struct{ Data []azureBookZone }
	err := b.do(ctx, http.MethodPost, "/providers/Microsoft.ResourceGraph/resources", url.Values{"api-version": {azureBookGraph}}, "", "", map[string]any{
		"subscriptions": []string{b.key["subscription"]},
		"query":         "Resources | where type =~ 'Microsoft.Network/dnszones' | project id, name, properties",
		"options":       map[string]int{"$top": 1000}, // Azure keeps 250 domains in a subscription
	}, &got)
	return got.Data, err
}

type azureBookRight struct{ Actions, NotActions []string }

// azureBookAllows tells whether one of the roles allows an action.
func azureBookAllows(roles []azureBookRight, action string) bool {
	in := func(all []string) bool {
		return slices.ContainsFunc(all, func(p string) bool { return azureBookFits(strings.ToLower(p), strings.ToLower(action)) })
	}
	return slices.ContainsFunc(roles, func(r azureBookRight) bool { return in(r.Actions) && !in(r.NotActions) })
}

// azureBookFits compares with a pattern in which * stands for anything, slashes too.
func azureBookFits(pattern, s string) bool {
	first, rest, star := strings.Cut(pattern, "*")
	if !star {
		return pattern == s
	}
	if !strings.HasPrefix(s, first) {
		return false
	}
	for i := len(first); i <= len(s); i++ {
		if azureBookFits(rest, s[i:]) {
			return true
		}
	}
	return false
}

func (b *azureBook) may(ctx context.Context, id string) (bool, error) {
	roles, err := azureBookPages[azureBookRight](ctx, b, azureBookPath(id)+"/providers/Microsoft.Authorization/permissions", azureBookRights)
	return azureBookAllows(roles, "Microsoft.Network/dnsZones/A/write") && azureBookAllows(roles, "Microsoft.Network/dnsZones/TXT/write"), err
}

// ours leaves the domains that the key may change. It asks about a resource group first: most people keep all domains in
// one, and then a single question is enough. With one, it stops at the first.
func (b *azureBook) ours(ctx context.Context, all []azureBookZone, one bool) (out []azureBookZone, err error) {
	groups := map[string]bool{}
	for _, z := range all {
		group, _, _ := strings.Cut(z.ID, "/providers/")
		ok, asked := groups[group]
		if !asked {
			if ok, err = b.may(ctx, group); err != nil && refused(err).Status != http.StatusForbidden {
				return nil, err
			}
			groups[group] = ok
		}
		if !ok {
			// A key that may not ask about its own rights can still have them.
			if ok, err = b.may(ctx, z.ID); refused(err).Status == http.StatusForbidden {
				ok = true
			} else if err != nil {
				return nil, err
			}
		}
		if ok {
			if out = append(out, z); one {
				break
			}
		}
	}
	return out, nil
}

func (b *azureBook) try(ctx context.Context) error {
	all, err := b.list(ctx)
	if err != nil || len(all) == 0 {
		return err
	}
	if all, err = b.ours(ctx, all, true); err == nil && len(all) == 0 {
		return errRights(azureBookName)
	}
	return err
}

func (b *azureBook) zones(ctx context.Context) ([]string, error) {
	all, err := b.list(ctx)
	if err == nil {
		all, err = b.ours(ctx, all, false)
	}
	out := []string{}
	for _, z := range all {
		if name := strings.ToLower(z.Name); !slices.Contains(out, name) {
			out = append(out, name)
		}
	}
	return out, err
}

// find returns the path of a domain. Azure lets people make the same domain once in every resource group, and the world
// asks only one of them.
func (b *azureBook) find(ctx context.Context, zone string) (string, error) {
	all, err := b.list(ctx)
	all = slices.DeleteFunc(all, func(z azureBookZone) bool { return !strings.EqualFold(z.Name, zone) })
	if len(all) > 1 {
		all, err = b.ours(ctx, all, false)
	}
	switch {
	case err != nil:
		return "", err
	case len(all) == 0:
		return "", core.Conflict("zone_gone", core.Tf("Azure no longer keeps %s in this subscription, or the key may not see it.", "Azure bu abonelikte artık %s alan adını tutmuyor ya da anahtar onu göremiyor.", zone))
	case len(all) > 1:
		return "", core.Conflict("zone_twice", core.Tf("This subscription has more than one DNS zone for %s, and only one of them is in use. Delete the others at Azure, or let the key change only the right one.", "Bu abonelikte %s için birden fazla DNS zone var ve yalnızca biri kullanılıyor. Diğerlerini Azure'da silin ya da anahtara yalnızca doğru olanı değiştirme izni verin.", zone))
	}
	return azureBookPath(all[0].ID), nil
}

// azureBookFields says under which names the values of a kind stand.
var azureBookFields = map[string][2]string{"A": {"ARecords", "ipv4Address"}, "AAAA": {"AAAARecords", "ipv6Address"}, "CNAME": {"CNAMERecord", "cname"}, "TXT": {"TXTRecords", "value"}}

// azureBookSet is all values of one name and kind, with every setting as it came, because it is given back whole.
type azureBookSet struct {
	Etag       string                     `json:"etag,omitempty"`
	Properties map[string]json.RawMessage `json:"properties"`
}

// azureBookAt is the address of a set. Azure wants the star in it as it is.
func azureBookAt(zonePath, zone string, r record) string {
	return zonePath + "/" + r.Type + "/" + strings.ReplaceAll(url.PathEscape(under(zone, strings.ToLower(r.Name), "@")), "%2A", "*")
}

// read returns a set, and an empty one without an etag when there is none.
func (b *azureBook) read(ctx context.Context, path, version string) (s azureBookSet, err error) {
	err = b.do(ctx, http.MethodGet, path, url.Values{"api-version": {version}}, "", "", nil, &s)
	if refused(err).Status == http.StatusNotFound {
		return azureBookSet{}, nil
	}
	return s, err
}

// lines returns the values of a set as they came. There is only ever one CNAME, and it stands there without a list.
func (s azureBookSet) lines(kind string) (all []json.RawMessage, err error) {
	raw := s.Properties[azureBookFields[kind][0]]
	if kind == "CNAME" {
		if azureBookValue(kind, raw) != "" {
			all = append(all, raw)
		}
		return all, nil
	}
	if len(raw) > 0 {
		if err = json.Unmarshal(raw, &all); err != nil {
			return nil, errAway(azureBookName).With(err)
		}
	}
	return all, nil
}

// led tells whether the name follows something else at Azure, such as a public address. Then it has no values of its own.
func (s azureBookSet) led() bool {
	for _, field := range []string{"targetResource", "trafficManagementProfile"} {
		var to struct{ ID string }
		if json.Unmarshal(s.Properties[field], &to) == nil && to.ID != "" {
			return true
		}
	}
	return false
}

func azureBookValue(kind string, line json.RawMessage) string {
	var x struct {
		V4    string `json:"ipv4Address"`
		V6    string `json:"ipv6Address"`
		Cname string
		Value []string
	}
	_ = json.Unmarshal(line, &x)
	switch kind {
	case "A":
		return x.V4
	case "AAAA":
		return azureBookAddress(x.V6)
	case "CNAME":
		return strings.TrimSuffix(x.Cname, ".")
	}
	return strings.Join(x.Value, "")
}

// azureBookAddress writes an address the short way, so that two ways of writing it are the same.
func azureBookAddress(v string) string {
	if a, err := netip.ParseAddr(v); err == nil {
		return a.String()
	}
	return v
}

// azureBookLine is a value as Azure wants it: a text in pieces of at most 255 bytes, without quotation marks.
func azureBookLine(r record) json.RawMessage {
	var v any = strings.TrimSuffix(r.Value, ".")
	if r.Type == "TXT" {
		parts, rest := []string{}, r.Value
		for len(rest) > 255 {
			n := 255
			for n > 0 && !utf8.RuneStart(rest[n]) {
				n--
			}
			parts, rest = append(parts, rest[:n]), rest[n:]
		}
		v = append(parts, rest)
	}
	raw, _ := json.Marshal(map[string]any{azureBookFields[r.Type][1]: v})
	return raw
}

func (b *azureBook) records(ctx context.Context, zone, name string) (out []record, err error) {
	path, err := b.find(ctx, zone)
	if err != nil {
		return nil, err
	}
	for _, kind := range []string{"A", "AAAA", "CNAME", "TXT"} {
		r := record{Type: kind, Name: strings.ToLower(name)}
		s, err := b.read(ctx, azureBookAt(path, zone, r), azureBookDNS)
		if err != nil {
			return nil, err
		}
		_ = json.Unmarshal(s.Properties["TTL"], &r.TTL)
		lines, err := s.lines(kind)
		if err != nil {
			return nil, err
		}
		for _, line := range lines {
			r.Value = azureBookValue(kind, line)
			out = append(out, r)
		}
	}
	return out, nil
}

func (b *azureBook) add(ctx context.Context, zone string, r record) error {
	return b.change(ctx, zone, r, true)
}

func (b *azureBook) drop(ctx context.Context, zone string, r record) error {
	return b.change(ctx, zone, r, false)
}

// change reads a set, puts one line in or takes it out, and writes the set back under the etag it was read with. When
// somebody else was faster, it begins again.
func (b *azureBook) change(ctx context.Context, zone string, r record, add bool) error {
	path, err := b.find(ctx, zone)
	if err != nil {
		return err
	}
	path = azureBookAt(path, zone, r)
	if r.Type == "AAAA" {
		r.Value = azureBookAddress(r.Value)
	}
	for range 5 {
		s, err := b.read(ctx, path, azureBookDNS)
		if err != nil {
			return err
		}
		lines, err := s.lines(r.Type)
		if err != nil {
			return err
		}
		led := s.led()
		if add && !led && s.Etag != "" && len(lines) == 0 && r.Type != "TXT" { // empty, or a link that only the newer version shows
			linked, err := b.read(ctx, path, azureBookLinks)
			if err != nil {
				return err
			}
			led = linked.led()
		}
		at := slices.IndexFunc(lines, func(l json.RawMessage) bool {
			return r.same(record{Type: r.Type, Name: r.Name, Value: azureBookValue(r.Type, l)})
		})
		switch {
		case led && add:
			return core.Conflict("name_special", core.Tf("At Azure, %s already follows another resource through an alias. Delete that record there first, or choose another name.", "Azure'da %s zaten bir takma adla (alias) başka bir kaynağı izliyor. Önce o kaydı orada silin ya da başka bir ad seçin.", r.Name))
		case led, add == (at >= 0):
			return nil
		case add && r.Type == "CNAME" && len(lines) > 0:
			return core.Conflict("record_exists", core.Tf("%s already leads somewhere else. Delete that record at Azure first.", "%s zaten başka bir yere yönleniyor. Önce o kaydı Azure'da silin.", r.Name))
		case add:
			lines = append(lines, azureBookLine(r))
		default:
			lines = slices.Delete(lines, at, at+1)
		}
		if err = b.write(ctx, path, r, s, lines); refused(err).Status != http.StatusPreconditionFailed {
			return err
		}
	}
	return errAway(azureBookName)
}

func (b *azureBook) write(ctx context.Context, path string, r record, s azureBookSet, lines []json.RawMessage) error {
	q := url.Values{"api-version": {azureBookDNS}}
	if len(lines) == 0 {
		err := b.do(ctx, http.MethodDelete, path, q, "If-Match", s.Etag, nil, nil)
		if no := refused(err).Status; no != http.StatusConflict && no != http.StatusForbidden {
			return err
		}
		// A lock on the domain can forbid deleting and still allow changes. An empty set answers nobody, just like none.
	}
	if s.Properties == nil {
		s.Properties = map[string]json.RawMessage{}
	}
	header, value := "If-Match", s.Etag
	if s.Etag == "" {
		header, value = "If-None-Match", "*"
		s.Properties["TTL"], _ = json.Marshal(max(r.TTL, 1))
	}
	field := azureBookFields[r.Type][0]
	if r.Type != "CNAME" {
		s.Properties[field], _ = json.Marshal(lines)
	} else if delete(s.Properties, field); len(lines) > 0 {
		s.Properties[field] = lines[0]
	}
	delete(s.Properties, "fqdn") // these two are only told, never set
	delete(s.Properties, "provisioningState")
	return b.do(ctx, http.MethodPut, path, q, header, value, azureBookSet{Properties: s.Properties}, nil)
}
