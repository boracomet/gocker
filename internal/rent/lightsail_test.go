package rent

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/boracomet/gocker/internal/core"
)

// The copy is built from https://docs.aws.amazon.com/lightsail/2016-11-28/api-reference/ (field names, errors, the
// sample of GetInstances) and the samples of https://docs.aws.amazon.com/cli/latest/reference/lightsail/.

type lsTag struct {
	Key   string `json:"key"`
	Value string `json:"value,omitempty"`
}

type lsPort struct {
	FromPort  int      `json:"fromPort"`
	ToPort    int      `json:"toPort"`
	Protocol  string   `json:"protocol"`
	Cidrs     []string `json:"cidrs"`
	Ipv6Cidrs []string `json:"ipv6Cidrs"`
}

type lsDisk struct {
	Name         string  `json:"name,omitempty"`
	Arn          string  `json:"arn,omitempty"`
	AttachedTo   string  `json:"attachedTo,omitempty"`
	IsAttached   bool    `json:"isAttached"`
	IsSystemDisk bool    `json:"isSystemDisk"`
	State        string  `json:"state,omitempty"`
	Tags         []lsTag `json:"tags,omitempty"`
}

type lsServer struct {
	name, arn, bundle, blueprint, zone, userData, ipType string
	tags                                                 []lsTag
	ports                                                []lsPort
	asked                                                int // how often somebody looked: it runs from the third time on
	going                                                int // how often somebody looked since it was deleted: then it is gone
}

type lsRegion struct {
	servers     []*lsServer
	disks       []*lsDisk
	addresses   map[string]string // static IP to server
	snapshots   map[string]string // name to the ARN of its server
	busy        bool              // the next look at the disks still shows those that were deleted
	diskCopies  map[string]string // name to the ARN of its disk
	ops         map[string]string // ID to how it ends
	bundles     []map[string]any
	blueprints  []map[string]any
	off, denied bool
}

type lsCopy struct {
	mu      sync.Mutex
	regions map[string]*lsRegion
	n       int
	full    map[string]bool // zones without room
	refuse  map[string][2]string
	fails   string // how the next CreateInstances ends later on
	calls   []string
}

const lsID, lsSecret = "AKIAIOSFODNN7EXAMPLE", "wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY"

func lsBundle(id, kind string, price float64, cores int, ram float64, disk int, change ...any) map[string]any {
	b := map[string]any{"price": price, "cpuCount": cores, "diskSizeInGb": disk, "bundleId": id, "instanceType": kind, "isActive": true, "name": strings.ToUpper(kind[:1]) + kind[1:],
		"power": 500, "ramSizeInGb": ram, "transferPerMonthInGb": 2048, "supportedPlatforms": []string{"LINUX_UNIX"}, "publicIpv4AddressCount": 1}
	for i := 0; i < len(change); i += 2 {
		b[change[i].(string)] = change[i+1]
	}
	return b
}

func lsImage(id, name, version string, change ...any) map[string]any {
	b := map[string]any{"blueprintId": id, "name": name, "group": id, "type": "os", "isActive": true, "minPower": 0, "version": version, "versionCode": "1", "platform": "LINUX_UNIX"}
	for i := 0; i < len(change); i += 2 {
		b[change[i].(string)] = change[i+1]
	}
	return b
}

func newLightsail(*testing.T) replica {
	c := &lsCopy{regions: map[string]*lsRegion{}, full: map[string]bool{}, refuse: map[string][2]string{}}
	for _, r := range []string{"us-east-1", "eu-central-1", "ap-southeast-2", "ap-southeast-5"} {
		c.regions[r] = &lsRegion{addresses: map[string]string{}, snapshots: map[string]string{}, diskCopies: map[string]string{}, ops: map[string]string{},
			bundles: []map[string]any{
				lsBundle("nano_3_0", "nano", 5, 2, 0.5, 20),
				lsBundle("nano_ipv6_3_0", "nano", 3.5, 2, 0.5, 20, "publicIpv4AddressCount", 0),
				lsBundle("micro_ipv6_3_0", "micro", 5, 2, 1, 40, "publicIpv4AddressCount", 0),
				lsBundle("micro_3_0", "micro", 7, 2, 1, 40),
				lsBundle("small_2_0", "small", 10, 1, 2, 60, "isActive", false),
				lsBundle("small_3_0", "small", 12, 2, 2, 60),
				lsBundle("large_win_3_0", "large", 70, 2, 8, 160, "supportedPlatforms", []string{"WINDOWS"}),
			},
			blueprints: []map[string]any{
				lsImage("wordpress", "WordPress", "6.5.3-0", "type", "app"),
				lsImage("windows_server_2022", "Windows Server 2022", "2024.05.15", "platform", "WINDOWS"),
				lsImage("amazon_linux_2023", "Amazon Linux 2023", "2023.4"),
				lsImage("ubuntu_20_04", "Ubuntu", "20.04 LTS"),
				lsImage("ubuntu_22_04", "Ubuntu", "22.04 LTS"),
				lsImage("ubuntu_24_04", "Ubuntu", "24.04 LTS"),
				lsImage("debian_11", "Debian", "11.4", "isActive", false),
				lsImage("debian_12", "Debian", "12.5"),
			}}
	}
	// The same size has another ID and another price here.
	c.regions["ap-southeast-2"].bundles[3] = lsBundle("micro_3_2", "micro", 7.5, 2, 1, 40)
	c.regions["ap-southeast-5"].off = true // an opt-in region nobody switched on
	return c
}

func (c *lsCopy) orders(r *http.Request) bool {
	return r.Header.Get("X-Amz-Target") == "Lightsail_20161128.CreateInstances"
}

func (c *lsCopy) costs() (out []string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for at, r := range c.regions {
		for _, s := range r.servers {
			out = append(out, at+" server "+s.name)
		}
		for _, d := range r.disks {
			out = append(out, at+" disk "+d.Name)
		}
		for a, to := range r.addresses {
			if to == "" { // free as long as it is attached
				out = append(out, at+" address "+a)
			}
		}
		for s := range r.snapshots {
			out = append(out, at+" snapshot "+s)
		}
		for s := range r.diskCopies {
			out = append(out, at+" disk snapshot "+s)
		}
	}
	slices.Sort(out)
	return out
}

func (c *lsCopy) server(region, name string) *lsServer {
	for _, s := range c.regions[region].servers {
		if s.name == name {
			return s
		}
	}
	return nil
}

func (c *lsCopy) got(t *testing.T, w wish) {
	t.Helper()
	c.mu.Lock()
	defer c.mu.Unlock()
	s := c.server(w.Place, w.Name)
	if s == nil {
		t.Fatalf("no server %s at %s", w.Name, w.Place)
	}
	if !slices.Equal(s.tags, []lsTag{{"gocker", w.Place + "/" + w.Name + "/" + w.Mark}}) || s.blueprint != "ubuntu_24_04" || s.bundle != "micro_3_0" && s.bundle != "micro_3_2" || s.ipType != "dualstack" {
		t.Errorf("%+v", s)
	}
	var parts []string
	for _, p := range regexp.MustCompile(`echo (\S+) \| base64 -d`).FindAllStringSubmatch(s.userData, -1) {
		raw, err := base64.StdEncoding.DecodeString(p[1])
		if err != nil {
			t.Fatal(err)
		}
		parts = append(parts, string(raw))
	}
	if !slices.Equal(parts, []string{"\n" + w.Key + "\n", w.Script}) {
		t.Errorf("the first start gets %q", parts)
	}
}

// verify checks a signature step by step as
// https://docs.aws.amazon.com/IAM/latest/UserGuide/reference_sigv-create-signed-request.html says, from the headers that
// the request itself names. It returns the region.
func lsVerify(r *http.Request, body []byte, service string) (region, code string) {
	m := regexp.MustCompile(`^AWS4-HMAC-SHA256 Credential=([^/]+)/(\d{8})/([a-z0-9-]+)/([a-z]+)/aws4_request, SignedHeaders=([a-z0-9;-]+), Signature=([0-9a-f]{64})$`).FindStringSubmatch(r.Header.Get("Authorization"))
	if m == nil {
		return "", "IncompleteSignature"
	}
	if m[1] != lsID {
		return m[3], "UnrecognizedClientException"
	}
	at := r.Header.Get("X-Amz-Date")
	if m[4] != service || !strings.HasPrefix(at, m[2]) {
		return m[3], "InvalidSignatureException"
	}
	text := r.Method + "\n" + r.URL.Path + "\n" + r.URL.RawQuery + "\n"
	names := strings.Split(m[5], ";")
	if !slices.IsSorted(names) || !slices.Contains(names, "host") {
		return m[3], "InvalidSignatureException"
	}
	for k := range r.Header {
		if k = strings.ToLower(k); strings.HasPrefix(k, "x-amz-") && !slices.Contains(names, k) {
			return m[3], "InvalidSignatureException"
		}
	}
	for _, n := range names {
		v := r.Header.Get(n)
		if n == "host" {
			v = r.Host
		}
		text += n + ":" + v + "\n"
	}
	text += "\n" + m[5] + "\n" + fmt.Sprintf("%x", sha256.Sum256(body))
	mac := func(k []byte, s string) []byte { h := hmac.New(sha256.New, k); h.Write([]byte(s)); return h.Sum(nil) }
	k := mac(mac(mac(mac([]byte("AWS4"+lsSecret), m[2]), m[3]), m[4]), "aws4_request")
	if fmt.Sprintf("%x", mac(k, "AWS4-HMAC-SHA256\n"+at+"\n"+m[2]+"/"+m[3]+"/"+m[4]+"/aws4_request\n"+fmt.Sprintf("%x", sha256.Sum256([]byte(text))))) != m[6] {
		return m[3], "InvalidSignatureException"
	}
	return m[3], ""
}

func (c *lsCopy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	c.mu.Lock()
	defer c.mu.Unlock()
	body, _ := io.ReadAll(r.Body)
	answer := func(status int, v any) {
		w.Header().Set("Content-Type", "application/x-amz-json-1.1")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(v)
	}
	no := func(status int, code, said string) {
		answer(status, map[string]string{"__type": "com.amazonaws.lightsail#" + code, "message": said})
	}
	region, code := lsVerify(r, body, "lightsail")
	at := c.regions[region]
	switch {
	case code == "UnrecognizedClientException", code == "" && at != nil && at.off:
		no(403, "UnrecognizedClientException", "The security token included in the request is invalid.")
		return
	case code != "":
		no(403, code, "The request signature we calculated does not match the signature you provided for "+lsID+" and "+lsSecret)
		return
	}
	action, ok := strings.CutPrefix(r.Header.Get("X-Amz-Target"), "Lightsail_20161128.")
	if !ok || r.Method != "POST" || r.URL.Path != "/" || r.Header.Get("Content-Type") != "application/x-amz-json-1.1" {
		no(404, "UnknownOperationException", "")
		return
	}
	c.calls = append(c.calls, region+" "+action)
	if at.denied {
		no(400, "AccessDeniedException", "User is not authorized to perform: lightsail:"+action)
		return
	}
	if e, ok := c.refuse[action]; ok {
		no(400, e[0], e[1])
		return
	}
	var in struct {
		IncludeAvailabilityZones            bool
		PageToken, InstanceName             string
		AvailabilityZone, BlueprintId       string
		BundleId, UserData, IpAddressType   string
		InstanceNames                       []string
		Tags                                []lsTag
		OperationId, ResourceName, DiskName string
		StaticIpName, InstanceSnapshotName  string
		DiskSnapshotName                    string
		ForceDeleteAddOns                   bool
		PortInfo                            *lsPort
	}
	d := json.NewDecoder(bytes.NewReader(body))
	d.DisallowUnknownFields()
	if err := d.Decode(&in); err != nil {
		no(400, "InvalidInputException", err.Error())
		return
	}
	page := func(name string, all []any, size int) {
		from, _ := strconv.Atoi(strings.TrimPrefix(in.PageToken, "page-"))
		to := min(from+size, len(all))
		out := map[string]any{name: append([]any{}, all[from:to]...)}
		if to < len(all) {
			out["nextPageToken"] = "page-" + strconv.Itoa(to)
		}
		answer(200, out)
	}
	started := func(kind, name, end string) map[string]any {
		c.n++
		id := "a1b2c3d4-5678-90ab-cdef-" + strconv.Itoa(c.n)
		at.ops[id] = end
		return map[string]any{"id": id, "resourceName": name, "operationType": kind, "isTerminal": false, "status": "Started", "createdAt": 1569447986.061, "location": map[string]string{"regionName": region}}
	}
	done := func(name string) { answer(200, map[string]any{"operations": []any{started(action, name, "")}}) }
	missing := func(name string) {
		no(400, "NotFoundException", "The resource does not exist in your account: "+name)
	}
	switch action {
	case "GetRegions":
		var list []any
		for _, n := range []string{"us-east-1", "eu-central-1", "ap-southeast-2", "ap-southeast-5"} {
			zones := []any{}
			if in.IncludeAvailabilityZones {
				zones = append(zones, map[string]string{"zoneName": n + "a", "state": "available"}, map[string]string{"zoneName": n + "b", "state": "available"})
			}
			list = append(list, map[string]any{"name": n, "continentCode": "NA", "displayName": map[string]string{"us-east-1": "Virginia", "eu-central-1": "Frankfurt", "ap-southeast-2": "Sydney", "ap-southeast-5": "Malaysia"}[n],
				"description": "This region is recommended to serve users nearby", "availabilityZones": zones, "relationalDatabaseAvailabilityZones": []any{}})
		}
		answer(200, map[string]any{"regions": list})
	case "GetBundles":
		page("bundles", lsAny(at.bundles), 3)
	case "GetBlueprints":
		page("blueprints", lsAny(at.blueprints), 3)
	case "GetInstances":
		var list []any
		for _, s := range at.servers {
			list = append(list, at.show(s, region))
		}
		page("instances", list, 1)
	case "GetInstance":
		s := c.server(region, in.InstanceName)
		if s == nil {
			missing(in.InstanceName)
			return
		}
		s.asked++
		if s.going > 0 {
			if s.going++; s.going > 3 {
				at.end(s)
				missing(s.name)
				return
			}
		}
		answer(200, map[string]any{"instance": at.show(s, region)})
	case "CreateInstances":
		is := func(list []map[string]any, key, id string) bool {
			return slices.ContainsFunc(list, func(b map[string]any) bool { return b[key] == id && b["isActive"] == true })
		}
		if len(in.InstanceNames) != 1 || !strings.HasPrefix(in.AvailabilityZone, region) || !is(at.bundles, "bundleId", in.BundleId) || !is(at.blueprints, "blueprintId", in.BlueprintId) || len(in.UserData) > 16<<10 {
			no(400, "InvalidInputException", "The input is not valid")
			return
		}
		name := in.InstanceNames[0]
		if !regexp.MustCompile(`^\w[\w\-]*\w$`).MatchString(name) || c.server(region, name) != nil {
			no(400, "InvalidInputException", "Some names are already in use: "+name)
			return
		}
		if c.full[in.AvailabilityZone] {
			no(400, "OperationFailureException", "InsufficientInstanceCapacity: There is not enough capacity to fulfill your instance request.")
			return
		}
		if c.fails == "" {
			c.n++
			all, all6 := []string{"0.0.0.0/0"}, []string{"::/0"}
			at.servers = append(at.servers, &lsServer{name: name, arn: fmt.Sprintf("arn:aws:lightsail:%s:111122223333:Instance/%d", region, c.n), bundle: in.BundleId, blueprint: in.BlueprintId,
				zone: in.AvailabilityZone, userData: in.UserData, ipType: in.IpAddressType, tags: in.Tags, ports: []lsPort{{22, 22, "tcp", all, all6}, {80, 80, "tcp", all, all6}}})
		}
		answer(200, map[string]any{"operations": []any{started("CreateInstance", name, c.fails)}})
	case "GetOperation":
		end, ok := at.ops[in.OperationId]
		if !ok {
			missing(in.OperationId)
			return
		}
		op := map[string]any{"id": in.OperationId, "isTerminal": true, "status": "Succeeded"}
		if end != "" {
			op["status"], op["errorCode"], op["errorDetails"] = "Failed", end, "There is not enough capacity to fulfill your instance request."
		}
		answer(200, map[string]any{"operation": op})
	case "OpenInstancePublicPorts":
		s := c.server(region, in.InstanceName)
		if s == nil {
			missing(in.InstanceName)
			return
		}
		if s.asked < 3 {
			no(400, "OperationFailureException", "The instance is not running")
			return
		}
		s.ports = append(s.ports, *in.PortInfo)
		answer(200, map[string]any{"operation": started(action, s.name, "")})
	case "TagResource":
		if s := c.server(region, in.ResourceName); s != nil {
			s.tags = append(s.tags, in.Tags...)
			done(s.name)
			return
		}
		for _, d := range at.disks {
			if d.Name == in.ResourceName {
				d.Tags = append(d.Tags, in.Tags...)
				done(d.Name)
				return
			}
		}
		missing(in.ResourceName)
	case "GetStaticIps":
		var list []any
		for a, to := range at.addresses {
			list = append(list, map[string]any{"name": a, "attachedTo": to, "isAttached": to != "", "ipAddress": "192.0.2.9", "resourceType": "StaticIp"})
		}
		page("staticIps", list, 100)
	case "ReleaseStaticIp":
		if _, ok := at.addresses[in.StaticIpName]; !ok {
			missing(in.StaticIpName)
			return
		}
		delete(at.addresses, in.StaticIpName)
		done(in.StaticIpName)
	case "GetInstanceSnapshots":
		var list []any
		for n, from := range at.snapshots {
			list = append(list, map[string]any{"name": n, "fromInstanceArn": from, "state": "available"})
		}
		page("instanceSnapshots", list, 100)
	case "DeleteInstanceSnapshot":
		if _, ok := at.snapshots[in.InstanceSnapshotName]; !ok {
			missing(in.InstanceSnapshotName)
			return
		}
		delete(at.snapshots, in.InstanceSnapshotName)
		done(in.InstanceSnapshotName)
	case "GetDiskSnapshots":
		var list []any
		for n, from := range at.diskCopies {
			list = append(list, map[string]any{"name": n, "fromDiskArn": from, "state": "completed"})
		}
		page("diskSnapshots", list, 100)
	case "DeleteDiskSnapshot":
		if _, ok := at.diskCopies[in.DiskSnapshotName]; !ok {
			missing(in.DiskSnapshotName)
			return
		}
		delete(at.diskCopies, in.DiskSnapshotName)
		done(in.DiskSnapshotName)
	case "GetDisks":
		if in.PageToken == "" {
			if !at.busy {
				at.disks = slices.DeleteFunc(at.disks, func(d *lsDisk) bool { return d.State == "deleting" })
			}
			at.busy = false
		}
		page("disks", lsAny(at.disks), 1)
	case "DeleteDisk":
		n := slices.IndexFunc(at.disks, func(d *lsDisk) bool { return d.Name == in.DiskName })
		switch {
		case n < 0:
			missing(in.DiskName)
		case at.disks[n].State != "available":
			no(400, "OperationFailureException", "The disk is attached")
		default:
			at.disks[n].State, at.busy = "deleting", true // "may remain in the deleting state for several minutes"
			done(in.DiskName)
		}
	case "DeleteInstance":
		s := c.server(region, in.InstanceName)
		if s == nil {
			missing(in.InstanceName)
			return
		}
		s.going = 1
		done(in.InstanceName)
	default:
		no(404, "UnknownOperationException", action)
	}
}

// end takes a server away. What was attached stays, and costs money from now on.
func (r *lsRegion) end(s *lsServer) {
	r.servers = slices.DeleteFunc(r.servers, func(x *lsServer) bool { return x == s })
	for _, d := range r.disks {
		if d.AttachedTo == s.name {
			d.AttachedTo, d.IsAttached, d.State = "", false, "available"
		}
	}
	for a, to := range r.addresses {
		if to == s.name {
			r.addresses[a] = ""
		}
	}
}

func lsAny[T any](in []T) []any {
	var out []any
	for _, x := range in {
		out = append(out, x)
	}
	return out
}

func (r *lsRegion) show(s *lsServer, region string) map[string]any {
	disks := []any{lsDisk{AttachedTo: s.name, IsSystemDisk: true}}
	for _, d := range r.disks {
		if d.AttachedTo == s.name {
			disks = append(disks, lsDisk{AttachedTo: s.name, IsAttached: true}) // the samples show no name here
		}
	}
	out := map[string]any{"name": s.name, "arn": s.arn, "tags": s.tags, "blueprintId": s.blueprint, "bundleId": s.bundle, "username": "ubuntu", "sshKeyName": "LightsailDefaultKeyPair",
		"location": map[string]string{"availabilityZone": s.zone, "regionName": region}, "hardware": map[string]any{"cpuCount": 2, "ramSizeInGb": 1.0, "disks": disks},
		"networking": map[string]any{"ports": s.ports}, "state": map[string]any{"code": 0, "name": "pending"}}
	if s.going > 0 {
		out["state"] = map[string]any{"code": 32, "name": "shutting-down"}
	} else if s.asked >= 3 {
		out["state"], out["publicIpAddress"] = map[string]any{"code": 16, "name": "running"}, "192.0.2.4"
	}
	return out
}

var lightsailTrial = trial{
	kind:  lightsailKind,
	good:  key{"id": lsID, "secret": lsSecret},
	wrong: key{"id": "AKIAI44QH8DHBEXAMPLE", "secret": "je7MtGbClwBF/2Zp9Utk/h3yCo8nvbEXAMPLEKEY"},
	serve: newLightsail,
}

func lightsailOpened(t *testing.T) (company, *lsCopy) {
	c, r := lightsailTrial.open(t, lightsailTrial.good, nil)
	return c, r.(*lsCopy)
}

func lightsailRuns(t *testing.T, c company, id string) machine {
	t.Helper()
	for range 20 {
		if m, err := c.look(t.Context(), id); err != nil {
			t.Fatal(err)
		} else if m.Running {
			return m
		}
	}
	t.Fatal("it never runs")
	return machine{}
}

func told(err error) string {
	var e *core.Error
	errors.As(err, &e)
	if e == nil {
		return fmt.Sprint(err)
	}
	return e.Code
}

func TestLightsail(t *testing.T) { lightsailTrial.run(t) }

// The example with content-type, host and x-amz-date that Amazon published for years in its General Reference: a
// signature that was not computed by anything here.
func TestLightsailSignature(t *testing.T) {
	r, _ := http.NewRequest("GET", "https://iam.amazonaws.com/?Action=ListUsers&Version=2010-05-08", nil)
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded; charset=utf-8")
	lightsailSign(r, nil, "AKIDEXAMPLE", "wJalrXUtnFEMI/K7MDENG+bPxRfiCYEXAMPLEKEY", "us-east-1", "iam", time.Date(2015, 8, 30, 12, 36, 0, 0, time.UTC))
	if got := r.Header.Get("Authorization"); got != "AWS4-HMAC-SHA256 Credential=AKIDEXAMPLE/20150830/us-east-1/iam/aws4_request, SignedHeaders=content-type;host;x-amz-date, Signature=5d672d79c15b13162d9279b0855cfba6789a8edb4c82c400e06b5924a6f2b5d7" {
		t.Error(got)
	}
}

func TestLightsailOffers(t *testing.T) {
	c, r := lightsailOpened(t)
	o, err := c.offers(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	o.tidy()
	var places, sizes, systems []string
	for _, p := range o.Places {
		places = append(places, p.Country+" "+p.Name)
	}
	for _, s := range o.Sizes {
		sizes = append(sizes, fmt.Sprint(s.Name, s.Cores, s.Memory>>20, s.Disk>>30, " ", s.Prices["us-east-1"].Month, " ", s.Prices["ap-southeast-2"].Month))
	}
	for _, s := range o.Systems {
		systems = append(systems, s.ID)
	}
	if got := fmt.Sprint(places, sizes, systems, o.Currency); got != "[AU Sydney DE Frankfurt US Virginia] [Micro2 1024 40 7 7.5 Small2 2048 60 12 12] [ubuntu-24.04 ubuntu-22.04 debian-12]USD" {
		t.Error(got)
	}
	// The size goes by the name it has at the place.
	w := lightsailTrial.wish(t, c)
	w.Place = "ap-southeast-2"
	if _, err := c.create(t.Context(), w); err != nil || r.server(w.Place, w.Name).bundle != "micro_3_2" {
		t.Error(err, r.server(w.Place, w.Name))
	}
}

func TestLightsailFindEverywhere(t *testing.T) {
	c, r := lightsailOpened(t)
	w := lightsailTrial.wish(t, c)
	for i, place := range []string{"us-east-1", "eu-central-1", "eu-central-1", "eu-central-1"} {
		w.Place, w.Name = place, "shop-"+strconv.Itoa(i)
		w.Mark = map[bool]string{true: "gocker-last", false: "gocker-first"}[i == 3]
		if _, err := c.create(t.Context(), w); err != nil {
			t.Fatal(err)
		}
	}
	all, err := c.find(t.Context(), "gocker-last") // the third page of the second region
	if err != nil || len(all) != 1 || all[0].ID != "eu-central-1/shop-3/gocker-last" {
		t.Errorf("%+v %v", all, err)
	}
	r.regions["eu-central-1"].servers = append(r.regions["eu-central-1"].servers, &lsServer{name: "copy", tags: r.server("eu-central-1", "shop-3").tags})
	if all, err := c.find(t.Context(), "gocker-last"); err != nil || len(all) != 1 || all[0].ID != "eu-central-1/shop-3/gocker-last" {
		t.Errorf("a server made from a snapshot of ours: %+v %v", all, err)
	}
	// Where the account may do nothing at all there is no server of ours. Where only the list is refused, nobody knows.
	r.regions["ap-southeast-2"].denied = true
	if all, err := c.find(t.Context(), "gocker-last"); err != nil || len(all) != 1 {
		t.Errorf("%+v %v", all, err)
	}
	if l := c.(*lightsail); !l.closed(t.Context(), "ap-east-1", &refusal{Code: "OptInRequired"}) || l.closed(t.Context(), "ap-east-1", &refusal{Code: "InvalidSignatureException"}) {
		t.Error("only a region that is not switched on may be left out")
	}
	r.refuse["GetInstances"] = [2]string{"AccessDeniedException", "not authorized"}
	if _, err := c.find(t.Context(), "gocker-last"); told(err) != "key_rights" {
		t.Error(err)
	}
}

func TestLightsailPorts(t *testing.T) {
	c, r := lightsailOpened(t)
	w := lightsailTrial.wish(t, c)
	m, err := c.create(t.Context(), w)
	if err != nil {
		t.Fatal(err)
	}
	s := r.server(w.Place, w.Name)
	s.asked = 5 // it runs, but 443 is still closed: whoever finds it now must not think that it is ready
	if all, err := c.find(t.Context(), w.Mark); err != nil || len(all) != 1 || all[0].Running {
		t.Fatalf("%+v %v", all, err)
	}
	lightsailRuns(t, c, m.ID)
	var open []int
	for _, p := range s.ports {
		if open = append(open, p.FromPort); p.FromPort != p.ToPort || p.Protocol != "tcp" || !slices.Equal(p.Cidrs, []string{"0.0.0.0/0"}) || !slices.Equal(p.Ipv6Cidrs, []string{"::/0"}) {
			t.Errorf("%+v", p)
		}
	}
	if !slices.Equal(open, []int{22, 80, 443}) {
		t.Error(open)
	}
	// A port that people close afterwards stays closed.
	s.ports = s.ports[:1]
	if m, err := c.look(t.Context(), m.ID); err != nil || !m.Running || len(s.ports) != 1 {
		t.Errorf("%+v %v %+v", m, err, s.ports)
	}
}

func TestLightsailRefusals(t *testing.T) {
	for _, x := range []struct {
		action, code, said, want string
	}{
		{"CreateInstances", "InvalidInputException", "You reached the quota of total vCPUs that you can create in your account.", "account_limit"},
		{"CreateInstances", "InvalidInputException", "Sorry, you've reached your maximum limit of Lightsail Instances : 2.", "account_limit"},
		{"CreateInstances", "InvalidInputException", "Something else is wrong", "company_refused"},
		{"CreateInstances", "AccessDeniedException", "", "key_rights"},
		{"CreateInstances", "ThrottlingException", "The maximum API request rate has been exceeded for your account.", "company_away"},
		{"CreateInstances", "OptInRequired", "", "account_not_ready"},
		{"GetBundles", "RegionSetupInProgressException", "", "company_away"},
		{"GetBlueprints", "InvalidSignatureException", "Signature expired: 20150830T123600Z is now earlier than 20150830T125100Z", "clock_wrong"},
	} {
		c, r := lightsailOpened(t)
		w := lightsailTrial.wish(t, c)
		r.refuse[x.action] = [2]string{x.code, x.said}
		if _, err := c.create(t.Context(), w); told(err) != x.want {
			t.Errorf("%s %q: %v, want %s", x.code, x.said, err, x.want)
		}
		if left := r.costs(); len(left) > 0 {
			t.Error(left)
		}
	}
}

// Whoever cannot take a server away again must learn it before one is opened.
func TestLightsailCheckRights(t *testing.T) {
	for _, action := range []string{"GetDisks", "GetStaticIps", "GetInstanceSnapshots", "GetDiskSnapshots", "GetBundles"} {
		c, r := lightsailOpened(t)
		r.refuse[action] = [2]string{"AccessDeniedException", ""}
		if err := c.check(t.Context()); told(err) != "key_rights" {
			t.Errorf("%s: %v", action, err)
		}
	}
}

func TestLightsailSoldOut(t *testing.T) {
	c, r := lightsailOpened(t)
	w := lightsailTrial.wish(t, c)
	r.full[w.Place+"a"] = true
	for i := range 8 { // whichever zone comes first
		w.Name = "shop-" + strconv.Itoa(i)
		if _, err := c.create(t.Context(), w); err != nil {
			t.Fatalf("one full zone: %v", err)
		}
	}
	w.Name = "shop-x"
	r.full[w.Place+"b"] = true
	if _, err := c.create(t.Context(), w); told(err) != "sold_out" {
		t.Errorf("all zones full: %v", err)
	}
	clear(r.full)
	r.fails = "InsufficientInstanceCapacity" // the company says yes, and no a moment later
	if m, err := c.create(t.Context(), w); told(err) != "sold_out" || m.ID != "" {
		t.Errorf("full afterwards: %+v %v", m, err)
	}
	w.Size = "nano-1-1-1"
	if _, err := c.create(t.Context(), w); told(err) != "sold_out" {
		t.Errorf("a size that is no longer there: %v", err)
	}
}

func TestLightsailRemove(t *testing.T) {
	c, r := lightsailOpened(t)
	w := lightsailTrial.wish(t, c)
	m, err := c.create(t.Context(), w)
	if err != nil {
		t.Fatal(err)
	}
	other := w
	other.Name, other.Mark = "other", "gocker-other"
	if _, err := c.create(t.Context(), other); err != nil {
		t.Fatal(err)
	}
	at := r.regions[w.Place]
	at.disks = []*lsDisk{
		{Name: "theirs", Arn: "arn:theirs", AttachedTo: "other", IsAttached: true, State: "in-use"},
		{Name: "data", Arn: "arn:data", AttachedTo: w.Name, IsAttached: true, State: "in-use", Tags: []lsTag{{"test", ""}}},
		{Name: "loose", Arn: "arn:loose", State: "available"},
		// Tags travel with a snapshot to what people make from it.
		{Name: "copy", Arn: "arn:copy", State: "available", Tags: r.server(w.Place, w.Name).tags},
		{Name: "moved", Arn: "arn:moved", AttachedTo: "other", IsAttached: true, State: "in-use", Tags: []lsTag{{"gocker-delete", m.ID}}},
	}
	at.addresses["fixed"], at.addresses["their-ip"] = w.Name, "other"
	at.snapshots["monday"], at.snapshots["their-monday"] = r.server(w.Place, w.Name).arn, r.server(w.Place, "other").arn
	at.diskCopies["data-monday"], at.diskCopies["their-data"] = "arn:data", "arn:theirs"

	// It breaks off after the server went: its disk is the last thing left, and the second try finds it.
	r.refuse["DeleteDisk"] = [2]string{"ServiceException", ""}
	if err := c.remove(t.Context(), m.ID); err == nil {
		t.Fatal("a disk is left and nobody says so")
	}
	if !slices.Contains(r.costs(), w.Place+" disk data") {
		t.Fatal(r.costs())
	}
	delete(r.refuse, "DeleteDisk")
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second) // a disk that is somebody else's by now is not waited for
	defer cancel()
	if err := c.remove(ctx, m.ID); err != nil {
		t.Fatal(err)
	}
	want := []string{" disk copy", " disk loose", " disk moved", " disk snapshot their-data", " disk theirs", " server other", " snapshot their-monday"}
	for i := range want {
		want[i] = w.Place + want[i]
	}
	if left := r.costs(); !slices.Equal(left, want) || at.addresses["their-ip"] != "other" || len(at.addresses) != 1 {
		t.Errorf("left: %v %v", left, at.addresses)
	}

	// Everything that was asked on the way, from the offers to the end, is in the rights people are told to give.
	var rights struct {
		Statement []struct{ Action []string }
	}
	if err := json.Unmarshal([]byte(lightsailRights), &rights); err != nil {
		t.Fatal(err)
	}
	lightsailRuns(t, c, w.Place+"/other/gocker-other")
	for _, call := range r.calls {
		if _, action, _ := strings.Cut(call, " "); !slices.Contains(rights.Statement[0].Action, "lightsail:"+action) {
			t.Errorf("nobody is told to allow %s", action)
		}
	}
}

// A name can come back: a server that somebody made by hand under it is not ours.
func TestLightsailOtherServer(t *testing.T) {
	c, r := lightsailOpened(t)
	w := lightsailTrial.wish(t, c)
	m, err := c.create(t.Context(), w)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.create(t.Context(), w); told(err) != "company_refused" || len(r.costs()) != 1 {
		t.Errorf("the same order twice: %v %v", err, r.costs())
	}
	s := r.server(w.Place, w.Name)
	s.tags = nil
	if err := c.remove(t.Context(), m.ID); told(err) != "mark_missing" {
		t.Error(err)
	}
	s.tags = []lsTag{{"gocker", w.Place + "/" + w.Name + "/gocker-later"}}
	if _, err := c.look(t.Context(), m.ID); !errors.Is(err, errGone) {
		t.Error(err)
	}
	if err := c.remove(t.Context(), m.ID); err != nil || len(r.costs()) != 1 {
		t.Errorf("%v %v", err, r.costs())
	}
}

// The key must not come back in an error, also when the company repeats it.
func TestLightsailKeyStaysSecret(t *testing.T) {
	c, _ := lightsailTrial.open(t, key{"id": lsID, "secret": "wrong"}, nil)
	err := c.check(t.Context())
	if told(err) != "bad_key" || strings.Contains(err.Error(), lsID) {
		t.Error(err)
	}
	l := &lightsail{id: lsID, secret: lsSecret}
	if _, said := l.words(403, []byte(`{"__type":"X","message":"`+lsID+" "+lsSecret+`"}`)); said != "*** ***" {
		t.Error(said)
	}
}

// What the server gets is run here for real, with another folder in place of /root.
func TestLightsailFirstStart(t *testing.T) {
	for _, tool := range []string{"sh", "bash", "base64", "mktemp"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skip("this machine has no " + tool)
		}
	}
	home := filepath.ToSlash(t.TempDir())
	script := "#!/bin/bash\nset -e\n[[ -n $BASH_VERSION ]]\necho \"it's 'you' & <me> \\n $((6*7)) ğ\" > \"$OUT\"\numask > \"$OUT.mask\"\nexit 3\n"
	if err := os.MkdirAll(home+"/.ssh", 0o700); err != nil {
		t.Fatal(err)
	}
	// The line the image puts there for root has no end.
	if err := os.WriteFile(home+"/.ssh/authorized_keys", []byte("command=\"no\" ssh-rsa AAAA default"), 0o600); err != nil {
		t.Fatal(err)
	}
	// As if the company put lines of its own in front, so that our first line does not count.
	all := "#!/bin/sh\n: its own\n" + strings.ReplaceAll(lightsailStart(ordered.Key, script), "/root", home)
	run := exec.CommandContext(context.Background(), "sh", "-c", all)
	run.Env = append(os.Environ(), "OUT="+home+"/out")
	said, err := run.CombinedOutput()
	if run.ProcessState.ExitCode() != 3 {
		t.Errorf("%v %s", err, said)
	}
	if out, _ := os.ReadFile(home + "/out"); string(out) != "it's 'you' & <me> \\n 42 ğ\n" {
		t.Errorf("%q", out)
	}
	if mask, _ := os.ReadFile(home + "/out.mask"); strings.TrimLeft(string(mask), "0") == "77\n" {
		t.Error("the script makes files that only root can read")
	}
	if keys, _ := os.ReadFile(home + "/.ssh/authorized_keys"); string(keys) != "command=\"no\" ssh-rsa AAAA default\n"+ordered.Key+"\n" {
		t.Errorf("%q", keys)
	}
	if left, _ := filepath.Glob(home + "/.first*"); len(left) > 0 {
		t.Error(left)
	}
}
