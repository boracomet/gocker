package rent

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/lazyre"
)

const (
	ec2Name = "Amazon EC2"
	ec2Home = "us-east-1" // answers what is the same everywhere: the list of regions and all prices. Nothing else, because it may be closed
	ec2Mark = "gocker"    // the tag with the mark of an order
	ec2Disk = 40          // GB of the system disk. EC2 rents it apart from the server, so we have to choose
)

// ec2Policy lets a key open servers, and touch only what it opened itself.
const ec2Policy = `{"Version":"2012-10-17","Statement":[` +
	`{"Effect":"Allow","Action":["ec2:Describe*","ec2:RunInstances","ec2:CreateSecurityGroup","pricing:GetProducts"],"Resource":"*"},` +
	`{"Effect":"Allow","Action":"ec2:CreateTags","Resource":"*","Condition":{"StringEquals":{"ec2:CreateAction":["RunInstances","CreateSecurityGroup"]}}},` +
	`{"Effect":"Allow","Action":["ec2:TerminateInstances","ec2:DeleteVolume","ec2:DeleteSecurityGroup","ec2:AuthorizeSecurityGroupIngress"],` +
	`"Resource":["arn:aws:ec2:*:*:instance/*","arn:aws:ec2:*:*:volume/*","arn:aws:ec2:*:*:security-group/*"],"Condition":{"StringLike":{"aws:ResourceTag/` + ec2Mark + `":"*"}}}]}`

// ec2 is built from https://docs.aws.amazon.com/AWSEC2/latest/APIReference/ and, for the prices, from
// https://docs.aws.amazon.com/aws-cost-management/latest/APIReference/API_pricing_GetProducts.html.
var ec2 = &kind{
	ID: "ec2", Name: ec2Name,
	Fields: []Field{
		{ID: "id", Label: core.T("Access key", "Access key"), Example: "AKIAIOSFODNN7EXAMPLE",
			Help: core.T("The shorter of the two parts. It begins with AKIA.", "İki parçanın kısa olanı. AKIA ile başlar.")},
		{ID: "secret", Label: core.T("Secret access key", "Secret access key"), Secret: true,
			Help: core.T("AWS shows it once, right after you made it.", "AWS bunu yalnızca bir kez, oluşturduğunuz anda gösterir.")},
	},
	Make: "https://console.aws.amazon.com/iam/",
	Steps: []core.Text{
		core.Tf("Sign in to AWS and open IAM. Click “Policies”, then “Create policy”, then “JSON”. Replace the text there with this one: %s",
			"AWS'de oturum açıp IAM sayfasını açın. “Policies”, ardından “Create policy”, sonra “JSON” seçin. Oradaki metnin yerine şunu koyun: %s", ec2Policy),
		core.T("Click “Next”, type gocker as the name and click “Create policy”. With it the key can open servers, and delete only those that were opened from here.",
			"“Next” düğmesine tıklayın, ad olarak gocker yazın ve “Create policy” düğmesine tıklayın. Anahtar bununla sunucu açabilir ve yalnızca buradan açılmış olanları silebilir."),
		core.T("Click “Users”, then “Create user”. Type a name, click “Next”, choose “Attach policies directly”, tick gocker, click “Next” and then “Create user”.",
			"“Users”, ardından “Create user” seçin. Bir ad yazın, “Next” düğmesine tıklayın, “Attach policies directly” seçin, gocker kutusunu işaretleyin, “Next” ve ardından “Create user” düğmesine tıklayın."),
		core.T("Open the new user, then “Security credentials”, and click “Create access key”. Choose “Other”, click “Next” and then “Create access key”.",
			"Yeni kullanıcıyı, ardından “Security credentials” sekmesini açın ve “Create access key” düğmesine tıklayın. “Other” seçin, “Next” ve ardından “Create access key” düğmesine tıklayın."),
		core.T("Click “Show”, copy both parts right away and paste them here. AWS does not show the second one again.", "“Show” düğmesine tıklayın, iki parçayı da hemen kopyalayıp buraya yapıştırın. AWS ikincisini bir daha göstermez."),
	},
	Note: core.Tf("The price holds the server, a system disk of %d GB and the public IPv4 address, for a month in which the server runs all the time. Traffic to the internet beyond 100 GB a month costs extra. Sizes that begin with “t” are slowed down when they work hard for a long time; that way they never cost more than shown. A server that is stopped at AWS gets another address when it starts again. Disks, addresses and snapshots that you add at AWS yourself stay when the server is deleted here, and go on costing money.",
		"Fiyat; sunucuyu, %d GB sistem diskini ve genel IPv4 adresini, sunucunun aralıksız çalıştığı bir ay için içerir. İnternete giden trafiğin ayda 100 GB'ı aşan kısmı ayrıca ücretlidir. “t” ile başlayan boyutlar uzun süre yoğun çalışınca yavaşlatılır; böylece hiçbir zaman gösterilenden fazlaya mal olmazlar. AWS'de durdurulan bir sunucu yeniden başlayınca başka bir adres alır. AWS'de kendiniz eklediğiniz diskler, adresler ve anlık görüntüler (snapshot), sunucu buradan silinince kalır ve ücretlendirilmeye devam eder.", ec2Disk),
	Net:  true,
	Base: "https://ec2.amazonaws.com",
	open: func(k key, base string, c *http.Client) (company, error) {
		return &ec2API{base: base, http: c, id: strings.TrimSpace(k["id"]), secret: strings.TrimSpace(k["secret"])}, nil
	},
}

type ec2API struct {
	base, id, secret string
	http             *http.Client
}

// ec2Answer holds what we read from the answers of all actions.
type ec2Answer struct {
	Next    string `xml:"nextToken"`
	Regions []struct {
		Name string `xml:"regionName"`
		Land string `xml:"geographySet>item>name"`
	} `xml:"regionInfo>item"`
	Types   []ec2Type   `xml:"instanceTypeSet>item"`
	Zones   []ec2Zone   `xml:"instanceTypeOfferingSet>item"`
	Images  []ec2Image  `xml:"imagesSet>item"`
	Subnets []ec2Subnet `xml:"subnetSet>item"`
	Group   string      `xml:"groupId"`
	Groups  []struct {
		ID string `xml:"groupId"`
	} `xml:"securityGroupInfo>item"`
	Volumes   []ec2Volume `xml:"volumeSet>item"`
	Snapshots []struct {
		ID string `xml:"snapshotId"`
	} `xml:"snapshotSet>item"`
	Made  []ec2Instance `xml:"instancesSet>item"`
	Found []ec2Instance `xml:"reservationSet>item>instancesSet>item"`
}

type ec2Type struct {
	Name   string `xml:"instanceType"`
	Cores  int    `xml:"vCpuInfo>defaultVCpus"`
	Memory int64  `xml:"memoryInfo>sizeInMiB"`
	Burst  bool   `xml:"burstablePerformanceSupported"`
}

type ec2Zone struct {
	Name string `xml:"location"`
}

type ec2Subnet struct {
	ID   string `xml:"subnetId"`
	Net  string `xml:"vpcId"`
	Zone string `xml:"availabilityZone"`
}

type ec2Image struct {
	ID     string `xml:"imageId"`
	Name   string `xml:"name"`
	Made   string `xml:"creationDate"`
	Root   string `xml:"rootDeviceName"`
	system string
	arch   string
}

type ec2Volume struct {
	ID       string `xml:"volumeId"`
	State    string `xml:"status"`
	Snapshot string `xml:"snapshotId"`     // it was made from this
	Source   string `xml:"sourceVolumeId"` // or is a copy of this disk
	Server   string `xml:"attachmentSet>item>instanceId"`
}

type ec2Instance struct {
	ID      string `xml:"instanceId"`
	State   string `xml:"instanceState>name"`
	Address string `xml:"ipAddress"`
}

func (i ec2Instance) machine(region, mark string) machine {
	return machine{ID: region + "/" + mark + "/" + i.ID, Address: i.Address, Running: i.State == "running"}
}

// wire speaks with one service in one region. Every region is an account of its own as far as servers go.
func (c *ec2API) wire(service, region string) *wire {
	base := c.base
	if base == ec2.Base {
		base = "https://" + service + "." + region + ".amazonaws.com"
		if service == "pricing" {
			base = "https://api.pricing." + region + ".amazonaws.com"
		}
	}
	return &wire{name: ec2Name, base: base, http: c.http, words: ec2Words, means: ec2Means, sign: func(r *http.Request, body []byte) error {
		if service == "pricing" {
			r.Header.Set("Content-Type", "application/x-amz-json-1.1")
			r.Header.Set("X-Amz-Target", "AWSPriceListService.GetProducts")
		}
		ec2Sign(r, body, service, region, c.id, c.secret, time.Now())
		return nil
	}}
}

// ec2Sign adds the signature of version 4 (https://docs.aws.amazon.com/IAM/latest/UserGuide/reference_sigv-create-signed-request.html).
func ec2Sign(r *http.Request, body []byte, service, region, id, secret string, now time.Time) {
	day, at := now.UTC().Format("20060102"), now.UTC().Format("20060102T150405Z")
	r.Header.Set("X-Amz-Date", at)
	names, headers := []string{}, ""
	for _, k := range []string{"content-type", "host", "x-amz-date", "x-amz-target"} {
		v := r.Header.Get(k)
		if k == "host" {
			v = r.URL.Host
		}
		if v != "" {
			names, headers = append(names, k), headers+k+":"+v+"\n"
		}
	}
	hash := func(b []byte) string { sum := sha256.Sum256(b); return hex.EncodeToString(sum[:]) }
	signed, scope := strings.Join(names, ";"), day+"/"+region+"/"+service+"/aws4_request"
	canonical := strings.Join([]string{r.Method, r.URL.EscapedPath(), r.URL.RawQuery, headers, signed, hash(body)}, "\n")
	k := []byte("AWS4" + secret)
	for _, part := range []string{day, region, service, "aws4_request", "AWS4-HMAC-SHA256\n" + at + "\n" + scope + "\n" + hash([]byte(canonical))} {
		m := hmac.New(sha256.New, k)
		m.Write([]byte(part))
		k = m.Sum(nil)
	}
	r.Header.Set("Authorization", "AWS4-HMAC-SHA256 Credential="+id+"/"+scope+", SignedHeaders="+signed+", Signature="+hex.EncodeToString(k))
}

// ec2Words reads the refusals of EC2, which are XML, and those of the price list, which are JSON.
func ec2Words(_ int, body []byte) (code, said string) {
	var x struct {
		Code string `xml:"Errors>Error>Code"`
		Said string `xml:"Errors>Error>Message"`
	}
	if xml.Unmarshal(body, &x) == nil {
		return x.Code, x.Said
	}
	var j struct {
		Type    string `json:"__type"`
		Message string `json:"message"`
	}
	_ = json.Unmarshal(body, &j) // what is neither has no words
	return j.Type[strings.LastIndex(j.Type, "#")+1:], j.Message
}

func ec2Means(_ int, code, _ string) *core.Error {
	switch code {
	case "AuthFailure", "InvalidClientTokenId", "SignatureDoesNotMatch", "MissingAuthenticationToken", "UnrecognizedClientException", "InvalidSignatureException":
		return errKey(ec2Name)
	case "UnauthorizedOperation", "AccessDeniedException", "NotAuthorized":
		return errRights(ec2Name)
	case "OptInRequired": // the account is new and its card was not accepted yet
		return errUnpaid(ec2Name)
	case "InsufficientInstanceCapacity", "InsufficientVolumeCapacity", "InsufficientFreeAddressesInSubnet", "Unsupported", "InvalidInstanceType":
		return errSoldOut(ec2Name)
	case "InstanceLimitExceeded", "VcpuLimitExceeded", "VolumeLimitExceeded", "MaxIOPSLimitExceeded", "NetworkInterfaceLimitExceeded", "SecurityGroupLimitExceeded":
		return errLimit(ec2Name)
	case "VPCIdNotSpecified", "DefaultVpcDoesNotExist":
		return ec2NoNet()
	case "ThrottlingException", "RequestLimitExceeded":
		return errAway(ec2Name)
	}
	return nil
}

func ec2NoNet() *core.Error {
	return core.Conflict("no_default_network", core.T("Your AWS account has no default network at this place. Open the VPC page of AWS there, choose “Create default VPC” under “Actions” and try again. It costs nothing.",
		"AWS hesabınızın bu yerde varsayılan ağı yok. AWS'nin VPC sayfasını orada açın, “Actions” altında “Create default VPC” seçin ve yeniden deneyin. Ücretsizdir."))
}

// call asks EC2 for one action and adds what it answers to out. The parameters stand in pairs.
func (c *ec2API) call(ctx context.Context, region string, out *ec2Answer, action string, pairs ...string) error {
	q := url.Values{"Action": {action}, "Version": {"2016-11-15"}}
	for i := 0; i < len(pairs); i += 2 {
		q.Set(pairs[i], pairs[i+1])
	}
	ctx, cancel := context.WithTimeout(ctx, answerTime)
	defer cancel()
	w, body := c.wire("ec2", region), []byte(q.Encode())
	r, err := http.NewRequestWithContext(ctx, http.MethodPost, w.base+"/", bytes.NewReader(body))
	if err != nil {
		return err
	}
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded; charset=utf-8")
	r.Header.Set("User-Agent", "gocker")
	_ = w.sign(r, body) // never fails
	res, err := w.http.Do(r)
	if err != nil {
		return errAway(ec2Name).With(withoutAddress(err))
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(res.Body, answerSize))
	if err != nil {
		return errAway(ec2Name).With(withoutAddress(err))
	}
	if res.StatusCode != http.StatusOK {
		return w.no(res.StatusCode, raw)
	}
	if err := xml.Unmarshal(raw, out); err != nil {
		return errAway(ec2Name).With(fmt.Errorf("status %d: %w", res.StatusCode, err))
	}
	return nil
}

// all asks for a list until its last page.
func (c *ec2API) all(ctx context.Context, region, action string, pairs ...string) (out ec2Answer, err error) {
	for {
		out.Next = ""
		if err = c.call(ctx, region, &out, action, pairs...); err != nil || out.Next == "" {
			return out, err
		}
		if n := len(pairs); n > 1 && pairs[n-2] == "NextToken" {
			pairs = pairs[:n-2]
		}
		pairs = append(slices.Clone(pairs), "NextToken", out.Next)
	}
}

// ec2Filter is the nth filter of a request.
func ec2Filter(n int, name string, values ...string) []string {
	at := "Filter." + strconv.Itoa(n)
	out := []string{at + ".Name", name}
	for i, v := range values {
		out = append(out, at+".Value."+strconv.Itoa(i+1), v)
	}
	return out
}

// regions does the same in every region of the account, a few at a time. A region that is closed to this key, as large
// companies do it, is left out, unless all are.
func (c *ec2API) regions(ctx context.Context, do func(region, land string) error) error {
	list, err := c.all(ctx, ec2Home, "DescribeRegions")
	if err != nil {
		return err
	}
	errs := make([]error, len(list.Regions))
	var wg sync.WaitGroup
	room := make(chan struct{}, 6)
	for i, r := range list.Regions {
		wg.Go(func() {
			room <- struct{}{}
			defer func() { <-room }()
			errs[i] = do(r.Name, r.Land)
		})
	}
	wg.Wait()
	closed := 0
	for _, e := range errs {
		if ec2Closed(e) {
			closed, err = closed+1, e
		} else if e != nil {
			return e
		}
	}
	if closed < len(errs) {
		return nil
	}
	return err
}

func ec2Closed(err error) bool {
	return slices.Contains([]string{"UnauthorizedOperation", "AuthFailure", "OptInRequired"}, refused(err).Code)
}

// somewhere lists the systems of the first region that is open to this key. AWS closes all but one to a new account
// (https://docs.aws.amazon.com/accounts/latest/reference/project-regions.html), and that one is never ec2Home.
func (c *ec2API) somewhere(ctx context.Context, arch string) (region string, images []ec2Image, err error) {
	list, err := c.all(ctx, ec2Home, "DescribeRegions")
	for _, r := range list.Regions {
		if images, err = c.images(ctx, r.Name, "", arch); !ec2Closed(err) {
			return r.Name, images, err
		}
	}
	return "", nil, err
}

func (c *ec2API) check(ctx context.Context) error {
	if _, err := c.prices(ctx, "AmazonVPC", ec2Address...); err != nil {
		return err
	}
	region, images, err := c.somewhere(ctx, "amd64")
	if err != nil || len(images) == 0 {
		return err
	}
	// With DryRun the answer is always a refusal. It names the rights when they are missing. Others, such as that there
	// is no default network at this place, say nothing against the key.
	err = c.call(ctx, region, &ec2Answer{}, "RunInstances", "DryRun", "true", "ImageId", images[0].ID, "InstanceType", "t3.micro", "MinCount", "1", "MaxCount", "1",
		"TagSpecification.1.ResourceType", "instance", "TagSpecification.1.Tag.1.Key", ec2Mark, "TagSpecification.1.Tag.1.Value", "check")
	if no := refused(err); no.Status/100 != 4 || ec2Closed(err) || no.Code == "PendingVerification" || no.Code == "Blocked" {
		return err
	}
	return nil
}

var (
	ec2ImageName = lazyre.New(`^(?:ubuntu/images/hvm-ssd[^/]*/)?(ubuntu|debian)-(?:[a-z]+-)?([0-9.]+)-(amd64|arm64)-(?:server-)?[0-9][0-9.-]*$`)
	ec2TypeName  = lazyre.New(`^(t|m)([0-9]+)(a|g|i|i-flex|)\.([a-z0-9]+)$`)
)

// images lists what Canonical and Debian publish, the newest first. An empty system or arch means every one.
func (c *ec2API) images(ctx context.Context, region, system, arch string) ([]ec2Image, error) {
	name, version, _ := strings.Cut(system, "-")
	or := func(s string) string {
		if s == "" {
			return "*"
		}
		return s
	}
	names := []string{}
	if name != "debian" {
		names = append(names, "ubuntu/images/hvm-ssd*/ubuntu-*-"+or(version)+"-"+or(arch)+"-server-*")
	}
	if name != "ubuntu" {
		names = append(names, "debian-"+or(version)+"-"+or(arch)+"-*")
	}
	// Both accounts are named at https://documentation.ubuntu.com/aws/ and https://wiki.debian.org/Cloud/AmazonEC2Image.
	list, err := c.all(ctx, region, "DescribeImages", append([]string{"Owner.1", "099720109477", "Owner.2", "136693071363"},
		append(ec2Filter(1, "name", names...), ec2Filter(2, "state", "available")...)...)...)
	if err != nil {
		return nil, err
	}
	var out []ec2Image
	for _, i := range list.Images {
		if m := ec2ImageName.FindStringSubmatch(i.Name); m != nil {
			i.system, i.arch = systemID(m[1], m[2]), m[3]
			if i.system != "" && (system == "" || i.system == system) && (arch == "" || i.arch == arch) {
				out = append(out, i)
			}
		}
	}
	slices.SortFunc(out, func(a, b ec2Image) int { return strings.Compare(b.Made, a.Made) })
	return out, nil
}

// types lists the sizes we offer in a region: the families for general use with up to 32 cores, without those that have
// a disk, a network or a processor for special work. Of the families with full cores (m) it is the newest generation of
// each kind of processor there, of those that share them (t) every one but the second, which AWS calls previous.
func (c *ec2API) types(ctx context.Context, region string) ([]ec2Type, error) {
	list, err := c.all(ctx, region, "DescribeInstanceTypes", slices.Concat([]string{"MaxResults", "100"},
		ec2Filter(1, "instance-type", "t*", "m*a.*", "m*g.*", "m*i.*", "m*i-flex.*"),
		ec2Filter(2, "vcpu-info.default-vcpus", "1", "2", "4", "8", "16", "32"),
		ec2Filter(3, "bare-metal", "false"))...)
	if err != nil {
		return nil, err
	}
	newest := map[string]int{}
	kind := func(t ec2Type) (string, int) {
		m := ec2TypeName.FindStringSubmatch(t.Name)
		if m == nil {
			return "", 0
		}
		age, _ := strconv.Atoi(m[2])
		if m[1] == "t" {
			return t.Name, age - 2
		}
		return m[1] + m[3] + "." + m[4], age
	}
	for _, t := range list.Types {
		name, age := kind(t)
		newest[name] = max(newest[name], age)
	}
	return slices.DeleteFunc(list.Types, func(t ec2Type) bool {
		name, age := kind(t)
		return age < 1 || age < newest[name] || t.Memory < 900
	}), nil
}

// arch goes by the name: a "g" stands for Graviton, the ARM processor of AWS.
func (t ec2Type) arch() string {
	if m := ec2TypeName.FindStringSubmatch(t.Name); m != nil && m[3] == "g" {
		return "arm64"
	}
	return "amd64"
}

// ec2Price is a product of the price list, https://docs.aws.amazon.com/awsaccountbilling/latest/aboutv2/reading-service-price-list-file-for-services.html.
type ec2Price struct {
	Product struct {
		Attributes struct{ RegionCode, Location, Usagetype string }
	}
	Terms struct {
		OnDemand map[string]struct {
			PriceDimensions map[string]struct {
				Unit         string
				PricePerUnit map[string]string
			}
		}
	}
}

var (
	ec2Address = []string{"group", "EQUALS", "VPCPublicIPv4Address", "usagetype", "CONTAINS", "PublicIPv4:InUseAddress"}
	ec2Storage = []string{"usagetype", "CONTAINS", "EBS:VolumeUsage.gp3"}
)

type ec2Rate struct {
	usage, region, place, unit string
	usd                        *big.Rat
}

// prices asks the price list, which wants its filters in threes: field, type and value.
func (c *ec2API) prices(ctx context.Context, service string, filters ...string) ([]ec2Rate, error) {
	type filter struct{ Field, Type, Value string }
	in := struct {
		ServiceCode, FormatVersion string
		Filters                    []filter
		MaxResults                 int
		NextToken                  string `json:",omitempty"`
	}{ServiceCode: service, FormatVersion: "aws_v1", MaxResults: 100, Filters: []filter{{"locationType", "EQUALS", "AWS Region"}}}
	for f := range slices.Chunk(filters, 3) {
		in.Filters = append(in.Filters, filter{f[0], f[1], f[2]})
	}
	var out []ec2Rate
	for {
		var page struct {
			PriceList []string
			NextToken string
		}
		tries := 0
		err := until(ctx, func() (bool, error) {
			err := c.wire("pricing", ec2Home).do(ctx, http.MethodPost, "/", nil, in, &page)
			if tries++; refused(err).Code == "ThrottlingException" && tries < 5 { // it allows five requests a second
				return false, nil
			}
			return err == nil, err
		})
		if err != nil {
			return nil, err
		}
		for _, raw := range page.PriceList {
			var p ec2Price
			if err := json.Unmarshal([]byte(raw), &p); err != nil {
				return nil, errAway(ec2Name).With(err)
			}
			a := p.Product.Attributes
			for _, t := range p.Terms.OnDemand {
				for _, d := range t.PriceDimensions {
					if usd, ok := new(big.Rat).SetString(d.PricePerUnit["USD"]); ok && usd.Sign() > 0 {
						out = append(out, ec2Rate{a.Usagetype, a.RegionCode, a.Location, d.Unit, usd})
					}
				}
			}
		}
		if in.NextToken = page.NextToken; in.NextToken == "" {
			return out, nil
		}
	}
}

// ec2Lands turns the names of countries in the list of regions into their letters.
var ec2Lands = map[string]string{"Australia": "AU", "Bahrain": "BH", "Brazil": "BR", "Canada": "CA", "France": "FR", "Germany": "DE", "Hong Kong": "HK", "India": "IN", "Indonesia": "ID",
	"Ireland": "IE", "Israel": "IL", "Italy": "IT", "Japan": "JP", "Malaysia": "MY", "Mexico": "MX", "New Zealand": "NZ", "Singapore": "SG", "South Africa": "ZA", "South Korea": "KR",
	"Spain": "ES", "Sweden": "SE", "Switzerland": "CH", "Taiwan": "TW", "Thailand": "TH", "United Arab Emirates": "AE", "United Kingdom": "GB", "United States of America": "US"}

func (c *ec2API) offers(ctx context.Context) (Offers, error) {
	out := Offers{Currency: "USD"}
	_, images, err := c.somewhere(ctx, "")
	if err != nil {
		return out, err
	}
	seen := map[string]bool{}
	for _, i := range images {
		if !seen[i.system] {
			seen[i.system] = true
			out.Systems = append(out.Systems, System{ID: i.system, Name: systemName(i.system)})
		}
	}
	disks, err := c.prices(ctx, "AmazonEC2", ec2Storage...)
	if err != nil {
		return out, err
	}
	addresses, err := c.prices(ctx, "AmazonVPC", ec2Address...)
	if err != nil {
		return out, err
	}
	// The usage type has the short name of the region in front, except in the oldest one. Should there be several prices,
	// the highest counts: nobody may pay more than was shown.
	rate := func(list []ec2Rate, region, usage, unit string) (out *ec2Rate) {
		for i, p := range list {
			if p.region == region && p.unit == unit && (p.usage == usage || strings.HasSuffix(p.usage, "-"+usage)) && (out == nil || p.usd.Cmp(out.usd) > 0) {
				out = &list[i]
			}
		}
		return out
	}
	sizes := map[string]*Size{}
	var lock sync.Mutex
	err = c.regions(ctx, func(region, land string) error {
		disk, address := rate(disks, region, "EBS:VolumeUsage.gp3", "GB-Mo"), rate(addresses, region, "PublicIPv4:InUseAddress", "Hrs")
		if disk == nil || address == nil {
			return nil // no price without all its parts
		}
		types, err := c.types(ctx, region)
		if err != nil || len(types) == 0 {
			return err
		}
		names := make([]string, len(types))
		for i, t := range types {
			names[i] = t.Name
		}
		var servers []ec2Rate
		for some := range slices.Chunk(names, 60) { // a filter takes 1024 characters
			list, err := c.prices(ctx, "AmazonEC2", "regionCode", "EQUALS", region, "instanceType", "ANY_OF", strings.Join(some, ","), "operatingSystem", "EQUALS", "Linux",
				"tenancy", "EQUALS", "Shared", "preInstalledSw", "EQUALS", "NA", "capacitystatus", "EQUALS", "Used", "marketoption", "EQUALS", "OnDemand")
			if err != nil {
				return err
			}
			servers = append(servers, list...)
		}
		lock.Lock()
		defer lock.Unlock()
		out.Places = append(out.Places, Place{ID: region, Name: disk.place, Country: ec2Lands[land]})
		for _, t := range types {
			server := rate(servers, region, "BoxUsage:"+t.Name, "Hrs")
			if server == nil {
				continue
			}
			s := sizes[t.Name]
			if s == nil {
				s = &Size{ID: t.Name, Name: t.Name, Cores: t.Cores, Memory: t.Memory << 20, Disk: ec2Disk * gb, Arch: t.arch(),
					Own: !t.Burst && !strings.Contains(t.Name, "-flex"), Prices: map[string]Price{}}
				sizes[t.Name] = s
			}
			month := new(big.Rat).Add(server.usd, address.usd)
			month.Mul(month, big.NewRat(730, 1))
			month.Add(month, new(big.Rat).Mul(disk.usd, big.NewRat(ec2Disk, 1)))
			s.Prices[region] = Price{Month: month.FloatString(2), Hour: new(big.Rat).Quo(month, big.NewRat(730, 1)).FloatString(4)}
		}
		return nil
	})
	for _, s := range sizes {
		out.Sizes = append(out.Sizes, *s)
	}
	slices.SortFunc(out.Sizes, func(a, b Size) int { return strings.Compare(a.ID, b.ID) })
	return out, err
}

// ec2Full are the refusals of one zone after which another one may still have room. EC2 sends some of them with a status
// of 500, but they are a clear no all the same.
var ec2Full = []string{"InsufficientInstanceCapacity", "InsufficientVolumeCapacity", "InsufficientFreeAddressesInSubnet", "Unsupported"}

func (c *ec2API) create(ctx context.Context, w wish) (machine, error) {
	region := w.Place
	// The same mark opens only one server in each zone, but may open another in the next one.
	if had, err := c.marked(ctx, region, w.Mark); err != nil || len(had) > 0 {
		if err != nil {
			return machine{}, err
		}
		return had[0].machine(region, w.Mark), nil
	}
	types, err := c.all(ctx, region, "DescribeInstanceTypes", "InstanceType.1", w.Size)
	if err != nil {
		return machine{}, err
	}
	if len(types.Types) != 1 {
		return machine{}, errSoldOut(ec2Name)
	}
	size := types.Types[0]
	images, err := c.images(ctx, region, w.System, size.arch())
	if err != nil {
		return machine{}, err
	}
	zones, err := c.all(ctx, region, "DescribeInstanceTypeOfferings", append([]string{"LocationType", "availability-zone"}, ec2Filter(1, "instance-type", w.Size)...)...)
	if err != nil {
		return machine{}, err
	}
	nets, err := c.all(ctx, region, "DescribeSubnets", append(ec2Filter(1, "default-for-az", "true"), ec2Filter(2, "state", "available")...)...)
	if err != nil {
		return machine{}, err
	}
	if len(nets.Subnets) == 0 {
		return machine{}, ec2NoNet()
	}
	subnets := slices.DeleteFunc(nets.Subnets, func(s ec2Subnet) bool { return !slices.Contains(zones.Zones, ec2Zone{s.Zone}) })
	if len(subnets) == 0 || len(images) == 0 {
		return machine{}, errSoldOut(ec2Name)
	}
	group, err := c.group(ctx, region, subnets[0].Net, w)
	if err != nil {
		return machine{}, err
	}
	pairs := []string{"ImageId", images[0].ID, "InstanceType", w.Size, "MinCount", "1", "MaxCount", "1", "UserData", base64.StdEncoding.EncodeToString(ec2FirstStart(w)),
		"MetadataOptions.HttpTokens", "required", "MetadataOptions.HttpPutResponseHopLimit", "1", // the script in there is not for the apps
		"NetworkInterface.1.DeviceIndex", "0", "NetworkInterface.1.SecurityGroupId.1", group,
		"NetworkInterface.1.AssociatePublicIpAddress", "true", "NetworkInterface.1.DeleteOnTermination", "true",
		"BlockDeviceMapping.1.DeviceName", images[0].Root, "BlockDeviceMapping.1.Ebs.VolumeType", "gp3",
		"BlockDeviceMapping.1.Ebs.VolumeSize", strconv.Itoa(ec2Disk), "BlockDeviceMapping.1.Ebs.DeleteOnTermination", "true"}
	pairs = append(pairs, ec2Tags(1, "instance", w)...)
	pairs = append(pairs, ec2Tags(2, "volume", w)...)
	if size.Burst {
		pairs = append(pairs, "CreditSpecification.CpuCredits", "standard") // "unlimited" would cost more than the price people saw
	}
	// The next zone is only tried after a clear no, and always in the same order.
	slices.SortFunc(subnets, func(a, b ec2Subnet) int { return strings.Compare(a.Zone, b.Zone) })
	for _, s := range subnets {
		var out ec2Answer
		err = c.settled(ctx, 5, "InvalidGroup.NotFound", func() error {
			return c.call(ctx, region, &out, "RunInstances", append(slices.Clone(pairs), "ClientToken", w.Mark, "NetworkInterface.1.SubnetId", s.ID)...)
		})
		if err == nil && len(out.Made) == 1 {
			return out.Made[0].machine(region, w.Mark), nil
		}
		if err == nil {
			return machine{}, errAway(ec2Name)
		}
		if !slices.Contains(ec2Full, refused(err).Code) {
			break
		}
	}
	if r := refused(err); r.Status/100 == 4 || slices.Contains(ec2Full, r.Code) {
		_ = c.ungroup(context.WithoutCancel(ctx), region, w.Mark) // costs nothing if it stays, and EC2 keeps it while a server uses it
	}
	return machine{}, err
}

func ec2Tags(n int, what string, w wish) []string {
	at := "TagSpecification." + strconv.Itoa(n)
	return []string{at + ".ResourceType", what, at + ".Tag.1.Key", ec2Mark, at + ".Tag.1.Value", w.Mark, at + ".Tag.2.Key", "Name", at + ".Tag.2.Value", w.Name}
}

// groups finds the security group of a server. One that somebody copied has another name.
func (c *ec2API) groups(ctx context.Context, region, mark string) (ec2Answer, error) {
	return c.all(ctx, region, "DescribeSecurityGroups", append(ec2Filter(1, "tag:"+ec2Mark, mark), ec2Filter(2, "group-name", mark)...)...)
}

// group makes the security group of a server: the ports 22, 80 and 443 for everybody. A second try takes the one that
// is there.
func (c *ec2API) group(ctx context.Context, region, net string, w wish) (string, error) {
	out, err := c.groups(ctx, region, w.Mark)
	if err != nil {
		return "", err
	}
	if len(out.Groups) > 0 {
		out.Group = out.Groups[0].ID
	} else if err := c.call(ctx, region, &out, "CreateSecurityGroup", append([]string{"GroupName", w.Mark, "GroupDescription", "Ports 22, 80 and 443", "VpcId", net},
		ec2Tags(1, "security-group", w)...)...); err != nil {
		return "", err
	}
	pairs := []string{"GroupId", out.Group}
	for i, port := range []string{"22", "80", "443"} {
		at := "IpPermissions." + strconv.Itoa(i+1)
		pairs = append(pairs, at+".IpProtocol", "tcp", at+".FromPort", port, at+".ToPort", port, at+".IpRanges.1.CidrIp", "0.0.0.0/0")
	}
	err = c.settled(ctx, 5, "InvalidGroup.NotFound", func() error {
		return c.call(ctx, region, &ec2Answer{}, "AuthorizeSecurityGroupIngress", pairs...)
	})
	if err != nil && refused(err).Code != "InvalidPermission.Duplicate" {
		if refused(err).Status/100 == 4 {
			_ = c.ungroup(context.WithoutCancel(ctx), region, w.Mark)
		}
		return "", err
	}
	return out.Group, nil
}

// settled asks again, so many times, while EC2 answers with this code: what is new or gone is not known everywhere there
// at once.
func (c *ec2API) settled(ctx context.Context, tries int, code string, do func() error) error {
	var err error
	if e := until(ctx, func() (bool, error) {
		err = do()
		tries--
		return refused(err).Code != code || tries < 1, nil
	}); e != nil {
		return e
	}
	return err
}

// ec2FirstStart is what cloud-init gets: the line for authorized_keys and the script, side by side in its
// "cloud-config-archive". That is YAML, which reads JSON as long as everything beyond plain ASCII is escaped.
func ec2FirstStart(w wish) []byte {
	config, _ := json.Marshal(map[string]any{"ssh_authorized_keys": []string{w.Key}, "disable_root": false, "hostname": w.Name, "manage_etc_hosts": "localhost"})
	parts, _ := json.Marshal([]map[string]string{
		{"type": "text/cloud-config", "content": "#cloud-config\n" + string(config)},
		{"type": "text/x-shellscript", "content": w.Script},
	})
	out := []byte("#cloud-config-archive\n")
	for _, r := range string(parts) {
		switch {
		case r > 0xffff:
			out = fmt.Appendf(out, `\U%08x`, r)
		case r > '~':
			out = fmt.Appendf(out, `\u%04x`, r)
		default:
			out = append(out, byte(r))
		}
	}
	return out
}

// marked lists the servers of an order in one region. Somebody who opens another server like this one at AWS copies its
// tags, but never the token with which we ordered it.
func (c *ec2API) marked(ctx context.Context, region, mark string) ([]ec2Instance, error) {
	list, err := c.all(ctx, region, "DescribeInstances", slices.Concat([]string{"MaxResults", "1000"}, ec2Filter(1, "tag:"+ec2Mark, mark), ec2Filter(2, "client-token", mark),
		ec2Filter(3, "instance-state-name", "pending", "running", "shutting-down", "stopping", "stopped"))...)
	return list.Found, err
}

func (c *ec2API) find(ctx context.Context, mark string) ([]machine, error) {
	var out []machine
	var lock sync.Mutex
	tries := 0
	// EC2 may need a few seconds until a new server is in its lists, so nothing is only believed after the third time.
	err := until(ctx, func() (bool, error) {
		tries++
		err := c.regions(ctx, func(region, _ string) error {
			list, err := c.marked(ctx, region, mark)
			lock.Lock()
			defer lock.Unlock()
			for _, i := range list {
				out = append(out, i.machine(region, mark))
			}
			return err
		})
		return len(out) > 0 || tries == 3, err
	})
	return out, err
}

// ec2Split takes the ID of a machine apart. The mark is in it because EC2 forgets a server an hour after its end.
func ec2Split(id string) (region, mark, instance string) {
	region, rest, _ := strings.Cut(id, "/")
	mark, instance, _ = strings.Cut(rest, "/")
	return region, mark, instance
}

func (c *ec2API) look(ctx context.Context, id string) (machine, error) { return c.known(ctx, id, 5) }

// known is look with some patience for a server EC2 has not heard of.
func (c *ec2API) known(ctx context.Context, id string, tries int) (machine, error) {
	region, mark, instance := ec2Split(id)
	var out ec2Answer
	err := c.settled(ctx, tries, "InvalidInstanceID.NotFound", func() (err error) {
		out, err = c.all(ctx, region, "DescribeInstances", "InstanceId.1", instance)
		return err
	})
	if refused(err).Code == "InvalidInstanceID.NotFound" || err == nil && (len(out.Found) == 0 || out.Found[0].State == "terminated") {
		return machine{}, errGone
	}
	if err != nil {
		return machine{}, err
	}
	return out.Found[0].machine(region, mark), nil
}

func (c *ec2API) remove(ctx context.Context, id string) error {
	region, mark, instance := ec2Split(id)
	// EC2 may need minutes until it knows a new server everywhere. So we ask for two of them before we believe that it
	// forgot this one, else a server that was just opened would go on costing money.
	_, err := c.known(ctx, id, 40)
	if err == nil {
		err = c.settled(ctx, 5, "InvalidInstanceID.NotFound", func() error {
			return c.call(ctx, region, &ec2Answer{}, "TerminateInstances", "InstanceId.1", instance)
		})
		if err == nil {
			err = until(ctx, func() (bool, error) {
				_, err := c.look(ctx, id)
				return err != nil, err
			})
		}
	}
	if !errors.Is(err, errGone) {
		return err
	}
	// The disk goes with the server, unless somebody changed that at AWS.
	err = until(ctx, func() (bool, error) {
		list, err := c.all(ctx, region, "DescribeVolumes", ec2Filter(1, "tag:"+ec2Mark, mark)...)
		left := 0
		for _, v := range list.Volumes {
			if v.State == "deleting" || v.State == "deleted" {
				continue
			}
			if theirs, err := c.copied(ctx, region, v); err != nil {
				return false, err
			} else if theirs {
				continue
			}
			left++
			switch {
			case v.Server != "" && v.Server != instance:
				return false, ec2Lent(v.ID)
			case v.State != "available" && v.State != "error":
				continue
			}
			if err := c.call(ctx, region, &ec2Answer{}, "DeleteVolume", "VolumeId", v.ID); err != nil && !slices.Contains([]string{"InvalidVolume.NotFound", "VolumeInUse"}, refused(err).Code) {
				return false, err
			}
		}
		return left == 0, err
	})
	if err != nil {
		return err
	}
	return c.ungroup(ctx, region, mark)
}

// copied tells whether somebody made this disk from the one of our server, or from a snapshot of it. The tags may have
// come along, but it is not ours to delete.
func (c *ec2API) copied(ctx context.Context, region string, v ec2Volume) (bool, error) {
	if v.Source != "" || v.Snapshot == "" {
		return v.Source != "", nil
	}
	list, err := c.all(ctx, region, "DescribeSnapshots", append([]string{"Owner.1", "self"}, ec2Filter(1, "snapshot-id", v.Snapshot)...)...)
	return len(list.Snapshots) > 0, err
}

func ec2Lent(disk string) *core.Error {
	return core.Conflict("disk_in_use", core.Tf("The server is gone, but somebody attached its disk %s to another server at AWS, and it goes on costing money. Detach it there and try again, and it is deleted. If you want to keep it, take the tag “%s” off it there first.",
		"Sunucu silindi, ama biri AWS'de onun %s diskini başka bir sunucuya bağlamış ve disk ücretlendirilmeye devam ediyor. Diskin bağlantısını orada kesip yeniden deneyin, disk silinir. Diski tutmak istiyorsanız önce oradaki “%s” etiketini kaldırın.", disk, ec2Mark))
}

// ungroup deletes the security group of a server that is gone. When something else uses it by now, it stays: it is free.
func (c *ec2API) ungroup(ctx context.Context, region, mark string) error {
	list, err := c.groups(ctx, region, mark)
	for _, g := range list.Groups {
		err = c.settled(ctx, 5, "DependencyViolation", func() error {
			return c.call(ctx, region, &ec2Answer{}, "DeleteSecurityGroup", "GroupId", g.ID)
		})
		if code := refused(err).Code; err != nil && code != "DependencyViolation" && code != "InvalidGroup.InUse" && code != "InvalidGroup.NotFound" {
			return err
		}
		err = nil
	}
	return err
}
