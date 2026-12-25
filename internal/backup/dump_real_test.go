package backup

import (
	"bytes"
	"context"
	"io"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/boracomet/gocker/internal/catalog"
	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/runtime"
)

// TestRealDumps lets real databases write their data out and read it again. It runs in CI only:
//
//	GOCKER_DUMP_TEST=1 go test -run TestRealDumps ./internal/backup/
func TestRealDumps(t *testing.T) {
	if os.Getenv("GOCKER_DUMP_TEST") != "1" {
		t.Skip("set GOCKER_DUMP_TEST=1 to use the real engine of this machine")
	}
	const pass = `p'a"s\s $x`
	const myPass = `pa"s $x` // the image of MySQL puts it into a command without marking quotes
	myEnv := func(p string) []core.EnvVar {
		return []core.EnvVar{{Key: p + "_DATABASE", Value: "app"}, {Key: p + "_USER", Value: "app"}, {Key: p + "_PASSWORD", Value: "x1"}, {Key: p + "_ROOT_PASSWORD", Value: myPass}}
	}
	mySQL := func(q string) string {
		return `export MYSQL_PWD="${MYSQL_ROOT_PASSWORD:-${MARIADB_ROOT_PASSWORD:-}}"; $(command -v mariadb || command -v mysql) -h127.0.0.1 -uroot -N -B -e "` + q + `"`
	}
	pg := func(db, q string) string {
		return `PGDATABASE='` + db + `' psql -U app -XAtq -v ON_ERROR_STOP=1 -c "` + q + `"`
	}
	mongo := func(q string) string {
		return `mongosh --quiet -u root -p "$MONGO_INITDB_ROOT_PASSWORD" --authenticationDatabase admin --eval '` + q + `'`
	}
	for _, c := range []struct {
		engine             string
		env                []core.EnvVar
		ready, fill, spoil string
		look, want         string
		tables             string
	}{
		{
			engine: "postgresql", env: []core.EnvVar{{Key: "POSTGRES_DB", Value: "app"}, {Key: "POSTGRES_USER", Value: "app"}, {Key: "POSTGRES_PASSWORD", Value: pass}},
			ready: `pg_isready -h 127.0.0.1 -U app -d app`,
			fill: pg("app", `CREATE TABLE t (a text); INSERT INTO t SELECT 'çok ' || g FROM generate_series(1, 20000) g`) + " && " + pg("app", `CREATE DATABASE \"Odd a=b\"`) +
				" && " + `psql -U app -d app -Xq -c 'CREATE ROLE reader LOGIN'`,
			spoil: pg("app", `DELETE FROM t; DROP ROLE reader`) + " && " + pg("app", `CREATE DATABASE later`),
			look:  pg("app", `SELECT (SELECT count(*) FROM t) || ' ' || (SELECT string_agg(datname, ',' ORDER BY datname) FROM pg_database WHERE NOT datistemplate) || ' ' || (SELECT count(*) FROM pg_roles WHERE rolname = 'reader')`),
			want:  "20000 Odd a=b,app,later,postgres 1", tables: "1",
		},
		{engine: "mysql", env: myEnv("MYSQL"), ready: mySQL("SELECT 1"),
			fill:  mySQL("CREATE TABLE app.t (a text); INSERT INTO app.t VALUES ('çok'),('x'); CREATE DATABASE other_one; CREATE TABLE other_one.u (b blob); INSERT INTO other_one.u VALUES (x'00ff27')"),
			spoil: mySQL("DROP TABLE app.t; DELETE FROM other_one.u"),
			look:  mySQL("SELECT CONCAT((SELECT COUNT(*) FROM app.t), ' ', (SELECT HEX(b) FROM other_one.u))"), want: "2 00FF27", tables: "2"},
		{engine: "mariadb", env: myEnv("MARIADB"), ready: mySQL("SELECT 1"),
			fill:  mySQL("CREATE TABLE app.t (a text); INSERT INTO app.t VALUES ('çok'),('x'); CREATE DATABASE other_one; CREATE TABLE other_one.u (b blob); INSERT INTO other_one.u VALUES (x'00ff27')"),
			spoil: mySQL("DROP TABLE app.t; DELETE FROM other_one.u"),
			look:  mySQL("SELECT CONCAT((SELECT COUNT(*) FROM app.t), ' ', (SELECT HEX(b) FROM other_one.u))"), want: "2 00FF27", tables: "2"},
		{engine: "mongodb", env: []core.EnvVar{{Key: "MONGO_INITDB_ROOT_USERNAME", Value: "root"}, {Key: "MONGO_INITDB_ROOT_PASSWORD", Value: pass}},
			ready: mongo(`db.runCommand({ping: 1}).ok`),
			fill:  mongo(`db.getSiblingDB("app").t.insertMany([{a: 1}, {a: 2}])`),
			spoil: mongo(`db.getSiblingDB("app").t.insertOne({a: 3})`),
			look:  mongo(`db.getSiblingDB("app").t.countDocuments()`), want: "2"},
	} {
		t.Run(c.engine, func(t *testing.T) {
			t.Parallel()
			w := newWorld(t)
			drv := runtime.NewDocker(runtime.DockerOptions{Dir: t.TempDir()})
			tpl, _ := catalog.Get(c.engine)
			var log bytes.Buffer
			image, err := drv.Pull(t.Context(), tpl.Image, &log)
			if err != nil {
				t.Fatalf("%v\n%s", err, &log)
			}
			app := w.app("app_"+c.engine, core.StateRunning, map[string]map[string]string{"data": {}})
			_, err = w.st.DB.Exec(`UPDATE apps SET template_id = ? WHERE id = ?`, c.engine, app.ID)
			must(t, err)
			app.TemplateID, app.Port, app.MemoryMB = c.engine, tpl.Port, 1024
			in, err := drv.Start(t.Context(), core.InstanceSpec{App: app, DeploymentID: app.CurrentID, Artifact: image, Env: c.env, Volumes: tpl.Volumes})
			must(t, err)
			t.Cleanup(func() {
				ctx := context.Background()
				_ = drv.Remove(ctx, in.ID)
				for _, v := range tpl.Volumes {
					_ = drv.RemoveVolume(ctx, app.ID, v.Name)
				}
			})
			w.s.o.Drivers.Set(core.DriverDocker, drv)
			w.s.tm.stall, w.s.tm.wake, w.s.tm.look = time.Minute, 3*time.Minute, time.Second
			w.dep.spare = core.InstanceSpec{App: app, DeploymentID: app.CurrentID, Artifact: image, Env: c.env}
			do := func(script string) (string, int) {
				var out bytes.Buffer
				code, err := drv.Exec(t.Context(), in.ID, core.ExecSpec{Cmd: []string{"sh", "-c", script}, Stdout: &out, Stderr: &out})
				if err != nil {
					said := []byte("nothing")
					if r, err := drv.Logs(t.Context(), in.ID, core.LogOptions{Tail: 200}); err == nil {
						said, _ = io.ReadAll(r)
						_ = r.Close()
					}
					t.Fatalf("%v\nthe last words of the database:\n%s", err, said)
				}
				return strings.TrimSpace(out.String()), code
			}
			sure := func(script string) string {
				t.Helper()
				out, code := do(script)
				if code != 0 {
					t.Fatalf("%s\nended with %d: %s", script, code, out)
				}
				return out
			}
			for end, inARow := time.Now().Add(3*time.Minute), 0; inARow < 3; time.Sleep(time.Second) { // the first start restarts itself once
				if _, code := do(c.ready); code == 0 {
					inARow++
				} else if inARow = 0; time.Now().After(end) {
					out, _ := do(c.ready)
					t.Fatal("it does not start: " + out)
				}
			}
			sure(c.fill)
			made := w.make(`{"kind":"app","appId":"app_` + c.engine + `"}`)
			if made.Status != statusDone || strings.Contains(w.dep.did(), "stop") {
				t.Fatalf("%+v", made)
			}
			if got := w.tries(made.ID); !got.OK || c.tables != "" && !strings.HasSuffix(got.Text, "Tablo: "+c.tables+".") {
				t.Errorf("a second database says: %+v", got)
			}
			sure(c.spoil)
			w.ok("POST", "/backups/"+made.ID+"/restore", `{}`, nil)
			if v := w.item(made.ID); v.Error != "" {
				t.Fatal(v.Error)
			}
			if got := sure(c.look); got != c.want {
				t.Fatalf("after the restore: %q instead of %q", got, c.want)
			}
			if c.engine == "mysql" || c.engine == "mariadb" { // the user of the app may use what came back
				sure(`export MYSQL_PWD="${MYSQL_PASSWORD:-${MARIADB_PASSWORD:-}}"; $(command -v mariadb || command -v mysql) -h127.0.0.1 -u"${MYSQL_USER:-$MARIADB_USER}" -N -B -e "SELECT COUNT(*) FROM other_one.u"`)
			}
			if n, code := do(`tail -c +1 /proc/[0-9]*/environ 2>/dev/null | tr '\0' '\n' | grep -c GOCKER_SIZE`); code == 0 {
				t.Errorf("%s commands stayed behind", n)
			}

			// The same data goes straight into another database, without a file in between.
			next := app
			next.ID = core.NewID("app")
			two, err := drv.Start(t.Context(), core.InstanceSpec{App: next, DeploymentID: app.CurrentID, Artifact: image, Env: c.env, Volumes: tpl.Volumes})
			must(t, err)
			t.Cleanup(func() {
				ctx := context.Background()
				_ = drv.Remove(ctx, two.ID)
				for _, v := range tpl.Volumes {
					_ = drv.RemoveVolume(ctx, next.ID, v.Name)
				}
			})
			side := func(id string) Side {
				return func(ctx context.Context, x core.ExecSpec) (int, error) { return drv.Exec(ctx, id, x) }
			}
			if wrote, err := Carry(t.Context(), c.engine, side(in.ID), side(two.ID), nil); err != nil || !wrote {
				t.Fatalf("straight into another one: %v %v", wrote, err)
			}
			var there bytes.Buffer
			if code, err := drv.Exec(t.Context(), two.ID, core.ExecSpec{Cmd: []string{"sh", "-c", c.look}, Stdout: &there, Stderr: &there}); err != nil || code != 0 || strings.TrimSpace(there.String()) != c.want {
				t.Fatalf("the other database has %q instead of %q: %d %v", &there, c.want, code, err)
			}

			// Damaged data is refused by the database, and what was there before comes back.
			srv, err := w.s.serverOf(t.Context(), app)
			must(t, err)
			name := dumpAll
			if c.engine == "postgresql" {
				name = "app"
			}
			bad := "this is no dump"
			if err := srv.run(t.Context(), srv.recipe.load(name), []string{"GOCKER_DB=" + name, "GOCKER_OLD=gocker_old_x", "GOCKER_SIZE=15"}, strings.NewReader(bad), io.Discard); err == nil {
				t.Error("damaged data was accepted")
			}
			if got := sure(c.look); got != c.want {
				t.Errorf("after a failed restore: %q instead of %q", got, c.want)
			}
		})
	}
}
