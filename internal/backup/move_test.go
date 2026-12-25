package backup

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/httpx"
	"github.com/boracomet/gocker/internal/store/storetest"
)

// putter publishes at once, like the real deployer does after a while.
type putter struct {
	*fakeDeployer
	order []string
	fail  map[string]core.Text
}

func (p *putter) Deploy(ctx context.Context, r core.DeployRequest) (*core.Deployment, error) {
	p.order = append(p.order, r.AppID+":"+r.Trigger+":"+r.CommitSHA)
	d := &core.Deployment{ID: core.NewID("dep"), AppID: r.AppID, Trigger: r.Trigger, Status: core.DeployLive, CreatedAt: core.Now()}
	if p.fail[r.AppID].EN != "" {
		d.Status, d.Error = core.DeployFailed, p.fail[r.AppID]
	}
	if err := p.st.CreateDeployment(ctx, d); err != nil {
		return nil, err
	}
	if d.Error.EN != "" {
		d.Artifact = ""
		return d, p.st.SaveDeployment(ctx, *d)
	}
	if r.AppID == "app_a" {
		p.drv.mu.Lock()
		p.drv.live = d.ID
		p.drv.mu.Unlock()
	}
	_, err := p.st.DB.ExecContext(ctx, `UPDATE apps SET current_id=?, desired='running' WHERE id=?`, d.ID, r.AppID)
	return d, err
}

type moveView struct {
	Step, Problem string
	Size          int64
	Apps, Stay    []string
	Far           int
	Arrival       *struct {
		From string
		Done bool
		Apps []struct{ ID, Name, State, Error string }
	}
}

func (w *world) move() moveView {
	w.t.Helper()
	var v moveView
	w.ok("GET", "/backups/move", "", &v)
	return v
}

func (w *world) until(what string, yes func(moveView) bool) moveView {
	w.t.Helper()
	for end := time.Now().Add(time.Minute); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		if v := w.move(); yes(v) {
			return v
		}
	}
	w.t.Fatalf("never %s: %+v", what, w.move())
	return moveView{}
}

// movable lets the module end and begin again, which only counts here.
func (w *world) movable() *atomic.Int32 {
	n := new(atomic.Int32)
	w.s.o.Again = func() { n.Add(1) }
	w.s.o.Newcomer = func(c *gin.Context, token string) bool {
		if token != "code" {
			httpx.Fail(c, errNoMove)
			return false
		}
		return true
	}
	return n
}

func (w *world) exec(q string, args ...any) {
	w.t.Helper()
	_, err := w.st.DB.Exec(q, args...)
	must(w.t, err)
}

const farKey = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIEhere"

// packed is a panel with a little of everything, whose move is ready. Its file is returned too.
func movingPanel(t *testing.T) (*world, *atomic.Int32, string) {
	w := newWorld(t)
	must(t, os.WriteFile(filepath.Join(w.dir, engineName), []byte(`{"panel":"pnl_old","pulled":["sha256:1"],"tags":{"sha256:1":["nginx"]}}`), 0o600))
	w.database("postgresql", map[string]string{"roles": "R", "shop": "rows"})
	w.app("app_web", core.StateRunning, map[string]map[string]string{"files": {"a.txt": "photo"}, "never": nil})
	delete(w.drv.vols, "app_web/never")
	w.app("app_off", core.StateStopped, map[string]map[string]string{"x": {"b": "kept"}})
	w.app("app_plain", core.StateRunning, nil)
	w.app("app_far", core.StateRunning, nil)
	w.app("app_near", core.StateRunning, nil)
	w.app("app_adopted", core.StateRunning, nil)
	w.exec(`UPDATE deployments SET commit_sha='c0ffee', artifact='img:1' WHERE id='dep_app_web'`)
	w.exec(`UPDATE apps SET driver='compose', compose='{"project":"legacy"}' WHERE id='app_adopted'`)
	for id, server := range map[string]string{"app_far": "srv_far", "app_near": "srv_near"} {
		w.exec(`UPDATE apps SET server_id=? WHERE id=?`, server, id)
		w.exec(`UPDATE deployments SET server_id=? WHERE app_id=?`, server, id)
	}
	w.exec(`UPDATE apps SET driver='compose' WHERE id='app_far'`)
	w.exec(`INSERT INTO deployments (id, app_id, number, status, trigger, artifact, trial, created_at) VALUES ('dep_trial', 'app_plain', 9, 'trial', 'manual', 'img:9', 1, 1)`)
	w.exec(`INSERT INTO app_trials (app_id, deployment_id, key_enc, percent, started_at) VALUES ('app_plain', 'dep_trial', '', 5, 1)`)
	w.exec(`UPDATE deployments SET artifact='compose/app_far/dep_app_far' WHERE id='dep_app_far'`)
	must(t, os.MkdirAll(filepath.Join(w.dir, "compose", "app_far"), 0o700))
	must(t, os.WriteFile(filepath.Join(w.dir, "compose", "app_far", "dep_app_far.json"), []byte(`{}`), 0o600))
	must(t, os.WriteFile(filepath.Join(w.dir, "compose", "app_far", "dep_app_far.tar.gz"), []byte(`files`), 0o600))
	must(t, os.MkdirAll(filepath.Join(w.dir, "uploads"), 0o700))
	for id, app := range map[string]any{"code_plain": "app_plain", "code_nobody": nil} {
		w.exec(`INSERT INTO uploads (id, app_id, name, size, files, created_by, created_at) VALUES (?, ?, 'blog', 4, 1, 'user_1', 1)`, id, app)
		must(t, os.WriteFile(filepath.Join(w.dir, "uploads", id+".tar.gz"), []byte("sent"), 0o600))
	}
	for id, key := range map[string]string{"srv_far": "ssh-ed25519 AAAAfar", "srv_near": farKey} {
		w.exec(`INSERT INTO servers (id, name, host, port, username, host_key, created_at) VALUES (?, ?, '203.0.113.7', 22, 'root', ?, 1)`, id, id, key)
	}
	w.openDoors()
	must(t, w.st.SetSetting(t.Context(), core.SettingBuilds, core.BuildsOn{On: "srv_near"}))
	must(t, w.st.SetSetting(t.Context(), core.SettingWall, map[string]any{"on": true, "rest": "closed", "rules": []string{}}))
	again := w.movable()
	if v := w.move(); v.Step != "" || v.Far != 2 || len(v.Stay) != 1 || len(v.Apps) != 4 {
		t.Fatalf("before: %+v", v)
	}
	if _, code, _, _ := w.call("owner", "POST", "/backups/move", `{"passphrase":"short"}`, true); code != "short_passphrase" {
		t.Fatal(code)
	}
	w.ok("POST", "/backups/move", `{"passphrase":"a long password"}`, nil)
	v := w.until("ready", func(v moveView) bool { return v.Step == "ready" || v.Problem != "" })
	if v.Problem != "" {
		t.Fatal(v.Problem)
	}
	status, _, raw, _ := w.call("owner", "GET", "/backups/move/file", "", true)
	if status != http.StatusOK || int64(len(raw)) != v.Size || strings.Contains(string(raw), "photo") {
		t.Fatalf("%d, %d of %d bytes", status, len(raw), v.Size)
	}
	return w, again, string(raw)
}

func (w *world) running() string {
	w.t.Helper()
	var out []string
	apps, err := w.st.Apps(w.t.Context())
	must(w.t, err)
	for _, a := range apps {
		if a.Desired == core.StateRunning {
			out = append(out, strings.TrimPrefix(a.ID, "app_"))
		}
	}
	slices.Sort(out)
	return strings.Join(out, " ")
}

func TestMoveCalledOff(t *testing.T) {
	w, _, _ := movingPanel(t)
	if got := w.running(); got != "adopted far near" {
		t.Errorf("while the file waits these run: %s", got)
	}
	if _, code, _, _ := w.call("owner", "POST", "/backups", `{"kind":"panel"}`, true); code != "backup_busy" {
		t.Errorf("a backup beside it: %s", code)
	}
	w.ok("DELETE", "/backups/move", "", nil)
	w.until("over", func(v moveView) bool { return v.Step == "" })
	if got := w.running(); got != "a adopted far near plain web" {
		t.Errorf("afterwards these run: %s", got)
	}
	if left, _ := filepath.Glob(filepath.Join(w.dir, "backups", workPrefix+"*")); len(left) > 0 {
		t.Errorf("left behind: %v", left)
	}
	if _, code, _, _ := w.call("owner", "GET", "/backups/move/file", "", true); code != "no_move" {
		t.Error(code)
	}
	if _, code, _, _ := w.call("keeper", "GET", "/backups/move", "", true); code != "forbidden" {
		t.Errorf("somebody without the right to everything: %s", code)
	}
}

// A move that Gocker's end interrupts is over: the next start brings the apps back.
func TestMoveInterrupted(t *testing.T) {
	w, _, _ := movingPanel(t)
	w.boot()
	w.s.recoverJobs(t.Context())
	if got := w.running(); got != "a adopted far near plain web" {
		t.Errorf("after a restart these run: %s", got)
	}
}

func TestMoveFails(t *testing.T) {
	w := newWorld(t)
	w.movable()
	w.app("app_one", core.StateRunning, map[string]map[string]string{"v": {"a": "1"}})
	w.app("app_two", core.StateRunning, map[string]map[string]string{"v": {"a": "1"}})
	w.drv.gone = true
	if _, code, _, _ := w.call("owner", "POST", "/backups/move", `{"passphrase":"a long password"}`, true); code != "containers_unavailable" || w.move().Step != "" || w.running() != "one two" {
		t.Errorf("without Docker: %s, %+v, running %s", code, w.move(), w.running())
	}
	w.exec(`UPDATE apps SET current_id=''`) // its data needs Docker too
	if _, code, _, _ := w.call("owner", "POST", "/backups/move", `{"passphrase":"a long password"}`, true); code != "containers_unavailable" {
		t.Errorf("data without Docker: %q", code)
	}
	w.exec(`UPDATE apps SET current_id='dep_' || id`)
	w.drv.gone = false
	w.drv.onRead = func(context.Context, string) (io.ReadCloser, error) {
		return nil, core.Conflict("x", core.T("Disk broken", "Disk bozuk"))
	}
	w.ok("POST", "/backups/move", `{"passphrase":"a long password"}`, nil)
	v := w.until("over", func(v moveView) bool { return v.Step == "" })
	if !strings.Contains(v.Problem, "Name of app_") || !strings.Contains(v.Problem, "Disk bozuk") || w.running() != "one two" {
		t.Errorf("%q, running %s", v.Problem, w.running())
	}
	if l := w.idle(); len(l.Items) != 0 {
		t.Errorf("a backup that never was is listed: %+v", l.Items)
	}
}

func TestMove(t *testing.T) {
	from, again, file := movingPanel(t)

	// The old panel rests before the new one begins.
	from.ok("POST", "/backups/move/rest", `{}`, nil)
	for range 400 {
		if again.Load() > 0 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	from.shutdown()
	if _, yes := Resting(from.dir); !yes || again.Load() != 1 || from.running() != "adopted far near" {
		t.Fatalf("resting %v, ended %d times, running %s", yes, again.Load(), from.running())
	}

	to := newWorld(t)
	began := to.movable()
	send := func(token, body string) string {
		req, err := http.NewRequest("POST", to.srv.URL+"/api/v1/setup/move", strings.NewReader(body))
		must(t, err)
		req.Header.Set("X-Setup-Token", token)
		res, err := http.DefaultClient.Do(req)
		must(t, err)
		defer res.Body.Close()
		var e struct{ Error struct{ Code string } }
		must(t, json.NewDecoder(res.Body).Decode(&e))
		return e.Error.Code
	}
	open := func(token, pass string) string {
		_, code, _, _ := to.call("", "POST", "/setup/move/open", `{"token":"`+token+`","passphrase":"`+pass+`"}`, false)
		return code
	}
	if send("wrong", file) != "no_move" || send("code", "something else") != "not_a_move" || open("code", "a long password") != "no_move" {
		t.Fatal("a wrong code, a wrong file or no file was taken")
	}
	if code := send("code", file); code != "" {
		t.Fatal(code)
	}
	if open("wrong", "a long password") != "no_move" || open("code", "another password") != "wrong_passphrase" || began.Load() != 0 {
		t.Fatal("opened without the code or the password")
	}
	if code := open("code", "a long password"); code != "" {
		t.Fatal(code)
	}
	for range 400 {
		if began.Load() > 0 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	to.shutdown()
	source := storetest.Source(t, filepath.Join(to.dir, dbName))
	must(t, to.st.Close())
	must(t, landWith(t.Context(), to.dir, source, []string{"ssh-rsa AAAAother", farKey}))
	if exists(filepath.Join(to.dir, arrivalFolder)) {
		t.Error("the files of the move still lie there")
	}

	to.st = openStore(t, to.dir, "")
	to.dep.st = to.st
	to.drv.exec = from.drv.exec
	put := &putter{fakeDeployer: to.dep, fail: map[string]core.Text{"app_plain": core.T("No Docker", "Docker yok")}}
	to.boot()
	to.s.o.Deployer = put
	var told []string
	to.s.o.Arrived = func(a core.App) { told = append(told, a.ID) }
	to.drv.mu.Lock()
	to.drv.vols = map[string]map[string]string{}
	to.drv.mu.Unlock()
	to.s.recoverJobs(t.Context())
	to.s.arrive(t.Context())

	v := to.move()
	if v.Arrival == nil || !v.Arrival.Done || len(v.Arrival.Apps) != 4 {
		t.Fatalf("%+v", v.Arrival)
	}
	for _, a := range v.Arrival.Apps {
		if want := map[bool]string{true: "failed", false: "done"}[a.ID == "app_plain"]; a.State != want {
			t.Errorf("%s: %s %s", a.ID, a.State, a.Error)
		}
	}
	if got := strings.Join(put.order, " "); !strings.HasPrefix(got, "app_a:arrive:") || !strings.Contains(got, "app_web:arrive:c0ffee") || strings.Contains(got, "app_off") {
		t.Errorf("published: %s", got)
	}
	if to.drv.content("app_web", "files")["a.txt"] != "photo" || to.drv.content("app_off", "x")["b"] != "kept" {
		t.Error("data is missing")
	}
	if !strings.Contains(to.dep.did(), "exec") || len(told) != 2 {
		t.Errorf("the database did not read its dump, or names not renewed: %v", told)
	}
	if got := to.running(); got != "a far near web" {
		t.Errorf("here these run: %s", got)
	}
	var adopted, servers, turn, others int
	var near, farArtifact, oldArtifact, engine string
	must(t, to.st.DB.QueryRow(`SELECT (SELECT COUNT(*) FROM apps WHERE id='app_adopted'), (SELECT COUNT(*) FROM servers), (SELECT server_id FROM apps WHERE id='app_near'),
		(SELECT artifact FROM deployments WHERE id='dep_app_far'), (SELECT artifact FROM deployments WHERE id='dep_app_web')`).Scan(&adopted, &servers, &near, &farArtifact, &oldArtifact))
	_, err := to.st.Setting(t.Context(), core.SettingTurn, &turn)
	must(t, err)
	engine = readFile(t, to.dir, engineName)
	if adopted != 0 || servers != 1 || near != "" || farArtifact == "" || oldArtifact != "" || turn != 1 || engine != `{"panel":"pnl_old","pulled":[]}` {
		t.Errorf("adopted %d, servers %d, near %q, far %q, old %q, turn %d, engine %s", adopted, servers, near, farArtifact, oldArtifact, turn, engine)
	}
	if got, want := to.doorsNow(), "db@1:25432> ssh@1:20022> ssh_far@2:20022>srv_far ssh_near@3:20022> web@1:28080> place 1> place 2>srv_far own>srv_far ren>srv_ren ren_far>srv_far ren_near>"; got != want {
		t.Errorf("doors:\n%s, want\n%s", got, want)
	}
	var builds core.BuildsOn // the new computer made the versions as a server, and goes on doing so
	if _, err := to.st.Setting(t.Context(), core.SettingBuilds, &builds); err != nil || builds.On != core.BuildsOnPanel {
		t.Errorf("versions are made on %q, %v", builds.On, err)
	}
	var wall map[string]any // the rules for the ports were made for the other machine
	if _, err := to.st.Setting(t.Context(), core.SettingWall, &wall); err != nil || wall["on"] != false || wall["rest"] != "closed" {
		t.Errorf("the firewall: %v, %v", wall, err)
	}
	var trial string // without the live version it was compared with, it is over
	var trials int
	must(t, to.st.DB.QueryRow(`SELECT status, (SELECT COUNT(*) FROM app_trials) FROM deployments WHERE id='dep_trial'`).Scan(&trial, &trials))
	if trial != core.DeployCanceled || trials != 0 {
		t.Errorf("the trial is %s, %d are left", trial, trials)
	}
	if readFile(t, to.dir, "compose", "app_far", "dep_app_far.tar.gz") != "files" {
		t.Error("the files of a project on a server did not come along")
	}
	if readFile(t, to.dir, "uploads", "code_plain.tar.gz") != "sent" {
		t.Error("the code somebody sent did not come along")
	}
	if exists(filepath.Join(to.dir, "uploads", "code_nobody.tar.gz")) {
		t.Error("code that no app uses came along")
	}
	for _, b := range to.idle().Items {
		if b.Status != statusDone {
			others++
		}
	}
	if others != 0 {
		t.Errorf("%d backups without a file are listed", others)
	}

	// What did not work is tried again when somebody asks for it; then the notice can go.
	put.fail = nil
	if _, code, _, _ := to.call("owner", "POST", "/backups/move/arrival", `{}`, true); code != "" {
		t.Error(code)
	}
	to.until("tried again", func(v moveView) bool { return v.Arrival.Done && v.Arrival.Apps[len(v.Arrival.Apps)-1].State == "done" })
	to.until("all done", func(v moveView) bool {
		for _, a := range v.Arrival.Apps {
			if a.State != "done" {
				return false
			}
		}
		return true
	})
	to.idle()
	to.ok("DELETE", "/backups/move/arrival", "", nil)
	if to.move().Arrival != nil {
		t.Error("the notice stays")
	}

	// The old panel can be woken: it is the newer one then, and its apps come back.
	was, err := Wake(t.Context(), from.dir, from.st)
	must(t, err)
	if _, still := Resting(from.dir); !was || still {
		t.Error("it still rests")
	}
	_, err = from.st.Setting(t.Context(), core.SettingTurn, &turn)
	must(t, err)
	from.boot()
	from.s.recoverJobs(t.Context())
	if got := from.running(); turn != 2 || got != "a adopted far near plain web" {
		t.Errorf("turn %d, running %s", turn, got)
	}
}
