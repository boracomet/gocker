package rent

import (
	"crypto/hmac"
	"crypto/md5"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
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

var exoscaleTrial = trial{
	kind:  exoscale,
	good:  key{"key": "EXO0123456789abcdef01234567", "secret": "a-secret-of-the-test"},
	wrong: key{"key": "EXO0123456789abcdef01234567", "secret": "another-secret"},
	serve: func(t *testing.T) replica { return newExoscaleCopy(t) },
}

func TestExoscale(t *testing.T) { exoscaleTrial.run(t) }

type (
	exoMap  = map[string]any
	exoList = []any
)

// exoscaleCopy answers like the API in https://community.exoscale.com/reference/api/. The zones, sizes, templates and
// prices are some of those the company itself gave on 2026-12-25; it answers these without a key.
type exoscaleCopy struct {
	t        *testing.T
	mu       sync.Mutex
	n        int
	currency string
	groups   map[string]*exoGroup // by ID
	keys     map[string]string
	servers  map[string]*exoServer
	ops      map[string]*exoOp
	quota    int                                                  // servers this account may have
	fail     func(op string) (status int, reason, message string) // status 0 = the operation fails, reason "" = all is well
	late     bool                                                 // orders end as "timeout", and their servers run all the same
	prints   func(line string) string                             // how a fingerprint is written
	log      []string
}

type exoGroup struct {
	name  string
	ports []int
}

type exoServer struct {
	zone, state string
	asked       int
	body        exoCreate
	snapshots   []exoMap
}

type exoOp struct {
	asked           int
	ref             string
	reason, message string
}

type exoCreate struct {
	Name     string            `json:"name"`
	Labels   map[string]string `json:"labels"`
	TypeRef  exoRef            `json:"instance-type"`
	Template exoRef            `json:"template"`
	Disk     int               `json:"disk-size"`
	Assign   string            `json:"public-ip-assignment"`
	Groups   []exoRef          `json:"security-groups"`
	Keys     []struct {
		Name string `json:"name"`
	} `json:"ssh-keys"`
	Data string `json:"user-data"`
}

type exoRef struct {
	ID string `json:"id"`
}

func newExoscaleCopy(t *testing.T) *exoscaleCopy {
	return &exoscaleCopy{t: t, currency: "EUR", quota: 20, groups: map[string]*exoGroup{}, keys: map[string]string{}, servers: map[string]*exoServer{}, ops: map[string]*exoOp{}, prints: exoMD5}
}

func exoBlob(line string) []byte {
	raw, _ := base64.StdEncoding.DecodeString(strings.Fields(line)[1])
	return raw
}

func exoMD5(line string) string {
	return strings.TrimPrefix(regexp.MustCompile("..").ReplaceAllString(fmt.Sprintf("%x", md5.Sum(exoBlob(line))), ":$0"), ":")
}

func exoSHA256(line string) string {
	sum := sha256.Sum256(exoBlob(line))
	return "SHA256:" + base64.RawStdEncoding.EncodeToString(sum[:])
}

var exoZones = []string{"ch-gva-2", "ch-dk-2", "at-vie-1", "at-vie-2", "de-muc-1"}

func exoType(id, family, size string, cpus, gb int, authorized bool, zones ...string) exoMap {
	return exoMap{"id": id, "family": family, "size": size, "cpus": cpus, "memory": gb << 30, "authorized": authorized, "zones": zones}
}

func exoTypes() exoList {
	gpu := exoType("00000000-0000-4000-8000-000000000008", "gpu3", "small", 12, 56, true, "de-muc-1")
	gpu["gpus"] = 1
	micro := exoType("71004023-bb72-4a97-b1e9-bc66dfce9470", "standard", "micro", 1, 1, true, exoZones...)
	micro["memory"] = 512 << 20
	return exoList{
		exoType("00000000-0000-4000-8000-000000000002", "memory", "extra-large", 2, 16, true, exoZones...), micro,
		exoType("00000000-0000-4000-8000-000000000001", "standard", "tiny", 1, 1, true, "at-vie-2", "ch-dk-2"),
		exoType("00000000-0000-4000-8000-000000000003", "cpu", "mega", 32, 64, false, exoZones...),
		exoType("00000000-0000-4000-8000-000000000004", "storage", "extra-large", 4, 16, true, "ch-gva-2"),
		exoType("00000000-0000-4000-8000-000000000005", "memory", "titan", 12, 128, true, "ch-gva-2"),
		exoType("00000000-0000-4000-8000-000000000006", "standard", "brand-new", 2, 4, true, exoZones...), gpu,
	}
}

func exoTemplate(id, name, family, version, maintainer, created string) exoMap {
	return exoMap{"id": id, "name": name, "family": family, "version": version, "maintainer": maintainer, "created-at": created, "visibility": "public", "size": 10737418240, "ssh-key-enabled": true, "default-user": family, "boot-mode": "legacy"}
}

const exoUbuntu = "8083b242-0000-4000-8000-000000000000"

var exoTemplates = exoList{
	exoTemplate("987d015d-3d12-4fa2-8ca4-e174c4c17433", "Palo Alto Network FW - 10.2.1", "palo alto", "10.2.1", "SCRT", "2022-09-05T12:56:24Z"),
	exoTemplate("f3c45928-0000-4000-8000-000000000000", "Linux Debian 13 (Trixie) 64-bit", "debian", "13", "Exoscale", "2026-12-23T10:06:01Z"),
	exoTemplate("19f0b007-0000-4000-8000-000000000000", "Linux Debian 12 (Bookworm) 64-bit", "debian", "12.6", "Exoscale", "2026-12-23T10:06:28Z"),
	exoTemplate(exoUbuntu, "Linux Ubuntu 26.04 LTS 64-bit", "ubuntu", "26.04.1", "Exoscale", "2026-12-23T10:08:27Z"),
	exoTemplate("8083b242-0000-4000-8000-00000000000a", "Linux Ubuntu 26.04 LTS 64-bit", "ubuntu", "26.04", "Exoscale", "2026-05-02T10:08:27Z"),
	exoTemplate("8083b242-0000-4000-8000-00000000000b", "Ubuntu of somebody", "ubuntu", "26.04", "Somebody", "2026-12-24T10:08:27Z"),
	exoTemplate("a7408c58-0000-4000-8000-000000000000", "Linux Ubuntu 26.10 64-bit", "ubuntu", "26.10", "Exoscale", "2026-12-23T10:10:13Z"),
}

func (c *exoscaleCopy) orders(r *http.Request) bool {
	return r.Method == "POST" && strings.HasSuffix(r.URL.Path, "/v2/instance")
}

func (c *exoscaleCopy) costs() (out []string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for id := range c.servers {
		out = append(out, "server "+id, "disk of "+id)
	}
	return out
}

// free names what is left and costs nothing.
func (c *exoscaleCopy) free() (out []string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, g := range c.groups {
		out = append(out, "group "+g.name)
	}
	for k := range c.keys {
		out = append(out, "key "+k)
	}
	return out
}

func (c *exoscaleCopy) got(t *testing.T, w wish) {
	t.Helper()
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.servers) != 1 {
		t.Fatalf("%d servers", len(c.servers))
	}
	for _, s := range c.servers {
		b := s.body
		script, err := base64.StdEncoding.DecodeString(b.Data)
		if err != nil || string(script) != w.Script {
			t.Errorf("script %q %v", script, err)
		}
		if b.Name != w.Name || s.zone != w.Place || b.Assign != "inet4" || b.TypeRef.ID != "00000000-0000-4000-8000-000000000001" || b.Disk != 50 || b.Template.ID != exoUbuntu {
			t.Errorf("%s: %+v", s.zone, b)
		}
		if len(b.Keys) != 1 || c.keys[b.Keys[0].Name] != w.Key {
			t.Errorf("keys %v of %v", b.Keys, c.keys)
		}
		if len(b.Groups) != 1 || !slices.Equal(c.groups[b.Groups[0].ID].ports, []int{22, 80, 443}) {
			t.Errorf("groups %v", b.Groups)
		}
	}
}

func (c *exoscaleCopy) id() string {
	c.n++
	return fmt.Sprintf("a1b2c3d4-e5f6-4a5b-8c9d-%012d", c.n)
}

var exoHeader = regexp.MustCompile(`^EXO2-HMAC-SHA256 credential=(EXO[0-9a-f]{24}),(?:signed-query-args=([^,]+),)?expires=(\d+),signature=([A-Za-z0-9+/=]+)$`)

// signed checks a request the way the page about signatures describes it.
func (c *exoscaleCopy) signed(r *http.Request, body string) (status int, said string) {
	h := r.Header.Get("Authorization")
	if h == "" {
		return 401, "Auth header not found"
	}
	m := exoHeader.FindStringSubmatch(h)
	if m == nil {
		return 403, "Invalid key or request signature"
	}
	if at, _ := strconv.ParseInt(m[3], 10, 64); at < time.Now().Unix() {
		return 403, "The request has expired"
	}
	values, named := "", strings.Split(m[2], ";")
	for name := range r.URL.Query() {
		if !slices.Contains(named, name) {
			return 403, "Invalid key or request signature"
		}
	}
	for _, name := range named {
		values += r.URL.Query().Get(name)
	}
	mac := hmac.New(sha256.New, []byte(exoscaleTrial.good["secret"]))
	fmt.Fprintf(mac, "%s %s\n%s\n%s\n%s\n%s", r.Method, r.URL.Path, body, values, "", m[3])
	if m[1] != exoscaleTrial.good["key"] || m[4] != base64.StdEncoding.EncodeToString(mac.Sum(nil)) {
		return 403, "Invalid key or request signature"
	}
	return 0, ""
}

func (c *exoscaleCopy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	c.mu.Lock()
	defer c.mu.Unlock()
	raw, _ := io.ReadAll(r.Body)
	answer := func(status int, v any) {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(v)
	}
	no := func(status int, said string) { answer(status, exoMap{"message": said}) }
	if r.URL.Path == "/api/pricing/opencompute" && r.Method == "GET" {
		if r.Header.Get("Authorization") != "" {
			c.t.Error("the key went to the price list")
		}
		eur := map[string]string{"running_micro": "0.00729000", "running_tiny": "0.01458000", "running_memory_extra_large": "0.14000000", "running_extra_large": "0.18667000", "running_memory_titan": "1.12000000",
			"running_cpu_mega": "0.93333000", "running_storage_extra_large": "0.14000000", "running_gpu3_small": "1.04530000", "volume": "0.00014000", "volume_data": "0.00006000", "eip_address": "0.01389000", "traffic_free": "0E-8"}
		answer(200, exoMap{"eur": eur, "chf": eur, "usd": map[string]string{"running_tiny": "0.02000000", "volume": "0.00020000"}})
		return
	}
	// The real zones have addresses of their own, here they have paths.
	zone, path, ok := strings.Cut(r.URL.Path, "/v2/")
	if zone = strings.TrimPrefix(zone, "/"); zone == "" {
		zone = "ch-gva-2"
	}
	if !ok || !slices.Contains(exoZones, zone) {
		no(404, "Not Found")
		return
	}
	what, id, _ := strings.Cut(path, "/")
	id, sub, _ := strings.Cut(id, "/")
	call := r.Method + " " + what
	if id != "" {
		call += "/*"
	}
	if sub != "" {
		call += "/" + sub
	}
	c.log = append(c.log, call)
	public := call == "GET zone" || call == "GET instance-type" || call == "GET template"
	if status, said := c.signed(r, string(raw)); status != 0 && !(public && status == 401) {
		no(status, said)
		return
	}
	failure := exoOp{}
	if c.fail != nil {
		if status, reason, said := c.fail(call); status != 0 {
			no(status, said)
			return
		} else if reason != "" {
			failure = exoOp{reason: reason, message: said}
		}
	}
	started := func(ref string) {
		op := failure
		op.ref = ref
		oid := c.id()
		c.ops[oid] = &op
		answer(200, exoMap{"id": oid, "state": "pending", "reference": exoMap{"id": ref, "link": "/v2/" + what + "/" + ref, "command": "get-" + what}})
	}
	read := func(into any) bool {
		d := json.NewDecoder(strings.NewReader(string(raw)))
		d.DisallowUnknownFields()
		if err := d.Decode(into); err != nil || r.Header.Get("Content-Type") != "application/json" {
			no(400, fmt.Sprintf("Invalid request body: %v", err))
			return false
		}
		return true
	}
	switch call {
	case "GET zone":
		var out exoList
		for _, z := range exoZones {
			out = append(out, exoMap{"id": c.id(), "name": z, "api-endpoint": "http://" + r.Host + "/" + z + "/v2", "sos-endpoint": "https://sos-" + z + ".exo.io"})
		}
		answer(200, exoMap{"zones": out})
	case "GET instance-type":
		answer(200, exoMap{"instance-types": exoTypes()})
	case "GET template":
		if v := r.URL.Query().Get("visibility"); v != "" && v != "public" && v != "private" {
			no(400, "Invalid visibility")
			return
		}
		answer(200, exoMap{"templates": exoTemplates})
	case "GET organization":
		answer(200, exoMap{"id": c.id(), "name": "Somebody", "currency": c.currency, "balance": 12.5})
	case "GET quota":
		answer(200, exoMap{"quotas": exoList{exoMap{"resource": "security-group", "usage": 3, "limit": -1}, exoMap{"resource": "instance", "usage": len(c.servers), "limit": c.quota}}})
	case "GET operation/*":
		op := c.ops[id]
		if op == nil {
			no(404, "Not Found")
			return
		}
		op.asked++
		out := exoMap{"id": id, "state": "pending", "reference": exoMap{"id": op.ref}}
		if op.asked > 1 {
			out["state"] = "success"
			if c.late && c.servers[op.ref] != nil {
				out["state"] = "timeout"
			}
			if op.reason != "" {
				out["state"], out["reason"], out["message"] = "failure", op.reason, op.message
			}
		}
		answer(200, out)
	case "GET security-group":
		out := exoList{exoMap{"id": "00000000-0000-4000-8000-0000000000aa", "name": "default"}}
		for gid, g := range c.groups {
			out = append(out, exoMap{"id": gid, "name": g.name})
		}
		answer(200, exoMap{"security-groups": out})
	case "POST security-group":
		var b struct{ Name, Description string }
		if !read(&b) {
			return
		}
		for _, g := range c.groups {
			if g.name == b.Name {
				no(409, "Security group already exists")
				return
			}
		}
		gid := c.id()
		if failure.reason == "" {
			c.groups[gid] = &exoGroup{name: b.Name}
		}
		started(gid)
	case "POST security-group/*/rules":
		var b struct {
			Flow        string `json:"flow-direction"`
			Protocol    string
			Network     string
			Description string
			Start       int `json:"start-port"`
			End         int `json:"end-port"`
		}
		if !read(&b) {
			return
		}
		g := c.groups[id]
		if g == nil || b.Flow != "ingress" || b.Protocol != "tcp" || b.Network != "0.0.0.0/0" || b.Start < 1 || b.Start != b.End {
			no(400, "Invalid rule")
			return
		}
		if failure.reason == "" {
			g.ports = append(g.ports, b.Start)
		}
		started(id)
	case "DELETE security-group/*":
		if c.groups[id] == nil {
			no(404, "Not Found")
			return
		}
		for _, s := range c.servers {
			if slices.Contains(s.body.Groups, exoRef{id}) {
				no(409, "Security group is in use")
				return
			}
		}
		delete(c.groups, id)
		started(id)
	case "GET ssh-key":
		out := exoList{}
		for name, line := range c.keys {
			out = append(out, exoMap{"name": name, "fingerprint": c.prints(line)})
		}
		answer(200, exoMap{"ssh-keys": out})
	case "POST ssh-key":
		var b struct {
			Name string `json:"name"`
			Key  string `json:"public-key"`
		}
		if !read(&b) {
			return
		}
		if !regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,254}$`).MatchString(b.Name) || b.Key == "" || c.keys[b.Name] != "" {
			no(400, "Invalid SSH key")
			return
		}
		// The documentation does not say whether one key may have two names. The copy refuses it, which is the harder case.
		for _, line := range c.keys {
			if line == b.Key {
				no(409, "This public key exists already")
				return
			}
		}
		c.keys[b.Name] = b.Key
		started(c.id())
	case "DELETE ssh-key/*":
		if c.keys[id] == "" {
			no(404, "Not Found")
			return
		}
		delete(c.keys, id)
		started(c.id())
	case "POST instance":
		var b exoCreate
		if !read(&b) {
			return
		}
		value := regexp.MustCompile(`^[a-zA-Z*+!_?-][a-zA-Z0-9*+!_?-]{0,127}$`)
		for _, v := range b.Labels {
			if !value.MatchString(v) {
				no(400, "Invalid label")
				return
			}
		}
		known := slices.ContainsFunc(exoTypes(), func(t any) bool {
			return t.(exoMap)["id"] == b.TypeRef.ID && slices.Contains(t.(exoMap)["zones"].([]string), zone)
		})
		system := slices.ContainsFunc(exoTemplates, func(t any) bool { return t.(exoMap)["id"] == b.Template.ID })
		if !known || !system || b.Disk < 10 || b.Disk > 51200 || len(b.Data) > 32768 {
			no(400, "Invalid instance")
			return
		}
		for _, g := range b.Groups {
			if c.groups[g.ID] == nil {
				no(404, "Security group not found")
				return
			}
		}
		for _, k := range b.Keys {
			if c.keys[k.Name] == "" {
				no(404, "SSH key not found")
				return
			}
		}
		if len(c.servers) >= c.quota {
			no(403, "Too many instances") // the company does not document its words
			return
		}
		sid := c.id()
		c.servers[sid] = &exoServer{zone: zone, state: "starting", body: b}
		if failure.reason != "" {
			c.servers[sid].state = "error"
		}
		started(sid)
	case "GET instance":
		out := exoList{}
		for sid, s := range c.servers {
			if s.zone == zone {
				out = append(out, s.show(sid))
			}
		}
		answer(200, exoMap{"instances": out})
	case "GET instance/*", "DELETE instance/*":
		s := c.servers[id]
		if s == nil || s.zone != zone {
			no(404, "Not Found")
			return
		}
		s.asked++
		if r.Method == "DELETE" {
			if s.state == "starting" && s.asked < 4 {
				no(409, "Instance is busy")
				return
			}
			s.state, s.asked = "destroying", 0
			started(id)
			return
		}
		if s.asked > 2 && s.state == "starting" {
			s.state = "running"
		}
		if s.asked > 2 && s.state == "destroying" {
			delete(c.servers, id)
			no(404, "Not Found")
			return
		}
		answer(200, s.show(id))
	default:
		c.t.Errorf("the documentation knows no %s", call)
		no(404, "Not Found")
	}
}

func (s *exoServer) show(id string) exoMap {
	out := exoMap{"id": id, "name": s.body.Name, "state": s.state, "labels": s.body.Labels, "instance-type": exoMap{"id": s.body.TypeRef.ID}, "created-at": "2026-12-25T10:00:00Z", "snapshots": s.snapshots}
	if s.state == "running" {
		out["public-ip"] = "198.51.100.7"
	}
	return out
}

func exoscaleOpen(t *testing.T) (*exoscaleCopy, company) {
	t.Helper()
	c, r := exoscaleTrial.open(t, exoscaleTrial.good, nil)
	return r.(*exoscaleCopy), c
}

func exoCode(err error) string {
	var told *core.Error
	if errors.As(err, &told) {
		return told.Code
	}
	return fmt.Sprint(err)
}

func TestExoscaleOffers(t *testing.T) {
	copied, c := exoscaleOpen(t)
	o, err := c.offers(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	o.tidy()
	var names []string
	for _, s := range o.Sizes {
		names = append(names, s.Name)
	}
	// Left out: too small, not authorized, disks of a terabyte, a graphics card, and one without a price.
	if !slices.Equal(names, []string{"standard.tiny", "memory.extra-large", "memory.titan"}) {
		t.Fatalf("sizes %v", names)
	}
	tiny, big := o.Sizes[0], o.Sizes[2]
	// 0.01458 for the server and 50 times 0.00014 for its disk, 730 times.
	if p := tiny.Prices["at-vie-2"]; p != (Price{Month: "15.75", Hour: "0.02158"}) || len(tiny.Prices) != 2 || tiny.Disk != 50*gb || tiny.Memory != gb {
		t.Errorf("tiny: %+v", tiny)
	}
	if p := big.Prices["ch-gva-2"]; p != (Price{Month: "830.68", Hour: "1.13792"}) || big.Disk != 128*gb {
		t.Errorf("titan: %+v", big)
	}
	var places []string
	for _, p := range o.Places {
		places = append(places, p.Country+" "+p.Name)
	}
	if want := []string{"AT Vienna (at-vie-1)", "AT Vienna (at-vie-2)", "CH Geneva (ch-gva-2)", "CH Zurich (ch-dk-2)", "DE Munich (de-muc-1)"}; !slices.Equal(places, want) {
		t.Errorf("places %v", places)
	}
	if want := []System{{"ubuntu-26.04", "Ubuntu 26.04"}, {"debian-13", "Debian 13"}, {"debian-12", "Debian 12"}}; !slices.Equal(o.Systems, want) || o.Currency != "EUR" {
		t.Errorf("%v %s", o.Systems, o.Currency)
	}
	copied.currency = "USD"
	if o, err = c.offers(t.Context()); err != nil || o.Currency != "USD" || len(o.Sizes) != 1 || o.Sizes[0].Prices["ch-dk-2"].Hour != "0.03" {
		t.Errorf("in dollars: %+v %v", o, err)
	}
	copied.currency = "GBP"
	if o, err = c.offers(t.Context()); err != nil || len(o.Sizes) != 0 {
		t.Errorf("a currency without prices: %+v %v", o.Sizes, err)
	}
}

func TestExoscaleSignsQuery(t *testing.T) {
	_, c := exoscaleOpen(t)
	e := c.(*exoscaleAPI)
	if err := e.do(t.Context(), "GET", "/instance", url.Values{"manager-type": {"instance-pool"}, "ip-address": {"198.51.100.7"}}, nil, nil); err != nil {
		t.Error(err)
	}
}

func TestExoscaleFails(t *testing.T) {
	for name, x := range map[string]struct {
		at, want string
		status   int
		reason   string
		said     string
	}{
		"sold out":           {"POST instance", "sold_out", 0, "unavailable", "No host found"},
		"broken":             {"POST instance", "company_refused", 0, "fault", "Something broke"},
		"suspended":          {"POST instance", "account_payment", 403, "", "Organization is suspended"},
		"quota by word":      {"POST instance", "account_limit", 400, "", "Quota reached"},
		"no right":           {"POST instance", "key_rights", 403, "", "forbidden by role policy, compute"},
		"no group":           {"POST security-group", "company_refused", 0, "fault", "Something broke"},
		"no rule":            {"POST security-group/*/rules", "company_refused", 0, "fault", "Something broke"},
		"no right to rules":  {"POST security-group/*/rules", "key_rights", 403, "", "forbidden by role policy, compute"},
		"no right to a key":  {"POST ssh-key", "key_rights", 403, "", "forbidden by role policy, compute"},
		"away before a key":  {"POST ssh-key", "company_away", 503, "", ""},
		"the clock is wrong": {"POST ssh-key", "clock_wrong", 403, "", "The request has expired"},
	} {
		t.Run(name, func(t *testing.T) {
			copied, c := exoscaleOpen(t)
			w := exoscaleTrial.wish(t, c)
			copied.fail = func(op string) (int, string, string) {
				if op == x.at {
					return x.status, x.reason, x.said
				}
				return 0, "", ""
			}
			m, err := c.create(t.Context(), w)
			if exoCode(err) != x.want || m.ID != "" {
				t.Errorf("%+v %v, want %s", m, err, x.want)
			}
			if left := append(copied.costs(), copied.free()...); len(left) > 0 {
				t.Errorf("left behind: %v", left)
			}
		})
	}
}

func TestExoscaleLimit(t *testing.T) {
	copied, c := exoscaleOpen(t)
	copied.quota = 1
	w := exoscaleTrial.wish(t, c)
	if _, err := c.create(t.Context(), w); err != nil {
		t.Fatal(err)
	}
	w.Mark, w.Name = "gocker-second", "shop-2"
	if _, err := c.create(t.Context(), w); exoCode(err) != "account_limit" {
		t.Error(err)
	}
	if n := len(copied.free()); n != 2 {
		t.Errorf("want only the group and the key of the first: %v", copied.free())
	}
}

// The panel has one key for all of its servers, and people may have added it there by themselves.
func TestExoscaleKeyIsKnown(t *testing.T) {
	for name, prints := range map[string]func(string) string{"MD5": exoMD5, "SHA256": exoSHA256} {
		t.Run(name, func(t *testing.T) {
			copied, c := exoscaleOpen(t)
			copied.prints = prints
			w := exoscaleTrial.wish(t, c)
			copied.keys["mine"], copied.keys["other"] = w.Key, "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIBBBBBBB me"
			m, err := c.create(t.Context(), w)
			if err != nil {
				t.Fatal(err)
			}
			copied.got(t, w)
			if err := c.remove(t.Context(), m.ID); err != nil || copied.keys["mine"] == "" || len(copied.keys) != 2 {
				t.Errorf("%v %v", copied.keys, err)
			}
		})
	}
}

// The line breaks after each step, so that nothing is tidied up either. The same order goes through later, once.
func TestExoscaleTriesAgain(t *testing.T) {
	for _, at := range []string{"POST security-group", "POST security-group/*/rules", "POST ssh-key", "POST instance"} {
		t.Run(at, func(t *testing.T) {
			copied, c := exoscaleOpen(t)
			w, broken := exoscaleTrial.wish(t, c), false
			copied.fail = func(op string) (int, string, string) {
				if broken = broken || op == at; broken {
					return 503, "", ""
				}
				return 0, "", ""
			}
			if _, err := c.create(t.Context(), w); exoCode(err) != "company_away" {
				t.Fatal(err)
			}
			copied.fail = nil
			m, err := c.create(t.Context(), w)
			if err != nil || len(copied.groups) != 1 || len(copied.keys) != 1 {
				t.Fatalf("%v %v", copied.free(), err)
			}
			copied.got(t, w)
			// The group is in use now, so even a mistaken order makes no second server.
			if _, err := c.create(t.Context(), w); err == nil || len(copied.servers) != 1 {
				t.Errorf("%d servers, %v", len(copied.servers), err)
			}
			if err := c.remove(t.Context(), m.ID); err != nil || len(copied.costs())+len(copied.free()) > 0 {
				t.Errorf("left behind: %v %v %v", copied.costs(), copied.free(), err)
			}
		})
	}
}

// The company gave up waiting for its own order, but the server is there.
func TestExoscaleOrderTimesOut(t *testing.T) {
	copied, c := exoscaleOpen(t)
	copied.late = true
	m, err := c.create(t.Context(), exoscaleTrial.wish(t, c))
	if err != nil || m.ID == "" || len(copied.costs()) == 0 {
		t.Errorf("%+v %v, at the company: %v", m, err, copied.costs())
	}
}

// Nobody can tell from the documentation which class of a role an operation belongs to: people read what is missing.
func TestExoscaleNamesTheRight(t *testing.T) {
	copied, c := exoscaleOpen(t)
	copied.fail = func(op string) (int, string, string) {
		if op == "GET organization" {
			return 403, "", "forbidden by role policy, organization"
		}
		return 0, "", ""
	}
	var told *core.Error
	if err := c.check(t.Context()); !errors.As(err, &told) || told.Code != "key_rights" || !strings.Contains(told.Message.EN, "role policy, organization") {
		t.Error(err)
	}
}

// Servers in several zones, one of them a second with the same mark, and what other orders and people have.
func TestExoscaleFindsEverywhere(t *testing.T) {
	copied, c := exoscaleOpen(t)
	for i, z := range []string{"ch-gva-2", "at-vie-2", "de-muc-1"} {
		for n := range 60 {
			s := &exoServer{zone: z, state: "running"}
			switch {
			case i > 0 && n == 59:
				s.body.Labels = map[string]string{"gocker": "gocker-mine", "env": "prod"}
			case n%2 == 0:
				s.body.Labels = map[string]string{"gocker": "gocker-other"}
			}
			copied.servers[copied.id()] = s
		}
	}
	found, err := c.find(t.Context(), "gocker-mine")
	if err != nil || len(found) != 2 || !strings.HasPrefix(found[0].ID, "at-vie-2/") || !strings.HasPrefix(found[1].ID, "de-muc-1/") || !found[0].Running {
		t.Errorf("%+v %v", found, err)
	}
}

// remove breaks off after the server is gone. The next one still deletes what was made for it.
func TestExoscaleRemoveGoesOn(t *testing.T) {
	copied, c := exoscaleOpen(t)
	m, err := c.create(t.Context(), exoscaleTrial.wish(t, c))
	if err != nil {
		t.Fatal(err)
	}
	copied.fail = func(op string) (int, string, string) {
		if op == "DELETE security-group/*" {
			return 503, "", ""
		}
		return 0, "", ""
	}
	if err := c.remove(t.Context(), m.ID); exoCode(err) != "company_away" {
		t.Error(err)
	}
	copied.fail = nil
	if err := c.remove(t.Context(), m.ID); err != nil {
		t.Error(err)
	}
	if left := append(copied.costs(), copied.free()...); len(left) > 0 {
		t.Errorf("left behind: %v", left)
	}
}

// "Snapshots are strongly tied to your instance: if you delete your instance, the snapshots will be deleted as well."
func TestExoscaleKeepsSnapshots(t *testing.T) {
	copied, c := exoscaleOpen(t)
	m, err := c.create(t.Context(), exoscaleTrial.wish(t, c))
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range copied.servers {
		s.snapshots = []exoMap{{"id": "8d4f0f4e"}, {"id": "9a6c1b2d"}}
	}
	had := append(copied.costs(), copied.free()...)
	if err := c.remove(t.Context(), m.ID); exoCode(err) != "server_has_snapshots" || !strings.Contains(err.Error(), "2") {
		t.Fatalf("%v", err)
	}
	if left := append(copied.costs(), copied.free()...); !slices.Equal(left, had) {
		t.Errorf("left %v, want %v", left, had)
	}
	for _, s := range copied.servers {
		s.snapshots = nil
	}
	if err := c.remove(t.Context(), m.ID); err != nil || len(copied.costs()) > 0 {
		t.Errorf("%v, still costs money: %v", err, copied.costs())
	}
}

// A person gave the group of the server to another one: the server goes, and removing it does not wait forever.
func TestExoscaleGroupInUse(t *testing.T) {
	copied, c := exoscaleOpen(t)
	m, err := c.create(t.Context(), exoscaleTrial.wish(t, c))
	if err != nil {
		t.Fatal(err)
	}
	for id := range copied.groups {
		s := &exoServer{zone: "ch-gva-2", state: "running"}
		s.body.Groups = []exoRef{{id}}
		copied.servers["theirs"] = s
	}
	if err := c.remove(t.Context(), m.ID); err != nil {
		t.Error(err)
	}
	if left := copied.costs(); !slices.Equal(left, []string{"server theirs", "disk of theirs"}) || len(copied.groups) != 1 || len(copied.keys) != 0 {
		t.Errorf("left: %v %v", left, copied.free())
	}
}

// What people are told to allow is what the program does, no more and no less.
func TestExoscaleRule(t *testing.T) {
	copied, c := exoscaleOpen(t)
	ctx := t.Context()
	if err := c.check(ctx); err != nil {
		t.Fatal(err)
	}
	m, err := c.create(ctx, exoscaleTrial.wish(t, c))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.find(ctx, "gocker-x"); err != nil {
		t.Fatal(err)
	}
	if err := c.remove(ctx, m.ID); err != nil {
		t.Fatal(err)
	}
	names := map[string]string{"GET organization": "get-organization", "GET zone": "list-zones", "GET instance-type": "list-instance-types", "GET template": "list-templates", "GET quota": "list-quotas",
		"GET operation/*": "get-operation", "GET instance": "list-instances", "GET instance/*": "get-instance", "POST instance": "create-instance", "DELETE instance/*": "delete-instance",
		"GET security-group": "list-security-groups", "POST security-group": "create-security-group", "POST security-group/*/rules": "add-rule-to-security-group", "DELETE security-group/*": "delete-security-group",
		"GET ssh-key": "list-ssh-keys", "POST ssh-key": "register-ssh-key", "DELETE ssh-key/*": "delete-ssh-key"}
	used := map[string]bool{}
	for _, call := range copied.log {
		used[names[call]] = true
		if !strings.Contains(exoscaleRule, "'"+names[call]+"'") {
			t.Errorf("%s is not allowed", call)
		}
	}
	if n := strings.Count(exoscaleRule, "'") / 2; n != len(used) {
		t.Errorf("%d operations are allowed, %d are used", n, len(used))
	}
}
