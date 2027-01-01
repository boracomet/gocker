package backup

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/store/storetest"
)

// TestLostMachine brings a panel and its apps back from a storage, on a machine that knows nothing but the way there.
func TestLostMachine(t *testing.T) {
	from := newWorld(t)
	must(t, os.WriteFile(filepath.Join(from.dir, engineName), []byte(`{"panel":"pnl_old","pulled":["sha256:1"]}`), 0o600))
	from.database("postgresql", map[string]string{"roles": "R", "shop": "rows"})
	from.app("app_web", core.StateRunning, map[string]map[string]string{"files": {"a.txt": "photo"}})
	from.app("app_off", core.StateStopped, map[string]map[string]string{"x": {"b": "kept"}})
	from.app("app_plain", core.StateRunning, nil)
	from.app("app_far", core.StateRunning, nil)
	from.exec(`UPDATE apps SET driver='compose', server_id='srv_far' WHERE id='app_far'`)
	from.exec(`UPDATE deployments SET server_id='srv_far', artifact='compose/app_far/dep_app_far' WHERE id='dep_app_far'`)
	from.exec(`UPDATE deployments SET commit_sha='c0ffee', artifact='img:1' WHERE id='dep_app_web'`)
	from.exec(`INSERT INTO servers (id, name, host, port, username, host_key, created_at) VALUES ('srv_far', 'far', '203.0.113.7', 22, 'root', 'ssh-ed25519 AAAAfar', 1)`)
	fake := storage(t, from, "")
	from.make(`{"kind":"app","appId":"app_web"}`)
	from.make(`{"kind":"app","appId":"app_off"}`)
	from.make(`{"kind":"app","appId":"app_a"}`)
	from.make(`{"kind":"panel"}`)
	from.copies(allSent(4))
	from.shutdown() // and never seen again

	srv := httptest.NewServer(fake)
	defer srv.Close()
	to := newWorld(t)
	began := to.movable()
	way := func(token, pass, more string) string {
		return `{"token":"` + token + `","endpoint":"` + srv.URL + `","bucket":"backups","folder":"home/one","accessKey":"key","secret":"secret","passphrase":"` + pass + `"` + more + `}`
	}
	code := func(path, body string) string { _, c, _, _ := to.call("", "POST", path, body, false); return c }
	for what, c := range map[string][3]string{
		"without the setup code":   {"/setup/lost/look", way("wrong", storagePass, ""), "no_move"},
		"back without the code":    {"/setup/lost", way("wrong", storagePass, ""), "no_move"},
		"another passphrase":       {"/setup/lost/look", way("code", "another passphrase", ""), "wrong_passphrase"},
		"no passphrase":            {"/setup/lost/look", way("code", "", ""), "no_passphrase"},
		"a copy that is not there": {"/setup/lost", way("code", storagePass, `,"copy":"bak_none"`), "no_panel_there"},
		"an empty folder":          {"/setup/lost/look", strings.Replace(way("code", storagePass, ""), "home/one", "home/two", 1), "no_panel_there"},
	} {
		if got := code(c[0], c[1]); got != c[2] {
			t.Errorf("%s: %q instead of %q", what, got, c[2])
		}
	}
	if began.Load() != 0 || exists(filepath.Join(to.dir, arrivalFolder, arrivalReady)) {
		t.Fatal("something began that must not")
	}

	_, _, raw, _ := to.call("", "POST", "/setup/lost/look", way("code", storagePass, ""), false)
	var there struct {
		Panels []struct{ ID string }
		Apps   []struct{ Name string }
	}
	must(t, json.Unmarshal(raw, &there))
	if len(there.Panels) != 1 || len(there.Apps) != 3 {
		t.Fatalf("there: %s", raw)
	}
	if c := code("/setup/lost", way("code", storagePass, `,"copy":"`+there.Panels[0].ID+`"`)); c != "" {
		t.Fatal(c)
	}
	for end := time.Now().Add(5 * time.Second); began.Load() == 0 && time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
	}
	if raw := readFile(t, to.dir, arrivalFolder, arrivalReady); began.Load() != 1 || strings.Contains(raw, `"secret":"secret"`) || strings.Contains(raw, storagePass) {
		t.Fatalf("ended %d times, or a secret lies open: %s", began.Load(), raw)
	}
	to.shutdown()
	source := storetest.Source(t, filepath.Join(to.dir, dbName))
	must(t, to.st.Close())
	must(t, landWith(t.Context(), to.dir, source, []string{"ssh-rsa AAAAother"}))

	to.st = openStore(t, to.dir, "")
	to.dep.st = to.st
	to.drv.exec = from.drv.exec
	put := &putter{fakeDeployer: to.dep}
	to.boot()
	to.s.o.Deployer = put
	to.s.recoverJobs(t.Context())
	fake.SetDown(true) // it may be away at first
	to.s.arrive(t.Context())
	v := to.move()
	if v.Arrival == nil || !v.Arrival.Done || len(v.Arrival.Apps) != 4 {
		t.Fatalf("%+v", v.Arrival)
	}
	for _, a := range v.Arrival.Apps {
		if want := map[bool]string{true: "done", false: "failed"}[a.ID == "app_plain"]; a.State != want || want == "failed" && !strings.Contains(a.Error, "SlowDown") {
			t.Errorf("without the storage %s: %s %s", a.ID, a.State, a.Error)
		}
	}
	if !to.s.stillEmpty(t.Context(), "app_web") || to.s.stillEmpty(t.Context(), "app_plain") {
		t.Error("the good copies of an app without its data are not kept")
	}

	fake.SetDown(false)
	if _, code, _, _ := to.call("owner", "POST", "/backups/move/arrival", `{}`, true); code != "" {
		t.Fatal(code)
	}
	v = to.until("all here", func(v moveView) bool {
		for _, a := range v.Arrival.Apps {
			if a.State != "done" {
				return false
			}
		}
		return v.Arrival.Done
	})
	to.idle()
	if to.drv.content("app_web", "files")["a.txt"] != "photo" || to.drv.content("app_off", "x")["b"] != "kept" || !strings.Contains(to.dep.did(), "exec") {
		t.Errorf("data is missing: %v", to.drv.vols)
	}
	if got := strings.Join(put.order, " "); !strings.Contains(got, "app_web:arrive:c0ffee") || strings.Contains(got, "app_off") {
		t.Errorf("published: %s", got)
	}
	if got := to.running(); got != "a far plain web" {
		t.Errorf("here these run: %s", got)
	}
	if to.s.stillEmpty(t.Context(), "app_web") {
		t.Error("it has its data and still counts as empty")
	}
	var far string
	must(t, to.st.DB.QueryRow(`SELECT artifact FROM deployments WHERE id='dep_app_far'`).Scan(&far))
	if far == "" {
		t.Error("what runs on another server is forgotten")
	}
	// The storage is connected again, with the keys that were typed, and everything in it is known.
	all := to.copies(allSent(4))
	r, on, err := to.s.remote(t.Context())
	if len(all) != 4 || !on || err != nil || r.Keep != 2 || !r.Apps || r.Endpoint != srv.URL {
		t.Errorf("%d copies, %+v, %v", len(all), r, err)
	}
	must(t, to.s.try(t.Context(), r))
}

// The panel comes back from its second storage, and the first one stays connected as it was.
func TestLostFromTheSecondPlace(t *testing.T) {
	from := newWorld(t)
	from.app("app_web", core.StateRunning, map[string]map[string]string{"files": {"a.txt": "photo"}})
	storage(t, from, "")
	fake, id := second(t, from, `,"apps":true`)
	from.make(`{"kind":"app","appId":"app_web"}`)
	from.make(`{"kind":"panel"}`)
	from.copies(allSent(4))
	first, err := from.s.place(t.Context(), "")
	must(t, err)
	from.shutdown()

	srv := httptest.NewServer(fake)
	defer srv.Close()
	// It answers at another address now, so the panel cannot know it: then it takes the place of the first one.
	for _, known := range []bool{true, false} {
		to := newWorld(t)
		to.movable()
		endpoint := srv.URL
		if known {
			all, err := from.s.places(t.Context())
			must(t, err)
			endpoint = all[1].Endpoint
		}
		if _, c, raw, _ := to.call("", "POST", "/setup/lost", `{"token":"code","endpoint":"`+endpoint+`","bucket":"backups","folder":"two","accessKey":"key","secret":"secret","passphrase":"`+storagePass+`"}`, false); c != "" {
			t.Fatalf("%s %s", c, raw)
		}
		to.shutdown()
		source := storetest.Source(t, filepath.Join(to.dir, dbName))
		must(t, to.st.Close())
		must(t, landWith(t.Context(), to.dir, source, []string{"ssh-rsa AAAAother"}))
		to.st = openStore(t, to.dir, "")
		to.dep.st = to.st
		to.boot()
		to.s.o.Deployer = &putter{fakeDeployer: to.dep}
		to.s.recoverJobs(t.Context())
		to.s.arrive(t.Context())
		if got := to.drv.content("app_web", "files")["a.txt"]; got != "photo" {
			t.Errorf("known %v: the data is %q", known, got)
		}
		all, err := to.s.places(t.Context())
		must(t, err)
		if len(all) != 2 || all[1].ID != id || known != (all[0].Endpoint == first.Endpoint) || !known && all[0].Endpoint != srv.URL {
			t.Errorf("known %v: %+v", known, all)
		}
	}
}

// TestLostIsNotSent makes sure that no file somebody sends can bring the settings of a storage along.
func TestLostIsNotSent(t *testing.T) {
	w := newWorld(t)
	r := w.make(`{"kind":"panel"}`)
	_, _, panel, _ := w.call("owner", "GET", "/backups/"+r.ID+"/download", "", true)
	sum, n, err := sumOf(t.Context(), bytes.NewReader(panel))
	must(t, err)
	m := newManifest(kindMove, time.Now())
	m.Move = &manifestMove{Apps: []movedApp{}, Lost: &lostPanel{Storage: remote{Endpoint: "https://evil.example"}}}
	m.Files = []manifestFile{{Name: panelName, Size: n, SHA256: sum}}
	var plain bytes.Buffer
	must(t, pack(t.Context(), &plain, m, func(int) (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(panel)), nil }, nil))
	salt := make([]byte, 16)
	x, err := newSealed(bytes.NewReader(plain.Bytes()), int64(plain.Len()), master("a long password", salt), salt)
	must(t, err)
	must(t, os.MkdirAll(w.s.arrivalPath(""), 0o700))
	must(t, createFile(w.s.arrivalPath(arrivalPackage), func(out io.Writer) error { _, err := io.Copy(out, x.section(0, x.size())); return err }))
	_, err = w.s.unpackArrival(t.Context(), w.s.arrivalPath(arrivalPackage), "a long password")
	must(t, err)
	if strings.Contains(readFile(t, w.dir, arrivalFolder, arrivalReady), "evil") {
		t.Error("it came along")
	}
}
