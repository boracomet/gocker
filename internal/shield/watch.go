package shield

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"net/http"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/boracomet/gocker/internal/proxy"
)

const (
	window   = 10 * time.Second // requests are counted in pieces of this length
	span     = 5 * time.Minute  // and everything suspicious in these
	maxKnown = 50000            // addresses that are watched at the same time, about 10 MB

	learn     = 0.003           // how much one window changes what is usual: an hour until it follows
	unusual   = 6               // times the usual number of strangers' requests may be an attack
	quietFor  = 30              // windows until an attack counts as over
	judgeFrom = 12              // windows until the share of real browsers decides
	acquaint  = 2 * time.Minute // so long after his first visit somebody is a regular visitor
)

// limits is what one address, or all strangers together, may do before it looks like an attack.
type limits struct {
	fast   int // requests in a window
	probes int // of these in a span: looking for holes
	misses int // answers that say no
	logins int // passwords tried
	crowd  int // strangers' requests to one app in a window
}

var strengths = map[string]limits{
	"calm":   {fast: 2000, probes: 20, misses: 600, logins: 100, crowd: 5000},
	"normal": {fast: 600, probes: 8, misses: 200, logins: 30, crowd: 1500},
	"strict": {fast: 200, probes: 4, misses: 80, logins: 12, crowd: 400},
}

// one is what is known about an address.
type one struct {
	first, last int64 // unix seconds
	window      int64 // the piece of time n belongs to
	n           int
	over        int // pieces in a row with too many

	since                       int64
	all, probes, misses, logins int

	good   int
	human  bool // solved the riddle
	asked  bool // got the riddle during this attack
	passed bool
}

// crowd is what is known about the visitors of one app.
type crowd struct {
	n      int // strangers' requests in this window
	usual  float64
	seen   int // windows, at most as many as are needed to know what is usual
	busy   int // windows in a row with far more than that
	calm   int
	attack *attack
	own    map[string]bool // what looks like a hole elsewhere and is a page of this app
}

// attack is an unusual rush of strangers to one app.
type attack struct {
	ID        string `json:"id"`
	AppID     string `json:"appId"`
	StartedAt int64  `json:"startedAt"`
	EndedAt   int64  `json:"endedAt"` // 0 while it goes on
	Peak      int    `json:"peak"`    // requests per minute
	Asked     int    `json:"asked"`   // addresses whose browser was checked
	Passed    int    `json:"passed"`
	Verdict   string `json:"verdict"` // "attack", "visitors", "" while it is not clear
	windows   int
}

// Admit implements proxy.Shield.
func (s *Service) Admit(c proxy.Caller) proxy.Stop {
	now := s.now()
	s.mu.Lock()
	defer s.mu.Unlock()
	set := s.set
	if !c.Addr.IsValid() || holds(set.always, c.Addr) {
		return proxy.Pass
	}
	if b := s.banOf(c); b != nil {
		b.Hits++
		s.count("banned")
		return proxy.Banned
	}
	known := s.harmless(c)
	if known && holds(cloudflare, c.Addr) {
		s.behind = now.Unix()
	}
	if !known && s.geo != nil && !set.land(c.AppID).allows(s.geo.country(c.Addr)) {
		s.meet(c.Home, now)
		s.count("country")
		return proxy.Abroad
	}
	rule := set.Apps[c.AppID].Check
	if known || !set.Auto && rule != checkAlways {
		return proxy.Pass
	}
	o := s.meet(c.Home, now)
	if o == nil {
		return proxy.Pass
	}
	if set.Auto && s.tooFast(o, c, now) {
		s.count("fast")
		return proxy.TooFast
	}
	regular := s.regulars[c.Home] != 0
	w := s.crowds[c.AppID]
	if w == nil && c.AppID != "" {
		w = &crowd{}
		s.crowds[c.AppID] = w
	}
	if w != nil && !regular && !o.human {
		w.n++
	}
	if w == nil || rule == checkNever || rule != checkAlways && (w.attack == nil || regular) || o.human {
		return proxy.Pass
	}
	if s.solved(c, now) {
		o.human = true
		if w.attack != nil && o.asked && !o.passed {
			o.passed = true
			w.attack.Passed++
		}
		return proxy.Pass
	}
	if w.attack != nil && !o.asked {
		o.asked = true
		w.attack.Asked++
	}
	s.count("check")
	return proxy.Prove
}

// Knock implements proxy.Shield. Without requests there is nothing to judge, so only bans and countries count.
func (s *Service) Knock(c proxy.Caller) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !c.Addr.IsValid() || holds(s.set.always, c.Addr) {
		return true
	}
	if b := s.banOf(c); b != nil {
		b.Hits++
		s.count("banned")
		return false
	}
	if !s.harmless(c) && s.geo != nil && !s.set.land(c.AppID).allows(s.geo.country(c.Addr)) {
		s.count("country")
		return false
	}
	return true
}

// tooFast tells whether somebody sends more than any person does, and shuts him out when he does not stop.
func (s *Service) tooFast(o *one, c proxy.Caller, now time.Time) bool {
	fast := strengths[s.set.Strength].fast
	if o.n <= fast {
		return false
	}
	if o.n > 5*fast || o.n == fast+1 && o.over >= 2 {
		s.ban(c.Home, "flood", c.AppID, now)
	}
	return true
}

// unwatched is somebody whose behaviour does not matter.
func (s *Service) unwatched(c proxy.Caller) bool {
	return !s.set.Auto || !c.Addr.IsValid() || s.harmless(c) || holds(s.set.always, c.Addr)
}

// Seen implements proxy.Shield.
func (s *Service) Seen(c proxy.Caller, status int) {
	now := s.now()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.unwatched(c) {
		return
	}
	if c.AppID == "" { // nobody asked Admit
		s.meet(c.Home, now)
	}
	if o := s.known[c.Home]; o != nil {
		s.judge(o, c, status, now)
	}
}

// judge counts what an answer says about a visitor.
func (s *Service) judge(o *one, c proxy.Caller, status int, now time.Time) {
	if at := now.Unix(); at-o.since >= int64(span/time.Second) {
		o.since, o.all, o.probes, o.misses, o.logins = at, 0, 0, 0, 0
	}
	lim, no := strengths[s.set.Strength], status >= 400 && status < 500
	o.all++
	if no && !c.Door { // a page that is left open keeps asking after its password has run out
		o.misses++
	}
	hole := probing(c.Request)
	if w := s.crowds[c.AppID]; hole != "" && w != nil && !no { // a WordPress site has these pages, so nobody is suspicious there
		if w.own == nil {
			w.own = map[string]bool{}
		}
		w.own[hole] = true
	} else if hole != "" && (w == nil || !w.own[hole]) {
		o.probes++
	}
	if c.Wrong || c.Request.Method == http.MethodPost && (no && !c.Door && signingIn(c.Request.URL.Path) || hole == wordpress && strings.HasSuffix(c.Request.URL.Path, ".php") && !strings.Contains(c.Request.URL.Path, "/wp-admin/")) {
		o.logins++ // WordPress says 200 to a wrong password too
	}
	switch {
	case o.probes >= lim.probes:
		s.ban(c.Home, "probe", c.AppID, now)
	case o.logins >= lim.logins:
		s.ban(c.Home, "login", c.AppID, now)
	case o.misses >= lim.misses && o.misses*10 >= o.all*9:
		s.ban(c.Home, "misses", c.AppID, now)
	case status >= 200 && status < 400:
		w := s.crowds[c.AppID]
		if o.good++; o.good >= 3 && now.Unix()-o.first >= int64(acquaint/time.Second) && (w == nil || w.attack == nil || o.human) && len(s.regulars) < maxKnown {
			s.regulars[c.Home] = now.Unix()
		}
	}
}

// meet counts a request of an address. It returns nil when too many are being watched already.
func (s *Service) meet(home netip.Addr, now time.Time) *one {
	o, at := s.known[home], now.Unix()
	if o == nil {
		if len(s.known) >= maxKnown {
			return nil
		}
		o = &one{first: at, since: at}
		s.known[home] = o
	}
	o.last = at
	if w := at / int64(window/time.Second); w != o.window {
		if w == o.window+1 && o.n > strengths[s.set.Strength].fast {
			o.over++
		} else {
			o.over = 0
		}
		o.window, o.n = w, 0
	}
	o.n++
	return o
}

// harmless tells who is never shut out by itself: this machine and the local network, people who are signed in to the
// panel, and Cloudflare, behind which many people share an address.
func (s *Service) harmless(c proxy.Caller) bool {
	a := c.Addr
	return !c.Home.IsValid() || a.IsPrivate() || a.IsLinkLocalUnicast() || a.IsLoopback() || s.owners[a] || holds(cloudflare, a)
}

// tick runs once per window and looks at every app as a whole.
func (s *Service) tick(now time.Time) (began, ended []attack) {
	s.mu.Lock()
	defer s.mu.Unlock()
	lim := strengths[s.set.Strength]
	for id, w := range s.crowds {
		n := w.n
		w.n = 0
		many := float64(n) > max(float64(lim.crowd), unusual*w.usual)
		a := w.attack
		if a == nil {
			if !many || !s.set.Auto || s.set.Apps[id].Check == checkNever {
				w.busy = 0
				w.seen = min(w.seen+1, 1000)
				w.usual += (float64(n) - w.usual) * max(learn, 1/float64(w.seen+1))
				continue
			}
			if w.busy++; w.busy < 2 { // one burst is not an attack yet
				continue
			}
			w.attack, w.calm = &attack{ID: newID(), AppID: id, StartedAt: now.UnixMilli(), Peak: n * 6}, 0
			for _, o := range s.known {
				o.asked, o.passed = false, false
			}
			began = append(began, *w.attack)
			continue
		}
		a.windows++
		a.Peak = max(a.Peak, n*6)
		if float64(n) < max(float64(lim.crowd), unusual*w.usual)/2 {
			w.calm++
		} else {
			w.calm = 0
		}
		crowded := a.windows >= judgeFrom && a.Asked >= 50 && a.Passed*10 >= a.Asked*6
		if !crowded && w.calm < quietFor {
			continue
		}
		a.EndedAt, a.Verdict = now.UnixMilli(), "attack"
		if crowded { // people came, not programs: from now on that many are usual
			a.Verdict, w.usual = "visitors", max(w.usual, float64(a.Peak)/6)
		}
		w.attack, w.busy = nil, 0
		ended = append(ended, *a)
	}
	at := now.Unix()
	for home, o := range s.known {
		if at-o.last > int64(2*span/time.Second) {
			delete(s.known, home)
		}
	}
	for home, last := range s.regulars {
		if at-last > 7*24*3600 {
			delete(s.regulars, home)
		}
	}
	return began, ended
}

func (s *Service) riddle(home netip.Addr, hour int64) string {
	h := hmac.New(sha256.New, s.key)
	b, _ := home.MarshalBinary()
	h.Write(binary.BigEndian.AppendUint64(b, uint64(hour)))
	return hex.EncodeToString(h.Sum(nil)[:12])
}

// Riddle implements proxy.Shield. It fits one visitor for one to two hours.
func (s *Service) Riddle(c proxy.Caller) string { return s.riddle(c.Home, s.now().Unix()/3600) }

// solved looks for the answer to one of the last two riddles.
func (s *Service) solved(c proxy.Caller, now time.Time) bool {
	for _, k := range c.Request.CookiesNamed(proxy.HumanCookie) {
		q, n, ok := strings.Cut(k.Value, ".")
		if _, err := strconv.ParseUint(n, 10, 32); !ok || err != nil || checksum(k.Value)&0xffff != 0 {
			continue
		}
		hour := now.Unix() / 3600
		if hmac.Equal([]byte(q), []byte(s.riddle(c.Home, hour))) || hmac.Equal([]byte(q), []byte(s.riddle(c.Home, hour-1))) {
			return true
		}
	}
	return false
}

// checksum is FNV-1a with its bits mixed once more, as in proveJS of the proxy.
func checksum(s string) uint32 {
	h := uint32(2166136261)
	for i := range len(s) {
		h = (h ^ uint32(s[i])) * 16777619
	}
	h ^= h >> 15
	h *= 2246822519
	return h ^ h>>13
}

// holes are what programs look for that try every address on the internet. They only count when the app says no.
var holes = []string{
	"/.env", "/.git/", "/.git", "/.aws", "/.ssh", "/.svn", "/.vscode", "/.ds_store", "/.htpasswd", "/.docker", "/.kube",
	"/phpmyadmin", "/pma/", "/myadmin", "/adminer", "/mysql", "/phpinfo", "/info.php", "/eval-stdin",
	"/vendor/phpunit", "/cgi-bin", "/boaform", "/hnap1", "/gponform", "/manager/html", "/solr/", "/actuator", "/jenkins",
	"/server-status", "/telescope", "/_ignition", "/owa/", "/ecp/", "/autodiscover", "/remote/login",
	"/config.php", "/credentials", "/id_rsa", "/backup.", "/dump.sql", "/database.sql", "/db.sql", "/web.config",
}

const wordpress = "/wp-"

// probing recognises somebody who looks for holes, and tells which one.
func probing(r *http.Request) string {
	path := strings.ToLower(r.URL.Path)
	for strings.HasPrefix(path, "//") {
		path = path[1:]
	}
	if strings.HasPrefix(path, wordpress) || path == "/xmlrpc.php" {
		return wordpress
	}
	for _, h := range holes {
		if strings.HasPrefix(path, h) {
			return h
		}
	}
	if strings.HasSuffix(path, "/.env") || strings.HasSuffix(path, "/.git/config") {
		return "/.env"
	}
	all := path + "?" + strings.ToLower(r.URL.RawQuery)
	for _, sign := range []string{"../", "..%2f", "%2e%2e", "/etc/passwd", "union+select", "union%20select", "union select", "<script", "%3cscript", "${jndi:", "%24%7bjndi", "base64_decode", "/bin/sh", "wget+http", "wget%20http", "sleep(", "information_schema"} {
		if strings.Contains(all, sign) {
			return sign
		}
	}
	return ""
}

func signingIn(path string) bool {
	path = strings.ToLower(path)
	for _, w := range []string{"login", "signin", "sign-in", "sign_in", "session", "/auth", "/token", "password", "xmlrpc.php", "giris"} {
		if strings.Contains(path, w) {
			return true
		}
	}
	return false
}

func holds(list []netip.Prefix, a netip.Addr) bool {
	return slices.ContainsFunc(list, func(p netip.Prefix) bool { return p.Contains(a) })
}

func networks(list ...string) []netip.Prefix {
	out := make([]netip.Prefix, len(list))
	for i, s := range list {
		out[i] = netip.MustParsePrefix(s)
	}
	return out
}

// cloudflare is what www.cloudflare.com/ips lists. Visitors of a site behind it seem to come from there unless the owner
// named Cloudflare in GOCKER_FRONT.
var cloudflare = networks("173.245.48.0/20", "103.21.244.0/22", "103.22.200.0/22", "103.31.4.0/22", "141.101.64.0/18", "108.162.192.0/18",
	"190.93.240.0/20", "188.114.96.0/20", "197.234.240.0/22", "198.41.128.0/17", "162.158.0.0/15", "104.16.0.0/13", "104.24.0.0/14", "172.64.0.0/13", "131.0.72.0/22",
	"2400:cb00::/32", "2606:4700::/32", "2803:f800::/32", "2405:b500::/32", "2405:8100::/32", "2a06:98c0::/29", "2c0f:f248::/32")
