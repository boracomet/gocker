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
	"fmt"
	"maps"
	"net/http"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/boracomet/gocker/internal/core"
)

const googleProject = "tokyo-rain-123"

var googleKeys = sync.OnceValue(func() (out [2]*rsa.PrivateKey) {
	for i := range out {
		out[i], _ = rsa.GenerateKey(rand.Reader, 2048)
	}
	return out
})

// googleFile is a key file as "Create new key" downloads it.
func googleFile(k *rsa.PrivateKey) key {
	der, _ := x509.MarshalPKCS8PrivateKey(k)
	raw, _ := json.Marshal(map[string]string{
		"type": "service_account", "project_id": googleProject, "private_key_id": "abcdef1234567890",
		"private_key":  string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})),
		"client_email": "panel@tokyo-rain-123.iam.gserviceaccount.com", "client_id": "123", "auth_uri": "https://accounts.google.com/o/oauth2/auth", "token_uri": "https://accounts.google.com/o/oauth2/token",
	})
	return key{"key": string(raw)}
}

func googleTrial(change func(*googleCopy)) trial {
	return trial{kind: googleCloud, good: googleFile(googleKeys()[0]), wrong: googleFile(googleKeys()[1]), serve: func(t *testing.T) replica {
		c := newGoogleCopy()
		if change != nil {
			change(c)
		}
		return c
	}}
}

func TestGoogle(t *testing.T) { googleTrial(nil).run(t) }

// googleCopy answers like oauth2, compute, cloudbilling and cloudresourcemanager.googleapis.com, from the discovery
// documents, the error catalogue of Compute Engine and the pages about service accounts and the Billing Catalog API.
type googleCopy struct {
	mu        sync.Mutex
	instances map[string]*copyInstance // by zone/name
	disks     map[string]string        // zone/name → the instance that uses it
	firewalls map[string]copyFirewall
	ops       map[string]*copyOp
	n         int

	full     []string        // zones that are sold out
	opError  string          // every new server fails with this
	leaves   bool            // a server that fails leaves its disk
	refuse   map[string]bool // reasons that are given for every request to compute: "SERVICE_DISABLED"
	quota    bool
	noRights bool
	noCRM    bool
	noNet    bool
	clock    bool
	noIP     bool // the price of an address is only in the list of Networking
	inserts  int
	told     func() // called for every change that is accepted
	deaf     bool   // questions about a change are refused, as when too many were asked
	silent   string // the warning in place of the servers of us-central1-a, or "nothing at all"
}

func newGoogleCopy() *googleCopy {
	return &googleCopy{instances: map[string]*copyInstance{}, disks: map[string]string{}, firewalls: map[string]copyFirewall{}, ops: map[string]*copyOp{}, refuse: map[string]bool{}}
}

type copyFirewall struct {
	Name, Description, Network, Direction string
	SourceRanges, TargetTags              []string
	Allowed                               []struct {
		IPProtocol string
		Ports      []string
	}
}

type copyInstance struct {
	Name, MachineType string
	Labels            map[string]string
	Tags              struct{ Items []string }
	Disks             []struct {
		Boot, AutoDelete bool
		InitializeParams struct {
			DiskName, DiskSizeGb, DiskType, SourceImage string
			ProvisionedIops, ProvisionedThroughput      string
			Labels                                      map[string]string
		}
	}
	NetworkInterfaces []struct {
		Network, NicType string
		AccessConfigs    []struct{ Type, Name string }
	}
	Metadata struct{ Items []struct{ Key, Value string } }

	zone  string
	asked int
}

type copyOp struct {
	zone, code, message string
	asked               int
	end                 func()
}

var (
	copyName  = regexp.MustCompile(`^[a-z]([-a-z0-9]{0,61}[a-z0-9])?$`)
	copyLabel = regexp.MustCompile(`^[a-z0-9_-]{0,63}$`)
)

var copyZones = [][2]string{{"europe-west10-a", "europe-west10"}, {"us-central1-a", "us-central1"}, {"us-central1-b", "us-central1"}, {"us-central1-c", "us-central1"}, {"us-moon1-a", "us-moon1"}}

type copyType struct {
	name   string
	cpus   int
	mb     int
	shared bool
	arch   string
	zones  []string
	state  string
}

var copyTypes = []copyType{
	{"e2-micro", 2, 1024, true, "X86_64", []string{"us-central1-a", "us-central1-b", "europe-west10-a", "us-moon1-a"}, ""},
	{"e2-small", 2, 2048, true, "X86_64", []string{"us-central1-a", "us-central1-b", "us-central1-c", "europe-west10-a"}, ""},
	{"e2-standard-2", 2, 8192, false, "X86_64", []string{"us-central1-a", "us-central1-b"}, ""},
	{"e2-highcpu-2", 2, 2048, false, "X86_64", []string{"us-central1-a"}, "OBSOLETE"},
	{"n4-highmem-2", 2, 16384, false, "X86_64", []string{"us-central1-a"}, ""},
	{"n4a-standard-1", 1, 4096, false, "ARM64", []string{"us-central1-b"}, ""},
	{"n1-standard-1", 1, 3840, false, "X86_64", []string{"us-central1-a"}, ""},
	{"g2-standard-4", 4, 16384, false, "X86_64", []string{"us-central1-a"}, ""},
}

type copySKU struct {
	text, unit, usage string
	regions           []string
	tiers             []float64
}

// The prices are those of the public price pages: e2-small costs 0.016752855 an hour in Iowa, e2-micro 0.008376428.
var copySKUs = []copySKU{
	{"E2 Instance Core running in Americas", "h", "OnDemand", []string{"us-central1", "us-east1", "us-west1"}, []float64{0.02181159}},
	{"E2 Instance Ram running in Americas", "GiBy.h", "OnDemand", []string{"us-central1", "us-east1", "us-west1"}, []float64{0.00292353}},
	{"Spot Preemptible E2 Instance Core running in Americas", "h", "Preemptible", []string{"us-central1"}, []float64{0.006}},
	{"E2 Custom Instance Core running in Americas", "h", "OnDemand", []string{"us-central1"}, []float64{0.0229}},
	{"Commitment v1: E2 Cpu in Americas for 1 Year", "h", "Commit1Yr", []string{"us-central1"}, []float64{0.013}},
	{"E2 Instance Core running in Berlin", "h", "OnDemand", []string{"europe-west10"}, []float64{0.03}},
	{"E2 Instance Ram running in Berlin", "GiBy.h", "OnDemand", []string{"europe-west10"}, []float64{0.0041}},
	{"N4 Instance Core running in Americas", "h", "OnDemand", []string{"us-central1"}, []float64{0.03119}},
	{"N4 Instance Ram running in Americas", "GiBy.h", "OnDemand", []string{"us-central1"}, []float64{0.00354}},
	{"N4A Instance Core running in Americas", "h", "OnDemand", []string{"us-central1"}, []float64{0.02646}},
	{"N4A Instance Ram running in Americas", "GiBy.h", "OnDemand", []string{"us-central1"}, []float64{0.00301}},
	{"Balanced PD Capacity", "GiBy.mo", "OnDemand", []string{"us-central1", "us-east1", "us-west1"}, []float64{0.1}},
	{"Balanced PD Capacity in Berlin", "GiBy.mo", "OnDemand", []string{"europe-west10"}, []float64{0.12}},
	{"Regional Balanced PD Capacity", "GiBy.mo", "OnDemand", []string{"us-central1"}, []float64{0.2}},
	{"Hyperdisk Balanced Capacity in Iowa", "GiBy.h", "OnDemand", []string{"us-central1"}, []float64{0.000109589}},
	{"External IP Charge on a Spot Preemptible VM", "h", "OnDemand", []string{"global"}, []float64{0.0025}},
	{"External IP Charge on a Standard VM", "h", "OnDemand", []string{"global"}, []float64{0, 0.005}},
}

func (c *googleCopy) orders(r *http.Request) bool {
	return r.Method == "POST" && strings.HasPrefix(r.URL.Path, "/compute/") && strings.HasSuffix(r.URL.Path, "/instances")
}

func (c *googleCopy) costs() (out []string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for id := range c.instances {
		out = append(out, "server "+id, "address of "+id)
	}
	for id := range c.disks {
		out = append(out, "disk "+id)
	}
	return out
}

func (c *googleCopy) got(t *testing.T, w wish) {
	t.Helper()
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.instances) != 1 || len(c.firewalls) != 1 {
		t.Fatalf("%d servers, %d firewall rules", len(c.instances), len(c.firewalls))
	}
	for id, i := range c.instances {
		if i.Name != w.Name || path.Base(i.MachineType) != w.Size || !strings.HasPrefix(id, w.Place+"-") || i.Labels["gocker"] != w.Mark {
			t.Errorf("server %s: %+v", id, i)
		}
		if want := "ubuntu-" + strings.ReplaceAll(strings.TrimPrefix(w.System, "ubuntu-"), ".", ""); !strings.Contains(i.Disks[0].InitializeParams.SourceImage, "/ubuntu-os-cloud/global/images/family/"+want) || !i.Disks[0].AutoDelete {
			t.Errorf("disk %+v", i.Disks[0])
		}
		meta := map[string]string{}
		for _, m := range i.Metadata.Items {
			meta[m.Key] = m.Value
		}
		if meta["ssh-keys"] != "root:"+w.Key || meta["enable-oslogin"] != "FALSE" {
			t.Errorf("metadata %q", meta)
		}
		if got := scriptInside(t, meta["startup-script"]); got != w.Script {
			t.Errorf("script %q, want %q", got, w.Script)
		}
		for _, f := range c.firewalls {
			if !slices.Equal(f.TargetTags, i.Tags.Items) || !slices.Equal(f.SourceRanges, []string{"0.0.0.0/0"}) || len(f.Allowed) != 1 || f.Allowed[0].IPProtocol != "tcp" || !slices.Equal(f.Allowed[0].Ports, []string{"22", "80", "443"}) {
				t.Errorf("firewall %+v for tags %v", f, i.Tags.Items)
			}
		}
	}
}

func scriptInside(t *testing.T, start string) string {
	t.Helper()
	_, rest, _ := strings.Cut(start, "<<'end'\n")
	packed, _, ok := strings.Cut(rest, "\nend\n")
	raw, err := base64.StdEncoding.DecodeString(packed)
	if !ok || err != nil {
		t.Fatalf("no script in %q: %v", start, err)
	}
	return string(raw)
}

func (c *googleCopy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if r.URL.Path == "/token" {
		c.enter(w, r)
		return
	}
	if r.Header.Get("Authorization") != "Bearer ya29.good" {
		copyNo(w, 401, "authError", "UNAUTHENTICATED", "Request had invalid authentication credentials. Expected OAuth 2 access token, login cookie or other valid authentication credential.", "")
		return
	}
	p, isCompute := strings.CutPrefix(r.URL.Path, "/compute/v1/projects/")
	switch {
	case isCompute:
		for reason := range c.refuse {
			copyNo(w, 403, "accessNotConfigured", "PERMISSION_DENIED", "Compute Engine API has not been used in project 123 before or it is disabled.", reason)
			return
		}
		project, rest, _ := strings.Cut(p, "/")
		if project != googleProject {
			if rest == "global/images" && r.Method == "GET" {
				c.images(w, r, project)
				return
			}
			copyNo(w, 403, "forbidden", "PERMISSION_DENIED", "Required permission for 'projects/"+project+"'", "")
			return
		}
		c.compute(w, r, "/"+rest)
	case strings.HasPrefix(r.URL.Path, "/v1/services/") && strings.HasSuffix(r.URL.Path, "/skus") && r.Method == "GET":
		c.skus(w, r, path.Base(path.Dir(r.URL.Path)))
	case r.URL.Path == "/v3/projects/"+googleProject+":testIamPermissions" && r.Method == "POST":
		var in struct{ Permissions []string }
		if !copyBody(w, r, &in) {
			return
		}
		if c.noCRM {
			copyNo(w, 403, "accessNotConfigured", "PERMISSION_DENIED", "Cloud Resource Manager API has not been used in project 123 before or it is disabled.", "SERVICE_DISABLED")
			return
		}
		if c.noRights {
			in.Permissions = in.Permissions[:1]
		}
		copyYes(w, map[string]any{"permissions": in.Permissions})
	default:
		http.Error(w, "<!DOCTYPE html><title>Error 404 (Not Found)!!1</title>", 404)
	}
}

func (c *googleCopy) enter(w http.ResponseWriter, r *http.Request) {
	no := func(code, why string) {
		w.WriteHeader(400)
		json.NewEncoder(w).Encode(map[string]string{"error": code, "error_description": why})
	}
	if r.Method != "POST" || r.Header.Get("Content-Type") != "application/x-www-form-urlencoded" || r.PostFormValue("grant_type") != "urn:ietf:params:oauth:grant-type:jwt-bearer" {
		no("unsupported_grant_type", "Invalid grant_type: "+r.PostFormValue("grant_type"))
		return
	}
	p := strings.Split(r.PostFormValue("assertion"), ".")
	if len(p) != 3 {
		no("invalid_grant", "Invalid JWT")
		return
	}
	var head struct{ Alg, Typ, Kid string }
	var claim struct {
		Iss, Scope, Aud string
		Iat, Exp        int64
	}
	a, _ := base64.RawURLEncoding.DecodeString(p[0])
	b, _ := base64.RawURLEncoding.DecodeString(p[1])
	sig, err := base64.RawURLEncoding.DecodeString(p[2])
	sum := sha256.Sum256([]byte(p[0] + "." + p[1]))
	now := time.Now().Unix()
	switch {
	case err != nil || json.Unmarshal(a, &head) != nil || json.Unmarshal(b, &claim) != nil || head.Alg != "RS256" || head.Typ != "JWT":
		no("invalid_grant", "Invalid JWT")
	case rsa.VerifyPKCS1v15(&googleKeys()[0].PublicKey, crypto.SHA256, sum[:], sig) != nil:
		no("invalid_grant", "Invalid JWT Signature.")
	case c.clock || claim.Iat > now+60 || claim.Exp < now || claim.Exp-claim.Iat > 3600:
		no("invalid_grant", "Invalid JWT: Token must be a short-lived token (60 minutes) and in a reasonable timeframe. Check your iat and exp values in the JWT claim.")
	case claim.Aud != "https://oauth2.googleapis.com/token" || claim.Iss != "panel@tokyo-rain-123.iam.gserviceaccount.com":
		no("invalid_grant", "Invalid JWT")
	case claim.Scope != "https://www.googleapis.com/auth/cloud-platform": // the only one that all three services take
		no("invalid_scope", "Invalid OAuth scope or ID token audience provided.")
	default:
		copyYes(w, map[string]any{"access_token": "ya29.good", "scope": claim.Scope, "token_type": "Bearer", "expires_in": 3599})
	}
}

func (c *googleCopy) compute(w http.ResponseWriter, r *http.Request, p string) {
	at := strings.Split(strings.Trim(p, "/"), "/")
	last := at[len(at)-1]
	missing := func(what string) { copyNo(w, 404, "notFound", "", "The resource '"+what+"' was not found", "") }
	route := r.Method + " " + p
	if len(at) >= 3 && at[0] == "zones" {
		if !slices.ContainsFunc(copyZones, func(z [2]string) bool { return z[0] == at[1] }) {
			copyNo(w, 400, "invalid", "", "Invalid value for field 'zone': '"+at[1]+"'. Unknown zone.", "")
			return
		}
		route = r.Method + " zone " + strings.Join(at[2:min(3, len(at))], "") + map[bool]string{true: "/x"}[len(at) == 4]
	} else if len(at) == 3 && at[0] == "global" {
		route = r.Method + " global " + at[1] + "/x"
	}
	switch route {
	case "GET /":
		copyYes(w, map[string]any{"kind": "compute#project", "name": googleProject})
	case "GET global networks/x":
		if c.noNet || last != "default" {
			missing("projects/" + googleProject + "/global/networks/" + last)
			return
		}
		copyYes(w, map[string]any{"name": "default", "autoCreateSubnetworks": true})
	case "GET /zones":
		var items []any
		for _, z := range copyZones {
			items = append(items, map[string]any{"name": z[0], "status": "UP", "region": "https://www.googleapis.com/compute/v1/projects/" + googleProject + "/regions/" + z[1]})
		}
		items = append(items, map[string]any{"name": "us-east1-b", "status": "DOWN", "region": "https://www.googleapis.com/compute/v1/projects/" + googleProject + "/regions/us-east1"})
		copyPage(w, r, items, 4, func(p []any) any { return p })
	case "GET /aggregated/machineTypes":
		want, ok := copyFilter(w, r, `name eq "`)
		if !ok {
			return
		}
		var items []any
		for _, t := range copyTypes {
			for _, z := range t.zones {
				if want(t.name) {
					items = append(items, map[string]any{"name": t.name, "zone": z, "guestCpus": t.cpus, "memoryMb": t.mb, "isSharedCpu": t.shared, "architecture": t.arch})
					if t.state != "" {
						items[len(items)-1].(map[string]any)["deprecated"] = map[string]string{"state": t.state}
					}
				}
			}
		}
		copyPage(w, r, items, 5, copyScopes("machineTypes"))
	case "GET /aggregated/instances":
		filter, ok := strings.CutPrefix(r.FormValue("filter"), "labels.gocker = ")
		mark, err := strconv.Unquote(filter)
		if !ok || err != nil {
			copyNo(w, 400, "invalid", "", "Invalid value for field 'filter'", "")
			return
		}
		var items []any
		for _, id := range slices.Sorted(maps.Keys(c.instances)) {
			if i := c.instances[id]; i.Labels["gocker"] == mark && (c.silent == "" || i.zone != "us-central1-a") {
				items = append(items, i.shown())
			}
		}
		copyPage(w, r, items, 1, func(page []any) any {
			out := copyScopes("instances")(page).(map[string]map[string]any)
			if c.silent == "nothing at all" {
				return map[string]any{}
			}
			if c.silent != "" {
				out["zones/us-central1-a"] = map[string]any{"warning": map[string]string{"code": c.silent}}
			}
			return out
		})
	case "POST /global/firewalls":
		var f copyFirewall
		if !copyBody(w, r, &f) {
			return
		}
		if !copyName.MatchString(f.Name) || f.Network != "global/networks/default" || c.noNet || len(f.Allowed) == 0 || slices.ContainsFunc(f.TargetTags, func(s string) bool { return !copyName.MatchString(s) }) {
			copyNo(w, 400, "invalid", "", "Invalid value for field 'resource'", "")
			return
		}
		if _, ok := c.firewalls[f.Name]; ok {
			copyNo(w, 409, "alreadyExists", "", "The resource 'projects/"+googleProject+"/global/firewalls/"+f.Name+"' already exists", "")
			return
		}
		c.start(w, "", "", func() { c.firewalls[f.Name] = f })
	case "DELETE global firewalls/x":
		if _, ok := c.firewalls[last]; !ok {
			missing(last)
			return
		}
		c.start(w, "", "", func() { delete(c.firewalls, last) })
	case "POST zone instances":
		c.insert(w, r, at[1])
	case "GET zone instances/x":
		i := c.instances[at[1]+"/"+last]
		if i == nil {
			missing(last)
			return
		}
		i.asked++
		copyYes(w, i.shown())
	case "DELETE zone instances/x":
		id := at[1] + "/" + last
		if c.instances[id] == nil {
			missing(last)
			return
		}
		c.start(w, at[1], "", func() {
			for d, user := range c.disks {
				if user == id && c.instances[id].Disks[0].AutoDelete {
					delete(c.disks, d)
				}
			}
			delete(c.instances, id)
		})
	case "DELETE zone disks/x":
		user, ok := c.disks[at[1]+"/"+last]
		if !ok {
			missing(last)
			return
		}
		if user != "" {
			copyNo(w, 400, "resourceInUseByAnotherResource", "", "The disk resource '"+last+"' is already being used by '"+user+"'", "")
			return
		}
		c.start(w, at[1], "", func() { delete(c.disks, at[1]+"/"+last) })
	case "GET global operations/x", "GET zone operations/x":
		op := c.ops[last]
		if op == nil || (at[0] == "zones") != (op.zone != "") {
			missing(last)
			return
		}
		if c.deaf {
			copyNo(w, 403, "rateLimitExceeded", "", "Quota exceeded for quota metric 'Operation read requests'", "")
			return
		}
		op.asked++
		if op.asked == 3 && op.end != nil {
			op.end()
		}
		copyYes(w, op.shown(last))
	default:
		http.Error(w, "<!DOCTYPE html><title>Error 404 (Not Found)!!1</title>", 404)
	}
}

func (c *googleCopy) insert(w http.ResponseWriter, r *http.Request, zone string) {
	c.inserts++
	var i copyInstance
	if !copyBody(w, r, &i) {
		return
	}
	wrong := func(field string) { copyNo(w, 400, "invalid", "", "Invalid value for field 'resource."+field+"'", "") }
	size := path.Base(i.MachineType)
	n := slices.IndexFunc(copyTypes, func(t copyType) bool { return t.name == size && slices.Contains(t.zones, zone) })
	if n < 0 || i.MachineType != "zones/"+zone+"/machineTypes/"+size {
		wrong("machineType")
		return
	}
	if !copyName.MatchString(i.Name) || len(i.Disks) != 1 || len(i.NetworkInterfaces) != 1 {
		wrong("name")
		return
	}
	for k, v := range i.Labels {
		if !copyName.MatchString(k) || !copyLabel.MatchString(v) {
			wrong("labels")
			return
		}
	}
	d, card := i.Disks[0].InitializeParams, i.NetworkInterfaces[0]
	kind, nic := "pd-balanced", ""
	if strings.HasPrefix(size, "n4") {
		kind, nic = "hyperdisk-balanced", "GVNIC"
		if d.ProvisionedIops != "3000" || d.ProvisionedThroughput != "140" {
			wrong("disks[0]: more speed than its price includes")
			return
		}
	}
	arm := copyTypes[n].arch == "ARM64"
	if gigs, _ := strconv.Atoi(d.DiskSizeGb); gigs < 10 || !i.Disks[0].Boot || !copyName.MatchString(d.DiskName) || d.DiskType != "zones/"+zone+"/diskTypes/"+kind || !copyImage(d.SourceImage, arm) {
		wrong("disks[0].initializeParams")
		return
	}
	if card.NicType != nic || card.Network != "global/networks/default" || len(card.AccessConfigs) != 1 || card.AccessConfigs[0].Type != "ONE_TO_ONE_NAT" {
		wrong("networkInterfaces[0]")
		return
	}
	for _, m := range i.Metadata.Items {
		if m.Key == "" || len(m.Value) > 262144 {
			wrong("metadata")
			return
		}
	}
	id, disk := zone+"/"+i.Name, zone+"/"+d.DiskName
	if c.instances[id] != nil {
		copyNo(w, 409, "alreadyExists", "", "The resource 'projects/"+googleProject+"/zones/"+zone+"/instances/"+i.Name+"' already exists", "")
		return
	}
	if c.quota {
		copyNo(w, 403, "quotaExceeded", "", "Quota 'CPUS' exceeded. Limit: 8.0 in region us-central1.", "")
		return
	}
	fails := c.opError
	if slices.Contains(c.full, zone) {
		fails = "ZONE_RESOURCE_POOL_EXHAUSTED"
	}
	if fails != "" {
		if c.leaves {
			c.disks[disk] = ""
		}
		c.start(w, zone, fails, nil)
		return
	}
	i.zone = zone
	c.instances[id], c.disks[disk] = &i, id
	c.start(w, zone, "", nil)
}

func copyImage(image string, arm bool) bool {
	family, ok := strings.CutPrefix(image, "projects/ubuntu-os-cloud/global/images/family/")
	if !ok {
		family, ok = strings.CutPrefix(image, "projects/debian-cloud/global/images/family/")
	}
	return ok && slices.ContainsFunc(copyFamilies, func(f [3]string) bool { return f[1] == family && (f[2] == "ARM64") == arm })
}

var copyFamilies = [][3]string{
	{"ubuntu-os-cloud", "ubuntu-2204-lts", "X86_64"}, {"ubuntu-os-cloud", "ubuntu-2204-lts-arm64", "ARM64"},
	{"ubuntu-os-cloud", "ubuntu-2404-lts-amd64", "X86_64"}, {"ubuntu-os-cloud", "ubuntu-2404-lts-arm64", "ARM64"},
	{"ubuntu-os-cloud", "ubuntu-2604-lts-amd64", "X86_64"}, {"ubuntu-os-cloud", "ubuntu-2604-lts-arm64", "ARM64"},
	{"ubuntu-os-cloud", "ubuntu-minimal-2404-lts-amd64", "X86_64"}, {"ubuntu-os-cloud", "ubuntu-2004-lts", "X86_64"},
	{"debian-cloud", "debian-11", "X86_64"}, {"debian-cloud", "debian-11-arm64", "ARM64"},
	{"debian-cloud", "debian-12", "X86_64"}, {"debian-cloud", "debian-12-arm64", "ARM64"},
	{"debian-cloud", "debian-13", "X86_64"}, {"debian-cloud", "debian-13-arm64", "ARM64"},
}

func (c *googleCopy) images(w http.ResponseWriter, r *http.Request, project string) {
	want, ok := copyFilter(w, r, `family eq "`)
	if !ok {
		return
	}
	var items []any
	for _, f := range copyFamilies {
		if f[0] == project && want(f[1]) {
			items = append(items, map[string]any{"name": f[1] + "-v20251201", "family": f[1], "architecture": f[2], "status": "READY", "deprecated": map[string]string{"state": "DEPRECATED"}},
				map[string]any{"name": f[1] + "-v20261201", "family": f[1], "architecture": f[2], "status": "READY"})
		}
	}
	copyPage(w, r, items, 5, func(p []any) any { return p })
}

func (c *googleCopy) skus(w http.ResponseWriter, r *http.Request, service string) {
	if service != "6F81-5844-456A" && service != "E505-1604-58F8" {
		copyNo(w, 404, "notFound", "NOT_FOUND", "Requested entity was not found.", "")
		return
	}
	var items []any
	for _, s := range copySKUs {
		if in := strings.HasPrefix(s.text, "External IP"); in && c.noIP != (service == "E505-1604-58F8") || !in && service == "E505-1604-58F8" {
			continue
		}
		var tiers []any
		for n, p := range s.tiers {
			tiers = append(tiers, map[string]any{"startUsageAmount": n, "unitPrice": map[string]any{"currencyCode": "USD", "units": "0", "nanos": int(p*1e9 + 0.5)}})
		}
		items = append(items, map[string]any{"description": s.text, "serviceRegions": s.regions, "category": map[string]string{"serviceDisplayName": "Compute Engine", "usageType": s.usage},
			"pricingInfo": []any{map[string]any{"pricingExpression": map[string]any{"usageUnit": s.unit, "displayQuantity": 1, "tieredRates": tiers}, "currencyConversionRate": 1}}})
	}
	size, _ := strconv.Atoi(r.FormValue("pageSize"))
	copyPageAs(w, r, "skus", items, max(size, 4), func(p []any) any { return p })
}

// start answers with an operation, as every change does. What it does happens later.
func (c *googleCopy) start(w http.ResponseWriter, zone, code string, end func()) {
	if c.told != nil {
		c.told()
	}
	c.n++
	name := fmt.Sprintf("operation-%d", c.n)
	c.ops[name] = &copyOp{zone: zone, code: code, message: "It failed with " + code, end: end}
	copyYes(w, c.ops[name].shown(name))
}

func (o *copyOp) shown(name string) any {
	out := map[string]any{"kind": "compute#operation", "id": "123456789", "name": name, "status": []string{"PENDING", "RUNNING", "RUNNING", "DONE"}[min(o.asked, 3)]}
	if o.zone != "" {
		out["zone"] = "https://www.googleapis.com/compute/v1/projects/" + googleProject + "/zones/" + o.zone
	}
	if o.asked >= 3 && o.code != "" {
		out["error"] = map[string]any{"errors": []any{map[string]string{"code": o.code, "message": o.message}}}
		out["httpErrorStatusCode"], out["httpErrorMessage"] = 503, "SERVICE UNAVAILABLE"
	}
	return out
}

func (i *copyInstance) shown() any {
	nat := map[string]string{"type": "ONE_TO_ONE_NAT", "name": "External NAT"}
	if i.asked > 0 {
		nat["natIP"] = "203.0.113.7"
	}
	return map[string]any{"name": i.Name, "zone": "https://www.googleapis.com/compute/v1/projects/" + googleProject + "/zones/" + i.zone, "labels": i.Labels,
		"status":            []string{"PROVISIONING", "PROVISIONING", "STAGING", "RUNNING"}[min(i.asked, 3)],
		"networkInterfaces": []any{map[string]any{"networkIP": "10.128.0.2", "accessConfigs": []any{nat}}}}
}

func copyYes(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json; charset=UTF-8")
	json.NewEncoder(w).Encode(v)
}

func copyNo(w http.ResponseWriter, status int, reason, word, said, detail string) {
	e := map[string]any{"code": status, "message": said, "errors": []any{map[string]string{"message": said, "domain": "global", "reason": reason}}}
	if word != "" {
		e["status"] = word
	}
	if detail != "" {
		e["details"] = []any{map[string]any{"@type": "type.googleapis.com/google.rpc.ErrorInfo", "reason": detail, "domain": "googleapis.com", "metadata": map[string]string{"consumer": "projects/123", "service": "compute.googleapis.com"}}}
	}
	w.Header().Set("Content-Type", "application/json; charset=UTF-8")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(map[string]any{"error": e})
}

func copyBody(w http.ResponseWriter, r *http.Request, into any) bool {
	d := json.NewDecoder(r.Body)
	d.DisallowUnknownFields()
	if err := d.Decode(into); err != nil {
		copyNo(w, 400, "badRequest", "INVALID_ARGUMENT", "Invalid JSON payload received. "+err.Error(), "")
		return false
	}
	return true
}

// copyFilter knows the form with a regular expression, which has to match the whole field.
func copyFilter(w http.ResponseWriter, r *http.Request, start string) (func(string) bool, bool) {
	rest, ok := strings.CutPrefix(r.FormValue("filter"), start)
	x, err := regexp.Compile("^(?:" + strings.TrimSuffix(rest, `"`) + ")$")
	if !ok || err != nil || !strings.HasSuffix(rest, `"`) {
		copyNo(w, 400, "invalid", "", "Invalid value for field 'filter': '"+r.FormValue("filter")+"'.", "")
		return nil, false
	}
	return x.MatchString, true
}

func copyPage(w http.ResponseWriter, r *http.Request, items []any, size int, shape func([]any) any) {
	copyPageAs(w, r, "items", items, size, shape)
}

func copyPageAs(w http.ResponseWriter, r *http.Request, field string, items []any, size int, shape func([]any) any) {
	from, _ := strconv.Atoi(strings.TrimPrefix(r.FormValue("pageToken"), "page-"))
	to := min(from+size, len(items))
	out := map[string]any{field: shape(items[from:to])}
	if all, ok := out[field].(map[string]any); ok && len(all) == 0 {
		out["unreachables"] = []string{"zones/us-central1-a"}
	}
	if to < len(items) {
		out["nextPageToken"] = fmt.Sprintf("page-%d", to)
	}
	copyYes(w, out)
}

// copyScopes puts a page of an aggregated list into its zones. Empty ones are named too, with a warning.
func copyScopes(field string) func([]any) any {
	return func(page []any) any {
		out := map[string]map[string]any{}
		for _, z := range copyZones {
			out["zones/"+z[0]] = map[string]any{"warning": map[string]string{"code": "NO_RESULTS_ON_PAGE", "message": "There are no results for scope 'zones/" + z[0] + "' on this page."}}
		}
		for _, item := range page {
			zone := "zones/" + path.Base(item.(map[string]any)["zone"].(string))
			list, _ := out[zone][field].([]any)
			out[zone] = map[string]any{field: append(list, item)}
		}
		return out
	}
}

func TestGoogleOffers(t *testing.T) {
	for _, elsewhere := range []bool{false, true} {
		c, _ := googleTrial(func(c *googleCopy) { c.noIP = elsewhere }).open(t, googleFile(googleKeys()[0]), nil)
		o, err := c.offers(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		o.tidy()
		got := map[string]string{}
		for _, s := range o.Sizes {
			for at, p := range s.Prices {
				got[s.Name+" "+at] = p.Month + " " + p.Hour
			}
			if s.Disk != 40*gb || s.Own != !strings.HasSuffix(s.Name, "micro") && !strings.HasSuffix(s.Name, "small") {
				t.Errorf("%+v", s)
			}
		}
		// Each is server × 730 + 3.65 for the address + the disk, 4.00 a month in Iowa, 3.20 for the newer kind.
		want := map[string]string{
			"e2-micro us-central1":       "13.76 0.01886",
			"e2-small us-central1":       "19.88 0.02723",
			"e2-standard-2 us-central1":  "56.57 0.07749",
			"n4-highmem-2 us-central1":   "93.73 0.12840",
			"n4a-standard-1 us-central1": "34.95 0.04788",
			"e2-micro europe-west10":     "16.92 0.02318",
			"e2-small europe-west10":     "25.39 0.03478",
		}
		if !maps.Equal(got, want) {
			t.Errorf("prices %v, want %v", got, want)
		}
		if len(o.Places) != 2 || o.Places[0] != (Place{"europe-west10", "Berlin", "DE"}) || o.Places[1] != (Place{"us-central1", "Iowa", "US"}) {
			t.Errorf("places %+v", o.Places)
		}
		var systems []string
		for _, s := range o.Systems {
			systems = append(systems, s.ID)
		}
		if !slices.Equal(systems, []string{"ubuntu-26.04", "ubuntu-24.04", "ubuntu-22.04", "debian-13", "debian-12"}) {
			t.Errorf("systems %v", systems)
		}
	}
}

// googleOpen gives a company, its copy and an order for the cheapest server in Iowa.
func googleOpen(t *testing.T, change func(*googleCopy)) (company, *googleCopy, wish) {
	t.Helper()
	c, r := googleTrial(change).open(t, googleFile(googleKeys()[0]), nil)
	w := ordered
	w.Place, w.Size, w.System = "us-central1", "e2-small", "ubuntu-24.04"
	return c, r.(*googleCopy), w
}

func googleCode(err error) string {
	var told *core.Error
	if errors.As(err, &told) {
		return told.Code
	}
	return fmt.Sprint(err)
}

func TestGoogleOneZoneSoldOut(t *testing.T) {
	c, r, w := googleOpen(t, func(r *googleCopy) { r.full, r.leaves = []string{"us-central1-a"}, true })
	m, err := c.create(t.Context(), w)
	if err != nil || !strings.HasPrefix(m.ID, "us-central1-b/") {
		t.Fatalf("%+v %v", m, err)
	}
	r.got(t, w)
	if len(r.costs()) != 3 {
		t.Errorf("costs %v", r.costs())
	}
}

func TestGoogleSaysNo(t *testing.T) {
	for _, x := range []struct {
		code   string
		tries  int
		change func(*googleCopy)
	}{
		{"sold_out", 3, func(r *googleCopy) { r.full = []string{"us-central1-a", "us-central1-b", "us-central1-c"} }},
		{"account_limit", 1, func(r *googleCopy) { r.quota = true }},
		{"account_limit", 1, func(r *googleCopy) { r.opError = "QUOTA_EXCEEDED" }},
		{"company_refused", 1, func(r *googleCopy) { r.opError = "SOMETHING_ELSE" }},
	} {
		c, r, w := googleOpen(t, func(r *googleCopy) { r.leaves = true; x.change(r) })
		m, err := c.create(t.Context(), w)
		if googleCode(err) != x.code || r.inserts != x.tries {
			t.Errorf("%s: %+v %v after %d tries", x.code, m, err, r.inserts)
		}
		if len(r.costs()) > 0 || len(r.firewalls) > 0 {
			t.Errorf("%s leaves %v and %v", x.code, r.costs(), r.firewalls)
		}
	}
}

func TestGoogleCheck(t *testing.T) {
	for code, change := range map[string]func(*googleCopy){
		"<nil>":           nil,
		"key_rights":      func(r *googleCopy) { r.noRights = true },
		"api_off":         func(r *googleCopy) { r.refuse["SERVICE_DISABLED"] = true },
		"account_payment": func(r *googleCopy) { r.refuse["BILLING_DISABLED"] = true },
		"no_network":      func(r *googleCopy) { r.noNet = true },
		"wrong_clock":     func(r *googleCopy) { r.clock = true },
		"api_off ":        func(r *googleCopy) { r.noCRM = true }, // whether the rights are enough is not known then
	} {
		code = strings.TrimSpace(code)
		c, r, _ := googleOpen(t, change)
		err := c.check(t.Context())
		if googleCode(err) != code || len(r.costs()) > 0 {
			t.Errorf("want %s, got %v", code, err)
		}
		if code == "api_off" && err != nil && !strings.Contains(err.Error(), "compute.googleapis.com") {
			t.Errorf("it does not say where: %v", err)
		}
	}
	for _, text := range []string{"", "{", `{"type":"authorized_user"}`, `{"type":"service_account","project_id":"a/../b","client_email":"x"}`, strings.Replace(googleFile(googleKeys()[0])["key"], "BEGIN", "BEGUN", 1)} {
		if _, err := openGoogle(key{"key": text}, googleBase, client()); googleCode(err) != "bad_key" {
			t.Errorf("%.40q: %v", text, err)
		}
	}
}

func TestGoogleAddresses(t *testing.T) {
	c, err := openGoogle(googleFile(googleKeys()[0]), googleBase, client())
	if err != nil {
		t.Fatal(err)
	}
	g := c.(*google)
	for got, want := range map[string]string{g.login: "https://oauth2.googleapis.com/token", g.compute.base: "https://compute.googleapis.com", g.billing.base: "https://cloudbilling.googleapis.com", g.rights.base: "https://cloudresourcemanager.googleapis.com"} {
		if got != want {
			t.Errorf("%s, want %s", got, want)
		}
	}
}

// Somebody else's server can have the same name, now or after ours is gone.
func TestGoogleSameName(t *testing.T) {
	c, r, w := googleOpen(t, nil)
	r.instances["us-central1-a/shop-1"] = &copyInstance{Name: "shop-1", zone: "us-central1-a"}
	r.disks["us-central1-a/shop-1"] = "us-central1-a/shop-1"
	if m, err := c.create(t.Context(), w); err == nil {
		t.Fatalf("it took a server that is not ours: %+v", m)
	}
	id := googleID("us-central1-a", w.Name, w.Mark)
	if _, err := c.look(t.Context(), id); !errors.Is(err, errGone) {
		t.Errorf("look: %v", err)
	}
	if err := c.remove(t.Context(), id); err != nil {
		t.Error(err)
	}
	if len(r.instances) != 1 || len(r.disks) != 1 || len(r.firewalls) != 0 {
		t.Errorf("left: %v %v", r.costs(), r.firewalls)
	}
}

func TestGoogleTwice(t *testing.T) {
	c, r, w := googleOpen(t, nil)
	a, err := c.create(t.Context(), w)
	if err != nil {
		t.Fatal(err)
	}
	b, err := c.create(t.Context(), w)
	if err != nil || a.ID != b.ID || len(r.instances) != 1 {
		t.Errorf("%+v %+v %v: %v", a, b, err, r.costs())
	}
	// Several pages: the list gives one server at a time.
	w2 := w
	w2.Name = "shop-2"
	if _, err := c.create(t.Context(), w2); err != nil {
		t.Fatal(err)
	}
	if all, err := c.find(t.Context(), w.Mark); err != nil || len(all) != 2 {
		t.Errorf("%+v %v", all, err)
	}
}

// The first zone was sold out, and has servers again when the order is repeated.
func TestGoogleTwiceOtherZone(t *testing.T) {
	c, r, w := googleOpen(t, func(r *googleCopy) { r.full = []string{"us-central1-a"} })
	a, err := c.create(t.Context(), w)
	if err != nil {
		t.Fatal(err)
	}
	r.full = nil
	if b, err := c.create(t.Context(), w); err != nil || a.ID != b.ID || len(r.instances) != 1 {
		t.Errorf("%+v %+v %v: %v", a, b, err, r.costs())
	}
}

// Google leaves out the servers of a zone and only says so in a warning. Nobody may take that for "there is none".
func TestGoogleZoneNotListed(t *testing.T) {
	c, r, w := googleOpen(t, nil)
	if _, err := c.create(t.Context(), w); err != nil {
		t.Fatal(err)
	}
	for _, r.silent = range []string{"UNREACHABLE", "LIST_OVERHEAD_QUOTA_EXCEED", "nothing at all"} {
		if all, err := c.find(t.Context(), w.Mark); googleCode(err) != "company_away" {
			t.Errorf("%s: %+v %v", r.silent, all, err)
		}
	}
}

// The name is taken, and nobody can say right now by whom. The server may be ours, so it stays.
func TestGoogleTakenByWhom(t *testing.T) {
	asked := 0
	c, r := googleTrial(nil).open(t, googleFile(googleKeys()[0]), func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
			if q.Method == "GET" && strings.Contains(q.URL.Path, "/instances/") {
				if asked++; asked <= 3 { // before the order, one for each zone
					copyNo(w, 404, "notFound", "", "The resource was not found", "")
					return
				} else if asked == 4 {
					http.Error(w, "", 503)
					return
				}
			}
			next.ServeHTTP(w, q)
		})
	})
	w := ordered
	w.Place, w.Size, w.System = "us-central1", "e2-small", "ubuntu-24.04"
	copied := r.(*googleCopy)
	copied.instances["us-central1-a/shop-1"] = &copyInstance{Name: "shop-1", zone: "us-central1-a", Labels: map[string]string{"gocker": w.Mark}}
	if m, err := c.create(t.Context(), w); googleCode(err) != "company_away" || len(copied.instances) != 1 {
		t.Errorf("%+v %v: %v", m, err, copied.costs())
	}
}

// The server is gone, and removing it stopped before the disk and the firewall rule.
func TestGoogleRest(t *testing.T) {
	c, r, w := googleOpen(t, nil)
	m, err := c.create(t.Context(), w)
	if err != nil {
		t.Fatal(err)
	}
	clear(r.instances)
	for d := range r.disks {
		r.disks[d] = ""
	}
	if err := c.remove(t.Context(), m.ID); err != nil || len(r.costs()) > 0 || len(r.firewalls) > 0 {
		t.Errorf("%v: %v %v", err, r.costs(), r.firewalls)
	}
}

func TestGoogleArm(t *testing.T) {
	c, r, w := googleOpen(t, nil)
	w.Size, w.System, w.Name = "n4a-standard-1", "debian-13", "1-shop"
	if _, err := c.create(t.Context(), w); err != nil {
		t.Fatal(err)
	}
	i := r.instances["us-central1-b/s-1-shop"]
	if i == nil || !strings.HasSuffix(i.Disks[0].InitializeParams.SourceImage, "/debian-13-arm64") {
		t.Errorf("%+v", i)
	}
}

// Google runs the script at every start. It has to do its work only once.
func TestGoogleStart(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("needs sh")
	}
	dir := t.TempDir()
	script := "#!/bin/sh\n# 'end' \"$HOME\" `x` \\ ğ\nend\necho x >> '" + dir + "/ran'" // no line end at the end
	start := googleStart(script)
	if got := scriptInside(t, start); got != script {
		t.Errorf("%q", got)
	}
	// The two lines about SSH must not touch the machine that runs this test.
	var lines []string
	for _, l := range strings.Split(start, "\n") {
		if !strings.HasPrefix(l, "sed ") && !strings.HasPrefix(l, "systemctl ") {
			lines = append(lines, l)
		}
	}
	// The first value counts for sshd, also before the files its settings include.
	if len(lines) != strings.Count(start, "\n")-1 || !strings.Contains(start, "sed -i '1i PermitRootLogin prohibit-password' /etc/ssh/sshd_config\n") {
		t.Fatalf("SSH is not opened for root:\n%s", start)
	}
	test := strings.Replace(strings.Join(lines, "\n"), "/var/lib/gocker-first-start", dir+"/first", 1)
	for range 2 {
		if out, err := exec.Command("sh", "-c", test).CombinedOutput(); err != nil {
			t.Fatalf("%v %s", err, out)
		}
	}
	if ran, _ := os.ReadFile(filepath.Join(dir, "ran")); string(ran) != "x\n" {
		t.Errorf("it ran %q", ran)
	}
	if kept, _ := os.ReadFile(filepath.Join(dir, "first")); string(kept) != script {
		t.Errorf("it arrived as %q", kept)
	}
}

// Google took the order, and then does not say how it went. That is no "no": the server may be there.
func TestGoogleNotKnown(t *testing.T) {
	c, r, w := googleOpen(t, nil)
	first := 0
	r.told = func() { // the firewall rule goes through, the server does not
		if first++; first == 2 {
			r.deaf = true
		}
	}
	if m, err := c.create(t.Context(), w); googleCode(err) != "company_away" || refused(err).Status != 0 {
		t.Fatalf("%+v %v", m, err)
	}
	if err := c.remove(t.Context(), googleID("us-central1-a", w.Name, w.Mark)); err == nil {
		t.Error("it says that a server is gone and does not know it")
	}
	r.deaf = false
	all, err := c.find(t.Context(), w.Mark)
	if err != nil || len(all) != 1 || r.inserts != 1 {
		t.Fatalf("%+v %v after %d orders", all, err, r.inserts)
	}
	if err := c.remove(t.Context(), all[0].ID); err != nil || len(r.costs()) > 0 || len(r.firewalls) > 0 {
		t.Errorf("%v: %v %v", err, r.costs(), r.firewalls)
	}
}
