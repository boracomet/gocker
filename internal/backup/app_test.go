package backup

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"io"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/boracomet/gocker/internal/core"
)

var errPlain = errors.New("secret detail of the engine")

func busyDeploying() error { return core.Conflict("deploying", core.T("busy", "meşgul")) }

func two() map[string]map[string]string {
	return map[string]map[string]string{"data": {"a.txt": "one", "dir/b": "two"}, "media": {"c": strings.Repeat("x", 300_000)}}
}

func TestAppBackup(t *testing.T) {
	for name, c := range map[string]struct {
		desired  string
		stopErr  []error
		startErr []error
		read     func(ctx context.Context, volume string) (io.ReadCloser, error)
		status   string
		note     core.Text
		did      string // stop, reads, start
		running  bool
		severity string
	}{
		"running":  {desired: core.StateRunning, status: statusDone, did: "stop read:data read:media start", running: true},
		"stopped":  {desired: core.StateStopped, status: statusDone, did: "stop read:data read:media"}, // it may still be ending
		"deployed": {desired: core.StateRunning, stopErr: []error{busyDeploying()}, status: statusFailed, note: errDeploying.Message, running: true, severity: core.SeverityWarning},
		"nothing live": {desired: core.StateRunning, stopErr: []error{core.Conflict("not_deployed", core.T("a", "b"))},
			status: statusDone, did: "read:data read:media", running: true},
		"cannot be stopped": {desired: core.StateRunning, stopErr: []error{errPlain}, status: statusFailed, note: join(errNotStopped.Message, textNoCopy), did: "start", running: true, severity: core.SeverityWarning},
		"deployment before the start": {desired: core.StateRunning, startErr: []error{busyDeploying(), busyDeploying(), busyDeploying(), busyDeploying(), busyDeploying()},
			status: statusDone, did: "stop read:data read:media start", running: true},
		"start works later": {desired: core.StateRunning, startErr: []error{errPlain, errPlain}, status: statusDone, did: "stop read:data read:media start", running: true},
		"does not come back": {desired: core.StateRunning, startErr: []error{errPlain, errPlain, errPlain}, status: statusDone, note: textNotBack,
			did: "stop read:data read:media", severity: core.SeverityCritical},
		"copy fails": {desired: core.StateRunning, status: statusFailed, note: textInternal, did: "stop read:data start", running: true, severity: core.SeverityWarning,
			read: func(context.Context, string) (io.ReadCloser, error) { return nil, errPlain }},
		"copy breaks off": {desired: core.StateRunning, status: statusFailed, note: textInternal, did: "stop read:data start", running: true, severity: core.SeverityWarning,
			read: func(context.Context, string) (io.ReadCloser, error) {
				return io.NopCloser(io.MultiReader(bytes.NewReader(tarOf(two()["media"])[:1000]), failing{errPlain})), nil
			}},
		"copy stalls": {desired: core.StateRunning, status: statusFailed, note: errStalled.Message, did: "stop read:data start", running: true, severity: core.SeverityWarning,
			read: func(ctx context.Context, _ string) (io.ReadCloser, error) {
				return io.NopCloser(readerFunc(func([]byte) (int, error) { <-ctx.Done(); return 0, ctx.Err() })), nil
			}},
		"nothing stored yet": {desired: core.StateRunning, status: statusFailed, note: errNothingStored.Message, did: "stop read:data read:media start", running: true, severity: core.SeverityWarning,
			read: func(context.Context, string) (io.ReadCloser, error) { return nil, core.ErrNotFound }},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			w.app("app_a", c.desired, two())
			w.dep.stopErr, w.dep.startErr, w.drv.onRead = c.stopErr, c.startErr, c.read
			if name == "copy stalls" {
				w.s.tm.stall = 20 * time.Millisecond
			}
			v := w.make(`{"kind":"app","appId":"app_a"}`)
			if v.Status != c.status || v.Error != c.note.TR { // the owner reads Turkish
				t.Errorf("status %s, note %q", v.Status, v.Error)
			}
			if did := w.dep.did(); did != c.did {
				t.Errorf("did %q, want %q", did, c.did)
			}
			if got := w.desired("app_a") == core.StateRunning; got != c.running {
				t.Errorf("running: %v", got)
			}
			if left := w.notes(); len(left) != 0 {
				t.Errorf("still marked: %v", left)
			}
			sent := w.note.take()
			if c.severity == "" && len(sent) != 0 || c.severity != "" && (len(sent) != 1 || sent[0].Severity != c.severity || sent[0].Kind != core.EventBackupFailed || sent[0].AppID != "app_a") {
				t.Errorf("told people: %+v", sent)
			}
			files := w.files()
			if c.status == statusFailed && len(files) != 0 {
				t.Errorf("left behind: %v", files)
			}
			if c.status == statusDone {
				st, err := os.Stat(filepath.Join(w.dir, "backups", files[0]))
				if err != nil || len(files) != 1 || !filePattern.MatchString(files[0]) || st.Size() != v.Size || runtime.GOOS != "windows" && st.Mode().Perm() != 0o600 {
					t.Errorf("files %v, %v, %v", files, st, err)
				}
			}
		})
	}
}

type failing struct{ err error }

func (f failing) Read([]byte) (int, error) { return 0, f.err }

type readerFunc func([]byte) (int, error)

func (f readerFunc) Read(p []byte) (int, error) { return f(p) }

func TestAppStartedDuringTheCopy(t *testing.T) {
	for name, meddle := range map[string]func(w *world) error{
		"started by a person": func(w *world) error { return w.st.SetAppDesired(t.Context(), "app_a", core.StateRunning) },
		"new version": func(w *world) error {
			return w.st.CreateDeployment(t.Context(), &core.Deployment{ID: "dep_2", AppID: "app_a", Status: core.DeployStarting, CreatedAt: 2})
		},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			w.app("app_a", core.StateRunning, map[string]map[string]string{"data": {"a": "1"}})
			w.drv.onRead = func(context.Context, string) (io.ReadCloser, error) {
				return io.NopCloser(bytes.NewReader(tarOf(nil))), meddle(w)
			}
			if v := w.make(`{"kind":"app","appId":"app_a"}`); v.Status != statusFailed || v.Error != errDisturbed.Message.TR {
				t.Errorf("a copy that may be inconsistent was kept: %+v", v)
			}
		})
	}
}

func TestCheckVolume(t *testing.T) {
	file := func(h tar.Header) []byte {
		var b bytes.Buffer
		tw := tar.NewWriter(&b)
		must(t, tw.WriteHeader(&h))
		must(t, tw.Close())
		return b.Bytes()
	}
	for name, c := range map[string]struct {
		h  tar.Header
		ok bool
	}{
		"the folder itself":  {tar.Header{Typeflag: tar.TypeDir, Name: "./"}, true},
		"link in the data":   {tar.Header{Typeflag: tar.TypeSymlink, Name: "a", Linkname: "/etc/hosts"}, true}, // the drivers keep it inside
		"hard link":          {tar.Header{Typeflag: tar.TypeLink, Name: "a", Linkname: "b/../c"}, true},
		"hard link outside":  {tar.Header{Typeflag: tar.TypeLink, Name: "a", Linkname: "../c"}, false},
		"climbs out":         {tar.Header{Typeflag: tar.TypeReg, Name: "a/../../b"}, false},
		"full path":          {tar.Header{Typeflag: tar.TypeReg, Name: "/etc/passwd"}, false},
		"device":             {tar.Header{Typeflag: tar.TypeBlock, Name: "a"}, false},
		"pipe":               {tar.Header{Typeflag: tar.TypeFifo, Name: "a"}, false},
		"dots inside a name": {tar.Header{Typeflag: tar.TypeReg, Name: "..a/b.."}, true},
	} {
		if err := checkVolume(bytes.NewReader(file(c.h))); (err == nil) != c.ok {
			t.Errorf("%s: %v", name, err)
		}
	}
	if !isSparse(&tar.Header{Typeflag: tar.TypeReg, PAXRecords: map[string]string{"GNU.sparse.major": "1"}}) {
		t.Error("a sparse file was not noticed")
	}
}

func TestRestoreApp(t *testing.T) {
	now := map[string]string{"a.txt": "newer", "extra": "e"}
	for name, c := range map[string]struct {
		desired  string
		before   func(w *world, v view)
		writeErr []error
		note     core.Text
		did      string
		restored bool
		copies   int // backups in the list afterwards
		running  bool
		severity string
	}{
		"running": {desired: core.StateRunning, did: "stop read:data read:media write:data write:media start", restored: true, copies: 2, running: true},
		"stopped": {desired: core.StateStopped, did: "stop read:data read:media write:data write:media", restored: true, copies: 2},
		"second volume fails": {desired: core.StateRunning, writeErr: []error{nil, errPlain}, note: join(textInternal, textUndone),
			did: "stop read:data read:media write:data write:media stop write:data write:media start", copies: 2, running: true, severity: core.SeverityWarning},
		"and undoing fails too": {desired: core.StateRunning, writeErr: []error{nil, errPlain, errPlain}, note: errHalfBack.Message,
			did: "stop read:data read:media write:data write:media stop write:data", copies: 2, severity: core.SeverityCritical, restored: true},
		"file was changed": {desired: core.StateRunning, note: errDamaged.Message, copies: 1, running: true, severity: core.SeverityWarning,
			before: func(w *world, v view) {
				name := filepath.Join(w.dir, "backups", w.files()[0])
				raw := []byte(readFile(t, name))
				raw[len(raw)-1] ^= 1 // the start is already looked at when somebody asks
				must(t, os.WriteFile(name, raw, 0o600))
			}},
		"no space": {desired: core.StateRunning, note: join(messageOf(errNoSpace(300<<20, 257<<20)), textUnchanged), copies: 1, running: true, severity: core.SeverityWarning,
			before: func(w *world, _ view) {
				w.s.free = func(string) (uint64, error) { return 100 << 20, nil }
			}},
		"current data cannot be saved": {desired: core.StateRunning, note: join(textInternal, textNotSaved), did: "stop read:data start", copies: 2, running: true, severity: core.SeverityWarning,
			before: func(w *world, _ view) {
				w.drv.onRead = func(context.Context, string) (io.ReadCloser, error) { return nil, errPlain }
			}},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			w.app("app_a", c.desired, two())
			v := w.make(`{"kind":"app","appId":"app_a"}`)
			w.drv.set("app_a", "data", now)
			w.dep.did()
			if c.before != nil {
				c.before(w, v)
			}
			w.drv.writeErr = c.writeErr
			w.ok("POST", "/backups/"+v.ID+"/restore", "", nil)
			list := w.idle().Items
			if len(list) != c.copies {
				t.Fatalf("%d backups in the list: %+v", len(list), list)
			}
			if name == "no space" {
				if !strings.Contains(list[0].Error, "100 MB") || !strings.Contains(list[0].Error, textUnchanged.TR) {
					t.Errorf("note %q", list[0].Error)
				}
			} else if old := list[len(list)-1]; old.Status != statusDone || !strings.HasPrefix(old.Error, c.note.TR) || c.note.IsZero() && old.Error != "" {
				t.Errorf("status %s, note %q", old.Status, old.Error)
			}
			if did := w.dep.did(); did != c.did {
				t.Errorf("did %q, want %q", did, c.did)
			}
			want := now
			if c.restored {
				want = two()["data"]
			}
			if got := w.drv.content("app_a", "data"); !maps.Equal(got, want) {
				t.Errorf("data: %v", got)
			}
			if got := w.desired("app_a") == core.StateRunning; got != c.running {
				t.Errorf("running: %v", got)
			}
			sent := w.note.take()
			if c.severity == "" && len(sent) != 0 || c.severity != "" && (len(sent) != 1 || sent[0].Severity != c.severity) {
				t.Errorf("told people: %+v", sent)
			}
		})
	}
}

// The copy made before a restore must bring back exactly what was there.
func TestSafetyCopy(t *testing.T) {
	w := newWorld(t)
	w.app("app_a", core.StateRunning, map[string]map[string]string{"data": {"a": "old"}})
	first := w.make(`{"kind":"app","appId":"app_a"}`)
	w.drv.set("app_a", "data", map[string]string{"a": "new", "b": "too"})
	w.ok("POST", "/backups/"+first.ID+"/restore", "", nil)
	safety := w.idle().Items[0]
	if safety.ID == first.ID || safety.Status != statusDone || w.drv.content("app_a", "data")["a"] != "old" {
		t.Fatalf("%+v", safety)
	}
	w.ok("POST", "/backups/"+safety.ID+"/restore", "", nil)
	w.idle()
	if got := w.drv.content("app_a", "data"); !maps.Equal(got, map[string]string{"a": "new", "b": "too"}) {
		t.Errorf("data: %v", got)
	}
}

func TestAppStartedBeforeItsDataIsReplaced(t *testing.T) {
	w := newWorld(t)
	w.app("app_a", core.StateRunning, map[string]map[string]string{"data": {"a": "old"}})
	v := w.make(`{"kind":"app","appId":"app_a"}`)
	w.dep.did()
	looks := 0
	w.s.free = func(string) (uint64, error) {
		if looks++; looks == 4 { // the volume is copied, now the copy is compressed
			return 1 << 40, w.st.SetAppDesired(t.Context(), "app_a", core.StateRunning)
		}
		return 1 << 40, nil
	}
	w.ok("POST", "/backups/"+v.ID+"/restore", "", nil)
	list := w.idle().Items
	if did := w.dep.did(); strings.Contains(did, "write") || list[1].Error != join(errDisturbed.Message, textUnchanged).TR {
		t.Errorf("did %q, note %q", did, list[1].Error)
	}
}

func TestRestoreNotPossible(t *testing.T) {
	w := newWorld(t)
	w.app("app_a", core.StateRunning, two())
	w.app("app_b", core.StateRunning, map[string]map[string]string{"data": {"a": "1"}})
	a, b, panel := w.make(`{"kind":"app","appId":"app_a"}`), w.make(`{"kind":"app","appId":"app_b"}`), w.make(`{"kind":"panel"}`)
	must(t, w.st.SetVolumes(t.Context(), "app_a", []core.Volume{{Name: "data", Path: "/data"}}))
	must(t, w.st.DeleteApp(t.Context(), "app_b"))
	w.dep.did()
	for id, want := range map[string]string{a.ID: "volume_missing", b.ID: "app_gone", panel.ID: "panel_restore", "bak_none": "not_found"} {
		if _, code, _, _ := w.call("owner", "POST", "/backups/"+id+"/restore", "", true); code != want {
			t.Errorf("got %s, want %s", code, want)
		}
	}
	if did := w.dep.did(); did != "" {
		t.Errorf("an app was touched: %s", did)
	}
	for _, v := range w.idle().Items {
		if v.ID == b.ID && v.AppName != "app-b" {
			t.Errorf("a deleted app is shown as %q", v.AppName)
		}
	}
	must(t, os.Remove(filepath.Join(w.dir, "backups", fileOf(w, a.ID))))
	if status, code, _, _ := w.call("owner", "GET", "/backups/"+a.ID+"/download", "", true); status != http.StatusNotFound || code != "file_missing" {
		t.Errorf("%d %s", status, code)
	}
}

func fileOf(w *world, id string) string {
	r, err := w.s.record(w.t.Context(), id)
	must(w.t, err)
	return r.File
}
