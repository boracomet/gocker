package rent

import (
	"cmp"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/boracomet/gocker/internal/core"
)

// Amazon Lightsail, built from https://docs.aws.amazon.com/lightsail/2016-11-28/api-reference/. Every region is an API
// of its own, with its own address, servers, sizes and prices.

const (
	lightsailName = "Amazon Lightsail"
	lightsailHome = "us-east-1" // the region that is asked for the list of all others
	lightsailTag  = "gocker"    // the tag that holds the ID of a server, with the mark in it
	lightsailOpen = "gocker-ports"
	lightsailLeft = "gocker-delete" // on the disks of a server that is being deleted
	lightsailSeen = 30 * time.Second

	// lightsailRights is all the key has to be allowed to do.
	lightsailRights = `{"Version":"2012-10-17","Statement":[{"Effect":"Allow","Resource":"*","Action":["lightsail:GetRegions","lightsail:GetBundles","lightsail:GetBlueprints","lightsail:GetInstance","lightsail:GetInstances","lightsail:GetOperation","lightsail:GetStaticIps","lightsail:GetDisks","lightsail:GetInstanceSnapshots","lightsail:GetDiskSnapshots","lightsail:CreateInstances","lightsail:TagResource","lightsail:OpenInstancePublicPorts","lightsail:DeleteInstance","lightsail:ReleaseStaticIp","lightsail:DeleteDisk","lightsail:DeleteInstanceSnapshot","lightsail:DeleteDiskSnapshot"]}]}`
)

var lightsailKind = &kind{
	ID:   "lightsail",
	Name: lightsailName,
	Fields: []Field{
		{ID: "id", Label: core.T("Access key", "Erişim anahtarı"), Help: core.T("It stands under \"Access key\" and begins with AKIA.", "\"Access key\" altında yazar ve AKIA ile başlar."), Example: "AKIAIOSFODNN7EXAMPLE"},
		{ID: "secret", Label: core.T("Secret access key", "Gizli erişim anahtarı"), Help: core.T("Amazon shows it only once, right after the key was made.", "Amazon bunu yalnızca bir kez, anahtar oluşturulduktan hemen sonra gösterir."), Secret: true},
	},
	Make: "https://console.aws.amazon.com/iam/",
	Steps: []core.Text{
		core.T("Open the page and choose \"Policies\", then \"Create policy\".", "Sayfayı açın, \"Policies\" ve ardından \"Create policy\" seçin."),
		core.T("Choose \"JSON\", replace everything in the box with this text and choose \"Next\": "+lightsailRights, "\"JSON\" seçin, kutudaki her şeyin yerine şu metni koyun ve \"Next\" seçin: "+lightsailRights),
		core.T("Type a name, such as gocker, and choose \"Create policy\".", "Gocker gibi bir ad yazın ve \"Create policy\" seçin."),
		core.T("Choose \"Users\", then \"Create user\". Type a name and choose \"Next\".", "\"Users\" ve ardından \"Create user\" seçin. Bir ad yazın ve \"Next\" seçin."),
		core.T("Choose \"Attach policies directly\", tick the policy you just made, then choose \"Next\" and \"Create user\".", "\"Attach policies directly\" seçin, az önce oluşturduğunuz policy'yi işaretleyin, sonra \"Next\" ve \"Create user\" seçin."),
		core.T("Open the new user, then \"Security credentials\", and choose \"Create access key\". Choose \"Other\", then \"Next\" and \"Create access key\".", "Yeni kullanıcıyı ve ardından \"Security credentials\" sekmesini açıp \"Create access key\" seçin. \"Other\", sonra \"Next\" ve \"Create access key\" seçin."),
		core.T("Copy both parts of the key and paste them here.", "Anahtarın iki parçasını da kopyalayıp buraya yapıştırın."),
	},
	Note: core.T("The price includes the disk, the IPv4 address and an amount of traffic every month, which depends on the size and the place. What goes out beyond it costs extra for every GB. A server that is only stopped costs the same, and gets another address when it starts again. Deleting a server from here also deletes the disks and fixed addresses attached to it and all its snapshots. A load balancer, and copies of its snapshots in other regions, stay and go on costing money until you delete them at Amazon.",
		"Fiyata disk, IPv4 adresi ve her ay boyuta ve yere göre değişen bir trafik miktarı dahildir. Bunun üzerindeki giden trafiğin her GB'ı ayrıca ücretlidir. Yalnızca durdurulan bir sunucu aynı ücreti tutar ve yeniden başladığında başka bir adres alır. Bir sunucuyu buradan silmek, ona bağlı diskleri ve sabit adresleri ve bütün anlık görüntülerini de siler. Yük dengeleyici (load balancer) ve anlık görüntülerin başka bölgelerdeki kopyaları kalır; siz onları Amazon'da silene kadar ücretleri işlemeye devam eder."),
	Net:  true,
	Base: "https://lightsail." + lightsailHome + ".amazonaws.com",
	open: func(k key, base string, c *http.Client) (company, error) {
		return &lightsail{id: strings.TrimSpace(k["id"]), secret: strings.TrimSpace(k["secret"]), base: base, http: c}, nil
	},
}

type lightsail struct {
	id, secret, base string
	http             *http.Client
}

type lightsailMark struct {
	Key   string `json:"key"`
	Value string `json:"value"`
}

type lightsailRegion struct {
	Name              string
	DisplayName       string
	AvailabilityZones []struct{ ZoneName, State string }
}

type lightsailPlan struct {
	BundleID               string
	InstanceType           string
	Name                   string
	CPUCount               int
	RAMSizeInGb            float64
	DiskSizeInGb           int64
	Price                  float64 // US dollars for a month
	IsActive               bool
	PublicIpv4AddressCount int
	SupportedPlatforms     []string
	SupportedAppCategories []string
}

type lightsailInstance struct {
	Name            string
	Arn             string
	Tags            []lightsailMark
	PublicIPAddress string
	State           struct{ Name string }
	Networking      struct {
		Ports []struct {
			FromPort, ToPort int
			Protocol         string
		}
	}
}

type lightsailDisk struct {
	Name, Arn, State, AttachedTo string
	IsSystemDisk                 bool
	Tags                         []lightsailMark
}

type lightsailOperation struct {
	ID, Status, ErrorCode, ErrorDetails string
	IsTerminal                          bool
}

func (l *lightsail) call(ctx context.Context, region, action string, in, out any) error {
	w := wire{name: lightsailName, base: strings.Replace(l.base, lightsailHome, region, 1), http: l.http, words: l.words, means: lightsailMeans}
	w.sign = func(r *http.Request, body []byte) error {
		r.Header.Set("Content-Type", "application/x-amz-json-1.1")
		r.Header.Set("X-Amz-Target", "Lightsail_20161128."+action)
		lightsailSign(r, body, l.id, l.secret, region, "lightsail", time.Now())
		return nil
	}
	return w.do(ctx, http.MethodPost, "/", nil, in, out)
}

// lightsailSign adds the signature of version 4
// (https://docs.aws.amazon.com/IAM/latest/UserGuide/reference_sigv-create-signed-request.html).
func lightsailSign(r *http.Request, body []byte, id, secret, region, service string, now time.Time) {
	at := now.UTC().Format("20060102T150405Z")
	r.Header.Set("X-Amz-Date", at)
	names, headers := []string{"host"}, "host:"+r.URL.Host+"\n"
	for _, k := range []string{"x-amz-date", "x-amz-target"} {
		if v := r.Header.Get(k); v != "" {
			names, headers = append(names, k), headers+k+":"+v+"\n"
		}
	}
	names, headers = append([]string{"content-type"}, names...), "content-type:"+r.Header.Get("Content-Type")+"\n"+headers
	signed := strings.Join(names, ";")
	hash := func(b []byte) string { sum := sha256.Sum256(b); return hex.EncodeToString(sum[:]) }
	canonical := strings.Join([]string{r.Method, r.URL.EscapedPath(), r.URL.RawQuery, headers, signed, hash(body)}, "\n")
	scope := at[:8] + "/" + region + "/" + service + "/aws4_request"
	key := []byte("AWS4" + secret)
	for _, part := range []string{at[:8], region, service, "aws4_request", "AWS4-HMAC-SHA256\n" + at + "\n" + scope + "\n" + hash([]byte(canonical))} {
		m := hmac.New(sha256.New, key)
		m.Write([]byte(part))
		key = m.Sum(nil)
	}
	r.Header.Set("Authorization", "AWS4-HMAC-SHA256 Credential="+id+"/"+scope+", SignedHeaders="+signed+", Signature="+hex.EncodeToString(key))
}

// words also takes the key out: a refused signature can come with a copy of what was sent.
func (l *lightsail) words(_ int, body []byte) (code, said string) {
	var e struct {
		Type    string `json:"__type"`
		Message string
	}
	_ = json.Unmarshal(body, &e)
	for _, part := range []string{l.id, l.secret} {
		if part != "" {
			e.Message = strings.ReplaceAll(e.Message, part, "***")
		}
	}
	return e.Type[strings.LastIndex(e.Type, "#")+1:], e.Message
}

// lightsailMeans goes by the code, and by the words where all refusals share one code. A key that is wrong and one that
// was asked too often both come with status 403.
func lightsailMeans(_ int, code, said string) *core.Error {
	said = strings.ToLower(said)
	switch code {
	case "InvalidSignatureException", "SignatureDoesNotMatch":
		if strings.Contains(said, "signature expired") || strings.Contains(said, "not yet current") {
			return core.Conflict("clock_wrong", core.Tf("%s says that the clock of this machine is wrong. Set it right and try again.", "%s bu makinenin saatinin yanlış olduğunu söylüyor. Saati düzeltip yeniden deneyin.", lightsailName))
		}
		return errKey(lightsailName)
	case "UnrecognizedClientException", "InvalidClientTokenId", "IncompleteSignature", "ExpiredTokenException", "UnauthenticatedException":
		return errKey(lightsailName)
	case "AccessDeniedException", "NotAuthorized":
		return errRights(lightsailName)
	case "ThrottlingException", "AccountSetupInProgressException", "RegionSetupInProgressException", "RequestTimeoutException":
		return errAway(lightsailName)
	}
	switch {
	case code == "OptInRequired": // comes with status 403, but no other key would help
		return core.Conflict("account_not_ready", core.Tf("%s is not switched on in this account. Sign in there, finish what is asked for and try again.", "%s bu hesapta etkin değil. Oraya giriş yapın, istenenleri tamamlayın ve yeniden deneyin.", lightsailName))
	case code == "InsufficientInstanceCapacity", strings.Contains(said, "insufficientinstancecapacity"), strings.Contains(said, "not enough capacity"):
		return errSoldOut(lightsailName)
	case strings.Contains(said, "quota"), strings.Contains(said, "maximum limit"):
		return errLimit(lightsailName)
	}
	return nil
}

// lightsailList reads all parts of a list. GetStaticIps answers with staticIps, and so on.
func lightsailList[T any](ctx context.Context, l *lightsail, region, action string) (out []T, err error) {
	name := strings.ToLower(action[3:4]) + action[4:]
	for in := map[string]string{}; ; {
		var page map[string]json.RawMessage
		if err := l.call(ctx, region, action, in, &page); err != nil {
			return nil, err
		}
		var part []T
		var next string
		if raw := page[name]; raw != nil {
			err = json.Unmarshal(raw, &part)
		}
		if raw := page["nextPageToken"]; raw != nil {
			err = errors.Join(err, json.Unmarshal(raw, &next))
		}
		if err != nil {
			return nil, errAway(lightsailName).With(err)
		}
		if out = append(out, part...); next == "" {
			return out, nil
		}
		in["pageToken"] = next
	}
}

func (l *lightsail) regions(ctx context.Context, from string) ([]lightsailRegion, error) {
	var out struct{ Regions []lightsailRegion }
	err := l.call(ctx, from, "GetRegions", map[string]bool{"includeAvailabilityZones": true}, &out)
	return out.Regions, err
}

// lightsailAll asks every region at the same time.
func lightsailAll[T any](regions []lightsailRegion, ask func(region string) (T, error)) ([]T, []error) {
	out, errs := make([]T, len(regions)), make([]error, len(regions))
	var all sync.WaitGroup
	for i, r := range regions {
		all.Go(func() { out[i], errs[i] = ask(r.Name) })
	}
	all.Wait()
	return out, errs
}

func (l *lightsail) check(ctx context.Context) error {
	if _, err := l.regions(ctx, lightsailHome); err != nil {
		return err
	}
	// All of these are needed to take a server away again, so a right that is missing is noticed before one is opened.
	for _, what := range []string{"Bundles", "Blueprints", "Instances", "Disks", "StaticIps", "InstanceSnapshots", "DiskSnapshots"} {
		if err := l.call(ctx, lightsailHome, "Get"+what, struct{}{}, nil); err != nil {
			return err
		}
	}
	return nil
}

// plans are the sizes of a region. The company gives the same size another ID in some regions, so here it is called by
// what it has. Left out are Windows, sizes for research, and those without an IPv4 address of their own.
func (l *lightsail) plans(ctx context.Context, region string) (map[string]lightsailPlan, error) {
	all, err := lightsailList[lightsailPlan](ctx, l, region, "GetBundles")
	out := map[string]lightsailPlan{}
	for _, p := range all {
		if !p.IsActive || p.Price <= 0 || p.PublicIpv4AddressCount < 1 || !slices.Contains(p.SupportedPlatforms, "LINUX_UNIX") || len(p.SupportedAppCategories) > 0 {
			continue
		}
		id := fmt.Sprintf("%s-%d-%g-%d", p.InstanceType, p.CPUCount, p.RAMSizeInGb, p.DiskSizeInGb)
		if had, ok := out[id]; !ok || p.Price < had.Price {
			out[id] = p
		}
	}
	return out, err
}

// systems are the images of a region without any app, by our ID.
func (l *lightsail) systems(ctx context.Context, region string) (map[string]string, error) {
	type image struct {
		BlueprintID, Name, Version, Type, Platform string
		IsActive                                   bool
	}
	all, err := lightsailList[image](ctx, l, region, "GetBlueprints")
	out := map[string]string{}
	for _, b := range all {
		if !b.IsActive || b.Type != "os" || b.Platform != "LINUX_UNIX" {
			continue
		}
		name, _, _ := strings.Cut(b.Name, " ")
		version, _, _ := strings.Cut(b.Version, " ") // "24.04 LTS"
		id := systemID(name, version)
		if id == "" { // ubuntu_24_04 says it too
			name, version, _ = strings.Cut(b.BlueprintID, "_")
			id = systemID(name, strings.ReplaceAll(version, "_", "."))
		}
		if id != "" && out[id] == "" {
			out[id] = b.BlueprintID
		}
	}
	return out, err
}

// lightsailCountries is where the regions stand. The API does not say it.
var lightsailCountries = map[string]string{
	"us-east-1": "US", "us-east-2": "US", "us-west-2": "US", "ca-central-1": "CA", "sa-east-1": "BR",
	"eu-central-1": "DE", "eu-west-1": "IE", "eu-west-2": "GB", "eu-west-3": "FR", "eu-north-1": "SE", "eu-south-2": "ES",
	"ap-east-1": "HK", "ap-south-1": "IN", "ap-northeast-1": "JP", "ap-northeast-2": "KR",
	"ap-southeast-1": "SG", "ap-southeast-2": "AU", "ap-southeast-3": "ID", "ap-southeast-5": "MY",
}

func (l *lightsail) offers(ctx context.Context) (Offers, error) {
	o := Offers{Currency: "USD"}
	regions, err := l.regions(ctx, lightsailHome)
	if err != nil {
		return o, err
	}
	plans, errs := lightsailAll(regions, func(r string) (map[string]lightsailPlan, error) { return l.plans(ctx, r) })
	systems, errs2 := lightsailAll(regions, func(r string) (map[string]string, error) { return l.systems(ctx, r) })
	sizes, known := map[string]*Size{}, map[string]bool{}
	for i, r := range regions {
		// One region that does not answer, or that the account did not switch on, does not take away the others.
		if e := cmp.Or(errs[i], errs2[i]); e != nil {
			err = e
			continue
		}
		o.Places = append(o.Places, Place{ID: r.Name, Name: r.DisplayName, Country: lightsailCountries[r.Name]})
		for id, p := range plans[i] {
			if sizes[id] == nil {
				// The API names no processor. The images are for amd64 only.
				sizes[id] = &Size{ID: id, Name: p.Name, Cores: p.CPUCount, Memory: int64(p.RAMSizeInGb * gb), Disk: p.DiskSizeInGb * gb, Arch: "amd64", Prices: map[string]Price{}}
			}
			sizes[id].Prices[r.Name] = Price{Month: strconv.FormatFloat(p.Price, 'f', -1, 64)}
		}
		for id := range systems[i] {
			known[id] = true
		}
	}
	if len(o.Places) == 0 {
		return o, err
	}
	for _, s := range sizes {
		o.Sizes = append(o.Sizes, *s)
	}
	slices.SortFunc(o.Sizes, func(a, b Size) int { return strings.Compare(a.ID, b.ID) })
	for id := range known {
		o.Systems = append(o.Systems, System{ID: id, Name: systemName(id)})
	}
	return o, nil
}

// lightsailStart is what runs as root at the first start. The company's own examples come with and without a #!, so
// it is not certain whose first line counts there: the script becomes a file and runs by itself. The key goes in here as
// well, because the company takes only RSA keys, and gives them to an account that is not root.
func lightsailStart(key, script string) string {
	pack := func(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }
	return "#!/bin/sh\n(umask 077\nmkdir -p /root/.ssh\n" +
		"echo " + pack("\n"+key+"\n") + " | base64 -d >> /root/.ssh/authorized_keys)\n" +
		"f=$(mktemp /root/.first-start.XXXXXX)\n" +
		"echo " + pack(script) + " | base64 -d > \"$f\"\n" +
		"chmod 700 \"$f\"\n\"$f\"\nr=$?\nrm -f \"$f\"\nexit $r\n"
}

func (l *lightsail) create(ctx context.Context, w wish) (machine, error) {
	plans, err := l.plans(ctx, w.Place)
	if err != nil {
		return machine{}, err
	}
	systems, err := l.systems(ctx, w.Place)
	if err != nil {
		return machine{}, err
	}
	regions, err := l.regions(ctx, w.Place)
	if err != nil {
		return machine{}, err
	}
	plan, ok := plans[w.Size]
	if !ok {
		return machine{}, errSoldOut(lightsailName)
	}
	image := systems[w.System]
	if image == "" {
		return machine{}, core.Conflict("no_system", core.Tf("%s has no %s at this place. Choose another system or another place.", "%s bu yerde %s sunmuyor. Başka bir sistem ya da yer seçin.", lightsailName, systemName(w.System)))
	}
	var zones []string
	for _, r := range regions {
		for _, z := range r.AvailabilityZones {
			if r.Name == w.Place && (z.State == "" || strings.EqualFold(z.State, "available")) {
				zones = append(zones, z.ZoneName)
			}
		}
	}
	// A region has several zones, and one of them can be full. Another try begins at another one.
	rand.Shuffle(len(zones), func(i, j int) { zones[i], zones[j] = zones[j], zones[i] })
	at := lightsailAt{w.Place, w.Name, w.Mark}
	var out struct{ Operations []lightsailOperation }
	soldOut := errSoldOut(lightsailName)
	err = soldOut
	for _, zone := range zones {
		// The company takes a name only once in a region, so the same order twice does not make two servers.
		err = l.call(ctx, w.Place, "CreateInstances", map[string]any{
			"instanceNames": []string{w.Name}, "availabilityZone": zone, "blueprintId": image, "bundleId": plan.BundleID,
			"ipAddressType": "dualstack", "userData": lightsailStart(w.Key, w.Script), "tags": []lightsailMark{{lightsailTag, at.id()}},
		}, &out)
		if !errors.Is(err, soldOut) {
			break
		}
	}
	if err == nil {
		err = l.appears(ctx, at, out.Operations)
	}
	if err != nil { // no ID, because whoever gets one takes the server for made
		return machine{}, err
	}
	return machine{ID: at.id()}, nil
}

// appears waits until the company lists a new server, so that nobody takes it for deleted, or says that it could not be
// made. When it says neither in time, the server counts as made.
func (l *lightsail) appears(ctx context.Context, at lightsailAt, ops []lightsailOperation) (failed error) {
	ctx, cancel := context.WithTimeout(ctx, lightsailSeen)
	defer cancel()
	_ = until(ctx, func() (bool, error) {
		for i := range ops {
			if _, failed = l.done(ctx, at.region, &ops[i]); ops[i].Status == "Failed" {
				return true, nil
			}
		}
		failed = nil
		_, err := l.instance(ctx, at)
		return err == nil, nil
	})
	return failed
}

// done tells whether the company finished something.
func (l *lightsail) done(ctx context.Context, region string, o *lightsailOperation) (bool, error) {
	if !o.IsTerminal && o.Status != "Failed" {
		var out struct{ Operation lightsailOperation }
		if err := l.call(ctx, region, "GetOperation", map[string]string{"operationId": o.ID}, &out); err != nil {
			return false, err
		}
		*o = out.Operation
	}
	if o.Status == "Failed" {
		e := lightsailMeans(0, o.ErrorCode, o.ErrorDetails)
		if e == nil {
			e = errRefused(lightsailName, strings.TrimSpace(o.ErrorCode+" "+o.ErrorDetails))
		}
		return true, e
	}
	return o.IsTerminal, nil
}

// lightsailAt is where a server is. Names can be used again after a server was deleted, so the mark belongs to its ID.
// The whole ID is in the tag: Amazon copies tags to snapshots and to every server that people make from them, and such
// a copy is not ours.
type lightsailAt struct{ region, name, mark string }

func (a lightsailAt) id() string { return a.region + "/" + a.name + "/" + a.mark }

func lightsailPlace(id string) (lightsailAt, error) {
	p := strings.Split(id, "/")
	if len(p) != 3 {
		return lightsailAt{}, fmt.Errorf("rent: %q is no server at Lightsail", id)
	}
	return lightsailAt{p[0], p[1], p[2]}, nil
}

func lightsailMarked(tags []lightsailMark, key string) string {
	for _, t := range tags {
		if t.Key == key {
			return t.Value
		}
	}
	return ""
}

func (l *lightsail) instance(ctx context.Context, at lightsailAt) (lightsailInstance, error) {
	var out struct{ Instance lightsailInstance }
	err := l.call(ctx, at.region, "GetInstance", map[string]string{"instanceName": at.name}, &out)
	if refused(err).Code == "NotFoundException" {
		return out.Instance, errGone
	}
	if err != nil {
		return out.Instance, err
	}
	switch lightsailMarked(out.Instance.Tags, lightsailTag) {
	case at.id():
		return out.Instance, nil
	case "": // ours without its tag, or somebody else's: neither may be called gone, nor be deleted
		return out.Instance, core.Conflict("mark_missing", core.Tf("The server %s at %s has lost its tag %s, so it is not certain that it is this one. Look there: put the tag back with the value %s, or delete the server there.", "%s sunucusu (%s) %s etiketini kaybetmiş; bu yüzden aynı sunucu olduğu kesin değil. Oraya bakın: etiketi %s değeriyle geri ekleyin ya da sunucuyu orada silin.", at.name, lightsailName, lightsailTag, at.id()))
	}
	return out.Instance, errGone
}

// opened tells whether there is a rule for a port, for everybody or for some.
func (i *lightsailInstance) opened(port int) bool {
	for _, p := range i.Networking.Ports {
		if (p.Protocol == "tcp" || p.Protocol == "all") && p.FromPort <= port && port <= p.ToPort {
			return true
		}
	}
	return false
}

// machine counts a server as running only when its ports were opened, so that nobody forgets that.
func (i *lightsailInstance) machine(at lightsailAt) machine {
	return machine{ID: at.id(), Address: i.PublicIPAddress, Running: i.State.Name == "running" && lightsailMarked(i.Tags, lightsailOpen) != ""}
}

func (l *lightsail) find(ctx context.Context, mark string) ([]machine, error) {
	regions, err := l.regions(ctx, lightsailHome)
	if err != nil {
		return nil, err
	}
	all, errs := lightsailAll(regions, func(r string) ([]lightsailInstance, error) {
		list, err := lightsailList[lightsailInstance](ctx, l, r, "GetInstances")
		if err != nil && l.closed(ctx, r, err) {
			return nil, nil
		}
		return list, err
	})
	var out []machine
	for n, r := range regions {
		if errs[n] != nil {
			return nil, errs[n]
		}
		for _, i := range all[n] {
			if at := (lightsailAt{r.Name, i.Name, mark}); lightsailMarked(i.Tags, lightsailTag) == at.id() {
				out = append(out, i.machine(at))
			}
		}
	}
	return out, nil
}

// closed tells whether an account cannot use a region at all, so that no server of ours can be there. A region that was
// never switched on does not know the key that the others accept. Some companies forbid their accounts whole regions:
// then the sizes, without which nothing is ordered, are refused as well.
func (l *lightsail) closed(ctx context.Context, region string, err error) bool {
	code := refused(err).Code
	if code == "AccessDeniedException" {
		err = l.call(ctx, region, "GetBundles", struct{}{}, nil)
		return refused(err).Code == code
	}
	return region != lightsailHome && (code == "UnrecognizedClientException" || code == "OptInRequired")
}

// look also opens the ports, because that may take a server that runs. A new one has 22 and 80 open. Once all three are
// seen open a tag says so, and from then on nothing here changes what people choose.
func (l *lightsail) look(ctx context.Context, id string) (machine, error) {
	at, err := lightsailPlace(id)
	if err != nil {
		return machine{}, err
	}
	i, err := l.instance(ctx, at)
	if err != nil {
		return machine{}, err
	}
	if i.State.Name != "running" || i.machine(at).Running {
		return i.machine(at), nil
	}
	ready := true
	for _, port := range []int{22, 80, 443} {
		if i.opened(port) {
			continue
		}
		ready = false
		err := l.call(ctx, at.region, "OpenInstancePublicPorts", map[string]any{"instanceName": at.name, "portInfo": map[string]any{
			"fromPort": port, "toPort": port, "protocol": "tcp", "cidrs": []string{"0.0.0.0/0"}, "ipv6Cidrs": []string{"::/0"},
		}}, nil)
		// This one means that the company is still busy with the server.
		if err != nil && refused(err).Code != "OperationFailureException" {
			return machine{}, err
		}
	}
	if ready {
		if err := l.tag(ctx, at.region, at.name, lightsailOpen, "open"); err != nil {
			return machine{}, err
		}
		i.Tags = append(i.Tags, lightsailMark{lightsailOpen, "open"})
	}
	return i.machine(at), nil
}

func (l *lightsail) tag(ctx context.Context, region, name, key, value string) error {
	return l.drop(ctx, region, "TagResource", map[string]any{"resourceName": name, "tags": []lightsailMark{{key, value}}})
}

// drop deletes or tags one thing and waits until that is done. It does not mind when it was gone.
func (l *lightsail) drop(ctx context.Context, region, action string, in any) error {
	var out struct{ Operations []lightsailOperation }
	if err := l.call(ctx, region, action, in, &out); err != nil {
		if refused(err).Code == "NotFoundException" {
			return nil
		}
		return err
	}
	for i := range out.Operations {
		if err := until(ctx, func() (bool, error) { return l.done(ctx, region, &out.Operations[i]) }); err != nil {
			return err
		}
	}
	return nil
}

// remove takes the server last of what can only be found through it. Disks come after it, because they cannot be deleted
// while they are attached: they get a tag first, so that a second try finds them without the server.
func (l *lightsail) remove(ctx context.Context, id string) error {
	at, err := lightsailPlace(id)
	if err != nil {
		return err
	}
	i, err := l.instance(ctx, at)
	if err == nil {
		err = l.removeServer(ctx, at, i)
	}
	if err != nil && !errors.Is(err, errGone) {
		return err
	}
	return until(ctx, func() (bool, error) {
		disks, err := lightsailList[lightsailDisk](ctx, l, at.region, "GetDisks")
		if err != nil {
			return false, err
		}
		done := true
		for _, d := range disks {
			// Somebody may have given it to another server meanwhile.
			if lightsailMarked(d.Tags, lightsailLeft) != at.id() || d.AttachedTo != "" && d.AttachedTo != at.name {
				continue
			}
			done = false
			if d.State == "available" || d.State == "error" {
				if err := l.drop(ctx, at.region, "DeleteDisk", map[string]any{"diskName": d.Name, "forceDeleteAddOns": true}); err != nil {
					return false, err
				}
			}
		}
		return done, nil
	})
}

func (l *lightsail) removeServer(ctx context.Context, at lightsailAt, i lightsailInstance) error {
	from := []string{i.Arn}
	disks, err := lightsailList[lightsailDisk](ctx, l, at.region, "GetDisks")
	if err != nil {
		return err
	}
	for _, d := range disks {
		if d.IsSystemDisk || d.AttachedTo != at.name {
			continue
		}
		from = append(from, d.Arn)
		if lightsailMarked(d.Tags, lightsailLeft) == at.id() {
			continue
		}
		if err := l.tag(ctx, at.region, d.Name, lightsailLeft, at.id()); err != nil {
			return err
		}
	}
	addresses, err := lightsailList[struct{ Name, AttachedTo string }](ctx, l, at.region, "GetStaticIps")
	if err != nil {
		return err
	}
	for _, a := range addresses {
		if a.AttachedTo == at.name {
			if err := l.drop(ctx, at.region, "ReleaseStaticIp", map[string]string{"staticIpName": a.Name}); err != nil {
				return err
			}
		}
	}
	for _, kind := range []string{"InstanceSnapshot", "DiskSnapshot"} {
		type snapshot struct{ Name, FromInstanceArn, FromDiskArn string }
		all, err := lightsailList[snapshot](ctx, l, at.region, "Get"+kind+"s")
		if err != nil {
			return err
		}
		for _, s := range all {
			if s.FromInstanceArn != "" && slices.Contains(from, s.FromInstanceArn) || s.FromDiskArn != "" && slices.Contains(from, s.FromDiskArn) {
				if err := l.drop(ctx, at.region, "Delete"+kind, map[string]string{strings.ToLower(kind[:1]) + kind[1:] + "Name": s.Name}); err != nil {
					return err
				}
			}
		}
	}
	if err := l.drop(ctx, at.region, "DeleteInstance", map[string]any{"instanceName": at.name, "forceDeleteAddOns": true}); err != nil {
		return err
	}
	return until(ctx, func() (bool, error) {
		_, err := l.instance(ctx, at)
		if errors.Is(err, errGone) {
			return true, nil
		}
		return false, err
	})
}
