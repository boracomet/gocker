package tasks

import (
	"context"
	"database/sql"
	"errors"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/boracomet/gocker/internal/compose"
	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/httpx"
)

func (s *Service) Routes(_, api *gin.RouterGroup) {
	g := api.Group("/apps/:id/tasks")
	g.GET("", s.index)
	g.POST("", s.create)
	g.PUT("/:task", s.update)
	g.DELETE("/:task", s.delete)
	g.POST("/:task/run", s.runNow)
	g.POST("/:task/stop", s.stop)
	g.GET("/:task/runs", s.runs)
	g.GET("/:task/runs/:run", s.output)
}

// app answers with an error unless the person may change the app: who may, could run the same commands with a new version.
// From the containers of a trusted project the way to the machine is short, so those ask for more.
func (s *Service) app(c *gin.Context) (core.App, bool) {
	a, err := s.st.App(c.Request.Context(), c.Param("id"))
	if err == nil {
		switch l := httpx.User(c).LevelOn(a); {
		case l < core.LevelView:
			err = core.ErrNotFound
		case l < core.LevelManage, a.OnMachine() && !httpx.User(c).Can(core.CapHostRun):
			err = core.ErrForbidden
		}
	}
	if err != nil {
		httpx.Fail(c, err)
		return a, false
	}
	return a, true
}

func (s *Service) task(c *gin.Context) (a core.App, t task, ok bool) {
	if a, ok = s.app(c); !ok {
		return a, t, false
	}
	list, err := s.list(c.Request.Context(), `WHERE id=? AND app_id=?`, c.Param("task"), a.ID)
	if err == nil && len(list) == 0 {
		err = core.ErrNotFound
	}
	if err != nil {
		httpx.Fail(c, err)
		return a, t, false
	}
	return a, list[0], true
}

type view struct {
	task
	NextAt int64   `json:"nextAt"` // 0 when it is off
	Last   *record `json:"last"`
}

func (s *Service) view(t task) view {
	v := view{task: t}
	if c, err := parse(t.Schedule); err == nil && t.Enabled {
		if at := c.next(s.now()); !at.IsZero() {
			v.NextAt = at.UnixMilli()
		}
	}
	return v
}

func (s *Service) index(c *gin.Context) {
	a, ok := s.app(c)
	if !ok {
		return
	}
	ctx := c.Request.Context()
	list, err := s.list(ctx, `WHERE app_id=?`, a.ID)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	items := make([]view, 0, len(list))
	for _, t := range list {
		v := s.view(t)
		last, err := s.records(c, t.ID, 1)
		if err != nil {
			httpx.Fail(c, err)
			return
		}
		if len(last) > 0 {
			v.Last = &last[0]
		}
		items = append(items, v)
	}
	_, err = s.execer(a)
	httpx.OK(c, gin.H{"items": items, "possible": err == nil, "time": s.now().Format("15:04 MST")}) // the times are those of the machine
}

type input struct {
	Name     string `json:"name"`
	Command  string `json:"command"`
	Service  string `json:"service"`
	Schedule string `json:"schedule"`
	Timeout  int    `json:"timeout"`
	Enabled  bool   `json:"enabled"`
}

func (s *Service) read(c *gin.Context, a core.App) (t task, ok bool) {
	in := input{Timeout: 3600, Enabled: true}
	if !httpx.Bind(c, &in) {
		return t, false
	}
	t = task{Name: in.Name, Command: in.Command, Service: in.Service, Schedule: in.Schedule, Timeout: in.Timeout, Enabled: in.Enabled}
	if err := s.check(a, &t); err != nil {
		httpx.Fail(c, err)
		return t, false
	}
	return t, true
}

// check makes a task fit to be kept, or says what is wrong with it.
func (s *Service) check(a core.App, t *task) error {
	t.Name, t.Command, t.Schedule = strings.TrimSpace(t.Name), strings.TrimSpace(strings.ReplaceAll(t.Command, "\r\n", "\n")), strings.Join(strings.Fields(t.Schedule), " ")
	if t.Command == "" || len(t.Command) > 4000 || strings.ContainsRune(t.Command, 0) {
		return core.Bad("command", "bad_command", core.Tf("Type a command of at most %d characters.", "En fazla %d karakterlik bir komut yazın.", 4000))
	}
	if t.Name == "" {
		t.Name, _, _ = strings.Cut(t.Command, "\n")
		if r := []rune(t.Name); len(r) > 60 {
			t.Name = string(r[:59]) + "…"
		}
	}
	if len([]rune(t.Name)) > 60 || strings.ContainsFunc(t.Name, func(r rune) bool { return r < ' ' }) {
		return core.Bad("name", "bad_name", core.Tf("Use at most %d characters.", "En fazla %d karakter kullanın.", 60))
	}
	if t.Timeout < 1 || t.Timeout > 86400 {
		return core.Bad("timeout", "bad_timeout", core.T("Choose between 1 second and 24 hours.", "1 saniye ile 24 saat arasında seçin."))
	}
	switch {
	case t.Service != "" && (a.Driver != core.DriverCompose || !compose.ServiceName.MatchString(t.Service)):
		return core.Bad("service", "no_such_service", core.T("Choose one of the app's services.", "Uygulamanın servislerinden birini seçin."))
	case t.Service == "" && a.Driver == core.DriverCompose && a.Compose.Service == "":
		return errNoPart
	case t.Service == a.Compose.Service:
		t.Service = "" // so that it follows when this changes
	}
	line, err := parse(t.Schedule)
	if err != nil || len(t.Schedule) > 200 {
		return core.Bad("schedule", "bad_schedule", core.T(
			"Type five fields: minute, hour, day, month, day of the week. For example 30 3 * * * is every day at 3:30.",
			"Beş alan yazın: dakika, saat, gün, ay, haftanın günü. Örneğin 30 3 * * * her gün saat 3:30 demektir."))
	}
	if line.next(s.now()).IsZero() {
		return core.Bad("schedule", "never", core.T("This time never comes.", "Böyle bir zaman hiç gelmez."))
	}
	return nil
}

func (s *Service) create(c *gin.Context) {
	a, ok := s.app(c)
	if !ok {
		return
	}
	if _, err := s.execer(a); err != nil {
		httpx.Fail(c, err)
		return
	}
	t, ok := s.read(c, a)
	if !ok {
		return
	}
	if err := s.insert(c.Request.Context(), a, &t); err != nil {
		httpx.Fail(c, err)
		return
	}
	s.audit(c, "task.create", a, t)
	s.poke()
	httpx.OK(c, gin.H{"item": s.view(t)})
}

func (s *Service) insert(ctx context.Context, a core.App, t *task) error {
	t.ID, t.AppID, t.CreatedAt = core.NewID("tsk"), a.ID, core.Now()
	return s.st.Tx(ctx, func(tx *sql.Tx) error {
		var n int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM app_tasks WHERE app_id=?`, a.ID).Scan(&n); err != nil {
			return err
		}
		if n >= perApp {
			return core.Conflict("too_many_tasks", core.Tf("An app can have at most %d tasks.", "Bir uygulamanın en fazla %d görevi olabilir.", perApp))
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO app_tasks (`+cols+`) VALUES (?,?,?,?,?,?,?,?,?)`,
			t.ID, t.AppID, t.Name, s.st.Box.Seal(commandScope(t.ID), t.Command), t.Schedule, t.Timeout, t.Enabled, t.CreatedAt, t.Service)
		return err
	})
}

// Adopt gives an app a task it had in another panel.
func (s *Service) Adopt(ctx context.Context, p *core.Principal, a core.App, from core.Task) error {
	if _, err := s.execer(a); err != nil {
		return err
	}
	name := []rune(strings.Join(strings.Fields(from.Name), " "))
	t := task{Name: string(name[:min(len(name), 60)]), Command: from.Command, Service: from.Service, Schedule: from.Schedule, Timeout: from.Timeout, Enabled: from.Enabled}
	if err := s.check(a, &t); err != nil {
		return err
	}
	if err := s.insert(ctx, a, &t); err != nil {
		return err
	}
	s.o.Audit.Record(ctx, p, "task.create", "app", a.ID, map[string]any{"name": a.Name, "task": t.Name})
	s.poke()
	return nil
}

func (s *Service) audit(c *gin.Context, what string, a core.App, t task) {
	s.o.Audit.Record(c.Request.Context(), httpx.User(c), what, "app", a.ID, map[string]any{"name": a.Name, "task": t.Name})
}

func (s *Service) update(c *gin.Context) {
	a, old, ok := s.task(c)
	if !ok {
		return
	}
	t, ok := s.read(c, a)
	if !ok {
		return
	}
	t.ID, t.AppID, t.CreatedAt = old.ID, old.AppID, old.CreatedAt
	if _, err := s.st.DB.ExecContext(c.Request.Context(), `UPDATE app_tasks SET name=?, command_enc=?, schedule=?, timeout=?, enabled=?, service=?, next_at=0 WHERE id=?`,
		t.Name, s.st.Box.Seal(commandScope(t.ID), t.Command), t.Schedule, t.Timeout, t.Enabled, t.Service, t.ID); err != nil {
		httpx.Fail(c, err)
		return
	}
	s.audit(c, "task.update", a, t)
	s.poke()
	httpx.OK(c, gin.H{"item": s.view(t)})
}

func (s *Service) delete(c *gin.Context) {
	a, t, ok := s.task(c)
	if !ok {
		return
	}
	if _, err := s.st.DB.ExecContext(c.Request.Context(), `DELETE FROM app_tasks WHERE id=?`, t.ID); err != nil {
		httpx.Fail(c, err)
		return
	}
	s.end(t.ID)
	s.audit(c, "task.delete", a, t)
	s.poke()
	httpx.OK(c, nil)
}

// end stops a run of a task and reports whether there was one.
func (s *Service) end(id string) bool {
	s.mu.Lock()
	stop := s.busy[id]
	s.mu.Unlock()
	if stop != nil {
		stop(errByHand)
	}
	return stop != nil
}

func (s *Service) runNow(c *gin.Context) {
	a, t, ok := s.task(c)
	if !ok {
		return
	}
	id := core.NewID("run")
	if !s.start(t, true, id) {
		httpx.Fail(c, core.Conflict("task_running", core.T("This task is running right now.", "Bu görev şu anda çalışıyor.")))
		return
	}
	s.audit(c, "task.run", a, t)
	httpx.OK(c, gin.H{"run": id})
}

func (s *Service) stop(c *gin.Context) {
	a, t, ok := s.task(c)
	if !ok {
		return
	}
	if s.end(t.ID) {
		s.audit(c, "task.stop", a, t)
	}
	httpx.OK(c, nil)
}

const recordCols = `id, status, by_hand, code, problem, started_at, ended_at`

func scan(row interface{ Scan(...any) error }, more ...any) (r record, err error) {
	var why string
	if err = row.Scan(append([]any{&r.ID, &r.Status, &r.ByHand, &r.Code, &why, &r.StartedAt, &r.EndedAt}, more...)...); err == nil {
		r.Problem, err = core.ReadText(why)
	}
	return r, err
}

func (s *Service) records(c *gin.Context, id string, limit int) ([]record, error) {
	rows, err := s.st.DB.QueryContext(c.Request.Context(), `SELECT `+recordCols+` FROM task_runs WHERE task_id=? ORDER BY started_at DESC, id DESC LIMIT ?`, id, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []record{}
	for rows.Next() {
		r, err := scan(rows)
		if err != nil {
			return nil, err
		}
		r, _ = s.fresh(r, "")
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *Service) runs(c *gin.Context) {
	_, t, ok := s.task(c)
	if !ok {
		return
	}
	list, err := s.records(c, t.ID, keepRuns)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, gin.H{"item": s.view(t), "runs": list})
}

func (s *Service) output(c *gin.Context) {
	_, t, ok := s.task(c)
	if !ok {
		return
	}
	var text string
	r, err := scan(s.st.DB.QueryRowContext(c.Request.Context(), `SELECT `+recordCols+`, output FROM task_runs WHERE id=? AND task_id=?`, c.Param("run"), t.ID), &text)
	if errors.Is(err, sql.ErrNoRows) {
		err = core.ErrNotFound
	}
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	r, text = s.fresh(r, text)
	httpx.OK(c, gin.H{"run": r, "output": text})
}
