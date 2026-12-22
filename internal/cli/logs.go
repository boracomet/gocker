package cli

import (
	"context"
	"encoding/json"
	"hash/maphash"
	"slices"
	"strconv"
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
	app, err := s.findApp(ctx, in.words[0])
	if err != nil {
		return err
	}
	if app.CurrentID == "" {
		s.note(core.T("This app has not been live yet. We are waiting for its first lines.", "Bu uygulama henüz yayına girmedi. İlk satırlarını bekliyoruz."))
	} else if s.out.screen {
		s.note(core.T("Press Ctrl+C to stop.", "Durdurmak için Ctrl+C'ye basın."))
	}
	w := &logWatcher{base: appPath(app) + "/logs?tail=", tail: tail, seed: maphash.MakeSeed(), patience: 3 * s.settle}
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
