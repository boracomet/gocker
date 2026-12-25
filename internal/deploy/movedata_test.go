package deploy

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/boracomet/gocker/internal/catalog"
	"github.com/boracomet/gocker/internal/compose"
	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/events"
	"github.com/boracomet/gocker/internal/movein"
)

// farTown is another machine on which the apps of the old panel run. It is only read.
type farTown struct {
	*fakeDriver
	mu    sync.Mutex
	near  []core.Neighbor
	dumps map[string]string // by container
	files map[string]string // by volume or folder: what the one file in it holds
	read  []string          // what was read, in order
	gate  chan struct{}     // when set, a dump and files wait here after their first bytes
	at    chan string       // and say so
	cut   bool              // the connection ends early and looks like a normal end
	tears bool              // reading files ends with an error
	torn  string            // the same for one volume
	gone  bool              // what the files were in is not there any more
	looks func()            // when set, runs while the list of containers is made
	sizes func()            // the same while somebody measures
}

func (f *farTown) Neighbors(context.Context) ([]core.Neighbor, error) {
	f.mu.Lock()
	near, looks := slices.Clone(f.near), f.looks
	f.mu.Unlock()
	if looks != nil {
		looks()
	}
	return near, nil
}
func (f *farTown) NeighborServices(context.Context) ([]core.NeighborService, error) { return nil, nil }
func (f *farTown) AskNeighbor(context.Context, string, io.Reader, ...string) (string, error) {
	return "", errors.New("not asked in this test")
}
func (f *farTown) ReadNeighborFile(context.Context, string, string) ([]byte, error) {
	return nil, errors.New("a folder")
}
func (f *farTown) SizeOfNeighbor(_ context.Context, m core.NeighborMount) (int64, error) {
	f.mu.Lock()
	sizes := f.sizes
	f.mu.Unlock()
	if sizes != nil {
		sizes()
	}
	if m.Name == "unknown" {
		return 0, errors.New("nobody knows")
	}
	return 1000, nil
}

func (f *farTown) set(fn func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fn()
}

// pause stops in the middle until the test goes on.
func (f *farTown) pause(ctx context.Context, what string) error {
	f.mu.Lock()
	gate, at := f.gate, f.at
	f.read = append(f.read, what)
	f.mu.Unlock()
	if gate == nil {
		return nil
	}
	at <- what
	select {
	case <-gate:
		return nil
	case <-ctx.Done():
		return context.Cause(ctx)
	}
}

func (f *farTown) ExecNeighbor(ctx context.Context, id string, s core.ExecSpec) (int, error) {
	if strings.Contains(s.Cmd[2], "SELECT datname FROM") {
		_, _ = io.WriteString(s.Stdout, "db\n")
		return 0, nil
	}
	env := given(s.Env)
	text := "roles of "
	if env["GOCKER_DB"] != "roles" {
		text = strings.Repeat("row\n", 20_000)
	}
	f.mu.Lock()
	text, cut := text+f.dumps[id], f.cut && env["GOCKER_DB"] != "roles"
	f.mu.Unlock()
	_, _ = io.WriteString(s.Stdout, text[:len(text)/2])
	if env["GOCKER_DB"] != "roles" {
		if err := f.pause(ctx, "dump "+id); err != nil {
			return 0, err
		}
	}
	if cut {
		return 0, nil
	}
	_, _ = io.WriteString(s.Stdout, text[len(text)/2:]+env["GOCKER_END"])
	return 0, nil
}

func (f *farTown) ReadNeighborData(ctx context.Context, parts []core.NeighborPart) (io.ReadCloser, error) {
	f.mu.Lock()
	gone := f.gone
	f.mu.Unlock()
	if gone {
		return nil, core.Conflict("data_missing", core.T("The data was not found on this machine.", "Bu makinede bulunamadı."))
	}
	var b bytes.Buffer
	w := tar.NewWriter(&b)
	what := "files"
	for _, p := range parts {
		from := p.From.Name + p.From.Source
		what += " " + from
		f.mu.Lock()
		body := f.files[from]
		f.mu.Unlock()
		_ = w.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: strings.TrimPrefix(p.Into+"/file", "/"), Mode: 0o644, Size: int64(len(body))})
		_, _ = io.WriteString(w, body)
	}
	_ = w.Close()
	pr, pw := io.Pipe()
	go func() {
		_, _ = pw.Write(b.Bytes()[:512])
		err := f.pause(ctx, what)
		f.mu.Lock()
		if err == nil && (f.tears || f.torn != "" && what == "files "+f.torn) {
			err = io.ErrUnexpectedEOF
		}
		f.mu.Unlock()
		if err == nil {
			_, err = pw.Write(b.Bytes()[512:])
		}
		pw.CloseWithError(err)
	}()
	return pr, nil
}

func given(env []string) map[string]string {
	out := map[string]string{}
	for _, v := range env {
		k, val, _ := strings.Cut(v, "=")
		out[k] = val
	}
	return out
}

// home is this machine: it runs databases and keeps storage in memory.
type home struct {
	*fakeDriver
	mu      sync.Mutex
	stored  map[string][]byte // by app/volume
	holds   map[string]string // by container/database
	refuses bool
	spoils  bool // what is read back is not what was written
}

func (h *home) WriteVolume(_ context.Context, app, name string, r io.Reader) error {
	raw, err := io.ReadAll(r)
	if err != nil {
		return core.Bad("file", "bad_archive", core.T("broken", "bozuk")).With(err)
	}
	h.with(func() { h.note("write %s", name) })
	h.mu.Lock()
	defer h.mu.Unlock()
	h.stored[app+"/"+name] = raw
	return nil
}

func (h *home) ReadVolume(_ context.Context, app, name string) (io.ReadCloser, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	raw := h.stored[app+"/"+name]
	if h.spoils {
		raw = bytes.ReplaceAll(raw, []byte("picture"), []byte("pixture"))
	}
	return io.NopCloser(bytes.NewReader(raw)), nil
}

func (h *home) Exec(_ context.Context, id string, s core.ExecSpec) (int, error) {
	if s.Stdin == nil {
		return 0, nil
	}
	raw, err := io.ReadAll(s.Stdin)
	if err != nil {
		return 0, err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.refuses {
		_, _ = io.WriteString(s.Stderr, "ERROR: secret row 42")
		return 1, nil
	}
	text, _ := base64.StdEncoding.DecodeString(strings.ReplaceAll(strings.TrimSuffix(string(raw), ".\n"), "\n", ""))
	h.holds[id+"/"+given(s.Env)["GOCKER_DB"]] = string(text)
	return 0, nil
}

func (h *home) file(app, volume string) string {
	h.mu.Lock()
	defer h.mu.Unlock()
	r, out := tar.NewReader(bytes.NewReader(h.stored[app+"/"+volume])), ""
	for x, err := r.Next(); err == nil; x, err = r.Next() {
		body, _ := io.ReadAll(r)
		out += x.Name + "=" + string(body) + " "
	}
	return strings.TrimSpace(out)
}

type farMove struct {
	*web
	far  *farTown
	here *home
	url  string
	apps map[string]string // by name in the old panel
}

// newFarMove is a panel that reaches the machine of a Dokploy.
func newFarMove(t *testing.T) *farMove {
	w := newWeb(t)
	w.o.Template = catalog.Get
	m := &farMove{web: w, far: &farTown{fakeDriver: newFakeDriver(""), dumps: map[string]string{"c-db": "first"}, files: map[string]string{"v": "picture", "cache": "hot", "/srv/conf": "a=1"}, at: make(chan string, 9)},
		here: &home{fakeDriver: w.drv, stored: map[string][]byte{}, holds: map[string]string{}}, url: oldPanel(t), apps: map[string]string{}}
	volume := func(name, path string) core.NeighborMount {
		return core.NeighborMount{Kind: core.MountVolume, Name: name, Path: path}
	}
	box := func(id, service, image string, mounts ...core.NeighborMount) core.Neighbor {
		return core.Neighbor{ID: id, Name: service + ".1.x", Service: service, Image: image, Running: true, Labels: map[string]string{}, Mounts: mounts}
	}
	m.far.near = []core.Neighbor{
		box("c-db", "shop-main-z9", "postgres:15", volume("pg", "/var/lib/postgresql/data")),
		box("c-web", "shop-web-x1", "nginx:1.29", volume("v", "/data")),
	}
	for _, name := range []string{core.DriverDocker, core.DriverCompose} {
		w.o.Drivers.Set(name, m.here)
	}
	w.o.Drivers.Set("docker@srv_old", m.far)
	return m
}

func (m *farMove) bring(ids ...string) map[string]map[string]any {
	m.t.Helper()
	list, _ := json.Marshal(ids)
	items := strings.NewReplacer(`["`, `[{"id":"`, `","`, `"},{"id":"`, `"]`, `"}]`).Replace(string(list))
	out := map[string]map[string]any{}
	for _, i := range m.ok("owner", "POST", "/movein/bring", `{"panel":"dokploy","url":"`+m.url+`","key":"the-key","items":`+items+`}`)["items"].([]any) {
		x := i.(map[string]any)
		if x["error"] != nil {
			m.t.Fatalf("%v", x)
		}
		out[x["name"].(string)], m.apps[x["name"].(string)] = x, x["appId"].(string)
	}
	return out
}

func (m *farMove) ask(names ...string) string {
	ids := []string{}
	for _, n := range names {
		ids = append(ids, m.apps[n])
	}
	raw, _ := json.Marshal(ids)
	return `{"items":` + string(raw) + `}`
}

func (m *farMove) state(name string) movedView {
	m.t.Helper()
	raw, _ := json.Marshal(m.ok("owner", "GET", "/movein/data", "")["items"])
	var all []movedView
	m.must(json.Unmarshal(raw, &all))
	n := slices.IndexFunc(all, func(v movedView) bool { return v.AppID == m.apps[name] })
	if n < 0 {
		m.t.Fatalf("%s is not in the list: %s", name, raw)
	}
	return all[n]
}

func (m *farMove) ends(name, status string) movedView {
	m.t.Helper()
	m.until("the end of copying "+name, func() bool { s := m.state(name).Status; return s != dataCopying && s != dataQueued })
	v := m.state(name)
	if v.Status != status {
		show, _ := json.Marshal(v)
		m.t.Fatalf("%s is %s and not %s: %s", name, v.Status, status, show)
	}
	return v
}

func said(t *core.Text) string {
	if t == nil {
		return ""
	}
	return t.EN
}

func (m *farMove) database() string {
	m.here.mu.Lock()
	defer m.here.mu.Unlock()
	for id, text := range m.here.holds {
		if strings.HasSuffix(id, "/db") {
			return strings.TrimLeft(text, "row\n")
		}
	}
	return ""
}

func TestDataComesFromAnotherMachine(t *testing.T) {
	m := newFarMove(t)
	near := map[string]any{}
	for _, i := range m.ok("owner", "POST", "/movein/look", `{"panel":"dokploy","url":"`+m.url+`","key":"the-key"}`)["items"].([]any) {
		x := i.(map[string]any)
		if near[x["name"].(string)] = x["near"]; x["near"] != nil {
			near[x["name"].(string)] = x["near"].(map[string]any)["id"].(string) + " " + map[bool]string{true: "copies"}[x["near"].(map[string]any)["copies"].(bool)]
		}
	}
	if near["main db"] != "srv_old copies" || near["web"] != "srv_old copies" || near["worker"] != nil || near["other"] != nil {
		t.Errorf("%v", near)
	}

	came := m.bring("a1", "a2", "d1")
	if raw, _ := json.Marshal(came); came["main db"]["copies"] != true || came["web"]["copies"] != true || came["worker"]["copies"] != false || strings.Contains(string(raw), "Its data stays") || len(came["main db"]["steps"].([]any)) == 0 {
		t.Fatalf("%s", raw)
	}
	if v := m.state("web"); v.Status != dataWaiting || v.Asks || v.Server.EN != "srv_old" || len(v.Pieces) != 1 || v.Pieces[0].From[0] != "v" || v.Pieces[0].To != "data" || v.Pieces[0].Size != nil {
		t.Errorf("%+v", v)
	}
	m.ok("owner", "POST", "/movein/data/look", m.ask("web", "main db"))
	if v := m.state("main db"); v.Pieces[0].Size == nil || *v.Pieces[0].Size != 1000 || v.Pieces[0].Engine != "postgresql" {
		t.Errorf("%+v", v.Pieces[0])
	}

	m.ok("owner", "POST", "/movein/data/copy", m.ask("web", "main db"))
	m.ends("main db", dataDone)
	v := m.ends("web", dataDone)
	if m.database() != "first" || m.here.file(m.apps["web"], "data") != "file=picture" || v.Pieces[0].Done == 0 || v.At == 0 || v.Error != nil {
		t.Fatalf("%q %q %+v", m.database(), m.here.file(m.apps["web"], "data"), v)
	}
	if a, err := m.st.App(bg, m.apps["web"]); err != nil || a.CurrentID != "" {
		t.Errorf("it was published by itself: %+v %v", a, err)
	}
	if did := m.far.history(); did != "" {
		t.Errorf("something was changed on the old machine: %s", did)
	}

	// Shortly before the addresses change, everything is copied once more. That takes a clear yes.
	m.live(m.apps["web"])
	m.far.set(func() { m.far.dumps["c-db"], m.far.files["v"] = "second", "newer" })
	if code, why, _ := m.call("owner", "POST", "/movein/data/copy", m.ask("web", "main db")); code != 409 || why != "copy_again" {
		t.Errorf("%d %s", code, why)
	}
	m.drv.with(func() { m.drv.calls = nil })
	m.ok("owner", "POST", "/movein/data/copy", strings.Replace(m.ask("web", "main db"), "{", `{"again":true,`, 1))
	m.ends("main db", dataDone)
	m.ends("web", dataDone)
	if m.database() != "second" || m.here.file(m.apps["web"], "data") != "file=newer" {
		t.Errorf("%q %q", m.database(), m.here.file(m.apps["web"], "data"))
	}
	did := m.drv.history()
	if stop, write, start := strings.Index(did, "stop"), strings.Index(did, "write data"), strings.Index(did, "again"); stop < 0 || write < stop || start < write {
		t.Errorf("the app ran while its files were replaced: %s", did)
	}

	m.ok("owner", "POST", "/movein/data/forget", m.ask("web"))
	_, err := m.st.DB.Exec(`DELETE FROM apps WHERE id = ?`, m.apps["main db"])
	m.must(err)
	if left := m.ok("owner", "GET", "/movein/data", "")["items"].([]any); len(left) != 0 {
		t.Errorf("%v", left)
	}
	if len(m.data.items) != 0 {
		t.Error("an app that is gone stays in the list")
	}
}

func TestDataWithoutTheOldMachine(t *testing.T) {
	m := newFarMove(t)
	m.o.Drivers.Drop("docker@srv_old")
	came := m.bring("d1")["main db"]
	raw, _ := json.Marshal(came)
	if came["copies"] != false || !strings.Contains(string(raw), "Its data stays") || !strings.Contains(string(raw), "pg_restore") {
		t.Errorf("%s", raw)
	}
	if left := m.ok("owner", "GET", "/movein/data", "")["items"].([]any); len(left) != 0 {
		t.Errorf("%v", left)
	}

	// The machine leaves the list later.
	m = newFarMove(t)
	m.bring("d1")
	m.o.Drivers.Drop("docker@srv_old")
	m.ok("owner", "POST", "/movein/data/copy", m.ask("main db"))
	if v := m.ends("main db", dataFailed); !strings.Contains(said(v.Error), "not in the list") {
		t.Errorf("%s", said(v.Error))
	}
}

func TestDataBreaksOff(t *testing.T) {
	m := newFarMove(t)
	m.bring("a1", "d1")
	m.far.set(func() { m.far.cut, m.far.tears = true, true })
	m.ok("owner", "POST", "/movein/data/copy", m.ask("main db", "web"))
	v := m.ends("main db", dataFailed)
	if !strings.Contains(said(v.Pieces[0].Error), "broke off") || !strings.Contains(said(v.Error), "may be incomplete") || m.database() != "" {
		t.Errorf("%s | %s", said(v.Pieces[0].Error), said(v.Error))
	}
	// Files are put in place only when all of them are here, so nothing is half.
	if v = m.ends("web", dataFailed); !strings.Contains(said(v.Error), "could not be read to the end") || strings.Contains(said(v.Error), "incomplete") || m.here.file(m.apps["web"], "data") != "" {
		t.Errorf("%s", said(v.Error))
	}
	m.far.set(func() { m.far.cut, m.far.tears = false, false })
	m.ok("owner", "POST", "/movein/data/copy", m.ask("main db", "web"))
	if v = m.ends("main db", dataDone); v.Error != nil || m.database() != "first" {
		t.Errorf("%s %q", said(v.Error), m.database())
	}
	m.ends("web", dataDone)

	// An app that ran goes on with what it had.
	m.live(m.apps["web"])
	m.far.set(func() { m.far.tears, m.far.files["v"] = true, "newer" })
	m.ok("owner", "POST", "/movein/data/copy", strings.Replace(m.ask("web"), "{", `{"again":true,`, 1))
	m.ends("web", dataFailed)
	if a, err := m.st.App(bg, m.apps["web"]); err != nil || a.Desired != core.StateRunning || m.here.file(a.ID, "data") != "file=picture" {
		t.Errorf("%s %q %v", a.Desired, m.here.file(a.ID, "data"), err)
	}
	if v = m.state("web"); !v.Asks {
		t.Error("the app here ran meanwhile, so it has to be asked again")
	}
}

// An app must not run with new files in one storage and old ones in another, nor with files that arrived damaged.
func TestAppStaysStoppedWithHalfOfItsFiles(t *testing.T) {
	m := newFarMove(t)
	m.bring("a1")
	m.live(m.apps["web"])
	m.must(m.moved(func(d *movedData) {
		i := d.item(m.apps["web"])
		i.Pieces = append(i.Pieces, &movedPiece{Status: dataWaiting, Piece: movein.Piece{Kind: movein.PieceFiles, Volume: "more", Copies: []movein.Copy{{From: core.NeighborMount{Kind: core.MountVolume, Name: "cache"}, Volume: "more"}}}})
	}))
	yes := strings.Replace(m.ask("web"), "{", `{"replace":true,`, 1)
	stopped := func(v movedView) {
		t.Helper()
		if a, err := m.st.App(bg, m.apps["web"]); err != nil || a.Desired != core.StateStopped || !strings.Contains(said(v.Error), "may be incomplete") || !strings.Contains(said(v.Error), "stays stopped") {
			t.Errorf("%s %v: %s", a.Desired, err, said(v.Error))
		}
	}
	m.far.set(func() { m.far.torn = "cache" })
	m.ok("owner", "POST", "/movein/data/copy", yes)
	v := m.ends("web", dataFailed)
	stopped(v)
	if v.Pieces[0].Status != dataDone {
		t.Errorf("%+v", v.Pieces)
	}
	m.far.set(func() { m.far.torn, m.far.read = "", nil })
	m.ok("owner", "POST", "/movein/data/copy", yes)
	m.ends("web", dataDone)
	if a, err := m.st.App(bg, m.apps["web"]); err != nil || a.Desired != core.StateRunning || strings.Join(m.far.read, ", ") != "files cache" {
		t.Errorf("%s %v %q", a.Desired, err, m.far.read)
	}

	m.here.mu.Lock()
	m.here.spoils = true
	m.here.mu.Unlock()
	m.ok("owner", "POST", "/movein/data/copy", strings.Replace(yes, "replace", "again", 1))
	v = m.ends("web", dataFailed)
	stopped(v)
	if !strings.Contains(said(v.Error), "not identical") {
		t.Errorf("%s", said(v.Error))
	}

	// The storage over there can be gone. Then nothing here was touched.
	m = newFarMove(t)
	m.bring("a1")
	m.far.set(func() { m.far.gone = true })
	m.ok("owner", "POST", "/movein/data/copy", m.ask("web"))
	if v = m.ends("web", dataFailed); !strings.Contains(said(v.Error), "on the old machine any more") || strings.Contains(said(v.Error), "incomplete") {
		t.Errorf("%s", said(v.Error))
	}
}

// Apps that were published before the data came have written into the new database already.
func TestDataAskedForWhenTheDatabaseIsUsed(t *testing.T) {
	m := newFarMove(t)
	m.bring("a1", "d1")
	m.live(m.apps["main db"])
	if m.state("main db").Asks {
		t.Error("nobody has used it")
	}
	m.live(m.apps["web"])
	if !m.state("main db").Asks {
		t.Error("the app beside it has")
	}
	if code, why, _ := m.call("owner", "POST", "/movein/data/copy", m.ask("main db")); code != 409 || why != "copy_again" {
		t.Errorf("%d %s", code, why)
	}
	yes := strings.Replace(m.ask("main db"), "{", `{"replace":true,`, 1)
	m.ok("owner", "POST", "/movein/data/copy", yes)
	m.ends("main db", dataDone)
	if code, why, _ := m.call("owner", "POST", "/movein/data/copy", yes); code != 409 || why != "copy_again" {
		t.Errorf("nothing is left to copy: %d %s", code, why)
	}
}

// Measuring many files takes long enough for somebody to publish the app meanwhile.
func TestAppPublishedWhileItsDataIsMeasured(t *testing.T) {
	m := newFarMove(t)
	m.bring("a1", "d1")
	m.far.set(func() { m.far.sizes = sync.OnceFunc(func() { m.live(m.apps["web"]) }) })
	m.ok("owner", "POST", "/movein/data/copy", m.ask("web"))
	v := m.ends("web", dataFailed)
	if !strings.Contains(said(v.Error), "before the copy had its turn") || !v.Asks || strings.Contains(m.drv.history(), "write") {
		t.Errorf("nobody agreed to replace what it stored: %s, %s", said(v.Error), m.drv.history())
	}
	if a, err := m.st.App(bg, m.apps["web"]); err != nil || a.Desired != core.StateRunning {
		t.Errorf("%s %v", a.Desired, err)
	}

	// With a yes it is stopped for the copy, also when it was not running when the copying began.
	m.must(m.Stop(bg, m.apps["web"]))
	m.drv.with(func() { m.drv.calls = nil })
	m.far.set(func() { m.far.sizes = sync.OnceFunc(func() { m.must(m.Start(bg, m.apps["web"])) }) })
	m.must(m.moved(func(d *movedData) { d.item(m.apps["web"]).Pieces[0].Size = nil }))
	m.ok("owner", "POST", "/movein/data/copy", strings.Replace(m.ask("web"), "{", `{"replace":true,`, 1))
	m.ends("web", dataDone)
	did := m.drv.history()
	if stop, write := strings.Index(did, "stop"), strings.Index(did, "write data"); stop < 0 || write < stop {
		t.Errorf("the app ran while its files were replaced: %s", did)
	}
	if a, err := m.st.App(bg, m.apps["web"]); err != nil || a.Desired != core.StateRunning {
		t.Errorf("it stays stopped and nobody says so: %s %v", a.Desired, err)
	}

	// The data goes into the database that runs when it comes, not into the one that was there before.
	m.live(m.apps["main db"])
	m.far.set(func() { m.far.sizes = sync.OnceFunc(func() { m.live(m.apps["main db"]) }) })
	m.ok("owner", "POST", "/movein/data/copy", strings.Replace(m.ask("main db"), "{", `{"replace":true,`, 1))
	m.ends("main db", dataDone)
	db, err := m.st.App(bg, m.apps["main db"])
	m.must(err)
	d, err := m.st.Deployment(bg, db.CurrentID)
	m.must(err)
	m.here.mu.Lock()
	defer m.here.mu.Unlock()
	if m.here.holds[d.InstanceID+"/db"] == "" {
		t.Errorf("%s has nothing", d.InstanceID)
	}
}

// Apps that were published after somebody pressed the button have written into the new database too.
func TestDatabaseUsedWhileItsDataWaits(t *testing.T) {
	m := newFarMove(t)
	m.bring("a1", "a2", "d1")
	m.live(m.apps["main db"])
	m.far.set(func() { m.far.sizes = sync.OnceFunc(func() { m.live(m.apps["web"]) }) })
	m.ok("owner", "POST", "/movein/data/copy", m.ask("main db"))
	if v := m.ends("main db", dataFailed); !strings.Contains(said(v.Error), "before the copy had its turn") || strings.Contains(said(v.Error), "incomplete") || m.database() != "" {
		t.Errorf("%s %q", said(v.Error), m.database())
	}
}

// What was measured for the first copy says little about the last one.
func TestDataIsMeasuredAgain(t *testing.T) {
	m := newFarMove(t)
	m.bring("a1")
	count := 0
	m.far.set(func() { m.far.sizes = func() { count++ } })
	m.ok("owner", "POST", "/movein/data/look", m.ask("web"))
	m.ok("owner", "POST", "/movein/data/copy", m.ask("web"))
	m.ends("web", dataDone)
	if count != 1 {
		t.Errorf("measured %d times for the first copy", count)
	}
	m.ok("owner", "POST", "/movein/data/copy", strings.Replace(m.ask("web"), "{", `{"again":true,`, 1))
	m.ends("web", dataDone)
	if count != 2 {
		t.Errorf("measured %d times", count)
	}
}

// Whoever closes the page before anything was made gets nothing, instead of apps whose data nobody offers to copy.
func TestPageClosedWhileTheOldMachineIsAsked(t *testing.T) {
	m := newFarMove(t)
	ctx, leave := context.WithCancel(bg)
	defer leave()
	m.far.set(func() { m.far.looks = leave })
	r := httptest.NewRequestWithContext(ctx, "POST", "/api/v1/movein/bring", strings.NewReader(`{"panel":"dokploy","url":"`+m.url+`","key":"the-key","items":[{"id":"a1"}]}`))
	r.Header.Set("X-User", "owner")
	m.srv.Config.Handler.ServeHTTP(httptest.NewRecorder(), r)
	if all, err := m.st.Apps(bg); err != nil || len(all) != 0 {
		t.Errorf("%d apps, %v", len(all), err)
	}
}

func TestDataThatTheNewDatabaseRefuses(t *testing.T) {
	m := newFarMove(t)
	m.bring("d1")
	m.here.refuses = true
	m.ok("owner", "POST", "/movein/data/copy", m.ask("main db"))
	v := m.ends("main db", dataFailed)
	raw, _ := json.Marshal(v)
	if !strings.Contains(said(v.Pieces[0].Error), "did not take the data") || !strings.Contains(said(v.Error), "may be incomplete") || strings.Contains(string(raw), "secret row") {
		t.Errorf("%s", raw)
	}
	stored := ""
	m.must(m.st.DB.QueryRow(`SELECT value FROM settings WHERE key = ?`, settingMoved).Scan(&stored))
	if strings.Contains(stored, "secret row") || strings.Contains(stored, "p@ss") {
		t.Errorf("%s", stored)
	}
}

func TestDataIsCopiedOnce(t *testing.T) {
	m := newFarMove(t)
	m.bring("a1", "d1")
	m.far.set(func() { m.far.gate = make(chan struct{}) })
	m.ok("owner", "POST", "/movein/data/copy", m.ask("main db"))
	if what := <-m.far.at; what != "dump c-db" || m.state("main db").Pieces[0].Done == 0 {
		t.Errorf("%s, %+v", what, m.state("main db").Pieces[0])
	}
	if code, why, _ := m.call("owner", "POST", "/movein/data/copy", m.ask("web", "main db")); code != 409 || why != "data_busy" || m.state("web").Status != dataWaiting {
		t.Errorf("%d %s", code, why)
	}
	if code, why, _ := m.call("owner", "POST", "/movein/data/forget", m.ask("main db")); code != 409 || why != "data_busy" {
		t.Errorf("%d %s", code, why)
	}
	if err := m.Restart(bg, m.apps["main db"]); !errors.Is(err, errHeld) {
		t.Errorf("it could be restarted in the middle: %v", err)
	}
	m.ok("owner", "POST", "/movein/data/copy", m.ask("web"))
	if v := m.state("web"); v.Status != dataQueued {
		t.Errorf("%s", v.Status)
	}
	m.ok("owner", "POST", "/movein/data/stop", m.ask("web", "main db"))
	if v := m.ends("main db", dataFailed); !strings.Contains(said(v.Error), "Somebody stopped") {
		t.Errorf("%s", said(v.Error))
	}
	if v := m.state("web"); v.Status != dataWaiting || v.Error != nil {
		t.Errorf("%+v", v)
	}
	m.far.set(func() { m.far.gate = nil })
	m.ok("owner", "POST", "/movein/data/copy", m.ask("web", "main db"))
	m.ends("main db", dataDone)
	m.ends("web", dataDone)
}

func TestGockerEndsWhileDataIsCopied(t *testing.T) {
	m := newFarMove(t)
	m.bring("a1", "d1")
	m.live(m.apps["web"])
	m.far.set(func() { m.far.gate = make(chan struct{}) })
	m.ok("owner", "POST", "/movein/data/copy", strings.Replace(m.ask("web"), "{", `{"again":true,`, 1))
	<-m.far.at
	m.ok("owner", "POST", "/movein/data/copy", strings.Replace(m.ask("main db"), "{", `{"replace":true,`, 1))
	m.shutdown()
	m.wg.Wait()

	next := m.open(m.st, m.o.DataDir)
	next.o.Drivers, next.o.Bus = m.o.Drivers, events.New()
	next.recover(bg)
	next.resumeMoved(bg)
	web, db := next.data.item(m.apps["web"]), next.data.item(m.apps["main db"])
	if web.Status != dataFailed || !web.Ran || !strings.Contains(said(web.Error), "Gocker was restarted while the data was copied. What the app has stored here may be incomplete now.") || !strings.Contains(said(web.Error), "stays stopped until then") || web.Pieces[0].Status != dataFailed {
		t.Errorf("%s %v %s", web.Status, web.Ran, said(web.Error))
	}
	if db.Status != dataWaiting || db.Error != nil {
		t.Errorf("what waited has not begun: %s %s", db.Status, said(db.Error))
	}
	if a, err := m.st.App(bg, m.apps["web"]); err != nil || a.Desired != core.StateStopped {
		t.Errorf("it runs with data that nobody trusts: %s %v", a.Desired, err)
	}

	// Copied again, it runs again.
	m.far.set(func() { m.far.gate = nil })
	web.Status, web.Again, web.Agreed, next.data.queue = dataQueued, true, true, []string{web.AppID}
	next.workMoved()
	a, err := m.st.App(bg, m.apps["web"])
	if err != nil || web.Status != dataDone || web.Error != nil || a.Desired != core.StateRunning || m.here.file(a.ID, "data") != "file=picture" {
		t.Errorf("%s %s %s %v", web.Status, said(web.Error), a.Desired, err)
	}
}

func TestDataOfAProject(t *testing.T) {
	m := newFarMove(t)
	app := m.addShop(func(a *core.App) { a.Desired = core.StateStopped })
	m.o.Drivers.Set(core.DriverCompose, m.here)
	m.apps["shop"] = app.ID
	part := func(id, service, image string) core.Neighbor {
		return core.Neighbor{ID: id, Name: "shop-1-" + service + "-1", Image: image, Running: true, Labels: map[string]string{"com.docker.compose.project": "shop-1", "com.docker.compose.service": service}}
	}
	m.far.near = []core.Neighbor{part("c-web", "web", "web:1"), part("c-db", "db", "postgres:17"), part("c-cache", "cache", "redis:7")}
	from := func(name string) core.NeighborMount { return core.NeighborMount{Kind: core.MountVolume, Name: name} }
	m.must(m.moved(func(d *movedData) {
		d.items = []*movedItem{{AppID: app.ID, Kind: movein.KindCompose, Host: "shop-1", Server: "srv_old", Status: dataWaiting, Pieces: []*movedPiece{
			{Status: dataWaiting, Piece: movein.Piece{Kind: movein.PieceDatabase, Engine: "postgresql", Service: "db", Inside: true, Copies: []movein.Copy{{From: from("unknown")}}}},
			{Status: dataWaiting, Piece: movein.Piece{Kind: movein.PieceFiles, Volume: compose.FilesStore, Copies: []movein.Copy{{From: core.NeighborMount{Kind: core.MountBind, Source: "/srv/conf"}, Volume: compose.FilesStore, Into: "conf"}, {From: from("v"), Volume: compose.FilesStore, Into: "up"}}}},
			{Status: dataWaiting, Piece: movein.Piece{Kind: movein.PieceFiles, Volume: "cache", Stores: []string{"cache"}, Copies: []movein.Copy{{From: from("cache"), Volume: "cache"}}}},
		}}}
	}))
	m.ok("owner", "POST", "/movein/data/copy", m.ask("shop"))
	v := m.ends("shop", dataPartly)
	if v.Pieces[0].Status != dataLater || !strings.Contains(said(v.Pieces[0].Error), "First publish the app here") || v.Pieces[1].Status != dataDone || v.Pieces[2].Status != dataLater || !strings.Contains(said(v.Pieces[2].Error), "“cache” writes its files all the time") {
		t.Fatalf("%+v", v.Pieces)
	}
	if got := m.here.file(app.ID, compose.FilesStore); got != "conf/file=a=1 up/file=picture" {
		t.Errorf("%q", got)
	}

	// Once it runs here, its database can come. What must not run while it is copied was stopped by a person meanwhile.
	m.live(app.ID)
	m.far.set(func() { m.far.near[2].Running = false })
	if !m.state("shop").Asks {
		t.Error("the cache here has begun to fill")
	}
	if code, why, _ := m.call("owner", "POST", "/movein/data/copy", m.ask("shop")); code != 409 || why != "copy_again" {
		t.Errorf("%d %s", code, why)
	}
	m.far.set(func() { m.far.read = nil })
	m.ok("owner", "POST", "/movein/data/copy", strings.Replace(m.ask("shop"), "{", `{"replace":true,`, 1))
	v = m.ends("shop", dataDone)
	if got := strings.Join(m.far.read, ", "); got != "files cache, dump c-db" {
		t.Errorf("what came before was copied once more: %s", got)
	}
	if m.database() != "first" || m.here.file(app.ID, "cache") != "file=hot" || v.Pieces[0].Size != nil || v.Pieces[0].From[0] != "shop-1-db-1" {
		t.Errorf("%q %q %+v", m.database(), m.here.file(app.ID, "cache"), v.Pieces[0])
	}
	if a, err := m.st.App(bg, app.ID); err != nil || a.Desired != core.StateRunning {
		t.Errorf("%s %v", a.Desired, err)
	}
	// The files of the project took those of the database with them.
	m.must(m.moved(func(d *movedData) { i := d.item(app.ID); i.Status, i.Pieces[1].Status = dataPartly, dataWaiting }))
	m.far.set(func() { m.far.read = nil })
	m.ok("owner", "POST", "/movein/data/copy", strings.Replace(m.ask("shop"), "{", `{"replace":true,`, 1))
	m.ends("shop", dataDone)
	if got := strings.Join(m.far.read, ", "); got != "files /srv/conf v, dump c-db" {
		t.Errorf("the database here is empty: %s", got)
	}
	m.here.mu.Lock()
	defer m.here.mu.Unlock()
	for id := range m.here.holds {
		if !strings.Contains(id, "/db/") {
			t.Errorf("the data went to %s", id)
		}
	}
}

func TestWhoMayCopyData(t *testing.T) {
	m := newFarMove(t)
	m.people["mover"] = &core.Principal{UserID: "user_mover", Caps: []core.Cap{core.CapSettings, core.CapAppsCreate}, Grants: grants(core.GrantApp, "*", core.LevelManage)}
	m.people["host"] = &core.Principal{UserID: "user_host", Caps: []core.Cap{core.CapSettings, core.CapAppsCreate, core.CapHostRun}}
	m.bring("d1")
	for _, x := range []struct{ method, path string }{{"GET", "/movein/data"}, {"POST", "/movein/data/look"}, {"POST", "/movein/data/copy"}, {"POST", "/movein/data/stop"}, {"POST", "/movein/data/forget"}} {
		if code, _, _ := m.call("mover", x.method, x.path, m.ask("main db")); code != 403 {
			t.Errorf("%s: %d", x.path, code)
		}
		want := 404 // the app is hidden from this person
		if x.method == "GET" {
			want = 200
		}
		if code, _, out := m.call("host", x.method, x.path, m.ask("main db")); code != want || strings.Contains(jsonOf(out), "main db") {
			t.Errorf("%s: %d %v", x.path, code, out)
		}
	}
	// Somebody who may not look into machines must not learn what runs there by calling a machine of their own a panel.
	for _, i := range m.ok("mover", "POST", "/movein/look", `{"panel":"dokploy","url":"`+m.url+`","key":"the-key"}`)["items"].([]any) {
		if i.(map[string]any)["near"] != nil {
			t.Errorf("%v", i)
		}
	}
	if code, why, _ := m.call("owner", "POST", "/movein/data/copy", `{"items":[]}`); code != 400 || why != "nothing_chosen" {
		t.Errorf("%d %s", code, why)
	}
}

func jsonOf(v any) string { raw, _ := json.Marshal(v); return string(raw) }
