package files

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/httpx"
	"github.com/boracomet/gocker/internal/secret"
	"github.com/boracomet/gocker/internal/store"
	"github.com/boracomet/gocker/internal/store/storetest"
)

// other is a second machine. It is this one again, without a folder that is closed.
type other struct {
	slow chan struct{}
	gone atomic.Bool
}

func (o *other) Name(id string) string { return map[string]string{"srv_b": "B"}[id] }
func (o *other) Disk(context.Context, string) (core.Disk, error) {
	if o.gone.Load() {
		return nil, errors.New("no answer")
	}
	return slowDisk{local{}, o}, nil
}

type slowDisk struct {
	local
	o *other
}

func (d slowDisk) Open(ctx context.Context, p string) (io.ReadCloser, error) {
	if d.o.slow != nil {
		select {
		case <-d.o.slow:
		case <-ctx.Done():
			return nil, context.Cause(ctx)
		}
	}
	return d.local.Open(ctx, p)
}

type desk struct {
	*testing.T
	s         *Machines
	o         *other
	url, home string
	may       atomic.Bool
	confirmed atomic.Int64
	caps      []core.Cap
}

func newDesk(t *testing.T) *desk {
	t.Helper()
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	data := filepath.Join(home, "own", "gocker")
	if err := os.MkdirAll(data, 0o700); err != nil {
		t.Fatal(err)
	}
	keys, err := secret.Open(data, "test")
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(storetest.Source(t, filepath.Join(data, "gocker.db")), keys)
	if err != nil {
		t.Fatal(err)
	}
	d := &desk{T: t, o: &other{}, home: fromNative(home), caps: []core.Cap{core.CapAll}}
	d.may.Store(true)
	d.s = NewMachines(MachineOptions{Store: st, Servers: d.o, Audit: st, DataDir: data, Confirm: func(*gin.Context) { d.confirmed.Add(1) }, Session: func(*gin.Context) {}, Still: func(context.Context, *core.Principal) bool { return d.may.Load() }})
	d.s.look, d.s.again = 5*time.Millisecond, 5*time.Millisecond
	gin.SetMode(gin.TestMode)
	r := gin.New()
	d.s.Routes(nil, r.Group("", func(c *gin.Context) { httpx.SetUser(c, &core.Principal{UserID: "u", Caps: d.caps}) }))
	srv := httptest.NewServer(r)
	d.url = srv.URL + "/files"
	t.Cleanup(func() {
		d.s.stop()
		srv.Close()
		for d.s.Busy() {
			time.Sleep(time.Millisecond)
		}
		_ = st.Close()
	})
	return d
}

func (d *desk) put(name, text string) string {
	d.Helper()
	p := filepath.Join(filepath.FromSlash(strings.TrimPrefix(d.home, map[bool]string{true: "/"}[runtime.GOOS == "windows"])), filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		d.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(text), 0o600); err != nil {
		d.Fatal(err)
	}
	return d.home + "/" + name
}

func (d *desk) read(name string) string {
	d.Helper()
	n, err := native(d.home + "/" + name)
	if err != nil {
		d.Fatal(err)
	}
	raw, err := os.ReadFile(n)
	if err != nil {
		return "(none)"
	}
	return string(raw)
}

func (d *desk) ask(method, path string, body any) (int, map[string]any, string) {
	d.Helper()
	var in io.Reader
	switch v := body.(type) {
	case nil:
	case string:
		in = strings.NewReader(v)
	default:
		raw, _ := json.Marshal(v)
		in = bytes.NewReader(raw)
	}
	req, err := http.NewRequest(method, d.url+path, in)
	if err != nil {
		d.Fatal(err)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		d.Fatal(err)
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(res.Body)
	out := map[string]any{}
	_ = json.Unmarshal(raw, &out)
	return res.StatusCode, out, string(raw)
}

func (d *desk) want(status int, code, method, path string, body any) map[string]any {
	d.Helper()
	got, out, raw := d.ask(method, path, body)
	if got != status || code != "" && !strings.Contains(raw, `"code":"`+code+`"`) {
		d.Errorf("%s %s: %d %s, want %d %s", method, path, got, raw, status, code)
	}
	return out
}

func (d *desk) on() { d.want(200, "", "PUT", "/machine", gin.H{"machine": true}) }

// transfer waits for the end and gives the state.
func (d *desk) transfer(in gin.H) (state, problem string) {
	d.Helper()
	id := d.want(200, "", "POST", "/transfers", in)["id"]
	if id == nil {
		return "asked", ""
	}
	return d.end(id.(string))
}

func (d *desk) end(id string) (state, problem string) {
	d.Helper()
	for range 1000 {
		for _, one := range d.want(200, "", "GET", "/transfers", nil)["items"].([]any) {
			if j := one.(map[string]any); j["id"] == id && j["state"] != "running" {
				text, _ := j["error"].(map[string]any)["en"].(string)
				return j["state"].(string), text
			}
		}
		time.Sleep(5 * time.Millisecond)
	}
	d.Fatal("the transfer does not end")
	return "", ""
}

func (d *desk) names(dir string) []string {
	d.Helper()
	out := []string{}
	for _, one := range d.want(200, "", "GET", "?place=srv_b&path="+url.QueryEscape(dir), nil)["items"].([]any) {
		out = append(out, one.(map[string]any)["name"].(string))
	}
	slices.Sort(out)
	return out
}

func TestMachineFilesNeedPermission(t *testing.T) {
	d := newDesk(t)
	d.want(409, "files_off", "GET", "", nil)
	d.want(409, "files_off", "POST", "/folders", gin.H{"path": d.home, "name": "x"})
	d.want(409, "files_off", "POST", "/transfers", gin.H{"from": "srv_b", "paths": []string{d.put("a", "")}, "dir": d.home})
	d.want(200, "", "GET", "?place=srv_b", nil) // a server needs no switch
	d.want(404, "", "GET", "?place=srv_none", nil)
	if d.confirmed.Load() == 0 {
		t.Error("nobody asked for the password")
	}
	d.on()
	d.want(200, "", "GET", "", nil)
	d.caps = []core.Cap{core.CapServers, core.CapSettings}
	for _, r := range [][2]string{{"GET", ""}, {"GET", "/machine"}, {"PUT", "/machine"}, {"GET", "/content"}, {"POST", "/content"}, {"POST", "/folders"}, {"POST", "/rename"}, {"POST", "/trash"}, {"GET", "/transfers"}, {"POST", "/transfers"}, {"DELETE", "/transfers/x"}} {
		d.want(403, "", r[0], r[1], nil)
	}
}

func TestPanelFolderIsClosed(t *testing.T) {
	d := newDesk(t)
	d.on()
	own := d.home + "/own/gocker"
	if f, err := os.OpenFile(filepath.Join(d.s.o.DataDir, "gocker.db"), os.O_CREATE|os.O_RDWR, 0o600); err != nil { // PostgreSQL leaves none there
		t.Fatal(err)
	} else {
		f.Close()
	}
	ways := []string{own, own + "/gocker.db", own + "/none", own + "/sub/none", d.home + "/own/../own/gocker"}
	if runtime.GOOS != "windows" {
		n, _ := native(d.home)
		if err := os.Symlink(n+"/own/gocker", n+"/way"); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(n+"/own/gocker/gocker.db", n+"/db"); err != nil {
			t.Fatal(err)
		}
		ways = append(ways, d.home+"/way", d.home+"/way/gocker.db", d.home+"/db")
	}
	for _, p := range ways {
		q := url.QueryEscape(p)
		d.want(409, "panel_folder", "GET", "?path="+q, nil)
		d.want(409, "panel_folder", "GET", "/content?path="+q, nil)
	}
	d.want(409, "panel_folder", "POST", "/content?name=x&dir="+url.QueryEscape(own), "x")
	d.want(409, "panel_folder", "POST", "/folders", gin.H{"path": own, "name": "x"})
	d.want(409, "panel_folder", "POST", "/trash", gin.H{"paths": []string{own}})
	d.want(409, "panel_folder", "POST", "/trash", gin.H{"paths": []string{d.home + "/own"}}) // it would go along
	d.want(409, "panel_folder", "POST", "/rename", gin.H{"path": d.home + "/own", "name": "x"})
	d.want(409, "panel_folder", "POST", "/transfers", gin.H{"paths": []string{d.put("a", "")}, "dir": own})
	if state, why := d.transfer(gin.H{"paths": []string{d.home + "/own"}, "dir": d.home, "to": "srv_b", "conflict": "both"}); state != "failed" || !strings.Contains(why, "own folder") {
		t.Errorf("%s %s", state, why)
	}
	if got := d.names(d.home); slices.ContainsFunc(got, func(n string) bool { return strings.HasPrefix(n, partial) }) {
		t.Errorf("a part stayed: %q", got)
	}
	if _, body, raw := d.ask("GET", "/content?path="+url.QueryEscape(d.home+"/own"), nil); strings.Contains(raw, "gocker.db") {
		t.Errorf("in the zip: %v", body)
	}
	if runtime.GOOS != "windows" { // the link may go, what it leads to stays
		d.want(200, "", "POST", "/trash", gin.H{"paths": []string{d.home + "/way"}})
	}
	if _, err := os.Stat(d.s.o.DataDir); err != nil {
		t.Error(err)
	}
	if runtime.GOOS == "linux" {
		d.want(409, "not_files", "GET", "/content?path=/proc/self/environ", nil)
	}
}

func TestChanges(t *testing.T) {
	d := newDesk(t)
	d.on()
	at := "&dir=" + url.QueryEscape(d.home)
	d.want(200, "", "POST", "/content?name=site/css/a.css"+at, "one")
	if got := d.read("site/css/a.css"); got != "one" {
		t.Error(got)
	}
	d.want(409, "exists", "POST", "/content?name=site/css/a.css"+at, "two")
	d.want(200, "", "POST", "/content?conflict=skip&name=site/css/a.css"+at, "two")
	d.want(200, "", "POST", "/content?conflict=both&name=site/css/a.css"+at, "two")
	if a, b := d.read("site/css/a.css"), d.read("site/css/a (2).css"); a != "one" || b != "two" {
		t.Errorf("%q %q", a, b)
	}
	d.want(200, "", "POST", "/content?conflict=replace&name=site/css/a.css"+at, "three")
	if got := d.read("site/css/a.css"); got != "three" {
		t.Error(got)
	}
	n, _ := native(d.home + "/" + trashName)
	if old, _ := filepath.Glob(filepath.Join(n, "*", "a.css")); len(old) != 1 {
		t.Errorf("the old one is not in the trash: %q", old)
	}
	for _, bad := range []string{"", "..", "../x", "a/../../x", "a//b", "a%00b", "a%0Ab", "/etc/x"} {
		d.want(400, "bad_name", "POST", "/content?name="+bad+at, "x")
	}
	d.want(400, "bad_choice", "POST", "/content?name=x&conflict=merge"+at, "x")
	d.want(400, "bad_path", "POST", "/content?name=x&dir=here", "x")

	d.want(200, "", "POST", "/folders", gin.H{"path": d.home, "name": "new"})
	d.want(409, "exists", "POST", "/folders", gin.H{"path": d.home, "name": "new"})
	d.want(400, "bad_name", "POST", "/folders", gin.H{"path": d.home, "name": "a/b"})
	d.want(409, "exists", "POST", "/rename", gin.H{"path": d.home + "/new", "name": "site"})
	d.want(400, "bad_name", "POST", "/rename", gin.H{"path": d.home + "/new", "name": "../x"})
	d.want(200, "", "POST", "/rename", gin.H{"path": d.home + "/new", "name": "newer"})
	d.want(404, "no_file", "POST", "/rename", gin.H{"path": d.home + "/new", "name": "newest"})

	for _, p := range []string{"/", "/etc", d.home, filepath.ToSlash(filepath.Dir(d.home))} {
		if runtime.GOOS == "windows" {
			continue
		}
		d.want(409, "kept", "POST", "/trash", gin.H{"paths": []string{p}})
		d.want(409, "kept", "POST", "/rename", gin.H{"path": p, "name": "x"})
	}
	d.want(200, "", "POST", "/trash", gin.H{"paths": []string{d.home + "/site", d.home + "/newer"}})
	if got := d.names(d.home); slices.Contains(got, "site") || slices.Contains(got, "newer") {
		t.Errorf("%q", got)
	}
	if old, _ := filepath.Glob(filepath.Join(n, "*", "site", "css", "a.css")); len(old) != 1 {
		t.Errorf("the folder is not in the trash: %q", old)
	}
	list := d.want(200, "", "GET", "?path=~trash", nil)
	if len(list["items"].([]any)) != 3 {
		t.Errorf("%v", list)
	}
	d.want(409, "in_trash", "POST", "/trash", gin.H{"paths": []string{list["path"].(string)}})

	d.put("stays/kept.txt", "kept")
	if runtime.GOOS != "windows" {
		outside, _ := native(d.home + "/stays")
		if err := os.Symlink(outside, filepath.Join(n, "link")); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(n, "x", "closed", "in"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(filepath.Join(n, "x", "closed"), 0o500); err != nil {
			t.Fatal(err)
		}
	}
	for range 2 {
		d.want(200, "", "DELETE", "/trash", nil)
		if left := d.want(200, "", "GET", "?path=~trash", nil); len(left["items"].([]any)) != 0 {
			t.Errorf("still in the trash: %v", left)
		}
	}
	if got := d.read("stays/kept.txt"); got != "kept" {
		t.Errorf("a link in the trash took away what it led to: %q", got)
	}
}

// busyDisk shows one file more than there is, as when somebody takes it away right after the look.
type busyDisk struct{ core.Disk }

func (d busyDisk) List(ctx context.Context, dir string, limit int) ([]core.File, bool, error) {
	list, more, err := d.Disk.List(ctx, dir, limit)
	return append([]core.File{{Name: "gone", Kind: core.FileFolder}, {Name: "gone.txt", Kind: core.FileFile}}, list...), more, err
}

func TestTrashIsEmptiedWhileOthersUseIt(t *testing.T) {
	d := newDesk(t)
	d.put("bin/a/b.txt", "b")
	d.put("bin/c.txt", "c")
	if err := removeInside(t.Context(), busyDisk{local{t.TempDir()}}, d.home+"/bin"); err != nil {
		t.Fatal(err)
	}
	if left, _, err := (local{t.TempDir()}).List(t.Context(), d.home+"/bin", 10); err != nil || len(left) != 0 {
		t.Errorf("still there: %v %v", left, err)
	}
}

func TestDownload(t *testing.T) {
	d := newDesk(t)
	d.on()
	d.put("f/a.txt", "hello")
	d.put("f/sub/b.txt", "there")
	res, err := http.Get(d.url + "/content?path=" + url.QueryEscape(d.home+"/f/a.txt"))
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := io.ReadAll(res.Body)
	_ = res.Body.Close()
	if string(raw) != "hello" || res.ContentLength != 5 || res.Header.Get("Content-Disposition") != "attachment; filename=a.txt" || res.Header.Get("X-Content-Type-Options") != "nosniff" {
		t.Errorf("%q %v", raw, res.Header)
	}
	_, _, body := d.ask("GET", "/content?path="+url.QueryEscape(d.home+"/f"), nil)
	z, err := zip.NewReader(strings.NewReader(body), int64(len(body)))
	if err != nil {
		t.Fatal(err)
	}
	names := []string{}
	for _, f := range z.File {
		names = append(names, f.Name)
	}
	slices.Sort(names)
	if want := []string{"f/", "f/a.txt", "f/sub/", "f/sub/b.txt"}; !slices.Equal(names, want) {
		t.Errorf("%q", names)
	}
	if got := zipName(`..\..\x`); strings.Contains(got, `\`) {
		t.Error(got)
	}
	d.want(404, "no_file", "GET", "/content?path="+url.QueryEscape(d.home+"/none"), nil)
}

func TestTransfers(t *testing.T) {
	d := newDesk(t)
	d.on()
	big := strings.Repeat("0123456789", 100_000)
	src := d.put("src/one.bin", big)
	d.put("src/deep/er/two", "2")
	d.put("dst/keep", "")
	dst := d.home + "/dst"
	n, _ := native(d.home)
	if runtime.GOOS != "windows" {
		if err := os.Symlink("one.bin", n+"/src/link"); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(n+"/src/one.bin", 0o4750); err != nil {
			t.Fatal(err)
		}
	}
	all := gin.H{"paths": []string{d.home + "/src"}, "to": "srv_b", "dir": dst}
	if state, why := d.transfer(all); state != "done" {
		t.Fatal(state, why)
	}
	if d.read("dst/src/one.bin") != big || d.read("dst/src/deep/er/two") != "2" {
		t.Error("something else arrived")
	}
	if runtime.GOOS != "windows" {
		if to, _ := os.Readlink(n + "/dst/src/link"); to != "one.bin" {
			t.Errorf("%q", to)
		}
		if i, _ := os.Stat(n + "/dst/src/one.bin"); i.Mode() != 0o750 {
			t.Errorf("%v", i.Mode())
		}
	}
	if out := d.want(200, "", "POST", "/transfers", all); len(out["taken"].([]any)) != 1 {
		t.Errorf("%v", out)
	}
	for _, one := range []struct {
		how  string
		want []string
	}{{"skip", []string{"keep", "src"}}, {"both", []string{"keep", "src", "src (2)"}}} {
		all["conflict"] = one.how
		if state, why := d.transfer(all); state != "done" {
			t.Error(one.how, state, why)
		}
		if got := d.names(dst); !slices.Equal(got, one.want) {
			t.Errorf("%s: %q", one.how, got)
		}
	}
	d.put("src/one.bin", "small now")
	all["conflict"] = "replace"
	if state, why := d.transfer(all); state != "done" || d.read("dst/src/one.bin") != "small now" || d.read("dst/src (2)/one.bin") != big {
		t.Error(state, why)
	}

	// Moving takes the original away only when all of it has arrived, and even then it can be fetched back.
	if state, why := d.transfer(gin.H{"paths": []string{src}, "to": "srv_b", "dir": dst, "move": true}); state != "done" || d.read("dst/one.bin") != "small now" || d.read("src/one.bin") != "(none)" {
		t.Error(state, why)
	}
	if old, _ := filepath.Glob(filepath.Join(n, trashName, "*", "one.bin")); len(old) != 1 {
		t.Errorf("%q", old)
	}
	if state, why := d.transfer(gin.H{"paths": []string{dst + "/one.bin"}, "dir": d.home + "/src", "move": true}); state != "done" || d.read("src/one.bin") != "small now" || d.read("dst/one.bin") != "(none)" {
		t.Error(state, why)
	}

	old, _ := filepath.Glob(filepath.Join(n, trashName, "*", "one.bin"))
	if len(old) == 0 {
		t.Fatal("nothing to bring back")
	}
	if state, why := d.transfer(gin.H{"paths": []string{fromNative(old[0])}, "to": "srv_b", "dir": dst, "move": true}); state != "done" || d.read("dst/one.bin") != "small now" {
		t.Error("back from the trash:", state, why)
	}

	d.want(409, "into_itself", "POST", "/transfers", gin.H{"paths": []string{d.home + "/src"}, "dir": d.home + "/src/deep"})
	d.want(409, "same_place", "POST", "/transfers", gin.H{"paths": []string{src}, "dir": d.home + "/src", "move": true})
	d.want(404, "no_file", "POST", "/transfers", gin.H{"paths": []string{d.home + "/none"}, "dir": dst})
	d.want(400, "not_a_folder", "POST", "/transfers", gin.H{"paths": []string{src}, "dir": dst + "/keep"})
	d.want(409, "kept", "POST", "/transfers", gin.H{"paths": []string{"/"}, "dir": dst})
	if state, why := d.transfer(gin.H{"paths": []string{src}, "dir": d.home + "/src", "conflict": "both"}); state != "done" || d.read("src/one (2).bin") != "small now" {
		t.Error("a copy next to it:", state, why)
	}
}

func TestTransferEnds(t *testing.T) {
	d := newDesk(t)
	d.on()
	d.put("f/a", "1")
	d.put("dst/keep", "")
	in := gin.H{"from": "srv_b", "paths": []string{d.home + "/f"}, "dir": d.home + "/dst", "move": true}
	d.o.slow = make(chan struct{})
	id := d.want(200, "", "POST", "/transfers", in)["id"].(string)
	if !d.s.Busy() {
		t.Error("nothing is running")
	}
	d.want(200, "", "DELETE", "/transfers/"+id, nil)
	if state, why := d.end(id); state != "canceled" || why != "" {
		t.Error(state, why)
	}
	d.want(200, "", "DELETE", "/transfers/"+id, nil) // now it leaves the list
	d.want(404, "", "DELETE", "/transfers/"+id, nil)

	id = d.want(200, "", "POST", "/transfers", in)["id"].(string)
	d.may.Store(false) // the rights are taken away
	if state, why := d.end(id); state != "failed" || !strings.Contains(why, "signed out") {
		t.Error(state, why)
	}
	d.may.Store(true)
	if got := d.names(d.home + "/dst"); !slices.Equal(got, []string{"keep"}) || d.read("f/a") != "1" {
		t.Errorf("%q", got)
	}
	ids := []string{}
	for range atOnce {
		ids = append(ids, d.want(200, "", "POST", "/transfers", gin.H{"from": "srv_b", "paths": []string{d.home + "/f"}, "dir": d.home + "/dst"})["id"].(string))
	}
	d.want(409, "too_many_transfers", "POST", "/transfers", in)
	for _, id := range ids {
		d.want(200, "", "DELETE", "/transfers/"+id, nil)
		d.end(id)
	}
}

// What is left of a file goes away once the machine is back that did not answer.
func TestLeftoverWaitsForTheMachine(t *testing.T) {
	d := newDesk(t)
	d.put("dst/"+partial+"x", "half")
	d.o.gone.Store(true)
	d.s.clear("srv_b", d.home+"/dst/"+partial+"x")
	time.Sleep(30 * time.Millisecond)
	if got := d.read("dst/" + partial + "x"); got != "half" {
		t.Fatal(got)
	}
	d.o.gone.Store(false)
	for stop := time.Now().Add(5 * time.Second); len(d.names(d.home+"/dst")) > 0; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(stop) {
			t.Fatal("it is still there")
		}
	}
}

// An upload that breaks off leaves nothing behind.
func TestBrokenUpload(t *testing.T) {
	d := newDesk(t)
	d.on()
	r, w := io.Pipe()
	req, _ := http.NewRequest("POST", d.url+"/content?name=x&dir="+url.QueryEscape(d.home), r)
	req.ContentLength = 100
	go func() {
		_, _ = w.Write([]byte("half"))
		for stop := time.Now().Add(5 * time.Second); !d.s.Busy() && time.Now().Before(stop); { // it has to have begun
			time.Sleep(time.Millisecond)
		}
		_ = w.CloseWithError(io.ErrUnexpectedEOF)
	}()
	if res, err := http.DefaultClient.Do(req); err == nil {
		_ = res.Body.Close()
		t.Error(res.Status)
	}
	for range 500 {
		if !d.s.Busy() {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if got := d.names(d.home); !slices.Equal(got, []string{"own"}) {
		t.Errorf("%q", got)
	}
}
