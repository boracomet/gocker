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

// The panel learns from the access log of the web server there who attacks. The log lies in memory, carries only what the
// rules need, is emptied every minute, and has a limit per second, so that an attack cannot fill the way to the panel.

const (
	maxLines  = 300 // of the log in a second; Caddy leaves out the rest
	maxLine   = 8 << 10
	maxWaste  = 8 << 20 // so much that is no line at all: something is wrong with the log
	eyeRetry  = 10 * time.Second
	eyePause  = time.Hour
	eyeProof  = 3 * time.Second // whoever listens for so long does hear
	eyeMissed = 3

	noteDoor  = "gocker_door"
	noteTried = "gocker_tried"
	notePage  = "gocker_page" // a page asked for it by itself, nobody typed anything
)

// noted writes a word into the log line of a request.
func noted(key string) object { return object{"handler": "log_append", "key": key, "value": "yes"} }

func shortened(to string) object {
	return object{"filter": "regexp", "regexp": `(?s)^(.{` + to + `}).*$`, "value": "${1}"}
}

var visitLog = object{
	"default": object{"exclude": []string{"http.log.access"}},
	"gocker": object{
		"include":  []string{"http.log.access"},
		"writer":   object{"output": "file", "filename": shelterLog, "roll": false}, // tellScript empties it
		"sampling": object{"interval": time.Second, "first": maxLines, "thereafter": 1000},
		"encoder": object{"format": "filter", "wrap": object{"format": "json"}, "fields": object{
			"request>headers": object{"filter": "delete"}, "request>tls": object{"filter": "delete"}, "request>proto": object{"filter": "delete"},
			"request>remote_port": object{"filter": "delete"}, "request>client_ip": object{"filter": "delete"}, "resp_headers": object{"filter": "delete"},
			"bytes_read": object{"filter": "delete"}, "duration": object{"filter": "delete"}, "size": object{"filter": "delete"},
			"request>method": shortened("20"), "request>host": shortened("260"), "request>uri": shortened("500"),
		}},
	},
}

const eyeScript = `cd "$1" || exit 3
if [ -s eye ] && grep -q tail "/proc/$(cat eye)/cmdline" 2>/dev/null; then kill "$(cat eye)"; fi
echo $$ > eye
exec tail -n 0 -F "$2" 2>/dev/null`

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
	should := s.Shelter != nil && st.watch && v.applied && len(v.have) > 0 && !v.bare
	switch {
	case should && st.eye == nil && st.files != nil: // what empties the log runs
		eye, cancel := context.WithCancel(ctx)
		st.eye = cancel
		s.wg.Go(func() { s.follow(eye, v) })
	case !should && st.eye != nil:
		st.eye()
		st.eye, st.seeing, st.blind = nil, false, core.Text{}
	}
}

// follow reads the log until ctx ends.
func (s *Service) follow(ctx context.Context, v *server) {
	missed := 0
	for ctx.Err() == nil {
		began := time.Now()
		sees := time.AfterFunc(eyeProof, func() {
			v.mu.Lock()
			defer v.mu.Unlock()
			if ctx.Err() == nil {
				v.shelter.seeing, v.shelter.blind = true, core.Text{}
			}
		})
		in := &reader{line: func(raw []byte) { s.visited(v, raw) }, now: time.Now}
		_, err := v.front.InFront(ctx, core.ExecSpec{Cmd: []string{"sh", "-c", eyeScript, "sh", shelterDir, shelterLog}, Stdout: in, Stderr: io.Discard})
		sees.Stop()
		if ctx.Err() != nil {
			return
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
		if !r.long && len(r.rest) > 0 {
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
		Door: door, Wrong: door && in.Tried != "" && in.Status == http.StatusUnauthorized})
}
