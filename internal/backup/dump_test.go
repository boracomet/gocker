package backup

import (
	"encoding/json"
	"io"
	"os/exec"
	"slices"
	"strings"
	"testing"

	"github.com/boracomet/gocker/internal/core"
)

// database makes app_a a PostgreSQL whose databases live in this map.
func (w *world) database(engine string, holds map[string]string) core.App {
	a := w.app("app_a", core.StateRunning, map[string]map[string]string{"data": {"base/1": "raw"}})
	_, err := w.st.DB.Exec(`UPDATE apps SET template_id = ? WHERE id = ?`, engine, a.ID)
	must(w.t, err)
	a.TemplateID = engine
	w.drv.exec = func(s core.ExecSpec) int {
		env := map[string]string{}
		for _, v := range s.Env {
			k, val, _ := strings.Cut(v, "=")
			env[k] = val
		}
		script := s.Cmd[2]
		switch db := env["GOCKER_DB"]; {
		case strings.Contains(script, "SELECT datname FROM"):
			names := make([]string, 0, len(holds))
			for name := range holds {
				if name != "roles" {
					names = append(names, name)
				}
			}
			slices.Sort(names)
			_, _ = io.WriteString(s.Stdout, strings.Join(names, "\n")+"\n")
		case strings.Contains(script, "pg_dump"):
			_, _ = io.WriteString(s.Stdout, holds[db])
		case strings.Contains(script, "head -c"):
			raw, err := io.ReadAll(s.Stdin)
			if err != nil {
				return 1
			}
			if strings.Contains(string(raw), "poison") {
				_, _ = io.WriteString(s.Stderr, "ERROR: secret row 42")
				return 1
			}
			holds[db] = string(raw)
		default:
			w.t.Errorf("unknown script %s", script)
		}
		return 0
	}
	return a
}

func TestDatabaseIsNotStopped(t *testing.T) {
	w := newWorld(t)
	holds := map[string]string{"roles": "CREATE ROLE x", "app": "v1", "a b=c": "odd"}
	w.database("postgresql", holds)
	made := w.make(`{"kind":"app","appId":"app_a"}`)
	if did := w.dep.did(); strings.Contains(did, "stop") || strings.Contains(did, "read") || !strings.Contains(did, "exec") {
		t.Fatalf("it did %q", did)
	}
	if made.Status != statusDone {
		t.Fatalf("%+v", made)
	}
	raw := w.download(made.ID)
	m, err := peek(strings.NewReader(raw), kindApp)
	must(t, err)
	if m.Version != dumpVersion || m.App.Engine != "postgresql" || len(m.Files) != 3 || m.Files[0].Dump != pgRoles || m.Files[1].Dump != "a b=c" {
		show, _ := json.Marshal(m)
		t.Fatalf("%s", show)
	}

	// It goes back in without a stop, and what was there before is a backup of its own.
	holds["app"], holds["new"] = "v2", "came later"
	w.ok("POST", "/backups/"+made.ID+"/restore", `{}`, nil)
	l := w.idle()
	if holds["app"] != "v1" || holds["new"] != "came later" || len(l.Items) != 2 || strings.Contains(w.dep.did(), "stop") {
		t.Fatalf("%v %d", holds, len(l.Items))
	}

	// A database that refuses gets its earlier data again, and its words stay in the log.
	holds["app"] = "poison"
	bad := w.make(`{"kind":"app","appId":"app_a"}`)
	holds["app"], holds["a b=c"] = "v3", "changed"
	w.ok("POST", "/backups/"+bad.ID+"/restore", `{}`, nil)
	after := w.item(bad.ID)
	if holds["app"] != "v3" || holds["a b=c"] != "changed" || !strings.Contains(after.Error, "geri kondu") || strings.Contains(after.Error, "secret row") {
		t.Fatalf("%v %s", holds, after.Error)
	}
}

// A database that somebody started from its image is the same thing as one from the catalogue.
func TestDatabaseFromAnImageIsNotStopped(t *testing.T) {
	for _, c := range []struct {
		image, path string
		more        bool
		stops       bool
	}{
		{image: "postgres:16-alpine", path: "/var/lib/postgresql/data"},
		{image: "docker.io/library/postgres@sha256:0", path: "/var/lib/postgresql"},
		{image: "postgres:16", path: "/backups", stops: true}, // the data of the database is not in there
		{image: "postgres:16", path: "/var/lib/postgresql/data", more: true, stops: true},
		{image: "example.org/postgres:16", path: "/var/lib/postgresql/data", stops: true},
	} {
		w := newWorld(t)
		holds := map[string]string{"roles": "CREATE ROLE x", "app": "v1"}
		app := w.database("", holds)
		_, err := w.st.DB.Exec(`UPDATE apps SET image=? WHERE id=?`, c.image, app.ID)
		must(t, err)
		_, err = w.st.DB.Exec(`UPDATE app_volumes SET path=? WHERE app_id=?`, c.path, app.ID)
		must(t, err)
		if c.more {
			_, err = w.st.DB.Exec(`INSERT INTO app_volumes (app_id, name, path) VALUES (?, 'extra', '/extra')`, app.ID)
			must(t, err)
			w.drv.set("app_a", "extra", map[string]string{"x": "y"})
		}
		made := w.make(`{"kind":"app","appId":"app_a"}`)
		if did := w.dep.did(); made.Status != statusDone || strings.Contains(did, "stop") != c.stops {
			t.Errorf("%+v: %s, did %q", c, made.Status, did)
		}
		if c.stops {
			continue
		}
		holds["app"] = "v2"
		w.ok("POST", "/backups/"+made.ID+"/restore", `{}`, nil)
		if w.idle(); holds["app"] != "v1" {
			t.Errorf("%+v: not put back", c)
		}
	}
}

func TestDatabaseThatCannotDump(t *testing.T) {
	w := newWorld(t)
	w.database("mysql", nil)
	w.drv.exec = func(s core.ExecSpec) int { return 1 }
	made := w.make(`{"kind":"app","appId":"app_a"}`)
	m, err := peek(strings.NewReader(w.download(made.ID)), kindApp)
	must(t, err)
	if did := w.dep.did(); m.Version != formatVersion || m.Files[0].Volume != "data" || !strings.Contains(did, "stop") {
		t.Fatalf("%+v, did %q", m, did)
	}
}

func TestDumpNeedsItsDatabase(t *testing.T) {
	w := newWorld(t)
	w.database("postgresql", map[string]string{"roles": "", "app": "v1"})
	made := w.make(`{"kind":"app","appId":"app_a"}`)
	set := func(q string) {
		_, err := w.st.DB.Exec(q)
		must(t, err)
		w.ok("POST", "/backups/"+made.ID+"/restore", `{}`, nil)
	}
	_, err := w.st.DB.Exec(`UPDATE apps SET template_id = 'mysql'`)
	must(t, err)
	if _, code, _, _ := w.call("owner", "POST", "/backups/"+made.ID+"/restore", `{}`, true); code != "other_database" {
		t.Errorf("another kind of database: %s", code)
	}
	set(`UPDATE apps SET template_id = 'postgresql', desired = 'stopped'`)
	if v := w.item(made.ID); !strings.Contains(v.Error, "Önce bu uygulamayı başlatın") {
		t.Errorf("%s", v.Error)
	}
}

func TestDumpScriptsAreShell(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no shell here")
	}
	for engine, r := range engines {
		for name, script := range map[string]string{"names": r.names, "dump": r.dump("x"), "roles": r.dump(pgRoles), "load": r.load("x"), "load roles": r.load(pgRoles), "finish": r.finish, "ready": r.ready, "count": r.count} {
			if out, err := exec.Command(sh, "-n", "-c", script).CombinedOutput(); err != nil {
				t.Errorf("%s, %s: %v %s\n%s", engine, name, err, out, script)
			}
		}
	}
}

// Gocker ends while a database reads a backup: nobody may believe that all is well.
func TestDatabaseRestoreCutOff(t *testing.T) {
	w := newWorld(t)
	holds := map[string]string{"roles": "", "app": "v1"}
	a := w.database("postgresql", holds)
	made := w.make(`{"kind":"app","appId":"app_a"}`)
	var during string
	exec := w.drv.exec
	w.drv.exec = func(s core.ExecSpec) int {
		if strings.Contains(s.Cmd[2], "head -c") && during == "" {
			_ = w.st.DB.QueryRow(`SELECT value FROM settings WHERE key = ?`, settingDump+a.ID).Scan(&during)
		}
		return exec(s)
	}
	w.ok("POST", "/backups/"+made.ID+"/restore", `{}`, nil)
	w.idle()
	var left int
	must(t, w.st.DB.QueryRow(`SELECT COUNT(*) FROM settings WHERE key = ?`, settingDump+a.ID).Scan(&left))
	if !strings.Contains(during, made.ID) || !strings.Contains(during, "safety") || left != 0 {
		t.Fatalf("note %q, %d left", during, left)
	}
	_, err := w.st.DB.Exec(`INSERT INTO settings (key, value) VALUES (?, ?)`, settingDump+a.ID, during)
	must(t, err)
	must(t, w.s.tellLoading(t.Context()))
	must(t, w.st.DB.QueryRow(`SELECT COUNT(*) FROM settings WHERE key = ?`, settingDump+a.ID).Scan(&left))
	if v := w.item(made.ID); !strings.Contains(v.Error, "eksik olabilir") || left != 0 {
		t.Errorf("%q, %d left", v.Error, left)
	}
}
