package backup

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"html/template"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/httpx"
	"github.com/boracomet/gocker/internal/lang"
)

// This is the side of the standby. Gocker does nothing there but listen: it keeps the last copy of the panel, and when
// that gives no sign of life for as long as people chose, it makes sure that the silence is not its own fault and
// becomes the panel.

const (
	watchFolder = ".standby" // in the data folder
	watchState  = "state.json"
	watchCopy   = "manifest.json" // of the last complete copy
	watchMark   = "mark"
	watchFiles  = "files" // by the SHA-256 of their content
	watchNow    = "now"   // somebody wants it to take over at once

	tooOld = 24 * time.Hour // a panel that was silent for longer when this one starts is a matter for people
)

// publicDoors are asked whether this machine is online when the panel has no other server. A connection is opened and
// closed, nothing is said.
var publicDoors = []string{"1.1.1.1:443", "8.8.8.8:443", "9.9.9.9:443"}

// kept is what a standby writes down.
type kept struct {
	news
	Since int64 `json:"since"`
	Heard int64 `json:"heard"` // roughly
}

func watchPath(dataDir string, name ...string) string {
	return filepath.Join(append([]string{dataDir, watchFolder}, name...)...)
}

// StandsBy tells that the Gocker of a data folder waits for a panel on another machine to fail.
func StandsBy(dataDir string) bool { return exists(watchPath(dataDir, watchState)) }

func beginWatch(dataDir string, n news) error {
	if err := errors.Join(os.RemoveAll(watchPath(dataDir)), os.MkdirAll(watchPath(dataDir, watchFiles), 0o700)); err != nil {
		return err
	}
	return writeWatch(dataDir, kept{news: n, Since: core.Now(), Heard: core.Now()})
}

func writeWatch(dataDir string, k kept) error { return writeJSON(watchPath(dataDir, watchState), k) }

// writeJSON replaces a file in one step.
func writeJSON(name string, v any) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return replaceFile(name, raw)
}

// TakeOverNow asks the Gocker of a data folder to become the panel. It returns false when it does not stand by.
func TakeOverNow(dataDir string) (bool, error) {
	if !StandsBy(dataDir) {
		return false, nil
	}
	if !exists(watchPath(dataDir, watchCopy)) {
		return true, errNoCopy
	}
	return true, os.WriteFile(watchPath(dataDir, watchNow), nil, 0o600)
}

var errNoCopy = core.Conflict("no_copy", core.T("There is no copy of the panel here yet.", "Burada henüz panelin bir kopyası yok."))

// Watch is a Gocker that stands by.
type Watch struct {
	s      *Service
	source string // the database that the panel will use here
	keys   []string

	tick  time.Duration
	pause time.Duration // between two questions whether the panel really is away, and after a failure
	dial  func(ctx context.Context, addr string, answer bool) error

	mu      sync.Mutex
	k       kept
	heard   bool          // from the panel, since this program runs
	silent  time.Duration // counted while this program runs, so a machine that slept does not take that for silence
	why     core.Text     // it does not take over although it is time
	written int64
	taking  bool
	taken   bool
	stuck   core.Text     // why it cannot follow the version of the panel
	over    chan struct{} // closed when it is not needed any more

	copying sync.Mutex

	calm time.Time // until then the panel is not asked again; it must not look like an attack
}

// OpenWatch reads what a standby wrote down.
func OpenWatch(dataDir, source, version string) (*Watch, error) {
	w := &Watch{s: New(Options{DataDir: dataDir, Version: version}), source: source, keys: ownKeys(), tick: 2 * time.Second, pause: 20 * time.Second, over: make(chan struct{}), dial: knock}
	w.s.folder = dataDir // there is none for backups yet, and the room on the disk is looked up there
	k, err := readWatch(dataDir)
	w.k = k
	return w, err
}

func readWatch(dataDir string) (kept, error) {
	var k kept
	raw, err := os.ReadFile(watchPath(dataDir, watchState))
	if err == nil {
		err = json.Unmarshal(raw, &k)
	}
	return k, err
}

// Run waits until this Gocker becomes the panel, or is let go. Then the caller starts anew.
func (w *Watch) Run(ctx context.Context) error {
	dir := w.s.o.DataDir
	last := time.Now()
	for {
		t := time.NewTimer(w.tick)
		select {
		case <-ctx.Done():
			t.Stop()
			return nil
		case <-w.over:
			t.Stop()
			return os.RemoveAll(watchPath(dir))
		case <-t.C:
		}
		now := time.Now()
		w.mu.Lock()
		w.silent += min(now.Sub(last), 3*w.tick)
		w.mu.Unlock()
		last = now
		byHand := exists(watchPath(dir, watchNow))
		if !byHand && (now.Before(w.calm) || !w.due(ctx)) {
			continue
		}
		w.mu.Lock()
		from := w.k.From
		w.mu.Unlock()
		slog.Warn("this machine takes over as the panel", "from", from, "by_hand", byHand)
		err := w.takeOver(ctx)
		if err == nil {
			return nil
		}
		slog.Error("the standby could not take over", "err", err)
		_ = os.Remove(watchPath(dir, watchNow))
		w.say(messageOf(err))
		if !sleep(ctx, w.pause) {
			return nil
		}
	}
}

func (w *Watch) say(why core.Text) { w.mu.Lock(); defer w.mu.Unlock(); w.why = why }

// due tells whether the panel is really gone.
func (w *Watch) due(ctx context.Context) bool {
	w.mu.Lock()
	k, silent := w.k, w.silent
	w.mu.Unlock()
	if k.After == 0 || silent < time.Duration(k.After)*time.Minute {
		return false
	}
	defer func() { w.calm = time.Now().Add(3 * w.pause) }()
	switch {
	case !exists(watchPath(w.s.o.DataDir, watchCopy)):
		w.say(errNoCopy.Message)
		return false
	case time.Since(time.UnixMilli(k.Heard))-silent > tooOld:
		w.say(core.T("The panel was silent for more than a day before this machine started, so it does not take over by itself.",
			"Panel, bu makine açılmadan önce bir günden uzun süre sessizdi, bu yüzden kendiliğinden devralmıyor."))
		return false
	}
	for i := range 3 { // one lost packet is no reason
		if i > 0 && !sleep(ctx, w.pause/2) {
			return false
		}
		if w.anyOf(ctx, k.Signs, true) {
			w.say(core.T("The panel does not write any more, but its machine still answers its visitors. So this one waits.",
				"Panel artık yazmıyor ama makinesi ziyaretçilere hâlâ yanıt veriyor. Bu yüzden bu makine bekliyor."))
			return false
		}
	}
	if !w.anyOf(ctx, append(slices.Clone(k.Others), publicDoors...), false) {
		w.say(core.T("This machine itself seems to be offline, so it waits.", "Bu makinenin kendisi çevrimdışı görünüyor, bu yüzden bekliyor."))
		return false
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.silent < silent || ctx.Err() != nil { // it wrote meanwhile
		return false
	}
	w.taking = true
	return true
}

// knock tells whether a machine lets us in at addr and, with answer, whether somebody is at home there: the system of a
// machine still opens the door when every program on it is frozen, but then nobody says a word.
func knock(ctx context.Context, addr string, answer bool) error {
	conn, err := (&net.Dialer{Timeout: 5 * time.Second}).DialContext(ctx, "tcp", addr)
	if err != nil {
		return err
	}
	defer conn.Close()
	if !answer {
		return nil
	}
	defer context.AfterFunc(ctx, func() { _ = conn.Close() })()
	for i, wait := range []time.Duration{3 * time.Second, 10 * time.Second} { // SSH speaks first, a web server is asked
		_ = conn.SetDeadline(time.Now().Add(wait))
		if i > 0 {
			_, _ = io.WriteString(conn, "HEAD / HTTP/1.0\r\n\r\n")
		}
		if _, err = conn.Read(make([]byte, 1)); !errors.Is(err, os.ErrDeadlineExceeded) {
			return ctx.Err() // a word, or the door shut in our face: both take somebody
		}
	}
	return err
}

func (w *Watch) anyOf(ctx context.Context, addrs []string, answer bool) bool {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	found := make(chan bool, len(addrs))
	for _, a := range addrs {
		go func() { found <- w.dial(ctx, a, answer) == nil }()
	}
	for range addrs {
		if <-found {
			return true
		}
	}
	return false
}

// takeOver puts the copy in place of the empty panel of this machine.
func (w *Watch) takeOver(ctx context.Context) (err error) {
	w.mu.Lock()
	w.taking = true
	w.mu.Unlock()
	w.copying.Lock() // no new copy meanwhile
	defer w.copying.Unlock()
	defer func() {
		w.mu.Lock()
		defer w.mu.Unlock()
		w.taking, w.taken = err == nil, err == nil
	}()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	dir := w.s.o.DataDir
	raw, err := os.ReadFile(watchPath(dir, watchCopy))
	if errors.Is(err, fs.ErrNotExist) {
		return errNoCopy
	} else if err != nil {
		return err
	}
	var m manifest
	if err := json.Unmarshal(raw, &m); err != nil {
		return err
	}
	if err := m.check(kindMove); err != nil {
		return err
	}
	to := w.s.arrivalPath(arrivalNew)
	if err := errors.Join(os.RemoveAll(filepath.Dir(to)), os.MkdirAll(to, 0o700)); err != nil {
		return err
	}
	for _, f := range m.Files {
		name := filepath.Join(to, filepath.FromSlash(f.Name)) // follows one of the patterns that check allows
		if err := os.MkdirAll(filepath.Dir(name), 0o700); err != nil {
			return err
		}
		if err := linkOrCopy(watchPath(dir, watchFiles, f.SHA256), name); err != nil {
			return err
		}
	}
	if err := os.WriteFile(w.s.arrivalPath(arrivalReady), raw, 0o600); err != nil {
		return err
	}
	return landWith(ctx, dir, w.source, w.keys)
}

func linkOrCopy(from, to string) error {
	if os.Link(from, to) == nil {
		return nil
	}
	in, err := os.Open(from)
	if err != nil {
		return err
	}
	defer in.Close()
	return createFile(to, func(out io.Writer) error { _, err := io.Copy(out, in); return err })
}

// Panel is the version of the panel, or "" while that is silent: then this Gocker has more important things to do than
// to follow it. Stuck remembers why it cannot.
func (w *Watch) Panel() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.heard || w.silent > time.Minute {
		return ""
	}
	return w.k.Runs
}

func (w *Watch) Stuck(err error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.stuck = (core.Text{}); err != nil {
		w.stuck = messageOf(err)
	}
}

// Still does something while no copy arrives and nobody takes over. When that has begun already it does nothing.
func (w *Watch) Still(do func() error) error {
	w.copying.Lock()
	defer w.copying.Unlock()
	w.mu.Lock()
	taking := w.taking
	w.mu.Unlock()
	if taking {
		return errTaking
	}
	return do()
}

// Handler answers the panel, and people who open the address of this one.
func (w *Watch) Handler() http.Handler {
	e := gin.New()
	e.GET("/healthz", func(c *gin.Context) { c.String(http.StatusOK, "ok") })
	g := e.Group("/api/v1/standby")
	g.POST("/news", w.hear)
	g.POST("/copy", w.offered)
	g.PUT("/file/:sum", w.receive)
	g.POST("/end", w.end)
	e.NoRoute(w.page)
	return e
}

var errOtherPanel = core.Conflict("stands_by", core.T(
	"Gocker on that server already stands by for a panel. To begin anew, delete the folder .standby in its data folder and start it again.",
	"O sunucudaki Gocker zaten bir panelin yedeği. Baştan başlamak için veri klasöründeki .standby klasörünü silip yeniden başlatın."))

// errTaking is not errReplaced: should this fail, the old panel must not have gone to rest for nothing.
var errTaking = core.Unavailable("taking_over", core.T("The standby is taking over at this moment.", "Yedek panel şu anda devralıyor."))

func (w *Watch) knows(c *gin.Context, secret string) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	switch {
	case hashOf(secret) != hashOf(w.k.Secret):
		httpx.Fail(c, errOtherPanel)
	case w.taken:
		httpx.Fail(c, errReplaced)
	case w.taking:
		httpx.Fail(c, errTaking)
	default:
		w.silent, w.why = 0, core.Text{}
		return true
	}
	return false
}

func (w *Watch) hear(c *gin.Context) {
	var in news
	if !read(c, &in) || !w.knows(c, in.Secret) {
		return
	}
	now := core.Now()
	w.mu.Lock()
	same := w.k.After == in.After && w.k.Runs == in.Runs && slices.Equal(w.k.Signs, in.Signs) && slices.Equal(w.k.Others, in.Others)
	w.k.news, w.k.Heard, w.heard = in, now, true
	k := w.k
	due := !same || now-w.written > (10*time.Minute).Milliseconds()
	if due {
		w.written = now
	}
	w.mu.Unlock()
	if due {
		logIf("news not written down", writeWatch(w.s.o.DataDir, k))
	}
	httpx.OK(c, w.has())
}

// has describes the copy that is here.
func (w *Watch) has() answer {
	w.mu.Lock()
	a := answer{Version: w.s.o.Version, Problem: w.stuck}
	w.mu.Unlock()
	var m manifest
	raw, err := os.ReadFile(watchPath(w.s.o.DataDir, watchCopy))
	if err == nil && json.Unmarshal(raw, &m) == nil {
		mark, _ := os.ReadFile(watchPath(w.s.o.DataDir, watchMark))
		a.Mark, a.At, a.Size = string(mark), timeOf(&m), int64(m.size())
	}
	return a
}

// offered takes the list of a new copy. It says which files are missing; when none is, the copy is tried out and takes
// the place of the one before.
func (w *Watch) offered(c *gin.Context) {
	var in struct {
		Secret   string   `json:"secret"`
		Mark     string   `json:"mark"`
		Manifest manifest `json:"manifest"`
	}
	if !read(c, &in) || !w.knows(c, in.Secret) {
		return
	}
	missing, err := w.accept(c.Request.Context(), in.Mark, &in.Manifest)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, gin.H{"missing": missing})
}

func (w *Watch) accept(ctx context.Context, mark string, m *manifest) (missing []string, err error) {
	missing = []string{}
	if err := m.check(kindMove); err != nil {
		return nil, err
	}
	w.copying.Lock()
	defer w.copying.Unlock()
	dir := w.s.o.DataDir
	keep := map[string]bool{}
	var size uint64
	for _, f := range m.Files {
		keep[f.SHA256] = true
		if st, err := os.Stat(watchPath(dir, watchFiles, f.SHA256)); err != nil || st.Size() != f.Size {
			missing = append(missing, f.SHA256)
			size += uint64(f.Size)
		}
	}
	if len(missing) > 0 {
		return missing, w.s.need(dir, size)
	}
	for _, f := range m.Files {
		if f.Name == panelName {
			if err := w.s.tryPanel(ctx, watchPath(dir, watchFiles, f.SHA256)); err != nil {
				return nil, err
			}
		}
	}
	if err := writeJSON(watchPath(dir, watchCopy), m); err != nil {
		return nil, err
	}
	logIf("mark not written down", os.WriteFile(watchPath(dir, watchMark), []byte(mark), 0o600))
	all, err := os.ReadDir(watchPath(dir, watchFiles))
	if err != nil {
		return nil, err
	}
	for _, f := range all {
		if !keep[f.Name()] {
			logIf("old file not removed", os.Remove(watchPath(dir, watchFiles, f.Name())))
		}
	}
	return missing, nil
}

// receive takes one file, which is the body of the request.
func (w *Watch) receive(c *gin.Context) {
	if !w.knows(c, c.GetHeader("X-Standby")) {
		return
	}
	sum := c.Param("sum")
	if raw, err := hex.DecodeString(sum); err != nil || len(raw) != 32 || hex.EncodeToString(raw) != sum {
		httpx.Fail(c, core.ErrNotFound)
		return
	}
	w.copying.Lock()
	defer w.copying.Unlock()
	body := &patient{c.Request.Body, http.NewResponseController(c.Writer), w.s.tm.silence}
	name := watchPath(w.s.o.DataDir, watchFiles, sum)
	part := name + ".part"
	err := createFile(part, func(out io.Writer) error {
		_, err := io.Copy(&roomWriter{s: w.s, w: out}, &living{body, w})
		return err
	})
	if err == nil {
		var v manifestFile
		if v, err = describe(c.Request.Context(), part); err == nil && v.SHA256 != sum {
			err = errDamaged
		}
	}
	if err == nil {
		err = os.Rename(part, name)
	}
	if err != nil {
		_ = os.Remove(part)
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, nil)
}

// living takes a file that is still arriving for a sign of life: on a slow line a large one takes longer than the
// silence that is allowed.
type living struct {
	r io.Reader
	w *Watch
}

func (l *living) Read(p []byte) (int, error) {
	n, err := l.r.Read(p)
	if n > 0 {
		l.w.mu.Lock()
		l.w.silent = 0
		l.w.mu.Unlock()
	}
	return n, err
}

func (w *Watch) end(c *gin.Context) {
	var in news
	if !read(c, &in) || !w.knows(c, in.Secret) {
		return
	}
	httpx.OK(c, nil)
	time.AfterFunc(w.s.tm.leave, func() { // the answer goes out first
		w.mu.Lock()
		defer w.mu.Unlock()
		select {
		case <-w.over:
		default:
			close(w.over)
		}
	})
}

var watchPage = template.Must(template.New("").Funcs(template.FuncMap{"rtl": lang.RTL}).Parse(`<!DOCTYPE html>
<html lang="{{.Lang}}"{{if rtl .Lang}} dir="rtl"{{end}}><meta charset="utf-8"><meta http-equiv="refresh" content="10"><meta name="viewport" content="width=device-width,initial-scale=1"><title>Gocker</title>
<style>:root{color-scheme:light dark}body{font:16px/1.6 system-ui,sans-serif;max-width:34rem;margin:15vh auto;padding:0 1.25rem}h1{font-size:1.5rem;line-height:1.3}code{font:.95em ui-monospace,monospace;overflow-wrap:anywhere}p.s{opacity:.75}</style>
<h1>{{.Title}}</h1><p>{{.Text}}</p><p>{{.State}}</p>{{with .Why}}<p>{{.}}</p>{{end}}<p class="s">{{.Now}} <code>gocker takeover</code></p></html>`))

func (w *Watch) page(c *gin.Context) {
	w.mu.Lock()
	k, silent, why := w.k, w.silent, w.why
	w.mu.Unlock()
	in := lang.Accept(c.Request.Header.Values("Accept-Language"))
	text := core.Tf("It takes over the panel of %s when that gives no sign of life for %d minutes.", "%s üzerindeki panel %d dakika yaşam işareti vermezse onun yerini alır.", k.From, k.After)
	if k.After == 0 {
		text = core.Tf("It holds a copy of the panel of %s and takes over when somebody says so.", "%s üzerindeki panelin kopyasını tutar ve biri istediğinde yerini alır.", k.From)
	}
	state := core.T("There is no copy of the panel here yet.", "Burada henüz panelin bir kopyası yok.")
	if a := w.has(); a.At > 0 {
		state = core.Tf("Last sign of life: %d seconds ago. Last copy: %s.", "Son yaşam işareti: %d saniye önce. Son kopya: %s.", int(silent.Seconds()), time.UnixMilli(a.At).Format("2006-01-02 15:04"))
	}
	h := c.Writer.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	h.Set("Vary", "Accept-Language")
	h.Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'")
	c.Status(http.StatusServiceUnavailable)
	_ = watchPage.Execute(c.Writer, map[string]string{
		"Lang": in, "Title": core.T("This Gocker stands by", "Bu Gocker yedekte bekliyor").In(in), "Text": text.In(in), "State": state.In(in), "Why": why.In(in),
		"Now": core.T("This command makes it take over now:", "Bu komut hemen devralmasını sağlar:").In(in),
	})
}
