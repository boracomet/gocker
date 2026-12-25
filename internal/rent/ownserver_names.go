package rent

import (
	"bytes"
	"cmp"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"hash"
	"io"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"strings"
	"time"

	"golang.org/x/crypto/cryptobyte"
	"golang.org/x/net/dns/dnsmessage"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/httpx"
)

// A DNS server that people run themselves is changed with dynamic updates (RFC 2136), signed with a key both sides know
// (TSIG, RFC 8945). An update names single records, so nothing else can get lost. What stands there is read with
// ordinary questions, because hardly any server hands out a whole domain. Everything goes over TCP.

var ownserverKind = &kind{
	ID:   "ownserver",
	Name: "Your own DNS server",
	Fields: []Field{
		{ID: "server", Example: "ns1.example.com",
			Label: core.T("Address of the DNS server", "DNS sunucusunun adresi"),
			Help:  core.T("The main server, on which the domains are changed. Add the port when it is not 53, such as 203.0.113.5:5353.", "Alan adlarının değiştirildiği ana sunucu. Port 53 değilse sonuna ekleyin, örneğin 203.0.113.5:5353.")},
		{ID: "zones", Example: "example.com", Long: true,
			Label: core.T("Domains", "Alan adları"),
			Help:  core.T("Each one that may be changed with this key, on a line of its own.", "Bu anahtarla değiştirilebilecek her alan adı, ayrı bir satırda.")},
		{ID: "name", Example: "gocker",
			Label: core.T("Name of the key", "Anahtarın adı"),
			Help:  core.T("Exactly as it stands on the server.", "Sunucuda yazdığı gibi.")},
		{ID: "algorithm", Example: "hmac-sha256",
			Label: core.T("Algorithm of the key", "Anahtarın algoritması"),
			Help:  core.T("hmac-sha256, hmac-sha384 or hmac-sha512.", "hmac-sha256, hmac-sha384 ya da hmac-sha512.")},
		{ID: "secret", Secret: true,
			Label: core.T("Secret", "Gizli değer"),
			Help:  core.T("The long text after the word secret, without quotation marks.", "secret sözcüğünden sonraki uzun metin, tırnak işaretleri olmadan.")},
	},
	Make: "https://bind9.readthedocs.io/en/stable/chapter7.html",
	Steps: []core.Text{
		core.T("On the DNS server, make a key with the name gocker. BIND: tsig-keygen gocker. Knot DNS: keymgr -t gocker. PowerDNS: pdnsutil tsigkey generate gocker hmac-sha256 (before version 5: pdnsutil generate-tsig-key gocker hmac-sha256). The page behind the button explains such keys for BIND.",
			"DNS sunucusunda gocker adında bir anahtar oluşturun. BIND: tsig-keygen gocker. Knot DNS: keymgr -t gocker. PowerDNS: pdnsutil tsigkey generate gocker hmac-sha256 (5. sürümden önce: pdnsutil generate-tsig-key gocker hmac-sha256). Düğmenin açtığı sayfa bu anahtarları BIND için anlatır."),
		core.T("BIND: put what was printed into named.conf. Then write into the zone block of each domain: update-policy { grant gocker zonesub A AAAA CNAME TXT; }; The key can then change these four kinds of records in these domains and nothing else. If allow-update stands there already, leave it and add key gocker; to its list instead: the key can then change everything in this domain. BIND must be allowed to write into the folder with the files of the domains.",
			"BIND: ekrana yazılanı named.conf dosyasına koyun. Sonra her alan adının zone bölümüne şunu yazın: update-policy { grant gocker zonesub A AAAA CNAME TXT; }; Anahtar böylece yalnızca bu alan adlarında ve yalnızca bu dört türde kaydı değiştirebilir. Orada zaten allow-update varsa ona dokunmayın, bunun yerine listesine key gocker; ekleyin: anahtar o zaman bu alan adındaki her şeyi değiştirebilir. BIND, alan adı dosyalarının bulunduğu klasöre yazabilmelidir."),
		core.T("Knot DNS: put what was printed into knot.conf. Add a rule under acl with key: gocker, action: [query, update] and update-type: [A, AAAA, CNAME, TXT], and name this rule under acl in the zone of each domain.",
			"Knot DNS: ekrana yazılanı knot.conf dosyasına koyun. acl altına key: gocker, action: [query, update] ve update-type: [A, AAAA, CNAME, TXT] içeren bir kural ekleyin ve her alan adının zone bölümünde acl satırına bu kuralın adını yazın."),
		core.T("PowerDNS: write dnsupdate=yes into pdns.conf. Then for each domain: pdnsutil metadata add example.com TSIG-ALLOW-DNSUPDATE gocker, and pdnsutil metadata add example.com ALLOW-DNSUPDATE-FROM with the address of this machine (before version 5: add-meta). The key can then change every record of these domains.",
			"PowerDNS: pdns.conf dosyasına dnsupdate=yes yazın. Sonra her alan adı için: pdnsutil metadata add example.com TSIG-ALLOW-DNSUPDATE gocker ve bu makinenin adresiyle pdnsutil metadata add example.com ALLOW-DNSUPDATE-FROM (5. sürümden önce: add-meta). Anahtar böylece bu alan adlarının her kaydını değiştirebilir."),
		core.T("Load the settings of the DNS server again, and let this machine reach its port 53 over TCP.",
			"DNS sunucusunun ayarlarını yeniden yükleyin ve bu makinenin onun 53 numaralı portuna TCP ile ulaşmasına izin verin."),
	},
	Note: core.T("This works with BIND, Knot DNS, PowerDNS and others that accept dynamic updates with a TSIG key. The DNS server of Windows does not know such keys. The clocks of both machines must be right. BIND and Knot DNS then write the files of these domains themselves: before you change such a file by hand, stop them with rndc freeze or knotc zone-freeze as their manuals say, or changes get lost.",
		"Bu, TSIG anahtarıyla dinamik güncelleme kabul eden BIND, Knot DNS, PowerDNS ve benzerleriyle çalışır. Windows'un DNS sunucusu bu tür anahtarları tanımaz. İki makinenin de saati doğru olmalıdır. BIND ve Knot DNS bundan sonra bu alan adlarının dosyalarını kendileri yazar: böyle bir dosyayı elle değiştirmeden önce, kılavuzlarında anlatıldığı gibi rndc freeze ya da knotc zone-freeze ile onları durdurun, yoksa değişiklikler kaybolur."),
	names: ownserverNames,
}

const (
	ownserverUpdate dnsmessage.OpCode = 5
	classNone       dnsmessage.Class  = 254

	nameTaken    dnsmessage.RCode = 6 // YXDOMAIN
	recordTaken  dnsmessage.RCode = 7 // YXRRSET
	recordAbsent dnsmessage.RCode = 8 // NXRRSET
	notItsZone   dnsmessage.RCode = 9 // NOTAUTH, also for a key that does not fit

	tsigType  = 250
	tsigFudge = 300 // seconds by which the clocks may differ
)

var (
	ownserverTypes  = map[string]dnsmessage.Type{"A": dnsmessage.TypeA, "AAAA": dnsmessage.TypeAAAA, "CNAME": dnsmessage.TypeCNAME, "TXT": dnsmessage.TypeTXT}
	ownserverHashes = map[string]func() hash.Hash{"hmac-sha256": sha256.New, "hmac-sha384": sha512.New384, "hmac-sha512": sha512.New}
)

type ownserver struct {
	name      string // as people typed the address
	address   string
	domains   []string
	key, algo []byte // names as they stand in a message
	hash      func() hash.Hash
	secret    []byte
}

func ownserverNames(k key, base string, _ *http.Client) (book, error) {
	s := &ownserver{name: strings.TrimSpace(cmp.Or(k["server"], base))}
	host, port, err := net.SplitHostPort(s.name)
	if err != nil {
		host, port = strings.Trim(s.name, "[]"), "53"
	}
	if host == "" || strings.ContainsAny(host, "/ ") {
		return nil, core.Bad("server", "bad_address", core.T("Please enter a name or an address, such as ns1.example.com.", "Lütfen bir ad ya da adres girin, örneğin ns1.example.com."))
	}
	s.address = net.JoinHostPort(host, port)
	for _, d := range strings.FieldsFunc(strings.ToLower(k["zones"]), func(r rune) bool { return strings.ContainsRune(" ,;\r\n\t", r) }) {
		d = strings.TrimSuffix(d, ".")
		if _, err := wireName(d); err != nil || strings.Trim(d, "abcdefghijklmnopqrstuvwxyz0123456789-_.") != "" {
			return nil, core.Bad("zones", "bad_domain", core.Tf("“%s” is not a domain. Write one with letters such as ü in the form that begins with xn--.", "“%s” bir alan adı değil. ü gibi harfler içerenleri xn-- ile başlayan biçimde yazın.", d))
		}
		if !slices.Contains(s.domains, d) {
			s.domains = append(s.domains, d)
		}
	}
	if len(s.domains) == 0 {
		return nil, core.Bad("zones", "bad_domain", core.T("Please enter at least one domain.", "Lütfen en az bir alan adı girin."))
	}
	if s.key, err = wireName(strings.ToLower(strings.TrimSuffix(strings.TrimSpace(k["name"]), "."))); err != nil {
		return nil, core.Bad("name", "bad_key_name", core.T("This cannot be the name of a key. Copy it again.", "Bu bir anahtarın adı olamaz. Yeniden kopyalayın."))
	}
	algo := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(k["algorithm"]), "."))
	if s.hash = ownserverHashes[algo]; s.hash == nil {
		return nil, core.Bad("algorithm", "bad_algorithm", core.T("Please enter hmac-sha256, hmac-sha384 or hmac-sha512. Older ones are no longer safe.", "Lütfen hmac-sha256, hmac-sha384 ya da hmac-sha512 girin. Daha eskileri artık güvenli değil."))
	}
	s.algo, _ = wireName(algo)
	if s.secret, err = base64.StdEncoding.DecodeString(strings.Trim(strings.TrimSpace(k["secret"]), `";`)); err != nil || len(s.secret) == 0 {
		return nil, core.Bad("secret", "bad_key", core.T("This secret is not complete. Copy it again, up to the last sign.", "Bu gizli değer tam değil. Son karakterine kadar yeniden kopyalayın."))
	}
	return s, nil
}

func (s *ownserver) try(ctx context.Context) error {
	for _, zone := range s.domains {
		if ok, err := s.keeps(ctx, zone); err != nil {
			return err
		} else if !ok {
			return s.errNotKept(zone)
		}
		// Whether the key may change something only shows when it does. So it deletes a text that nobody has.
		r := record{Type: "TXT", Name: "_acme-challenge." + zone, Value: rand.Text()}
		data, err := wireData(r)
		if err != nil {
			return err
		}
		a, err := s.update(ctx, zone, nil, line(r, classNone, 0, data))
		if err == nil && a.code != dnsmessage.RCodeSuccess {
			err = s.no(a.code, zone)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func (s *ownserver) zones(ctx context.Context) ([]string, error) {
	var out []string
	for _, zone := range s.domains {
		ok, err := s.keeps(ctx, zone)
		if err != nil {
			return nil, err
		}
		if ok {
			out = append(out, zone)
		}
	}
	return out, nil
}

// keeps tells whether this is a domain of its own at the server, and not only a name in another one.
func (s *ownserver) keeps(ctx context.Context, zone string) (bool, error) {
	a, err := s.ask(ctx, zone, dnsmessage.TypeSOA)
	switch {
	case err != nil:
		return false, err
	case a.code == dnsmessage.RCodeSuccess:
		return a.sure && a.zone == zone, nil
	case a.code == dnsmessage.RCodeNameError || a.code == dnsmessage.RCodeRefused || a.code == notItsZone:
		return false, nil
	}
	return false, s.no(a.code, zone)
}

func (s *ownserver) records(ctx context.Context, zone, name string) ([]record, error) {
	var out []record
	for _, kind := range []string{"A", "AAAA", "CNAME", "TXT"} {
		found, err := s.read(ctx, zone, name, kind)
		if err != nil {
			return nil, err
		}
		for _, f := range found {
			out = append(out, f.record)
		}
	}
	return out, nil
}

// stored is a record together with its value as the server has it: a text may be cut into pieces anywhere.
type stored struct {
	record
	data []byte
}

// read returns the records of one kind that really stand under a name.
func (s *ownserver) read(ctx context.Context, zone, name, kind string) ([]stored, error) {
	t, ok := ownserverTypes[kind]
	if !ok {
		return nil, errRefused(s.name, kind)
	}
	a, err := s.ask(ctx, name, t)
	if err != nil {
		return nil, err
	}
	if a.code != dnsmessage.RCodeSuccess && a.code != dnsmessage.RCodeNameError {
		return nil, s.no(a.code, zone)
	}
	found := slices.DeleteFunc(a.found, func(f stored) bool { return f.Type != kind || !strings.EqualFold(f.Name, name) })
	if len(found) == 0 {
		return nil, nil
	}
	// A server answers for *.example.com under every name. Only the conditions of an update take names as they are, and
	// an update with nothing but a condition changes nothing.
	b, err := s.update(ctx, zone, []dnsmessage.Resource{line(record{Type: kind, Name: name}, dnsmessage.ClassANY, 0, nil)})
	switch {
	case err != nil:
		return nil, err
	case b.code == recordAbsent || b.code == dnsmessage.RCodeNameError:
		return nil, nil
	case b.code != dnsmessage.RCodeSuccess:
		return nil, s.no(b.code, zone)
	}
	return found, nil
}

// belongs refuses a name in a part of the domain that is kept separately, here or elsewhere: the server would take the
// record and never show it to anybody. Each step up is asked, because an alias hides the domain it stands in.
func (s *ownserver) belongs(ctx context.Context, zone, name string) error {
	for n := strings.ToLower(name); strings.HasSuffix(n, "."+zone); _, n, _ = strings.Cut(n, ".") {
		a, err := s.ask(ctx, n, dnsmessage.TypeSOA)
		switch {
		case err != nil:
			return err
		case a.code != dnsmessage.RCodeSuccess && a.code != dnsmessage.RCodeNameError:
			return s.no(a.code, zone)
		case !a.sure || a.zone == n:
			return core.Conflict("name_elsewhere", core.Tf("%s does not belong to %s itself: a part of this domain is kept separately. Add that part to the domains of this account.", "%s doğrudan %s alan adına ait değil: bu alan adının bir bölümü ayrı tutuluyor. O bölümü bu hesabın alan adlarına ekleyin.", name, zone))
		}
	}
	return nil
}

func (s *ownserver) add(ctx context.Context, zone string, r record) error {
	data, err := wireData(r)
	if err != nil {
		return err
	}
	if err := s.belongs(ctx, zone, r.Name); err != nil {
		return err
	}
	have, err := s.read(ctx, zone, r.Name, r.Type)
	if err != nil {
		return err
	}
	if slices.ContainsFunc(have, func(f stored) bool { return f.same(r) }) {
		return nil
	}
	ttl := uint32(300)
	if len(have) > 0 {
		ttl = uint32(have[0].TTL) // all values of one kind share it, so another one would change those that are there
	} else if r.TTL > 0 {
		ttl = uint32(r.TTL)
	}
	// Beside an alias nothing else can stand. A server would replace an older alias without a word, and ignore the rest.
	alone := line(record{Type: "CNAME", Name: r.Name}, classNone, 0, nil)
	if r.Type == "CNAME" {
		alone = resource(r.Name, dnsmessage.TypeALL, classNone, 0, nil)
	}
	a, err := s.update(ctx, zone, []dnsmessage.Resource{alone}, line(r, dnsmessage.ClassINET, ttl, data))
	switch {
	case err != nil:
		return err
	case a.code == nameTaken || a.code == recordTaken:
		return core.Conflict("name_taken", core.Tf("Something else already stands under %s at the DNS server, and both cannot be there. Delete it there, or choose another name.", "DNS sunucusunda %s adı altında zaten başka bir kayıt var ve ikisi birlikte olamaz. Onu orada silin ya da başka bir ad seçin.", r.Name))
	case a.code != dnsmessage.RCodeSuccess:
		return s.no(a.code, zone)
	}
	return nil
}

// drop does not rely on what the server shows: a record can be hidden behind a domain that was split off later. It only
// looks because the same text may be stored there in other pieces.
func (s *ownserver) drop(ctx context.Context, zone string, r record) error {
	data, err := wireData(r)
	if err != nil {
		return err
	}
	a, err := s.ask(ctx, r.Name, ownserverTypes[r.Type])
	if err != nil {
		return err
	}
	if a.code != dnsmessage.RCodeSuccess && a.code != dnsmessage.RCodeNameError {
		return s.no(a.code, zone)
	}
	gone := []dnsmessage.Resource{line(r, classNone, 0, data)}
	for _, f := range a.found {
		if f.same(r) && !bytes.Equal(f.data, data) {
			gone = append(gone, line(r, classNone, 0, f.data))
		}
	}
	a, err = s.update(ctx, zone, nil, gone...)
	if err == nil && a.code != dnsmessage.RCodeSuccess {
		err = s.no(a.code, zone)
	}
	return err
}

// no says in words why the server did not do something.
func (s *ownserver) no(code dnsmessage.RCode, zone string) error {
	switch code {
	case dnsmessage.RCodeServerFailure:
		return core.Unavailable("company_away", core.Tf("%s reports a fault of its own. Its log says why. BIND often may not write into the folder with the files of the domains.", "%s kendi içinde bir hata bildiriyor. Nedeni onun günlüğünde yazar. BIND çoğu zaman alan adı dosyalarının bulunduğu klasöre yazamıyordur.", s.name))
	case dnsmessage.RCodeRefused:
		return core.Conflict("key_rights", core.Tf("%s does not let this key change %s. Check the name of the key and its secret, and whether the settings of the server allow this key and the address of this machine.", "%s bu anahtarın %s alan adını değiştirmesine izin vermiyor. Anahtarın adını ve gizli değerini, ayrıca sunucu ayarlarının bu anahtara ve bu makinenin adresine izin verip vermediğini kontrol edin.", s.name, zone))
	case notItsZone:
		return s.errNotKept(zone)
	}
	return errRefused(s.name, fmt.Sprintf("RCODE %d", code))
}

func (s *ownserver) errNotKept(zone string) error {
	return core.Conflict("no_such_zone", core.Tf("%s is not the main server for %s. Check how the domain is written, the address of the server, and the name and secret of the key.", "%s, %s için ana sunucu değil. Alan adının yazımını, sunucunun adresini, anahtarın adını ve gizli değerini kontrol edin.", s.name, zone))
}

// reply is what a server said.
type reply struct {
	code  dnsmessage.RCode
	sure  bool   // it keeps this name itself
	zone  string // the domain the name belongs to there, "" when it did not say
	found []stored
}

func (s *ownserver) ask(ctx context.Context, name string, t dnsmessage.Type) (reply, error) {
	return s.talk(ctx, dnsmessage.Message{Questions: []dnsmessage.Question{{Name: dnsName(name), Type: t, Class: dnsmessage.ClassINET}}})
}

// update changes a domain, provided that all conditions hold.
func (s *ownserver) update(ctx context.Context, zone string, conditions []dnsmessage.Resource, changes ...dnsmessage.Resource) (reply, error) {
	return s.talk(ctx, dnsmessage.Message{
		Header:    dnsmessage.Header{OpCode: ownserverUpdate},
		Questions: []dnsmessage.Question{{Name: dnsName(zone), Type: dnsmessage.TypeSOA, Class: dnsmessage.ClassINET}},
		Answers:   conditions, Authorities: changes,
	})
}

func (s *ownserver) talk(ctx context.Context, m dnsmessage.Message) (reply, error) {
	var id [2]byte
	rand.Read(id[:])
	m.ID = binary.BigEndian.Uint16(id[:])
	plain, err := m.Pack()
	if err != nil {
		return reply{}, errRefused(s.name, err.Error())
	}
	signed, mac := s.sign(plain)
	raw, err := s.exchange(ctx, signed)
	if err != nil {
		return reply{}, errAway(s.name).With(err)
	}
	raw, problem, proven, err := s.verify(raw, mac)
	var out reply
	if err == nil {
		err = out.parse(raw, m.Header)
	}
	switch {
	case err != nil:
		return reply{}, errAway(s.name).With(err)
	case out.code == notItsZone && (problem == 16 || problem == 17): // the secret, or the name of the key
		return reply{}, errKey(s.name)
	case out.code == notItsZone && problem == 18:
		return reply{}, core.Conflict("clock_wrong", core.Tf("The clocks of this machine and of %s are more than five minutes apart. Set them right and try again.", "Bu makinenin saati ile %s sunucusunun saati arasında beş dakikadan fazla fark var. Saatleri düzeltip yeniden deneyin.", s.name))
	case !proven && (out.code == dnsmessage.RCodeSuccess || out.code == dnsmessage.RCodeNameError || out.code >= nameTaken && out.code <= recordAbsent):
		return reply{}, core.Conflict("answer_unsigned", core.Tf("The answer of %s is not signed with the key, so it may come from somebody else. An old version of the DNS server can be the reason: update it.", "%s sunucusunun yanıtı anahtarla imzalanmamış, yani başka birinden gelmiş olabilir. Nedeni DNS sunucusunun eski bir sürümü olabilir: güncelleyin.", s.name))
	}
	return out, nil
}

func (s *ownserver) exchange(ctx context.Context, msg []byte) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, answerTime)
	defer cancel()
	c, err := (&net.Dialer{Control: httpx.NotHidden}).DialContext(ctx, "tcp", s.address)
	if err != nil {
		return nil, err
	}
	defer c.Close()
	defer context.AfterFunc(ctx, func() { c.Close() })()
	if _, err := c.Write(append(binary.BigEndian.AppendUint16(nil, uint16(len(msg))), msg...)); err != nil {
		return nil, err
	}
	var size [2]byte
	if _, err := io.ReadFull(c, size[:]); err != nil {
		return nil, err
	}
	raw := make([]byte, binary.BigEndian.Uint16(size[:]))
	_, err = io.ReadFull(c, raw)
	return raw, err
}

func (a *reply) parse(raw []byte, asked dnsmessage.Header) error {
	var p dnsmessage.Parser
	h, err := p.Start(raw)
	if err != nil {
		return err
	}
	if h.ID != asked.ID || h.OpCode != asked.OpCode || !h.Response || h.Truncated {
		return errors.New("this is no answer to the question")
	}
	a.code, a.sure = h.RCode, h.Authoritative
	if err := p.SkipAllQuestions(); err != nil {
		return err
	}
	for {
		h, err := p.AnswerHeader()
		if errors.Is(err, dnsmessage.ErrSectionDone) {
			break
		}
		if err != nil {
			return err
		}
		if err := a.take(&p, h); err != nil {
			return err
		}
	}
	for {
		h, err := p.AuthorityHeader()
		if errors.Is(err, dnsmessage.ErrSectionDone) {
			return nil
		}
		if err != nil {
			return err
		}
		if h.Type == dnsmessage.TypeSOA {
			a.zone = plainName(h.Name)
		}
		if err := p.SkipAuthority(); err != nil {
			return err
		}
	}
}

// take reads one record of an answer.
func (a *reply) take(p *dnsmessage.Parser, h dnsmessage.ResourceHeader) error {
	f := stored{record: record{Name: plainName(h.Name), TTL: int(h.TTL)}}
	for name, t := range ownserverTypes {
		if t == h.Type && h.Class == dnsmessage.ClassINET {
			f.Type = name
		}
	}
	if h.Type == dnsmessage.TypeSOA {
		a.zone = f.Name
	}
	switch f.Type {
	case "":
		return p.SkipAnswer()
	case "CNAME":
		c, err := p.CNAMEResource()
		if err != nil {
			return err
		}
		f.Value = plainName(c.CNAME)
		if f.data, err = wireName(strings.TrimSuffix(c.CNAME.String(), ".")); err != nil {
			return err
		}
	default:
		u, err := p.UnknownResource()
		if err != nil {
			return err
		}
		f.data = u.Data
		if f.Type == "TXT" {
			for rest := cryptobyte.String(u.Data); !rest.Empty(); {
				var piece cryptobyte.String
				if !rest.ReadUint8LengthPrefixed(&piece) {
					return errors.New("a text is cut off")
				}
				f.Value += string(piece)
			}
		} else if ip, ok := netip.AddrFromSlice(u.Data); ok {
			f.Value = ip.String()
		} else {
			return errors.New("an address is cut off")
		}
	}
	a.found = append(a.found, f)
	return nil
}

// sign puts the signature behind a message.
func (s *ownserver) sign(msg []byte) (signed, mac []byte) {
	now := uint64(time.Now().Unix())
	mac = s.mac(nil, msg, now, tsigFudge, 0, nil)
	var b cryptobyte.Builder
	b.AddBytes(s.algo)
	b.AddUint48(now)
	b.AddUint16(tsigFudge)
	b.AddUint16LengthPrefixed(func(b *cryptobyte.Builder) { b.AddBytes(mac) })
	b.AddBytes(msg[:2]) // the number of the message
	b.AddUint32(0)      // no error, nothing else
	data := b.BytesOrPanic()
	signed = append(slices.Clone(msg), s.key...)
	signed = append(signed, 0, tsigType, 0, byte(dnsmessage.ClassANY), 0, 0, 0, 0)
	signed = append(binary.BigEndian.AppendUint16(signed, uint16(len(data))), data...)
	binary.BigEndian.PutUint16(signed[10:], binary.BigEndian.Uint16(signed[10:])+1)
	return signed, mac
}

func (s *ownserver) mac(asked, msg []byte, when uint64, fudge, problem uint16, other []byte) []byte {
	var b cryptobyte.Builder
	if asked != nil {
		b.AddUint16LengthPrefixed(func(b *cryptobyte.Builder) { b.AddBytes(asked) })
	}
	b.AddBytes(msg)
	b.AddBytes(s.key)
	b.AddUint16(uint16(dnsmessage.ClassANY))
	b.AddUint32(0)
	b.AddBytes(s.algo)
	b.AddUint48(when)
	b.AddUint16(fudge)
	b.AddUint16(problem)
	b.AddUint16LengthPrefixed(func(b *cryptobyte.Builder) { b.AddBytes(other) })
	h := hmac.New(s.hash, s.secret)
	h.Write(b.BytesOrPanic())
	return h.Sum(nil)
}

// verify takes the signature off an answer. problem is what the server did not like about ours, proven whether the
// answer comes from somebody who has the key.
func (s *ownserver) verify(raw, asked []byte) (msg []byte, problem uint16, proven bool, err error) {
	cut := errors.New("the answer is cut off")
	rest := cryptobyte.String(raw)
	var id, flags, questions, a, b, c uint16
	if !rest.ReadUint16(&id) || !rest.ReadUint16(&flags) || !rest.ReadUint16(&questions) || !rest.ReadUint16(&a) || !rest.ReadUint16(&b) || !rest.ReadUint16(&c) {
		return nil, 0, false, cut
	}
	for range questions {
		if !skipName(&rest) || !rest.Skip(4) {
			return nil, 0, false, cut
		}
	}
	var kind uint16
	var data cryptobyte.String
	last := len(raw)
	for range int(a) + int(b) + int(c) {
		last = len(raw) - len(rest)
		if !skipName(&rest) || !rest.ReadUint16(&kind) || !rest.Skip(6) || !rest.ReadUint16LengthPrefixed(&data) {
			return nil, 0, false, cut
		}
	}
	if c == 0 || kind != tsigType {
		return raw, 0, false, nil
	}
	var when uint64
	var fudge uint16
	var mac, number, other cryptobyte.String
	if !skipName(&data) || !data.ReadUint48(&when) || !data.ReadUint16(&fudge) || !data.ReadUint16LengthPrefixed(&mac) ||
		!data.ReadBytes((*[]byte)(&number), 2) || !data.ReadUint16(&problem) || !data.ReadUint16LengthPrefixed(&other) {
		return nil, 0, false, cut
	}
	msg = slices.Clone(raw[:last])
	copy(msg, number)
	binary.BigEndian.PutUint16(msg[10:], c-1)
	apart := time.Since(time.Unix(int64(when), 0)).Abs()
	proven = hmac.Equal(mac, s.mac(asked, msg, when, fudge, problem, other)) && apart <= tsigFudge*time.Second
	return msg, problem, proven, nil
}

func skipName(s *cryptobyte.String) bool {
	for {
		var n uint8
		switch {
		case !s.ReadUint8(&n):
			return false
		case n == 0:
			return true
		case n >= 0xC0: // the rest stands somewhere before
			return s.Skip(1)
		case !s.Skip(int(n)):
			return false
		}
	}
}

// line is a record as it stands in a message.
func line(r record, class dnsmessage.Class, ttl uint32, data []byte) dnsmessage.Resource {
	return resource(r.Name, ownserverTypes[r.Type], class, ttl, data)
}

func resource(name string, t dnsmessage.Type, class dnsmessage.Class, ttl uint32, data []byte) dnsmessage.Resource {
	return dnsmessage.Resource{Header: dnsmessage.ResourceHeader{Name: dnsName(name), Class: class, TTL: ttl}, Body: &dnsmessage.UnknownResource{Type: t, Data: data}}
}

// dnsName leaves a name that is too long empty; packing the message then says so.
func dnsName(name string) dnsmessage.Name {
	n, _ := dnsmessage.NewName(strings.TrimSuffix(name, ".") + ".")
	return n
}

func plainName(n dnsmessage.Name) string {
	return strings.ToLower(strings.TrimSuffix(n.String(), "."))
}

func wireName(name string) ([]byte, error) {
	var out []byte
	for label := range strings.SplitSeq(name, ".") {
		if label == "" || len(label) > 63 {
			return nil, errors.New("this is no name")
		}
		out = append(append(out, byte(len(label))), label...)
	}
	if len(out) > 254 {
		return nil, errors.New("this name is too long")
	}
	return append(out, 0), nil
}

// wireData is the value of a record as it stands in a message.
func wireData(r record) ([]byte, error) {
	ip, _ := netip.ParseAddr(r.Value)
	switch {
	case r.Type == "A" && ip.Is4(), r.Type == "AAAA" && ip.Is6() && ip.Zone() == "":
		return ip.AsSlice(), nil
	case r.Type == "CNAME":
		if data, err := wireName(strings.TrimSuffix(r.Value, ".")); err == nil {
			return data, nil
		}
	case r.Type == "TXT":
		var out []byte
		for rest := r.Value; ; {
			n := min(len(rest), 255)
			out = append(append(out, byte(n)), rest[:n]...)
			if rest = rest[n:]; rest == "" {
				return out, nil
			}
		}
	}
	return nil, core.Bad("value", "bad_record", core.Tf("“%s” cannot stand in a record of the kind %s.", "“%s”, %s türünde bir kayıtta yer alamaz.", r.Value, r.Type))
}
