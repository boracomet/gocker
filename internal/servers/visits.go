package servers

import (
	"bytes"
	"context"
	"strconv"
	"strings"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/runtime"
)

// The web server of a server writes every request into its log, in memory. A small program beside it, the broom, reads
// the log every few seconds, adds the visits of each app up, and empties it, so no address of a visitor stays. The sums
// lie on disk until the panel has them for good: while the panel is away nothing is lost. The same program counts what
// one visitor sends and which passwords he tries, so both limits work without the panel too.

const (
	shelterKeep = runtime.FrontKeep

	noteApp   = "gocker_app"   // the request got to this app
	noteLimit = "gocker_limit" // the app and how many requests a minute it takes from one visitor
	noteLock  = "gocker_lock"  // the app whose password is asked for here

	maxLogged = 3000 // requests in a second; what comes on top is not counted
	maxTold   = 600  // lines of the log for the shield each time the broom reads it
	maxPages  = 300  // pages of all apps together that are told apart in one sum
	maxSums   = 3000 // sums that wait for the panel, one a minute while it is away: two days

	wrongTries = 10 // wrong passwords at once, afterwards one a minute, as on the panel's machine

	maxRows   = 50000
	maxNumber = 1 << 50
)

// broomScript runs as long as the container. A newer one that lies in its place takes over at the next minute, when
// nothing is on its way. awk works for one minute at a time, so nothing in its memory grows for ever.
const broomScript = `umask 077
export TZ=UTC0
mkdir -p "$dir/new" "$dir/slow" "$keep/visits" && cd "$dir" || exit 1
echo $$ > broom
mine=$(cksum < "$keep/gocker-broom")
while [ "$(cksum < "$keep/gocker-broom")" = "$mine" ]; do
  touch now
  find shut open -type f ! -newer now -exec rm -f {} +
  find new -type f -mmin +1 -exec rm -f {} +
  find slow -type f -exec rm -f {} +
  if [ -f eye ] && read -r pid more < eye; then
    if ! kill -0 "$pid" || { [ -d /proc/1 ] && ! grep -q gocker-eye "/proc/$pid/cmdline"; }; then rm -f eye; fi
  fi
  ls "$keep/visits" | sort -r | tail -n +$((sums + 1)) | while read -r old; do rm -f "$keep/visits/$old"; done
  if grep -q "$log" "$keep/gocker.json"; then
    awk -v log_="$log" -v keep="$keep" -v bounds="$bounds" -v told="$told" -v pages="$pages" -v tries="$tries" \
      -v last="$(ls "$keep/visits" | sort | tail -n 1)" -v from="$(cat last)" "$count" || sleep 10
  else # nobody writes a log, so nothing is known about this time
    rm -f last
    if [ -s "$log" ]; then : > "$log"; fi
    sleep 60
  fi
done
exec sh "$keep/gocker-broom"
`

// countScript is what awk does. Only text that stands behind a quote and a name is looked for: inside a value Caddy
// writes a quote as \", so no visitor can put such a thing there. The awk of BusyBox takes a name with a bracket behind
// it for a function, even with a space between them.
const countScript = `
function now() { srand(); return srand() }
function num(key,   at) { at = index(line, key); return at ? substr(line, at + length(key), 24) + 0 : 0 }
function word(key,   at, s) {
  if (!(at = index(line, key))) return ""
  s = substr(line, at + length(key), 80)
  return substr(s, 1, index(s, "\"") - 1)
}
function home(   a, at, l, r, g, h) { # the names that fileNames gives to an address
  a = word("\"remote_ip\":\"")
  if (!index(a, ":")) return "ip-" a
  at = index(a, "::")
  l = split(at ? substr(a, 1, at - 1) : a, g, ":")
  if (l >= 4) return "net-" g[1] ":" g[2] ":" g[3] ":" g[4]
  r = split(substr(a, at + 2), h, ":")
  if (l == 1 && r == 5) return "net-" g[1] "::" h[1]
  return "net-" substr(a, 1, at - 1)
}
function path(   at, s, i, n, p, out) {
  at = index(line, "\"uri\":\"")
  s = substr(line, at + 7, 600)
  s = substr(s, 1, index(s "\"", "\"") - 1)
  if (i = index(s, "?")) s = substr(s, 1, i - 1)
  if (s in plain) return plain[s]
  n = split(s, p, "/"); out = p[1]
  for (i = 2; i <= n && i <= 6; i++) out = out "/" (p[i] ~ /^[0-9]+$/ || length(p[i]) > 40 || length(p[i]) >= 16 && p[i] ~ /^[0-9a-fA-F-]+$/ ? "*" : p[i])
  if (n > 6) out = out "/…"
  if (++plains > 2000) { split("", plain); plains = 0 }
  return plain[s] = out
}
function mark(name) { printf "" > ("slow/" name); close("slow/" name) }
function take(   status, app, at, p, k, ms, i, q, who, lock) {
  if (!index(line, "\"status\":")) return
  status = num("\"status\":")
  at = int(num("\"ts\":") / 60) * 60
  if (fresh && at > 0 && at < from) from = at # the log is older than this program
  if ((app = word("\"gocker_app\":\"")) != "") {
    p = path()
    if (!((app, p) in seen)) {
      if (quick && several < pages) { several++; seen[app, p] = 1 } else p = "-"
    }
    k = at " " app " " p
    ats[k] = at; apps[k] = app; paths[k] = p; n[k]++
    if (status >= 500) failed[k]++; else if (status >= 400) refused[k]++
    bytes[k] += num("\"size\":")
    if (status != 101) { # an open connection says nothing about how fast the app is
      ms = num("\"duration\":") * 1000; took[k] += ms
      i = 1; while (i <= classes && int(ms) > bound[i]) i++
      hits[k, i]++
    }
    dirty = 1
  }
  app = word("\"gocker_limit\":\"")
  lock = status == 401 && index(line, "\"gocker_tried\":") && !index(line, "\"gocker_page\":") && word("\"user_id\":\"") == "" ? word("\"gocker_lock\":\"") : ""
  if (app == "" && lock == "") return
  who = home()
  if (app != "" && at == this) {
    split(app, q, " "); k = q[1] "-" who
    if ((k in sent) || ++senders <= 50000) if (++sent[k] == q[2] + 1) mark("m-" k)
  }
  if (lock != "") {
    k = lock "-" who
    if (((k in wrong) || ++guessers <= 50000) && wrong[k] < tries) if (++wrong[k] == tries) mark("t-" k)
  }
}
function flush(t,   k, i, c, s, sep, out) {
  if (t <= last) t = last + 1
  out = keep "/visits.part"
  printf "B %.0f %.0f\n", from, t > out
  for (k in n) {
    s = sep = ""
    for (i = 1; i <= classes + 1; i++) if ((k, i) in hits) { c = i - 1; s = s sep c ":" hits[k, i]; sep = "," }
    if (s == "") s = "-"
    printf "V %.0f %s %.0f %.0f %.0f %.0f %.0f %s %s\n", ats[k], apps[k], n[k], refused[k], failed[k], bytes[k], took[k], s, paths[k] > out
  }
  print "E" > out
  if (close(out) == 0) system("mv -f " out " " keep "/visits/" sprintf("%.0f", t))
  split("", ats); split("", apps); split("", paths); split("", n); split("", refused); split("", failed)
  split("", bytes); split("", took); split("", hits); split("", seen)
  dirty = several = fresh = 0; last = from = flushed = t
  printf "%.0f\n", t > "last"; close("last")
}
BEGIN {
  classes = split(bounds, bound, " ")
  t = flushed = now(); this = int(t / 60) * 60
  last += 0
  if (from == "") { fresh = 1; from = t }
  from += 0
  while ((getline line < "tries") > 0) {
    split(line, x, " ")
    if (x[2] > 1) { wrong[x[1]] = x[2] - 1; guessers++ }
  }
  close("tries")
  do {
    quick = (getline line < "eye") > 0
    split(line, x, " "); watch = quick && x[2] == 1
    if (quick) close("eye")
    lines = raw = 0
    while ((getline line < log_) > 0) {
      lines++
      take()
      if (watch && ++raw <= told) print line > "new.part"
    }
    close(log_)
    if (lines) { printf "" > log_; close(log_) }
    t = now()
    if (dirty && quick && t - flushed >= 10) flush(t)
    cmd = "sleep " (lines ? 2 : 5)
    if (raw) { close("new.part"); cmd = "mv -f new.part new/" sprintf("%.0f", t) "; " cmd }
    system(cmd)
    t = now()
  } while (t >= this && t < this + 60)
  flush(t)
  printf "" > "tries"
  for (k in wrong) print k, wrong[k] > "tries"
  close("tries")
}
`

// broom puts the program together. bounds are the classes of answer times in milliseconds.
func (s *Service) broom() string {
	var bounds []string
	if s.Visits != nil {
		for _, b := range s.Visits.Bounds() {
			bounds = append(bounds, strconv.FormatInt(b, 10))
		}
	}
	return "bounds='" + strings.Join(bounds, " ") + "' told=" + strconv.Itoa(maxTold) + " pages=" + strconv.Itoa(maxPages) +
		" tries=" + strconv.Itoa(wrongTries) + " sums=" + strconv.Itoa(maxSums) + "\ncount='" + countScript + "'\n" + broomScript
}

// tallies puts the lines of the sums together again.
type tallies struct {
	classes int
	now     core.Tally
	open    bool
	done    func(core.Tally)
}

// line takes one line and tells whether it was one of a sum.
func (t *tallies) line(raw []byte) bool {
	kind, rest, _ := bytes.Cut(raw, []byte(" "))
	if len(kind) != 1 {
		return false
	}
	switch kind[0] {
	case 'B':
		f := strings.Fields(string(rest))
		t.now, t.open = core.Tally{}, false
		if len(f) == 2 {
			var a, b bool
			t.now.From, a = number(f[0])
			t.now.To, b = number(f[1])
			t.open = a && b && t.now.From <= t.now.To
		}
	case 'V':
		if row, ok := t.row(string(rest)); ok && t.open && len(t.now.Rows) < maxRows {
			t.now.Rows = append(t.now.Rows, row)
		}
	case 'E':
		if t.open {
			t.open = false
			t.done(t.now)
		}
	default:
		return false
	}
	return true
}

func (t *tallies) row(s string) (r core.TallyRow, ok bool) {
	f := strings.SplitN(s, " ", 9)
	if len(f) != 9 {
		return r, false
	}
	r.App = f[1]
	if f[8] != "-" {
		r.Path = f[8]
	}
	for i, to := range map[int]*int64{0: &r.At, 2: &r.Requests, 3: &r.Refused, 4: &r.Failed, 5: &r.Bytes, 6: &r.Took} {
		if *to, ok = number(f[i]); !ok {
			return r, false
		}
	}
	r.Times = make([]int64, t.classes)
	if f[7] == "-" {
		return r, true
	}
	for _, x := range strings.Split(f[7], ",") {
		class, n, _ := strings.Cut(x, ":")
		i, err := strconv.Atoi(class)
		if err != nil || i < 0 || i >= len(r.Times) {
			return r, false
		}
		if r.Times[i], ok = number(n); !ok {
			return r, false
		}
	}
	return r, true
}

func number(s string) (int64, bool) {
	n, err := strconv.ParseInt(s, 10, 64)
	return n, err == nil && n >= 0 && n <= maxNumber
}

// tallies are the sums of one server on their way to those who keep them. A server speaks only for the apps whose
// visitors it receives.
func (s *Service) tallies(v *server) *tallies {
	if s.Visits == nil {
		return &tallies{done: func(core.Tally) {}}
	}
	were := map[string]bool{} // also those that moved away a moment ago
	return &tallies{classes: len(s.Visits.Bounds()) + 1, done: func(t core.Tally) {
		here := map[string]bool{}
		v.mu.Lock()
		t.Server = v.row.ID
		for _, r := range v.routes {
			if r.Redirect == nil && r.AppID != "" && !here[r.AppID] {
				here[r.AppID], were[r.AppID] = true, true
				t.Apps = append(t.Apps, r.AppID)
			}
		}
		v.mu.Unlock()
		var rows []core.TallyRow
		for _, r := range t.Rows {
			if were[r.App] {
				rows = append(rows, r)
			}
		}
		t.Rows = rows
		s.Visits.Count(t)
	}}
}

// taken is up to where the visits of a server are in the database.
func (s *Service) taken(ctx context.Context, v *server) string {
	if s.Visits == nil {
		return "0"
	}
	return strconv.FormatInt(s.Visits.Taken(ctx, v.row.ID), 10)
}
