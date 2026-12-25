package cli

import (
	"cmp"
	"context"
	"encoding/json"
	"hash/maphash"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/boracomet/gocker/internal/core"
)

const (
	maxTail     = 5000 // the panel sends no more
	maxSeen     = 500  // printed lines we recognise after a break
	maxGap      = 500  // lines an app may write during a break without any being lost
	maxHeld     = 4 << 20
	defaultTail = 300
)

func (s *session) logs(ctx context.Context, in input) error {
	tail := defaultTail
	if in.has("n") {
		n, err := strconv.Atoi(in.options["n"])
		if err != nil || n < 1 || n > maxTail {
			return misused("Write a number from 1 to %d after -n.", "-n seçeneğinden sonra 1 ile %d arasında bir sayı yazın.", maxTail)
		}
		tail = n
	}
	copyOf := 0
	if in.has("copy") {
		n, err := strconv.Atoi(in.options["copy"])
		if err != nil || n < 1 {
			return misused("Write a number from 1 after --copy.", "--copy seçeneğinden sonra 1 ya da daha büyük bir sayı yazın.")
		}
		copyOf = n
	}
	if in.has("trial") && (in.has("service") || in.has("copy") || in.has("on")) {
		return misused("--trial goes without --service, --copy and --on.", "--trial seçeneği --service, --copy ve --on ile birlikte kullanılmaz.")
	}
	app, err := s.findApp(ctx, in.words[0])
	if err != nil {
		return err
	}
	which, err := s.logPart(ctx, app, in, copyOf)
	if err != nil {
		return err
	}
	if app.CurrentID == "" {
		s.note(core.T("This app has not been live yet. We are waiting for its first lines.", "Bu uygulama henüz yayına girmedi. İlk satırlarını bekliyoruz."))
	} else if s.out.screen {
		s.note(core.T("Press Ctrl+C to stop.", "Durdurmak için Ctrl+C'ye basın."))
	}
	w := &logWatcher{base: appPath(app) + "/logs?" + which + "tail=", tail: tail, seed: maphash.MakeSeed(), patience: 3 * s.settle}
	w.print = s.logLine
	if in.has("json") {
		w.print = func(data []byte) { s.write(s.out, escapeUnsafe(string(data))) }
	}
	err = s.watch(ctx, w)
	if ctx.Err() != nil {
		return nil // Ctrl+C is how this command ends
	}
	return err
}

// logPart checks which lines somebody wants, because the panel shows the first copy when it does not know the one asked
// for. It returns what to add to the address, and says what else there is.
func (s *session) logPart(ctx context.Context, app appView, in input, copyOf int) (string, error) {
	q := url.Values{}
	if in.has("trial") {
		q.Set("version", "trial")
	}
	if app.Driver == core.DriverCompose {
		if in.has("service") {
			if err := s.hasService(ctx, app, in.options["service"]); err != nil {
				return "", err
			}
			q.Set("service", in.options["service"])
		} else {
			s.note(core.Tf("These are the lines of all services. One alone: gocker logs %s --service NAME", "Bunlar tüm servislerin satırları. Yalnızca biri için: gocker logs %s --service AD", word(app.Slug)))
		}
	} else if in.has("service") {
		return "", problem("one_container", "%s has no services, only an app with a compose file does. Leave out --service.", "%s uygulamasının servisi yok, servisler yalnızca compose dosyası olan uygulamalarda olur. --service yazmayın.", word(app.Name))
	}
	if in.has("on") {
		names := []string{}
		for _, m := range app.Machines {
			name := m.Name.In(s.locale)
			names = append(names, "  "+word(name))
			if want := in.options["on"]; q.Get("server") == "" && (fold(name) == fold(want) || m.ServerID != "" && m.ServerID == want) {
				q.Set("server", cmp.Or(m.ServerID, core.OnPanel))
			}
		}
		if len(names) == 0 {
			return "", problem("one_machine", "%s runs on one machine only. Leave out --on.", "%s yalnızca bir makinede çalışıyor. --on yazmayın.", word(app.Name))
		}
		if q.Get("server") == "" {
			return "", problem("not_there", "%s does not run on %s. It runs on:\n%s", "%s şurada çalışmıyor: %s. Çalıştığı yerler:\n%s", word(app.Name), word(in.options["on"]), strings.Join(names, "\n"))
		}
	}
	if copyOf > max(app.Copies, 1) {
		return "", problem("no_copy", "%s has fewer copies. The last one is number %d.", "%s uygulamasının bu kadar kopyası yok. Sonuncusunun numarası %d.", word(app.Name), max(app.Copies, 1))
	}
	if copyOf > 0 {
		q.Set("copy", strconv.Itoa(copyOf))
	}
	if app.Copies > 1 && !in.has("trial") {
		s.note(core.Tf("This is copy %d of %d. Another one: --copy 2", "Bu, %d. kopya; toplam %d kopya var. Başkası için: --copy 2", max(copyOf, 1), app.Copies))
	}
	if len(app.Machines) > 1 && !in.has("on") && !in.has("trial") {
		s.note(core.T("The app runs on several machines. The lines of another one: --on SERVER", "Uygulama birkaç makinede çalışıyor. Bir başkasının satırları için: --on SUNUCU"))
	}
	if len(q) == 0 {
		return "", nil
	}
	return q.Encode() + "&", nil
}

func (s *session) hasService(ctx context.Context, app appView, name string) error {
	var list struct {
		Items []struct {
			Service string `json:"service"`
		} `json:"items"`
	}
	if _, err := s.panel.get(ctx, appPath(app)+"/services", &list); err != nil {
		return err
	}
	names := make([]string, len(list.Items))
	for i, x := range list.Items {
		if x.Service == name {
			return nil
		}
		names[i] = "  " + word(x.Service)
	}
	return problem("no_service", "%s has no service called %s. There are:\n%s", "%s uygulamasının %s adında bir servisi yok. Olanlar:\n%s", word(app.Name), word(name), strings.Join(names, "\n"))
}

// logWatcher prints an app's log without repeating lines after a break. The panel's lines have no number or time,
// so after a break the watcher asks for a few more lines than it knows and looks where the known ones end.
type logWatcher struct {
	base  string
	tail  int
	print func(data []byte)

	seed    maphash.Seed
	seen    []uint64 // the newest printed lines
	printed int

	want      int // earlier lines asked for in this connection; 0 = every line is new
	patience  time.Duration
	since     time.Time // when the first held line came
	held      [][]byte
	heldSums  []uint64
	heldBytes int
}

func (w *logWatcher) path() string {
	w.drop()
	ask := w.tail
	if w.want = 0; len(w.seen) > 0 {
		w.want = len(w.seen) + maxGap
		ask = w.want
	}
	return w.base + strconv.Itoa(ask)
}

func (w *logWatcher) event(e event) (news, done bool) {
	if e.name != "log" || !json.Valid(e.data) {
		return false, false
	}
	sum := maphash.Bytes(w.seed, e.data)
	if w.want == 0 {
		w.show(e.data, sum)
		return true, false
	}
	if len(w.held) == 0 {
		w.since = time.Now()
	}
	w.held, w.heldSums, w.heldBytes = append(w.held, e.data), append(w.heldSums, sum), w.heldBytes+len(e.data)
	// The earlier lines come all at once. An app that writes all the time never leaves a pause after them.
	if len(w.held) >= w.want || w.heldBytes >= maxHeld || time.Since(w.since) >= w.patience {
		return w.release(), false
	}
	return false, false
}

func (w *logWatcher) pause(broken bool) {
	if broken { // they come again
		w.drop()
	} else if len(w.held) > 0 {
		w.release()
	}
}

func (w *logWatcher) show(data []byte, sum uint64) {
	w.print(data)
	w.printed++
	if len(w.seen) == maxSeen {
		w.seen = slices.Delete(w.seen, 0, 1)
	}
	w.seen = append(w.seen, sum)
}

// release prints what is new among the held lines and reports whether there was anything.
func (w *logWatcher) release() bool {
	held, sums, from := w.held, w.heldSums, w.known()
	w.drop()
	w.want = 0
	for i := from; i < len(held); i++ {
		w.show(held[i], sums[i])
	}
	return from < len(held)
}

func (w *logWatcher) drop() { w.held, w.heldSums, w.heldBytes = nil, nil, 0 }

// known is how many of the held lines were printed before the break.
func (w *logWatcher) known() int {
	held, n := w.heldSums, len(w.seen)
	if w.printed < w.tail && len(held) >= n && slices.Equal(held[:n], w.seen) {
		return n // the app had written less than we asked for, so both start with its very first line
	}
	// Otherwise the known lines may end anywhere. The last place wins: repeating lines is worse than leaving out
	// some that look exactly like the ones above them.
	for end := len(held); end > 0; end-- {
		k := min(end, n)
		if k < n && len(held) < w.want {
			break // the whole log is here and does not hold what we printed: a new version of the app
		}
		if slices.Equal(held[end-k:end], w.seen[n-k:]) {
			return end
		}
	}
	return 0
}
