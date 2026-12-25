package rent

import (
	"cmp"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/boracomet/gocker/internal/core"
)

// route53Copy answers as https://docs.aws.amazon.com/Route53/latest/APIReference/ shows, and refuses what that
// documentation says is refused.
type route53Copy struct {
	mu     sync.Mutex
	zones  []route53CopyZone
	page   int                                 // most entries in one answer
	denied func(action, zone string) bool      // what the policy of the key does not allow
	first  func(r *http.Request) (int, string) // answers in its place while it returns a status
	posts  int
}

type route53CopyZone struct {
	id, name, more string // more is XML that stands in the zone
	sets           []route53Node
}

// route53Node is any piece of XML: a record set is kept as it was sent, with everything in it.
type route53Node struct {
	XMLName xml.Name
	Text    string        `xml:",chardata"`
	In      []route53Node `xml:",any"`
}

func (n route53Node) String() string {
	var in strings.Builder
	for _, x := range n.In {
		in.WriteString(x.String())
	}
	if in.Len() == 0 {
		xml.EscapeText(&in, []byte(n.Text))
	}
	return "<" + n.XMLName.Local + ">" + in.String() + "</" + n.XMLName.Local + ">"
}

func (n route53Node) get(name string) string {
	for _, x := range n.In {
		if x.XMLName.Local == name {
			return cmp.Or(strings.TrimSpace(x.Text), "yes")
		}
	}
	return ""
}

func (n route53Node) values() (out []string) {
	for _, x := range n.In {
		if x.XMLName.Local == "ResourceRecords" {
			for _, y := range x.In {
				out = append(out, y.get("Value"))
			}
		}
	}
	return out
}

func (n route53Node) key() string { return n.get("Name") + " " + n.get("Type") }

var route53Odd = regexp.MustCompile(`[^a-z0-9_.\\-]`)

// route53Read takes a record set as it comes in, and keeps its name as Amazon returns it.
func route53Read(s string) route53Node {
	var n route53Node
	if err := xml.Unmarshal([]byte(s), &n); err != nil {
		panic(err)
	}
	for i, x := range n.In {
		if x.XMLName.Local == "Name" {
			name := strings.TrimSuffix(strings.ToLower(x.Text), ".") + "."
			n.In[i].Text = route53Odd.ReplaceAllStringFunc(name, func(c string) string { return fmt.Sprintf(`\%03o`, c[0]) })
		}
	}
	return n
}

func route53Plainly(name, typ, ttl string, values ...string) route53Node {
	s := "<ResourceRecordSet><Name>" + name + "</Name><Type>" + typ + "</Type><TTL>" + ttl + "</TTL><ResourceRecords>"
	for _, v := range values {
		s += "<ResourceRecord><Value>" + v + "</Value></ResourceRecord>"
	}
	return route53Read(s + "</ResourceRecords></ResourceRecordSet>")
}

func newRoute53Copy() *route53Copy {
	const public = "<Config><Comment>mine</Comment><PrivateZone>false</PrivateZone></Config>"
	return &route53Copy{page: 100, zones: []route53CopyZone{
		{id: "Z111111QQQQQQQ", name: "example.com.", more: public, sets: []route53Node{
			route53Plainly("example.com", "MX", "3600", "10 mail.example.com"),
			route53Plainly("example.com", "TXT", "3600", `"v=spf1 mx -all"`),
			route53Plainly("www.example.com", "A", "3600", "203.0.113.9"),
		}},
		{id: "Z222222VVVVVVV", name: "example.org.", more: public},
	}}
}

// route53Order is how both lists are sorted: by name with its labels turned round.
func route53Order(name string) string {
	parts := strings.Split(strings.TrimSuffix(name, "."), ".")
	slices.Reverse(parts)
	return strings.Join(parts, ".") + "."
}

func (c *route53Copy) lines(zone string) (out []string) {
	for _, z := range c.zones {
		for _, s := range z.sets {
			for _, v := range s.values() {
				if z.name == zone+"." {
					out = append(out, strings.ReplaceAll(strings.TrimSuffix(s.get("Name"), "."), `\052`, "*")+" "+s.get("Type")+" "+unquoted(v))
				}
			}
		}
	}
	return out
}

var route53Auth = regexp.MustCompile(`^AWS4-HMAC-SHA256 Credential=(\w+)/(\d{8})/us-east-1/route53/aws4_request, SignedHeaders=([a-z0-9;-]+), Signature=([0-9a-f]{64})$`)

// signed computes the signature from what arrived, as the user guide of IAM describes it.
func (c *route53Copy) signed(r *http.Request, body []byte) (status int, code, said string) {
	m := route53Auth.FindStringSubmatch(r.Header.Get("Authorization"))
	if m == nil {
		return 403, "IncompleteSignature", "The request signature does not conform to AWS standards."
	}
	if m[1] != "AKIAGOOD" {
		return 403, "InvalidClientTokenId", "The security token included in the request is invalid."
	}
	var head, query []string
	for _, h := range strings.Split(m[3], ";") {
		v := r.Header.Get(h)
		if h == "host" {
			v = r.Host
		}
		head = append(head, h+":"+v+"\n")
	}
	encode := func(s string) string { return strings.ReplaceAll(url.QueryEscape(s), "+", "%20") }
	for k, all := range r.URL.Query() {
		query = append(query, encode(k)+"="+encode(all[0]))
	}
	slices.Sort(query)
	sum := func(b []byte) string { x := sha256.Sum256(b); return hex.EncodeToString(x[:]) }
	text := r.Method + "\n" + r.URL.Path + "\n" + strings.Join(query, "&") + "\n" + strings.Join(head, "") + "\n" + m[3] + "\n" + sum(body)
	mac := func(key []byte, s string) []byte {
		h := hmac.New(sha256.New, key)
		h.Write([]byte(s))
		return h.Sum(nil)
	}
	key := mac(mac(mac(mac([]byte("AWS4"+"good/secret"), m[2]), "us-east-1"), "route53"), "aws4_request")
	want := hex.EncodeToString(mac(key, "AWS4-HMAC-SHA256\n"+r.Header.Get("X-Amz-Date")+"\n"+m[2]+"/us-east-1/route53/aws4_request\n"+sum([]byte(text))))
	if want != m[4] || !strings.Contains(m[3], "host") || !strings.Contains(m[3], "x-amz-date") {
		return 403, "SignatureDoesNotMatch", "The request signature we calculated does not match the signature you provided."
	}
	return 0, "", ""
}

func (c *route53Copy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	c.mu.Lock()
	defer c.mu.Unlock()
	w.Header().Set("Content-Type", "text/xml")
	no := func(status int, code, said string) {
		w.WriteHeader(status)
		fmt.Fprintf(w, `<?xml version="1.0"?><ErrorResponse xmlns="%s"><Error><Type>Sender</Type><Code>%s</Code><Message>%s</Message></Error><RequestId>b25f48e8</RequestId></ErrorResponse>`, route53Space, code, said)
	}
	body, _ := io.ReadAll(r.Body)
	if status, code, said := c.signed(r, body); status != 0 {
		no(status, code, said)
		return
	}
	if c.first != nil {
		if status, code := c.first(r); status != 0 {
			no(status, code, "Rate exceeded")
			return
		}
	}
	id, _, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/2013-04-01/hostedzone/"), "/")
	at := slices.IndexFunc(c.zones, func(z route53CopyZone) bool { return z.id == id })
	action := map[string]string{"GET": "ListResourceRecordSets", "POST": "ChangeResourceRecordSets"}[r.Method]
	if r.URL.Path == "/2013-04-01/hostedzonesbyname" {
		action, id = "ListHostedZonesByName", ""
	}
	q := r.URL.Query()
	switch {
	case c.denied != nil && c.denied(action, id):
		no(403, "AccessDenied", "User: arn:aws:iam::1:user/x is not authorized to perform: route53:"+action)
	case action == "ListHostedZonesByName":
		c.list(w, q)
	case at < 0:
		no(404, "NoSuchHostedZone", "No hosted zone found with ID: "+id)
	case r.Method == "GET":
		if q.Get("type") != "" && q.Get("name") == "" {
			no(400, "InvalidInput", "type without name")
			return
		}
		c.records(w, c.zones[at], q)
	default:
		c.posts++
		if why := c.change(&c.zones[at], body); why != "" {
			w.WriteHeader(400)
			fmt.Fprintf(w, `<?xml version="1.0"?><InvalidChangeBatch xmlns="%s"><Messages><Message>%s</Message></Messages><RequestId>b25f48e8</RequestId></InvalidChangeBatch>`, route53Space, why)
			return
		}
		fmt.Fprintf(w, `<?xml version="1.0"?><ChangeResourceRecordSetsResponse xmlns="%s"><ChangeInfo><Id>/change/C1</Id><Status>PENDING</Status><SubmittedAt>2026-12-25T10:00:00Z</SubmittedAt></ChangeInfo></ChangeResourceRecordSetsResponse>`, route53Space)
	}
}

func (c *route53Copy) list(w io.Writer, q url.Values) {
	all := slices.Clone(c.zones)
	slices.SortFunc(all, func(a, b route53CopyZone) int {
		return cmp.Or(strings.Compare(route53Order(a.name), route53Order(b.name)), strings.Compare(a.id, b.id))
	})
	from := route53Order(q.Get("dnsname"))
	all = slices.DeleteFunc(all, func(z route53CopyZone) bool {
		o := route53Order(z.name)
		return q.Get("dnsname") != "" && (o < from || o == from && z.id < q.Get("hostedzoneid"))
	})
	fmt.Fprintf(w, `<?xml version="1.0"?><ListHostedZonesByNameResponse xmlns="%s"><HostedZones>`, route53Space)
	for i, z := range all {
		if i == c.page {
			fmt.Fprintf(w, "</HostedZones><IsTruncated>true</IsTruncated><NextDNSName>%s</NextDNSName><NextHostedZoneId>%s</NextHostedZoneId><MaxItems>%d</MaxItems></ListHostedZonesByNameResponse>", z.name, z.id, c.page)
			return
		}
		fmt.Fprintf(w, "<HostedZone><Id>/hostedzone/%s</Id><Name>%s</Name><CallerReference>x</CallerReference>%s<ResourceRecordSetCount>%d</ResourceRecordSetCount></HostedZone>", z.id, z.name, z.more, len(z.sets))
	}
	io.WriteString(w, "</HostedZones><IsTruncated>false</IsTruncated><MaxItems>100</MaxItems></ListHostedZonesByNameResponse>")
}

func (c *route53Copy) records(w io.Writer, z route53CopyZone, q url.Values) {
	order := func(name, typ, id string) string { return route53Order(name) + "\x00" + typ + "\x00" + id }
	of := func(s route53Node) string { return order(s.get("Name"), s.get("Type"), s.get("SetIdentifier")) }
	all := slices.Clone(z.sets)
	slices.SortFunc(all, func(a, b route53Node) int { return strings.Compare(of(a), of(b)) })
	from := q.Get("name") // compared as it comes: the documentation only shows the form in which names are returned
	all = slices.DeleteFunc(all, func(s route53Node) bool { return of(s) < order(from, q.Get("type"), q.Get("identifier")) })
	fmt.Fprintf(w, `<?xml version="1.0"?><ListResourceRecordSetsResponse xmlns="%s"><ResourceRecordSets>`, route53Space)
	for i, s := range all {
		if i == c.page {
			fmt.Fprintf(w, "</ResourceRecordSets><IsTruncated>true</IsTruncated><MaxItems>%d</MaxItems><NextRecordName>%s</NextRecordName><NextRecordType>%s</NextRecordType>", c.page, s.get("Name"), s.get("Type"))
			if s.get("SetIdentifier") != "" {
				fmt.Fprintf(w, "<NextRecordIdentifier>%s</NextRecordIdentifier>", s.get("SetIdentifier"))
			}
			io.WriteString(w, "</ListResourceRecordSetsResponse>")
			return
		}
		io.WriteString(w, s.String())
	}
	io.WriteString(w, "</ResourceRecordSets><IsTruncated>false</IsTruncated><MaxItems>300</MaxItems></ListResourceRecordSetsResponse>")
}

var route53Text = regexp.MustCompile(`^"([ !#-\[\]-~]|\\["\\]|\\[0-3][0-7]{2}){0,255}"( "([ !#-\[\]-~]|\\["\\]|\\[0-3][0-7]{2}){0,255}")*$`)

// change does all of a batch or nothing, and says why not.
func (c *route53Copy) change(z *route53CopyZone, body []byte) string {
	var in struct {
		XMLName xml.Name `xml:"https://route53.amazonaws.com/doc/2013-04-01/ ChangeResourceRecordSetsRequest"`
		Changes []struct {
			Action string
			Set    route53Node `xml:"ResourceRecordSet"`
		} `xml:"ChangeBatch>Changes>Change"`
	}
	if err := xml.Unmarshal(body, &in); err != nil {
		return err.Error()
	}
	sets := slices.Clone(z.sets)
	for _, x := range in.Changes {
		s := route53Read(x.Set.String())
		what := fmt.Sprintf("resource record set [name='%s', type='%s']", s.get("Name"), s.get("Type"))
		same := func(o route53Node) bool {
			return o.key() == s.key() && o.get("SetIdentifier") == s.get("SetIdentifier")
		}
		at := slices.IndexFunc(sets, same)
		if x.Action == "DELETE" {
			if at < 0 {
				return "Tried to delete " + what + " but it was not found"
			}
			if sets[at].String() != s.String() {
				return "Tried to delete " + what + " but the values provided do not match the current values"
			}
			sets = slices.Delete(sets, at, at+1)
			continue
		}
		if x.Action != "CREATE" {
			return "unknown action"
		}
		if at >= 0 {
			return "Tried to create " + what + " but it already exists"
		}
		values := s.values()
		for i, v := range values {
			if s.get("Type") == "TXT" && !route53Text.MatchString(v) {
				return "InvalidCharacterString (Value should be enclosed in quotation marks) encountered with '" + v + "'"
			}
			if slices.Contains(values[:i], v) {
				return "InvalidChangeBatch: duplicate value"
			}
		}
		if len(values) == 0 && s.get("AliasTarget") == "" {
			return "no values"
		}
		cname := s.get("Type") == "CNAME"
		if cname && (len(values) > 1 || s.get("Name") == z.name) {
			return "RRSet of type CNAME is not permitted here"
		}
		for _, o := range sets {
			if o.get("Name") != s.get("Name") {
				continue
			}
			if cname != (o.get("Type") == "CNAME") {
				return "RRSet of type " + s.get("Type") + " with DNS name " + s.get("Name") + " is not permitted because a conflicting RRSet of type " + o.get("Type") + " with the same DNS name already exists in zone " + z.name
			}
			if o.key() == s.key() && (o.get("SetIdentifier") == "") != (s.get("SetIdentifier") == "") {
				return "a simple record and one with a routing policy cannot share a name"
			}
		}
		sets = append(sets, s)
	}
	z.sets = sets
	return ""
}

var route53Good = key{"id": "AKIAGOOD", "secret": "good/secret"}

func openRoute53(t *testing.T, change func(*route53Copy)) (book, *route53Copy) {
	c := newRoute53Copy()
	if change != nil {
		change(c)
	}
	x := namesTrial{kind: route53Kind, good: route53Good, serve: func(*testing.T) namesReplica { return c }}
	b, _ := x.open(t, x.good, nil)
	return b, c
}

func route53Code(err error) string {
	var told *core.Error
	errors.As(err, &told)
	if told == nil {
		return ""
	}
	return told.Code
}

func TestRoute53Names(t *testing.T) {
	for _, wrong := range []key{{"id": "AKIAWRONG", "secret": "good/secret"}, {"id": "AKIAGOOD", "secret": "bad/secret"}} {
		namesTrial{kind: route53Kind, good: route53Good, wrong: wrong, serve: func(*testing.T) namesReplica { return newRoute53Copy() }}.run(t)
	}
}

// The first example of the test suite for signature version 4 that Amazon publishes ("get-vanilla").
func TestRoute53Sign(t *testing.T) {
	r, _ := http.NewRequest("GET", "https://example.amazonaws.com/", nil)
	route53Sign(r, "", "AKIDEXAMPLE", "wJalrXUtnFEMI/K7MDENG+bPxRfiCYEXAMPLEKEY", "service", time.Date(2015, 8, 30, 12, 36, 0, 0, time.UTC))
	if got := r.Header.Get("Authorization"); !strings.HasSuffix(got, "Signature=5fa00fa31553b73ebf1942676e86291e8372ff2a2260956d9b8aae1d763fbf31") {
		t.Error(got)
	}
}

func TestRoute53KeepsWhatOthersWrote(t *testing.T) {
	theirs := route53Read(`<ResourceRecordSet><Name>api.example.com</Name><Type>A</Type><TTL>77</TTL><ResourceRecords><ResourceRecord><Value>192.0.2.1</Value></ResourceRecord><ResourceRecord><Value>192.0.2.2</Value></ResourceRecord></ResourceRecords><HealthCheckId>h-1</HealthCheckId><NewThing><A>1</A></NewThing></ResourceRecordSet>`)
	texts := route53Plainly("_acme-challenge.example.com", "TXT", "900", `"one \"two\" \351" "three \\ &amp;"`)
	b, c := openRoute53(t, func(c *route53Copy) { c.zones[0].sets = append(c.zones[0].sets, theirs, texts) })
	was := fmt.Sprint(c.zones[0].sets)
	for _, r := range []record{
		{Type: "A", Name: "api.example.com", Value: "198.51.100.7", TTL: 300},
		{Type: "TXT", Name: "_acme-challenge.example.com", Value: "Kx3", TTL: 60},
	} {
		if err := b.add(t.Context(), "example.com", r); err != nil {
			t.Fatal(err)
		}
		if got := fmt.Sprint(c.zones[0].sets); !strings.Contains(got, "<TTL>77</TTL>") || !strings.Contains(got, "<HealthCheckId>h-1</HealthCheckId><NewThing><A>1</A></NewThing>") || !strings.Contains(got, r.Value) {
			t.Error(got)
		}
		posts := c.posts
		if err := b.add(t.Context(), "example.com", r); err != nil || c.posts != posts {
			t.Errorf("written twice: %v", err)
		}
		if err := b.drop(t.Context(), "example.com", record{Type: r.Type, Name: r.Name, Value: r.Value}); err != nil {
			t.Fatal(err)
		}
	}
	slices.SortFunc(c.zones[0].sets, func(a, b route53Node) int { return strings.Compare(a.key(), b.key()) })
	now := fmt.Sprint(c.zones[0].sets)
	for _, s := range []route53Node{theirs, texts} {
		if !strings.Contains(now, s.String()) {
			t.Errorf("changed: %s\nwas %s", now, was)
		}
	}
	got, err := b.records(t.Context(), "example.com", "_acme-challenge.example.com")
	if err != nil || len(got) != 1 || got[0].Value != "one \"two\" \xe9three \\ &" {
		t.Errorf("%+v %v", got, err)
	}
}

func TestRoute53TwoWriters(t *testing.T) {
	name := "_acme-challenge.example.com"
	b, c := openRoute53(t, func(c *route53Copy) {
		c.first = func(r *http.Request) (int, string) {
			if r.Method == "POST" && c.posts == 0 { // somebody writes between our reading and our writing
				c.zones[0].sets = append(c.zones[0].sets, route53Plainly(name, "TXT", "60", `"theirs"`))
			}
			return 0, ""
		}
	})
	if err := b.add(t.Context(), "example.com", record{Type: "TXT", Name: name, Value: "ours", TTL: 60}); err != nil {
		t.Fatal(err)
	}
	if got := c.lines("example.com"); !slices.Contains(got, name+" TXT theirs") || !slices.Contains(got, name+" TXT ours") {
		t.Error(got)
	}
	c.first = func(r *http.Request) (int, string) {
		if r.Method == "POST" && c.posts == 2 {
			c.zones[0].sets[len(c.zones[0].sets)-1] = route53Plainly(name, "TXT", "60", `"ours"`, `"third"`)
		}
		return 0, ""
	}
	if err := b.drop(t.Context(), "example.com", record{Type: "TXT", Name: name, Value: "ours"}); err != nil {
		t.Fatal(err)
	}
	if got := c.lines("example.com"); !slices.Contains(got, name+" TXT third") || slices.Contains(got, name+" TXT ours") {
		t.Error(got)
	}
}

func TestRoute53AliasAndPolicy(t *testing.T) {
	alias := `<ResourceRecordSet><Name>cdn.example.com</Name><Type>A</Type><AliasTarget><HostedZoneId>Z2FDTNDATAQYW2</HostedZoneId><DNSName>d1.cloudfront.net.</DNSName><EvaluateTargetHealth>false</EvaluateTargetHealth></AliasTarget></ResourceRecordSet>`
	weighted := func(id, value string) route53Node {
		return route53Read(`<ResourceRecordSet><Name>eu.example.com</Name><Type>A</Type><SetIdentifier>` + id + `</SetIdentifier><Weight>5</Weight><TTL>60</TTL><ResourceRecords><ResourceRecord><Value>` + value + `</Value></ResourceRecord></ResourceRecords></ResourceRecordSet>`)
	}
	b, c := openRoute53(t, func(c *route53Copy) {
		c.page = 1 // every line on a page of its own, with an identifier that needs care in the address
		c.zones[0].sets = append(c.zones[0].sets, route53Read(alias), weighted("one + a", "192.0.2.1"), weighted("two / b?=c", "192.0.2.2"))
	})
	was := fmt.Sprint(c.zones)
	for name, want := range map[string]string{"cdn.example.com": "d1.cloudfront.net", "eu.example.com": "192.0.2.1 192.0.2.2"} {
		all, err := b.records(t.Context(), "example.com", name)
		var got []string
		for _, r := range all {
			got = append(got, r.Value)
		}
		if strings.Join(got, " ") != want || err != nil {
			t.Errorf("%s: %v %v", name, got, err)
		}
		mine := record{Type: "A", Name: name, Value: "198.51.100.7", TTL: 60}
		if err := b.add(t.Context(), "example.com", mine); route53Code(err) != "name_special" {
			t.Errorf("%s: %v", name, err)
		}
		if err := b.drop(t.Context(), "example.com", mine); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	if now := fmt.Sprint(c.zones); now != was {
		t.Errorf("changed: %s", now)
	}
	if err := b.drop(t.Context(), "example.com", record{Type: "A", Name: "eu.example.com", Value: "192.0.2.1"}); err != nil {
		t.Error(err)
	}
	if got := c.lines("example.com"); slices.Contains(got, "eu.example.com A 192.0.2.1") || !slices.Contains(got, "eu.example.com A 192.0.2.2") {
		t.Error(got)
	}
}

// Records that stand between the star as we write it and as Amazon keeps it must not hide it.
func TestRoute53Star(t *testing.T) {
	b, c := openRoute53(t, func(c *route53Copy) {
		c.zones[0].sets = append(c.zones[0].sets, route53Plainly("1.example.com", "A", "60", "192.0.2.1"), route53Plainly("*.example.com", "A", "77", "192.0.2.2"))
	})
	mine := record{Type: "A", Name: "*.example.com", Value: "198.51.100.7", TTL: 60}
	if err := b.add(t.Context(), "example.com", mine); err != nil {
		t.Fatal(err)
	}
	if got, err := b.records(t.Context(), "example.com", "*.example.com"); err != nil || len(got) != 2 || got[0].TTL != 77 {
		t.Errorf("%+v %v", got, err)
	}
	if err := b.drop(t.Context(), "example.com", mine); err != nil {
		t.Fatal(err)
	}
	if got := c.lines("example.com"); len(got) != 5 || !slices.Contains(got, "*.example.com A 192.0.2.2") {
		t.Error(got)
	}
}

// A record that a traffic policy made looks like any other, but only the policy may change it.
func TestRoute53TrafficPolicy(t *testing.T) {
	b, c := openRoute53(t, func(c *route53Copy) {
		c.zones[0].sets = append(c.zones[0].sets, route53Read(`<ResourceRecordSet><Name>eu.example.com</Name><Type>A</Type><TTL>60</TTL><ResourceRecords><ResourceRecord><Value>192.0.2.1</Value></ResourceRecord></ResourceRecords><TrafficPolicyInstanceId>t-1</TrafficPolicyInstanceId></ResourceRecordSet>`))
	})
	theirs, mine := record{Type: "A", Name: "eu.example.com", Value: "192.0.2.1"}, record{Type: "A", Name: "eu.example.com", Value: "198.51.100.7", TTL: 60}
	if err := b.add(t.Context(), "example.com", mine); route53Code(err) != "name_special" {
		t.Error(err)
	}
	if err := b.drop(t.Context(), "example.com", theirs); route53Code(err) != "name_special" {
		t.Error(err)
	}
	if err := b.drop(t.Context(), "example.com", mine); err != nil {
		t.Error(err)
	}
	if c.posts != 0 {
		t.Error("something was sent")
	}
}

func TestRoute53Zones(t *testing.T) {
	b, c := openRoute53(t, func(c *route53Copy) {
		c.page = 2
		for i := range 5 {
			c.zones = append(c.zones, route53CopyZone{id: "ZN" + strconv.Itoa(i), name: fmt.Sprintf("n%d.net.", i)})
		}
		c.zones = append(c.zones,
			route53CopyZone{id: "ZSHOP", name: "shop.example.com."},
			route53CopyZone{id: "ZPRIV", name: "example.com.", more: "<Config><PrivateZone>true</PrivateZone></Config>"},
			route53CopyZone{id: "ZPRIV2", name: "inside.example.", more: "<Config><PrivateZone>true</PrivateZone></Config>"},
			route53CopyZone{id: "ZLINK", name: "map.example.", more: "<LinkedService><ServicePrincipal>servicediscovery.amazonaws.com</ServicePrincipal></LinkedService>"},
			route53CopyZone{id: "ZTWO1", name: "twice.net."}, route53CopyZone{id: "ZTWO2", name: "twice.net."})
	})
	got, err := b.zones(t.Context())
	if want := []string{"example.com", "example.org", "n0.net", "n1.net", "n2.net", "n3.net", "n4.net", "shop.example.com", "twice.net"}; err != nil || !slices.Equal(got, want) {
		t.Errorf("%v %v", got, err)
	}
	deep := record{Type: "A", Name: "a.b.shop.example.com", Value: "198.51.100.7", TTL: 60}
	if err := b.add(t.Context(), "shop.example.com", deep); err != nil {
		t.Fatal(err)
	}
	if len(c.lines("shop.example.com")) != 1 || len(c.lines("example.com")) != 3 {
		t.Error("it stands in the wrong zone")
	}
	for zone, want := range map[string]string{"twice.net": "zone_twice", "inside.example": "zone_unknown", "gone.net": "zone_unknown"} {
		if err := b.add(t.Context(), zone, record{Type: "A", Name: "a." + zone, Value: "198.51.100.7"}); route53Code(err) != want {
			t.Errorf("%s: %v", zone, err)
		}
	}
}

func TestRoute53Rights(t *testing.T) {
	for what, x := range map[string]struct {
		denied func(action, zone string) bool
		want   string
	}{
		"may only read":     {func(a, _ string) bool { return a == "ChangeResourceRecordSets" }, "key_rights"},
		"may not list":      {func(a, _ string) bool { return a == "ListHostedZonesByName" }, "key_rights"},
		"for one domain":    {func(a, z string) bool { return z == "Z111111QQQQQQQ" }, ""},
		"may do everything": {nil, ""},
	} {
		b, c := openRoute53(t, func(c *route53Copy) { c.denied = x.denied })
		was := fmt.Sprint(c.zones)
		if err := b.try(t.Context()); route53Code(err) != x.want || (err == nil) != (x.want == "") {
			t.Errorf("%s: %v", what, err)
		}
		if fmt.Sprint(c.zones) != was {
			t.Errorf("%s: something changed", what)
		}
		if what == "for one domain" {
			if err := b.add(t.Context(), "example.com", record{Type: "A", Name: "a.example.com", Value: "198.51.100.7"}); route53Code(err) != "key_rights" {
				t.Error(err)
			}
		}
	}
}

func TestRoute53Refusals(t *testing.T) {
	b, c := openRoute53(t, nil)
	err := b.add(t.Context(), "example.com", record{Type: "CNAME", Name: "www.example.com", Value: "shop.example.com", TTL: 60})
	if route53Code(err) != "company_refused" || !strings.Contains(err.Error(), "conflicting RRSet of type A") {
		t.Error(err)
	}
	left := 2
	c.first = func(r *http.Request) (int, string) {
		if left--; left >= 0 {
			return 400, []string{"Throttling", "PriorRequestNotComplete"}[left]
		}
		return 0, ""
	}
	if err := b.try(t.Context()); err != nil {
		t.Errorf("it did not ask again: %v", err)
	}
	c.first = func(*http.Request) (int, string) { return 400, "Throttling" }
	if err := b.try(t.Context()); route53Code(err) != "company_away" {
		t.Error(err)
	}
	c.first = func(*http.Request) (int, string) { return 401, "NotAuthorized" }
	if err := b.try(t.Context()); route53Code(err) != "key_rights" {
		t.Error(err)
	}
	if e := route53Means(403, "SignatureDoesNotMatch", "Signature expired: 20150830T123600Z is now earlier than 20150830T125100Z"); e == nil || e.Code != "clock_wrong" {
		t.Error(e)
	}
}

func TestRoute53Text(t *testing.T) {
	for _, v := range []string{"Kx3-9_aZ", `say "hi" \ 052`, "çay", strings.Repeat("a", 600), ""} {
		wire := route53Value(record{Type: "TXT", Value: v})
		if !route53Text.MatchString(wire) || route53Plain(wire, true) != v {
			t.Errorf("%q: %s", v, wire)
		}
	}
	a, b := record{Type: "AAAA", Name: "a.example.com", Value: "2001:0db8:0:0::7"}, record{Type: "AAAA", Name: "a.example.com", Value: "2001:db8::7"}
	if !route53Same(a)(b) {
		t.Error("the same address in two spellings")
	}
}
