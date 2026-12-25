package rent

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/boracomet/gocker/internal/core"
)

type inwxLine struct {
	id, zone, name, kind, content string
	ttl                           int
}

// inwxCopy answers as https://www.inwx.com/en/help/apidoc says: always with status 200, the result in "code".
type inwxCopy struct {
	t        *testing.T
	mu       sync.Mutex
	zones    [][2]string // domain and MASTER or SLAVE
	all      []inwxLine
	next     int
	tan      []string        // with two-step sign-in: the codes it accepts, each one once
	sessions map[string]bool // true = unlocked
	logins   int
	readOnly bool
	short    bool // names come without their domain, and texts with quotation marks
	careless bool // the testing mode writes all the same
}

func newInwx(t *testing.T) *inwxCopy {
	x := &inwxCopy{t: t, next: 100, sessions: map[string]bool{}, zones: [][2]string{{"example.com", "MASTER"}, {"example.org", "MASTER"}}}
	x.put("example.com", "example.com", "SOA", "ns.inwx.de hostmaster@inwx.de 2026122501", 86400)
	x.put("example.com", "example.com", "MX", "mail.example.com", 3600)
	x.put("example.com", "example.com", "TXT", "v=spf1 mx -all", 3600)
	x.put("example.com", "www.example.com", "A", "203.0.113.9", 3600)
	return x
}

func (x *inwxCopy) put(zone, name, kind, content string, ttl int) string {
	x.next++
	id := strconv.Itoa(x.next)
	x.all = append(x.all, inwxLine{id, zone, name, kind, content, ttl})
	return id
}

func (x *inwxCopy) lines(zone string) (out []string) {
	x.mu.Lock()
	defer x.mu.Unlock()
	for _, l := range x.all {
		switch {
		case l.zone != zone || l.kind == "SOA":
		case l.kind == "MX":
			out = append(out, l.name+" MX 10 "+l.content)
		default:
			out = append(out, l.name+" "+l.kind+" "+l.content)
		}
	}
	return out
}

func (x *inwxCopy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	x.mu.Lock()
	defer x.mu.Unlock()
	var in struct {
		Method string
		Params map[string]any
	}
	if r.Method != "POST" || r.URL.Path != "/jsonrpc/" || json.NewDecoder(r.Body).Decode(&in) != nil {
		http.NotFound(w, r)
		return
	}
	code, reason, data := x.answer(w, r, in.Method, in.Params)
	_ = json.NewEncoder(w).Encode(map[string]any{"code": code, "msg": "message", "reason": reason, "resData": data, "svTRID": "20261225-1", "runtime": 0.1})
}

func (x *inwxCopy) answer(w http.ResponseWriter, r *http.Request, method string, p map[string]any) (int, string, any) {
	text := func(k string) string { s, _ := p[k].(string); return s }
	number := func(k string, or int) int {
		if n, ok := p[k].(float64); ok {
			return int(n)
		}
		return or
	}
	if method == "account.login" {
		if text("user") != "names" || text("pass") != "right" {
			return 2200, "", nil
		}
		x.logins++
		id, tfa := fmt.Sprint("s", x.logins), "0"
		if x.tan != nil {
			tfa = "GOOGLE-AUTH"
		}
		x.sessions[id] = x.tan == nil
		http.SetCookie(w, &http.Cookie{Name: "domrobot", Value: id, Path: "/"})
		return 1000, "", map[string]any{"customerId": 10069, "accountId": 61140, "tfa": tfa}
	}
	c, err := r.Cookie("domrobot")
	if err != nil {
		return 2002, "no session", nil
	}
	open, known := x.sessions[c.Value]
	if method == "account.unlock" && known {
		at := slices.Index(x.tan, text("tan"))
		if at < 0 {
			return 2200, "", nil
		}
		x.tan = slices.Delete(x.tan, at, at+1)
		x.sessions[c.Value] = true
		return 1000, "", nil
	}
	if !open {
		return 2002, "not signed in", nil
	}
	kind := ""
	for _, z := range x.zones {
		if z[0] == text("domain") {
			kind = z[1]
		}
	}
	switch method {
	case "nameserver.list":
		size, page := number("pagelimit", 20), number("page", 1)
		from := min((page-1)*size, len(x.zones))
		out := []any{}
		for i, z := range x.zones[from:min(from+size, len(x.zones))] {
			out = append(out, map[string]any{"roId": from + i + 1, "domain": z[0], "type": z[1]})
		}
		return 1000, "", map[string]any{"count": len(x.zones), "domains": out}
	case "nameserver.info":
		if kind == "" {
			return 2303, "domain not found", nil
		}
		out := []any{}
		for _, l := range x.all {
			if l.zone == text("domain") {
				name, content := l.name, l.content
				if x.short {
					name = strings.TrimSuffix(strings.TrimSuffix(name, l.zone), ".")
					if l.kind == "TXT" {
						content = strconv.Quote(content)
					}
				}
				out = append(out, map[string]any{"id": l.id, "name": name, "type": l.kind, "content": content, "ttl": l.ttl, "prio": 0})
			}
		}
		return 1000, "", map[string]any{"roId": 1, "domain": text("domain"), "type": kind, "count": len(out), "record": out}
	case "nameserver.createRecord":
		name := text("name")
		switch {
		case x.readOnly:
			return 2201, "", nil
		case kind == "":
			return 2303, "domain not found", nil
		case kind == "SLAVE":
			return 2304, "this is a secondary", nil
		case text("type") == "" || text("content") == "":
			return 2003, "parameter missing", nil
		case number("ttl", 3600) < 300:
			return 2004, "ttl too small", nil
		}
		if name == "" {
			name = text("domain")
		} else {
			name += "." + text("domain")
		}
		for _, l := range x.all {
			if l.name == name && l.kind == text("type") && l.content == text("content") {
				return 2302, "record exists", nil
			}
		}
		if p["testing"] != nil && p["testing"] != 1.0 && p["testing"] != 0.0 {
			return 2005, "a boolean is 0 or 1", nil
		}
		if p["testing"] == 1.0 && !x.careless {
			return 1000, "", nil
		}
		return 1000, "", map[string]any{"id": x.put(text("domain"), name, text("type"), text("content"), number("ttl", 3600))}
	case "nameserver.deleteRecord":
		at := slices.IndexFunc(x.all, func(l inwxLine) bool { return l.id == text("id") })
		if at < 0 {
			return 2303, "record not found", nil
		}
		x.all = slices.Delete(x.all, at, at+1)
		return 1000, "", nil
	}
	return 2000, "", nil
}

const inwxSeed = "GEZD GNBV GY3T QOJQ GEZD GNBV GY3T QOJQ" // the key of the examples in RFC 6238

func inwxTrial(change func(*inwxCopy)) namesTrial {
	return namesTrial{kind: inwxKind, good: key{"user": "names", "password": "right"}, wrong: key{"user": "names", "password": "wrong-one", "secret": "MFRGGZDF"},
		serve: func(t *testing.T) namesReplica {
			x := newInwx(t)
			if change != nil {
				change(x)
			}
			return x
		}}
}

func TestInwxNames(t *testing.T) {
	inwxTrial(nil).run(t)
	t.Run("ShortNames", inwxTrial(func(x *inwxCopy) { x.short = true }).run)
}

func inwxCode(err error) string {
	var told *core.Error
	if errors.As(err, &told) {
		return told.Code + " " + told.Field
	}
	return fmt.Sprint(err)
}

func TestInwxManyDomains(t *testing.T) {
	b, _ := inwxTrial(func(x *inwxCopy) {
		x.zones = append(x.zones, [2]string{"copied.example.net", "SLAVE"}, [2]string{"Shop.Example.com", "MASTER"})
		for i := range 250 {
			x.zones = append(x.zones, [2]string{fmt.Sprintf("d%d.example", i), "MASTER"})
		}
	}).open(t, key{"user": "names", "password": "right"}, nil)
	all, err := b.zones(t.Context())
	if err != nil || len(all) != 253 || !slices.Contains(all, "d249.example") || !slices.Contains(all, "shop.example.com") || slices.Contains(all, "copied.example.net") {
		t.Errorf("%d %v", len(all), err)
	}
}

func TestInwxMayOnlyRead(t *testing.T) {
	b, r := inwxTrial(func(x *inwxCopy) { x.readOnly = true }).open(t, key{"user": "names", "password": "right"}, nil)
	if got := inwxCode(b.try(t.Context())); got != "key_rights " {
		t.Error(got)
	}
	if len(r.lines("example.com")) != 3 {
		t.Error(r.lines("example.com"))
	}
}

func TestInwxTryLeavesNothing(t *testing.T) {
	b, r := inwxTrial(func(x *inwxCopy) { x.careless = true }).open(t, key{"user": "names", "password": "right"}, nil)
	if err := b.try(t.Context()); err != nil || r.(*inwxCopy).next != 105 {
		t.Error(err, r.(*inwxCopy).next)
	}
	if got := r.lines("example.com"); len(got) != 3 {
		t.Error(got)
	}
}

// Every task opens the book anew. INWX limits the number of sessions, and takes a code from an app only once.
func TestInwxOneSessionForAll(t *testing.T) {
	x := newInwx(t)
	x.tan = []string{"081804"}
	s := httptest.NewServer(x)
	defer s.Close()
	for i := range 3 {
		b, err := inwxNames(key{"user": "names", "password": "right", "secret": inwxSeed}, s.URL, client())
		if err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			b.(*inwxBook).now = func() time.Time { return time.Unix(1111111109, 0) }
		}
		if _, err := b.zones(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	if x.logins != 1 {
		t.Errorf("%d times signed in", x.logins)
	}
	b, err := inwxNames(key{"user": "names", "password": "wrong", "secret": inwxSeed}, s.URL, client())
	if err != nil {
		t.Fatal(err)
	}
	if got := inwxCode(b.try(t.Context())); got != "bad_key key" {
		t.Errorf("another password with the session of the right one: %s", got)
	}
}

func TestInwxPasswordDoesNotMatch(t *testing.T) {
	if got := inwxStatus(1200); got != http.StatusUnauthorized { // the only code below 2000 that is a refusal
		t.Error(got)
	}
}

func TestInwxSessionEnds(t *testing.T) {
	b, r := inwxTrial(nil).open(t, key{"user": "names", "password": "right"}, nil)
	x := r.(*inwxCopy)
	for range 2 {
		if err := b.try(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	if x.logins != 1 {
		t.Errorf("%d times signed in", x.logins)
	}
	clear(x.sessions)
	if err := b.add(t.Context(), "example.com", record{Type: "A", Name: "a.b.example.com", Value: "198.51.100.7", TTL: 60}); err != nil || x.logins != 2 {
		t.Errorf("%v, %d times signed in", err, x.logins)
	}
	if l := x.all[len(x.all)-1]; l.name != "a.b.example.com" || l.ttl != 300 {
		t.Errorf("%+v", l)
	}
}

func TestInwxTwoSteps(t *testing.T) {
	open := func(secret string, tan ...string) (book, *inwxCopy) {
		b, r := inwxTrial(func(x *inwxCopy) { x.tan = tan }).open(t, key{"user": "names", "password": "right", "secret": secret}, nil)
		at := int64(1111111107)
		b.(*inwxBook).now = func() time.Time { at++; return time.Unix(at, 0) }
		return b, r.(*inwxCopy)
	}
	// The codes for 1111111109 and 1111111111 stand in RFC 6238.
	b, _ := open(inwxSeed, "081804")
	if err := b.try(t.Context()); err != nil {
		t.Error(err)
	}
	b, x := open(inwxSeed, "050471") // somebody else has used the first one a moment ago
	if err := b.try(t.Context()); err != nil || len(x.tan) != 0 {
		t.Error(err, x.tan)
	}
	for _, secret := range []string{"", "MFRGGZDF"} {
		b, _ = open(secret, "081804", "050471")
		if got := inwxCode(b.try(t.Context())); got != "bad_key secret" {
			t.Errorf("%q: %s", secret, got)
		}
	}
	if _, err := inwxNames(key{"user": "names", "password": "right", "secret": "123456"}, "", client()); inwxCode(err) != "bad_key secret" {
		t.Error(err)
	}
}

func TestInwxLeavesOthersAlone(t *testing.T) {
	b, r := inwxTrial(func(x *inwxCopy) {
		x.put("example.com", "old.example.com", "URL", "https://example.net", 3600)
	}).open(t, key{"user": "names", "password": "right"}, nil)
	x, ctx, zone := r.(*inwxCopy), t.Context(), "example.com"
	if got := inwxCode(b.add(ctx, zone, record{Type: "A", Name: "old.example.com", Value: "198.51.100.7"})); got != "name_forwarded " {
		t.Error(got)
	}
	// An answer that got lost: the same line again is no second one and no error.
	one := record{Type: "A", Name: "www.example.com", Value: "198.51.100.7"}
	for range 2 {
		if err := b.add(ctx, zone, one); err != nil {
			t.Error(err)
		}
	}
	one.id = "101" // an ID that belongs to another line by now
	if err := b.drop(ctx, zone, one); err != nil {
		t.Error(err)
	}
	got := x.lines(zone)
	if len(got) != 4 || !slices.Contains(got, "www.example.com A 203.0.113.9") || x.all[0].kind != "SOA" {
		t.Error(got)
	}
}
