package rent

import (
	"context"
	"crypto"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"net/http"
	"net/netip"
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
	googleNamesBase  = "https://dns.googleapis.com"
	googleNamesOn    = "https://console.cloud.google.com/apis/enableflow?apiid=dns.googleapis.com"
	googleNamesTitle = "Google Cloud"
	googleNamesAsked = 100 // so many domains are asked one by one whether the key may change them: 1200 questions a minute are allowed
)

var (
	googleNamesSteps = []core.Text{
		core.Tf("Choose the project that holds your domains under Cloud DNS, open %s and switch on the Cloud DNS API if it is still off.", "Alan adlarınızın Cloud DNS altında durduğu projeyi seçin, %s adresini açın ve kapalıysa Cloud DNS API hizmetini etkinleştirin.", googleNamesOn),
		core.T("On the page Service accounts press \"Create service account\", type a name and press \"Create and continue\".", "Service accounts sayfasında \"Create service account\" düğmesine basın, bir ad yazın ve \"Create and continue\" düğmesine basın."),
		core.T("For all domains of the project choose the role \"DNS Administrator\". For single domains choose \"DNS Reader\" here. Then press \"Continue\" and \"Done\".", "Projedeki bütün alan adları için \"DNS Administrator\" rolünü seçin. Yalnızca bazı alan adları için burada \"DNS Reader\" seçin. Ardından \"Continue\" ve \"Done\" düğmelerine basın."),
		core.T("Only for single domains: on the page Cloud DNS zones select the domain, press \"Add principal\", paste the email address of the service account under \"New principals\", choose the role \"DNS Administrator\" and press \"Save\".", "Yalnızca bazı alan adları için: Cloud DNS zones sayfasında alan adını işaretleyin, \"Add principal\" düğmesine basın, \"New principals\" altına hizmet hesabının e-posta adresini yapıştırın, \"DNS Administrator\" rolünü seçin ve \"Save\" düğmesine basın."),
		core.T("Click the new account on the page Service accounts, open \"Keys\", press \"Add key\" and \"Create new key\", choose \"JSON\" and press \"Create\". Open the file that is downloaded and copy everything in it.", "Service accounts sayfasında yeni hesaba tıklayın, \"Keys\" sekmesini açın, \"Add key\" ve \"Create new key\" seçeneklerine basın, \"JSON\" seçin ve \"Create\" düğmesine basın. İndirilen dosyayı açıp içindeki her şeyi kopyalayın."),
	}
	googleNamesNote = core.T("Only domains in the project of the service account are found, and only public ones. Many organizations forbid making keys (\"Disable service account key creation\"); an administrator there can make an exception for one project.", "Yalnızca hizmet hesabının projesindeki alan adları bulunur, onların da yalnızca herkese açık olanları. Birçok kuruluş anahtar oluşturmayı yasaklar (\"Disable service account key creation\"); oradaki bir yönetici tek bir proje için istisna tanımlayabilir.")

	googleNamesProject = lazyre.New(`^[a-z0-9][a-z0-9.:-]*$`)
)

// googleBook is Cloud DNS. All values of one name and kind are one set there. A set is changed by deleting it exactly
// as it was read and adding it anew in the same request, so a change of somebody else in between is noticed.
type googleBook struct {
	project, email, keyID, login string
	key                          *rsa.PrivateKey
	wire                         *wire

	mu    sync.Mutex
	token string
	ends  time.Time
}

func googleNames(k key, base string, c *http.Client) (book, error) {
	var f struct {
		Type    string `json:"type"`
		Project string `json:"project_id"`
		ID      string `json:"private_key_id"`
		Key     string `json:"private_key"`
		Email   string `json:"client_email"`
	}
	wrong := core.Bad("key", "bad_key", core.T("This is not the key file of a service account. Copy the whole text of the JSON file that Google Cloud gave you.", "Bu, bir hizmet hesabının anahtar dosyası değil. Google Cloud'un verdiği JSON dosyasının bütün metnini kopyalayın."))
	if json.Unmarshal([]byte(k["key"]), &f) != nil || f.Type != "service_account" || f.Email == "" || !googleNamesProject.MatchString(f.Project) {
		return nil, wrong
	}
	block, _ := pem.Decode([]byte(f.Key))
	if block == nil {
		return nil, wrong
	}
	parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	private, ok := parsed.(*rsa.PrivateKey)
	if err != nil || !ok {
		return nil, wrong
	}
	g := &googleBook{project: f.Project, email: f.Email, keyID: f.ID, key: private, login: base + "/token"}
	if base == googleNamesBase {
		g.login = "https://oauth2.googleapis.com/token"
	}
	g.wire = &wire{name: googleNamesTitle, base: base, http: c, sign: g.sign, words: googleNamesWords, means: g.means}
	return g, nil
}

func (g *googleBook) sign(r *http.Request, _ []byte) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if time.Now().After(g.ends) {
		if err := g.enter(r.Context()); err != nil {
			return err
		}
	}
	r.Header.Set("Authorization", "Bearer "+g.token)
	return nil
}

// enter changes a letter signed with the key into a token that works for an hour, and only for DNS.
func (g *googleBook) enter(ctx context.Context) error {
	now := time.Now()
	part := func(v any) string { raw, _ := json.Marshal(v); return base64.RawURLEncoding.EncodeToString(raw) }
	letter := part(map[string]string{"alg": "RS256", "typ": "JWT", "kid": g.keyID}) + "." + part(map[string]any{
		"iss": g.email, "scope": "https://www.googleapis.com/auth/ndev.clouddns.readwrite", "aud": "https://oauth2.googleapis.com/token",
		"iat": now.Unix(), "exp": now.Add(time.Hour).Unix(),
	})
	sum := sha256.Sum256([]byte(letter))
	sig, err := rsa.SignPKCS1v15(nil, g.key, crypto.SHA256, sum[:])
	if err != nil {
		return err
	}
	form := url.Values{"grant_type": {"urn:ietf:params:oauth:grant-type:jwt-bearer"}, "assertion": {letter + "." + base64.RawURLEncoding.EncodeToString(sig)}}
	r, err := http.NewRequestWithContext(ctx, http.MethodPost, g.login, strings.NewReader(form.Encode()))
	if err != nil {
		return err
	}
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	res, err := g.wire.http.Do(r)
	if err != nil {
		return errAway(googleNamesTitle).With(withoutAddress(err))
	}
	defer res.Body.Close()
	var a struct {
		Token  string `json:"access_token"`
		Lasts  int    `json:"expires_in"`
		Error  string `json:"error"`
		Reason string `json:"error_description"`
	}
	raw, err := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if err == nil {
		err = json.Unmarshal(raw, &a)
	}
	why := &refusal{Status: res.StatusCode, Code: a.Error, Said: a.Reason}
	switch {
	case strings.Contains(a.Reason, "reasonable timeframe"):
		return core.Conflict("wrong_clock", core.T("Google Cloud refused the key because the clock of this machine is wrong. Set the time, then try again.", "Google Cloud, bu makinenin saati yanlış olduğu için anahtarı reddetti. Saati düzeltip yeniden deneyin.")).With(why)
	case a.Error != "" && res.StatusCode < 500 && res.StatusCode != http.StatusTooManyRequests:
		return errKey(googleNamesTitle).With(why)
	case err != nil || a.Token == "":
		return errAway(googleNamesTitle).With(why)
	}
	g.token, g.ends = a.Token, now.Add(time.Duration(a.Lasts)*time.Second-time.Minute)
	return nil
}

func googleNamesWords(_ int, raw []byte) (code, said string) {
	var a struct {
		Error struct {
			Message, Status string
			Errors          []struct{ Reason string }
		}
	}
	if json.Unmarshal(raw, &a) != nil {
		return "", ""
	}
	if e := a.Error.Errors; len(e) > 0 && e[0].Reason != "" {
		return e[0].Reason, a.Error.Message
	}
	return a.Error.Status, a.Error.Message
}

func (g *googleBook) means(_ int, code, said string) *core.Error {
	switch code {
	case "accessNotConfigured":
		return core.Conflict("api_off", core.Tf("The Cloud DNS API is still switched off in this project. Open %s, switch it on, wait a few minutes and try again.", "Cloud DNS API bu projede henüz kapalı. %s adresini açıp etkinleştirin, birkaç dakika bekleyip yeniden deneyin.", googleNamesOn+"&project="+url.QueryEscape(g.project)))
	case "inactiveBillingState":
		return core.Conflict("account_payment", core.T("Google Cloud keeps the DNS of this project only while billing is switched on. Switch it on there and try again in a few minutes.", "Google Cloud bu projenin DNS kayıtlarıyla ancak faturalandırma açıkken ilgilenir. Orada açın ve birkaç dakika sonra yeniden deneyin."))
	case "rateLimitExceeded", "userRateLimitExceeded":
		return errAway(googleNamesTitle)
	case "quotaExceeded":
		return errRefused(googleNamesTitle, said)
	case "cnameResourceRecordSetConflict":
		return googleNamesTaken()
	}
	return nil
}

func googleNamesTaken() *core.Error {
	return core.Conflict("record_exists", core.T("Google Cloud already has another record under this name, and the two cannot stand side by side. Delete the other one there, or choose another name.", "Google Cloud'da bu ad altında başka bir kayıt var ve ikisi yan yana duramaz. Oradaki kaydı silin ya da başka bir ad seçin."))
}

func googleNamesSteered() *core.Error {
	return core.Conflict("record_steered", core.T("At Google Cloud a routing policy decides where this name leads. Such a record is not changed from here. Change it there, or choose another name.", "Google Cloud'da bu adın nereye gideceğine bir yönlendirme politikası (routing policy) karar veriyor. Böyle bir kayıt buradan değiştirilmez. Orada değiştirin ya da başka bir ad seçin."))
}

// googleBookZone is a domain. Its name is a word somebody chose for it, not the domain.
type googleBookZone struct{ Name, DNSName, Visibility string }

// list returns the domains the whole world can ask for: all of them, or those with this name.
func (g *googleBook) list(ctx context.Context, domain string) (out []googleBookZone, err error) {
	q := url.Values{}
	if domain != "" {
		q.Set("dnsName", domain+".")
	}
	for {
		var page struct {
			ManagedZones  []googleBookZone
			NextPageToken string
		}
		if err := g.wire.do(ctx, "GET", "/dns/v1/projects/"+g.project+"/managedZones", q, nil, &page); err != nil {
			return nil, err
		}
		for _, z := range page.ManagedZones {
			z.DNSName = strings.ToLower(strings.TrimSuffix(z.DNSName, "."))
			if z.Visibility != "private" && (domain == "" || z.DNSName == domain) {
				out = append(out, z)
			}
		}
		if page.NextPageToken == "" {
			return out, nil
		}
		q.Set("pageToken", page.NextPageToken)
	}
}

func (g *googleBook) at(z googleBookZone) string {
	return "/dns/v1/projects/" + g.project + "/managedZones/" + url.PathEscape(z.Name)
}

func (g *googleBook) may(ctx context.Context, z googleBookZone) (bool, error) {
	need := "dns.changes.create"
	var has struct{ Permissions []string }
	err := g.wire.do(ctx, "POST", g.at(z)+":testIamPermissions", nil, map[string]any{"permissions": []string{need}}, &has)
	return slices.Contains(has.Permissions, need), err
}

func (g *googleBook) try(ctx context.Context) error {
	all, err := g.list(ctx, "")
	if err != nil {
		return err
	}
	for _, z := range all[:min(len(all), googleNamesAsked)] {
		if ok, err := g.may(ctx, z); ok || err != nil {
			return err
		}
	}
	if len(all) == 0 || len(all) > googleNamesAsked {
		return nil
	}
	return errRights(googleNamesTitle)
}

func (g *googleBook) zones(ctx context.Context) ([]string, error) {
	all, err := g.list(ctx, "")
	if err != nil {
		return nil, err
	}
	out := []string{}
	for _, z := range all {
		if len(all) <= googleNamesAsked {
			if ok, err := g.may(ctx, z); err != nil {
				return nil, err
			} else if !ok {
				continue
			}
		}
		if !slices.Contains(out, z.DNSName) {
			out = append(out, z.DNSName)
		}
	}
	return out, nil
}

// find returns the path of a domain.
func (g *googleBook) find(ctx context.Context, domain string) (string, error) {
	all, err := g.list(ctx, domain)
	switch {
	case err != nil:
		return "", err
	case len(all) == 0:
		return "", core.Conflict("zone_gone", core.Tf("Google Cloud no longer keeps %s in this project, or the key may not see it.", "Google Cloud bu projede artık %s alan adını tutmuyor ya da anahtar onu göremiyor.", domain))
	case len(all) > 1:
		return "", core.Conflict("zone_twice", core.Tf("This project has more than one public zone for %s, and only one of them is in use. Delete the others at Google Cloud, then try again.", "Bu projede %s için birden fazla herkese açık bölge (zone) var ve yalnızca biri kullanılıyor. Diğerlerini Google Cloud'da silip yeniden deneyin.", domain))
	}
	return g.at(all[0]), nil
}

// googleBookSet is a set as it came, with every setting in it, because it is given back in the same words.
type googleBookSet map[string]json.RawMessage

func (s googleBookSet) read(field string, out any) { _ = json.Unmarshal(s[field], out) }

// steered returns the values a routing policy chooses from.
func (s googleBookSet) steered() (out []string) {
	var walk func(v any, take bool)
	walk = func(v any, take bool) {
		switch v := v.(type) {
		case string:
			if take {
				out = append(out, v)
			}
		case []any:
			for _, x := range v {
				walk(x, take)
			}
		case map[string]any:
			for k, x := range v {
				walk(x, k == "rrdatas" || k == "externalEndpoints")
			}
		}
	}
	var policy any
	s.read("routingPolicy", &policy)
	walk(policy, false)
	return out
}

// sets returns everything that stands under one name, of every kind.
func (g *googleBook) sets(ctx context.Context, at, name string) (out []googleBookSet, err error) {
	q := url.Values{"name": {strings.ToLower(name) + "."}}
	for {
		var page struct {
			RRSets        []googleBookSet
			NextPageToken string
		}
		if err := g.wire.do(ctx, "GET", at+"/rrsets", q, nil, &page); err != nil {
			return nil, err
		}
		for _, s := range page.RRSets {
			var is string
			if s.read("name", &is); strings.EqualFold(is, name+".") {
				out = append(out, s)
			}
		}
		if page.NextPageToken == "" {
			return out, nil
		}
		q.Set("pageToken", page.NextPageToken)
	}
}

func (g *googleBook) records(ctx context.Context, zone, name string) ([]record, error) {
	at, err := g.find(ctx, zone)
	if err != nil {
		return nil, err
	}
	sets, err := g.sets(ctx, at, name)
	if err != nil {
		return nil, err
	}
	out := []record{}
	for _, s := range sets {
		r := record{Name: strings.ToLower(name)}
		s.read("type", &r.Type)
		s.read("ttl", &r.TTL)
		if !slices.Contains([]string{"A", "AAAA", "CNAME", "TXT"}, r.Type) {
			continue
		}
		var values []string
		s.read("rrdatas", &values)
		for _, v := range append(values, s.steered()...) {
			r.Value = googleBookPlain(r.Type, v)
			out = append(out, r)
		}
	}
	return out, nil
}

func (g *googleBook) add(ctx context.Context, zone string, r record) error {
	return g.change(ctx, zone, r, true)
}

func (g *googleBook) drop(ctx context.Context, zone string, r record) error {
	return g.change(ctx, zone, r, false)
}

// change reads again and begins anew when somebody else changed the same set in between.
func (g *googleBook) change(ctx context.Context, zone string, r record, put bool) error {
	at, err := g.find(ctx, zone)
	if err != nil {
		return err
	}
	tries := 0
	return until(ctx, func() (bool, error) {
		err := g.once(ctx, at, r, put)
		no := refused(err)
		if no.Status != http.StatusPreconditionFailed && !slices.Contains([]string{"preconditionFailed", "conditionNotMet", "alreadyExists", "notFound"}, no.Code) {
			return true, err
		}
		if tries++; tries == 5 {
			return true, errAway(googleNamesTitle).With(err)
		}
		return false, nil
	})
}

func (g *googleBook) once(ctx context.Context, at string, r record, put bool) error {
	sets, err := g.sets(ctx, at, r.Name)
	if err != nil {
		return err
	}
	var old googleBookSet
	other := false
	for _, s := range sets {
		var is string
		if s.read("type", &is); is == r.Type {
			old = s
		} else {
			other = other || is == "CNAME" || r.Type == "CNAME"
		}
	}
	var values []string
	old.read("rrdatas", &values)
	want := googleBookPlain(r.Type, googleBookRaw(r.Type, r.Value))
	ours := func(v string) bool { return googleBookPlain(r.Type, v) == want }
	if steered := old.steered(); old["routingPolicy"] != nil && (put || slices.ContainsFunc(steered, ours)) {
		return googleNamesSteered()
	}
	if slices.ContainsFunc(values, ours) == put {
		return nil
	}
	if put && (other || r.Type == "CNAME" && old != nil) {
		return googleNamesTaken()
	}
	if put {
		values = append(values, googleBookRaw(r.Type, r.Value))
	} else {
		values = slices.DeleteFunc(values, ours)
	}
	var change struct {
		Additions []any `json:"additions,omitempty"`
		Deletions []any `json:"deletions,omitempty"`
	}
	if old != nil {
		change.Deletions = []any{old}
	}
	if len(values) > 0 {
		next := map[string]any{"name": strings.ToLower(r.Name) + ".", "type": r.Type, "ttl": max(r.TTL, 1)}
		for k, v := range old {
			next[k] = v
		}
		delete(next, "signatureRrdatas") // it belongs to the old values, and Google makes it
		next["rrdatas"] = values
		change.Additions = []any{next}
	}
	return g.wire.do(ctx, "POST", at+"/changes", nil, change, nil)
}

// googleBookRaw writes a value as it stands in a zone. One piece of a text holds at most 255 bytes,
// and a byte that is no ASCII letter is three digits after a backslash (RFC 1035, 5.1).
func googleBookRaw(kind, v string) string {
	switch kind {
	case "CNAME":
		return strings.TrimSuffix(v, ".") + "."
	case "TXT":
		var b strings.Builder
		for i := range len(v) {
			if i > 0 && i%255 == 0 {
				b.WriteString(`" "`)
			}
			switch c := v[i]; {
			case c == '"' || c == '\\':
				b.WriteString(`\` + string(c))
			case c < ' ' || c > '~':
				fmt.Fprintf(&b, `\%03d`, c)
			default:
				b.WriteByte(c)
			}
		}
		return `"` + b.String() + `"`
	}
	return v
}

// googleBookPlain is the other way round. Pieces of a text may stand without quotation marks, and a byte may be written
// as three digits after a backslash.
func googleBookPlain(kind, v string) string {
	switch kind {
	case "CNAME":
		return strings.ToLower(strings.TrimSuffix(v, "."))
	case "A", "AAAA":
		if ip, err := netip.ParseAddr(v); err == nil {
			return ip.String()
		}
		return v
	}
	var out []byte
	quoted := false
	for i := 0; i < len(v); i++ {
		switch c := v[i]; {
		case c == '"':
			quoted = !quoted
		case c == '\\' && i+1 < len(v):
			if i+3 < len(v) {
				if n, err := strconv.ParseUint(v[i+1:i+4], 10, 8); err == nil {
					out = append(out, byte(n))
					i += 3
					continue
				}
			}
			i++
			out = append(out, v[i])
		case quoted || c != ' ' && c != '\t':
			out = append(out, c)
		}
	}
	return string(out)
}
