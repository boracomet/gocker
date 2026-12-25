package rent

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/boracomet/gocker/internal/core"
)

const (
	route53Name  = "Amazon Route 53"
	route53Space = "https://route53.amazonaws.com/doc/2013-04-01/"
	// Mail and name servers (MX, NS) stay out of reach of this key.
	route53Rights = `{"Version":"2012-10-17","Statement":[{"Effect":"Allow","Action":"route53:ListHostedZonesByName","Resource":"*"},` +
		`{"Effect":"Allow","Action":"route53:ListResourceRecordSets","Resource":"arn:aws:route53:::hostedzone/*"},` +
		`{"Effect":"Allow","Action":"route53:ChangeResourceRecordSets","Resource":"arn:aws:route53:::hostedzone/*",` +
		`"Condition":{"ForAllValues:StringEquals":{"route53:ChangeResourceRecordSetsRecordTypes":["A","AAAA","CNAME","TXT"]}}}]}`
)

var route53Kind = &kind{
	ID:   "route53",
	Name: route53Name,
	Fields: []Field{
		{ID: "id", Label: core.T("Access key", "Erişim anahtarı"), Help: core.T("It stands under \"Access key\" and begins with AKIA.", "\"Access key\" altında yazar ve AKIA ile başlar."), Example: "AKIAIOSFODNN7EXAMPLE"},
		{ID: "secret", Label: core.T("Secret access key", "Gizli erişim anahtarı"), Help: core.T("Amazon shows it only once, right after the key was made.", "Amazon bunu yalnızca bir kez, anahtar oluşturulduktan hemen sonra gösterir."), Secret: true},
	},
	Make: "https://console.aws.amazon.com/iam/",
	Steps: []core.Text{
		core.T("Open the page and choose \"Users\", then \"Create user\". Type a name, such as gocker, and choose \"Next\", again \"Next\" and \"Create user\".", "Sayfayı açın, \"Users\" ve ardından \"Create user\" seçin. gocker gibi bir ad yazın, \"Next\", yeniden \"Next\" ve \"Create user\" seçin."),
		core.T("Open the new user. Under \"Permissions\" choose \"Add permissions\", then \"Create inline policy\".", "Yeni kullanıcıyı açın. \"Permissions\" altında \"Add permissions\" ve ardından \"Create inline policy\" seçin."),
		core.T("Choose \"JSON\" and replace everything in the box with this text: "+route53Rights, "\"JSON\" seçin ve kutudaki her şeyin yerine şu metni koyun: "+route53Rights),
		core.T("To allow only one domain, put its \"Hosted zone ID\" from Route 53 in both places where hostedzone/* stands, instead of the star.", "Yalnızca bir alan adına izin vermek için hostedzone/* yazan iki yerde de yıldızın yerine o alan adının Route 53'teki \"Hosted zone ID\" değerini yazın."),
		core.T("Choose \"Next\", type a name for the policy and choose \"Create policy\".", "\"Next\" seçin, izin için bir ad yazın ve \"Create policy\" seçin."),
		core.T("Under \"Security credentials\" of the user choose \"Create access key\". Choose \"Other\", then \"Next\" and \"Create access key\".", "Kullanıcının \"Security credentials\" sekmesinde \"Create access key\" seçin. \"Other\", sonra \"Next\" ve \"Create access key\" seçin."),
		core.T("Copy both parts of the key and paste them here.", "Anahtarın iki parçasını da kopyalayıp buraya yapıştırın."),
	},
	Note: core.T("This works for domains that have a public hosted zone in Route 53. Private zones are left out, and so are accounts of AWS in China and AWS GovCloud.",
		"Bu, Route 53'te herkese açık bir bölgesi (public hosted zone) olan alan adlarında çalışır. Özel bölgeler ile AWS Çin ve AWS GovCloud hesapları kapsam dışıdır."),
	Base:  "https://route53.amazonaws.com",
	names: route53Names,
}

func route53Names(k key, base string, c *http.Client) (book, error) {
	b := &route53{id: strings.TrimSpace(k["id"]), secret: strings.TrimSpace(k["secret"])}
	b.wire = wire{name: route53Name, base: base, http: c, words: route53Words, means: route53Means}
	return b, nil
}

type route53 struct {
	wire
	id, secret string
}

type route53Zone struct {
	ID      string `xml:"Id"`
	Name    string
	Private bool      `xml:"Config>PrivateZone"`
	Linked  *struct{} `xml:"LinkedService"` // another service of Amazon made it, and only that one may change it
}

// route53Set is all values of one name and kind. Raw is kept because Amazon deletes a set only when everything in it is
// repeated, and because it may hold settings we know nothing of.
type route53Set struct {
	Raw     string `xml:",innerxml"`
	Name    string
	Type    string
	TTL     int
	Policy  string `xml:"SetIdentifier"`           // several sets share the name, and Amazon chooses between them
	Traffic string `xml:"TrafficPolicyInstanceId"` // a traffic policy made it, and goes on costing money without it
	Alias   string `xml:"AliasTarget>DNSName"`
	Records []struct {
		Raw   string `xml:",innerxml"`
		Value string
	} `xml:"ResourceRecords>ResourceRecord"`
}

func (b *route53) try(ctx context.Context) error {
	zones, err := b.list(ctx, "")
	if err != nil {
		return err
	}
	var no error
	for i, z := range zones {
		if i == 10 { // the key may be for one of hundreds; adding a record tells the rest
			return nil
		}
		if no = b.may(ctx, z); refused(no).Status != http.StatusForbidden && refused(no).Code != "NotAuthorized" {
			return no
		}
	}
	return no
}

// may asks to delete a record that never existed. Amazon has no other way to find out whether a key may change records,
// and deletes nothing that is not repeated word for word.
func (b *route53) may(ctx context.Context, z route53Zone) error {
	r := record{Type: "TXT", Name: "_acme-challenge." + route53Host(z.Name), Value: "this record does not exist", TTL: 1}
	if _, err := b.sets(ctx, z.ID, r.Name); err != nil {
		return err
	}
	err := b.send(ctx, z.ID, route53Change("DELETE", route53New(r)))
	if refused(err).Code == "InvalidChangeBatch" {
		return nil
	}
	return err
}

func (b *route53) zones(ctx context.Context) ([]string, error) {
	all, err := b.list(ctx, "")
	var out []string
	for _, z := range all {
		out = append(out, route53Host(z.Name))
	}
	slices.Sort(out)
	return slices.Compact(out), err
}

// list returns the public zones that may be changed: all, or those with exactly this name.
func (b *route53) list(ctx context.Context, name string) (out []route53Zone, err error) {
	q := url.Values{"maxitems": {"100"}}
	if name != "" {
		q.Set("dnsname", name)
	}
	for {
		var page struct {
			Zones []route53Zone `xml:"HostedZones>HostedZone"`
			More  bool          `xml:"IsTruncated"`
			Next  string        `xml:"NextDNSName"`
			ID    string        `xml:"NextHostedZoneId"`
		}
		if err := b.ask(ctx, http.MethodGet, "/2013-04-01/hostedzonesbyname", q, "", &page); err != nil {
			return nil, err
		}
		for _, z := range page.Zones {
			if name != "" && route53Host(z.Name) != name {
				return out, nil
			}
			if z.ID = strings.TrimPrefix(z.ID, "/hostedzone/"); !z.Private && z.Linked == nil {
				out = append(out, z)
			}
		}
		if !page.More {
			return out, nil
		}
		q.Set("dnsname", page.Next)
		q.Set("hostedzoneid", page.ID)
	}
}

func (b *route53) zone(ctx context.Context, name string) (string, error) {
	all, err := b.list(ctx, strings.ToLower(name))
	switch {
	case err != nil:
		return "", err
	case len(all) == 0:
		return "", core.Conflict("zone_unknown", core.Tf("This account at %s does not look after %s.", "%s üzerindeki bu hesap %s alan adını yönetmiyor.", route53Name, name))
	case len(all) > 1: // only one of them answers the world, and this account does not say which
		return "", core.Conflict("zone_twice", core.Tf("%s has more than one public hosted zone called %s. Delete the one that is not in use there, then try again.", "%s üzerinde %s adlı birden fazla herkese açık bölge (public hosted zone) var. Kullanılmayanı orada silip yeniden deneyin.", route53Name, name))
	}
	return all[0].ID, nil
}

// sets returns everything that stands under one name.
func (b *route53) sets(ctx context.Context, zone, name string) (out []route53Set, err error) {
	name = strings.ToLower(name)
	// The list is sorted by names as Amazon keeps them. With a plain star it could begin too early.
	q := url.Values{"name": {strings.ReplaceAll(name, "*", `\052`) + "."}}
	for {
		var page struct {
			Sets []route53Set `xml:"ResourceRecordSets>ResourceRecordSet"`
			More bool         `xml:"IsTruncated"`
			Name string       `xml:"NextRecordName"`
			Type string       `xml:"NextRecordType"`
			ID   string       `xml:"NextRecordIdentifier"`
		}
		if err := b.ask(ctx, http.MethodGet, "/2013-04-01/hostedzone/"+zone+"/rrset", q, "", &page); err != nil {
			return nil, err
		}
		for _, s := range page.Sets {
			if route53Host(s.Name) != name {
				return out, nil
			}
			out = append(out, s)
		}
		if !page.More {
			return out, nil
		}
		q = url.Values{"name": {page.Name}, "type": {page.Type}}
		if page.ID != "" {
			q.Set("identifier", page.ID)
		}
	}
}

// read returns the lines of a set. That of an alias is the name it leads to.
func (s route53Set) read() (out []record) {
	r := record{Type: s.Type, Name: route53Host(s.Name), TTL: s.TTL}
	if s.Alias != "" {
		r.Value = route53Host(s.Alias)
		return []record{r}
	}
	for _, x := range s.Records {
		switch r.Value = x.Value; s.Type {
		case "TXT":
			r.Value = route53Plain(x.Value, true)
		case "CNAME":
			r.Value = route53Host(x.Value)
		}
		out = append(out, r)
	}
	return out
}

func (b *route53) records(ctx context.Context, zone, name string) (out []record, err error) {
	id, err := b.zone(ctx, zone)
	if err != nil {
		return nil, err
	}
	all, err := b.sets(ctx, id, name)
	for _, s := range all {
		if slices.Contains([]string{"A", "AAAA", "CNAME", "TXT"}, s.Type) {
			out = append(out, s.read()...)
		}
	}
	return out, err
}

func (b *route53) add(ctx context.Context, zone string, r record) error {
	return b.change(ctx, zone, r, func(all []route53Set) (string, error) {
		if len(all) == 0 {
			return route53Change("CREATE", route53New(r)), nil
		}
		s := all[0]
		if s.Policy != "" || s.Alias != "" || s.Traffic != "" {
			return "", route53Special(r.Name)
		}
		if slices.ContainsFunc(s.read(), route53Same(r)) {
			return "", nil
		}
		return s.with(func(int) bool { return true }, "<ResourceRecord><Value>"+route53Safe(route53Value(r))+"</Value></ResourceRecord>")
	})
}

func (b *route53) drop(ctx context.Context, zone string, r record) error {
	return b.change(ctx, zone, r, func(all []route53Set) (changes string, err error) {
		for _, s := range all {
			lines, gone := s.read(), route53Same(r)
			if !slices.ContainsFunc(lines, gone) {
				continue
			}
			if s.Traffic != "" {
				return "", route53Special(r.Name)
			}
			if !slices.ContainsFunc(lines, func(x record) bool { return !gone(x) }) {
				changes += route53Change("DELETE", s.Raw)
				continue
			}
			more, err := s.with(func(i int) bool { return !gone(lines[i]) }, "")
			if err != nil {
				return "", err
			}
			changes += more
		}
		return changes, nil
	})
}

func route53Special(name string) error {
	return core.Conflict("name_special", core.Tf("At %s, %s already leads elsewhere through an alias or a routing policy. Delete that record there first, or choose another name.", "%s üzerinde %s zaten bir takma ad (alias) ya da yönlendirme kuralı (routing policy) ile başka bir yere gidiyor. Önce o kaydı orada silin ya da başka bir ad seçin.", route53Name, name))
}

// with replaces a set by one that holds the lines to keep and one more. Amazon does both at once or nothing, and refuses
// when the set is no longer as we read it: so nobody's change is lost in between.
func (s route53Set) with(keep func(int) bool, more string) (string, error) {
	const from, to = "<ResourceRecords>", "</ResourceRecords>"
	head, rest, ok := strings.Cut(s.Raw, from)
	_, tail, ok2 := strings.Cut(rest, to)
	if !ok || !ok2 {
		return "", errAway(route53Name).With(errors.New("a record set in an unknown form"))
	}
	var lines strings.Builder
	for i, x := range s.Records {
		if keep(i) {
			lines.WriteString("<ResourceRecord>" + x.Raw + "</ResourceRecord>")
		}
	}
	return route53Change("DELETE", s.Raw) + route53Change("CREATE", head+from+lines.String()+more+to+tail), nil
}

// change reads the sets of one name and kind, and sends what edit makes of them. When somebody else was faster it does
// so again.
func (b *route53) change(ctx context.Context, zone string, r record, edit func([]route53Set) (string, error)) error {
	id, err := b.zone(ctx, zone)
	if err != nil {
		return err
	}
	var last string
	for range 5 {
		all, no := b.sets(ctx, id, r.Name)
		if no != nil {
			return no
		}
		changes, no := edit(slices.DeleteFunc(all, func(s route53Set) bool { return s.Type != r.Type }))
		if no != nil || changes == "" {
			return no
		}
		if changes == last { // nothing moved, so this was the reason
			return err
		}
		if err = b.send(ctx, id, changes); refused(err).Code != "InvalidChangeBatch" {
			return err
		}
		last = changes
	}
	return err
}

func (b *route53) send(ctx context.Context, zone, changes string) error {
	return b.ask(ctx, http.MethodPost, "/2013-04-01/hostedzone/"+zone+"/rrset/", nil, xml.Header+`<ChangeResourceRecordSetsRequest xmlns="`+route53Space+`"><ChangeBatch><Changes>`+
		changes+`</Changes></ChangeBatch></ChangeResourceRecordSetsRequest>`, nil)
}

func route53Change(action, set string) string {
	return "<Change><Action>" + action + "</Action><ResourceRecordSet>" + set + "</ResourceRecordSet></Change>"
}

func route53New(r record) string {
	return fmt.Sprintf("<Name>%s.</Name><Type>%s</Type><TTL>%d</TTL><ResourceRecords><ResourceRecord><Value>%s</Value></ResourceRecord></ResourceRecords>",
		route53Safe(strings.ToLower(r.Name)), r.Type, r.TTL, route53Safe(route53Value(r)))
}

func route53Safe(s string) string {
	var b bytes.Buffer
	xml.EscapeText(&b, []byte(s))
	return b.String()
}

// route53Same tells which lines say the same as r. An IPv6 address can be written in many ways.
func route53Same(r record) func(record) bool {
	tidy := func(x record) record {
		if a, err := netip.ParseAddr(x.Value); err == nil && x.Type != "TXT" {
			x.Value = a.String()
		}
		return x
	}
	return func(o record) bool { return tidy(r).same(tidy(o)) }
}

func route53Host(v string) string {
	return strings.ToLower(strings.TrimSuffix(route53Plain(v, false), "."))
}

// route53Plain resolves \" and \052, which is how Amazon writes a star in a name. Of a text it takes what stands between
// quotation marks and joins the pieces.
func route53Plain(v string, text bool) string {
	var out strings.Builder
	in := !text
	for i := 0; i < len(v); i++ {
		switch c := v[i]; {
		case c == '\\' && i+1 < len(v):
			i++
			if n, err := strconv.ParseUint(v[i:min(i+3, len(v))], 8, 8); err == nil && i+3 <= len(v) {
				out.WriteByte(byte(n))
				i += 2
			} else {
				out.WriteByte(v[i])
			}
		case c == '"' && text:
			in = !in
		case in:
			out.WriteByte(c)
		}
	}
	return out.String()
}

// route53Value writes a value as Amazon wants it: a text in pieces of at most 255 characters.
func route53Value(r record) string {
	if r.Type != "TXT" {
		return r.Value
	}
	var out strings.Builder
	out.WriteByte('"')
	for i := range len(r.Value) {
		if i > 0 && i%255 == 0 {
			out.WriteString(`" "`)
		}
		switch c := r.Value[i]; {
		case c == '"' || c == '\\':
			out.WriteString(`\` + string(c))
		case c < ' ' || c > '~':
			fmt.Fprintf(&out, `\%03o`, c)
		default:
			out.WriteByte(c)
		}
	}
	return out.String() + `"`
}

// ask sends one request and reads the XML of the answer. Amazon refuses what comes too fast and wants to be asked again, each time a little later.
func (b *route53) ask(ctx context.Context, method, path string, q url.Values, body string, out any) (err error) {
	for i := range 4 {
		if i > 0 {
			select {
			case <-ctx.Done():
				return errAway(b.name).With(ctx.Err())
			case <-time.After(time.Duration(i) * pause):
			}
		}
		err = b.once(ctx, method, path, q, body, out)
		if !slices.Contains(route53Busy, refused(err).Code) {
			return err
		}
	}
	return err
}

func (b *route53) once(ctx context.Context, method, path string, q url.Values, body string, out any) error {
	ctx, cancel := context.WithTimeout(ctx, answerTime)
	defer cancel()
	r, err := http.NewRequestWithContext(ctx, method, b.base+path, strings.NewReader(body))
	if err != nil {
		return err
	}
	r.URL.RawQuery = strings.ReplaceAll(q.Encode(), "+", "%20") // the signature knows no plus for a space
	r.Header.Set("User-Agent", "gocker")
	if body != "" {
		r.Header.Set("Content-Type", "text/xml")
	}
	route53Sign(r, body, b.id, b.secret, "route53", time.Now())
	res, err := b.http.Do(r)
	if err != nil {
		return errAway(b.name).With(withoutAddress(err))
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(res.Body, answerSize))
	if err != nil {
		return errAway(b.name).With(withoutAddress(err))
	}
	if res.StatusCode < 200 || res.StatusCode > 299 {
		return b.no(res.StatusCode, raw)
	}
	if out == nil {
		return nil
	}
	if err := xml.Unmarshal(raw, out); err != nil {
		return errAway(b.name).With(fmt.Errorf("status %d: %w", res.StatusCode, err))
	}
	return nil
}

var route53Busy = []string{"Throttling", "ThrottlingException", "PriorRequestNotComplete"}

// route53Words reads a refusal. The one of a whole batch has a form of its own, with a list of reasons.
func route53Words(_ int, raw []byte) (code, said string) {
	var x struct {
		XMLName xml.Name
		Code    string   `xml:"Error>Code"`
		Said    string   `xml:"Error>Message"`
		All     []string `xml:"Messages>Message"`
	}
	if xml.Unmarshal(raw, &x) != nil {
		return "", ""
	}
	if x.XMLName.Local == "InvalidChangeBatch" {
		x.Code = x.XMLName.Local
	}
	return x.Code, strings.Join(append(x.All, x.Said), " ")
}

func route53Means(_ int, code, said string) *core.Error {
	switch {
	case slices.Contains(route53Busy, code):
		return errAway(route53Name)
	case code == "NotAuthorized": // it comes with 401, which elsewhere means a wrong key
		return errRights(route53Name)
	case strings.HasPrefix(said, "Signature expired"), strings.HasPrefix(said, "Signature not yet current"):
		return core.Conflict("clock_wrong", core.Tf("%s says that the clock of this machine is wrong. Set it right and try again.", "%s bu makinenin saatinin yanlış olduğunu söylüyor. Saati düzeltip yeniden deneyin.", route53Name))
	case slices.Contains([]string{"InvalidClientTokenId", "UnrecognizedClientException", "SignatureDoesNotMatch", "IncompleteSignature", "MissingAuthenticationToken"}, code):
		return errKey(route53Name)
	}
	return nil
}

// route53Sign adds the signature of version 4 (https://docs.aws.amazon.com/IAM/latest/UserGuide/reference_sigv-create-signed-request.html).
func route53Sign(r *http.Request, body, id, secret, service string, now time.Time) {
	at := now.UTC().Format("20060102T150405Z")
	scope := at[:8] + "/us-east-1/" + service + "/aws4_request"
	r.Header.Set("X-Amz-Date", at)
	headers, signed := "host:"+r.URL.Host+"\nx-amz-date:"+at+"\n", "host;x-amz-date"
	if t := r.Header.Get("Content-Type"); t != "" {
		headers, signed = "content-type:"+t+"\n"+headers, "content-type;"+signed
	}
	hash := func(s string) string { sum := sha256.Sum256([]byte(s)); return hex.EncodeToString(sum[:]) }
	canonical := strings.Join([]string{r.Method, r.URL.EscapedPath(), r.URL.RawQuery, headers, signed, hash(body)}, "\n")
	key := []byte("AWS4" + secret)
	for _, part := range append(strings.Split(scope, "/"), "AWS4-HMAC-SHA256\n"+at+"\n"+scope+"\n"+hash(canonical)) {
		m := hmac.New(sha256.New, key)
		m.Write([]byte(part))
		key = m.Sum(nil)
	}
	r.Header.Set("Authorization", "AWS4-HMAC-SHA256 Credential="+id+"/"+scope+", SignedHeaders="+signed+", Signature="+hex.EncodeToString(key))
}
