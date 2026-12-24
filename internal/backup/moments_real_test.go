package backup

import (
	"bytes"
	"context"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/runtime"
)

// TestRealMoments takes real databases back in time. It runs in CI only:
//
//	GOCKER_DUMP_TEST=1 go test -run TestRealMoments ./internal/backup/
func TestRealMoments(t *testing.T) {
	if os.Getenv("GOCKER_DUMP_TEST") != "1" {
		t.Skip("set GOCKER_DUMP_TEST=1 to use the real engine of this machine")
	}
	for _, c := range []struct{ image, folder string }{
		{"postgres:18-alpine", "/var/lib/postgresql"},
		{"postgres:14", "/var/lib/postgresql/data"},        // with the tools of Debian
		{"postgres:13-alpine", "/var/lib/postgresql/data"}, // the oldest one that we promise
	} {
		t.Run(strings.ReplaceAll(c.image, ":", "-"), func(t *testing.T) {
			t.Parallel()
			w := newWorld(t)
			drv := runtime.NewDocker(runtime.DockerOptions{Dir: t.TempDir()})
			var log bytes.Buffer
			image, err := drv.Pull(t.Context(), c.image, &log)
			if err != nil {
				t.Fatalf("%v\n%s", err, &log)
			}
			id := "app_" + strings.NewReplacer(":", "", "-", "").Replace(c.image)
			app := w.app(id, core.StateRunning, map[string]map[string]string{"data": {}})
			_, err = w.st.DB.Exec(`UPDATE apps SET template_id = ? WHERE id = ?`, momentEngine, app.ID)
			must(t, err)
			app.TemplateID, app.Port, app.MemoryMB = momentEngine, 5432, 1024
			env := []core.EnvVar{{Key: "POSTGRES_DB", Value: "app"}, {Key: "POSTGRES_USER", Value: "app"}, {Key: "POSTGRES_PASSWORD", Value: `p'a"s\s $x`}}
			vols := []core.Volume{{Name: "data", Path: c.folder}}
			in, err := drv.Start(t.Context(), core.InstanceSpec{App: app, DeploymentID: app.CurrentID, Artifact: image, Env: env, Volumes: vols})
			must(t, err)
			t.Cleanup(func() {
				_ = drv.Remove(context.Background(), in.ID)
				_ = drv.RemoveVolume(context.Background(), app.ID, "data")
			})
			w.s.o.Drivers.Set(core.DriverDocker, drv)
			w.s.tm.stall, w.s.tm.look, w.s.tm.late = 2*time.Minute, 200*time.Millisecond, 2*time.Second
			w.dep.spare = core.InstanceSpec{App: app, DeploymentID: app.CurrentID, Artifact: image, Env: env}

			sql := func(q string) string {
				t.Helper()
				var out bytes.Buffer
				code, err := drv.Exec(t.Context(), in.ID, core.ExecSpec{
					Cmd: []string{"psql", "-h", "127.0.0.1", "-U", "app", "-d", "app", "-XAtq", "-v", "ON_ERROR_STOP=1", "-c", q}, Stdout: &out, Stderr: &out})
				must(t, err)
				if code != 0 {
					t.Fatalf("%s\nended with %d: %s", q, code, &out)
				}
				return strings.TrimSpace(out.String())
			}
			ready := func() {
				t.Helper()
				for end, inARow := time.Now().Add(3*time.Minute), 0; inARow < 3; time.Sleep(time.Second) { // the first start restarts itself once
					code, err := drv.Exec(t.Context(), in.ID, core.ExecSpec{Cmd: []string{"pg_isready", "-h", "127.0.0.1", "-U", "app", "-d", "app"}})
					if inARow++; err != nil || code != 0 {
						if inARow = 0; time.Now().After(end) {
							t.Fatal("it does not start")
						}
					}
				}
			}
			look := func() *history {
				t.Helper()
				w.s.followOnce(t.Context())
				h, err := w.s.historyOf(app.ID)
				must(t, err)
				h.jobs.Wait()
				if v := w.moments(); v.Problem != "" {
					t.Fatal(v.Problem)
				}
				return h
			}
			now := func() int64 {
				ms, err := strconv.ParseInt(sql(`SELECT floor(extract(epoch FROM clock_timestamp()) * 1000)::bigint`), 10, 64)
				must(t, err)
				return ms
			}
			// until waits until a moment can be brought back.
			until := func(at int64) {
				t.Helper()
				for end := time.Now().Add(time.Minute); ; time.Sleep(time.Second) {
					look()
					if spans := w.moments().Spans; len(spans) > 0 && spans[len(spans)-1].Until >= at {
						return
					} else if time.Now().After(end) {
						t.Fatalf("%+v does not get to %d", spans, at)
					}
				}
			}
			const names = `SELECT coalesce(string_agg(name, ',' ORDER BY name), '') FROM t`
			back := func(at int64, want string) {
				t.Helper()
				w.ok("POST", "/backups/moments/"+app.ID, `{"back":true,"at":`+strconv.FormatInt(at, 10)+`}`, nil)
				for _, v := range w.idle().Items {
					if v.Status != statusDone || strings.Contains(v.Error, "sorun") {
						t.Fatalf("%+v", v)
					}
				}
				if got := sql(names); got != want {
					t.Fatalf("%q came back instead of %q", got, want)
				}
			}

			ready()
			sql(`CREATE TABLE t (name text); INSERT INTO t VALUES ('one')`)
			w.ok("PUT", "/backups/moments/"+app.ID, `{"days":7}`, nil)
			look()
			if sql(`SELECT count(*) FROM pg_replication_slots`) != "1" {
				t.Fatal("the database does not keep its log for us")
			}
			sql(`INSERT INTO t VALUES ('two')`)
			time.Sleep(time.Second)
			two := now()
			time.Sleep(time.Second)
			// Several files of the log, and the database may throw old ones away.
			sql(`CREATE TABLE big AS SELECT g, repeat('x', 200) AS x FROM generate_series(1, 200000) g`)
			sql(`CHECKPOINT`)
			look()
			sql(`DELETE FROM t; INSERT INTO t VALUES ('wrong')`)
			sql(`CREATE DATABASE other`)
			time.Sleep(time.Second)
			wrong := now()
			until(wrong)
			back(two, "one,two")
			back(wrong, "wrong")

			// Its power fails; afterwards the same history goes on.
			must(t, drv.Stop(t.Context(), in.ID, 0))
			_, err = drv.StartExisting(t.Context(), in.ID)
			must(t, err)
			ready()
			sql(`UPDATE t SET name = 'after'`)
			time.Sleep(time.Second)
			after := now()
			until(after)
			if v := w.moments(); len(v.Spans) != 1 {
				t.Errorf("%+v", v.Spans)
			}
			sql(`DROP TABLE t`)
			h := look()
			var a struct{ Item view }
			w.ok("POST", "/backups/moments/"+app.ID, `{"at":`+strconv.FormatInt(after, 10)+`}`, &a)
			if v := w.item(a.Item.ID); v.Status != statusDone {
				t.Fatalf("%+v", v)
			}
			w.ok("POST", "/backups/"+a.Item.ID+"/restore", `{}`, nil)
			w.idle()
			if got := sql(names); got != "after" {
				t.Errorf("%q", got)
			}

			w.ok("DELETE", "/backups/moments/"+app.ID, "", nil)
			w.s.followOnce(t.Context())
			for end := time.Now().Add(30 * time.Second); ; time.Sleep(time.Second) {
				if left := sql(`SELECT (SELECT count(*) FROM pg_replication_slots) || ' ' || current_setting('max_slot_wal_keep_size')`); left == "0 -1" {
					break
				} else if time.Now().After(end) {
					t.Fatalf("the database still has %q", left)
				}
			}
			if _, err := os.Stat(h.dir); err == nil {
				t.Error("the history is still on the disk")
			}
		})
	}
}
