package rent

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/goccy/go-yaml"

	"github.com/boracomet/gocker/internal/core"
)

// ec2Replica answers as the API reference of EC2 and of the price list show it. Prices, names of regions and usage types
// are those of the public price list in December 2026.
type ec2Replica struct {
	t         *testing.T
	lock      sync.Mutex
	count     int
	instances []*ec2ReplicaServer
	volumes   []*ec2ReplicaDisk
	groups    []*ec2ReplicaGroup
	pages     map[string]int // how often a further page was asked for, by action

	full      map[string]bool // zones without capacity
	refuse    map[string]string
	noNet     bool
	keepDisks bool            // somebody switched "delete on termination" off
	closed    map[string]bool // regions the organisation shut
	slow      int             // requests the price list still turns away
	young     int             // times a new group is still unknown where servers are made
	late      int             // times a new server is still missing in the lists
	sharedBy  string          // somebody else's server uses the group
	snapshots []string        // made by people of this account
}

type ec2ReplicaServer struct {
	id, region, zone, kind, image, state, token, data, group, sent string
	tags                                                           map[string]string
	hidden                                                         int // questions until its ID is known everywhere
}

type ec2ReplicaDisk struct {
	id, region, server, state, kind, size string
	snapshot, source                      string
	goes                                  bool
	tags                                  map[string]string
}

type ec2ReplicaGroup struct {
	id, region, name string
	tags             map[string]string
	ports            []string
}

var ec2Good = key{"id": "AKIAIOSFODNN7EXAMPLE", "secret": "wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY"}

func ec2Copy(t *testing.T) *ec2Replica {
	return &ec2Replica{t: t, pages: map[string]int{}, full: map[string]bool{}, refuse: map[string]string{}, closed: map[string]bool{}}
}

func ec2Trial() trial {
	return trial{kind: ec2, good: ec2Good, wrong: key{"id": ec2Good["id"], "secret": "wrongXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY"},
		serve: func(t *testing.T) replica { return ec2Copy(t) }}
}

func TestEC2(t *testing.T) { ec2Trial().run(t) }

// ec2Open is a copy that a test can change, and the company in front of it.
func ec2Open(t *testing.T) (company, *ec2Replica) {
	c, r := ec2Trial().open(t, ec2Good, nil)
	return c, r.(*ec2Replica)
}

var ec2Scope = regexp.MustCompile(`^AWS4-HMAC-SHA256 Credential=([^/]+)/(\d{8})/([a-z0-9-]+)/(ec2|pricing)/aws4_request, SignedHeaders=([a-z0-9;-]+), Signature=[0-9a-f]{64}$`)

func ec2Body(r *http.Request) []byte {
	raw, _ := io.ReadAll(r.Body)
	r.Body = io.NopCloser(bytes.NewReader(raw))
	return raw
}

func (x *ec2Replica) orders(r *http.Request) bool {
	q, _ := url.ParseQuery(string(ec2Body(r)))
	return q.Get("Action") == "RunInstances" && q.Get("DryRun") != "true"
}

func (x *ec2Replica) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	x.lock.Lock()
	defer x.lock.Unlock()
	body := ec2Body(r)
	m := ec2Scope.FindStringSubmatch(r.Header.Get("Authorization"))
	if m == nil || r.Method != http.MethodPost || r.URL.Path != "/" {
		ec2No(w, 400, "IncompleteSignature", "The request signature does not conform to AWS standards.")
		return
	}
	at, err := time.Parse("20060102T150405Z", r.Header.Get("X-Amz-Date"))
	if err != nil || time.Since(at).Abs() > 15*time.Minute {
		ec2No(w, 400, "RequestExpired", "Request has expired.")
		return
	}
	again, _ := http.NewRequest(r.Method, "http://"+r.Host+"/", nil)
	for _, k := range []string{"Content-Type", "X-Amz-Target"} {
		if v := r.Header.Get(k); v != "" {
			again.Header.Set(k, v)
			if !slices.Contains(strings.Split(m[5], ";"), strings.ToLower(k)) {
				x.t.Errorf("%s is not signed", k)
			}
		}
	}
	ec2Sign(again, body, m[4], m[3], m[1], ec2Good["secret"], at)
	right := again.Header.Get("Authorization") == r.Header.Get("Authorization")
	if m[4] == "pricing" {
		x.pricing(w, r, m[3], m[1] == ec2Good["id"] && right, body)
		return
	}
	switch {
	case m[1] != ec2Good["id"]:
		ec2No(w, 401, "AuthFailure", "AWS was not able to validate the provided access credentials")
		return
	case !right:
		ec2No(w, 403, "SignatureDoesNotMatch", "The request signature we calculated does not match the signature you provided.")
		return
	}
	q, err := url.ParseQuery(string(body))
	if x.closed[m[3]] && q.Get("Action") != "DescribeRegions" {
		ec2No(w, 403, "UnauthorizedOperation", "You are not authorized to perform this operation.")
		return
	}
	if err != nil || r.Header.Get("Content-Type") != "application/x-www-form-urlencoded; charset=utf-8" || q.Get("Version") != "2016-11-15" {
		ec2No(w, 400, "InvalidParameter", "bad request")
		return
	}
	action := q.Get("Action")
	for k := range q {
		if !ec2Params[action].MatchString(k) && k != "Action" && k != "Version" {
			ec2No(w, 400, "UnknownParameter", "The parameter "+k+" is not recognized")
			return
		}
	}
	if code := x.refuse[action]; code != "" {
		status := 400
		switch code {
		case "UnauthorizedOperation":
			status = 403
		case "InternalError":
			status = 500
		}
		ec2No(w, status, code, "The company says "+code+".")
		return
	}
	x.act(w, action, m[3], q)
}

const ec2FilterParam = `Filter\.\d+\.(Name|Value\.\d+)`

// The parameters of every action, as the API reference lists them, as far as anybody could want them here.
var ec2Params = map[string]*regexp.Regexp{
	"DescribeRegions":               regexp.MustCompile(`^(AllRegions|DryRun|` + ec2FilterParam + `|RegionName\.\d+)$`),
	"DescribeInstanceTypes":         regexp.MustCompile(`^(DryRun|` + ec2FilterParam + `|InstanceType\.\d+|MaxResults|NextToken)$`),
	"DescribeInstanceTypeOfferings": regexp.MustCompile(`^(DryRun|` + ec2FilterParam + `|LocationType|MaxResults|NextToken)$`),
	"DescribeImages":                regexp.MustCompile(`^(DryRun|` + ec2FilterParam + `|ImageId\.\d+|IncludeDeprecated|MaxResults|NextToken|Owner\.\d+)$`),
	"DescribeSubnets":               regexp.MustCompile(`^(DryRun|` + ec2FilterParam + `|SubnetId\.\d+|MaxResults|NextToken)$`),
	"DescribeSecurityGroups":        regexp.MustCompile(`^(DryRun|` + ec2FilterParam + `|GroupId\.\d+|MaxResults|NextToken)$`),
	"DescribeInstances":             regexp.MustCompile(`^(DryRun|` + ec2FilterParam + `|InstanceId\.\d+|MaxResults|NextToken)$`),
	"DescribeSnapshots":             regexp.MustCompile(`^(DryRun|` + ec2FilterParam + `|SnapshotId\.\d+|Owner\.\d+|RestorableBy\.\d+|MaxResults|NextToken)$`),
	"DescribeVolumes":               regexp.MustCompile(`^(DryRun|` + ec2FilterParam + `|VolumeId\.\d+|MaxResults|NextToken)$`),
	"CreateSecurityGroup":           regexp.MustCompile(`^(DryRun|GroupName|GroupDescription|VpcId|TagSpecification\.\d+\.(ResourceType|Tag\.\d+\.(Key|Value)))$`),
	"AuthorizeSecurityGroupIngress": regexp.MustCompile(`^(DryRun|GroupId|IpPermissions\.\d+\.(IpProtocol|FromPort|ToPort|IpRanges\.\d+\.CidrIp))$`),
	"DeleteSecurityGroup":           regexp.MustCompile(`^(DryRun|GroupId)$`),
	"DeleteVolume":                  regexp.MustCompile(`^(DryRun|VolumeId)$`),
	"TerminateInstances":            regexp.MustCompile(`^(DryRun|InstanceId\.\d+)$`),
	"RunInstances": regexp.MustCompile(`^(DryRun|ImageId|InstanceType|MinCount|MaxCount|UserData|ClientToken|CreditSpecification\.CpuCredits|MetadataOptions\.(HttpTokens|HttpPutResponseHopLimit)` +
		`|NetworkInterface\.1\.(DeviceIndex|SubnetId|SecurityGroupId\.1|AssociatePublicIpAddress|DeleteOnTermination)` +
		`|BlockDeviceMapping\.1\.(DeviceName|Ebs\.(VolumeType|VolumeSize|DeleteOnTermination))|TagSpecification\.\d+\.(ResourceType|Tag\.\d+\.(Key|Value)))$`),
}

func ec2No(w http.ResponseWriter, status int, code, said string) {
	w.WriteHeader(status)
	fmt.Fprintf(w, "<Response><Errors><Error><Code>%s</Code><Message>%s</Message></Error></Errors><RequestID>ea966190-f9aa-478e-9ede-example</RequestID></Response>", code, said)
}

// matches applies the filters of a request to what a thing is. A star stands for any characters, a question mark for
// one or none, and an unknown filter is refused.
func ec2Matches(q url.Values, is map[string]string) (bool, error) {
	for n := 1; q.Has(fmt.Sprintf("Filter.%d.Name", n)); n++ {
		name := q.Get(fmt.Sprintf("Filter.%d.Name", n))
		value, known := is[name]
		if !known && !strings.HasPrefix(name, "tag:") {
			return false, errors.New(name)
		}
		hit := false
		for i := 1; q.Has(fmt.Sprintf("Filter.%d.Value.%d", n, i)); i++ {
			want := regexp.QuoteMeta(q.Get(fmt.Sprintf("Filter.%d.Value.%d", n, i)))
			want = strings.NewReplacer(`\*`, `.*`, `\?`, `.?`).Replace(want)
			hit = hit || known && regexp.MustCompile("^"+want+"$").MatchString(value)
		}
		if !hit {
			return false, nil
		}
	}
	return true, nil
}

func ec2TagsAs(tags map[string]string, is map[string]string) map[string]string {
	for k, v := range tags {
		is["tag:"+k] = v
	}
	return is
}

func ec2SentTags(q url.Values, what string) map[string]string {
	for n := 1; ; n++ {
		at := fmt.Sprintf("TagSpecification.%d.", n)
		if !q.Has(at + "ResourceType") {
			return nil
		}
		if q.Get(at+"ResourceType") != what {
			continue
		}
		out := map[string]string{}
		for i := 1; q.Has(fmt.Sprintf("%sTag.%d.Key", at, i)); i++ {
			out[q.Get(fmt.Sprintf("%sTag.%d.Key", at, i))] = q.Get(fmt.Sprintf("%sTag.%d.Value", at, i))
		}
		return out
	}
}

var ec2ReplicaRegions = [][3]string{{"us-east-1", "United States of America", "opt-in-not-required"}, {"eu-central-1", "Germany", "opt-in-not-required"}, {"mx-central-1", "Mexico", "opted-in"}}

// name, cores, memory in MiB, burstable, architecture, regions, local disk
var ec2ReplicaTypes = []struct {
	name          string
	cores, memory int
	burst         bool
	arch, regions string
}{
	{"t2.micro", 1, 1024, true, "x86_64", "us-east-1 eu-central-1"},
	{"t3.nano", 2, 512, true, "x86_64", "us-east-1 eu-central-1 mx-central-1"},
	{"t3.micro", 2, 1024, true, "x86_64", "us-east-1 eu-central-1 mx-central-1"},
	{"t4g.micro", 2, 1024, true, "arm64", "us-east-1 eu-central-1"},
	{"t9g.micro", 2, 1024, true, "arm64", "eu-central-1"},
	{"m5.large", 2, 8192, false, "x86_64", "us-east-1 eu-central-1 mx-central-1"},
	{"m6i.large", 2, 8192, false, "x86_64", "us-east-1 eu-central-1 mx-central-1"},
	{"m6id.large", 2, 8192, false, "x86_64", "eu-central-1"},
	{"m8i.large", 2, 8192, false, "x86_64", "eu-central-1"},
	{"m8i-flex.large", 2, 8192, false, "x86_64", "eu-central-1"},
	{"m9g.medium", 1, 4096, false, "arm64", "eu-central-1"},
	{"m8i.48xlarge", 192, 786432, false, "x86_64", "eu-central-1"},
	{"trn1.2xlarge", 8, 32768, false, "x86_64", "us-east-1"},
}

var ec2ReplicaImages = []struct{ id, owner, name, arch, made, root, state string }{
	{"ami-0a1", "099720109477", "ubuntu/images/hvm-ssd-gp3/ubuntu-resolute-26.04-amd64-server-20261101", "x86_64", "2026-11-01T07:12:19.000Z", "/dev/sda1", "available"},
	{"ami-0a2", "099720109477", "ubuntu/images/hvm-ssd-gp3/ubuntu-resolute-26.04-amd64-server-20261203", "x86_64", "2026-12-03T07:12:19.000Z", "/dev/sda1", "available"},
	{"ami-0a3", "099720109477", "ubuntu/images/hvm-ssd-gp3/ubuntu-resolute-26.04-arm64-server-20261203", "arm64", "2026-12-03T07:12:20.000Z", "/dev/sda1", "available"},
	{"ami-0a4", "099720109477", "ubuntu/images/hvm-ssd/ubuntu-jammy-22.04-amd64-server-20261118.1", "x86_64", "2026-11-18T02:00:00.000Z", "/dev/sda1", "available"},
	{"ami-0a5", "099720109477", "ubuntu/images/hvm-ssd-gp3/ubuntu-questing-25.10-amd64-server-20261118", "x86_64", "2026-11-18T02:00:00.000Z", "/dev/sda1", "available"},
	{"ami-0a6", "099720109477", "ubuntu-pro-server/images/hvm-ssd-gp3/ubuntu-resolute-26.04-amd64-pro-server-20261220", "x86_64", "2026-12-20T02:00:00.000Z", "/dev/sda1", "available"},
	{"ami-0d1", "136693071363", "debian-13-amd64-20261208-2689", "x86_64", "2026-12-08T10:00:00.000Z", "/dev/xvda", "available"},
	{"ami-0d2", "136693071363", "debian-13-arm64-20261208-2689", "arm64", "2026-12-08T10:00:00.000Z", "/dev/xvda", "available"},
	{"ami-0d3", "136693071363", "debian-13-backports-amd64-20261215-2696", "x86_64", "2026-12-15T10:00:00.000Z", "/dev/xvda", "available"},
	{"ami-0e1", "666666666666", "debian-13-amd64-20261224-9999", "x86_64", "2026-12-24T10:00:00.000Z", "/dev/xvda", "available"},
}

func (x *ec2Replica) id(kind string) string {
	x.count++
	return fmt.Sprintf("%s-%017x", kind, x.count)
}

// act does what one action of EC2 does.
func (x *ec2Replica) act(w http.ResponseWriter, action, region string, q url.Values) {
	var items []string
	list := func(set string, size int) {
		from, _ := strconv.Atoi(strings.TrimPrefix(q.Get("NextToken"), "token-"))
		if from > 0 {
			x.pages[action]++
		}
		to, next := min(from+size, len(items)), ""
		if to < len(items) {
			next = fmt.Sprintf("<nextToken>token-%d</nextToken>", to)
		}
		fmt.Fprintf(w, `<%sResponse xmlns="http://ec2.amazonaws.com/doc/2016-11-15/"><requestId>59dbff89-35bd-4eac-99ed-be587EXAMPLE</requestId><%s>%s</%s>%s</%sResponse>`,
			action, set, strings.Join(items[from:to], ""), set, next, action)
	}
	add := func(is map[string]string, format string, a ...any) bool {
		ok, err := ec2Matches(q, is)
		if err != nil {
			ec2No(w, 400, "InvalidParameterValue", "The filter '"+err.Error()+"' is invalid")
			return false
		}
		if ok {
			items = append(items, fmt.Sprintf("<item>"+format+"</item>", a...))
		}
		return true
	}
	done := func() {
		fmt.Fprintf(w, `<%sResponse xmlns="http://ec2.amazonaws.com/doc/2016-11-15/"><requestId>59dbff89-35bd-4eac-99ed-be587EXAMPLE</requestId><return>true</return></%sResponse>`, action, action)
	}
	switch action {
	case "DescribeRegions":
		for _, r := range ec2ReplicaRegions {
			if !add(map[string]string{"region-name": r[0]}, `<regionName>%s</regionName><regionEndpoint>ec2.%s.amazonaws.com</regionEndpoint><optInStatus>%s</optInStatus><geographySet><item><name>%s</name></item></geographySet>`, r[0], r[0], r[2], r[1]) {
				return
			}
		}
		list("regionInfo", 100)
	case "DescribeInstanceTypes":
		if n := q.Get("MaxResults"); n != "" && q.Has("InstanceType.1") {
			ec2No(w, 400, "InvalidParameterCombination", "MaxResults and InstanceType")
			return
		}
		for _, k := range ec2ReplicaTypes {
			if !strings.Contains(k.regions, region) || q.Has("InstanceType.1") && q.Get("InstanceType.1") != k.name {
				continue
			}
			if !add(map[string]string{"instance-type": k.name, "vcpu-info.default-vcpus": strconv.Itoa(k.cores), "bare-metal": "false"},
				`<instanceType>%s</instanceType><currentGeneration>true</currentGeneration><bareMetal>false</bareMetal><processorInfo><supportedArchitectures><item>%s</item></supportedArchitectures></processorInfo><vCpuInfo><defaultVCpus>%d</defaultVCpus><defaultCores>1</defaultCores></vCpuInfo><memoryInfo><sizeInMiB>%d</sizeInMiB></memoryInfo><burstablePerformanceSupported>%t</burstablePerformanceSupported>`,
				k.name, k.arch, k.cores, k.memory, k.burst) {
				return
			}
		}
		if q.Has("InstanceType.1") && len(items) == 0 {
			ec2No(w, 400, "InvalidInstanceType", "The following supplied instance types do not exist")
			return
		}
		list("instanceTypeSet", 2)
	case "DescribeInstanceTypeOfferings":
		if q.Get("LocationType") != "availability-zone" {
			ec2No(w, 400, "InvalidParameterValue", "this copy knows zones only")
			return
		}
		for _, k := range ec2ReplicaTypes {
			for _, z := range "bc" { // zone a never has any of them
				if strings.Contains(k.regions, region) && !add(map[string]string{"instance-type": k.name, "location": region + string(z)},
					`<instanceType>%s</instanceType><locationType>availability-zone</locationType><location>%s%c</location>`, k.name, region, z) {
					return
				}
			}
		}
		list("instanceTypeOfferingSet", 1)
	case "DescribeImages":
		for _, i := range ec2ReplicaImages {
			if i.owner != q.Get("Owner.1") && i.owner != q.Get("Owner.2") {
				continue
			}
			if !add(map[string]string{"name": i.name, "state": i.state}, `<imageId>%s</imageId><imageState>available</imageState><ownerId>%s</ownerId><architecture>%s</architecture><rootDeviceType>ebs</rootDeviceType><rootDeviceName>%s</rootDeviceName><creationDate>%s</creationDate><name>%s</name>`,
				i.id, i.owner, i.arch, i.root, i.made, i.name) {
				return
			}
		}
		list("imagesSet", 100)
	case "DescribeSubnets":
		for _, z := range "cab" {
			if x.noNet {
				break
			}
			if !add(map[string]string{"default-for-az": "true", "state": "available"}, `<subnetId>subnet-%s%c</subnetId><state>available</state><vpcId>vpc-%s</vpcId><availabilityZone>%s%c</availabilityZone><defaultForAz>true</defaultForAz><mapPublicIpOnLaunch>true</mapPublicIpOnLaunch>`,
				region, z, region, region, z) {
				return
			}
		}
		list("subnetSet", 100)
	case "DescribeSecurityGroups":
		for _, g := range x.groups {
			if g.region == region && !add(ec2TagsAs(g.tags, map[string]string{"group-name": g.name}), `<ownerId>123456789012</ownerId><groupId>%s</groupId><groupName>%s</groupName><vpcId>vpc-%s</vpcId>`, g.id, g.name, region) {
				return
			}
		}
		list("securityGroupInfo", 100)
	case "CreateSecurityGroup":
		if q.Get("GroupName") == "" || q.Get("GroupDescription") == "" || q.Get("VpcId") != "vpc-"+region {
			ec2No(w, 400, "MissingParameter", "The request must contain GroupName, GroupDescription and a VPC that exists")
			return
		}
		for _, g := range x.groups {
			if g.region == region && g.name == q.Get("GroupName") {
				ec2No(w, 400, "InvalidGroup.Duplicate", "The security group already exists")
				return
			}
		}
		g := &ec2ReplicaGroup{id: x.id("sg"), region: region, name: q.Get("GroupName"), tags: ec2SentTags(q, "security-group")}
		x.groups = append(x.groups, g)
		fmt.Fprintf(w, `<CreateSecurityGroupResponse xmlns="http://ec2.amazonaws.com/doc/2016-11-15/"><requestId>x</requestId><return>true</return><groupId>%s</groupId></CreateSecurityGroupResponse>`, g.id)
	case "AuthorizeSecurityGroupIngress":
		g := x.group(region, q.Get("GroupId"))
		if g == nil {
			ec2No(w, 400, "InvalidGroup.NotFound", "The security group does not exist")
			return
		}
		if len(g.ports) > 0 {
			ec2No(w, 400, "InvalidPermission.Duplicate", "the specified rule already exists")
			return
		}
		for n := 1; q.Has(fmt.Sprintf("IpPermissions.%d.IpProtocol", n)); n++ {
			at := fmt.Sprintf("IpPermissions.%d.", n)
			g.ports = append(g.ports, strings.Join([]string{q.Get(at + "IpProtocol"), q.Get(at + "FromPort"), q.Get(at + "ToPort"), q.Get(at + "IpRanges.1.CidrIp")}, " "))
		}
		done()
	case "DeleteSecurityGroup":
		g := x.group(region, q.Get("GroupId"))
		if g == nil {
			ec2No(w, 400, "InvalidGroup.NotFound", "The security group does not exist")
			return
		}
		if x.sharedBy != "" || slices.ContainsFunc(x.instances, func(i *ec2ReplicaServer) bool { return i.group == g.id && i.state != "terminated" }) {
			ec2No(w, 400, "DependencyViolation", "resource "+g.id+" has a dependent object")
			return
		}
		x.groups = slices.DeleteFunc(x.groups, func(o *ec2ReplicaGroup) bool { return o == g })
		done()
	case "RunInstances":
		x.launch(w, region, q)
	case "DescribeInstances":
		if q.Has("MaxResults") && q.Has("InstanceId.1") {
			ec2No(w, 400, "InvalidParameterCombination", "The parameter instancesSet cannot be used with the parameter maxResults")
			return
		}
		for _, i := range x.instances {
			if i.region == region && x.late > 0 && !q.Has("InstanceId.1") {
				x.late--
				continue
			}
			if i.region != region || q.Has("InstanceId.1") && q.Get("InstanceId.1") != i.id {
				continue
			}
			if q.Has("InstanceId.1") && i.hidden > 0 {
				i.hidden--
				break
			}
			address := ""
			if i.state == "running" {
				address = "<ipAddress>54.194.252.215</ipAddress>"
			}
			if !add(ec2TagsAs(i.tags, map[string]string{"instance-state-name": i.state, "client-token": i.token}), `<reservationId>r-1</reservationId><groupSet/><instancesSet><item><instanceId>%s</instanceId><instanceState><code>0</code><name>%s</name></instanceState>%s</item></instancesSet>`, i.id, i.state, address) {
				return
			}
			switch i.state {
			case "pending":
				i.state = "running"
			case "shutting-down":
				i.state = "terminated"
				for _, v := range x.volumes {
					if v.server == i.id {
						if v.state = "available"; v.goes {
							v.state = "deleted"
						}
					}
				}
			}
		}
		if q.Has("InstanceId.1") && len(items) == 0 {
			ec2No(w, 400, "InvalidInstanceID.NotFound", "The instance ID '"+q.Get("InstanceId.1")+"' does not exist")
			return
		}
		list("reservationSet", 1)
	case "TerminateInstances":
		for _, i := range x.instances {
			if i.region == region && i.id == q.Get("InstanceId.1") {
				if i.state != "terminated" {
					i.state = "shutting-down"
				}
				fmt.Fprintf(w, `<TerminateInstancesResponse xmlns="http://ec2.amazonaws.com/doc/2016-11-15/"><requestId>x</requestId><instancesSet><item><instanceId>%s</instanceId><currentState><code>32</code><name>shutting-down</name></currentState></item></instancesSet></TerminateInstancesResponse>`, i.id)
				return
			}
		}
		ec2No(w, 400, "InvalidInstanceID.NotFound", "The instance ID does not exist")
	case "DescribeVolumes":
		for _, v := range x.volumes {
			if v.region != region || v.state == "deleted" || slices.ContainsFunc(x.instances, func(i *ec2ReplicaServer) bool { return i.id == v.server && i.hidden > 0 }) {
				continue
			}
			source, at := "", ""
			if v.source != "" {
				source = "<sourceVolumeId>" + v.source + "</sourceVolumeId>"
			}
			if v.state == "in-use" {
				at = "<item><volumeId>" + v.id + "</volumeId><instanceId>" + v.server + "</instanceId><status>attached</status></item>"
			}
			if !add(ec2TagsAs(v.tags, map[string]string{"status": v.state}), `<volumeId>%s</volumeId><size>%s</size><snapshotId>%s</snapshotId>%s<status>%s</status><attachmentSet>%s</attachmentSet>`, v.id, v.size, v.snapshot, source, v.state, at) {
				return
			}
		}
		list("volumeSet", 1)
	case "DescribeSnapshots":
		if q.Get("Owner.1") != "self" {
			ec2No(w, 400, "InvalidParameterValue", "this copy knows the snapshots of this account only")
			return
		}
		for _, id := range x.snapshots {
			if !add(map[string]string{"snapshot-id": id}, `<snapshotId>%s</snapshotId><ownerId>123456789012</ownerId>`, id) {
				return
			}
		}
		list("snapshotSet", 100)
	case "DeleteVolume":
		for _, v := range x.volumes {
			if v.region == region && v.id == q.Get("VolumeId") && v.state != "deleted" {
				if v.state != "available" {
					ec2No(w, 400, "VolumeInUse", "Volume is currently attached")
					return
				}
				v.state = "deleted"
				done()
				return
			}
		}
		ec2No(w, 400, "InvalidVolume.NotFound", "The volume does not exist.")
	default:
		ec2No(w, 400, "InvalidAction", "The action "+action+" is not valid for this web service.")
	}
}

func (x *ec2Replica) group(region, id string) *ec2ReplicaGroup {
	for _, g := range x.groups {
		if g.region == region && g.id == id {
			return g
		}
	}
	return nil
}

// ec2Sent is what has to be the same when a token is used again: everything except the zone.
func ec2Sent(q url.Values) string {
	q = maps.Clone(q)
	q.Del("NetworkInterface.1.SubnetId")
	return q.Encode()
}

func (x *ec2Replica) launch(w http.ResponseWriter, region string, q url.Values) {
	for _, k := range []string{"ImageId", "MinCount", "MaxCount"} {
		if q.Get(k) == "" {
			ec2No(w, 400, "MissingParameter", "The request must contain the parameter "+k)
			return
		}
	}
	if q.Get("DryRun") == "true" {
		ec2No(w, 412, "DryRunOperation", "Request would have succeeded, but DryRun flag is set.")
		return
	}
	bad := func(code, said string) { ec2No(w, 400, code, said) }
	zone := strings.TrimPrefix(q.Get("NetworkInterface.1.SubnetId"), "subnet-")
	if !strings.HasPrefix(zone, region) || len(zone) != len(region)+1 {
		bad("InvalidSubnetID.NotFound", "The subnet ID does not exist")
		return
	}
	for _, i := range x.instances {
		if i.region == region && i.zone == zone && i.token != "" && i.token == q.Get("ClientToken") {
			if i.sent != ec2Sent(q) {
				bad("IdempotentParameterMismatch", "Arguments on this idempotent request are inconsistent with arguments used in previous request(s).")
				return
			}
			x.started(w, i)
			return
		}
	}
	image := slices.IndexFunc(ec2ReplicaImages, func(i struct{ id, owner, name, arch, made, root, state string }) bool {
		return i.id == q.Get("ImageId")
	})
	size := slices.IndexFunc(ec2ReplicaTypes, func(k struct {
		name          string
		cores, memory int
		burst         bool
		arch, regions string
	}) bool {
		return k.name == q.Get("InstanceType") && strings.Contains(k.regions, region)
	})
	data, err := base64.StdEncoding.DecodeString(q.Get("UserData"))
	switch {
	case image < 0:
		bad("InvalidAMIID.NotFound", "The image id does not exist")
	case size < 0 || strings.HasSuffix(zone, "a"):
		bad("Unsupported", "Your requested instance type is not supported in your requested Availability Zone.")
	case ec2ReplicaImages[image].arch != ec2ReplicaTypes[size].arch:
		bad("InvalidParameterValue", "The architecture of the specified instance type does not match the architecture of the specified AMI.")
	case q.Has("CreditSpecification.CpuCredits") && !ec2ReplicaTypes[size].burst:
		bad("InvalidParameterCombination", "The T2/T3 credit specification is not supported here.")
	case x.group(region, q.Get("NetworkInterface.1.SecurityGroupId.1")) == nil:
		bad("InvalidGroup.NotFound", "The security group does not exist")
	case x.young > 0:
		x.young--
		bad("InvalidGroup.NotFound", "The security group does not exist")
	case err != nil || len(data) > 16384:
		bad("InvalidParameterValue", "User data is limited to 16384 bytes")
	case x.full[zone]:
		ec2No(w, 500, "InsufficientInstanceCapacity", "We currently do not have sufficient capacity in the Availability Zone you requested.")
	default:
		i := &ec2ReplicaServer{id: x.id("i"), region: region, zone: zone, kind: q.Get("InstanceType"), image: q.Get("ImageId"), state: "pending", token: q.Get("ClientToken"),
			data: q.Get("UserData"), group: q.Get("NetworkInterface.1.SecurityGroupId.1"), sent: ec2Sent(q), tags: ec2SentTags(q, "instance"), hidden: 2}
		x.instances = append(x.instances, i)
		if q.Get("BlockDeviceMapping.1.DeviceName") != ec2ReplicaImages[image].root {
			x.t.Errorf("the disk is not the one the system is on: %v", q)
		}
		if ec2ReplicaTypes[size].burst && q.Get("CreditSpecification.CpuCredits") != "standard" {
			x.t.Error("a burstable server may cost more than its price")
		}
		if q.Get("MetadataOptions.HttpTokens") != "required" || q.Get("MetadataOptions.HttpPutResponseHopLimit") != "1" {
			x.t.Error("apps in containers can read the script of the first start")
		}
		if q.Get("NetworkInterface.1.AssociatePublicIpAddress") != "true" {
			x.t.Error("no public address")
		}
		x.volumes = append(x.volumes, &ec2ReplicaDisk{id: x.id("vol"), region: region, server: i.id, snapshot: "snap-of-" + i.image, state: "in-use", kind: q.Get("BlockDeviceMapping.1.Ebs.VolumeType"),
			size: q.Get("BlockDeviceMapping.1.Ebs.VolumeSize"), goes: q.Get("BlockDeviceMapping.1.Ebs.DeleteOnTermination") == "true" && !x.keepDisks, tags: ec2SentTags(q, "volume")})
		x.started(w, i)
	}
}

func (x *ec2Replica) started(w http.ResponseWriter, i *ec2ReplicaServer) {
	fmt.Fprintf(w, `<RunInstancesResponse xmlns="http://ec2.amazonaws.com/doc/2016-11-15/"><requestId>x</requestId><reservationId>r-1</reservationId><ownerId>123456789012</ownerId><groupSet/><instancesSet><item><instanceId>%s</instanceId><imageId>%s</imageId><instanceState><code>0</code><name>%s</name></instanceState><dnsName/><networkInterfaceSet><item><groupSet><item><groupId>%s</groupId></item></groupSet></item></networkInterfaceSet></item></instancesSet></RunInstancesResponse>`,
		i.id, i.image, i.state, i.group)
}

func (x *ec2Replica) got(t *testing.T, w wish) {
	x.lock.Lock()
	defer x.lock.Unlock()
	if len(x.instances) != 1 || len(x.volumes) != 1 || len(x.groups) != 1 {
		t.Fatalf("%d servers, %d disks, %d groups", len(x.instances), len(x.volumes), len(x.groups))
	}
	i, v, g := x.instances[0], x.volumes[0], x.groups[0]
	if i.region != w.Place || i.kind != w.Size || i.token != w.Mark || i.tags["gocker"] != w.Mark || i.tags["Name"] != w.Name {
		t.Errorf("server %+v", i)
	}
	if v.tags["gocker"] != w.Mark || v.kind != "gp3" || v.size != "40" {
		t.Errorf("disk %+v", v)
	}
	if want := []string{"tcp 22 22 0.0.0.0/0", "tcp 80 80 0.0.0.0/0", "tcp 443 443 0.0.0.0/0"}; g.id != i.group || !slices.Equal(g.ports, want) {
		t.Errorf("group %+v", g)
	}
	raw, _ := base64.StdEncoding.DecodeString(i.data)
	key, script := ec2ReadStart(t, raw)
	if key != w.Key || script != w.Script {
		t.Errorf("first start:\n%s", raw)
	}
}

// ec2ReadStart reads user data the way cloud-init describes its archives.
func ec2ReadStart(t *testing.T, raw []byte) (key, script string) {
	t.Helper()
	var parts []struct{ Type, Content string }
	if !bytes.HasPrefix(raw, []byte("#cloud-config-archive\n")) {
		t.Fatalf("cloud-init does not know this: %s", raw)
	}
	for _, b := range raw {
		if b != '\n' && (b < ' ' || b > '~') {
			t.Errorf("the byte %x is not safe in YAML", b)
		}
	}
	if err := yaml.Unmarshal(raw, &parts); err != nil || len(parts) != 2 || parts[0].Type != "text/cloud-config" || parts[1].Type != "text/x-shellscript" {
		t.Fatalf("%v %+v", err, parts)
	}
	var config struct {
		Keys []string `yaml:"ssh_authorized_keys"`
		Root *bool    `yaml:"disable_root"`
	}
	if err := yaml.Unmarshal([]byte(parts[0].Content), &config); err != nil || !strings.HasPrefix(parts[0].Content, "#cloud-config\n") || len(config.Keys) != 1 || config.Root == nil || *config.Root {
		t.Fatalf("%v %s", err, parts[0].Content)
	}
	return config.Keys[0], parts[1].Content
}

func (x *ec2Replica) costs() (out []string) {
	x.lock.Lock()
	defer x.lock.Unlock()
	for _, i := range x.instances {
		if i.state != "terminated" && i.state != "shutting-down" {
			out = append(out, "server "+i.id, "address of "+i.id)
		}
	}
	for _, v := range x.volumes {
		if v.state != "deleted" {
			out = append(out, "disk "+v.id)
		}
	}
	return out
}

// ec2Product is one entry of the price list.
func ec2Product(service, region, place, usage, unit, usd string, more ...string) (map[string]string, string) {
	is := map[string]string{"servicecode": service, "location": place, "locationType": "AWS Region", "regionCode": region, "usagetype": usage}
	for i := 0; i < len(more); i += 2 {
		is[more[i]] = more[i+1]
	}
	dimension := func(usd string) map[string]any {
		return map[string]any{"priceDimensions": map[string]any{"SKU.X.6YS6EN2CT7": map[string]any{"unit": unit, "endRange": "Inf", "beginRange": "0", "description": usage, "appliesTo": []string{}, "rateCode": "SKU.X.6YS6EN2CT7", "pricePerUnit": map[string]string{"USD": usd}}},
			"sku": "SKU", "effectiveDate": "2026-12-01T00:00:00Z", "offerTermCode": "X", "termAttributes": map[string]string{}}
	}
	raw, _ := json.Marshal(map[string]any{"product": map[string]any{"productFamily": "x", "attributes": is, "sku": "SKU"}, "serviceCode": service, "version": "20261224", "publicationDate": "2026-12-24T00:00:00Z",
		"terms": map[string]any{"OnDemand": map[string]any{"SKU.JRTCKXETXF": dimension(usd)}, "Reserved": map[string]any{"SKU.38NPMPTW36": dimension("0.0001000000")}}})
	return is, string(raw)
}

func (x *ec2Replica) pricing(w http.ResponseWriter, r *http.Request, region string, right bool, body []byte) {
	no := func(code, said string) {
		w.WriteHeader(400)
		fmt.Fprintf(w, `{"__type":"com.amazonaws.pricing#%s","message":%q}`, code, said)
	}
	var in struct {
		ServiceCode, FormatVersion, NextToken string
		Filters                               []struct{ Field, Type, Value string }
		MaxResults                            int
	}
	if json.Unmarshal(body, &in) != nil || r.Header.Get("X-Amz-Target") != "AWSPriceListService.GetProducts" || r.Header.Get("Content-Type") != "application/x-amz-json-1.1" || region != "us-east-1" {
		no("InvalidParameterException", "bad request")
		return
	}
	if !right {
		no("UnrecognizedClientException", "The security token included in the request is invalid.")
		return
	}
	if code := x.refuse["GetProducts"]; code != "" {
		no(code, "User is not authorized to perform: pricing:GetProducts")
		return
	}
	if x.slow > 0 {
		x.slow--
		no("ThrottlingException", "Rate exceeded")
		return
	}
	for _, f := range in.Filters {
		if !regexp.MustCompile(`^[a-zA-Z0-9 %&()+,./:;<>=_-]+$`).MatchString(f.Value) || len(f.Value) > 1024 || f.Field == "" {
			no("InvalidParameterException", "bad filter")
			return
		}
	}
	var hits []string
	offer := func(is map[string]string, raw string) {
		for _, f := range in.Filters {
			have, want := strings.ToLower(is[f.Field]), strings.ToLower(f.Value)
			ok := false
			switch f.Type {
			case "TERM_MATCH", "EQUALS":
				ok = have == want
			case "CONTAINS":
				ok = strings.Contains(have, want)
			case "ANY_OF":
				ok = slices.Contains(strings.Split(want, ","), have)
			}
			if !ok {
				return
			}
		}
		if is["servicecode"] == in.ServiceCode {
			hits = append(hits, raw)
		}
	}
	for _, p := range []struct{ region, place, front, disk string }{
		{"us-east-1", "US East (N. Virginia)", "", "0.0800000000"}, {"eu-central-1", "EU (Frankfurt)", "EUC1-", "0.0952000000"}, {"mx-central-1", "Mexico (Central)", "MXC1-", "0.0840000000"},
	} {
		offer(ec2Product("AmazonVPC", p.region, p.place, p.front+"PublicIPv4:IdleAddress", "Hrs", "0.0070000000", "group", "VPCPublicIPv4Address"))
		offer(ec2Product("AmazonVPC", p.region, p.place, p.front+"PublicIPv4:InUseAddress", "Hrs", "0.0050000000", "group", "VPCPublicIPv4Address"))
		offer(ec2Product("AmazonEC2", p.region, p.place, p.front+"EBS:VolumeUsage.MULTI_AZ_1.gp3", "GB-Mo", "0.1904000000", "volumeApiName", "gp3"))
		offer(ec2Product("AmazonEC2", p.region, p.place, p.front+"EBS:VolumeUsage.gp3a", "GB-Mo", "0.0100000000", "volumeApiName", "gp3a"))
		offer(ec2Product("AmazonEC2", p.region, p.place, p.front+"EBS:VolumeUsage.gp3", "GB-Mo", p.disk, "volumeApiName", "gp3"))
		for _, k := range ec2ReplicaTypes {
			usd := map[string]string{"t3.micro": "0.0120000000", "t4g.micro": "0.0096000000", "t9g.micro": "0.0119000000", "m8i.large": "0.1267900000", "m8i-flex.large": "0.1204500000", "m6i.large": "0.1150000000", "m9g.medium": "0.0586100000", "m5.large": "0.1150000000"}[k.name]
			if usd == "" || !strings.Contains(k.regions, p.region) {
				continue
			}
			for _, d := range []struct{ usage, usd, system, tenancy, state string }{
				{"BoxUsage:", "0.0001000000", "Linux", "Shared", "Used"}, // two prices for the same thing: the higher one counts
				{"BoxUsage:", "0.0212000000", "Windows", "Shared", "Used"}, {"DedicatedUsage:", "0.0999000000", "Linux", "Dedicated", "Used"},
				{"Reservation:", "0.0000000000", "Linux", "Shared", "AllocatedCapacityReservation"}, {"BoxUsage:", usd, "Linux", "Shared", "Used"},
			} {
				offer(ec2Product("AmazonEC2", p.region, p.place, p.front+d.usage+k.name, "Hrs", d.usd, "instanceType", k.name, "operatingSystem", d.system,
					"tenancy", d.tenancy, "capacitystatus", d.state, "preInstalledSw", "NA", "marketoption", "OnDemand", "instanceFamily", "General purpose"))
			}
		}
	}
	from, _ := strconv.Atoi(in.NextToken)
	if from > 0 {
		x.pages["GetProducts"]++
	}
	to := min(from+min(in.MaxResults, 2), len(hits))
	out := map[string]any{"FormatVersion": "aws_v1", "PriceList": hits[from:to]}
	if to < len(hits) {
		out["NextToken"] = strconv.Itoa(to)
	}
	_ = json.NewEncoder(w).Encode(out)
}

// The example in "Create a signed AWS API request" of the IAM user guide.
func TestEC2Sign(t *testing.T) {
	r, _ := http.NewRequest("GET", "https://iam.amazonaws.com/?Action=ListUsers&Version=2010-05-08", nil)
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded; charset=utf-8")
	ec2Sign(r, nil, "iam", "us-east-1", "AKIDEXAMPLE", "wJalrXUtnFEMI/K7MDENG+bPxRfiCYEXAMPLEKEY", time.Date(2015, 8, 30, 12, 36, 0, 0, time.UTC))
	want := "AWS4-HMAC-SHA256 Credential=AKIDEXAMPLE/20150830/us-east-1/iam/aws4_request, SignedHeaders=content-type;host;x-amz-date, Signature=5d672d79c15b13162d9279b0855cfba6789a8edb4c82c400e06b5924a6f2b5d7"
	if got := r.Header.Get("Authorization"); got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
}

func TestEC2Hosts(t *testing.T) {
	c, _ := ec2.open(ec2Good, ec2.Base, nil)
	if got := c.(*ec2API).wire("ec2", "eu-central-1").base; got != "https://ec2.eu-central-1.amazonaws.com" {
		t.Error(got)
	}
	if got := c.(*ec2API).wire("pricing", ec2Home).base; got != "https://api.pricing.us-east-1.amazonaws.com" {
		t.Error(got)
	}
}

func TestEC2Offers(t *testing.T) {
	c, r := ec2Open(t)
	r.slow = 3
	o, err := c.offers(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	o.tidy()
	sizes := map[string]Size{}
	for _, s := range o.Sizes {
		sizes[s.ID] = s
	}
	// 730 hours of server and address, and 40 GB of disk.
	for _, x := range []struct{ size, place, month, hour string }{
		{"t3.micro", "eu-central-1", "16.22", "0.0222"}, // 730 × (0.012 + 0.005) + 40 × 0.0952 = 16.218
		{"t3.micro", "us-east-1", "15.61", "0.0214"},    // 730 × 0.017 + 40 × 0.08 = 15.61
		{"m8i.large", "eu-central-1", "100.01", "0.1370"},
		{"t2.micro", "eu-central-1", "", ""},
		{"m5.large", "eu-central-1", "", ""},
		{"m6i.large", "eu-central-1", "", ""}, // a newer generation is there
		{"m6i.large", "us-east-1", "90.80", "0.1244"},
		{"m9g.medium", "us-east-1", "", ""},
	} {
		if got := sizes[x.size].Prices[x.place]; got != (Price{Month: x.month, Hour: x.hour}) {
			t.Errorf("%s at %s: %+v", x.size, x.place, got)
		}
	}
	var names []string
	for _, s := range o.Sizes {
		names = append(names, s.ID)
	}
	slices.Sort(names)
	if want := []string{"m6i.large", "m8i-flex.large", "m8i.large", "m9g.medium", "t3.micro", "t4g.micro", "t9g.micro"}; !slices.Equal(names, want) {
		t.Errorf("sizes %v", names)
	}
	if s := sizes["m9g.medium"]; s.Arch != "arm64" || s.Cores != 1 || s.Memory != 4*gb || s.Disk != 40*gb || !s.Own {
		t.Errorf("%+v", s)
	}
	if sizes["t3.micro"].Own || sizes["m8i-flex.large"].Own || sizes["t3.micro"].Arch != "amd64" {
		t.Error("shared cores")
	}
	if want := []Place{{"eu-central-1", "EU (Frankfurt)", "DE"}, {"mx-central-1", "Mexico (Central)", "MX"}, {"us-east-1", "US East (N. Virginia)", "US"}}; !slices.Equal(o.Places, want) {
		t.Errorf("places %+v", o.Places)
	}
	var systems []string
	for _, s := range o.Systems {
		systems = append(systems, s.ID)
	}
	if want := []string{"ubuntu-26.04", "ubuntu-22.04", "debian-13"}; !slices.Equal(systems, want) {
		t.Errorf("systems %v", systems)
	}
	if r.pages["GetProducts"] == 0 || r.pages["DescribeInstanceTypes"] == 0 {
		t.Errorf("further pages were not read: %v", r.pages)
	}
}

func ec2Wish(size, place, system string) wish {
	w := ordered
	w.Size, w.Place, w.System = size, place, system
	return w
}

func ec2Code(err error) string {
	var told *core.Error
	if errors.As(err, &told) {
		return told.Code
	}
	return fmt.Sprint(err)
}

func TestEC2Key(t *testing.T) {
	c, _ := ec2Trial().open(t, key{"id": "AKIAI44QH8DHBEXAMPLE", "secret": "x"}, nil)
	if err := c.check(t.Context()); ec2Code(err) != "bad_key" {
		t.Error(err)
	}
	for _, action := range []string{"RunInstances", "DescribeRegions"} {
		c, r := ec2Open(t)
		r.refuse[action] = "UnauthorizedOperation"
		if err := c.check(t.Context()); ec2Code(err) != "key_rights" {
			t.Errorf("%s: %v", action, err)
		}
	}
	c, r := ec2Open(t)
	r.refuse["GetProducts"] = "AccessDeniedException"
	if err := c.check(t.Context()); ec2Code(err) != "key_rights" {
		t.Error(err)
	}
	for code, want := range map[string]string{"OptInRequired": "account_payment", "PendingVerification": "company_refused", "InternalError": "company_away", "VPCIdNotSpecified": "<nil>"} {
		c, r := ec2Open(t)
		r.refuse["RunInstances"] = code
		if err := c.check(t.Context()); ec2Code(err) != want {
			t.Errorf("%s: %v", code, err)
		}
	}
	if !json.Valid([]byte(ec2Policy)) {
		t.Error("the policy is no JSON")
	}
}

func TestEC2SystemAndDisk(t *testing.T) {
	for _, x := range [][3]string{{"t9g.micro", "ubuntu-26.04", "ami-0a3"}, {"m8i.large", "ubuntu-26.04", "ami-0a2"}, {"t3.micro", "debian-13", "ami-0d1"}, {"m9g.medium", "debian-13", "ami-0d2"}} {
		c, r := ec2Open(t)
		if _, err := c.create(t.Context(), ec2Wish(x[0], "eu-central-1", x[1])); err != nil {
			t.Fatal(err)
		}
		if r.instances[0].image != x[2] {
			t.Errorf("%v got %s", x, r.instances[0].image)
		}
	}
}

func TestEC2FirstStart(t *testing.T) {
	w := ordered
	w.Script = "#!/bin/sh\nprintf '%s' \"ü ş 😀 \\ \t <&> {{x}} --// \x7f\u0085\u2028\ufeff\"\r\n: # no line at the end"
	w.Key = `ssh-ed25519 AAAA+/= "Ayşe's" #1: key`
	if key, script := ec2ReadStart(t, ec2FirstStart(w)); key != w.Key || script != w.Script {
		t.Errorf("%q\n%q", key, script)
	}
}

// One zone is sold out, then all.
func TestEC2SoldOut(t *testing.T) {
	c, r := ec2Open(t)
	r.full["eu-central-1b"] = true
	w := ec2Wish("t3.micro", "eu-central-1", "ubuntu-26.04")
	if _, err := c.create(t.Context(), w); err != nil || r.instances[0].zone != "eu-central-1c" {
		t.Fatalf("%v", err)
	}
	c, r = ec2Open(t)
	r.full["eu-central-1b"], r.full["eu-central-1c"] = true, true
	if _, err := c.create(t.Context(), w); ec2Code(err) != "sold_out" {
		t.Error(err)
	}
	if len(r.costs()) > 0 || len(r.groups) > 0 {
		t.Errorf("left behind: %v, %d groups", r.costs(), len(r.groups))
	}
	if _, err := c.create(t.Context(), ec2Wish("m9g.medium", "us-east-1", "ubuntu-26.04")); err == nil {
		t.Error("a size that is not there")
	}
}

func TestEC2Refusals(t *testing.T) {
	for code, want := range map[string]string{"InvalidInstanceType": "sold_out", "InsufficientFreeAddressesInSubnet": "sold_out", "DefaultVpcDoesNotExist": "no_default_network", "VcpuLimitExceeded": "account_limit", "InstanceLimitExceeded": "account_limit", "OptInRequired": "account_payment", "UnauthorizedOperation": "key_rights", "PendingVerification": "company_refused"} {
		c, r := ec2Open(t)
		r.refuse["RunInstances"] = code
		_, err := c.create(t.Context(), ec2Wish("t3.micro", "eu-central-1", "ubuntu-26.04"))
		if ec2Code(err) != want {
			t.Errorf("%s: %v", code, err)
		}
		if len(r.groups) > 0 {
			t.Errorf("%s: the group stayed", code)
		}
	}
	c, r := ec2Open(t)
	r.noNet = true
	if _, err := c.create(t.Context(), ec2Wish("t3.micro", "eu-central-1", "ubuntu-26.04")); ec2Code(err) != "no_default_network" {
		t.Error(err)
	}
	c, r = ec2Open(t)
	r.refuse["AuthorizeSecurityGroupIngress"] = "UnauthorizedOperation"
	if _, err := c.create(t.Context(), ec2Wish("t3.micro", "eu-central-1", "ubuntu-26.04")); ec2Code(err) != "key_rights" || len(r.groups) > 0 || len(r.instances) > 0 {
		t.Errorf("%v, %d groups", err, len(r.groups))
	}
}

// A new group is not known everywhere at once.
func TestEC2YoungGroup(t *testing.T) {
	c, r := ec2Open(t)
	r.young = 2
	if _, err := c.create(t.Context(), ec2Wish("t3.micro", "eu-central-1", "ubuntu-26.04")); err != nil || len(r.instances) != 1 {
		t.Errorf("%v, %d servers", err, len(r.instances))
	}
}

// After an unclear answer nothing is tried in another zone, and a second order with the same mark opens no second
// server.
func TestEC2OnlyOnce(t *testing.T) {
	c, r := ec2Open(t)
	w := ec2Wish("t3.micro", "eu-central-1", "ubuntu-26.04")
	r.refuse["RunInstances"] = "InternalError"
	if _, err := c.create(t.Context(), w); ec2Code(err) != "company_away" || len(r.groups) != 1 {
		t.Fatalf("%v, %d groups", err, len(r.groups))
	}
	delete(r.refuse, "RunInstances")
	a, err := c.create(t.Context(), w)
	if err != nil {
		t.Fatal(err)
	}
	b, err := c.create(t.Context(), w)
	if err != nil || a.ID != b.ID || len(r.instances) != 1 || len(r.groups) != 1 {
		t.Errorf("%+v %+v %v, %d servers, %d groups", a, b, err, len(r.instances), len(r.groups))
	}
}

func TestEC2FindLate(t *testing.T) {
	c, r := ec2Open(t)
	w := ec2Wish("t3.micro", "eu-central-1", "ubuntu-26.04")
	if _, err := c.create(t.Context(), w); err != nil {
		t.Fatal(err)
	}
	r.late = 2
	if all, err := c.find(t.Context(), w.Mark); err != nil || len(all) != 1 {
		t.Errorf("%+v %v", all, err)
	}
}

func TestEC2FindEverywhere(t *testing.T) {
	c, r := ec2Open(t)
	w := ec2Wish("t3.micro", "eu-central-1", "ubuntu-26.04")
	if _, err := c.create(t.Context(), w); err != nil {
		t.Fatal(err)
	}
	// Two more of the same mark, so that the list has several pages.
	for range 2 {
		again := *r.instances[0]
		again.id = r.id("i")
		r.instances = append(r.instances, &again)
	}
	w.Place = "us-east-1"
	if _, err := c.create(t.Context(), w); err != nil {
		t.Fatal(err)
	}
	r.closed["mx-central-1"] = true
	if all, err := c.find(t.Context(), w.Mark); err != nil || len(all) != 4 || r.pages["DescribeInstances"] == 0 {
		t.Errorf("%+v %v", all, err)
	}
	r.closed["eu-central-1"], r.closed["us-east-1"] = true, true
	if _, err := c.find(t.Context(), w.Mark); ec2Code(err) != "key_rights" {
		t.Errorf("a key that may see nothing finds nothing: %v", err)
	}
}

func TestEC2RemoveEverything(t *testing.T) {
	c, r := ec2Open(t)
	r.keepDisks = true
	w := ec2Wish("t3.micro", "eu-central-1", "ubuntu-26.04")
	m, err := c.create(t.Context(), w)
	if err != nil {
		t.Fatal(err)
	}
	other := &ec2ReplicaDisk{id: "vol-other", region: "eu-central-1", state: "available", tags: map[string]string{"gocker": "gocker-another"}}
	r.volumes = append(r.volumes, other)
	if err := c.remove(t.Context(), m.ID); err != nil {
		t.Fatal(err)
	}
	if left := r.costs(); !slices.Equal(left, []string{"disk vol-other"}) || len(r.groups) != 0 {
		t.Errorf("left: %v, %d groups", left, len(r.groups))
	}
}

// EC2 forgets a server after an hour. What it left behind is found all the same.
func TestEC2RemoveForgotten(t *testing.T) {
	c, r := ec2Open(t)
	r.keepDisks = true
	m, err := c.create(t.Context(), ec2Wish("t3.micro", "eu-central-1", "ubuntu-26.04"))
	if err != nil {
		t.Fatal(err)
	}
	r.instances, r.volumes[0].state = nil, "available"
	if err := c.remove(t.Context(), m.ID); err != nil || len(r.costs()) > 0 || len(r.groups) > 0 {
		t.Errorf("%v, left: %v, %d groups", err, r.costs(), len(r.groups))
	}
}

func TestEC2RemoveProblems(t *testing.T) {
	c, r := ec2Open(t)
	m, err := c.create(t.Context(), ec2Wish("t3.micro", "eu-central-1", "ubuntu-26.04"))
	if err != nil {
		t.Fatal(err)
	}
	r.refuse["TerminateInstances"] = "OperationNotPermitted" // the protection against deleting is on
	if err := c.remove(t.Context(), m.ID); ec2Code(err) != "company_refused" {
		t.Error(err)
	}
	delete(r.refuse, "TerminateInstances")
	r.sharedBy = "i-other"
	if err := c.remove(t.Context(), m.ID); err != nil || len(r.costs()) > 0 {
		t.Errorf("a group that somebody else uses is in the way: %v %v", err, r.costs())
	}
}

// AWS closes every region but one to a new account, also the one that answers for all of them.
func TestEC2NewAccount(t *testing.T) {
	c, r := ec2Open(t)
	r.closed["us-east-1"], r.closed["mx-central-1"] = true, true
	if err := c.check(t.Context()); err != nil {
		t.Error(err)
	}
	o, err := c.offers(t.Context())
	if err != nil || len(o.Systems) != 3 || len(o.Places) != 1 || o.Places[0].ID != "eu-central-1" {
		t.Errorf("%+v %v", o, err)
	}
	r.closed["eu-central-1"] = true
	if err := c.check(t.Context()); ec2Code(err) != "key_rights" {
		t.Error(err)
	}
}

// The first zone was full and has room again when the order is repeated.
func TestEC2OneInAllZones(t *testing.T) {
	c, r := ec2Open(t)
	w := ec2Wish("t3.micro", "eu-central-1", "ubuntu-26.04")
	r.full["eu-central-1b"] = true
	a, err := c.create(t.Context(), w)
	if err != nil {
		t.Fatal(err)
	}
	r.full["eu-central-1b"] = false
	if b, err := c.create(t.Context(), w); err != nil || a.ID != b.ID || len(r.instances) != 1 {
		t.Errorf("%+v %+v %v, %d servers", a, b, err, len(r.instances))
	}
}

// What people make from our server at AWS has its tags. It is neither taken for ours nor deleted.
func TestEC2Copies(t *testing.T) {
	c, r := ec2Open(t)
	w := ec2Wish("t3.micro", "eu-central-1", "ubuntu-26.04")
	m, err := c.create(t.Context(), w)
	if err != nil {
		t.Fatal(err)
	}
	first := *r.instances[0]
	like := &first
	like.id, like.token, like.hidden = "i-like", "of-the-console", 0
	r.instances = append(r.instances, like)
	r.groups = append(r.groups, &ec2ReplicaGroup{id: "sg-copy", region: w.Place, name: "copy", tags: r.groups[0].tags})
	r.snapshots = []string{"snap-mine"}
	tags := r.volumes[0].tags
	r.volumes = append(r.volumes, &ec2ReplicaDisk{id: "vol-restored", region: w.Place, state: "available", snapshot: "snap-mine", tags: tags},
		&ec2ReplicaDisk{id: "vol-copy", region: w.Place, state: "available", source: r.volumes[0].id, tags: tags},
		&ec2ReplicaDisk{id: "vol-used", region: w.Place, state: "in-use", server: "i-like", snapshot: "snap-mine", tags: tags})
	if all, err := c.find(t.Context(), w.Mark); err != nil || len(all) != 1 || all[0].ID != m.ID {
		t.Errorf("%+v %v", all, err)
	}
	like.group = "sg-copy"
	if err := c.remove(t.Context(), m.ID); err != nil {
		t.Fatal(err)
	}
	if left, want := r.costs(), []string{"server i-like", "address of i-like", "disk vol-restored", "disk vol-copy", "disk vol-used"}; !slices.Equal(left, want) || len(r.groups) != 1 || r.groups[0].id != "sg-copy" {
		t.Errorf("left: %v, %d groups", left, len(r.groups))
	}
}

// A server that was just opened may be unknown for minutes. It is not taken for one that is gone.
func TestEC2RemoveYoung(t *testing.T) {
	c, r := ec2Open(t)
	m, err := c.create(t.Context(), ec2Wish("t3.micro", "eu-central-1", "ubuntu-26.04"))
	if err != nil {
		t.Fatal(err)
	}
	r.instances[0].hidden = 30
	if err := c.remove(t.Context(), m.ID); err != nil || len(r.costs()) > 0 {
		t.Errorf("%v, left: %v", err, r.costs())
	}
}

// The disk hangs on another server by now: people hear at once why it stays.
func TestEC2RemoveLent(t *testing.T) {
	c, r := ec2Open(t)
	r.keepDisks = true
	m, err := c.create(t.Context(), ec2Wish("t3.micro", "eu-central-1", "ubuntu-26.04"))
	if err != nil {
		t.Fatal(err)
	}
	r.instances = nil
	r.volumes[0].server = "i-other"
	if err := c.remove(t.Context(), m.ID); ec2Code(err) != "disk_in_use" {
		t.Error(err)
	}
	r.volumes[0].state = "available"
	if err := c.remove(t.Context(), m.ID); err != nil || len(r.costs()) > 0 || len(r.groups) > 0 {
		t.Errorf("%v, left: %v, %d groups", err, r.costs(), len(r.groups))
	}
}
