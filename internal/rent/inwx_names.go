package rent

import (
	"context"
	"crypto/hmac"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/base32"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/cookiejar"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/boracomet/gocker/internal/core"
)

const (
	inwxLeast = 300 // seconds; INWX remembers no record for less
	inwxPage  = 100 // domains in one answer
)

// inwxKind is INWX, which only keeps names for us.
var inwxKind = &kind{
	ID: "inwx", Name: "INWX", Base: "https://api.domrobot.com", Make: "https://www.inwx.com/en/customer",
	Fields: []Field{
		{ID: "user", Label: core.T("User name", "Kullanıcı adı"), Help: core.T("Best of an account that is only for this.", "Tercihen yalnızca bu iş için açılmış bir hesabın adı.")},
		{ID: "password", Label: core.T("Password", "Parola"), Secret: true},
		{ID: "secret", Label: core.T("Secret of the Mobile TAN", "Mobile TAN gizli anahtarı"), Secret: true, Help: core.T(
			"Only when this account asks for a code from an app. It is the long row of letters and digits INWX shows when Mobile TAN is switched on, not the code with six digits.",
			"Yalnızca bu hesap bir uygulamadan kod istiyorsa gerekir. Altı haneli kod değil, Mobile TAN açılırken INWX'in gösterdiği uzun harf ve rakam dizisidir.")},
	},
	Steps: []core.Text{
		core.T("Best is a sub-account only for this, with a password of its own. INWX offers sub-accounts to its larger customers; ask its support if you find none in your customer area.", "En iyisi, yalnızca bu iş için açılmış, kendi parolası olan bir alt hesaptır. INWX alt hesapları büyük müşterilerine sunuyor; müşteri alanınızda bulamazsanız destek ekibine sorun."),
		core.T("Give the sub-account only the role DNS, and take every other role away from it. Then it can change names, but cannot order or delete domains.", "Alt hesaba yalnızca DNS rolünü verin, diğer bütün rolleri kaldırın. Böylece adları değiştirebilir ama alan adı sipariş edemez ya da silemez."),
		core.T("When Mobile TAN is on for the account (\"Settings\", \"Access details\"), its secret is needed here too. You get it while you switch Mobile TAN on.", "Hesapta Mobile TAN açıksa (\"Settings\", \"Access details\") onun gizli anahtarı da burada gerekir. Bu anahtarı Mobile TAN'ı açarken alırsınız."),
		core.T("Enter the user name and the password of the account here.", "Hesabın kullanıcı adını ve parolasını buraya girin."),
	},
	Note: core.T(
		"INWX has no keys, only a user name and a password. Those of your main account can do everything there, also order and delete domains. The role DNS counts for all domains of the account. If you had INWX limit its API to certain addresses, the address of this machine has to be among them.",
		"INWX'te anahtar yoktur, yalnızca kullanıcı adı ve parola vardır. Ana hesabınızınkilerle orada her şey yapılabilir, alan adı siparişi ve silme de. DNS rolü hesabınızdaki bütün alan adları için geçerlidir. INWX'ten API'yi belirli adreslerle sınırlamasını istediyseniz bu makinenin adresi de aralarında olmalıdır."),
	names: inwxNames,
}

// inwxBooks holds the books that are signed in. Every task asks for a new one, but INWX limits the number of sessions, and
// takes a code from an app only once.
var inwxBooks sync.Map

// inwxNames needs the fields "user" and "password", and "secret" when two-step sign-in is on.
func inwxNames(k key, base string, c *http.Client) (book, error) {
	secret := strings.NewReplacer(" ", "", "-", "", "=", "").Replace(strings.ToUpper(strings.TrimSpace(k["secret"])))
	seed, err := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(secret)
	if err != nil {
		return nil, errInwxSecret()
	}
	user, password := strings.TrimSpace(k["user"]), strings.Trim(k["password"], "\r\n")
	id := sha256.Sum256([]byte(strings.Join([]string{base, user, password, secret}, "\x00")))
	if b, ok := inwxBooks.Load(id); ok {
		return b.(*inwxBook), nil
	}
	jar, err := cookiejar.New(nil)
	if err != nil {
		return nil, err
	}
	own := *c
	own.Jar = jar // the session is a cookie
	return &inwxBook{wire: wire{name: "INWX", base: base, http: &own, words: inwxWords},
		id: id, user: user, password: password, seed: seed, now: time.Now}, nil
}

func errInwxSecret() *core.Error {
	return core.Bad("secret", "bad_key", core.T(
		"INWX asks this account for a code from an app, and the secret for it is missing or wrong. Enter the secret of the Mobile TAN, or use a sub-account without it.",
		"INWX bu hesaptan bir uygulamanın ürettiği kodu istiyor, bunun gizli anahtarı ise eksik ya da yanlış. Mobile TAN gizli anahtarını girin ya da Mobile TAN'ı kapalı bir alt hesap kullanın."))
}

type inwxBook struct {
	wire
	id             [sha256.Size]byte
	user, password string
	seed           []byte
	now            func() time.Time

	mu sync.Mutex // one question at a time, so that nobody signs in twice
	in bool       // there is a session
}

type inwxAnswer struct {
	Code        int
	Msg, Reason string
	ResData     json.RawMessage
}

func inwxWords(_ int, body []byte) (code, said string) {
	var a inwxAnswer
	if json.Unmarshal(body, &a) != nil || a.Code == 0 {
		return "", ""
	}
	if a.Reason == "" {
		a.Reason = a.Msg
	}
	return strconv.Itoa(a.Code), a.Reason
}

// inwxStatus says a result code of INWX, which always answers with 200, as a status of HTTP.
func inwxStatus(code int) int {
	switch {
	case code == 1200 || code == 2200 || code == 2501:
		return http.StatusUnauthorized
	case code == 2201:
		return http.StatusForbidden
	case code == 2400 || code >= 2500 || code < 1000:
		return http.StatusServiceUnavailable
	case code >= 2000:
		return http.StatusConflict
	}
	return http.StatusOK
}

func (b *inwxBook) call(ctx context.Context, method string, params, out any) error {
	var raw json.RawMessage
	if err := b.do(ctx, http.MethodPost, "/jsonrpc/", nil, map[string]any{"method": method, "params": params}, &raw); err != nil {
		return err
	}
	var a inwxAnswer
	if err := json.Unmarshal(raw, &a); err != nil {
		return errAway(b.name).With(err)
	}
	if status := inwxStatus(a.Code); status != http.StatusOK {
		b.in = b.in && a.Code < 2500 // from there on INWX has ended the session
		return b.no(status, raw)
	}
	if out == nil || len(a.ResData) == 0 {
		return nil
	}
	if err := json.Unmarshal(a.ResData, out); err != nil {
		return errAway(b.name).With(err)
	}
	return nil
}

// ask calls a method within a session. INWX does not say how long one lives, only that a call without one is refused.
func (b *inwxBook) ask(ctx context.Context, method string, params, out any) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.in {
		err := b.call(ctx, method, params, out)
		if code := refused(err).Code; code != "2002" && code != "2200" {
			return err
		}
	}
	if err := b.enter(ctx); err != nil {
		return err
	}
	return b.call(ctx, method, params, out)
}

func (b *inwxBook) enter(ctx context.Context) error {
	b.in = false
	var me struct{ TFA inwxText }
	if err := b.call(ctx, "account.login", map[string]any{"user": b.user, "pass": b.password, "lang": "en"}, &me); err != nil {
		return err
	}
	if me.TFA != "" && me.TFA != "0" {
		if err := b.unlock(ctx); err != nil {
			return err
		}
	}
	b.in = true
	inwxBooks.Store(b.id, b)
	return nil
}

// unlock takes the second step. INWX accepts a code only once, so after a refusal the next one gets its chance.
func (b *inwxBook) unlock(ctx context.Context) error {
	if len(b.seed) == 0 {
		return errInwxSecret()
	}
	used := b.code()
	err := b.call(ctx, "account.unlock", map[string]any{"tan": used}, nil)
	if s := refused(err).Status; s == 0 || s >= 500 {
		return err
	}
	next := used
	if err := until(ctx, func() (bool, error) { next = b.code(); return next != used, nil }); err != nil {
		return errAway(b.name).With(err)
	}
	err = b.call(ctx, "account.unlock", map[string]any{"tan": next}, nil)
	if s := refused(err).Status; s != 0 && s < 500 {
		return errInwxSecret().With(err)
	}
	return err
}

// code is what the app on a phone shows at this moment (RFC 6238).
func (b *inwxBook) code() string {
	m := hmac.New(sha1.New, b.seed)
	_ = binary.Write(m, binary.BigEndian, b.now().Unix()/30)
	sum := m.Sum(nil)
	at := sum[len(sum)-1] & 15
	return fmt.Sprintf("%06d", binary.BigEndian.Uint32(sum[at:])&0x7fffffff%1_000_000)
}

// inwxText is a value that comes as a number or as a text.
type inwxText string

func (t *inwxText) UnmarshalJSON(b []byte) error {
	if *t = inwxText(strings.Trim(string(b), `"`)); *t == "null" {
		*t = ""
	}
	return nil
}

func (t inwxText) number() int { n, _ := strconv.Atoi(string(t)); return n }

// try also asks for a record in the testing mode of INWX, which writes nothing: every role may read, not every one may
// write. The documentation says no more about that mode, so we look whether something stands there all the same.
func (b *inwxBook) try(ctx context.Context) error {
	all, err := b.zones(ctx)
	if err != nil || len(all) == 0 {
		return err
	}
	r := record{Type: "TXT", Name: "_gocker-check." + all[0], Value: "check"}
	err = b.ask(ctx, "nameserver.createRecord", map[string]any{
		"domain": all[0], "type": r.Type, "name": "_gocker-check", "content": r.Value, "ttl": inwxLeast, "testing": 1}, nil)
	if refused(err).Status == http.StatusConflict { // about this one domain, not about the key
		return nil
	}
	if err != nil {
		return err
	}
	return b.drop(ctx, all[0], r)
}

// zones leaves out domains that INWX only copies from the server of somebody else.
func (b *inwxBook) zones(ctx context.Context) ([]string, error) {
	var all []string
	for page, seen := 1, 0; ; page++ {
		var out struct {
			Count   inwxText
			Domains []struct{ Domain, Type string }
		}
		if err := b.ask(ctx, "nameserver.list", map[string]any{"page": page, "pagelimit": inwxPage}, &out); err != nil {
			return nil, err
		}
		for _, d := range out.Domains {
			if !strings.EqualFold(d.Type, "SLAVE") {
				all = append(all, strings.ToLower(strings.TrimSuffix(d.Domain, ".")))
			}
		}
		if seen += len(out.Domains); len(out.Domains) == 0 || seen >= out.Count.number() {
			return all, nil
		}
	}
}

// under returns everything below one name, of every kind. INWX does not say how exactly its own search looks at a
// name, so we look ourselves.
func (b *inwxBook) under(ctx context.Context, zone, name string) ([]record, error) {
	var out struct {
		Record []struct {
			ID, TTL             inwxText
			Name, Type, Content string
		}
	}
	if err := b.ask(ctx, "nameserver.info", map[string]any{"domain": zone}, &out); err != nil {
		return nil, err
	}
	var all []record
	for _, l := range out.Record {
		if !strings.EqualFold(full(zone, l.Name), name) {
			continue
		}
		r := record{Type: strings.ToUpper(l.Type), Name: full(zone, l.Name), Value: l.Content, TTL: l.TTL.number(), id: string(l.ID)}
		switch r.Type {
		case "TXT":
			r.Value = unquoted(r.Value)
		case "CNAME":
			r.Value = strings.ToLower(strings.TrimSuffix(r.Value, "."))
		case "A", "AAAA":
			if ip, err := netip.ParseAddr(r.Value); err == nil {
				r.Value = ip.String()
			}
		}
		all = append(all, r)
	}
	return all, nil
}

func (b *inwxBook) records(ctx context.Context, zone, name string) ([]record, error) {
	all, err := b.under(ctx, zone, name)
	return slices.DeleteFunc(all, func(r record) bool { return !slices.Contains([]string{"A", "AAAA", "CNAME", "TXT"}, r.Type) }), err
}

func (b *inwxBook) add(ctx context.Context, zone string, r record) error {
	there, err := b.under(ctx, zone, r.Name)
	if err != nil {
		return err
	}
	for _, o := range there {
		if o.same(r) {
			return nil
		}
		if r.Type != "TXT" && (o.Type == "URL" || o.Type == "ALIAS") {
			return core.Conflict("name_forwarded", core.Tf(
				"At INWX %s already leads somewhere else (%s). Delete that entry there first, under \"Nameserver\".",
				"INWX'te %s zaten başka bir yere yönleniyor (%s). Önce oradaki \"Nameserver\" bölümünde bu kaydı silin.", r.Name, o.Type))
		}
	}
	return b.ask(ctx, "nameserver.createRecord", map[string]any{
		"domain": zone, "type": r.Type, "name": under(zone, r.Name, ""), "content": r.Value, "ttl": max(r.TTL, inwxLeast)}, nil)
}

func (b *inwxBook) drop(ctx context.Context, zone string, r record) error {
	there, err := b.records(ctx, zone, r.Name)
	if err != nil {
		return err
	}
	there = slices.DeleteFunc(there, func(o record) bool { return !o.same(r) })
	if len(there) == 0 {
		return nil
	}
	at := max(0, slices.IndexFunc(there, func(o record) bool { return o.id == r.id }))
	err = b.ask(ctx, "nameserver.deleteRecord", map[string]any{"id": there[at].id}, nil)
	if refused(err).Code == "2303" { // somebody was faster
		return nil
	}
	return err
}
