package rent

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"hash"
	"io"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/net/dns/dnsmessage"

	"github.com/boracomet/gocker/internal/core"
)

const ownserverSecret = "bm90IGEgcmVhbCBzZWNyZXQsIG9ubHkgZm9yIHRlc3Rz"

// dnsReplica is a small DNS server as RFC 1034, 2136 and 8945 describe it. It reads and writes messages by itself, so
// that a mistake in the code it tests does not cancel out.
type dnsReplica struct {
	t       *testing.T
	address string
	mu      sync.Mutex
	zones   map[string][]dnsLine
	algo    string        // of its key
	locked  string        // a domain the key may not change
	plain   bool          // answers without a signature
	late    time.Duration // how far its clock is off
	updates int           // that changed something
}

type dnsLine struct {
	name string
	kind uint16
	ttl  uint32
	data string // as it stands in a message
}

var dnsKinds = map[uint16]string{1: "A", 5: "CNAME", 6: "SOA", 15: "MX", 16: "TXT", 28: "AAAA"}

// dnsWire writes a name into a message.
func dnsWire(name string) string {
	out := ""
	for _, l := range strings.Split(name, ".") {
		out += string(rune(len(l))) + l
	}
	return out + "\x00"
}

func dnsText(pieces ...string) (out string) {
	for _, p := range pieces {
		out += string([]byte{byte(len(p))}) + p
	}
	return out
}

func newDNSReplica(t *testing.T) *dnsReplica {
	soa := func(zone string) dnsLine {
		return dnsLine{zone, 6, 3600, dnsWire("ns1."+zone) + "\x05a.dmi\x07example\x00" + strings.Repeat("\x00\x00\x00\x09", 5)}
	}
	r := &dnsReplica{t: t, algo: "hmac-sha256", zones: map[string][]dnsLine{
		"example.com": {soa("example.com"), {"example.com", 15, 3600, "\x00\x0a" + dnsWire("mail.example.com")},
			{"example.com", 16, 3600, dnsText("v=spf1 mx", " -all")}, {"www.example.com", 1, 3600, "\xcb\x00\x71\x09"}},
		"example.org": {soa("example.org")},
	}}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	r.address = l.Addr().String()
	var wg sync.WaitGroup
	wg.Go(func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			wg.Go(func() {
				defer c.Close()
				for {
					size := make([]byte, 2)
					if _, err := io.ReadFull(c, size); err != nil {
						return
					}
					msg := make([]byte, binary.BigEndian.Uint16(size))
					if _, err := io.ReadFull(c, msg); err != nil {
						return
					}
					out := r.answer(msg)
					c.Write(append(binary.BigEndian.AppendUint16(nil, uint16(len(out))), out...))
				}
			})
		}
	})
	t.Cleanup(func() { l.Close(); wg.Wait() })
	return r
}

// dnsReader reads a message from the front.
type dnsReader struct {
	msg []byte
	at  int
}

func (d *dnsReader) n(size int) (out int) {
	for range size {
		out = out<<8 | int(d.msg[d.at])
		d.at++
	}
	return out
}

func (d *dnsReader) name() string {
	var labels []string
	at, jumped := d.at, false
	for {
		n := int(d.msg[at])
		at++
		if n >= 0xC0 {
			if !jumped {
				d.at, jumped = at+1, true
			}
			at = (n&0x3F)<<8 | int(d.msg[at])
			continue
		}
		if n == 0 {
			break
		}
		labels = append(labels, string(d.msg[at:at+n]))
		at += n
	}
	if !jumped {
		d.at = at
	}
	return strings.ToLower(strings.Join(labels, "."))
}

type dnsEntry struct {
	dnsLine
	class, from int
}

func (d *dnsReader) entry() (e dnsEntry) {
	e.from = d.at
	e.name, e.kind, e.class, e.ttl = d.name(), uint16(d.n(2)), d.n(2), uint32(d.n(4))
	size := d.n(2)
	e.data = string(d.msg[d.at : d.at+size])
	if e.kind == 5 && size > 0 { // the name in it may be shortened
		e.data = dnsWire((&dnsReader{d.msg, d.at}).name())
	}
	d.at += size
	return e
}

func (r *dnsReplica) answer(msg []byte) []byte {
	r.mu.Lock()
	defer r.mu.Unlock()
	d := &dnsReader{msg: msg}
	id, flags := d.n(2), d.n(2)
	counts := []int{d.n(2), d.n(2), d.n(2), d.n(2)}
	name, kind := d.name(), uint16(d.n(2))
	d.n(2)
	question := msg[12:d.at]
	var sections [4][]dnsEntry
	for i := 1; i < 4; i++ {
		for range counts[i] {
			sections[i] = append(sections[i], d.entry())
		}
	}
	reply := func(code int, answers, authority []dnsLine, sure bool) []byte {
		bits := 0x8000 | flags&0x7800 | code
		if sure {
			bits |= 0x0400
		}
		out := binary.BigEndian.AppendUint16(nil, uint16(id))
		for _, n := range []int{bits, 1, len(answers), len(authority), 0} {
			out = binary.BigEndian.AppendUint16(out, uint16(n))
		}
		out = append(out, question...)
		for _, l := range append(slices.Clone(answers), authority...) {
			if l.name == name {
				out = append(out, 0xC0, 12) // as real servers shorten it
			} else {
				out = append(out, dnsWire(l.name)...)
			}
			out = binary.BigEndian.AppendUint32(binary.BigEndian.AppendUint16(out, l.kind), 1<<16|l.ttl>>16)
			out = binary.BigEndian.AppendUint16(binary.BigEndian.AppendUint16(out, uint16(l.ttl)), uint16(len(l.data)))
			out = append(out, l.data...)
		}
		return out
	}

	if len(sections[3]) == 0 || sections[3][len(sections[3])-1].kind != 250 {
		return reply(5, nil, nil, false)
	}
	sig := sections[3][len(sections[3])-1]
	if sig.class != 255 || sig.ttl != 0 {
		return reply(1, nil, nil, false)
	}
	s := &dnsReader{msg: []byte(sig.data)}
	algo, when, fudge := s.name(), s.n(6), s.n(2)
	size := s.n(2)
	mac := s.msg[s.at : s.at+size]
	bare := bytes.Clone(msg[:sig.from])
	binary.BigEndian.PutUint16(bare[10:], uint16(counts[3]-1))
	secret, _ := base64.StdEncoding.DecodeString(ownserverSecret)
	sum := func(before, body []byte, when, problem int, other string) []byte {
		h := hmac.New(map[string]func() hash.Hash{"hmac-sha256": sha256.New, "hmac-sha384": sha512.New384, "hmac-sha512": sha512.New}[r.algo], secret)
		h.Write(before)
		h.Write(body)
		io.WriteString(h, dnsWire(sig.name)+"\x00\xff\x00\x00\x00\x00"+dnsWire(algo))
		h.Write(binary.BigEndian.AppendUint64(nil, uint64(when))[2:])
		for _, n := range []int{fudge, problem, len(other)} {
			h.Write(binary.BigEndian.AppendUint16(nil, uint16(n)))
		}
		io.WriteString(h, other)
		return h.Sum(nil)
	}
	seal := func(body []byte, when, problem int, other string, prove bool) []byte {
		var m []byte
		if prove {
			m = sum(append(binary.BigEndian.AppendUint16(nil, uint16(len(mac))), mac...), body, when, problem, other)
		}
		data := append([]byte(dnsWire(algo)), binary.BigEndian.AppendUint64(nil, uint64(when))[2:]...)
		data = append(binary.BigEndian.AppendUint16(binary.BigEndian.AppendUint16(data, uint16(fudge)), uint16(len(m))), m...)
		for _, n := range []int{id, problem, len(other)} {
			data = binary.BigEndian.AppendUint16(data, uint16(n))
		}
		data = append(data, other...)
		out := append(append(bytes.Clone(body), dnsWire(sig.name)...), 0, 250, 0, 255, 0, 0, 0, 0)
		binary.BigEndian.PutUint16(out[10:], 1)
		return append(binary.BigEndian.AppendUint16(out, uint16(len(data))), data...)
	}
	now := int(time.Now().Add(r.late).Unix())
	switch {
	case sig.name != "gocker" || algo != r.algo:
		return seal(reply(9, nil, nil, false), now, 17, "", false)
	case !hmac.Equal(mac, sum(nil, bare, when, 0, "")):
		return seal(reply(9, nil, nil, false), now, 16, "", false)
	case now-when > fudge || when-now > fudge:
		return seal(reply(9, nil, nil, false), when, 18, string(binary.BigEndian.AppendUint64(nil, uint64(now))[2:]), true)
	}
	var out []byte
	if flags>>11&15 == 5 {
		out = reply(r.update(name, sections[1], sections[2]), nil, nil, false)
	} else {
		out = reply(r.look(name, kind))
	}
	if r.plain {
		return out
	}
	return seal(out, now, 0, "", true)
}

// home is the domain in which a name stands: the longest one that is kept here.
func (r *dnsReplica) home(name string) (zone string) {
	for z := range r.zones {
		if (name == z || strings.HasSuffix(name, "."+z)) && len(z) > len(zone) {
			zone = z
		}
	}
	return zone
}

func (r *dnsReplica) look(name string, kind uint16) (code int, answers, authority []dnsLine, sure bool) {
	zone := r.home(name)
	if zone == "" {
		return 5, nil, nil, false
	}
	all := r.zones[zone]
	exists := func(n string) bool {
		return slices.ContainsFunc(all, func(l dnsLine) bool { return l.name == n || strings.HasSuffix(l.name, "."+n) })
	}
	from := name
	if !exists(name) { // RFC 4592: the star below the closest name that exists
		above := name
		for !exists(above) {
			_, above, _ = strings.Cut(above, ".")
		}
		from = "*." + above
	}
	for _, l := range all {
		if l.name == from && (l.kind == kind || l.kind == 5) {
			l.name = name
			answers = append(answers, l)
		}
	}
	if len(answers) == 0 {
		authority = all[:1]
		if !exists(from) {
			code = 3
		}
	}
	return code, answers, authority, true
}

func (r *dnsReplica) update(zone string, conditions, changes []dnsEntry) int {
	all, ok := r.zones[zone]
	if !ok {
		return 9
	}
	has := func(name string, kind uint16) bool {
		return slices.ContainsFunc(all, func(l dnsLine) bool { return l.name == name && (kind == 255 || l.kind == kind) })
	}
	for _, c := range conditions {
		if c.ttl != 0 || c.data != "" || c.class != 255 && c.class != 254 {
			return 1
		}
		if c.name != zone && !strings.HasSuffix(c.name, "."+zone) {
			return 10
		}
		switch there := has(c.name, c.kind); {
		case c.class == 255 && !there && c.kind == 255:
			return 3
		case c.class == 255 && !there:
			return 8
		case c.class == 254 && there && c.kind == 255:
			return 6
		case c.class == 254 && there:
			return 7
		}
	}
	if zone == r.locked {
		return 5
	}
	was := fmt.Sprint(all)
	all = slices.Clone(all)
	for _, c := range changes {
		if c.name != zone && !strings.HasSuffix(c.name, "."+zone) {
			return 10
		}
		same := func(l dnsLine) bool { return l.name == c.name && l.kind == c.kind }
		switch c.class {
		case 254:
			if c.ttl != 0 {
				return 1
			}
			all = slices.DeleteFunc(all, func(l dnsLine) bool { return same(l) && l.data == c.data })
		case 1:
			if has(c.name, 255) && (c.kind == 5) != has(c.name, 5) {
				continue // ignored without a word
			}
			all = slices.DeleteFunc(all, func(l dnsLine) bool { return same(l) && (c.kind == 5 || l.data == c.data) })
			for i := range all {
				if same(all[i]) {
					all[i].ttl = c.ttl // one TTL for all of a kind
				}
			}
			all = append(all, c.dnsLine)
		default:
			return 1
		}
	}
	if fmt.Sprint(all) != was {
		r.updates++
	}
	r.zones[zone] = all
	return 0
}

func (r *dnsReplica) lines(zone string) (out []string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, l := range r.zones[zone] {
		d := &dnsReader{msg: []byte(l.data)}
		v := ""
		switch l.kind {
		case 6:
			continue
		case 1, 28:
			ip, _ := netip.AddrFromSlice(d.msg)
			v = ip.String()
		case 5:
			v = d.name()
		case 15:
			v = fmt.Sprint(d.n(2)) + " " + d.name()
		case 16:
			for d.at < len(d.msg) {
				n := d.n(1)
				v += string(d.msg[d.at : d.at+n])
				d.at += n
			}
		}
		out = append(out, l.name+" "+dnsKinds[l.kind]+" "+v)
	}
	return out
}

// ServeHTTP tells the shared trial, which only knows http, where the DNS server is.
func (r *dnsReplica) ServeHTTP(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, r.address) }

func ownserverKey(more ...string) key {
	k := key{"zones": "example.com\nexample.org", "name": "gocker", "algorithm": "hmac-sha256", "secret": ownserverSecret}
	for i := 0; i < len(more); i += 2 {
		k[more[i]] = more[i+1]
	}
	return k
}

func ownserverBook(t *testing.T, r *dnsReplica, more ...string) book {
	t.Helper()
	b, err := ownserverNames(ownserverKey(append([]string{"server", r.address}, more...)...), "", nil)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func ownserverTold(err error) string {
	var e *core.Error
	if errors.As(err, &e) {
		return e.Code
	}
	return fmt.Sprint(err)
}

func TestOwnserverNames(t *testing.T) {
	k := *ownserverKind
	k.names = func(words key, base string, c *http.Client) (book, error) {
		res, err := c.Get(base)
		if err != nil {
			return nil, err
		}
		defer res.Body.Close()
		address, err := io.ReadAll(res.Body)
		if res.StatusCode != http.StatusOK { // the trial wants it to be away
			l, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				return nil, err
			}
			defer l.Close()
			address = []byte(l.Addr().String())
		}
		if err != nil {
			return nil, err
		}
		return ownserverKind.names(words, string(address), c)
	}
	namesTrial{kind: &k, good: ownserverKey(), wrong: ownserverKey("secret", base64.StdEncoding.EncodeToString([]byte("another one"))),
		serve: func(t *testing.T) namesReplica { return newDNSReplica(t) }}.run(t)
}

func TestOwnserverKey(t *testing.T) {
	// Knot DNS refuses even a question when it is signed with a key that may not ask.
	if knot := ownserverKind.Steps[2]; !strings.Contains(fmt.Sprint(knot), "action: [query, update]") {
		t.Error(knot)
	}
	r := newDNSReplica(t)
	if err := ownserverBook(t, r).try(t.Context()); err != nil || r.updates != 0 {
		t.Errorf("%v, %d changes", err, r.updates)
	}
	for want, more := range map[string][]string{
		"bad_key":      {"name", "other"},
		"no_such_zone": {"zones", "example.com, www.example.com"},
	} {
		if got := ownserverTold(ownserverBook(t, r, more...).try(t.Context())); got != want {
			t.Errorf("%v: %s", more, got)
		}
	}
	if got := ownserverTold(ownserverBook(t, r, "zones", "example.net").try(t.Context())); got != "no_such_zone" {
		t.Error(got)
	}
	if all, err := ownserverBook(t, r, "zones", "Example.com. example.net,example.org;www.example.com").zones(t.Context()); err != nil || !slices.Equal(all, []string{"example.com", "example.org"}) {
		t.Error(all, err)
	}
	for _, algo := range []string{"hmac-sha384", "hmac-sha512"} {
		if got := ownserverTold(ownserverBook(t, r, "algorithm", algo).try(t.Context())); got != "bad_key" {
			t.Errorf("%s: %s", algo, got)
		}
		r.algo = algo
		if err := ownserverBook(t, r, "algorithm", algo).try(t.Context()); err != nil {
			t.Errorf("%s: %v", algo, err)
		}
	}
	r.algo, r.locked = "hmac-sha256", "example.org"
	if got := ownserverTold(ownserverBook(t, r).try(t.Context())); got != "key_rights" {
		t.Error(got)
	}
	r.locked, r.late = "", 10*time.Minute
	if got := ownserverTold(ownserverBook(t, r).try(t.Context())); got != "clock_wrong" {
		t.Error(got)
	}
	r.late, r.plain = 0, true
	if got := ownserverTold(ownserverBook(t, r).try(t.Context())); got != "answer_unsigned" {
		t.Error(got)
	}
	for field, bad := range map[string]string{"server": "", "zones": "bücher.example", "name": "a..b", "algorithm": "hmac-md5", "secret": "no base64!"} {
		_, err := ownserverNames(ownserverKey("server", "ns1.example.com", field, bad), "", nil)
		var e *core.Error
		if !errors.As(err, &e) || e.Field != field {
			t.Errorf("%s: %v", field, err)
		}
	}
	for in, want := range map[string]string{"ns1.example.com": "ns1.example.com:53", "203.0.113.5:5353": "203.0.113.5:5353", "2001:db8::1": "[2001:db8::1]:53", "[2001:db8::1]": "[2001:db8::1]:53", "[2001:db8::1]:54": "[2001:db8::1]:54"} {
		b, err := ownserverNames(ownserverKey("server", in), "", nil)
		if err != nil || b.(*ownserver).address != want {
			t.Errorf("%s: %v %v", in, b, err)
		}
	}
}

// A server answers for *.example.com under every name; those answers are no records of that name.
func TestOwnserverStar(t *testing.T) {
	r := newDNSReplica(t)
	b, ctx := ownserverBook(t, r), t.Context()
	star := record{Type: "A", Name: "*.example.com", Value: "198.51.100.7", TTL: 300}
	deep := record{Type: "A", Name: "a.b.c.example.com", Value: "198.51.100.7", TTL: 300}
	if err := b.add(ctx, "example.com", star); err != nil {
		t.Fatal(err)
	}
	if got, err := b.records(ctx, "example.com", deep.Name); err != nil || len(got) > 0 {
		t.Errorf("%+v %v", got, err)
	}
	if err := b.drop(ctx, "example.com", deep); err != nil {
		t.Error(err)
	}
	if err := b.add(ctx, "example.com", deep); err != nil {
		t.Error(err)
	}
	if got, err := b.records(ctx, "example.com", deep.Name); err != nil || len(got) != 1 || !got[0].same(deep) {
		t.Errorf("%+v %v", got, err)
	}
	if got := r.lines("example.com"); len(got) != len(before)+2 {
		t.Errorf("%q", got)
	}
}

func TestOwnserverLeavesOthersAlone(t *testing.T) {
	r := newDNSReplica(t)
	b, ctx := ownserverBook(t, r), t.Context()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	// A second text takes over the TTL of the first, because the server would change that one too.
	long := record{Type: "TXT", Name: "example.com", Value: strings.Repeat("0123456789", 60), TTL: 60}
	must(b.add(ctx, "example.com", long))
	got, err := b.records(ctx, "example.com", "example.com")
	must(err)
	if len(got) != 2 || got[0].TTL != 3600 || got[1].TTL != 3600 || !slices.ContainsFunc(got, long.same) {
		t.Errorf("%+v", got)
	}
	must(b.drop(ctx, "example.com", long))
	// The other text is stored in two pieces, and we only know what it says.
	must(b.drop(ctx, "example.com", record{Type: "TXT", Name: "example.com", Value: "v=spf1 mx -all"}))
	if got := r.lines("example.com"); slices.Contains(got, before[1]) || len(got) != 2 {
		t.Errorf("%q", got)
	}

	alias := record{Type: "CNAME", Name: "blog.example.com", Value: "www.example.com", TTL: 300}
	must(b.add(ctx, "example.com", alias))
	must(b.add(ctx, "example.com", alias))
	for _, x := range []record{
		{Type: "CNAME", Name: "blog.example.com", Value: "other.example.com"},
		{Type: "A", Name: "blog.example.com", Value: "198.51.100.7"},
		{Type: "CNAME", Name: "www.example.com", Value: "blog.example.com"},
		{Type: "CNAME", Name: "example.com", Value: "blog.example.com"},
	} {
		if got := ownserverTold(b.add(ctx, "example.com", x)); got != "name_taken" {
			t.Errorf("%+v: %s", x, got)
		}
	}
	if got := r.lines("example.com"); !slices.Contains(got, "blog.example.com CNAME www.example.com") || len(got) != 3 {
		t.Errorf("%q", got)
	}
	if got := ownserverTold(b.add(ctx, "example.com", record{Type: "A", Name: "shop.example.com", Value: "2001:db8::7"})); got != "bad_record" {
		t.Error(got)
	}
	r.locked = "example.com"
	if got := ownserverTold(b.drop(ctx, "example.com", alias)); got != "key_rights" {
		t.Error(got)
	}
}

func TestOwnserverDomainInADomain(t *testing.T) {
	r := newDNSReplica(t)
	r.zones["shop.example.com"] = []dnsLine{{"shop.example.com", 6, 3600, r.zones["example.com"][0].data}, {"shop.example.com", 1, 60, "\x01\x02\x03\x04"}}
	b, ctx := ownserverBook(t, r, "zones", "example.com shop.example.com"), t.Context()
	if all, err := b.zones(ctx); err != nil || len(all) != 2 {
		t.Error(all, err)
	}
	x := record{Type: "A", Name: "a.shop.example.com", Value: "198.51.100.7", TTL: 60}
	if got := ownserverTold(b.add(ctx, "example.com", x)); got != "name_elsewhere" {
		t.Error(got)
	}
	if err := b.add(ctx, "shop.example.com", x); err != nil {
		t.Error(err)
	}
	if got, err := b.records(ctx, "example.com", "shop.example.com"); err != nil || len(got) > 0 {
		t.Errorf("%+v %v", got, err)
	}
	if got := r.lines("example.com"); len(got) != len(before) {
		t.Errorf("%q", got)
	}
	if got := r.lines("shop.example.com"); !slices.Contains(got, "a.shop.example.com A 198.51.100.7") || len(got) != 2 {
		t.Errorf("%q", got)
	}

	// An alias answers for its name, so the inner domain only shows one step higher.
	alias := record{Type: "CNAME", Name: "b.shop.example.com", Value: "www.example.com", TTL: 60}
	if err := b.add(ctx, "shop.example.com", alias); err != nil {
		t.Error(err)
	}
	if got := ownserverTold(b.add(ctx, "example.com", record{Type: "TXT", Name: alias.Name, Value: "x"})); got != "name_elsewhere" {
		t.Error(got)
	}
	// Ours was there before the inner domain was split off. Nobody can ask for it any more, and it goes all the same.
	r.zones["example.com"] = append(r.zones["example.com"], dnsLine{"old.shop.example.com", 1, 60, "\xc6\x33\x64\x07"})
	if err := b.drop(ctx, "example.com", record{Type: "A", Name: "old.shop.example.com", Value: "198.51.100.7"}); err != nil {
		t.Error(err)
	}
	if got := r.lines("example.com"); len(got) != len(before) {
		t.Errorf("%q", got)
	}
}

// Whatever comes back, nothing breaks, and nothing that was changed on the way is believed.
func TestOwnserverStrangeAnswers(t *testing.T) {
	r := newDNSReplica(t)
	s := ownserverBook(t, r).(*ownserver)
	m := []byte("\x00\x07\x01\x00\x00\x01\x00\x00\x00\x00\x00\x00" + dnsWire("www.example.com") + "\x00\x01\x00\x01")
	signed, mac := s.sign(m)
	good := r.answer(signed)
	body, _, proven, err := s.verify(good, mac)
	if !proven || err != nil {
		t.Fatal(proven, err)
	}
	if _, _, proven, _ := s.verify(good, bytes.Repeat([]byte{1}, 32)); proven {
		t.Error("an answer to another question was believed")
	}
	for i := range good {
		var a reply
		if raw, _, _, err := s.verify(good[:i], mac); err == nil {
			t.Errorf("%d bytes were enough: %x", i, raw)
		}
		bad := bytes.Clone(good)
		bad[i] ^= 0xFF
		raw, _, proven, err := s.verify(bad, mac)
		if err == nil {
			_ = a.parse(raw, dnsmessage.Header{ID: 7})
		}
		if proven && !bytes.Equal(raw, body) {
			t.Errorf("byte %d was changed and believed", i)
		}
	}
}

// Whoever may connect an account cannot make the panel speak to the address where a cloud machine gets its keys.
func TestOwnserverAtNoCloudKeys(t *testing.T) {
	b, err := ownserverNames(ownserverKey("server", "169.254.169.254:80"), "", nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	if err := b.try(ctx); err == nil || !strings.Contains(err.Error(), "not allowed") {
		t.Errorf("%v", err)
	}
}
