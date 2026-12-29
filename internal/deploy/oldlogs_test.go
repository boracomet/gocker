package deploy

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/boracomet/gocker/internal/core"
)

var noon = time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)

// stamped is output with one line per minute after noon.
func stamped(from int, lines ...string) string {
	var b strings.Builder
	for i, l := range lines {
		b.WriteString(noon.Add(time.Duration(from+i)*time.Minute).Format(time.RFC3339Nano) + " " + l + "\n")
	}
	return b.String()
}

func (b *bench) wrote(id, text string) {
	b.drv.with(func() {
		if b.drv.wrote == nil {
			b.drv.wrote = map[string]string{}
		}
		b.drv.wrote[id] = text
	})
}

// gone waits until instances are removed.
func (b *bench) gone(ids ...string) {
	b.t.Helper()
	b.until("the removal", func() bool {
		return !slices.ContainsFunc(b.drv.ids(), func(id string) bool { return slices.Contains(ids, id) })
	})
}

// search returns what the panel finds as "version line".
func (w *web) search(appID, query string) (lines []string, more, missing bool) {
	w.t.Helper()
	status, code, got := w.call("viewer", "GET", "/apps/"+appID+"/logs/search?"+query, "")
	if status != http.StatusOK {
		w.t.Fatalf("%d %s", status, code)
	}
	for _, x := range got["items"].([]any) {
		l := x.(map[string]any)
		lines = append(lines, fmt.Sprintf("%v %v", l["version"], l["line"]))
	}
	return lines, got["more"].(bool), got["missing"].(bool)
}

func same(t *testing.T, got []string, want ...string) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestOutputOutlivesItsVersion(t *testing.T) {
	w := newWeb(t)
	app := w.addApp(nil, []core.EnvVar{{Key: "TOKEN", Value: "hunter2-hunter2", Secret: true}}, nil)
	first := w.live(app.ID)
	prefix := "ERROR with " + strings.Repeat("x", maxLine-len(noon.Format(time.RFC3339Nano))-1-6-len("ERROR with "))
	w.wrote(first.InstanceID, stamped(0, "started", prefix+"hunter2-hunter2", "bye"))
	// The secret is another one when the old version goes.
	w.must(w.st.SetEnv(bg, app.ID, []core.EnvVar{{Key: "TOKEN", Value: "second-secret", Secret: true}}))
	second := w.live(app.ID)
	w.gone(first.InstanceID)
	w.wrote(second.InstanceID, stamped(10, "started", "error with second-secret"))

	lines, more, missing := w.search(app.ID, "")
	same(t, lines, "1 started", "1 "+prefix+maskText, "1 bye", "2 started", "2 error with "+maskText)
	if more || missing {
		t.Errorf("more %v, missing %v", more, missing)
	}
	lines, _, _ = w.search(app.ID, "q=error")
	same(t, lines, "1 "+prefix+maskText, "2 error with "+maskText)
	ms := func(minutes int) int64 { return noon.Add(time.Duration(minutes) * time.Minute).UnixMilli() }
	lines, _, _ = w.search(app.ID, fmt.Sprintf("from=%d&to=%d", ms(2), ms(10)))
	same(t, lines, "1 bye", "2 started")
	lines, more, _ = w.search(app.ID, "limit=2")
	if same(t, lines, "2 started", "2 error with "+maskText); !more {
		t.Error("nobody hears of the older lines")
	}
	for _, q := range []string{"from=yesterday", "from=5&to=4", "limit=0"} {
		if status, _, _ := w.call("viewer", "GET", "/apps/"+app.ID+"/logs/search?"+q, ""); status != 400 {
			t.Errorf("%s: %d", q, status)
		}
	}
	if status, _, _ := w.call("nobody", "GET", "/apps/"+app.ID+"/logs/search", ""); status != 404 {
		t.Errorf("a stranger got %d", status)
	}

	// The engine is away: the files are still there, and people hear that something is missing.
	w.drv.with(func() { w.drv.down = true })
	if lines, _, missing = w.search(app.ID, "q=bye"); !missing {
		t.Error("nobody hears that the live version was not read")
	}
	same(t, lines, "1 bye")
	w.drv.with(func() { w.drv.down = false })

	kept := w.oldOutputs(app.ID)
	if len(kept) != 1 {
		t.Fatalf("got %d retained files, want one", len(kept))
	}
	var saved []string
	w.must(w.readKept(app.ID, kept[0], nil, func(line outLine) {
		saved = append(saved, line.text)
	}))
	same(t, saved, "started", prefix+maskText, "bye")

	dir := w.outputDir(app.ID)
	if _, err := os.Stat(dir); err != nil {
		t.Fatal(err)
	}
	w.must(w.Delete(bg, app, false))
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Errorf("the output of a deleted app: %v", err)
	}
	if past, err := w.pastSecrets(bg, app.ID); err != nil || len(past) != 0 {
		t.Errorf("secrets of a deleted app: %d, %v", len(past), err)
	}
}

// TestRemovalDoesNotWaitForOutput: a log that cannot be read is no reason to leave an old version running.
// What becomes a secret later is hidden in older output too.
func TestLateSecretInKeptOutput(t *testing.T) {
	w := newWeb(t)
	app := w.addApp(nil, []core.EnvVar{{Key: "TOKEN", Value: "hunter2-hunter2"}}, nil)
	first := w.live(app.ID)
	w.wrote(first.InstanceID, stamped(0, "with hunter2-hunter2"))
	w.live(app.ID)
	w.gone(first.InstanceID)
	w.must(w.st.SetEnv(bg, app.ID, []core.EnvVar{{Key: "TOKEN", Value: "hunter2-hunter2", Secret: true}}))
	lines, _, _ := w.search(app.ID, "q=with")
	same(t, lines, "1 with "+maskText)
}

func TestRemovalDoesNotWaitForOutput(t *testing.T) {
	b := newBench(t)
	app := b.addApp(nil, nil, nil)
	first := b.live(app.ID)
	b.must(os.MkdirAll(b.o.DataDir+"/logs", 0o700))
	b.must(os.WriteFile(b.o.DataDir+"/logs/apps", nil, 0o600)) // no folder can be made here
	b.wrote(first.InstanceID, stamped(0, "one"))
	b.live(app.ID)
	b.gone(first.InstanceID)
}

func TestOutputOfAFailedVersion(t *testing.T) {
	w := newWeb(t)
	app := w.addApp(nil, nil, nil)
	w.live(app.ID)
	w.drv.with(func() {
		w.drv.wrote = map[string]string{"i2": stamped(5, "no database")}
		w.drv.behave = func(_ core.InstanceSpec, i *core.Instance) error { i.Addr = w.bad; return nil }
	})
	if d := w.wait(w.deploy(app.ID).ID); d.Status != core.DeployFailed {
		t.Fatal(d.Status)
	}
	w.gone("i2")
	lines, _, _ := w.search(app.ID, "")
	same(t, lines, "2 no database")
}

func TestOutputStaysSmall(t *testing.T) {
	b := newBench(t)
	app := b.addApp(nil, nil, nil)
	noise := make([]byte, 4000) // cannot be compressed much
	big := func(day int) string {
		var s strings.Builder
		for i := range 400 { // 3.2 MB
			_, _ = rand.Read(noise)
			fmt.Fprintf(&s, "%s %d %s\n", noon.AddDate(0, 0, day).Add(time.Duration(i)*time.Second).Format(time.RFC3339Nano), i, hex.EncodeToString(noise))
		}
		return s.String()
	}
	for day := range 7 {
		b.must(b.saveOutput(bg, app, fmt.Sprintf("dep_%d", day), fmt.Sprintf("i%d", day), strings.NewReader(big(day))))
	}
	all := b.oldOutputs(app.ID)
	size := int64(0)
	for _, o := range all {
		size += o.size
	}
	if size > keepRoom || size < keepRoom/2 || all[len(all)-1].deployment != "dep_6" || all[0].deployment == "dep_0" {
		t.Fatalf("%d bytes in %+v", size, all)
	}
	var lines []string
	b.must(b.readKept(app.ID, all[len(all)-1], nil, func(l outLine) { lines = append(lines, l.text) }))
	if n := len(lines); n < 200 || n > 270 || !strings.HasPrefix(lines[n-1], "399 ") || len(lines[0]) != len(lines[n-1]) {
		t.Errorf("%d lines, the last begins with %.5s", n, lines[n-1])
	}
	if left, _ := os.ReadDir(b.outputDir(app.ID)); len(left) != len(all) {
		t.Errorf("%d files, %d of them known", len(left), len(all))
	}

	// The same instance once more, because it could not be removed the first time.
	b.must(b.saveOutput(bg, app, "dep_6", "i6", strings.NewReader(big(8))))
	if again := b.oldOutputs(app.ID); slices.ContainsFunc(again[:len(again)-1], func(o oldOutput) bool { return o.deployment == "dep_6" }) {
		t.Errorf("twice: %+v", again)
	}
}

// TestComposeOutput: containers that did not change go on with the new version, and nothing they wrote is found twice.
func TestComposeOutput(t *testing.T) {
	w := newWeb(t)
	app := w.addShop(nil)
	w.live(app.ID)
	w.wrote(app.ID, stamped(0, "web | one", "db  | ready"))
	w.live(app.ID)
	w.wrote(app.ID, stamped(1, "db  | ready", "web | two"))
	lines, _, _ := w.search(app.ID, "")
	same(t, lines, "1 web | one", "1 db  | ready", "2 web | two")
	w.live(app.ID)
	lines, _, _ = w.search(app.ID, "")
	same(t, lines, "1 web | one", "1 db  | ready", "2 web | two")
}

type earlierDriver struct {
	*fakeDriver
	logs map[string]string
}

func (d earlierDriver) EarlierLogs(_ context.Context, take func(id, appID, deploymentID string, log io.Reader)) {
	for of, text := range d.logs {
		p := strings.Split(of, " ")
		take(p[0], p[1], p[2], strings.NewReader(text))
	}
}

// TestOutputFromBeforeTheRestart: apps without a container end together with Gocker.
func TestOutputFromBeforeTheRestart(t *testing.T) {
	w := newWeb(t)
	app := w.addApp(func(a *core.App) { a.Driver = core.DriverProcess }, nil, nil)
	d := w.live(app.ID)
	w.drv.with(func() { delete(w.drv.inst, d.InstanceID) })
	of := " " + app.ID + " " + d.ID
	w.o.Drivers.Set(core.DriverProcess, earlierDriver{w.drv, map[string]string{d.InstanceID + of: stamped(0, "before"),
		"prc_copy" + of: stamped(1, "its copy"), "prc_x app_gone dep_gone": stamped(0, "x")}})
	w.keepEarlier()
	lines, _, _ := w.search(app.ID, "")
	same(t, lines, "1 before", "1 its copy")
	if _, err := os.Stat(w.outputDir("app_gone")); !os.IsNotExist(err) {
		t.Errorf("output of an app nobody knows: %v", err)
	}
}

// TestSearchAnswerStaysSmall: long lines could fill the memory of a small machine.
func TestSearchAnswerStaysSmall(t *testing.T) {
	q := &logSearch{limit: 5000}
	long := strings.Repeat("x", maxLine)
	for i := range 3000 {
		q.add(1, outLine{noon.Add(time.Duration(i) * time.Second), long})
		if q.size > 2*foundText {
			t.Fatalf("%d bytes at once", q.size)
		}
	}
	q.cut()
	if n := len(q.hits); n != foundText/maxLine || !q.more || q.hits[n-1].At != noon.Add(2999*time.Second).UnixMilli() {
		t.Errorf("%d lines, more %v", n, q.more)
	}
}

// TestSmallOutputsStayFew: a file takes a whole block of the disk, however little is in it.
func TestSmallOutputsStayFew(t *testing.T) {
	b := newBench(t)
	app := b.addApp(nil, nil, nil)
	dir := b.outputDir(app.ID)
	b.must(os.MkdirAll(dir, 0o700))
	for i := range keepRoom/diskBlock + 50 {
		b.must(os.WriteFile(fmt.Sprintf("%s/%016d.dep_1.%x.gz", dir, i, i), []byte("x"), 0o600))
	}
	b.must(os.WriteFile(dir+"/new-1", nil, 0o600)) // Gocker ended while it wrote this one
	b.tidyOutput()
	b.must(b.saveOutput(bg, app, "dep_2", "i2", strings.NewReader(stamped(0, "last"))))
	left, err := os.ReadDir(dir)
	if b.must(err); len(left) != keepRoom/diskBlock || !strings.Contains(left[len(left)-1].Name(), "dep_2") {
		t.Errorf("%d files, the last is %s", len(left), left[len(left)-1].Name())
	}
}

// TestOutputOfAnAppDeletedMeanwhile: an old version can still be on its way out when its app is deleted.
func TestOutputOfAnAppDeletedMeanwhile(t *testing.T) {
	b := newBench(t)
	app := b.addApp(nil, nil, nil)
	b.must(b.saveOutput(bg, app, "dep_1", "i1", &onRead{strings.NewReader(stamped(0, "one")), func() { b.must(b.Delete(bg, app, false)) }}))
	if _, err := os.Stat(b.outputDir(app.ID)); !os.IsNotExist(err) {
		t.Errorf("the output of a deleted app: %v", err)
	}
}

// onRead calls first before the first byte is read.
type onRead struct {
	io.Reader
	first func()
}

func (r *onRead) Read(p []byte) (int, error) {
	if r.first != nil {
		r.first()
		r.first = nil
	}
	return r.Reader.Read(p)
}

// TestFollowTheTrial: what the version on trial writes is sent on too, from its beginning.
func TestFollowTheTrial(t *testing.T) {
	b := newBench(t)
	b.tm.logLook = 5 * time.Millisecond
	app := b.addGitApp("one")
	b.live(app.ID)
	ctx, cancel := context.WithCancel(t.Context())
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		b.Follow(ctx, app.ID, func(string, string) {})
	}()
	b.until("the live version is read", func() bool {
		b.drv.mu.Lock()
		defer b.drv.mu.Unlock()
		return b.drv.read != ""
	})
	second, _ := b.try(app.ID)
	b.until("the version on trial is read", func() bool {
		b.drv.mu.Lock()
		defer b.drv.mu.Unlock()
		return b.drv.whole[second.InstanceID]
	})
	cancel()
	<-ended
}

// TestFollowTriesAgainFromTheStart: a new version whose log cannot be read at once loses no line.
func TestFollowTriesAgainFromTheStart(t *testing.T) {
	b := newBench(t)
	b.tm.logLook = 5 * time.Millisecond
	app := b.addApp(nil, nil, nil)
	b.live(app.ID)
	b.o.Drivers.Set(core.DriverDocker, &flakyLogs{fakeDriver: b.drv})
	ctx, cancel := context.WithCancel(t.Context())
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		b.Follow(ctx, app.ID, func(string, string) {})
	}()
	b.until("the live version is read", func() bool {
		b.drv.mu.Lock()
		defer b.drv.mu.Unlock()
		return b.drv.read != ""
	})
	d := b.live(app.ID)
	b.until("the second try", func() bool {
		b.drv.mu.Lock()
		defer b.drv.mu.Unlock()
		return b.drv.whole[d.InstanceID]
	})
	cancel()
	<-ended
}

// flakyLogs cannot follow a log from its beginning the first time.
type flakyLogs struct {
	*fakeDriver
	failed bool
}

func (f *flakyLogs) Logs(ctx context.Context, id string, o core.LogOptions) (io.ReadCloser, error) {
	f.mu.Lock()
	fail := o.Follow && o.Tail == fromStart && !f.failed
	f.failed = f.failed || fail
	f.mu.Unlock()
	if fail {
		return nil, errors.New("not now")
	}
	return f.fakeDriver.Logs(ctx, id, o)
}
