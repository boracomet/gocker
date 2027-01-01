package backup

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/s3/s3test"
)

const (
	storagePass = "a long enough phrase"
	storageKeys = `"accessKey":"key","secret":"secret","passphrase":"` + storagePass + `"`
)

func TestSealAndUnseal(t *testing.T) {
	salt := make([]byte, 16)
	key := master("x", salt)
	for _, n := range []int64{0, 1, sealPiece - 1, sealPiece, sealPiece + 1, 3*sealPiece + 7} {
		plain := make([]byte, n)
		_, _ = rand.Read(plain)
		s, err := newSealed(bytes.NewReader(plain), n, key, salt)
		must(t, err)
		whole, err := io.ReadAll(s.section(0, s.size()))
		if err != nil || int64(len(whole)) != s.size() {
			t.Fatalf("%d: %d bytes instead of %d, %v", n, len(whole), s.size(), err)
		}
		// The same bytes come out when only a part is asked for: that is how a piece is sent again.
		for _, at := range [][2]int64{{0, 10}, {60, 10}, {s.size() / 2, s.size() - s.size()/2}, {s.size() - 1, 1}} {
			at[1] = min(at[1], s.size()-at[0])
			if part, err := io.ReadAll(s.section(at[0], at[1])); err != nil || !bytes.Equal(part, whole[at[0]:at[0]+at[1]]) {
				t.Fatalf("%d: part %v differs, %v", n, at, err)
			}
		}
		open := func(raw []byte, k []byte) ([]byte, error) {
			r, err := unseal(bytes.NewReader(raw), func([]byte) []byte { return k })
			if err != nil {
				return nil, err
			}
			return io.ReadAll(r)
		}
		if got, err := open(whole, key); err != nil || !bytes.Equal(got, plain) {
			t.Fatalf("%d: %v", n, err)
		}
		if _, err := open(whole, master("y", salt)); !errors.Is(err, errWrongPassphrase) {
			t.Fatalf("%d: with another passphrase: %v", n, err)
		}
		broken := bytes.Clone(whole)
		broken[len(broken)-1] ^= 1
		if _, err := open(broken, key); err == nil {
			t.Fatalf("%d: a changed file was accepted", n)
		}
		if n > sealPiece { // cut off exactly between two pieces
			if _, err := open(whole[:sealHead+sealPiece+sealTag], key); !errors.Is(err, errDamaged) && !errors.Is(err, errWrongPassphrase) {
				t.Fatalf("%d: half a file was accepted: %v", n, err)
			}
		}
	}
}

// storage connects the world to a storage in memory and starts the loop that sends.
func storage(t *testing.T, w *world, more string) *s3test.Server {
	fake := s3test.New("backups", "key", "secret")
	srv := httptest.NewServer(fake)
	t.Cleanup(srv.Close)
	w.ok("PUT", "/backups/remote", `{"endpoint":"`+srv.URL+`","bucket":"backups","folder":"home/one","apps":true,"keep":2,`+storageKeys+more+`}`, nil)
	w.s.launch(w.s.send)
	return fake
}

type remoteAnswer struct {
	On       bool       `json:"on"`
	Settings remoteView `json:"settings"`
	Copies   []copyView `json:"copies"`
}

func (w *world) copies(until func([]copyView) bool) []copyView {
	w.t.Helper()
	var a remoteAnswer
	for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		w.ok("GET", "/backups/remote", "", &a)
		if until(a.Copies) {
			return a.Copies
		}
	}
	w.t.Fatalf("the copies stay like this: %+v", a.Copies)
	return nil
}

// fetched waits until a copy is an ordinary backup again.
func (w *world) fetched(id string) (v view) {
	w.t.Helper()
	for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		if v = w.item(id); v.Status != statusRunning {
			break
		}
	}
	return v
}

func allSent(n int) func([]copyView) bool {
	return func(all []copyView) bool {
		for _, c := range all {
			if c.Status != sentDone {
				return false
			}
		}
		return len(all) == n
	}
}

func TestRemoteCopies(t *testing.T) {
	w := newWorld(t)
	w.app("app_a", core.StateRunning, map[string]map[string]string{"data": {"a.txt": "very secret words"}})
	fake := storage(t, w, "")
	if len(fake.Files()) != 0 {
		t.Fatalf("the test file was left behind: %d", len(fake.Files()))
	}
	made := w.make(`{"kind":"app","appId":"app_a"}`)
	panel := w.make(`{"kind":"panel"}`)
	w.copies(allSent(2))
	for name, raw := range fake.Files() {
		if !strings.HasPrefix(name, "home/one/gocker-") || !strings.HasSuffix(name, ".tar.gz.enc") || !bytes.HasPrefix(raw, []byte(sealMagic)) {
			t.Errorf("%s begins with %q", name, raw[:20])
		}
	}
	if v := w.item(made.ID); v.Remote != sentDone {
		t.Errorf("the list does not tell about the copy: %+v", v)
	}

	// The file here is gone, the copy brings it back.
	before := w.download(made.ID)
	w.ok("DELETE", "/backups/"+made.ID, "", nil)
	w.ok("POST", "/backups/remote/copies/"+made.ID+"/fetch", "", nil)
	if back := w.fetched(made.ID); back.Status != statusDone || back.AppID != "app_a" || w.download(made.ID) != before {
		t.Fatalf("%+v", back)
	}
	if code, body, _, _ := w.call("owner", "POST", "/backups/remote/copies/"+made.ID+"/fetch", "", true); code != 409 {
		t.Errorf("twice: %d %s", code, body)
	}

	// The panel's copy opens on another machine, with the passphrase alone.
	var file string
	for name, raw := range fake.Files() {
		if strings.Contains(name, panel.ID) {
			file = filepath.Join(t.TempDir(), "from-storage")
			must(t, os.WriteFile(file, raw, 0o600))
		}
	}
	dir := t.TempDir()
	if _, _, err := Unlock(t.Context(), file, "", dir); !errors.Is(err, errPassphraseNeeded) {
		t.Errorf("without a passphrase: %v", err)
	}
	if _, _, err := Unlock(t.Context(), file, "something else", dir); !errors.Is(err, errWrongPassphrase) {
		t.Errorf("with a wrong passphrase: %v", err)
	}
	plain, done, err := Unlock(t.Context(), file, storagePass, dir)
	must(t, err)
	must(t, putBackPanel(t, plain, dir))
	done()
	if left, _ := filepath.Glob(filepath.Join(dir, ".unlocked-*")); len(left) != 0 {
		t.Errorf("a readable copy was left behind: %v", left)
	}

	// Only people who may do everything see the storage.
	if code, _, _, _ := w.call("keeper", "GET", "/backups/remote", "", true); code != 403 {
		t.Errorf("somebody else sees it: %d", code)
	}
}

func TestRemoteAfterTheMachineIsLost(t *testing.T) {
	w := newWorld(t)
	w.app("app_a", core.StateRunning, map[string]map[string]string{"data": {"a.txt": "one"}})
	fake := storage(t, w, "")
	made := w.make(`{"kind":"app","appId":"app_a"}`)
	w.make(`{"kind":"panel"}`)
	w.copies(allSent(2))
	fake.Set("home/one/notes.txt", []byte("not ours"))

	// A new panel knows nothing but the settings of the storage.
	w.ok("DELETE", "/backups/"+made.ID, "", nil)
	w.ok("DELETE", "/backups/remote", "", nil)
	srv := httptest.NewServer(fake)
	defer srv.Close()
	w.ok("PUT", "/backups/remote", `{"endpoint":"`+srv.URL+`","bucket":"backups","folder":"home/one","apps":true,"keep":2,`+storageKeys+`}`, nil)
	var found struct{ Found int }
	w.ok("POST", "/backups/remote/scan", "", &found)
	all := w.copies(allSent(2))
	if found.Found != 2 {
		t.Fatalf("found %d: %+v", found.Found, all)
	}
	w.ok("POST", "/backups/remote/copies/"+made.ID+"/fetch", "", nil)
	if back := w.fetched(made.ID); back.Status != statusDone || back.AppID != "app_a" || back.CreatedAt/1000 != made.CreatedAt/1000 {
		t.Fatalf("%+v, made at %d", back, made.CreatedAt)
	}
}

func TestFetchedBackupOwnership(t *testing.T) {
	for _, state := range []string{"fetch", "interrupted", "previously finished"} {
		t.Run(state, func(t *testing.T) {
			w := newWorld(t)
			w.app("app_a", core.StateStopped, two())
			w.app("app_b", core.StateStopped, two())
			if state == "fetch" {
				storage(t, w, "")
			}
			made := w.make(`{"kind":"app","appId":"app_b"}`)
			if state == "fetch" {
				w.copies(allSent(1))
				w.exec(`UPDATE remote_copies SET app_id='app_a' WHERE id=?`, made.ID)
				w.ok("DELETE", "/backups/"+made.ID, "", nil)
				w.ok("POST", "/backups/remote/copies/"+made.ID+"/fetch", "", nil)
				w.fetched(made.ID)
			} else {
				// Model records left by an earlier version with an incorrect catalog assignment.
				r, err := w.s.record(t.Context(), made.ID)
				must(t, err)
				r.From = textFetched
				if state == "interrupted" {
					r.Status = statusRunning
				}
				sentences, err := r.sentences()
				must(t, err)
				w.exec(`UPDATE backups SET app_id='app_a', status=?, error=? WHERE id=?`, r.Status, sentences, r.ID)
				if state == "interrupted" {
					w.s.recoverJobs(t.Context())
				}
			}
			r, err := w.s.record(t.Context(), made.ID)
			must(t, err)
			if r.Status != statusDone {
				t.Fatalf("backup did not finish: %s", r.Status)
			}
			if state != "previously finished" && (r.AppID != "" || r.Note.EN != errOthersCopy.Message.EN) {
				t.Fatalf("backup not restricted: app=%q, note=%+v", r.AppID, r.Note)
			}
			status, code, _, _ := w.call("keeper", "GET", "/backups/"+made.ID+"/download", "", true)
			if state == "previously finished" {
				if status != http.StatusConflict || code != errOthersCopy.Code {
					t.Fatalf("legacy backup: download returned %d %s", status, code)
				}
			} else {
				if status != http.StatusNotFound {
					t.Fatalf("restricted backup: download returned %d %s", status, code)
				}
				w.download(made.ID) // still available to the owner
			}
		})
	}
}

func TestRemoteTrouble(t *testing.T) {
	w := newWorld(t)
	w.app("app_a", core.StateRunning, map[string]map[string]string{"data": {"a.txt": "one"}})
	fake := storage(t, w, "")
	for name, c := range map[string][3]string{
		"another address needs the key again": {`{"endpoint":"https://other.example","bucket":"backups","accessKey":"key","keep":2}`, "bad_secret", ""},
		"a short passphrase":                  {`{"endpoint":"http://127.0.0.1:1","bucket":"backups","accessKey":"key","secret":"x","passphrase":"short","keep":2}`, "short_passphrase", ""},
		"nobody answers":                      {`{"endpoint":"http://127.0.0.1:1","bucket":"backups","accessKey":"key","secret":"x","keep":2}`, "storage_unreachable", ""},
		"a folder outside":                    {`{"endpoint":"http://127.0.0.1:1","bucket":"backups","folder":"../x","accessKey":"key","keep":2}`, "bad_folder", ""},
	} {
		if status, code, _, _ := w.call("owner", "PUT", "/backups/remote", c[0], true); status < 400 || code != c[1] {
			t.Errorf("%s: %d %s", name, status, code)
		}
	}

	fake.SetDown(true)
	w.s.now = func() time.Time { return time.Now().Add(100 * time.Hour) } // every new attempt is due at once
	made := w.make(`{"kind":"app","appId":"app_a"}`)
	all := w.copies(func(all []copyView) bool { return len(all) == 1 && all[0].Error != "" })
	if all[0].ID != made.ID {
		t.Fatalf("%+v", all)
	}
	fake.SetDown(false)
	w.ok("POST", "/backups/remote/copies/"+made.ID+"/retry", "", nil)
	w.copies(allSent(1))

	// A wrong file in the storage never becomes a backup.
	for name, raw := range fake.Files() {
		raw = bytes.Clone(raw)
		raw[len(raw)/2] ^= 1
		fake.Set(name, raw)
	}
	w.ok("DELETE", "/backups/"+made.ID, "", nil)
	w.ok("POST", "/backups/remote/copies/"+made.ID+"/fetch", "", nil)
	w.copies(func(all []copyView) bool { return len(all) == 1 && all[0].Error != "" && !all[0].Here })
	if n := len(w.files()); n != 0 {
		t.Errorf("%d files stayed", n)
	}
	w.ok("DELETE", "/backups/remote/copies/"+made.ID, "", nil)
	if len(fake.Files()) != 0 {
		t.Error("the copy was not deleted")
	}
}

func TestOldRemoteCopiesGo(t *testing.T) {
	w := newWorld(t)
	w.app("app_a", core.StateRunning, map[string]map[string]string{"data": {"a.txt": "one"}})
	fake := storage(t, w, "")
	app, err := w.st.App(t.Context(), "app_a")
	must(t, err)
	for i := range 4 {
		w.s.daily(context.Background(), kindApp, app, schedule{Keep: 1})
		w.copies(func(all []copyView) bool { return allSent(min(i+1, 2))(all) })
	}
	if n := len(fake.Files()); n != 2 {
		t.Errorf("%d copies stayed in the storage", n)
	}
	if n := len(w.files()); n != 1 {
		t.Errorf("%d files stayed here", n)
	}
}

// second connects one more storage.
func second(t *testing.T, w *world, more string) (*s3test.Server, string) {
	t.Helper()
	fake := s3test.New("backups", "key", "secret")
	srv := httptest.NewServer(fake)
	t.Cleanup(srv.Close)
	w.ok("PUT", "/backups/remote?place=new", `{"endpoint":"`+srv.URL+`","bucket":"backups","folder":"two","keep":1,`+storageKeys+more+`}`, nil)
	all, err := w.s.places(t.Context())
	must(t, err)
	return fake, all[len(all)-1].ID
}

func TestSeveralPlaces(t *testing.T) {
	w := newWorld(t)
	var hours atomic.Int64
	w.s.now = func() time.Time { return time.Now().Add(time.Duration(hours.Load()) * time.Hour) }
	w.app("app_a", core.StateRunning, map[string]map[string]string{"data": {"a.txt": "one"}})
	w.app("app_b", core.StateRunning, map[string]map[string]string{"data": {"b.txt": "two"}})
	one := storage(t, w, "")
	two, id := second(t, w, `,"apps":true,"only":["app_a","app_gone"],"panel":false`)
	if id == "" {
		t.Fatal("the second place took the place of the first")
	}
	settings := func(in string) string {
		r, err := w.s.place(t.Context(), id)
		must(t, err)
		return `{"endpoint":"` + r.Endpoint + `","bucket":"backups","accessKey":"key","keep":1,` + in + `}`
	}
	first, err := w.s.place(t.Context(), "")
	must(t, err)
	for what, c := range map[string][3]string{
		"nothing goes there":     {id, settings(`"folder":"two","apps":false,"panel":false`), "nothing_chosen"},
		"only deleted apps":      {id, settings(`"folder":"two","apps":true,"only":["app_gone"]`), "nothing_chosen"},
		"the same place again":   {"new", `{"endpoint":"` + first.Endpoint + `/","bucket":"backups","folder":"/home/one/","apps":true,"keep":1,` + storageKeys + `}`, "same_place"},
		"a place nobody added":   {"plc_none", settings(`"folder":"two","apps":true`), "not_found"},
		"an address with no key": {id, strings.Replace(settings(`"folder":"two","apps":true`), "http://", "http://x.", 1), "bad_secret"},
	} {
		if _, code, _, _ := w.call("owner", "PUT", "/backups/remote?place="+c[0], c[1], true); code != c[2] {
			t.Errorf("%s: %q, want %q", what, code, c[2])
		}
	}

	// Each backup goes where it belongs.
	a := w.make(`{"kind":"app","appId":"app_a"}`)
	w.make(`{"kind":"app","appId":"app_b"}`)
	w.make(`{"kind":"panel"}`)
	w.copies(allSent(4))
	if len(one.Files()) != 3 || len(two.Files()) != 1 {
		t.Fatalf("%d and %d files", len(one.Files()), len(two.Files()))
	}
	for name := range two.Files() {
		if !strings.HasPrefix(name, "two/") || !strings.Contains(name, a.ID) {
			t.Errorf("there lies %s", name)
		}
	}

	// A copy comes back from either, and a deleted one is gone only there.
	before := w.download(a.ID)
	w.ok("DELETE", "/backups/"+a.ID, "", nil)
	w.ok("DELETE", "/backups/remote/copies/"+a.ID, "", nil)
	if len(one.Files()) != 2 || len(two.Files()) != 1 {
		t.Fatalf("%d and %d files after one was deleted", len(one.Files()), len(two.Files()))
	}
	w.ok("POST", "/backups/remote/copies/"+a.ID+"."+id+"/fetch", "", nil)
	if back := w.fetched(a.ID); back.Status != statusDone || w.download(a.ID) != before || back.Remote != sentDone {
		t.Fatalf("%+v", back)
	}

	// While one takes nothing, the other one goes on, and people hear which it is.
	w.note.take()
	one.SetDown(true)
	app, err := w.st.App(t.Context(), "app_a")
	must(t, err)
	for range 3 {
		must(t, w.s.daily(context.Background(), kindApp, app, schedule{Keep: 9, Every: wholeDay}))
	}
	w.copies(func(all []copyView) bool {
		there, waiting := 0, 0
		for _, c := range all {
			if c.Place == id && c.Status == sentDone {
				there++
			}
			if c.Place == "" && c.Error != "" {
				waiting++
			}
		}
		return there == 2 && waiting == 3 // one made by hand, and the newest by itself
	})
	for end := time.Now().Add(10 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		hours.Add(7) // the next attempt is due
		w.s.poke()
		if said := w.note.take(); len(said) > 0 {
			if len(said) != 1 || said[0].Title.EN != "The storage "+placeOf(first)+" takes no backups" {
				t.Errorf("%+v", said)
			}
			break
		}
		if time.Now().After(end) {
			t.Fatal("nobody heard of it")
		}
	}
	one.SetDown(false)
	hours.Add(7)
	w.s.poke()
	w.copies(func(all []copyView) bool { return allSent(len(all))(all) })

	// Without the first one the other stays, and what is connected next becomes the first again.
	w.ok("DELETE", "/backups/remote", "", nil)
	var v struct {
		On     bool
		Places []placeView
		Copies []copyView
	}
	w.ok("GET", "/backups/remote", "", &v)
	if !v.On || len(v.Places) != 1 || v.Places[0].ID != id || *v.Places[0].Panel || len(*v.Places[0].Only) != 1 || len(v.Copies) != 2 {
		t.Errorf("%+v", v)
	}
	if n := len(one.Files()); n == 0 {
		t.Error("the files of a place that was disconnected are gone")
	}
	w.ok("PUT", "/backups/remote?place=new", `{"endpoint":"`+first.Endpoint+`","bucket":"backups","folder":"home/one","apps":true,"keep":2,`+storageKeys+`}`, nil)
	var found struct{ Found int }
	w.ok("POST", "/backups/remote/scan", "", &found)
	if r, on, err := w.s.remote(t.Context()); !on || err != nil || r.Endpoint != first.Endpoint || found.Found != len(one.Files()) {
		t.Errorf("%+v %v %v, %d found", r, on, err, found.Found)
	}
}
