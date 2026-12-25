package rent

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/boracomet/gocker/internal/core"
)

// vultrReplica answers as the published description of the API shows. Its lists without a key are cut from what
// api.vultr.com answered in December 2026.
type vultrReplica struct {
	mu        sync.Mutex
	page      int // most items in one answer
	acls      string
	noAccount bool              // the key may not read the account
	noKeys    bool              // the key may not delete SSH keys
	stays     int               // the status with which every wish to delete a server is refused
	asked     func()            // called for each of those
	mute      bool              // POST /instances makes the server and answers with nothing
	refuse    string            // what POST /instances says instead of making a server
	soldOut   map[string]string // a plan that is gone at a place
	n         int
	keys      []map[string]any
	servers   []*vultrBox
}

type vultrBox struct {
	order map[string]any
	id    string
	asked int
	going int // how often it is still there after it was deleted, 0 = nobody deleted it
}

func vultrServe(*testing.T) replica { return newVultr() }

func newVultr() *vultrReplica {
	return &vultrReplica{page: 2, acls: `["manage_users","subscriptions_view","subscriptions","billing","provisioning"]`, soldOut: map[string]string{"vc2-2c-4gb": "sao"}}
}

const vultrPlans = `[
{"id":"vc2-1c-0.5gb-free","vcpu_count":1,"ram":512,"disk":10,"disk_type":"SSD","disk_count":1,"bandwidth":0,"monthly_cost":0,"hourly_cost":0,"invoice_type":"monthly","type":"vc2","locations":["fra"],"location_cost":{},"gpu_brand":"none"},
{"id":"vc2-1c-0.5gb-v6","vcpu_count":1,"ram":512,"disk":10,"disk_type":"SSD","disk_count":1,"bandwidth":512,"monthly_cost":2.5,"hourly_cost":0.003,"invoice_type":"monthly","type":"vc2","locations":["fra"],"location_cost":{},"gpu_brand":"none"},
{"id":"vc2-1c-1gb","vcpu_count":1,"ram":1024,"disk":25,"disk_type":"SSD","disk_count":1,"bandwidth":1024,"monthly_cost":5,"hourly_cost":0.007,"invoice_type":"monthly","type":"vc2","locations":["fra","sao"],"location_cost":{"sao":{"monthly_cost":7.5,"hourly_cost":0.01}},"gpu_brand":"none"},
{"id":"vc2-2c-4gb","vcpu_count":2,"ram":4096,"disk":80,"disk_type":"SSD","disk_count":1,"bandwidth":3072,"monthly_cost":20,"hourly_cost":0.027,"invoice_type":"monthly","type":"vc2","locations":["fra","sao"],"location_cost":{"sao":{"monthly_cost":30,"hourly_cost":0.041}},"gpu_brand":"none"},
{"id":"voc-g-1c-4gb-30s-amd","vcpu_count":1,"ram":4096,"disk":30,"disk_type":"DEDICATEDOPTIMIZED","disk_count":1,"bandwidth":4096,"monthly_cost":30,"hourly_cost":0.041,"invoice_type":"monthly","type":"voc","locations":["fra","stl"],"location_cost":{},"gpu_brand":"none"},
{"id":"voc-s-1c-8gb-150s-amd","vcpu_count":1,"ram":8192,"disk":150,"disk_type":"DEDICATEDOPTIMIZED","disk_count":1,"bandwidth":4096,"monthly_cost":75,"hourly_cost":0.103,"invoice_type":"monthly","type":"voc","locations":["fra"],"location_cost":{},"gpu_brand":"none"},
{"id":"vcg-l40s-16c-180g-48vram","vcpu_count":16,"ram":184320,"disk":1200,"disk_type":"NVMe","disk_count":1,"bandwidth":10240,"monthly_cost":1219.1,"hourly_cost":1.671,"invoice_type":"hourly","type":"vcg","locations":["fra"],"location_cost":{},"gpu_brand":"NVIDIA"},
{"id":"vx1-g-2c-8g","vcpu_count":2,"ram":8192,"disk":1,"disk_type":"VX","disk_count":1,"bandwidth":5120,"monthly_cost":43.8,"hourly_cost":0.06,"invoice_type":"hourly","type":"vx1","locations":["fra"],"storage_type":"block_storage","location_cost":{},"gpu_brand":"none"}]`

const vultrRegions = `[
{"id":"fra","city":"Frankfurt","country":"DE","continent":"Europe","options":["ddos_protection"],"connectivity":["public_ip","nat_gateway"]},
{"id":"sao","city":"São Paulo","country":"BR","continent":"South America","options":["ddos_protection"],"connectivity":["public_ip","nat_gateway"]},
{"id":"hnl","city":"Honolulu","country":"US","continent":"Australia","options":["ddos_protection"],"connectivity":["public_ip","nat_gateway"]}]`

const vultrSystems = `[
{"id":159,"name":"Custom","arch":"x64","family":"iso"},
{"id":1743,"name":"Ubuntu 22.04 LTS x64","arch":"x64","family":"ubuntu"},
{"id":2284,"name":"Ubuntu 24.04 LTS x64","arch":"x64","family":"ubuntu"},
{"id":2625,"name":"Debian 13 x64 (trixie)","arch":"x64","family":"debian"},
{"id":2760,"name":"Ubuntu 26.04 LTS x64","arch":"x64","family":"ubuntu"},
{"id":2838,"name":"Ubuntu 26.10 x64","arch":"x64","family":"ubuntu"},
{"id":2900,"name":"Alpine Linux 3.25 x64","arch":"x64","family":"alpinelinux"}]`

func vultrItems(raw string) (all []map[string]any) {
	if err := json.Unmarshal([]byte(raw), &all); err != nil {
		panic(err)
	}
	return all
}

func vultrSay(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if s, ok := body.(string); ok {
		body = map[string]any{"error": s, "status": status}
	}
	if body != nil {
		_ = json.NewEncoder(w).Encode(body)
	}
}

// list answers one page, with a cursor for the next one.
func (v *vultrReplica) list(w http.ResponseWriter, r *http.Request, name string, all []map[string]any) {
	q, from, size := r.URL.Query(), 0, 100
	if q.Has("per_page") {
		size, _ = strconv.Atoi(q.Get("per_page"))
	}
	if size < 1 || size > 500 {
		vultrSay(w, 400, "invalid per_page")
		return
	}
	size = min(size, v.page)
	if q.Has("cursor") {
		raw, err := base64.RawURLEncoding.DecodeString(q.Get("cursor"))
		if from, _ = strconv.Atoi(strings.TrimPrefix(string(raw), "next__")); err != nil || from < 1 {
			vultrSay(w, 400, "invalid cursor")
			return
		}
	}
	next, to := "", min(len(all), from+size)
	if to < len(all) {
		next = base64.RawURLEncoding.EncodeToString(fmt.Appendf(nil, "next__%d", to))
	}
	if all == nil {
		all = []map[string]any{}
	}
	vultrSay(w, 200, map[string]any{name: all[min(from, to):to], "meta": map[string]any{"total": len(all), "links": map[string]string{"next": next, "prev": ""}}})
}

func (v *vultrReplica) orders(r *http.Request) bool {
	return r.Method == "POST" && r.URL.Path == "/instances"
}

func (v *vultrReplica) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	v.mu.Lock()
	defer v.mu.Unlock()
	part := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	what := r.Method + " " + part[0]
	if len(part) > 1 {
		what += "/"
	}
	switch what { // these need no key
	case "GET regions":
		v.list(w, r, "regions", vultrItems(vultrRegions))
		return
	case "GET plans":
		v.list(w, r, "plans", vultrItems(vultrPlans))
		return
	case "GET os":
		v.list(w, r, "os", vultrItems(vultrSystems))
		return
	case "GET regions/":
		if len(part) != 3 || part[2] != "availability" || !vultrHas(vultrRegions, part[1]) {
			vultrSay(w, 400, "Invalid region.")
			return
		}
		vultrSay(w, 200, map[string]any{"available_plans": v.free(part[1])})
		return
	}
	if r.Header.Get("Authorization") != "Bearer GOODKEY" {
		vultrSay(w, 401, "Invalid API token.")
		return
	}
	var in map[string]any
	if r.Method == "POST" {
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil || r.Header.Get("Content-Type") != "application/json" {
			vultrSay(w, 400, "Invalid JSON.")
			return
		}
	}
	switch what {
	case "GET account":
		if v.noAccount {
			vultrSay(w, 403, "Forbidden")
			return
		}
		vultrSay(w, 200, map[string]any{"account": map[string]any{"name": "Example Account", "email": "admin@example.com", "acls": json.RawMessage(v.acls), "balance": -100.55, "pending_charges": 60.25}})
	case "GET ssh-keys":
		v.list(w, r, "ssh_keys", v.keys)
	case "POST ssh-keys":
		if in["name"] == nil || in["ssh_key"] == nil {
			vultrSay(w, 400, "name and ssh_key are required")
			return
		}
		in["id"], in["date_created"] = v.id(), "2020-10-10T01:56:20+00:00"
		v.keys = append(v.keys, in)
		vultrSay(w, 201, map[string]any{"ssh_key": in})
	case "DELETE ssh-keys/":
		if v.noKeys {
			vultrSay(w, 403, "Forbidden")
			return
		}
		had := len(v.keys)
		v.keys = slices.DeleteFunc(v.keys, func(k map[string]any) bool { return k["id"] == part[1] })
		if len(v.keys) == had {
			vultrSay(w, 404, "Invalid SSH key.")
			return
		}
		w.WriteHeader(204)
	case "GET instances":
		var all []map[string]any
		for _, b := range v.servers {
			all = append(all, b.shown())
		}
		v.list(w, r, "instances", all)
	case "POST instances":
		if why := v.wrong(in); why != "" {
			vultrSay(w, 400, why)
			return
		}
		b := &vultrBox{order: in, id: v.id()}
		v.servers = append(v.servers, b)
		if v.mute {
			w.WriteHeader(202)
			return
		}
		shown := b.shown()
		shown["default_password"] = "v5{Fkvb#2ycPGwHs"
		vultrSay(w, 202, map[string]any{"instance": shown})
	case "GET instances/", "DELETE instances/":
		at := slices.IndexFunc(v.servers, func(b *vultrBox) bool { return b.id == part[1] })
		if at < 0 || len(part) != 2 {
			vultrSay(w, 404, "Not found")
			return
		}
		b := v.servers[at]
		if r.Method == "DELETE" {
			// The documentation does not name this; people report it for servers that are still being installed.
			switch s := b.shown(); {
			case v.stays != 0:
				v.asked()
				vultrSay(w, v.stays, "Unable to destroy server.")
				return
			case s["status"] != "active":
				vultrSay(w, 500, "This subscription is not currently active, you cannot destroy it.")
				return
			case s["server_status"] != "ok":
				vultrSay(w, 500, "Server is currently locked")
				return
			}
			b.going = 2
			w.WriteHeader(204)
			return
		}
		b.asked++
		if b.going > 0 {
			if b.going--; b.going == 0 {
				v.servers = slices.Delete(v.servers, at, at+1)
			}
		}
		vultrSay(w, 200, map[string]any{"instance": b.shown()})
	default:
		vultrSay(w, 405, "Method not allowed.")
	}
}

func (v *vultrReplica) id() string {
	v.n++
	return fmt.Sprintf("cb676a46-66fd-4dfb-b839-%012d", v.n)
}

func vultrHas(list string, id any) bool {
	return slices.ContainsFunc(vultrItems(list), func(x map[string]any) bool { return x["id"] == id })
}

func (v *vultrReplica) free(region string) []string {
	out := []string{"vbm-6c-32gb"}
	for _, p := range vultrItems(vultrPlans) {
		id := p["id"].(string)
		if slices.Contains(p["locations"].([]any), any(region)) && v.soldOut[id] != region {
			out = append(out, id)
		}
	}
	return out
}

// wrong checks an order against the fields of "Create Instance".
func (v *vultrReplica) wrong(in map[string]any) string {
	if v.refuse != "" {
		return v.refuse
	}
	known := strings.Fields("region plan os_id label hostname tags sshkey_id user_data backups activation_email enable_ipv6 firewall_group_id script_id user_scheme")
	for name := range in {
		if !slices.Contains(known, name) {
			return "unknown field " + name
		}
	}
	region, _ := in["region"].(string)
	plan, _ := in["plan"].(string)
	if !slices.Contains(v.free(region), plan) {
		return "Server add failed: This plan is currently unavailable in this region. Please choose a different plan."
	}
	if !vultrHas(vultrSystems, in["os_id"]) {
		return "Invalid os_id."
	}
	if raw, ok := in["user_data"].(string); ok {
		if _, err := base64.StdEncoding.DecodeString(raw); err != nil {
			return "user_data must be base64 encoded"
		}
	}
	if b, ok := in["backups"]; ok && b != "enabled" && b != "disabled" {
		return "Invalid backups."
	}
	ids, _ := in["sshkey_id"].([]any)
	for _, id := range ids {
		if !slices.ContainsFunc(v.keys, func(k map[string]any) bool { return k["id"] == id }) {
			return "Invalid sshkey_id."
		}
	}
	return ""
}

func (b *vultrBox) shown() map[string]any {
	out := map[string]any{"id": b.id, "main_ip": "0.0.0.0", "status": "pending", "power_status": "running", "server_status": "none", "default_password": "",
		"region": b.order["region"], "plan": b.order["plan"], "os_id": b.order["os_id"], "label": b.order["label"], "hostname": b.order["hostname"], "tags": b.order["tags"], "features": []string{}}
	if b.asked > 1 {
		out["main_ip"] = "192.0.2.123"
	}
	if b.asked > 2 {
		out["status"], out["server_status"] = "active", "installingbooting"
	}
	if b.asked > 3 {
		out["server_status"] = "ok"
	}
	return out
}

func (v *vultrReplica) costs() (out []string) {
	v.mu.Lock()
	defer v.mu.Unlock()
	for _, b := range v.servers {
		out = append(out, "server "+b.id)
		if b.order["backups"] == "enabled" {
			out = append(out, "backups of "+b.id)
		}
	}
	return out
}

func (v *vultrReplica) got(t *testing.T, w wish) {
	t.Helper()
	v.mu.Lock()
	defer v.mu.Unlock()
	if len(v.servers) != 1 || len(v.keys) != 1 {
		t.Fatalf("%d servers, %d keys", len(v.servers), len(v.keys))
	}
	o, k := v.servers[0].order, v.keys[0]
	if k["ssh_key"] != w.Key || k["name"] != w.Mark || fmt.Sprint(o["sshkey_id"]) != fmt.Sprintf("[%s]", k["id"]) {
		t.Errorf("key %v, order %v", k, o["sshkey_id"])
	}
	if o["region"] != w.Place || o["plan"] != w.Size || o["os_id"] != 2760.0 || o["hostname"] != w.Name || o["label"] != w.Name || fmt.Sprint(o["tags"]) != "["+w.Mark+"]" {
		t.Errorf("order %v", o)
	}
	if o["firewall_group_id"] != nil || o["backups"] != "disabled" {
		t.Errorf("order %v", o)
	}
	if got := vultrScript(t, o["user_data"]); got != strings.Replace(w.Script, "\n", "\n"+vultrPorts, 1) {
		t.Errorf("script %q", got)
	}
}

func vultrScript(t *testing.T, data any) string {
	t.Helper()
	raw, err := base64.StdEncoding.DecodeString(data.(string))
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

var vultrTrial = trial{kind: vultr, good: key{"token": "GOODKEY"}, wrong: key{"token": "WRONGKEY"}, serve: vultrServe}

func TestVultr(t *testing.T) { vultrTrial.run(t) }

func vultrWith(t *testing.T, change func(*vultrReplica)) (company, *vultrReplica) {
	t.Helper()
	x := vultrTrial
	x.serve = func(*testing.T) replica {
		v := newVultr()
		change(v)
		return v
	}
	c, r := x.open(t, x.good, nil)
	return c, r.(*vultrReplica)
}

func vultrCode(err error) string {
	var told *core.Error
	if errors.As(err, &told) {
		return told.Code
	}
	return fmt.Sprint(err)
}

func TestVultrOffers(t *testing.T) {
	c, _ := vultrWith(t, func(*vultrReplica) {})
	o, err := c.offers(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	o.tidy()
	var systems []string
	want := []string{
		"vc2-1c-1gb 1 1024 25 amd64 false map[fra:{5 0.007} sao:{7.5 0.01}]",
		"vc2-2c-4gb 2 4096 80 amd64 false map[fra:{20 0.027}]", // sold out in São Paulo, although the plan names the place
		"voc-g-1c-4gb-30s-amd 1 4096 30 amd64 true map[fra:{30 0.041}]",
	}
	if len(o.Sizes) != len(want) {
		t.Fatalf("sizes %+v", o.Sizes)
	}
	for i, s := range o.Sizes {
		if got := fmt.Sprintf("%s %d %d %d %s %t %v", s.ID, s.Cores, s.Memory>>20, s.Disk>>30, s.Arch, s.Own, s.Prices); got != want[i] {
			t.Errorf("%s\nwant %s", got, want[i])
		}
	}
	for _, s := range o.Systems {
		systems = append(systems, s.ID)
	}
	if o.Currency != "USD" || len(o.Places) != 2 || !slices.Equal(systems, []string{"ubuntu-26.04", "ubuntu-24.04", "ubuntu-22.04", "debian-13"}) {
		t.Errorf("%s %v %v", o.Currency, o.Places, systems)
	}
}

func TestVultrRights(t *testing.T) {
	for _, x := range []struct {
		change func(*vultrReplica)
		want   string
	}{
		{func(v *vultrReplica) { v.acls = `["subscriptions_view","support"]` }, "key_rights"},
		{func(v *vultrReplica) { v.acls = `["manage_users","subscriptions"]` }, "key_rights"},
		{func(v *vultrReplica) { v.acls = `["provisioning"]` }, "<nil>"},
		{func(v *vultrReplica) { v.acls = `[]` }, "<nil>"},
		{func(v *vultrReplica) { v.noAccount = true }, "<nil>"},
	} {
		c, _ := vultrWith(t, x.change)
		if got := vultrCode(c.check(t.Context())); got != x.want {
			t.Errorf("%s, want %s", got, x.want)
		}
	}
}

// A refused order leaves nothing behind, and people read why.
func TestVultrRefuses(t *testing.T) {
	for said, want := range map[string]string{
		"Server add failed: This plan is currently unavailable in this region. Please choose a different plan.":                "sold_out",
		"Server add failed: Your account does not have any additional credit - please add funds!":                              "account_payment",
		"Server add failed: You have reached the maximum monthly fee limit for this account. Please contact support for more.": "account_limit",
		"Server add failed: Hostname must start with an alphanumeric character.":                                               "company_refused",
	} {
		c, v := vultrWith(t, func(*vultrReplica) {})
		w := vultrTrial.wish(t, c)
		v.refuse = said
		v.keys = []map[string]any{{"id": "a", "name": "laptop"}, {"id": "b", "name": "gocker-other"}, {"id": "c", "name": ""}}
		_, err := c.create(t.Context(), w)
		if vultrCode(err) != want {
			t.Errorf("%s: %v, want %s", said, err, want)
		}
		if want == "company_refused" && !strings.Contains(err.Error(), "alphanumeric") {
			t.Errorf("the words are gone: %v", err)
		}
		if len(v.servers) != 0 || len(v.keys) != 3 {
			t.Errorf("left: %v %v", v.servers, v.keys)
		}
	}
}

// Other servers and keys of the account stay, and a mark is found on a late page.
func TestVultrMany(t *testing.T) {
	c, v := vultrWith(t, func(*vultrReplica) {})
	w := vultrTrial.wish(t, c)
	for i := range 5 {
		other := w
		other.Mark = fmt.Sprintf("gocker-other%d", i)
		if _, err := c.create(t.Context(), other); err != nil {
			t.Fatal(err)
		}
	}
	m, err := c.create(t.Context(), w)
	if err != nil {
		t.Fatal(err)
	}
	// create was repeated after the answer to its first step was lost.
	v.keys = append(v.keys, map[string]any{"id": "twice", "name": w.Mark})
	if all, err := c.find(t.Context(), w.Mark); err != nil || len(all) != 1 || all[0] != m {
		t.Fatalf("%+v %v, want %+v", all, err, m)
	}
	if err := c.remove(t.Context(), m.ID); err != nil {
		t.Fatal(err)
	}
	if len(v.servers) != 5 || len(v.keys) != 5 {
		t.Errorf("%d servers and %d keys, want 5 and 5", len(v.servers), len(v.keys))
	}
}

// Somebody deleted the server at Vultr: its key goes all the same.
func TestVultrGoneBefore(t *testing.T) {
	c, v := vultrWith(t, func(*vultrReplica) {})
	m, err := c.create(t.Context(), vultrTrial.wish(t, c))
	if err != nil {
		t.Fatal(err)
	}
	v.servers = nil
	if err := c.remove(t.Context(), m.ID); err != nil || len(v.keys) != 0 {
		t.Errorf("%v, keys %v", err, v.keys)
	}
}

// Vultr says yes to an order and no more: the server exists, so nobody may believe that this went well.
func TestVultrMute(t *testing.T) {
	c, v := vultrWith(t, func(v *vultrReplica) { v.mute = true })
	w := vultrTrial.wish(t, c)
	if m, err := c.create(t.Context(), w); vultrCode(err) != "company_away" || m.ID != "" {
		t.Fatalf("%+v %v", m, err)
	}
	all, err := c.find(t.Context(), w.Mark)
	if err != nil || len(all) != 1 {
		t.Fatalf("%+v %v", all, err)
	}
	if err := c.remove(t.Context(), all[0].ID); err != nil || len(v.servers) != 0 || len(v.keys) != 0 {
		t.Errorf("%v, left: %v %v", err, v.servers, v.keys)
	}
}

// A server that Vultr does not delete is never called gone, and people read what Vultr said.
func TestVultrStays(t *testing.T) {
	for status, want := range map[int]string{403: "key_rights", 400: "company_refused", 500: "company_away"} {
		c, v := vultrWith(t, func(v *vultrReplica) { v.stays = status })
		m, err := c.create(t.Context(), vultrTrial.wish(t, c))
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		n := 0
		v.asked = func() {
			if n++; n == 3 { // status 500 may pass, so only the end of the time ends this
				cancel()
			}
		}
		if err := c.remove(ctx, m.ID); vultrCode(err) != want || refused(err).Status != status {
			t.Errorf("%d: %v, want %s", status, err, want)
		}
		if len(v.servers) != 1 || len(v.keys) != 1 {
			t.Errorf("%d: %d servers, %d keys", status, len(v.servers), len(v.keys))
		}
	}
}

// The server is gone. That the key may not touch SSH keys changes nothing about it.
func TestVultrKeyStays(t *testing.T) {
	c, v := vultrWith(t, func(v *vultrReplica) { v.noKeys = true })
	m, err := c.create(t.Context(), vultrTrial.wish(t, c))
	if err != nil {
		t.Fatal(err)
	}
	if err := c.remove(t.Context(), m.ID); err != nil || len(v.servers) != 0 {
		t.Errorf("%v, servers %v", err, v.servers)
	}
}

// The ports are opened where ufw is, and the script goes on in any case.
func TestVultrPorts(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the script runs on the new server, which is a Linux")
	}
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no shell here")
	}
	const script = "#!/bin/sh -e\nset -e\necho 'ğüş $x `y` \\ %s'\n"
	first := vultrScript(t, vultrFirst(script+"# "+strings.Repeat("x", 20000)+"\n"))
	if !strings.HasPrefix(first, "#!/bin/sh -e\n") {
		t.Errorf("starts with %q", first[:20])
	}
	said := "ğüş $x `y` \\ %s\n"
	for ufw, want := range map[string]string{
		"":                       said,
		"echo ufw \"$@\"":        "ufw allow 22/tcp\nufw allow 80/tcp\nufw allow 443/tcp\n" + said,
		"echo \"no $@\"; exit 1": "no allow 22/tcp\nno allow 80/tcp\nno allow 443/tcp\n" + said,
	} {
		dir := t.TempDir()
		if ufw != "" {
			if err := os.WriteFile(filepath.Join(dir, "ufw"), []byte("#!"+sh+"\n"+ufw+"\n"), 0o755); err != nil {
				t.Fatal(err)
			}
		}
		run := exec.CommandContext(t.Context(), sh, "-e")
		run.Stdin, run.Env = strings.NewReader(first), []string{"PATH=" + dir}
		if out, err := run.CombinedOutput(); err != nil || string(out) != want {
			t.Errorf("with %q: %q %v", ufw, out, err)
		}
	}
}
