package rent

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/boracomet/gocker/internal/core"
)

// bunnyReplica is a copy of the DNS part of api.bunny.net, after its OpenAPI description
// (core-api-public-docs.b-cdn.net/docs/v3/public.json) and bunny.net/docs/api-reference/scoped-api-keys.
type bunnyReplica struct {
	mu    sync.Mutex
	zones []*bunnyZone
	next  int64
	busy  int // so many changes are refused, because somebody else is at it
}

type bunnyZone struct {
	id      int64
	domain  string
	records []map[string]any
}

func newBunny(*testing.T) namesReplica {
	r := &bunnyReplica{next: 100}
	r.zone("example.com")
	r.zone("example.org")
	r.line("example.com", 4, "", "mail.example.com", map[string]any{"Priority": 10})
	r.line("example.com", 3, "", "v=spf1 mx -all", nil)
	r.line("example.com", 0, "www", "203.0.113.9", nil)
	return r
}

func (b *bunnyReplica) zone(domain string) {
	b.next++
	b.zones = append(b.zones, &bunnyZone{id: b.next, domain: domain})
}

func (b *bunnyReplica) line(zone string, kind int, name, value string, more map[string]any) int64 {
	b.next++
	l := map[string]any{"Id": b.next, "Type": kind, "Name": name, "Value": value, "Ttl": 300, "Weight": 100, "Disabled": false, "Comment": nil, "MonitorType": 0,
		"Priority": 0, "Port": 0, "Flags": 0, "Tag": nil, "Accelerated": false, "AcceleratedPullZoneId": 0, "LinkName": "", "MonitorStatus": 0, "AccelerationStatus": 0, "EnviromentalVariables": []any{}}
	for k, v := range more {
		l[k] = v
	}
	z := b.zones[slices.IndexFunc(b.zones, func(z *bunnyZone) bool { return z.domain == zone })]
	z.records = append(z.records, l)
	return b.next
}

func (b *bunnyReplica) lines(zone string) (out []string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	kinds := []string{"A", "AAAA", "CNAME", "TXT", "MX", "Redirect", "Flatten", "PullZone"}
	for _, z := range b.zones {
		for _, l := range z.records {
			if z.domain != zone {
				continue
			}
			name, value := zone, fmt.Sprint(l["Value"])
			if l["Name"] != "" {
				name = fmt.Sprint(l["Name"], ".", zone)
			}
			kind, _ := strconv.Atoi(fmt.Sprint(l["Type"]))
			if kinds[kind] == "MX" {
				value = fmt.Sprint(l["Priority"], " ", value)
			}
			out = append(out, name+" "+kinds[kind]+" "+value)
		}
	}
	return out
}

func (b *bunnyReplica) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	b.mu.Lock()
	defer b.mu.Unlock()
	answer := func(status int, body any) {
		w.WriteHeader(status)
		if body != nil {
			_ = json.NewEncoder(w).Encode(body)
		}
	}
	no := func(status int, key, said string) {
		answer(status, map[string]any{"ErrorKey": key, "Field": "", "Message": said})
	}
	k := r.Header.Get("AccessKey")
	if !slices.Contains([]string{"bnyscpd_good", "bnyscpd_reads", "bnyscpd_selected"}, k) {
		answer(401, nil)
		return
	}
	// A key for selected domains may not list, and any key hears first whether it may ask at all.
	list := r.URL.Path == "/dnszone"
	if k == "bnyscpd_reads" && r.Method != "GET" || k == "bnyscpd_selected" && list {
		no(403, "scopedApiKey.forbidden", "The scoped API key does not have permission to perform this action.")
		return
	}
	page := func(all []map[string]any) {
		q := r.URL.Query()
		n, size := 1, 1000
		for name, at := range map[string]*int{"page": &n, "perPage": &size} {
			if v := q.Get(name); v != "" {
				*at, _ = strconv.Atoi(v)
			}
		}
		if n < 1 || size < 5 || size > 1000 {
			no(400, "validation", "perPage must be between 5 and 1000")
			return
		}
		from := min((n-1)*size, len(all))
		to := min(from+size, len(all))
		answer(200, map[string]any{"Items": all[from:to], "CurrentPage": n, "TotalItems": len(all), "HasMoreItems": to < len(all)})
	}
	if list && r.Method == "GET" {
		var all []map[string]any
		for _, z := range b.zones {
			all = append(all, map[string]any{"Id": z.id, "Domain": z.domain})
		}
		page(all)
		return
	}
	if r.URL.Path == "/dnszone/resolve" && r.Method == "GET" {
		for _, z := range b.zones {
			if strings.EqualFold(z.domain, r.URL.Query().Get("domain")) {
				answer(200, map[string]any{"Id": z.id, "Domain": z.domain})
				return
			}
		}
		answer(404, nil)
		return
	}
	part := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	if len(part) < 3 || part[0] != "dnszone" || part[2] != "records" {
		answer(404, nil)
		return
	}
	i := slices.IndexFunc(b.zones, func(z *bunnyZone) bool { return strconv.FormatInt(z.id, 10) == part[1] })
	if i < 0 {
		answer(404, nil)
		return
	}
	z := b.zones[i]
	if r.Method != "GET" && b.busy > 0 {
		b.busy--
		no(409, "dnsZone.locked", "The DNS Zone is being modified by another request. Retry shortly.")
		return
	}
	switch {
	case r.Method == "GET" && len(part) == 3:
		page(z.records)
	case r.Method == "PUT" && len(part) == 3:
		var in map[string]any
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
			no(400, "validation", err.Error())
			return
		}
		for name := range in {
			if !slices.Contains([]string{"Type", "Ttl", "Value", "Name", "Weight", "Priority", "Flags", "Tag", "Port", "PullZoneId", "ScriptId", "Accelerated", "MonitorType", "GeolocationLatitude", "GeolocationLongitude", "LatencyZone", "SmartRoutingType", "Disabled", "EnviromentalVariables", "Comment", "AutoSslIssuance"}, name) {
				no(400, "validation", "unknown field "+name)
				return
			}
		}
		b.next++
		in["Id"] = b.next
		z.records = append(z.records, in)
		answer(201, in)
	case r.Method == "DELETE" && len(part) == 4:
		n := len(z.records)
		z.records = slices.DeleteFunc(z.records, func(l map[string]any) bool { return fmt.Sprint(l["Id"]) == part[3] })
		if len(z.records) == n {
			answer(404, nil)
			return
		}
		answer(204, nil)
	default:
		answer(405, nil)
	}
}

var bunnyTrial = namesTrial{kind: bunnyKind, good: key{"key": "bnyscpd_good"}, wrong: key{"key": "bnyscpd_wrong"}, serve: newBunny}

func openBunny(t *testing.T) (book, *bunnyReplica) {
	b, r := bunnyTrial.open(t, bunnyTrial.good, nil)
	return b, r.(*bunnyReplica)
}

func bunnyCode(err error) string {
	var told *core.Error
	if errors.As(err, &told) {
		return told.Code
	}
	return fmt.Sprint(err)
}

func TestBunnyNames(t *testing.T) { bunnyTrial.run(t) }

func TestBunnyKeyWithTooFewRights(t *testing.T) {
	for _, k := range []string{"bnyscpd_reads", "bnyscpd_selected"} {
		b, _ := bunnyTrial.open(t, key{"key": k}, nil)
		if got := bunnyCode(b.try(t.Context())); got != "key_rights" {
			t.Errorf("%s: %s", k, got)
		}
	}
}

func TestBunnyManyDomainsAndRecords(t *testing.T) {
	b, r := openBunny(t)
	for i := range 1200 {
		r.zone(fmt.Sprintf("d%d.example", i))
		r.line("example.com", 0, fmt.Sprintf("h%d", i), "203.0.113.1", nil)
	}
	r.zone("shop.example.com")
	r.line("example.com", 0, "a.b.shop", "203.0.113.2", nil)
	ctx := t.Context()
	all, err := b.zones(ctx)
	if err != nil || len(all) != 1203 || !slices.Contains(all, "shop.example.com") {
		t.Errorf("%d %v", len(all), err)
	}
	got, err := b.records(ctx, "example.com", "a.b.shop.example.com")
	if err != nil || len(got) != 1 || got[0].Value != "203.0.113.2" {
		t.Errorf("%+v %v", got, err)
	}
	if err := b.add(ctx, "shop.example.com", record{Type: "A", Name: "shop.example.com", Value: "198.51.100.7"}); err != nil {
		t.Fatal(err)
	}
	if got := r.lines("shop.example.com"); !slices.Equal(got, []string{"shop.example.com A 198.51.100.7"}) {
		t.Error(got)
	}
}

// Beside a pull zone nothing else leads anywhere, and nobody could make it again from what the API tells.
func TestBunnyLeavesItsOwnKindsAlone(t *testing.T) {
	b, r := openBunny(t)
	r.line("example.com", 7, "shop", "", nil)
	before := r.lines("example.com")
	ctx := t.Context()
	got, err := b.records(ctx, "example.com", "shop.example.com")
	if err != nil || len(got) != 1 || got[0].Type != "CNAME" || got[0].Value != "Pull Zone" {
		t.Fatalf("%+v %v", got, err)
	}
	if code := bunnyCode(b.drop(ctx, "example.com", got[0])); code != "record_stays" {
		t.Error(code)
	}
	if err := b.add(ctx, "example.com", got[0]); err != nil {
		t.Error(err)
	}
	if after := r.lines("example.com"); !slices.Equal(before, after) {
		t.Error(after)
	}
}

func TestBunnyPutsALineBackAsItWas(t *testing.T) {
	b, r := openBunny(t)
	r.line("example.com", 0, "shop", "203.0.113.5", map[string]any{"Weight": 40, "Ttl": 15, "SmartRoutingType": 1, "LatencyZone": "DE", "Comment": "old shop"})
	ctx := t.Context()
	got, err := b.records(ctx, "example.com", "shop.example.com")
	if err != nil || len(got) != 1 {
		t.Fatalf("%+v %v", got, err)
	}
	if err := b.drop(ctx, "example.com", got[0]); err != nil {
		t.Fatal(err)
	}
	if err := b.add(ctx, "example.com", got[0]); err != nil {
		t.Fatal(err)
	}
	l := r.zones[0].records[len(r.zones[0].records)-1]
	if s := fmt.Sprint(l["Name"], l["Value"], l["Weight"], l["Ttl"], l["SmartRoutingType"], l["LatencyZone"], l["Comment"]); s != fmt.Sprint("shop", "203.0.113.5", 40, 15, 1, "DE", "old shop") {
		t.Errorf("%+v", l)
	}
}

func TestBunnyDropsOnlyWhatItSaw(t *testing.T) {
	b, r := openBunny(t)
	ctx := t.Context()
	r.line("example.com", 0, "shop", "203.0.113.5", nil)
	got, _ := b.records(ctx, "example.com", "shop.example.com")
	r.zones[0].records[3]["Value"] = "203.0.113.6" // somebody was faster
	r.line("example.com", 0, "shop", "203.0.113.7", map[string]any{"Disabled": true})
	before := r.lines("example.com")
	for _, x := range append(got, record{Type: "A", Name: "shop.example.com", Value: "203.0.113.7"}) {
		if err := b.drop(ctx, "example.com", x); err != nil {
			t.Error(err)
		}
	}
	if after := r.lines("example.com"); !slices.Equal(before, after) {
		t.Error(after)
	}
	if got, err := b.records(ctx, "example.com", "shop.example.com"); err != nil || len(got) != 1 || got[0].Value != "203.0.113.6" {
		t.Errorf("%+v %v", got, err)
	}
}

func TestBunnyWaitsForOthers(t *testing.T) {
	b, r := openBunny(t)
	x := record{Type: "TXT", Name: "_acme-challenge.shop.example.com", Value: "Kx3", TTL: 60}
	r.busy = 2
	if err := b.add(t.Context(), "example.com", x); err != nil {
		t.Error(err)
	}
	r.busy = 100
	if code := bunnyCode(b.drop(t.Context(), "example.com", x)); code != "zone_busy" {
		t.Error(code)
	}
	if code := bunnyCode(b.add(t.Context(), "gone.example", x)); code != "zone_gone" {
		t.Error(code)
	}
}

// Whoever could not finish puts everything back, also the line whose deleting was refused or that has another value now.
func TestBunnyPutsNothingBackTwice(t *testing.T) {
	b, r := openBunny(t)
	r.line("example.com", 2, "shop", "old.example.net", nil)
	ctx := t.Context()
	got, err := b.records(ctx, "example.com", "shop.example.com")
	if err != nil || len(got) != 1 {
		t.Fatalf("%+v %v", got, err)
	}
	r.busy = bunnyTries
	if code := bunnyCode(b.drop(ctx, "example.com", got[0])); code != "zone_busy" {
		t.Error(code)
	}
	for _, somebody := range []map[string]any{{}, {"Value": "new.example.net"}, {"Disabled": true}} {
		for k, v := range somebody {
			r.zones[0].records[3][k] = v
		}
		before := r.lines("example.com")
		if err := b.add(ctx, "example.com", got[0]); err != nil {
			t.Error(err)
		}
		if after := r.lines("example.com"); !slices.Equal(before, after) {
			t.Errorf("%v: %v", somebody, after)
		}
	}
}

// bunny.net may refuse to turn CDN Acceleration on again for a name its pull zone still has. Our own line goes all the same.
func TestBunnyKeepsAcceleratedLines(t *testing.T) {
	b, r := openBunny(t)
	r.line("example.com", 2, "shop", "old.example.net", map[string]any{"Accelerated": true, "AcceleratedPullZoneId": 7})
	ctx := t.Context()
	got, err := b.records(ctx, "example.com", "shop.example.com")
	if err != nil || len(got) != 1 {
		t.Fatalf("%+v %v", got, err)
	}
	if code := bunnyCode(b.drop(ctx, "example.com", got[0])); code != "record_stays" || len(r.lines("example.com")) != 4 {
		t.Error(code, r.lines("example.com"))
	}
	got[0].id = ""
	if err := b.drop(ctx, "example.com", got[0]); err != nil || len(r.lines("example.com")) != 3 {
		t.Error(err, r.lines("example.com"))
	}
}

// The documentation writes the domain itself in two ways, and does not say which one comes back.
func TestBunnySeesTheDomainItself(t *testing.T) {
	b, r := openBunny(t)
	r.line("example.com", 0, "@", "203.0.113.5", nil)
	r.line("example.com", 0, "", "203.0.113.6", nil)
	got, err := b.records(t.Context(), "example.com", "example.com")
	if err != nil || len(got) != 3 {
		t.Errorf("%+v %v", got, err)
	}
}
