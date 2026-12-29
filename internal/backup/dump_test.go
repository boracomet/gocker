package backup

import (
	"encoding/base64"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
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
		case strings.HasPrefix(script, "printf %s"):
			_, _ = io.WriteString(s.Stdout, "shop")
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

func TestMySQLSchemaNamesStayWhole(t *testing.T) {
	for _, tool := range []string{"sh", "base64"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("no %s here", tool)
		}
	}
	dir := t.TempDir()
	// The client returns one encoded name per row. The dump stub exposes argv boundaries.
	must(t, os.WriteFile(filepath.Join(dir, "mariadb"), []byte(`#!/bin/sh
case "$*" in *"SELECT "*) printf '%s\n' "$SCHEMA_ROWS";; *) cat;; esac
`), 0700))
	must(t, os.WriteFile(filepath.Join(dir, "mariadb-dump"), []byte(`#!/bin/sh
while [ "$1" != -- ]; do [ "$#" -gt 0 ] || exit 1; shift; done
shift
printf '%s\0' "$@"
`), 0700))
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("MYSQL_USER", "app")
	const odd = "-cafè\nweek_2\\%`\n"
	rows := func(names ...string) string {
		for i, name := range names {
			names[i] = base64.StdEncoding.EncodeToString([]byte(name))
		}
		return strings.Join(names, "\n")
	}
	run := func(script string) (string, error) {
		out, err := exec.Command("sh", "-c", script).CombinedOutput()
		return string(out), err
	}
	t.Setenv("SCHEMA_ROWS", rows("app", odd))
	if got, err := run(mysql.dump(dumpAll)); err != nil || got != "app\x00"+odd+"\x00" {
		t.Fatalf("dump arguments: %q, %v", got, err)
	}
	// If the query ever returns a protected name, the grant step must still exclude it.
	t.Setenv("SCHEMA_ROWS", rows("app", "mysql", "Information_Schema", "performance_schema", "SYS", odd))
	want := "GRANT ALL ON `app`.* TO 'app'@'%';\nGRANT ALL ON `-cafè\nweek\\_2\\\\\\%``\n`.* TO 'app'@'%';\n"
	if got, err := run(mysql.finish); err != nil || got != want {
		t.Fatalf("grants: %q, %v", got, err)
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

// TestDumpComesBack: the backup of a database can be brought back from a storage, sent from another computer, and found
// in the folder by a panel that does not know it.
func TestDumpComesBack(t *testing.T) {
	w := newWorld(t)
	w.database("postgresql", map[string]string{"roles": "R", "shop": "rows"})
	storage(t, w, "")
	made := w.make(`{"kind":"app","appId":"app_a"}`)
	w.copies(allSent(1))
	_, _, raw, _ := w.call("owner", "GET", "/backups/"+made.ID+"/download", "", true)

	w.ok("DELETE", "/backups/"+made.ID, "", nil)
	w.ok("POST", "/backups/remote/copies/"+made.ID+"/fetch", "", nil)
	if back := w.fetched(made.ID); back.Status != statusDone || back.AppID != "app_a" {
		t.Fatalf("from the storage: %+v", back)
	}
	w.exec(`DELETE FROM backups`)
	w.s.recoverJobs(t.Context())
	if found := w.idle().Items; len(found) != 1 || found[0].Status != statusDone || found[0].AppID != "app_a" {
		t.Fatalf("in the folder: %+v", found)
	}
	// An older Gocker called it damaged. It is read again, and what is really damaged stays so.
	damaged, err := record{Note: errDamaged.Message, From: textFound}.sentences()
	if err != nil {
		t.Fatal(err)
	}
	mark := func() {
		w.exec(`UPDATE backups SET status='failed', app_id='', sha256='', created_by=?, error=?`, foundBy, damaged)
		w.s.recoverJobs(t.Context())
	}
	mark()
	if again := w.idle().Items; len(again) != 1 || again[0].Status != statusDone || again[0].AppID != "app_a" || again[0].SHA256 != made.SHA256 || strings.Contains(again[0].Error, errDamaged.Message.TR) {
		t.Fatalf("read again: %+v", again)
	}
	kept, err := w.s.record(t.Context(), w.idle().Items[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(w.s.folder, kept.File), raw[:len(raw)/2], 0o600); err != nil {
		t.Fatal(err)
	}
	mark()
	if again := w.idle().Items; len(again) != 1 || again[0].Status != statusFailed {
		t.Fatalf("damaged: %+v", again)
	}
	if status, code, _, _ := w.call("owner", "POST", "/backups/upload?appId=app_a", string(raw), true); status >= 300 {
		t.Fatalf("sent: %d %s, %d bytes", status, code, len(raw))
	}
}
