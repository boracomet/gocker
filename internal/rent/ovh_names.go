package rent

import (
	"cmp"
	"context"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/boracomet/gocker/internal/core"
)

// The DNS of OVHcloud is built from the description of its API (https://api.eu.ovhcloud.com/1.0/domain.json and
// auth.json) and the guides on https://docs.ovhcloud.com. Every record there has an ID of its own, so that adding and
// deleting one never touches another. Nothing of it counts before the domain is refreshed.

// ovhNamesRights is what a key needs for DNS, as the page for making keys takes it. For a single domain, its name takes
// the place of the first * in each of them.
const ovhNamesRights = "GET=/auth/currentCredential&GET=/domain/zone&GET=/domain/zone/*/record&GET=/domain/zone/*/record/*" +
	"&POST=/domain/zone/*/record&POST=/domain/zone/*/refresh&DELETE=/domain/zone/*/record/*"

const ovhNamesMake = "https://api.eu.ovhcloud.com/createToken/?" + ovhNamesRights

var ovhNamesSteps = []core.Text{
	core.T("Open the page for making the keys and sign in. If your account is in Canada, Asia or the United States, first write ca or us in place of eu in its address.",
		"Anahtarların oluşturulduğu sayfayı açıp oturum açın. Hesabınız Kanada, Asya ya da Amerika Birleşik Devletleri'ndeyse önce adresteki eu yerine ca ya da us yazın."),
	core.T("The fields under “Rights” are filled in already. If the keys should change only one domain, write its name in place of the first * in every line, for example /domain/zone/example.com/record.",
		"“Rights” altındaki alanlar önceden doldurulmuştur. Anahtarlar yalnızca tek bir alan adını değiştirebilsin istiyorsanız her satırdaki ilk * yerine o alan adını yazın, örneğin /domain/zone/example.com/record."),
	core.T("Type a name, such as Gocker. Under “Validity” choose “Unlimited”: when the keys run out, names and certificates can no longer be renewed. Then click “Create keys”.",
		"Gocker gibi bir ad yazın. “Validity” altında “Unlimited” seçin: anahtarların süresi dolarsa adlar ve sertifikalar artık yenilenemez. Ardından “Create keys” düğmesine tıklayın."),
	core.T("Copy the three keys right away and paste them here.", "Üç anahtarı hemen kopyalayıp buraya yapıştırın."),
}

var ovhNamesNote = core.T("This works for domains that use the DNS servers of OVHcloud. A domain can be listed there although its DNS is kept somewhere else.",
	"Bu, OVHcloud'un DNS sunucularını kullanan alan adları için çalışır. Bir alan adı, DNS'i başka bir yerde tutulsa da orada listelenebilir.")

type ovhBook struct{ *wire }

func ovhNames(k key, base string, c *http.Client) (book, error) {
	part := func(id string) string { return strings.TrimSpace(k[id]) }
	where := strings.ToLower(part("where"))
	if where != "eu" && where != "ca" && where != "us" {
		return nil, core.Bad("where", "bad_place_of_account", core.T("Type eu, ca or us, depending on where your OVHcloud account is.", "OVHcloud hesabınızın yerine göre eu, ca ya da us yazın."))
	}
	open := &wire{name: "OVHcloud", base: strings.Replace(base, "//api.eu.", "//api."+where+".", 1), http: c, words: ovhNamesWords, means: ovhNamesMeans}
	signed := *open
	signed.sign = ovhNamesSign(open, part("app"), part("secret"), part("consumer"))
	return ovhBook{&signed}, nil
}

// ovhNamesSign goes by the clock of the company, because it refuses a signature when that of this machine is wrong.
func ovhNamesSign(open *wire, app, secret, consumer string) func(*http.Request, []byte) error {
	var mu sync.Mutex
	var known bool
	var ahead time.Duration
	return func(r *http.Request, body []byte) error {
		mu.Lock()
		defer mu.Unlock()
		if !known {
			var now int64
			if err := open.do(r.Context(), "GET", "/auth/time", nil, nil, &now); err != nil {
				return err
			}
			ahead, known = time.Until(time.Unix(now, 0)), true
		}
		at := strconv.FormatInt(time.Now().Add(ahead).Unix(), 10)
		sum := sha1.Sum([]byte(strings.Join([]string{secret, consumer, r.Method, r.URL.String(), string(body), at}, "+")))
		r.Header.Set("X-Ovh-Application", app)
		r.Header.Set("X-Ovh-Consumer", consumer)
		r.Header.Set("X-Ovh-Timestamp", at)
		r.Header.Set("X-Ovh-Signature", "$1$"+hex.EncodeToString(sum[:]))
		return nil
	}
}

func ovhNamesWords(_ int, body []byte) (code, said string) {
	var a struct{ Class, ErrorCode, Message string }
	_ = json.Unmarshal(body, &a) // what is no JSON has no words
	return cmp.Or(a.ErrorCode, a.Class), a.Message
}

// ovhNamesMeans goes by the words, because a wrong key, a missing right and much else are all answered with 403.
func ovhNamesMeans(status int, code, said string) *core.Error {
	low := strings.ToLower(code + " " + said)
	switch {
	case status == http.StatusTooManyRequests || status >= 500 || status < 400:
		return nil
	case strings.Contains(low, "granted"):
		return errRights("OVHcloud")
	case strings.Contains(low, "application key"), strings.Contains(low, "credential"), strings.Contains(low, "signature"):
		return errKey("OVHcloud")
	case status == http.StatusForbidden && said != "":
		return errRefused("OVHcloud", said)
	}
	return nil
}

func ovhNamesPath(zone, rest string) string { return "/domain/zone/" + url.PathEscape(zone) + rest }

// seen returns the domains of the account and those among them that this key may change: the rights of a key can be
// limited to some, but the list always holds all.
func (b ovhBook) seen(ctx context.Context) (all, ours []string, err error) {
	var key struct {
		Status string
		Rules  []struct{ Method, Path string }
	}
	if err := b.do(ctx, "GET", "/auth/currentCredential", nil, nil, &key); err != nil {
		return nil, nil, err
	}
	if key.Status != "validated" { // expired, refused, or nobody has agreed to it yet
		return nil, nil, errKey(b.name)
	}
	if err := b.do(ctx, "GET", "/domain/zone", nil, nil, &all); err != nil {
		return nil, nil, err
	}
	var may []*regexp.Regexp
	for _, r := range key.Rules {
		may = append(may, regexp.MustCompile("^"+regexp.QuoteMeta(r.Method)+" "+strings.ReplaceAll(regexp.QuoteMeta(r.Path), `\*`, ".*")+"$"))
	}
	for _, zone := range all {
		needs := []string{"GET " + ovhNamesPath(zone, "/record"), "GET " + ovhNamesPath(zone, "/record/1"), "POST " + ovhNamesPath(zone, "/record"),
			"DELETE " + ovhNamesPath(zone, "/record/1"), "POST " + ovhNamesPath(zone, "/refresh")}
		if !slices.ContainsFunc(needs, func(n string) bool {
			return !slices.ContainsFunc(may, func(m *regexp.Regexp) bool { return m.MatchString(n) })
		}) {
			ours = append(ours, strings.ToLower(strings.TrimSuffix(zone, ".")))
		}
	}
	return all, ours, nil
}

func (b ovhBook) try(ctx context.Context) error {
	all, ours, err := b.seen(ctx)
	if err == nil && len(all) > 0 && len(ours) == 0 {
		return errRights(b.name)
	}
	return err
}

func (b ovhBook) zones(ctx context.Context) ([]string, error) {
	_, ours, err := b.seen(ctx)
	return ours, err
}

func (b ovhBook) records(ctx context.Context, zone, name string) ([]record, error) {
	path, short := ovhNamesPath(zone, "/record"), under(zone, name, "")
	var ids []int64
	if err := b.do(ctx, "GET", path, url.Values{"subDomain": {short}}, nil, &ids); err != nil {
		return nil, err
	}
	// The domain itself always has records, those of its name servers. When none are found, they are kept there without
	// a name instead of an empty one, and only the whole list shows them.
	if short == "" && len(ids) == 0 {
		if err := b.do(ctx, "GET", path, nil, nil, &ids); err != nil {
			return nil, err
		}
	}
	var out []record
	for _, n := range ids {
		var a struct {
			FieldType, SubDomain, Target string
			TTL                          int
		}
		id := strconv.FormatInt(n, 10)
		err := b.do(ctx, "GET", path+"/"+id, nil, nil, &a)
		if refused(err).Status == http.StatusNotFound { // somebody deleted it just now
			continue
		}
		if err != nil {
			return nil, err
		}
		// The search takes _ for any letter, so that _acme-challenge finds others too.
		if !strings.EqualFold(a.SubDomain, short) {
			continue
		}
		r := record{Type: a.FieldType, Name: name, Value: a.Target, TTL: a.TTL, id: id}
		switch r.Type {
		case "A", "AAAA":
		case "CNAME":
			// Without a point the domain is put behind it, even when it stands there already.
			if r.Value = strings.TrimSuffix(a.Target, "."); r.Value == a.Target {
				r.Value += "." + zone
			}
		case "TXT":
			r.Value = unquoted(a.Target)
		default:
			continue
		}
		out = append(out, r)
	}
	return out, nil
}

func (b ovhBook) add(ctx context.Context, zone string, r record) error {
	there, err := b.records(ctx, zone, r.Name)
	if err != nil {
		return err
	}
	if !slices.ContainsFunc(there, r.same) { // it is there when only the refresh failed the last time
		value := r.Value
		if r.Type == "CNAME" {
			value = strings.TrimSuffix(value, ".") + "."
		}
		in := map[string]any{"fieldType": r.Type, "subDomain": under(zone, r.Name, ""), "target": value, "ttl": max(r.TTL, 60)}
		if err := b.do(ctx, "POST", ovhNamesPath(zone, "/record"), nil, in, nil); err != nil {
			return err
		}
	}
	return b.refresh(ctx, zone)
}

func (b ovhBook) drop(ctx context.Context, zone string, r record) error {
	there, err := b.records(ctx, zone, r.Name)
	if err != nil {
		return err
	}
	for _, o := range there {
		if !o.same(r) || r.id != "" && r.id != o.id { // the same line can stand there twice, when an answer to add came too late
			continue
		}
		err := b.do(ctx, "DELETE", ovhNamesPath(zone, "/record/"+o.id), nil, nil, nil)
		if err != nil && refused(err).Status != http.StatusNotFound {
			return err
		}
	}
	return b.refresh(ctx, zone) // also when it was gone already: maybe only the refresh failed the last time
}

// refresh makes the name servers read the domain again.
func (b ovhBook) refresh(ctx context.Context, zone string) error {
	return b.do(ctx, "POST", ovhNamesPath(zone, "/refresh"), nil, nil, nil)
}
