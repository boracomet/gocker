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
	"sync/atomic"
	"testing"

	"github.com/boracomet/gocker/internal/core"
	"golang.org/x/crypto/ssh"
)

// oceanCopy answers as https://docs.digitalocean.com/reference/api/reference/ and the OpenAPI description behind it
// (github.com/digitalocean/openapi) say.
type oceanCopy struct {
	mu       sync.Mutex // a question whose answer got lost may still be at work when the next one comes
	mux      *http.ServeMux
	scopes   []string // of the token "good"
	droplets map[int]*oceanDroplet
	extras   map[string]int // what people added: "volume ba49" and so on, and the server it is attached to
	tags     map[string]bool
	keys     map[int]map[string]any
	next     int
	refuse   *oceanNo    // the answer to a complete order
	blind    bool        // the list of servers takes no notice of tag_name
	busy     int         // how often a server cannot be deleted yet
	lost     atomic.Bool // the answers to deletions never arrive
	paths    []string
}

type oceanNo struct {
	status   int
	id, said string
}

type oceanDroplet struct {
	sent  map[string]any
	tags  []string
	asked int
	going int // how many questions it still answers after it was deleted
}

var oceanScopes = []string{
	"droplet:create", "droplet:read", "droplet:delete", "tag:create", "tag:read", "ssh_key:create", "ssh_key:read", "actions:read", "regions:read", "sizes:read", "vpc:read",
	"image:read",
}

var oceanTrial = trial{
	kind: digitalOcean, good: key{"token": "dop_v1_good"}, wrong: key{"token": "dop_v1_wrong"},
	serve: func(t *testing.T) replica { return newOceanCopy() },
}

func newOceanCopy() *oceanCopy {
	o := &oceanCopy{
		mux: http.NewServeMux(), scopes: oceanScopes, droplets: map[int]*oceanDroplet{}, extras: map[string]int{},
		tags: map[string]bool{}, keys: map[int]map[string]any{}, next: 3164444,
	}
	o.on("GET /droplets", "droplet:read", func(w http.ResponseWriter, r *http.Request) {
		tag, all := r.FormValue("tag_name"), []any{}
		if tag != "" && !slices.Contains(o.scopes, "tag:read") {
			oceanSay(w, 403, "forbidden", "You do not have access for the attempted action.")
			return
		}
		for _, id := range slices.Sorted(oceanIDs(o.droplets)) {
			if d := o.droplets[id]; tag == "" || o.blind || slices.Contains(d.tags, tag) {
				all = append(all, o.show(id))
			}
		}
		oceanPage(w, r, "droplets", all)
	})
	o.on("POST /droplets", "droplet:create", o.order)
	o.on("GET /droplets/{id}", "droplet:read", func(w http.ResponseWriter, r *http.Request) {
		id, d := o.droplet(r)
		if d == nil {
			oceanMissing(w)
			return
		}
		d.asked++
		seen := o.show(id)
		if d.going > 0 {
			if d.going--; d.going == 0 {
				delete(o.droplets, id)
			}
		}
		oceanJSON(w, 200, map[string]any{"droplet": seen})
	})
	// "Any you don't select remain in your team": what is attached comes off and stays.
	o.on("DELETE /droplets/{id}", "droplet:delete", func(w http.ResponseWriter, r *http.Request) {
		id, d := o.droplet(r)
		switch {
		case d == nil:
			oceanMissing(w)
			return
		case o.busy > 0:
			o.busy--
			oceanSay(w, 422, "unprocessable_entity", "Droplet already has a pending event.")
			return
		}
		d.going = 3
		for x, at := range o.extras {
			if at == id {
				o.extras[x] = 0
			}
		}
		if o.lost.Load() {
			panic(http.ErrAbortHandler)
		}
		w.WriteHeader(204)
	})
	o.on("GET /tags", "tag:read", func(w http.ResponseWriter, r *http.Request) { oceanPage(w, r, "tags", []any{}) })
	o.on("GET /tags/{name}", "tag:read", func(w http.ResponseWriter, r *http.Request) {
		if !o.tags[r.PathValue("name")] {
			oceanMissing(w)
			return
		}
		oceanJSON(w, 200, map[string]any{"tag": map[string]any{"name": r.PathValue("name")}})
	})
	o.on("POST /tags", "tag:create", func(w http.ResponseWriter, r *http.Request) {
		name, _ := oceanBody(r)["name"].(string)
		if name == "" || o.tags[name] {
			oceanSay(w, 422, "unprocessable_entity", "request payload validation failed")
			return
		}
		o.tags[name] = true
		oceanJSON(w, 201, map[string]any{"tag": map[string]any{"name": name, "resources": map[string]any{"count": 0}}})
	})
	o.on("GET /account/keys", "ssh_key:read", func(w http.ResponseWriter, r *http.Request) { oceanPage(w, r, "ssh_keys", []any{}) })
	o.on("GET /account/keys/{key}", "ssh_key:read", func(w http.ResponseWriter, r *http.Request) {
		for id, k := range o.keys {
			if r.PathValue("key") == strconv.Itoa(id) || r.PathValue("key") == k["fingerprint"] {
				oceanJSON(w, 200, map[string]any{"ssh_key": k})
				return
			}
		}
		oceanMissing(w)
	})
	o.on("POST /account/keys", "ssh_key:create", func(w http.ResponseWriter, r *http.Request) {
		in := oceanBody(r)
		line, _ := in["public_key"].(string)
		public, _, _, _, err := ssh.ParseAuthorizedKey([]byte(line))
		if in["name"] == nil || err != nil {
			oceanSay(w, 422, "unprocessable_entity", "request payload validation failed")
			return
		}
		o.next++
		o.keys[o.next] = map[string]any{"id": o.next, "fingerprint": ssh.FingerprintLegacyMD5(public), "public_key": line, "name": in["name"]}
		oceanJSON(w, 201, map[string]any{"ssh_key": o.keys[o.next]})
	})
	o.on("GET /regions", "regions:read", func(w http.ResponseWriter, r *http.Request) { oceanPage(w, r, "regions", oceanRegions()) })
	o.on("GET /sizes", "sizes:read", func(w http.ResponseWriter, r *http.Request) { oceanPage(w, r, "sizes", oceanSizes()) })
	o.on("GET /images", "image:read", func(w http.ResponseWriter, r *http.Request) {
		all := []any{}
		if r.FormValue("type") == "distribution" {
			for _, x := range [][3]string{
				{"Debian", "13 x64", "debian-13-x64"}, {"Ubuntu", "22.04 (LTS) x64", "ubuntu-22-04-x64"}, {"Ubuntu", "24.04 (LTS) x64", "ubuntu-24-04-x64"},
				{"Ubuntu", "25.10 x64", "ubuntu-25-10-x64"}, {"Fedora", "42 x64", "fedora-42-x64"}, {"Ubuntu", "AI/ML Ready", "gpu-h100x1-base"},
			} {
				all = append(all, map[string]any{"id": 7555620, "name": x[1], "distribution": x[0], "slug": x[2], "public": true, "type": "base", "status": "available", "min_disk_size": 7, "regions": []string{"nyc3", "fra1"}})
			}
		}
		oceanPage(w, r, "images", all)
	})
	return o
}

func oceanIDs(m map[int]*oceanDroplet) func(func(int) bool) {
	return func(yield func(int) bool) {
		for id := range m {
			if !yield(id) {
				return
			}
		}
	}
}

// on answers a path when the token has all of its scopes.
func (o *oceanCopy) on(path, scopes string, do http.HandlerFunc) {
	o.mux.HandleFunc(path, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer dop_v1_good" {
			oceanSay(w, 401, "unauthorized", "Unable to authenticate you.")
			return
		}
		for _, s := range strings.Fields(scopes) {
			if !slices.Contains(o.scopes, s) {
				oceanSay(w, 403, "forbidden", "You do not have access for the attempted action.")
				return
			}
		}
		do(w, r)
	})
}

func (o *oceanCopy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.paths = append(o.paths, r.Method+" "+r.URL.Path)
	if _, pattern := o.mux.Handler(r); pattern == "" {
		oceanMissing(w)
		return
	}
	o.mux.ServeHTTP(w, r)
}

func (o *oceanCopy) droplet(r *http.Request) (int, *oceanDroplet) {
	id, _ := strconv.Atoi(r.PathValue("id"))
	return id, o.droplets[id]
}

func (o *oceanCopy) order(w http.ResponseWriter, r *http.Request) {
	in := oceanBody(r)
	for _, field := range []string{"name", "size", "image"} {
		if s, _ := in[field].(string); s == "" {
			oceanSay(w, 422, "unprocessable_entity", "You specified an invalid "+field+" for Droplet creation.")
			return
		}
	}
	tags, keys := []string{}, []string{}
	for _, x := range in["tags"].([]any) {
		tags = append(tags, x.(string))
	}
	for _, x := range in["ssh_keys"].([]any) {
		n, ok := x.(float64)
		if !ok || o.keys[int(n)] == nil {
			oceanSay(w, 422, "unprocessable_entity", fmt.Sprint(x, " are invalid key identifiers for Droplet creation."))
			return
		}
		keys = append(keys, o.keys[int(n)]["public_key"].(string))
	}
	script, _ := in["user_data"].(string)
	switch {
	case len(tags) > 0 && !slices.Contains(o.scopes, "tag:create"):
		oceanSay(w, 403, "forbidden", "You do not have access for the attempted action.")
	case len(script) > 64<<10:
		oceanSay(w, 422, "unprocessable_entity", "user_data exceeds 64 KiB")
	case o.refuse != nil:
		oceanSay(w, o.refuse.status, o.refuse.id, o.refuse.said)
	default:
		in["keys"] = keys
		o.next++
		o.droplets[o.next] = &oceanDroplet{sent: in, tags: tags}
		for _, tag := range tags {
			o.tags[tag] = true
		}
		oceanJSON(w, 202, map[string]any{"droplet": o.show(o.next), "links": map[string]any{"actions": []any{map[string]any{"id": 7515, "rel": "create", "href": "https://api.digitalocean.com/v2/actions/7515"}}}})
	}
}

// show is a droplet as the API writes it: first new with nothing but a private address, then active.
func (o *oceanCopy) show(id int) map[string]any {
	d := o.droplets[id]
	status, v4 := "new", []any{}
	if d.asked > 1 {
		v4 = append(v4, map[string]any{"ip_address": "10.128.192.124", "netmask": "255.255.0.0", "gateway": nil, "type": "private"})
	}
	if d.asked > 2 {
		status = "active"
		v4 = append(v4, map[string]any{"ip_address": "192.241.165.154", "netmask": "255.255.255.0", "gateway": "192.241.165.1", "type": "public"})
	}
	return map[string]any{"id": id, "name": d.sent["name"], "status": status, "locked": false, "tags": d.tags, "size_slug": d.sent["size"], "networks": map[string]any{"v4": v4, "v6": []any{}}}
}

func (o *oceanCopy) orders(r *http.Request) bool {
	return r.Method == "POST" && r.URL.Path == "/droplets"
}

func (o *oceanCopy) got(t *testing.T, w wish) {
	t.Helper()
	if len(o.droplets) != 1 {
		t.Fatalf("%d servers", len(o.droplets))
	}
	for _, d := range o.droplets {
		s := d.sent
		if s["name"] != w.Name || s["region"] != w.Place || s["size"] != w.Size || s["image"] != "ubuntu-24-04-x64" || s["user_data"] != w.Script {
			t.Errorf("ordered %v", s)
		}
		if !slices.Equal(d.tags, []string{w.Mark}) || !slices.Equal(s["keys"].([]string), []string{w.Key}) {
			t.Errorf("tags %v, keys %v", d.tags, s["keys"])
		}
		if s["public_networking"] == false || s["backups"] == true {
			t.Errorf("ordered %v", s)
		}
	}
}

func (o *oceanCopy) costs() (out []string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	for id := range o.droplets {
		out = append(out, fmt.Sprint("droplet ", id))
	}
	for x := range o.extras {
		out = append(out, x)
	}
	return out
}

func oceanBody(r *http.Request) map[string]any {
	in := map[string]any{}
	if r.Header.Get("Content-Type") == "application/json" {
		_ = json.NewDecoder(r.Body).Decode(&in)
	}
	return in
}

func oceanJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func oceanSay(w http.ResponseWriter, status int, id, said string) {
	oceanJSON(w, status, map[string]any{"id": id, "message": said})
}

func oceanMissing(w http.ResponseWriter) {
	oceanSay(w, 404, "not_found", "The resource you requested could not be found.")
}

// oceanPage cuts a list as the API does: 20 at a time when nobody asks for more, and never more than 200.
func oceanPage(w http.ResponseWriter, r *http.Request, field string, all []any) {
	per, page := 20, 1
	if s := r.FormValue("per_page"); s != "" {
		per, _ = strconv.Atoi(s)
	}
	if s := r.FormValue("page"); s != "" {
		page, _ = strconv.Atoi(s)
	}
	if per < 1 || per > 200 || page < 1 {
		oceanSay(w, 422, "unprocessable_entity", "request payload validation failed")
		return
	}
	from, to := min((page-1)*per, len(all)), min(page*per, len(all))
	pages := map[string]any{}
	if to < len(all) {
		pages["next"] = fmt.Sprintf("https://api.digitalocean.com/v2/%s?page=%d&per_page=%d", field, page+1, per)
	}
	oceanJSON(w, 200, map[string]any{field: all[from:to], "links": map[string]any{"pages": pages}, "meta": map[string]any{"total": len(all)}})
}

func oceanRegions() []any {
	sizes := []string{"s-1vcpu-1gb", "s-1vcpu-512mb-10gb", "s-2vcpu-4gb-amd", "g-2vcpu-8gb", "m-2vcpu-16gb", "s5-2vcpu-4gb-30gb", "gpu-h100x1-80gb"}
	return []any{
		map[string]any{"name": "New York 3", "slug": "nyc3", "features": []string{"metadata"}, "available": true, "sizes": sizes},
		map[string]any{"name": "Frankfurt 1", "slug": "fra1", "features": []string{"metadata"}, "available": true, "sizes": sizes[1:]},
		map[string]any{"name": "Amsterdam 2", "slug": "ams2", "features": []string{}, "available": false, "sizes": sizes},
	}
}

func oceanSizes() (all []any) {
	add := func(slug, about string, cores, memory, disk int, month, hour float64, available bool, diskType string, regions ...string) {
		all = append(all, map[string]any{"slug": slug, "description": about, "vcpus": cores, "memory": memory, "disk": disk, "transfer": 1.0,
			"price_monthly": month, "price_hourly": hour, "available": available, "regions": regions,
			"disk_info": []any{map[string]any{"type": diskType, "size": map[string]any{"amount": disk, "unit": "gib"}}}})
	}
	// More than one page of sizes that cannot be ordered.
	for n := range 200 {
		add(fmt.Sprintf("s-old-%d", n), "Basic", 1, 1024, 25, 1, 0.001, false, "local")
	}
	add("s-1vcpu-1gb", "Basic", 1, 1024, 25, 5.0, 0.00743999984115362, true, "local", "ams2", "fra1", "nyc3")
	add("s-1vcpu-512mb-10gb", "Basic", 1, 512, 10, 4.0, 0.00595, true, "local", "fra1", "nyc3")
	add("s-2vcpu-4gb-amd", "Basic AMD", 2, 4096, 80, 28.0, 0.04167, true, "local", "fra1", "nyc3")
	add("g-2vcpu-8gb", "General Purpose", 2, 8192, 25, 63.0, 0.09375, true, "local", "nyc3")
	add("m-2vcpu-16gb", "Memory-Optimized", 2, 16384, 50, 84.0, 0.125, true, "local", "fra1", "nyc3")
	add("s5-2vcpu-4gb-30gb", "Shared", 2, 4096, 30, 36.0, 0.05192, true, "boot", "nyc3")
	add("gpu-h100x1-80gb", "H100 GPU - 1X", 20, 245760, 720, 2522.0, 3.39, true, "local", "nyc3")
	return all
}

func TestDigitalOcean(t *testing.T) { oceanTrial.run(t) }

func oceanCode(err error) string {
	var told *core.Error
	if errors.As(err, &told) {
		return told.Code
	}
	return fmt.Sprint(err)
}

func TestDigitalOceanOffers(t *testing.T) {
	c, _ := oceanTrial.open(t, oceanTrial.good, nil)
	o, err := c.offers(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	o.tidy()
	got, _ := json.Marshal(o)
	want := `{"currency":"USD","places":[{"id":"fra1","name":"Frankfurt 1","country":"DE"},{"id":"nyc3","name":"New York 3","country":"US"}],"sizes":[` +
		`{"id":"s-1vcpu-1gb","name":"s-1vcpu-1gb","cores":1,"memory":1073741824,"disk":26843545600,"arch":"amd64","own":false,"prices":{"nyc3":{"month":"5.00","hour":"0.00744"}}},` +
		`{"id":"s-2vcpu-4gb-amd","name":"s-2vcpu-4gb-amd","cores":2,"memory":4294967296,"disk":85899345920,"arch":"amd64","own":false,"prices":{"fra1":{"month":"28.00","hour":"0.04167"},"nyc3":{"month":"28.00","hour":"0.04167"}}},` +
		`{"id":"g-2vcpu-8gb","name":"g-2vcpu-8gb","cores":2,"memory":8589934592,"disk":26843545600,"arch":"amd64","own":true,"prices":{"nyc3":{"month":"63.00","hour":"0.09375"}}}],` +
		`"systems":[{"id":"ubuntu-24.04","name":"Ubuntu 24.04"},{"id":"ubuntu-22.04","name":"Ubuntu 22.04"}]}`
	if string(got) != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
}

func TestDigitalOceanRights(t *testing.T) {
	for _, scope := range []string{"droplet:create", "droplet:delete", "droplet:read", "tag:create", "tag:read", "ssh_key:create", "ssh_key:read"} {
		c, r := oceanTrial.open(t, oceanTrial.good, nil)
		o := r.(*oceanCopy)
		o.scopes = slices.DeleteFunc(slices.Clone(oceanScopes), func(s string) bool { return s == scope })
		if code := oceanCode(c.check(t.Context())); code != "key_rights" {
			t.Errorf("check without %s: %s", scope, code)
		}
	}
	// A token that may not make tags is stopped before anything costs money.
	c, r := oceanTrial.open(t, oceanTrial.good, nil)
	w := oceanTrial.wish(t, c)
	r.(*oceanCopy).scopes = slices.DeleteFunc(slices.Clone(oceanScopes), func(s string) bool { return s == "tag:create" })
	if _, err := c.create(t.Context(), w); oceanCode(err) != "key_rights" || len(r.costs()) > 0 {
		t.Errorf("%v, and there is %v", err, r.costs())
	}
}

func TestDigitalOceanRefusals(t *testing.T) {
	for _, x := range []struct {
		no   oceanNo
		code string
	}{
		{oceanNo{403, "forbidden", "You have reached your droplet limit."}, "account_limit"},
		{oceanNo{422, "unprocessable_entity", "Creating this/these droplet(s) will exceed your droplet limit."}, "account_limit"},
		{oceanNo{422, "unprocessable_entity", "Size is not available in this region."}, "sold_out"},
		{oceanNo{422, "unprocessable_entity", "Due to high demand and capacity restrictions we have temporarily disabled this size in this region"}, "sold_out"},
		{oceanNo{403, "forbidden", "You do not have access for the attempted action."}, "key_rights"},
		{oceanNo{422, "unprocessable_entity", "The image you specified is not available in the selected region."}, "company_refused"},
		{oceanNo{429, "too_many_requests", "API rate limit exceeded."}, "company_away"},
	} {
		c, r := oceanTrial.open(t, oceanTrial.good, nil)
		o, w := r.(*oceanCopy), oceanTrial.wish(t, c)
		o.refuse = &x.no
		_, err := c.create(t.Context(), w)
		if code := oceanCode(err); code != x.code || refused(err).Said != x.no.said {
			t.Errorf("%s: %s, want %s", x.no.said, code, x.code)
		}
		// The tag and the SSH key of the first try are there already; the next one goes on with them.
		o.refuse = nil
		if _, err := c.create(t.Context(), w); err != nil || len(o.droplets) != 1 || len(o.keys) != 1 {
			t.Errorf("the next try: %v, %d servers, %d keys", err, len(o.droplets), len(o.keys))
		}
	}
}

func TestDigitalOceanFind(t *testing.T) {
	c, r := oceanTrial.open(t, oceanTrial.good, nil)
	o := r.(*oceanCopy)
	for n := range 450 {
		tags := []string{"gocker-a"}
		if n%150 == 149 {
			tags = []string{"web", "gocker-b"}
		}
		o.droplets[1000+n] = &oceanDroplet{sent: map[string]any{}, tags: tags}
	}
	for _, o.blind = range []bool{false, true} {
		for mark, want := range map[string]int{"gocker-a": 447, "gocker-b": 3, "gocker": 0} {
			if all, err := c.find(t.Context(), mark); err != nil || len(all) != want {
				t.Errorf("%s: %d %v, want %d", mark, len(all), err, want)
			}
		}
	}
}

// What people made or attached there by hand stays, and nothing even asks for it.
func TestDigitalOceanKeepsWhatPeopleAdded(t *testing.T) {
	c, r := oceanTrial.open(t, oceanTrial.good, nil)
	o := r.(*oceanCopy)
	m, err := c.create(t.Context(), oceanTrial.wish(t, c))
	if err != nil {
		t.Fatal(err)
	}
	id, _ := strconv.Atoi(m.ID)
	o.extras = map[string]int{"volume ba49449a": id, "snapshot 61486916": 0, "volume snapshot edb0478d": 0, "reserved ip 45.55.96.47": id}
	o.paths = nil
	if err := c.remove(t.Context(), m.ID); err != nil {
		t.Fatal(err)
	}
	left := r.costs()
	slices.Sort(left)
	if want := []string{"reserved ip 45.55.96.47", "snapshot 61486916", "volume ba49449a", "volume snapshot edb0478d"}; !slices.Equal(left, want) {
		t.Errorf("left %v, want %v", left, want)
	}
	for _, p := range o.paths {
		if !strings.HasSuffix(p, " /droplets/"+m.ID) {
			t.Errorf("asked %s", p)
		}
	}
}

func TestDigitalOceanRemovesAgain(t *testing.T) {
	c, r := oceanTrial.open(t, oceanTrial.good, nil)
	o := r.(*oceanCopy)
	m, err := c.create(t.Context(), oceanTrial.wish(t, c))
	if err != nil {
		t.Fatal(err)
	}
	// Somebody takes a snapshot at that moment, and then the answer to the deletion gets lost.
	o.busy = 2
	o.lost.Store(true)
	if err := c.remove(t.Context(), m.ID); oceanCode(err) != "company_away" {
		t.Fatalf("%v", err)
	}
	o.lost.Store(false)
	for range 2 { // the second time there is nothing left to delete
		if err := c.remove(t.Context(), m.ID); err != nil || len(r.costs()) > 0 {
			t.Errorf("%v, still costs money: %v", err, r.costs())
		}
	}
	if err := c.remove(t.Context(), ""); err == nil {
		t.Error("it deletes without a server")
	}
}
