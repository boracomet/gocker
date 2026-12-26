package servers

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/runtime"
)

// The protection against attackers on servers that receive their visitors themselves. Who is shut out is an empty file in
// the memory of the web server's container, named after his address: a new ban changes no configuration, breaks no open
// connection, and a thousand of them cost a request as much as one. Networks and countries stand in the configuration.

const (
	shelterDir = "/dev/shm/gocker" // memory: a new start of the container forgets everybody, and the panel tells it again
	shelterLog = runtime.FrontLog  // not in a folder: a web server that cannot open its log does not start

	maxFar   = 10000 // bans on one server at the same time; the ones people typed and the newest come first
	maxLands = 50000 // networks of countries in one configuration, about 3 MB
	fewNets  = 32    // so many are compared one after the other
	gapFar   = 2 * time.Second

	shelterRetry = 10 * time.Minute // after a web server refused the protection
	forever      = "209912312359.59"
	touchAt      = "200601021504.05" // as touch reads it
)

const (
	varLand = "gocker_land" // set when a visitor's address belongs to one of the countries in question
	varHome = "{gocker_home}"
)

var (
	hush      = object{"handler": "vars", "log_skip": true, "skip_log": true} // the older name is for Caddy before 2.8
	bannedOut = []object{hush, refusal("Your address is blocked for a while",
		"Requests that look like an attack came from your internet connection. Another device in your network may be the cause. Try again later or over another connection.")}
	abroadOut = []object{hush, refusal("This site is not available in your country",
		"Its owner chose the countries it can be opened from. If you use a VPN, turn it off and try again.")}
)

func refusal(title, text string) object {
	return object{"handler": "static_response", "status_code": http.StatusForbidden, "body": waitingPage(title, text),
		"headers": object{"Content-Type": []string{"text/html; charset=utf-8"}, "Cache-Control": []string{"no-store"}}}
}

// homes brings an IPv6 address down to the /64 network of one home. Caddy writes the longest row of zeros as "::", and
// that may begin inside the first half.
var homes = object{"handler": "map", "source": "{http.request.remote.host}", "destinations": []string{varHome}, "mappings": []object{
	{"input_regexp": `^([0-9a-f]+::[0-9a-f]+)(?::[0-9a-f]+){4}$`, "outputs": []string{"${1}"}},
	{"input_regexp": `^([0-9a-f]+:[0-9a-f]+:[0-9a-f]+:[0-9a-f]+):`, "outputs": []string{"${1}"}},
	{"input_regexp": `^([0-9a-f]+(?::[0-9a-f]+){0,2})::`, "outputs": []string{"${1}"}},
}}

// fileNames are the names under which homes finds one address or home.
func fileNames(p netip.Prefix) []string {
	if p.Addr().Is4() {
		return []string{"ip-" + p.Addr().String()}
	}
	b := p.Addr().As16()
	var g [4]string
	for i := range g {
		g[i] = strconv.FormatUint(uint64(b[2*i])<<8|uint64(b[2*i+1]), 16)
	}
	out := []string{"net-" + strings.Join(g[:], ":")}
	n := 4
	for n > 1 && g[n-1] == "0" {
		n--
	}
	if n < 4 {
		out = append(out, "net-"+strings.Join(g[:n], ":"))
	} else if g[1] == "0" && g[2] == "0" {
		out = append(out, "net-"+g[0]+"::"+g[3])
	}
	return out
}

// listed matches visitors who have a file in one of the two folders.
func listed(folder string) object {
	return object{"file": object{"root": shelterDir + "/" + folder, "try_files": []string{"/ip-{http.request.remote.host}", "/net-" + varHome}}}
}

// fitting leaves out the countries that are too many networks, the longest lists first. open are the apps they belong to.
func fitting(all []core.Lands) (lands []core.Lands, open []string) {
	all, left := slices.Clone(all), maxLands
	slices.SortStableFunc(all, func(a, b core.Lands) int { return len(a.Nets) - len(b.Nets) })
	for i, l := range all {
		if left -= len(l.Nets); left < 0 {
			for _, l := range all[i:] {
				open = append(open, l.Apps...)
			}
			return all[:i], open
		}
	}
	return all, nil
}

// sheltered is what a request passes before it gets to a site. secure tells which of the two ports it is for: a name with
// https is only sent on from the other one, and a list of networks is long.
func sheltered(shut core.Shut, routes []core.Route, secure bool) object {
	hosts, below := map[string][]string{}, map[string][]object{}
	paths := map[string][]core.RouteHost{} // by name
	for _, r := range routes {
		for _, h := range r.Hosts {
			if r.Redirect != nil || h.HTTPS != secure {
				continue
			}
			if h.Path != "" {
				below[r.AppID], paths[h.Host] = append(below[r.AppID], matchOf(h)), append(paths[h.Host], h)
				continue
			}
			hosts[r.AppID] = append(hosts[r.AppID], h.Host)
		}
	}
	except := func(m object, nets []netip.Prefix, more ...object) object {
		if len(nets) > 0 {
			more = append(more, from(nets))
		}
		if len(more) > 0 {
			m["not"] = more
		}
		return m
	}
	list := []object{{"handle": []object{homes}}, {"match": []object{except(listed("shut"), shut.Always)}, "handle": bannedOut, "terminal": true}}
	if len(shut.Nets) > 0 {
		wide := object{"handle": []object{{"handler": "subroute", "routes": branches(shut.Nets, bannedOut)}}}
		if len(shut.Always) > 0 {
			wide["match"] = []object{except(object{}, shut.Always)}
		}
		list = append(list, wide)
	}
	for _, l := range shut.Lands {
		var names []string
		var where, others []object
		for _, app := range l.Apps {
			names, where = append(names, hosts[app]...), append(where, below[app]...)
		}
		for _, name := range names {
			for _, h := range paths[name] {
				others = append(others, matchOf(h)) // the rule of the app there counts, not the one of the name
			}
		}
		if len(names) > 0 {
			where = append(where, object{"host": names})
		}
		if len(where) == 0 {
			continue
		}
		inside := object{"vars": object{varLand: []string{"yes"}}}
		if l.Only {
			inside = object{"not": []object{inside}}
		}
		rules := append(branches(l.Nets, []object{{"handler": "vars", varLand: "yes"}}), object{"match": []object{inside}, "handle": abroadOut, "terminal": true})
		for i, m := range where {
			not := []object{listed("open")}
			if m["path_regexp"] == nil {
				not = append(not, others...)
			}
			where[i] = except(m, slices.Concat(shut.Always, shut.Near), not...)
		}
		list = append(list, object{"match": where,
			"handle": []object{{"handler": "subroute", "routes": rules}}})
	}
	return object{"handle": []object{{"handler": "subroute", "routes": list}}}
}

// branches finds an address among many networks. Caddy compares one after the other, so they hang on a tree: four
// branches at each fork, and a few dozen networks at the end of each. nets are sorted and none is inside another.
func branches(nets []netip.Prefix, found []object) []object {
	four, _ := slices.BinarySearchFunc(nets, true, func(p netip.Prefix, _ bool) int {
		if p.Addr().Is4() {
			return -1
		}
		return 1
	})
	return append(fork(nets[:four], found), fork(nets[four:], found)...)
}

func fork(nets []netip.Prefix, found []object) []object {
	if len(nets) == 0 {
		return nil
	}
	if len(nets) <= fewNets {
		return []object{{"match": []object{from(nets)}, "handle": found}}
	}
	depth, last := nets[0].Bits(), nets[len(nets)-1].Addr()
	for !netip.PrefixFrom(nets[0].Addr(), depth).Contains(last) {
		depth--
	}
	depth += 2
	var out []object
	var wide []netip.Prefix // these reach over several branches
	for i := 0; i < len(nets); {
		if nets[i].Bits() < depth {
			wide = append(wide, nets[i])
			i++
			continue
		}
		branch, end := netip.PrefixFrom(nets[i].Addr(), depth).Masked(), i
		for end < len(nets) && nets[end].Bits() >= depth && branch.Contains(nets[end].Addr()) {
			end++
		}
		out = append(out, object{"match": []object{from([]netip.Prefix{branch})}, "handle": []object{{"handler": "subroute", "routes": fork(nets[i:end], found)}}})
		i = end
	}
	if len(wide) > 0 {
		out = append(out, object{"match": []object{from(wide)}, "handle": found})
	}
	return out
}

// tellScript changes the files. It arrives with its input: "+ <end> <files>" and "- <files>". The third word is all when
// nothing that is there counts any more. It ends with 3 when the container started again meanwhile. What it leaves
// running, see broomScript, ends bans whose time is over and empties the log, also while the panel is away.
const tellScript = `dir=$1 log=$2 size=$3 all=$4 keep=$5
umask 077
export TZ=UTC0
if [ "$all" = all ]; then rm -rf "$dir/shut" "$dir/open"; elif ! [ -d "$dir/shut" ]; then exit 3; fi
mkdir -p "$dir/shut" "$dir/open" && cd "$dir" || exit 1
head -c "$size" | while read -r what end names; do
  case $what in
  +) touch -t "$end" $names || exit 1 ;;
  -) rm -f $end $names || exit 1 ;;
  esac
done || exit 1
broom=$keep/gocker-broom
printf "dir='%s' log='%s' keep='%s'\n%s" "$dir" "$log" "$keep" "$6" > "$broom.new" || exit 1
if cmp -s "$broom.new" "$broom"; then rm -f "$broom.new"; else mv -f "$broom.new" "$broom" || exit 1; fi
pid=$(cat broom 2>/dev/null)
if [ -n "$pid" ] && kill -0 "$pid" 2>/dev/null; then
  if ! [ -d /proc/1 ] || grep -q gocker-broom "/proc/$pid/cmdline"; then exit 0; fi
  if grep -q "$dir" "/proc/$pid/cmdline"; then kill "$pid"; fi # the one of an older Gocker
fi
sh "$broom" </dev/null >/dev/null 2>&1 &
echo $! > broom`

// filesFor is what the folders have to hold, with the end of each.
func filesFor(out core.Out, also []netip.Prefix, now time.Time) (all map[string]string, left int) {
	all = map[string]string{}
	banned := 0
	for _, b := range out.Banned {
		if !b.Until.IsZero() && !b.Until.After(now) {
			continue
		}
		if banned++; banned > maxFar {
			left++
			continue
		}
		end := forever
		if !b.Until.IsZero() {
			end = b.Until.UTC().Format(touchAt)
		}
		for _, n := range fileNames(b.Home) {
			all["shut/"+n] = end
		}
	}
	for _, p := range slices.Concat(out.Known, also) {
		for _, n := range fileNames(p) {
			all["open/"+n] = forever
		}
	}
	return all, left
}

// difference writes what leads from one state of the folders to another.
func difference(have, want map[string]string) string {
	var out strings.Builder
	line := func(begin string, names []string) {
		for part := range slices.Chunk(names, 50) {
			out.WriteString(begin + " " + strings.Join(part, " ") + "\n")
		}
	}
	var gone []string
	ends := map[string][]string{}
	for _, n := range slices.Sorted(maps.Keys(have)) {
		if _, ok := want[n]; !ok {
			gone = append(gone, n)
		}
	}
	for _, n := range slices.Sorted(maps.Keys(want)) {
		if have[n] != want[n] {
			ends[want[n]] = append(ends[want[n]], n)
		}
	}
	line("-", gone)
	for _, end := range slices.Sorted(maps.Keys(ends)) {
		line("+ "+end, ends[end])
	}
	return out.String()
}

// shelterState is what a server knows about who is kept away. Guarded by server.mu.
type shelterState struct {
	changed bool              // somebody else has to be kept away
	files   map[string]string // that lie there, nil = unknown
	start   string            // the run of the container they belong to
	next    time.Time         // when a ban ends or the next try is due
	problem core.Text
	left    int
	open    []string // apps whose countries did not fit
	watch   bool     // the shield wants to see it
	count   bool     // the visits are counted
	told    bool     // the one who reads there hands on what the shield wants to see
	places  map[string]place
	eye     context.CancelFunc
	seeing  bool
	blind   core.Text
}

var errRestarted = errors.New("the web server started again")

// tell gives the web server of a server the bans that changed.
func (s *Service) tell(ctx context.Context, v *server) {
	now := time.Now()
	v.mu.Lock()
	st := &v.shelter
	on := s.Shelter != nil && v.online && v.applied && len(v.have) > 0 && !v.bare
	resting := st.files == nil && now.Before(st.next)
	due := on && !resting && (st.files == nil || st.changed || !st.next.IsZero() && !now.Before(st.next))
	if !due {
		v.mu.Unlock()
		return
	}
	have := st.files
	st.changed = false
	also := v.panelHome()
	v.mu.Unlock()

	out := s.Shelter.Out()
	want, left := filesFor(out, also, now)
	text, all := difference(have, want), ""
	if have == nil {
		all = "all"
	}
	var err error
	if text != "" || have == nil {
		err = v.tellFiles(ctx, text, all, s.broom())
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	st.next = time.Time{}
	switch {
	case err != nil:
		if ctx.Err() == nil && !errors.Is(err, errRestarted) {
			slog.Warn("a server does not know who is shut out", "server", v.row.Name, "err", err)
			st.problem = core.T("The web server there does not take the list of blocked addresses. Gocker tries again every minute.", "Oradaki web sunucusu engelli adres listesini almıyor. Gocker her dakika yeniden deniyor.")
		}
		st.files, st.next = nil, now.Add(gapFar)
		if st.problem.EN != "" {
			st.next = now.Add(time.Minute)
		}
	default:
		st.files, st.left, st.problem = want, left, core.Text{}
		for _, b := range out.Banned {
			if !b.Until.IsZero() && b.Until.After(now) && (st.next.IsZero() || b.Until.Before(st.next)) {
				st.next = b.Until
			}
		}
		if !st.next.IsZero() { // many that end one after the other go together
			st.next = st.next.Add(gapFar)
		}
	}
}

// panelHome is from where the panel comes. It looks whether the sites there work, and its owner often lives there, so
// nobody asks for a country or takes offence. v.mu is held.
func (v *server) panelHome() []netip.Prefix {
	if a, err := netip.ParseAddr(v.facts.caller); err == nil && public(a.Unmap()) {
		return []netip.Prefix{homeOf(a.Unmap())}
	}
	return nil
}

func homeOf(a netip.Addr) netip.Prefix {
	if a.Is4() {
		return netip.PrefixFrom(a, 32)
	}
	return netip.PrefixFrom(a, 64).Masked()
}

func (v *server) tellFiles(ctx context.Context, text, all, broom string) error {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	var said bytes.Buffer
	code, err := v.front.InFront(ctx, core.ExecSpec{Cmd: []string{"sh", "-c", tellScript, "sh", shelterDir, shelterLog, strconv.Itoa(len(text)), all, shelterKeep, broom},
		Stdin: strings.NewReader(text), Stdout: io.Discard, Stderr: &limited{w: &said, left: 1 << 10}})
	switch {
	case err != nil:
		return err
	case code == 3:
		return errRestarted
	case code != 0:
		return fmt.Errorf("the list of bans was not taken: %s", strings.TrimSpace(said.String()))
	}
	return nil
}

// Spread is called when somebody else has to be kept away, with rules also when the configuration may be another one.
func (s *Service) Spread(rules bool) {
	for _, v := range s.list() {
		v.mu.Lock()
		direct := len(v.want) > 0
		v.shelter.changed = v.shelter.changed || direct
		v.mu.Unlock()
		if !direct {
			continue
		}
		if rules && s.design(v) {
			v.poke()
			continue
		}
		select {
		case v.barred <- struct{}{}:
		default:
		}
	}
}

// rest waits until a server has to be looked at again. New bans go there meanwhile, those of two seconds together.
func (s *Service) rest(ctx context.Context, v *server, wait time.Duration) {
	over := time.NewTimer(wait)
	defer over.Stop()
	for {
		v.mu.Lock()
		next, there := v.shelter.next, v.online && v.applied
		v.mu.Unlock()
		var due <-chan time.Time
		if there && !next.IsZero() {
			due = time.After(max(time.Until(next), gapFar))
		}
		select {
		case <-ctx.Done():
			return
		case <-over.C:
			return
		case <-v.wake:
			return
		case <-v.barred:
			select {
			case <-ctx.Done():
				return
			case <-time.After(gapFar):
			}
		case <-due:
		}
		s.tell(ctx, v)
	}
}

// Sheltered tells how well the servers that receive their visitors themselves keep attackers away.
func (s *Service) Sheltered() []core.Sheltered {
	out := []core.Sheltered{}
	for _, v := range s.list() {
		v.mu.Lock()
		if st := &v.shelter; len(v.want) > 0 {
			x := core.Sheltered{ID: v.row.ID, Name: v.row.Name, Problem: st.problem,
				On:       v.online && v.applied && !v.bare && bytes.Equal(v.have, v.want) && st.files != nil && st.problem.EN == "",
				Watching: st.seeing && st.watch, Left: st.left, Open: append([]string{}, st.open...)}
			if st.watch {
				x.Blind = st.blind
			}
			switch {
			case x.On:
			case v.missed > 0 && v.applied && !v.bare:
				x.Problem = core.T("The panel cannot reach this server. What was blocked before stays blocked there, and changes arrive when it answers again.", "Panel bu sunucuya ulaşamıyor. Önceden engellenenler orada engelli kalır, değişiklikler sunucu yeniden yanıt verince iletilir.")
			case v.bare:
				x.Problem = core.T("The web server there does not take the protection, so its sites are open to everybody, as before.", "Oradaki web sunucusu korumayı kabul etmiyor. Siteler önceki gibi herkese açık.")
			case v.frontErr.EN != "":
				x.Problem = v.frontErr
			case x.Problem.EN == "":
				x.Problem = core.T("Not told yet. The page shows it as soon as the server answers.", "Henüz iletilmedi. Sunucu yanıt verince burada görünür.")
			}
			out = append(out, x)
		}
		v.mu.Unlock()
	}
	return out
}
