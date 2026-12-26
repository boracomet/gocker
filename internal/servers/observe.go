package servers

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/netip"
	"slices"
	"strings"
	"time"

	"github.com/boracomet/gocker/internal/core"
)

// The panel learns from the access log of the web server there who attacks, and gets the sums of the visits over the same
// connection. The log lies in memory, carries only what the rules need, and is emptied every few seconds (see visits.go).
// What is handed on has a limit, so that an attack cannot fill the way to the panel.

const (
	maxLines  = 300 // of the log in a second
	maxLine   = 8 << 10
	maxWaste  = 8 << 20 // so much that is no line at all: something is wrong with the log
	eyeRetry  = 10 * time.Second
	eyePause  = time.Hour
	eyeProof  = 3 * time.Second // whoever listens for so long does hear
	eyeMissed = 3
	eyeLife   = 30 * time.Minute // then the next one says which sums are in the database and can go

	noteDoor  = "gocker_door"
	noteTried = "gocker_tried"
	notePage  = "gocker_page" // a page asked for it by itself, nobody typed anything
)

// noted writes a word into the log line of a request.
func noted(key string) object { return notedAs(key, "yes") }

func notedAs(key, value string) object {
	return object{"handler": "log_append", "key": key, "value": value}
}

func shortened(to string) object {
	return object{"filter": "regexp", "regexp": `(?s)^(.{` + to + `}).*$`, "value": "${1}"}
}

var visitLog = object{
	"default": object{"exclude": []string{"http.log.access"}},
	"gocker": object{
		"include":  []string{"http.log.access"},
		"writer":   object{"output": "file", "filename": shelterLog, "roll": false}, // the broom empties it
		"sampling": object{"interval": time.Second, "first": maxLogged, "thereafter": 1000},
		"encoder": object{"format": "filter", "wrap": object{"format": "json"}, "fields": object{
			"request>headers": object{"filter": "delete"}, "request>tls": object{"filter": "delete"}, "request>proto": object{"filter": "delete"},
			"request>remote_port": object{"filter": "delete"}, "request>client_ip": object{"filter": "delete"}, "resp_headers": object{"filter": "delete"},
			"bytes_read":     object{"filter": "delete"},
			"request>method": shortened("20"), "request>host": shortened("260"), "request>uri": shortened("500"),
		}},
	},
}

// eyeScript hands on every sum the panel does not have yet, and the log when the shield wants to see it. It ends by
// itself when nobody comes back for it.
const eyeScript = `# gocker-eye
dir=$1 keep=$2 since=$3 watch=$4
cd "$dir" || exit 3
if read -r pid more 2>/dev/null < eye && grep -q gocker-eye "/proc/$pid/cmdline" 2>/dev/null; then kill "$pid"; fi
echo "$$ $watch" > eye
for f in "$keep"/visits/[0-9]*; do
  if [ -f "$f" ] && [ "${f##*/}" -le "$since" ]; then rm -f "$f"; fi
done
i=0
while [ $i -lt 2000 ]; do
  for f in "$keep"/visits/[0-9]*; do
    if [ -f "$f" ] && [ "${f##*/}" -gt "$since" ]; then cat "$f" || exit 1; since=${f##*/}; fi
  done
  for f in new/*; do
    if [ -f "$f" ]; then cat "$f" || exit 1; rm -f "$f"; fi
  done
  i=$((i + 1)); sleep 2
done`

// place is what a name on a server leads to.
type place struct {
	app       string
	https     bool
	elsewhere bool // a redirect
	path      string
	below     []place // paths that lead to other apps, the longest first
}

func places(routes []core.Route) map[string]place {
	out := map[string]place{}
	for _, r := range routes {
		for _, h := range r.Hosts {
			if h.Path == "" {
				out[strings.ToLower(h.Host)] = place{app: r.AppID, https: h.HTTPS, elsewhere: r.Redirect != nil}
			}
		}
	}
	for _, r := range routes {
		for _, h := range r.Hosts {
			root, ok := out[strings.ToLower(h.Host)]
			if h.Path == "" || !ok {
				continue
			}
			root.below = append(root.below, place{app: r.AppID, https: h.HTTPS, path: h.Path})
			slices.SortStableFunc(root.below, func(a, b place) int { return len(b.path) - len(a.path) })
			out[strings.ToLower(h.Host)] = root
		}
	}
	return out
}

// at is what a request to this name was for.
func (p place) at(uri string) place {
	uri, _, _ = strings.Cut(uri, "?")
	for _, b := range p.below {
		if rest, ok := strings.CutPrefix(uri, b.path); ok && (rest == "" || rest[0] == '/') {
			return b
		}
	}
	return p
}

func find(all map[string]place, host string) (place, bool) {
	host, _ = splitHost(strings.ToLower(host), 0)
	host = strings.TrimSuffix(host, ".")
	p, ok := all[host]
	if !ok {
		if _, rest, cut := strings.Cut(host, "."); cut {
			p, ok = all["*."+rest]
		}
	}
	return p, ok
}

// observe begins to read the log of a server, or ends it.
func (s *Service) observe(ctx context.Context, v *server) {
	v.mu.Lock()
	defer v.mu.Unlock()
	st := &v.shelter
	should := s.Shelter != nil && (st.watch || st.count) && v.applied && len(v.have) > 0 && !v.bare
	if st.eye != nil && st.told != st.watch { // the next one says what it wants to see
		st.eye()
		st.eye, st.seeing = nil, false
	}
	switch {
	case should && st.eye == nil && st.files != nil: // what empties the log runs
		eye, cancel := context.WithCancel(ctx)
		st.eye, st.told = cancel, st.watch
		watch := st.watch
		s.wg.Go(func() { s.follow(eye, v, watch) })
	case !should && st.eye != nil:
		st.eye()
		st.eye, st.seeing, st.blind = nil, false, core.Text{}
	}
}

// follow reads the log until ctx ends.
func (s *Service) follow(ctx context.Context, v *server, watch bool) {
	missed, want := 0, "0"
	if watch {
		want = "1"
	}
	for ctx.Err() == nil {
		began := time.Now()
		sees := time.AfterFunc(eyeProof, func() {
			v.mu.Lock()
			defer v.mu.Unlock()
			if ctx.Err() == nil {
				v.shelter.seeing, v.shelter.blind = true, core.Text{}
			}
		})
		sums := s.tallies(v)
		in := &reader{sum: sums.line, line: func(raw []byte) { s.visited(v, raw) }, now: time.Now}
		life, cancel := context.WithTimeout(ctx, eyeLife)
		_, err := v.front.InFront(life, core.ExecSpec{Cmd: []string{"sh", "-c", eyeScript, "sh", shelterDir, shelterKeep, s.taken(ctx, v), want}, Stdout: in, Stderr: io.Discard})
		over := life.Err() != nil
		cancel()
		sees.Stop()
		if ctx.Err() != nil {
			return
		}
		if over {
			missed = 0
			continue
		}
		wait := eyeRetry
		if missed++; time.Since(began) > time.Minute {
			missed = 1
		}
		if errors.Is(in.err, errNoLog) {
			missed, wait = eyeMissed, eyePause
		}
		v.mu.Lock()
		v.shelter.seeing = false
		if missed >= eyeMissed {
			v.shelter.blind = core.T("Gocker cannot read there how visitors behave, so it does not notice new attackers on this server.", "Gocker oradaki ziyaretçilerin nasıl davrandığını okuyamıyor, bu yüzden bu sunucuda yeni saldırganları fark etmiyor.")
			wait = max(wait, time.Minute)
		}
		v.mu.Unlock()
		if missed == eyeMissed {
			slog.Warn("the visits of a server cannot be read", "server", v.name(), "err", errors.Join(err, in.err))
		}
		select {
		case <-ctx.Done():
		case <-time.After(wait):
		}
	}
}

var errNoLog = errors.New("this is no log")

// reader cuts what arrives into lines and hands on at most maxLines of them in a second.
type reader struct {
	sum    func([]byte) bool // takes the lines of sums, which have no limit; may be nil
	line   func([]byte)
	now    func() time.Time
	rest   []byte
	long   bool // inside a line that is too long
	waste  int
	second int64
	n      int
	err    error
}

func (r *reader) Write(p []byte) (int, error) {
	if r.err != nil {
		return 0, r.err
	}
	for part := p; len(part) > 0; {
		end := bytes.IndexByte(part, '\n')
		piece := part
		if end >= 0 {
			piece, part = part[:end], part[end+1:]
		} else {
			part = nil
		}
		switch {
		case r.long:
			r.waste += len(piece)
		case len(r.rest)+len(piece) > maxLine:
			r.waste += len(r.rest) + len(piece)
			r.long, r.rest = true, r.rest[:0]
		default:
			r.rest = append(r.rest, piece...)
		}
		if r.waste > maxWaste {
			r.err = errNoLog
			return 0, r.err
		}
		if end < 0 {
			break
		}
		if !r.long && len(r.rest) > 0 && (r.sum == nil || !r.sum(r.rest)) {
			if at := r.now().Unix(); at != r.second {
				r.second, r.n = at, 0
			}
			if r.n++; r.n <= maxLines*2 { // what was on the way arrives at once
				r.line(r.rest)
			}
		}
		r.long, r.rest = false, r.rest[:0]
	}
	return len(p), nil
}

// visited reads one line of the log and tells the shield.
func (s *Service) visited(v *server, raw []byte) {
	var in struct {
		Logger  string `json:"logger"`
		Status  int    `json:"status"`
		User    string `json:"user_id"`
		Door    string `json:"gocker_door"`
		Tried   string `json:"gocker_tried"`
		Page    string `json:"gocker_page"`
		Request struct {
			From   string `json:"remote_ip"`
			Method string `json:"method"`
			Host   string `json:"host"`
			URI    string `json:"uri"`
		} `json:"request"`
	}
	raw = bytes.TrimLeft(raw, "\x00")
	if json.Unmarshal(raw, &in) != nil || in.Status == 0 {
		return
	}
	addr, err := netip.ParseAddr(in.Request.From)
	if err != nil {
		return
	}
	v.mu.Lock()
	to, known := find(v.shelter.places, in.Request.Host)
	to = to.at(in.Request.URI)
	own := slices.Contains(v.panelHome(), homeOf(addr.Unmap()))
	v.mu.Unlock()
	if own || to.elsewhere || to.https && strings.HasSuffix(in.Logger, ".plain") { // only sent on
		return
	}
	if !known {
		to.app = ""
	}
	// An open page goes on sending a password that was changed. That is no guessing, only an answer that says no.
	door := in.Door != "" && in.User == "" && (in.Tried == "" || in.Page == "")
	s.Shelter.Watched(core.Watched{AppID: to.app, Addr: addr, Method: in.Request.Method, URI: in.Request.URI, Status: in.Status,
		Door: door, Wrong: door && in.Tried != "" && (in.Status == http.StatusUnauthorized || in.Status == http.StatusTooManyRequests)})
}
