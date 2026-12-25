package rent

import (
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/boracomet/gocker/internal/core"
)

var googleNamesKind = &kind{ID: "google", Name: "Google Cloud", NBase: googleNamesBase, names: googleNames, Steps: googleNamesSteps, Note: googleNamesNote,
	Fields: []Field{{ID: "key", Secret: true, Long: true}}}

var googleNamesKeys = sync.OnceValue(func() (out [2]*rsa.PrivateKey) {
	for i := range out {
		out[i], _ = rsa.GenerateKey(rand.Reader, 2048)
	}
	return out
})

func googleNamesFile(k *rsa.PrivateKey) key {
	der, _ := x509.MarshalPKCS8PrivateKey(k)
	raw, _ := json.Marshal(map[string]string{"type": "service_account", "project_id": "tokyo-rain-123", "private_key_id": "abcdef12",
		"private_key": string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})), "client_email": "dns@tokyo-rain-123.iam.gserviceaccount.com"})
	return key{"key": string(raw)}
}

type googleNamesSet struct {
	Kind       string          `json:"kind"`
	Name       string          `json:"name"`
	Type       string          `json:"type"`
	TTL        int             `json:"ttl"`
	Rrdatas    []string        `json:"rrdatas,omitempty"`
	Signatures []string        `json:"signatureRrdatas"`
	Policy     json.RawMessage `json:"routingPolicy,omitempty"`
}

type googleNamesZone struct {
	Name       string `json:"name"`
	DNSName    string `json:"dnsName"`
	Visibility string `json:"visibility"`
	sets       []googleNamesSet
	fixed      bool // this key may only read it
	stale      int  // the status when a set is not as somebody thought: Google documents the reason, not the number
}

// googleNamesCopy answers like dns.googleapis.com, with one domain and two sets on a page.
type googleNamesCopy struct {
	mu     sync.Mutex
	zs     []*googleNamesZone
	logins int
	refuse string // a reason given to every request
	race   func() // what somebody else does between our reading and our writing
}

func googleNamesServe(*testing.T) namesReplica { return googleNamesNew() }

func googleNamesNew() *googleNamesCopy {
	set := func(name, kind string, ttl int, v ...string) googleNamesSet {
		return googleNamesSet{Kind: "dns#resourceRecordSet", Name: name, Type: kind, TTL: ttl, Rrdatas: v, Signatures: []string{}}
	}
	return &googleNamesCopy{zs: []*googleNamesZone{
		{Name: "inside", DNSName: "example.com.", Visibility: "private", sets: []googleNamesSet{set("www.example.com.", "A", 60, "10.0.0.9")}},
		{Name: "main-zone", DNSName: "example.com.", Visibility: "public", stale: 412, sets: []googleNamesSet{
			set("example.com.", "MX", 3600, "10 mail.example.com."), set("example.com.", "TXT", 3600, `"v=spf1 mx -all"`), set("www.example.com.", "A", 7200, "203.0.113.9"),
			set("example.com.", "NS", 21600, "ns-cloud-a1.googledomains.com."), set("example.com.", "SOA", 21600, "ns-cloud-a1.googledomains.com. cloud-dns-hostmaster.google.com. 1 21600 3600 259200 300")}},
		{Name: "org", DNSName: "example.org.", Visibility: "public"},
	}}
}

func (g *googleNamesCopy) zone(name string) *googleNamesZone {
	for _, z := range g.zs {
		if z.Name == name {
			return z
		}
	}
	return nil
}

func (g *googleNamesCopy) lines(zone string) (out []string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, z := range g.zs {
		for _, s := range z.sets {
			for _, v := range s.Rrdatas {
				if z.Visibility == "public" && z.DNSName == zone+"." && s.Type != "NS" && s.Type != "SOA" { // every domain has these two
					if s.Type != "A" && s.Type != "AAAA" {
						v = strings.TrimSuffix(unquoted(v), ".")
					}
					out = append(out, strings.TrimSuffix(s.Name, ".")+" "+s.Type+" "+v)
				}
			}
		}
	}
	return out
}

func googleNamesNo(w http.ResponseWriter, status int, reason string) {
	w.WriteHeader(status)
	said := "It says " + reason
	json.NewEncoder(w).Encode(map[string]any{"error": map[string]any{"code": status, "message": said, "errors": []any{map[string]string{"message": said, "domain": "global", "reason": reason}}}})
}

func googleNamesPage[T any](w http.ResponseWriter, r *http.Request, field string, all []T, size int) {
	from, _ := strconv.Atoi(r.FormValue("pageToken"))
	end := min(from+size, len(all))
	a := map[string]any{"kind": "dns#page", field: all[from:end]}
	if end < len(all) {
		a["nextPageToken"] = strconv.Itoa(end)
	}
	json.NewEncoder(w).Encode(a)
}

func (g *googleNamesCopy) login(w http.ResponseWriter, r *http.Request) {
	no := func(said string) {
		w.WriteHeader(400)
		json.NewEncoder(w).Encode(map[string]string{"error": "invalid_grant", "error_description": said})
	}
	p := strings.Split(r.PostFormValue("assertion"), ".")
	if r.PostFormValue("grant_type") != "urn:ietf:params:oauth:grant-type:jwt-bearer" || len(p) != 3 {
		no("Bad Request")
		return
	}
	sum := sha256.Sum256([]byte(p[0] + "." + p[1]))
	sig, _ := base64.RawURLEncoding.DecodeString(p[2])
	if rsa.VerifyPKCS1v15(&googleNamesKeys()[0].PublicKey, crypto.SHA256, sum[:], sig) != nil {
		no("Invalid JWT Signature.")
		return
	}
	var c struct {
		Iss, Scope, Aud string
		Iat, Exp        int64
	}
	raw, _ := base64.RawURLEncoding.DecodeString(p[1])
	if json.Unmarshal(raw, &c) != nil || c.Iss != "dns@tokyo-rain-123.iam.gserviceaccount.com" || c.Aud != "https://oauth2.googleapis.com/token" || c.Exp-c.Iat != 3600 || c.Scope != "https://www.googleapis.com/auth/ndev.clouddns.readwrite" {
		no("Invalid JWT")
		return
	}
	g.logins++
	json.NewEncoder(w).Encode(map[string]any{"access_token": "ya29.good", "expires_in": 3600, "token_type": "Bearer"})
}

func (g *googleNamesCopy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if r.URL.Path == "/token" {
		g.login(w, r)
		return
	}
	if r.Header.Get("Authorization") != "Bearer ya29.good" {
		googleNamesNo(w, 401, "authError")
		return
	}
	if g.refuse != "" {
		googleNamesNo(w, 403, g.refuse)
		return
	}
	path, ok := strings.CutPrefix(r.URL.Path, "/dns/v1/projects/tokyo-rain-123/managedZones")
	if !ok {
		googleNamesNo(w, 404, "notFound")
		return
	}
	if path == "" {
		want := r.FormValue("dnsName")
		googleNamesPage(w, r, "managedZones", slices.DeleteFunc(slices.Clone(g.zs), func(z *googleNamesZone) bool { return want != "" && z.DNSName != want }), 1)
		return
	}
	name, what, _ := strings.Cut(strings.TrimPrefix(path, "/"), "/")
	name, test, _ := strings.Cut(name, ":")
	z := g.zone(name)
	switch {
	case test == "testIamPermissions" && r.Method == "POST":
		var in struct{ Permissions []string }
		json.NewDecoder(r.Body).Decode(&in)
		if z == nil || z.fixed {
			in.Permissions = nil
		}
		json.NewEncoder(w).Encode(in)
	case z == nil:
		googleNamesNo(w, 404, "notFound")
	case what == "rrsets" && r.Method == "GET":
		want := r.FormValue("name")
		googleNamesPage(w, r, "rrsets", slices.DeleteFunc(slices.Clone(z.sets), func(s googleNamesSet) bool { return want != "" && s.Name != want }), 2)
	case what == "changes" && r.Method == "POST":
		if z.fixed {
			googleNamesNo(w, 403, "forbidden")
			return
		}
		if g.race != nil {
			g.race()
		}
		var in struct{ Additions, Deletions []googleNamesSet }
		if json.NewDecoder(r.Body).Decode(&in) != nil {
			googleNamesNo(w, 400, "invalid")
			return
		}
		if status, reason := z.change(in.Additions, in.Deletions); status != 0 {
			googleNamesNo(w, status, reason)
			return
		}
		json.NewEncoder(w).Encode(map[string]any{"kind": "dns#change", "id": "7", "status": "pending"})
	default:
		googleNamesNo(w, 404, "notFound")
	}
}

var googleNamesByte = regexp.MustCompile(`\\\d{3}|\\.`)

// change does all of it or nothing.
func (z *googleNamesZone) change(add, drop []googleNamesSet) (int, string) {
	sets := slices.Clone(z.sets)
	for _, d := range drop {
		i := slices.IndexFunc(sets, func(s googleNamesSet) bool { return s.Name == d.Name && s.Type == d.Type })
		if i < 0 {
			return 404, "notFound"
		}
		if s := sets[i]; s.TTL != d.TTL || !slices.Equal(s.Rrdatas, d.Rrdatas) || !slices.Equal(s.Signatures, d.Signatures) || string(s.Policy) != string(d.Policy) {
			return z.stale, "conditionNotMet"
		}
		sets = slices.Delete(sets, i, i+1)
	}
	for _, a := range add {
		if !strings.HasSuffix("."+a.Name, "."+z.DNSName) || len(a.Rrdatas) == 0 && a.Policy == nil {
			return 400, "invalidValue"
		}
		for _, v := range a.Rrdatas {
			if a.Type == "CNAME" && !strings.HasSuffix(v, ".") {
				return 400, "invalidValue"
			}
			for _, piece := range strings.Split(v, `" "`) {
				if a.Type == "TXT" && len(googleNamesByte.ReplaceAllString(strings.Trim(piece, `"`), "x")) > 255 {
					return 400, "invalidValue"
				}
			}
		}
		for _, s := range sets {
			if s.Name == a.Name && s.Type == a.Type {
				return 409, "alreadyExists"
			}
			if s.Name == a.Name && (s.Type == "CNAME" || a.Type == "CNAME") {
				return 400, "cnameResourceRecordSetConflict"
			}
		}
		if a.Type == "CNAME" && len(a.Rrdatas) > 1 {
			return 400, "invalidRecordCount"
		}
		a.Kind, a.Signatures = "dns#resourceRecordSet", []string{}
		sets = append(sets, a)
	}
	z.sets = sets
	return 0, ""
}

func TestGoogleNames(t *testing.T) {
	namesTrial{kind: googleNamesKind, good: googleNamesFile(googleNamesKeys()[0]), wrong: googleNamesFile(googleNamesKeys()[1]), serve: googleNamesServe}.run(t)
}

func googleNamesOpen(t *testing.T) (*googleNamesCopy, book) {
	g := googleNamesNew()
	s := httptest.NewServer(g)
	t.Cleanup(s.Close)
	b, err := googleNames(googleNamesFile(googleNamesKeys()[0]), s.URL, client())
	if err != nil {
		t.Fatal(err)
	}
	return g, b
}

func googleNamesWant(t *testing.T, err error, code string) {
	t.Helper()
	var told *core.Error
	if !errors.As(err, &told) || told.Code != code {
		t.Errorf("want %s, got %v", code, err)
	}
}

func TestGoogleNamesKeepOthers(t *testing.T) {
	g, b := googleNamesOpen(t)
	z := g.zone("main-zone")
	z.sets[1].Rrdatas = []string{`"v=spf1 mx -all"`, `unquoted pieces`, `"caf\195\169 \"x\""`}
	z.sets = append(z.sets, googleNamesSet{Kind: "dns#resourceRecordSet", Name: "far.example.com.", Type: "A", TTL: 30, Signatures: []string{},
		Policy: json.RawMessage(`{"geo":{"items":[{"location":"us-east1","rrdatas":["203.0.113.1"]},{"location":"europe-west1","rrdatas":["203.0.113.2"]}]}}`)})
	was := slices.Clone(z.sets)
	ctx := t.Context()
	for _, r := range []record{
		{Type: "TXT", Name: "example.com", Value: strings.Repeat("aé", 200) + ` "q" \ 1`, TTL: 60},
		{Type: "A", Name: "www.example.com", Value: "198.51.100.7", TTL: 60},
		{Type: "AAAA", Name: "a.b.c.example.com", Value: "2001:DB8:0:0::7", TTL: 60},
	} {
		for range 2 { // the second time it stands there already
			if err := b.add(ctx, "example.com", r); err != nil {
				t.Fatal(err)
			}
		}
		got, err := b.records(ctx, "example.com", r.Name)
		if n := len(got); err != nil || n == 0 || got[n-1].Value != googleBookPlain(r.Type, googleBookRaw(r.Type, r.Value)) || r.Type == "TXT" && (n != 4 || got[n-1].Value != r.Value || got[2].Value != `café "x"`) {
			t.Errorf("%+v %v", got, err)
		} else if r.Type != "AAAA" && got[n-1].TTL < 3600 {
			t.Errorf("the time of the others changed: %+v", got)
		}
		if err := b.drop(ctx, "example.com", r); err != nil {
			t.Fatal(err)
		}
	}
	if got, err := b.records(ctx, "example.com", "WWW.example.com"); err != nil || len(got) != 1 {
		t.Errorf("%+v %v", got, err)
	}
	far := record{Type: "A", Name: "far.example.com", Value: "203.0.113.1", TTL: 60}
	if got, err := b.records(ctx, "example.com", far.Name); err != nil || len(got) != 2 {
		t.Errorf("%+v %v", got, err)
	}
	googleNamesWant(t, b.add(ctx, "example.com", record{Type: "A", Name: far.Name, Value: "198.51.100.7"}), "record_steered")
	googleNamesWant(t, b.drop(ctx, "example.com", far), "record_steered")
	googleNamesWant(t, b.add(ctx, "example.com", record{Type: "CNAME", Name: "example.com", Value: "x.example.org"}), "record_exists")
	googleNamesWant(t, b.add(ctx, "example.com", record{Type: "CNAME", Name: "www.example.com", Value: "x.example.org"}), "record_exists")
	order := func(a, b googleNamesSet) int { return strings.Compare(a.Name+a.Type, b.Name+b.Type) }
	slices.SortFunc(was, order)
	slices.SortFunc(z.sets, order)
	if !reflect.DeepEqual(was, z.sets) {
		t.Errorf("there stands %+v\nwant %+v", z.sets, was)
	}
	if in := g.zone("inside").sets; len(in) != 1 || in[0].Rrdatas[0] != "10.0.0.9" {
		t.Errorf("the private domain changed: %+v", in)
	}
	if g.logins != 1 {
		t.Errorf("%d logins", g.logins)
	}
}

func TestGoogleNamesTwoWriters(t *testing.T) {
	g, b := googleNamesOpen(t)
	z := g.zone("main-zone")
	ours := record{Type: "TXT", Name: "_acme-challenge.example.com", Value: "ours", TTL: 60}
	put := func(v ...string) {
		z.sets = slices.DeleteFunc(z.sets, func(s googleNamesSet) bool { return s.Name == ours.Name+"." })
		if len(v) > 0 {
			z.sets = append(z.sets, googleNamesSet{Name: ours.Name + ".", Type: "TXT", TTL: 60, Rrdatas: v})
		}
	}
	check := func(want ...string) {
		t.Helper()
		got, err := b.records(t.Context(), "example.com", ours.Name)
		values := []string{}
		for _, r := range got {
			values = append(values, r.Value)
		}
		if err != nil || !slices.Equal(values, want) {
			t.Errorf("%v %v, want %v", values, err, want)
		}
	}
	once := func(v ...string) { g.race = func() { g.race = nil; put(v...) } }
	once(`"theirs"`) // there was no set, now there is one
	if err := b.add(t.Context(), "example.com", ours); err != nil {
		t.Fatal(err)
	}
	check("theirs", "ours")
	once(`"theirs"`, `"ours"`, `"more"`) // the set we read is another one now
	if err := b.drop(t.Context(), "example.com", ours); err != nil {
		t.Fatal(err)
	}
	check("theirs", "more")
	put(`"ours"`)
	z.stale = 400
	once(`"ours"`, `"theirs"`)
	if err := b.drop(t.Context(), "example.com", ours); err != nil {
		t.Fatal(err)
	}
	check("theirs")
	put(`"ours"`)
	once() // the set we want to delete is gone
	if err := b.drop(t.Context(), "example.com", ours); err != nil {
		t.Fatal(err)
	}
	check()
	n := 0
	g.race = func() { n++; put(`"theirs ` + strconv.Itoa(n) + `"`) }
	googleNamesWant(t, b.add(t.Context(), "example.com", ours), "company_away")
}

func TestGoogleNamesDomains(t *testing.T) {
	g, b := googleNamesOpen(t)
	ctx := t.Context()
	g.zs = append(g.zs, &googleNamesZone{Name: "shop", DNSName: "shop.example.com.", Visibility: "public"}, &googleNamesZone{Name: "seen", DNSName: "example.net.", Visibility: "public", fixed: true})
	all, err := b.zones(ctx)
	if want := []string{"example.com", "example.org", "shop.example.com"}; err != nil || !slices.Equal(all, want) {
		t.Errorf("%v %v", all, err)
	}
	r := record{Type: "A", Name: "shop.example.com", Value: "198.51.100.7", TTL: 60}
	if err := b.add(ctx, "shop.example.com", r); err != nil || len(g.zone("shop").sets) != 1 || len(g.zone("main-zone").sets) != 5 {
		t.Errorf("%v %+v", err, g.zone("shop"))
	}
	googleNamesWant(t, b.add(ctx, "example.net", record{Type: "A", Name: "a.example.net", Value: "198.51.100.7", TTL: 60}), "key_rights")
	googleNamesWant(t, b.add(ctx, "example.edu", record{Type: "A", Name: "a.example.edu", Value: "198.51.100.7", TTL: 60}), "zone_gone")
	g.zs = append(g.zs, &googleNamesZone{Name: "old-org", DNSName: "example.org.", Visibility: "public"})
	googleNamesWant(t, b.add(ctx, "example.org", record{Type: "A", Name: "example.org", Value: "198.51.100.7", TTL: 60}), "zone_twice")
	for _, z := range g.zs {
		z.fixed = true
	}
	googleNamesWant(t, b.try(ctx), "key_rights")
	for reason, code := range map[string]string{"accessNotConfigured": "api_off", "inactiveBillingState": "account_payment", "userRateLimitExceeded": "company_away", "quotaExceeded": "company_refused", "forbidden": "key_rights"} {
		g.refuse = reason
		googleNamesWant(t, b.try(ctx), code)
	}
	for _, k := range []string{"", "{}", `{"type":"service_account","project_id":"a/b","client_email":"x","private_key":"y"}`, `{"type":"service_account","project_id":"ab","client_email":"x","private_key":"y"}`} {
		_, err := googleNames(key{"key": k}, googleNamesBase, client())
		googleNamesWant(t, err, "bad_key")
	}
}

// A text is bytes, and not every text is UTF-8. What was read can be deleted, and nothing but ASCII goes into a zone.
func TestGoogleNamesTextOfBytes(t *testing.T) {
	g, b := googleNamesOpen(t)
	z := g.zone("main-zone")
	z.sets = append(z.sets, googleNamesSet{Name: "key.example.com.", Type: "TXT", TTL: 60, Rrdatas: []string{`"\255\001"`, `"theirs"`}})
	got, err := b.records(t.Context(), "example.com", "key.example.com")
	if err != nil || len(got) != 2 {
		t.Fatalf("%+v %v", got, err)
	}
	if err := b.drop(t.Context(), "example.com", got[0]); err != nil {
		t.Fatal(err)
	}
	if err := b.add(t.Context(), "example.com", record{Type: "TXT", Name: "key.example.com", Value: `é"\`}); err != nil {
		t.Fatal(err)
	}
	if v := z.sets[len(z.sets)-1].Rrdatas; !slices.Equal(v, []string{`"theirs"`, `"\195\169\"\\"`}) {
		t.Errorf("there stands %q", v)
	}
}
