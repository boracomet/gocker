package rent

import (
	"bytes"
	"crypto"
	"crypto/md5"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/mail"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/boracomet/gocker/internal/core"
)

const (
	oraTenancy = "ocid1.tenancy.oc1..aaaatenancy"
	oraFolder  = "ocid1.compartment.oc1..aaaafolder"
	oraUser    = "ocid1.user.oc1..aaaauser"
)

var oraGood, oraWrong = sync.OnceValue(oraKey), sync.OnceValue(oraKey)

func oraKey() *rsa.PrivateKey {
	k, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		panic(err)
	}
	return k
}

// oraTyped is what people paste: the preview of the configuration file and the downloaded key, with the line Oracle
// puts behind it.
func oraTyped(k *rsa.PrivateKey) key {
	raw, err := x509.MarshalPKCS8PrivateKey(k)
	if err != nil {
		panic(err)
	}
	return key{
		"config": "[DEFAULT]\nuser=" + oraUser + "\nfingerprint=" + oraPrint(k) + "\ntenancy=" + oraTenancy + "\nregion=eu-frankfurt-1\nkey_file=<path to your private keyfile> # TODO\n",
		"key":    string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: raw})) + "OCI_API_KEY\n", "compartment": " " + oraFolder + "\n",
	}
}

func oraPrint(k *rsa.PrivateKey) string {
	raw, _ := x509.MarshalPKIXPublicKey(&k.PublicKey)
	parts := []string{}
	for _, b := range md5.Sum(raw) {
		parts = append(parts, fmt.Sprintf("%02x", b))
	}
	return strings.Join(parts, ":")
}

// oraThing is a resource in the copy, as the API description writes it.
type oraThing struct {
	kind   string // the first part of its path
	region string
	fields map[string]any
	next   []string // the states it goes through, one with every look at it
}

func (t *oraThing) str(name string) string { s, _ := t.fields[name].(string); return s }

// oraReplica answers as https://docs.oracle.com/en-us/iaas/api/ describes Core Services and Identity.
type oraReplica struct {
	t           *testing.T
	lock        sync.Mutex
	things      []*oraThing
	n           int
	full        bool   // no room for any server
	limit       bool   // the account may have no more servers
	vcns        bool   // or no more networks
	fail        string // this request breaks off after it did its work
	forbid      string // the key may not do this
	busy        int    // so many times a subnet cannot go yet
	asked       []string
	orderedOnce map[string][2]any // by the retry token: the request and the server it made
}

func newOra(t *testing.T) *oraReplica { return &oraReplica{t: t, orderedOnce: map[string][2]any{}} }

var oraHomes = map[string][]string{"eu-frankfurt-1": {"Uocm:EU-FRANKFURT-1-AD-1", "Uocm:EU-FRANKFURT-1-AD-2"}, "us-phoenix-1": {"Uocm:PHX-AD-1"}}

func (o *oraReplica) orders(r *http.Request) bool {
	return r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/instances/")
}

func (o *oraReplica) list(kind string) (out []*oraThing) {
	for _, t := range o.things {
		if t.kind == kind && t.str("lifecycleState") != "TERMINATED" {
			out = append(out, t)
		}
	}
	return out
}

func (o *oraReplica) costs() (out []string) {
	o.lock.Lock()
	defer o.lock.Unlock()
	for _, t := range append(o.list("instances"), o.list("bootVolumes")...) {
		out = append(out, t.kind+" "+t.str("id"))
	}
	return out
}

func (o *oraReplica) nets() int {
	o.lock.Lock()
	defer o.lock.Unlock()
	return len(o.list("vcns")) + len(o.list("subnets")) + len(o.list("internetGateways"))
}

// oraNo is a refusal, from https://docs.oracle.com/en-us/iaas/Content/API/References/apierrors.htm.
type oraNo struct {
	status     int
	code, said string
}

func no(status int, code, said string) { panic(oraNo{status, code, said}) }

func oracleMissing() {
	no(404, "NotAuthorizedOrNotFound", "Authorization failed or requested resource not found.")
}

func (o *oraReplica) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	o.lock.Lock()
	defer o.lock.Unlock()
	defer func() {
		switch e := recover().(type) {
		case nil:
		case oraNo:
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(e.status)
			_ = json.NewEncoder(w).Encode(map[string]string{"code": e.code, "message": e.said})
		default:
			panic(e)
		}
	}()
	body, _ := io.ReadAll(r.Body)
	if r.URL.Path == "/pls/apex/cetools/api/v1/products/" {
		if r.Header.Get("Authorization") != "" {
			o.t.Error("the price list got the key")
		}
		_, _ = io.WriteString(w, oraPrices)
		return
	}
	o.signed(r, body)
	path, ok := strings.CutPrefix(r.URL.Path, "/20160918/")
	service, region, _ := strings.Cut(r.Host, ".")
	region, zone, _ := strings.Cut(region, ".")
	if !ok || oraHomes[region] == nil || zone != map[string]string{"iaas": "oraclecloud.com", "identity": "oci.oraclecloud.com"}[service] {
		no(404, "NotFound", "There is no operation supported at the URI path and HTTP method you specified in the request.")
	}
	op := r.Method + " " + path
	if o.forbid != "" && strings.HasPrefix(op, o.forbid) {
		oracleMissing()
	}
	o.asked = append(o.asked, op)
	var out any
	switch service {
	case "identity":
		out = o.identity(op, r)
	default:
		out = o.iaas(r, region, path, body)
	}
	if o.fail != "" && strings.HasPrefix(op, o.fail) {
		o.fail = ""
		no(503, "ServiceUnavailable", "The service is currently unavailable.")
	}
	if list, ok := out.([]map[string]any); ok { // two on a page, https://docs.oracle.com/iaas/Content/API/Concepts/usingapi.htm#nine
		at, _ := strconv.Atoi(r.URL.Query().Get("page"))
		if end := at + 2; end < len(list) {
			w.Header().Set("opc-next-page", strconv.Itoa(end))
			list = list[:end]
		}
		out = append([]map[string]any{}, list[min(at, len(list)):]...)
	}
	if out == nil {
		w.WriteHeader(204)
		return
	}
	_ = json.NewEncoder(w).Encode(out)
}

// signed checks a request as https://docs.oracle.com/en-us/iaas/Content/API/Concepts/signingrequests.htm wants it.
func (o *oraReplica) signed(r *http.Request, body []byte) {
	wrong := func(why string) {
		no(401, "NotAuthenticated", "The required information to complete authentication was not provided or was incorrect. "+why)
	}
	what, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Signature ")
	if !ok {
		wrong("scheme")
	}
	_, p, err := mime.ParseMediaType("x/x; " + strings.ReplaceAll(what, ",", "; "))
	if err != nil || p["version"] != "1" || p["algorithm"] != "rsa-sha256" || p["keyid"] != oraTenancy+"/"+oraUser+"/"+oraPrint(oraGood()) {
		wrong("parameters")
	}
	if at, err := http.ParseTime(r.Header.Get("Date")); err != nil || time.Since(at).Abs() > 5*time.Minute {
		wrong("date")
	}
	need := []string{"date", "(request-target)", "host"}
	if r.Method == "POST" || r.Method == "PUT" {
		need = append(need, "x-content-sha256", "content-type", "content-length")
		sum := sha256.Sum256(body)
		if r.Header.Get("X-Content-Sha256") != base64.StdEncoding.EncodeToString(sum[:]) || r.Header.Get("Content-Type") != "application/json" {
			wrong("body")
		}
	}
	names, lines := strings.Fields(p["headers"]), []string{}
	for _, n := range need {
		if !slices.Contains(names, n) {
			wrong("not signed: " + n)
		}
	}
	for _, n := range names {
		v := r.Header.Get(n)
		switch n {
		case "(request-target)":
			v = strings.ToLower(r.Method) + " " + r.RequestURI
		case "host":
			v = r.Host
		case "content-length":
			v = strconv.FormatInt(r.ContentLength, 10)
		}
		lines = append(lines, n+": "+v)
	}
	sum := sha256.Sum256([]byte(strings.Join(lines, "\n")))
	sig, _ := base64.StdEncoding.DecodeString(p["signature"])
	if rsa.VerifyPKCS1v15(&oraGood().PublicKey, crypto.SHA256, sum[:], sig) != nil {
		wrong("signature")
	}
	if strings.Contains(r.URL.RawQuery, "+") {
		no(400, "InvalidParameter", "a space is written as %20")
	}
}

func (o *oraReplica) identity(op string, r *http.Request) any {
	switch op {
	case "GET tenancies/" + oraTenancy + "/regionSubscriptions":
		return []map[string]any{
			{"regionKey": "FRA", "regionName": "eu-frankfurt-1", "status": "READY", "isHomeRegion": true},
			{"regionKey": "MAD", "regionName": "eu-madrid-1", "status": "IN_PROGRESS", "isHomeRegion": false},
			{"regionKey": "PHX", "regionName": "us-phoenix-1", "status": "READY", "isHomeRegion": false},
		}
	case "GET availabilityDomains/":
		out := []map[string]any{}
		if r.URL.Query().Get("compartmentId") != oraTenancy {
			oracleMissing()
		}
		for _, d := range oraHomes[strings.Split(r.Host, ".")[1]] {
			out = append(out, map[string]any{"name": d, "id": "ocid1.availabilitydomain.oc1.." + d, "compartmentId": oraTenancy})
		}
		return out
	}
	oracleMissing()
	return nil
}

// oraIn names what may stand in a request, a "!" what must.
var oraIn = map[string]string{
	"instances/":             "availabilityDomain! compartmentId! shape! displayName shapeConfig sourceDetails createVnicDetails metadata freeformTags",
	"sourceDetails":          "sourceType! imageId! bootVolumeSizeInGBs bootVolumeVpusPerGB",
	"shapeConfig":            "ocpus memoryInGBs",
	"createVnicDetails":      "subnetId! assignPublicIp",
	"vcns":                   "compartmentId! cidrBlocks! displayName freeformTags",
	"subnets":                "compartmentId! vcnId! cidrBlock! displayName freeformTags",
	"internetGateways":       "compartmentId! vcnId! isEnabled! displayName freeformTags",
	"routeTables":            "routeRules",
	"routeRules":             "networkEntityId! destination destinationType",
	"securityLists":          "ingressSecurityRules egressSecurityRules",
	"ingressSecurityRules":   "protocol! source! tcpOptions icmpOptions",
	"egressSecurityRules":    "protocol! destination!",
	"tcpOptions":             "destinationPortRange",
	"destinationPortRange":   "min! max!",
	"icmpOptions":            "type! code",
	"computeCapacityReports": "compartmentId! availabilityDomain! shapeAvailabilities!",
	"shapeAvailabilities":    "instanceShape! instanceShapeConfig",
	"instanceShapeConfig":    "ocpus memoryInGBs",
	"bootVolumes":            "freeformTags",
}

func oraShape(name string, v any) {
	switch v := v.(type) {
	case []any:
		for _, one := range v {
			oraShape(name, one)
		}
	case map[string]any:
		if oraIn[name] == "" {
			return // free text, such as tags
		}
		for _, f := range strings.Fields(oraIn[name]) {
			f, must := strings.CutSuffix(f, "!")
			if _, ok := v[f]; must && !ok {
				no(400, "MissingParameter", name+" needs "+f)
			}
		}
		for f, sub := range v {
			if !slices.Contains(strings.Fields(strings.ReplaceAll(oraIn[name], "!", "")), f) {
				no(400, "InvalidParameter", "unknown: "+name+"."+f)
			}
			if tags, ok := sub.(map[string]any); ok && f == "freeformTags" {
				for k, v := range tags {
					if v, ok := v.(string); !ok || len(k) > 100 || len(v) > 256 {
						no(400, "InvalidParameter", "tag "+k)
					}
				}
			}
			oraShape(f, sub)
		}
	}
}

func (o *oraReplica) add(kind, region string, fields map[string]any, next ...string) *oraThing {
	o.n++
	fields["id"] = fmt.Sprintf("ocid1.%s.oc1.%s.%d", strings.ToLower(strings.TrimSuffix(kind, "s")), region, o.n)
	fields["lifecycleState"] = next[0]
	t := &oraThing{kind, region, fields, next[1:]}
	o.things = append(o.things, t)
	return t
}

func (o *oraReplica) get(region, kind string, id any) *oraThing {
	for _, t := range o.things {
		if t.kind == kind && t.region == region && t.fields["id"] == id {
			return t
		}
	}
	oracleMissing()
	return nil
}

// oraShapes are what the account sees at every place, with some that are not for us.
var oraShapes = []string{"BM.Standard.E5.192", "VM.GPU.A10.1", "VM.Standard.A1.Flex", "VM.Standard.E2.1.Micro", "VM.Standard.E3.Flex", "VM.Standard.E5.Flex", "VM.DenseIO.E5.Flex", "VM.Standard2.1"}

func oraImages() (out []map[string]any) {
	image := func(id, compartment, name, version string) {
		out = append(out, map[string]any{"id": "ocid1.image.oc1.." + id, "compartmentId": compartment, "displayName": name, "operatingSystem": "Canonical Ubuntu", "operatingSystemVersion": version, "lifecycleState": "AVAILABLE", "timeCreated": "2026-09-21T00:00:00.000Z"})
	}
	image("own", oraFolder, "Canonical-Ubuntu-24.04-2027.01.01-0", "24.04")
	for _, v := range []string{"24.04", "22.04", "20.04"} {
		image("min"+v, "ocid1.tenancy.oc1..oracle", "Canonical-Ubuntu-"+v+"-Minimal-2026.09.18-0", v+" Minimal")
		image("arm"+v, "ocid1.tenancy.oc1..oracle", "Canonical-Ubuntu-"+v+"-aarch64-2026.09.18-0", v)
		image("amd"+v, "ocid1.tenancy.oc1..oracle", "Canonical-Ubuntu-"+v+"-2026.09.18-0", v)
		image("old"+v, "ocid1.tenancy.oc1..oracle", "Canonical-Ubuntu-"+v+"-2026.07.17-0", v)
	}
	return out
}

func (o *oraReplica) iaas(r *http.Request, region, path string, body []byte) any {
	in := map[string]any{}
	kind, id, _ := strings.Cut(path, "/")
	if len(body) > 0 {
		if json.Unmarshal(body, &in) != nil {
			no(400, "CannotParseRequest", "The request is incorrectly formatted.")
		}
		if id == "" {
			oraShape(path, in)
		} else {
			oraShape(kind, in)
		}
	}
	q := r.URL.Query()
	if r.Method == "GET" && id == "" || r.Method == "POST" {
		at := q.Get("compartmentId")
		if r.Method == "POST" {
			at, _ = in["compartmentId"].(string)
		}
		want := oraFolder
		if kind == "computeCapacityReports" {
			want = oraTenancy
		}
		if at != want {
			oracleMissing()
		}
	}
	// In the API description four of the lists end with a slash and the others do not.
	slash := slices.Contains([]string{"instances", "vnicAttachments", "bootVolumeAttachments", "volumeAttachments"}, kind)
	if id == "" && strings.HasSuffix(path, "/") != slash {
		no(404, "NotFound", "There is no operation supported at the URI path and HTTP method you specified in the request.")
	}
	switch {
	case r.Method == "GET" && path == "shapes":
		out := []map[string]any{}
		for _, s := range oraShapes {
			if slices.Contains(oraHomes[region], q.Get("availabilityDomain")) {
				out = append(out, map[string]any{"shape": s, "isFlexible": strings.HasSuffix(s, ".Flex")})
			}
		}
		return out
	case r.Method == "GET" && path == "images":
		return slices.DeleteFunc(oraImages(), func(i map[string]any) bool {
			arm, shape := strings.Contains(i["displayName"].(string), "aarch64"), q.Get("shape")
			return q.Get("operatingSystem") != "" && i["operatingSystem"] != q.Get("operatingSystem") ||
				q.Get("operatingSystemVersion") != "" && i["operatingSystemVersion"] != q.Get("operatingSystemVersion") ||
				shape != "" && arm != strings.Contains(shape, ".A")
		})
	case r.Method == "POST" && path == "computeCapacityReports":
		out := []any{}
		for _, a := range in["shapeAvailabilities"].([]any) {
			a, status := a.(map[string]any), "AVAILABLE"
			c, _ := a["instanceShapeConfig"].(map[string]any)
			if o.full || region == "us-phoenix-1" && c != nil && c["ocpus"] == 16.0 {
				status = "OUT_OF_HOST_CAPACITY"
			}
			out = append(out, map[string]any{"instanceShape": a["instanceShape"], "instanceShapeConfig": c, "availabilityStatus": status, "availableCount": 1})
		}
		return map[string]any{"compartmentId": oraTenancy, "shapeAvailabilities": out}
	case r.Method == "POST" && id == "":
		return o.make(r, region, kind, in)
	case r.Method == "PUT" && (kind == "routeTables" || kind == "securityLists" || kind == "bootVolumes"):
		t := o.get(region, kind, id)
		for k, v := range in {
			t.fields[k] = v
		}
		return t.fields
	case r.Method == "GET" && id == "":
		out := []map[string]any{}
		for _, t := range o.things {
			fits := t.kind == kind && t.region == region
			for _, by := range []string{"vcnId", "instanceId", "bootVolumeId", "volumeId", "availabilityDomain"} {
				fits = fits && (q.Get(by) == "" || t.str(by) == q.Get(by))
			}
			if fits {
				out = append(out, t.fields)
			}
		}
		if strings.HasPrefix(kind, "bootVolume") && q.Get("availabilityDomain") == "" {
			no(400, "MissingParameter", "availabilityDomain")
		}
		return out
	case r.Method == "GET":
		t := o.get(region, kind, id)
		if len(t.next) > 0 {
			t.fields["lifecycleState"], t.next = t.next[0], t.next[1:]
		}
		return t.fields
	case r.Method == "DELETE":
		o.delete(region, kind, id, q.Get("preserveBootVolume") == "true")
		return nil
	}
	no(405, "MethodNotAllowed", "The target resource does not support the HTTP method.")
	return nil
}

func (o *oraReplica) make(r *http.Request, region, kind string, in map[string]any) any {
	if vcn, ok := in["vcnId"]; ok && o.get(region, "vcns", vcn).str("lifecycleState") != "AVAILABLE" {
		no(409, "IncorrectState", "The VCN is not available.")
	}
	switch kind {
	case "vcns":
		if o.vcns {
			no(400, "LimitExceeded", "The following service limits were exceeded: vcn-count.")
		}
		in["defaultRouteTableId"] = o.add("routeTables", region, map[string]any{"routeRules": []any{}}, "AVAILABLE").fields["id"]
		// Only SSH is open at first, https://docs.oracle.com/en-us/iaas/Content/Network/Concepts/securitylists.htm.
		in["defaultSecurityListId"] = o.add("securityLists", region, map[string]any{}, "AVAILABLE").fields["id"]
		return o.add(kind, region, in, "PROVISIONING", "PROVISIONING", "AVAILABLE").fields
	case "subnets", "internetGateways":
		return o.add(kind, region, in, "PROVISIONING", "AVAILABLE").fields
	case "instances":
	default:
		no(404, "NotFound", "There is no operation supported at the URI path and HTTP method you specified in the request.")
	}
	if r.Header.Get("opc-retry-token") == "" {
		o.t.Error("an order without a token that makes repeating it harmless")
	}
	// The same token means the same order, for 24 hours.
	token, asked := r.Header.Get("opc-retry-token"), fmt.Sprint(in)
	if had, ok := o.orderedOnce[token]; ok {
		if had[0] != asked {
			no(409, "InvalidatedRetryToken", "The provided retry token was used in an earlier request.")
		}
		return had[1]
	}
	src, net := in["sourceDetails"].(map[string]any), in["createVnicDetails"].(map[string]any)
	if o.full {
		no(500, "InternalError", "Out of host capacity.")
	}
	if o.limit {
		no(400, "LimitExceeded", "The following service limits were exceeded: standard-a1-core-count.")
	}
	if _, ok := in["shapeConfig"]; ok != strings.HasSuffix(in["shape"].(string), ".Flex") || src["sourceType"] != "image" || src["bootVolumeSizeInGBs"].(float64) < 50 {
		no(400, "InvalidParameter", "shape or disk")
	}
	if meta, _ := json.Marshal(in["metadata"]); len(meta) > 32000 {
		no(400, "InvalidParameter", "metadata too large")
	}
	if o.get(region, "subnets", net["subnetId"]).str("lifecycleState") != "AVAILABLE" {
		no(409, "IncorrectState", "The subnet is not available.")
	}
	i := o.add("instances", region, in, "PROVISIONING", "PROVISIONING", "RUNNING")
	disk := o.add("bootVolumes", region, map[string]any{"sizeInGBs": src["bootVolumeSizeInGBs"], "availabilityDomain": in["availabilityDomain"], "freeformTags": map[string]any{}}, "AVAILABLE")
	o.add("bootVolumeAttachments", region, map[string]any{"instanceId": i.fields["id"], "bootVolumeId": disk.fields["id"], "availabilityDomain": in["availabilityDomain"]}, "ATTACHED")
	vnic := o.add("vnics", region, map[string]any{"publicIp": "203.0.113.7", "isPrimary": true}, "AVAILABLE")
	o.add("vnicAttachments", region, map[string]any{"instanceId": i.fields["id"], "vnicId": vnic.fields["id"], "subnetId": net["subnetId"]}, "ATTACHED")
	o.orderedOnce[token] = [2]any{asked, i.fields}
	return i.fields
}

func (o *oraReplica) delete(region, kind, id string, keep bool) {
	t := o.get(region, kind, id)
	used := func(name string, kinds ...string) {
		for _, k := range kinds {
			for _, other := range o.list(k) {
				if other.str(name) == id && other.str("lifecycleState") != "DETACHED" {
					no(409, "Conflict", id+" is associated with "+other.str("id"))
				}
			}
		}
	}
	switch kind {
	case "instances":
		if t.str("lifecycleState") == "PROVISIONING" {
			no(409, "IncorrectState", "The instance is being provisioned.")
		}
		for _, a := range o.things {
			if (a.kind == "vnicAttachments" || a.kind == "bootVolumeAttachments") && a.str("instanceId") == id && a.str("lifecycleState") != "DETACHED" {
				a.fields["lifecycleState"] = "DETACHED"
				if a.kind == "bootVolumeAttachments" && !keep {
					o.get(region, "bootVolumes", a.fields["bootVolumeId"]).fields["lifecycleState"] = "TERMINATED"
				}
			}
		}
	case "bootVolumes":
		used("bootVolumeId", "bootVolumeAttachments")
		used("volumeId", "volumeAttachments")
	case "subnets":
		if used("subnetId", "vnicAttachments"); o.busy > 0 {
			o.busy--
			no(409, "Conflict", "The Subnet references the VNIC ocid1.vnic.oc1..x. You must remove the reference to proceed with this operation.")
		}
	case "internetGateways":
		for _, routes := range o.list("routeTables") {
			if raw, _ := json.Marshal(routes.fields); bytes.Contains(raw, []byte(id)) {
				no(409, "Conflict", "The Internet Gateway is used in a route table.")
			}
		}
	case "vcns":
		used("vcnId", "subnets", "internetGateways")
	default:
		no(405, "MethodNotAllowed", kind)
	}
	t.fields["lifecycleState"], t.next = "TERMINATING", []string{"TERMINATED"}
}

func (o *oraReplica) got(t *testing.T, w wish) {
	o.lock.Lock()
	defer o.lock.Unlock()
	all := o.list("instances")
	if len(all) != 1 {
		t.Fatalf("%d servers", len(all))
	}
	i := all[0]
	src, net, meta := i.fields["sourceDetails"].(map[string]any), i.fields["createVnicDetails"].(map[string]any), i.fields["metadata"].(map[string]any)
	if tags, _ := i.fields["freeformTags"].(map[string]any); tags["gocker"] != w.Mark || i.str("displayName") != w.Name || i.region+"/"+i.str("availabilityDomain") != w.Place || !strings.HasPrefix(w.Size, i.str("shape")) {
		t.Errorf("server: %v", i.fields)
	}
	if want := map[bool]string{true: "arm", false: "amd"}[strings.Contains(w.Size, ".A")] + strings.TrimPrefix(w.System, "ubuntu-"); src["imageId"] != "ocid1.image.oc1.."+want {
		t.Errorf("image %v, want %s", src["imageId"], want)
	}
	if meta["ssh_authorized_keys"] != w.Key || net["assignPublicIp"] != true {
		t.Errorf("key or address: %v %v", meta, net)
	}
	// cloud-init reads a mail of several scripts, https://docs.cloud-init.io/en/latest/explanation/format/mime.html.
	raw, err := base64.StdEncoding.DecodeString(meta["user_data"].(string))
	if err != nil {
		t.Fatal(err)
	}
	m, err := mail.ReadMessage(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	kind, p, err := mime.ParseMediaType(m.Header.Get("Content-Type"))
	if err != nil || kind != "multipart/mixed" {
		t.Fatal(kind, err)
	}
	var scripts []string
	for parts := multipart.NewReader(m.Body, p["boundary"]); ; {
		part, err := parts.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		if kind, _, _ := mime.ParseMediaType(part.Header.Get("Content-Type")); kind != "text/x-shellscript" || part.Header.Get("Content-Transfer-Encoding") != "base64" {
			t.Error(part.Header)
		}
		s, err := io.ReadAll(base64.NewDecoder(base64.StdEncoding, part))
		if err != nil {
			t.Fatal(err)
		}
		scripts = append(scripts, string(s))
	}
	if len(scripts) != 2 || scripts[1] != w.Script || !strings.HasPrefix(scripts[0], "#!/bin/sh\n") || !strings.Contains(scripts[0], "80 443") {
		t.Errorf("scripts: %q", scripts)
	}
	// The way in: a route to the internet and exactly three open ports.
	vcn := o.get(i.region, "vcns", o.get(i.region, "subnets", net["subnetId"]).fields["vcnId"])
	routes, _ := json.Marshal(o.get(i.region, "routeTables", vcn.fields["defaultRouteTableId"]).fields["routeRules"])
	if gate := o.list("internetGateways")[0]; !strings.Contains(string(routes), `"destination":"0.0.0.0/0"`) || !strings.Contains(string(routes), gate.str("id")) || gate.fields["isEnabled"] != true {
		t.Errorf("routes: %s", routes)
	}
	open := []float64{}
	rules := o.get(i.region, "securityLists", vcn.fields["defaultSecurityListId"])
	for _, r := range rules.fields["ingressSecurityRules"].([]any) {
		if r := r.(map[string]any); r["protocol"] == "6" && r["source"] == "0.0.0.0/0" {
			ports := r["tcpOptions"].(map[string]any)["destinationPortRange"].(map[string]any)
			open = append(open, ports["min"].(float64), ports["max"].(float64))
		} else if r["protocol"] != "1" {
			t.Errorf("rule %v", r)
		}
	}
	if fmt.Sprint(open) != "[22 22 80 80 443 443]" || rules.fields["egressSecurityRules"] == nil {
		t.Errorf("open: %v", rules.fields)
	}
}

// oraPrices is a part of the real price list of December 2026, in the form it really has.
const oraPrices = `{"lastUpdated":"2026-12-10T17:15:23.037Z","items":[
{"partNumber":"B91444","displayName":"Compute - Virtual Machine Standard - E2 Micro - Free","metricName":"OCPU Per Hour","currencyCodeLocalizations":[{"currencyCode":"USD","prices":[{"model":"PAY_AS_YOU_GO","value":0}]}]},
{"partNumber":"B93297","displayName":"Compute - Standard - A1 - OCPU","metricName":"OCPU Per Hour","currencyCodeLocalizations":[{"currencyCode":"USD","prices":[{"model":"PAY_AS_YOU_GO","value":0,"rangeMin":0,"rangeMax":3000},{"model":"PAY_AS_YOU_GO","value":0.01,"rangeMin":3000,"rangeMax":999999999999999}]}]},
{"partNumber":"B93298","displayName":"Compute - Standard - A1 - Memory","metricName":"Gigabyte Per Hour","currencyCodeLocalizations":[{"currencyCode":"USD","prices":[{"model":"PAY_AS_YOU_GO","value":0,"rangeMin":0,"rangeMax":18000},{"model":"PAY_AS_YOU_GO","value":0.0015,"rangeMin":18000,"rangeMax":999999999999999}]}]},
{"partNumber":"B97384","displayName":"Compute - Standard - E5 - OCPU","metricName":"OCPU Per Hour","prices":[{"currencyCode":"USD","prices":[{"model":"PAY_AS_YOU_GO","value":0.03}]}]},
{"partNumber":"B97385","displayName":"Compute - Standard - E5 - Memory","metricName":"Gigabytes Per Hour","currencyCodeLocalizations":[{"currencyCode":"EUR","prices":[{"model":"PAY_AS_YOU_GO","value":9}]},{"currencyCode":"USD","prices":[{"model":"PAY_AS_YOU_GO","value":0.002}]}]},
{"partNumber":"B91961","displayName":"Storage - Block Volume - Storage","metricName":"Gigabyte Storage Capacity Per Month","currencyCodeLocalizations":[{"currencyCode":"USD","prices":[{"model":"PAY_AS_YOU_GO","value":0.0255}]}]},
{"partNumber":"B91962","displayName":"Storage - Block Volume - Performance Units","metricName":"Performance Units Per Gigabyte Per Month","currencyCodeLocalizations":[{"currencyCode":"USD","prices":[{"model":"PAY_AS_YOU_GO","value":0.0017}]}]}]}`

func oraTrial() trial {
	return trial{kind: oracle, good: oraTyped(oraGood()), wrong: oraTyped(oraWrong()), serve: func(t *testing.T) replica { return newOra(t) }}
}

func openOra(t *testing.T) (company, *oraReplica) {
	c, r := oraTrial().open(t, oraTyped(oraGood()), nil)
	return c, r.(*oraReplica)
}

// oraWish is an arm64 server at the second place in Frankfurt.
func oraWish(mark string) wish {
	w := ordered
	w.Mark, w.Place, w.Size, w.System = mark, "eu-frankfurt-1/Uocm:EU-FRANKFURT-1-AD-2", "VM.Standard.A1.Flex/2/12", "ubuntu-24.04"
	return w
}

func oraCode(err error) string {
	var told *core.Error
	if errors.As(err, &told) {
		return told.Code
	}
	return fmt.Sprint(err)
}

func TestOracle(t *testing.T) { oraTrial().run(t) }

func TestOracleOffers(t *testing.T) {
	c, _ := openOra(t)
	o, err := c.offers(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	o.tidy()
	const one, two, far = "eu-frankfurt-1/Uocm:EU-FRANKFURT-1-AD-1", "eu-frankfurt-1/Uocm:EU-FRANKFURT-1-AD-2", "us-phoenix-1/Uocm:PHX-AD-1"
	if got := fmt.Sprint(o.Places); got != fmt.Sprintf("[{%s Frankfurt 1 DE} {%s Frankfurt 2 DE} {%s Phoenix US}]", one, two, far) {
		t.Error(got)
	}
	if got := fmt.Sprint(o.Systems); got != "[{ubuntu-24.04 Ubuntu 24.04} {ubuntu-22.04 Ubuntu 22.04}]" {
		t.Error(got)
	}
	if len(o.Sizes) != 16 || o.Sizes[0].ID != oracleMicro { // one Micro, five of A1, ten of E5: no E3, GPU, bare metal
		t.Errorf("%d sizes: %+v", len(o.Sizes), o.Sizes)
	}
	disk := 50*0.0255 + 50*10*0.0017
	for id, want := range map[string]struct {
		cores, memory int
		arch          string
		month         float64
	}{
		oracleMicro:                {2, 1, "amd64", 0 + disk},
		"VM.Standard.A1.Flex/2/12": {2, 12, "arm64", 730*(2*0.01+12*0.0015) + disk}, // not the zero of the first hours
		"VM.Standard.E5.Flex/1/4":  {2, 4, "amd64", 730*(1*0.03+4*0.002) + disk},
	} {
		at := slices.IndexFunc(o.Sizes, func(s Size) bool { return s.ID == id })
		if at < 0 {
			t.Errorf("no %s", id)
			continue
		}
		s := o.Sizes[at]
		month, _ := strconv.ParseFloat(s.Prices[one].Month, 64)
		hour, _ := strconv.ParseFloat(s.Prices[one].Hour, 64)
		if d := month - want.month; s.Cores != want.cores || s.Memory != int64(want.memory)<<30 || s.Disk != 50<<30 || s.Arch != want.arch || d > 0.006 || d < -0.006 || hour*730 > want.month+0.04 || hour*730 < want.month-0.04 {
			t.Errorf("%+v, want %+v", s, want)
		}
		if _, ok := s.Prices[far]; ok == (id == oracleMicro) {
			t.Errorf("%s away from the home region: %v", id, ok)
		}
	}
	big := o.Sizes[slices.IndexFunc(o.Sizes, func(s Size) bool { return s.ID == "VM.Standard.E5.Flex/16/64" })]
	if _, ok := big.Prices[far]; ok || len(big.Prices) != 2 {
		t.Errorf("a sold out size has a price: %v", big.Prices)
	}
}

func TestOracleRefusals(t *testing.T) {
	for want, set := range map[string]func(*oraReplica){
		"sold_out": func(o *oraReplica) { o.full = true }, "account_limit": func(o *oraReplica) { o.limit = true }, "company_refused": func(o *oraReplica) { o.vcns = true }, "key_rights": func(o *oraReplica) { o.forbid = "POST instances/" },
	} {
		c, r := openOra(t)
		set(r)
		if m, err := c.create(t.Context(), oraWish("gocker-a")); oraCode(err) != want || m.ID != "" {
			t.Errorf("%s: %+v %v", want, m, err)
		}
		if left := r.costs(); len(left) > 0 {
			t.Errorf("%s: %v", want, left)
		}
	}
	c, r := openOra(t)
	r.forbid = "GET tenancies"
	if err := c.check(t.Context()); oraCode(err) != "key_rights" {
		t.Error(err)
	}
}

// Whatever step of create breaks off, the next try goes on from there, makes nothing twice and remove clears it all.
func TestOracleBreaksOff(t *testing.T) {
	for _, step := range []string{"POST vcns", "POST internetGateways", "PUT routeTables/", "PUT securityLists/", "POST subnets", "GET subnets/", "POST instances/"} {
		c, r := openOra(t)
		r.fail = step
		if _, err := c.create(t.Context(), oraWish("gocker-a")); oraCode(err) != "company_away" {
			t.Errorf("%s: %v", step, err)
		}
		if left := r.costs(); len(left) > 0 && step != "POST instances/" {
			t.Errorf("%s: %v", step, left)
		}
		m, err := c.create(t.Context(), oraWish("gocker-a"))
		if err != nil {
			t.Errorf("%s: %v", step, err)
			continue
		}
		r.got(t, oraWish("gocker-a"))
		if n := r.nets(); n != 3 {
			t.Errorf("%s: %d parts of a network", step, n)
		}
		if err := c.remove(t.Context(), m.ID); err != nil || len(r.costs())+r.nets() > 0 {
			t.Errorf("%s: %v, left %v and %d parts of a network", step, err, r.costs(), r.nets())
		}
	}
}

func TestOracleSharesItsNetwork(t *testing.T) {
	c, r := openOra(t)
	var ids []string
	for _, mark := range []string{"gocker-a", "gocker-b", "gocker-c"} {
		m, err := c.create(t.Context(), oraWish(mark))
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, m.ID)
	}
	far := oraWish("gocker-far")
	far.Place = "us-phoenix-1/Uocm:PHX-AD-1"
	if _, err := c.create(t.Context(), far); err != nil {
		t.Fatal(err)
	}
	for _, mark := range []string{"gocker-c", "gocker-far"} { // on the second page, and in another region
		if all, err := c.find(t.Context(), mark); err != nil || len(all) != 1 {
			t.Errorf("%s: %+v %v", mark, all, err)
		}
	}
	r.busy = 3 // Oracle still counts the last server for a moment
	for n, id := range ids {
		if got := r.nets(); got != 6 {
			t.Errorf("before %d: %d parts of networks", n, got)
		}
		if err := c.remove(t.Context(), id); err != nil {
			t.Fatal(err)
		}
	}
	if got := r.nets(); got != 3 || len(r.costs()) != 2 { // those in Phoenix
		t.Errorf("%d parts of networks, %v", got, r.costs())
	}
}

// oraRunning opens a server and waits for it as an order does.
func oraRunning(t *testing.T, c company) (m machine, id string) {
	t.Helper()
	m, err := c.create(t.Context(), oraWish("gocker-a"))
	for n := 0; err == nil && (!m.Running || m.Address == ""); n++ {
		if n > 9 {
			t.Fatal("it never runs")
		}
		m, err = c.look(t.Context(), m.ID)
	}
	if err != nil {
		t.Fatal(err)
	}
	_, _, id = oracleParts(m.ID)
	return m, id
}

// Whoever deletes a server at Oracle keeps its disk, unless they say otherwise.
func TestOracleKeptDisk(t *testing.T) {
	const at = "eu-frankfurt-1"
	for name, x := range map[string]struct {
		change func(r *oraReplica, disk *oraThing)
		left   int
		code   string
	}{
		"kept": {func(*oraReplica, *oraThing) {}, 0, "<nil>"},
		"boots another server": {func(r *oraReplica, disk *oraThing) {
			r.add("bootVolumeAttachments", at, map[string]any{"instanceId": "other", "bootVolumeId": disk.str("id"), "availabilityDomain": disk.str("availabilityDomain")}, "ATTACHED")
		}, 1, "<nil>"},
		"holds data of another server": {func(r *oraReplica, disk *oraThing) {
			r.add("volumeAttachments", at, map[string]any{"instanceId": "other", "volumeId": disk.str("id"), "availabilityDomain": disk.str("availabilityDomain")}, "ATTACHED")
		}, 1, "<nil>"},
		"copied by somebody": {func(r *oraReplica, disk *oraThing) {
			r.add("bootVolumes", at, map[string]any{"availabilityDomain": disk.str("availabilityDomain"), "freeformTags": disk.fields["freeformTags"]}, "AVAILABLE")
		}, 1, "<nil>"},
		"tagged by somebody": {func(r *oraReplica, disk *oraThing) { disk.fields["freeformTags"].(map[string]any)["cost"] = "7" }, 0, "<nil>"},
	} {
		for _, forgotten := range []bool{false, true} { // whether Oracle still knows the server
			c, r := openOra(t)
			m, id := oraRunning(t, c)
			disk := r.list("bootVolumes")[0]
			r.delete(at, "instances", id, true)
			i := r.get(at, "instances", id)
			i.fields["lifecycleState"], i.next = "TERMINATED", nil
			if forgotten {
				r.things = slices.DeleteFunc(r.things, func(t *oraThing) bool { return t.str("id") == id || t.str("instanceId") == id })
			}
			x.change(r, disk)
			if err := c.remove(t.Context(), m.ID); oraCode(err) != x.code || len(r.costs()) != x.left {
				t.Errorf("%s, forgotten %v: %v, left %v", name, forgotten, err, r.costs())
			}
		}
	}
}

// Disks that were attached to our server for a while belong to somebody else.
func TestOracleForeignDisk(t *testing.T) {
	c, r := openOra(t)
	m, id := oraRunning(t, c)
	mine := r.list("bootVolumes")[0]
	theirs := r.add("bootVolumes", "eu-frankfurt-1", map[string]any{"availabilityDomain": mine.str("availabilityDomain")}, "AVAILABLE")
	r.add("bootVolumeAttachments", "eu-frankfurt-1", map[string]any{"instanceId": id, "bootVolumeId": theirs.str("id"), "availabilityDomain": mine.str("availabilityDomain")}, "DETACHED")
	if err := c.remove(t.Context(), m.ID); err != nil || fmt.Sprint(r.costs()) != "[bootVolumes "+theirs.str("id")+"]" {
		t.Errorf("%v, left %v", err, r.costs())
	}
}

// A server that somebody moved to another compartment is out of sight for the key. It goes on costing money.
func TestOracleMovedServer(t *testing.T) {
	c, r := openOra(t)
	m, id := oraRunning(t, c)
	i := r.get("eu-frankfurt-1", "instances", id)
	i.region = "elsewhere"
	if err := c.remove(t.Context(), m.ID); oraCode(err) != "company_refused" || len(r.costs()) != 2 {
		t.Errorf("%v, left %v", err, r.costs())
	}
}

// What people build on our network needs its way to the internet, also when our last server goes.
func TestOracleNetworkOfOthers(t *testing.T) {
	c, r := openOra(t)
	m, _ := oraRunning(t, c)
	r.add("subnets", "eu-frankfurt-1", map[string]any{"vcnId": r.list("vcns")[0].str("id")}, "AVAILABLE")
	if err := c.remove(t.Context(), m.ID); err != nil || len(r.costs()) > 0 {
		t.Errorf("%v %v", err, r.costs())
	}
	if rules, _ := r.list("routeTables")[0].fields["routeRules"].([]any); r.nets() != 4 || len(rules) != 1 {
		t.Errorf("%d parts of the network, routes %v", r.nets(), rules)
	}
}

// While a server goes, its connection may be gone before it.
func TestOracleFindsWhatGoes(t *testing.T) {
	c, r := openOra(t)
	m, id := oraRunning(t, c)
	i := r.get("eu-frankfurt-1", "instances", id)
	i.fields["lifecycleState"], i.next = "TERMINATING", nil
	r.things = slices.DeleteFunc(r.things, func(t *oraThing) bool { return t.kind == "vnics" })
	if all, err := c.find(t.Context(), "gocker-a"); err != nil || len(all) != 1 || all[0].ID != m.ID || all[0].Running {
		t.Errorf("%+v %v", all, err)
	}
}

func TestOracleRemoveWithoutRights(t *testing.T) {
	// Oracle says "not found" also when the key may not see or do something. That must never count as gone.
	for _, forbid := range []string{"DELETE instances/", "GET instances/"} {
		c, r := openOra(t)
		m, _ := oraRunning(t, c)
		r.forbid = forbid
		if err := c.remove(t.Context(), m.ID); oraCode(err) != "key_rights" || len(r.costs()) == 0 {
			t.Errorf("%s: %v %v", forbid, err, r.costs())
		}
	}
}

func TestOracleKey(t *testing.T) {
	old := oraTyped(oraGood())
	old["key"] = string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(oraGood())}))
	if c, _ := oraTrial().open(t, old, nil); c.check(t.Context()) != nil {
		t.Error("the older form of a key is not read")
	}
	for name, change := range map[string]func(k key){
		"config":      func(k key) { k["config"] = "region=evil.example/\n" + k["config"] + "region=evil.example/x\n" },
		"key":         func(k key) { k["key"] = "ssh-rsa AAAA" },
		"compartment": func(k key) { k["compartment"] = "gocker" },
	} {
		k := oraTyped(oraGood())
		change(k)
		_, err := oracle.open(k, httptest.DefaultRemoteAddr, client())
		var told *core.Error
		if !errors.As(err, &told) || told.Field != name {
			t.Errorf("%s: %v", name, err)
		}
	}
}
