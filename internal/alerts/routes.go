package alerts

import (
	"context"
	"database/sql"
	"math"
	"slices"

	"github.com/gin-gonic/gin"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/httpx"
)

const (
	maxRules   = 200
	maxHistory = 50

	unknownCores = 1024 // more than any machine has, for a server that was not asked yet
)

// Routes implements httpx.Module.
func (s *Service) Routes(_, api *gin.RouterGroup) {
	api.GET("/alerts", httpx.Need(core.CapMonitoring), s.list)
	manage := api.Group("/alerts", httpx.Need(core.CapAlerts))
	manage.POST("", s.create)
	manage.PUT("/:id", s.update)
	manage.DELETE("/:id", s.remove)
}

type ruleView struct {
	rule
	Firing bool     `json:"firing"`
	Value  *float64 `json:"value"` // null while it was not measured

	Servers []serverView `json:"servers"` // the other machines, for a rule about whole machines
}

type serverView struct {
	ID     string   `json:"id"`
	Name   string   `json:"name"`
	Firing bool     `json:"firing"`
	Value  *float64 `json:"value"`
}

type eventView struct {
	RuleID     string  `json:"ruleId"`
	Metric     string  `json:"metric"`
	AppID      string  `json:"appId"`
	Server     string  `json:"server"` // the name of the machine, "" = this one
	Value      float64 `json:"value"`
	StartedAt  int64   `json:"startedAt"`
	ResolvedAt int64   `json:"resolvedAt"`
}

// visible tells which app rules a person may know about: those of apps they can view.
func (s *Service) visible(ctx context.Context, p *core.Principal) (func(appID string) bool, error) {
	apps, err := s.st.Apps(ctx)
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{"": true}
	for _, a := range apps {
		seen[a.ID] = p.LevelOn(a) >= core.LevelView
	}
	return func(id string) bool { return seen[id] }, nil
}

func (s *Service) list(c *gin.Context) {
	ctx := c.Request.Context()
	see, err := s.visible(ctx, httpx.User(c))
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.restore(ctx); err != nil {
		httpx.Fail(c, err)
		return
	}
	rules, err := s.rules(ctx)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	servers := s.servers()
	history, err := s.history(ctx, see, servers)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	views := []ruleView{}
	for _, r := range rules {
		if !see(r.AppID) {
			continue
		}
		v := ruleView{rule: r, Servers: []serverView{}}
		if st := s.state[spot{rule: r.ID}]; st != nil && r.Enabled {
			v.Firing, v.Value = st.firing, st.value
		}
		for _, m := range servers {
			if r.AppID != "" {
				break
			}
			one := serverView{ID: m.ID, Name: m.Name}
			if st := s.state[spot{r.ID, m.ID}]; st != nil && r.Enabled {
				one.Firing, one.Value = st.firing, st.value
			}
			v.Servers = append(v.Servers, one)
		}
		views = append(views, v)
	}
	httpx.OK(c, gin.H{"rules": views, "history": history})
}

func (s *Service) history(ctx context.Context, see func(string) bool, servers []core.MachineState) ([]eventView, error) {
	rows, err := s.st.DB.QueryContext(ctx, `SELECT e.rule_id, r.metric, r.app_id, e.server_id, e.value, e.started_at, e.resolved_at
		FROM alert_events e JOIN alert_rules r ON r.id = e.rule_id ORDER BY e.started_at DESC, e.id DESC LIMIT 500`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []eventView{}
	for rows.Next() && len(out) < maxHistory {
		var e eventView
		if err := rows.Scan(&e.RuleID, &e.Metric, &e.AppID, &e.Server, &e.Value, &e.StartedAt, &e.ResolvedAt); err != nil {
			return nil, err
		}
		if !see(e.AppID) {
			continue
		}
		if e.Server != "" {
			i := slices.IndexFunc(servers, func(m core.MachineState) bool { return m.ID == e.Server })
			if i < 0 {
				continue // it is not part of this panel any more
			}
			e.Server = servers[i].Name
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

type ruleInput struct {
	Metric     string  `json:"metric"`
	Threshold  float64 `json:"threshold"`
	ForSeconds int     `json:"forSeconds"`
	AppID      string  `json:"appId"`
	Enabled    bool    `json:"enabled"`
}

// read binds and checks a rule. It answers the request itself when it returns false.
func (s *Service) read(c *gin.Context) (rule, bool) {
	var in ruleInput
	if !httpx.Bind(c, &in) {
		return rule{}, false
	}
	r := rule{Metric: in.Metric, Threshold: in.Threshold, ForSeconds: in.ForSeconds, AppID: in.AppID, Enabled: in.Enabled}
	if err := s.validate(c.Request.Context(), httpx.User(c), r); err != nil {
		httpx.Fail(c, err)
		return rule{}, false
	}
	return r, true
}

func (s *Service) validate(ctx context.Context, p *core.Principal, r rule) error {
	cores := 0 // of the machines of the app
	switch r.Metric {
	case metricCPU, metricMemory, metricDisk, metricLoad:
	case metricErrors, metricSlow:
		if r.AppID == "" {
			return core.Bad("appId", "app_needed", core.T("Choose the app whose visitors this is about.", "Bunun hangi uygulamanın ziyaretçileriyle ilgili olduğunu seçin."))
		}
	default:
		return core.Bad("metric", "bad_metric", core.T("Choose one of the listed values.", "Listedeki değerlerden birini seçin."))
	}
	if r.AppID != "" {
		a, err := s.st.App(ctx, r.AppID)
		if err != nil {
			return err
		}
		if p.LevelOn(a) < core.LevelView {
			return core.ErrNotFound
		}
		if r.Metric == metricDisk || r.Metric == metricLoad {
			return core.Bad("metric", "bad_metric", core.T("This is only measured for the whole machine.", "Bu yalnızca makinenin tamamı için ölçülür."))
		}
		if aboutVisitors(r.Metric) && r.Enabled && s.unseen(ctx, a) {
			return core.Bad("metric", "visitors_elsewhere", core.T("Visitors go straight to the server of this app, so Gocker does not see them and could never warn you.", "Ziyaretçiler doğrudan bu uygulamanın sunucusuna gider; Gocker onları görmediği için sizi hiçbir zaman uyaramaz."))
		}
		if r.Metric == metricCPU {
			cores = 0
			for _, m := range machinesOf(a, append([]core.MachineState{s.here(s.now())}, s.servers()...)) {
				if m.Cores == 0 {
					cores = unknownCores
					break
				}
				cores += m.Cores
			}
		}
	}
	top := 100.0
	switch {
	case r.Metric == metricCPU && r.AppID != "":
		top = 100 * float64(cores) // 100 is one core for apps
	case r.Metric == metricLoad:
		top = 100
	case r.Metric == metricSlow:
		top = 30000
	}
	if math.IsNaN(r.Threshold) || r.Threshold < 0.1 || r.Threshold > top {
		return core.Bad("threshold", "bad_threshold", core.Tf("Enter a number between 0.1 and %.0f.", "0,1 ile %.0f arasında bir sayı girin.", top))
	}
	if r.ForSeconds < 60 || r.ForSeconds > 86400 {
		return core.Bad("forSeconds", "bad_duration", core.T("Choose a time between 1 minute and 24 hours.", "1 dakika ile 24 saat arasında bir süre seçin."))
	}
	return nil
}

// existing loads the rule of the route, hiding rules of apps the person cannot see.
func (s *Service) existing(c *gin.Context) (rule, bool) {
	ctx := c.Request.Context()
	r, err := s.rule(ctx, c.Param("id"))
	var see func(string) bool
	if err == nil {
		see, err = s.visible(ctx, httpx.User(c))
	}
	if err == nil && !see(r.AppID) {
		err = core.ErrNotFound
	}
	if err != nil {
		httpx.Fail(c, err)
		return rule{}, false
	}
	return r, true
}

func (s *Service) create(c *gin.Context) {
	r, ok := s.read(c)
	if !ok {
		return
	}
	ctx := c.Request.Context()
	s.mu.Lock()
	defer s.mu.Unlock()
	rules, err := s.rules(ctx)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	if len(rules) >= maxRules {
		httpx.Fail(c, core.Conflict("too_many_rules", core.T("There are too many warnings already. Delete one first.", "Zaten çok fazla uyarı var. Önce birini silin.")))
		return
	}
	r.ID = core.NewID("alr")
	if _, err := s.st.DB.ExecContext(ctx, `INSERT INTO alert_rules (id, metric, threshold, for_seconds, app_id, enabled, created_at) VALUES (?,?,?,?,?,?,?)`,
		r.ID, r.Metric, r.Threshold, r.ForSeconds, r.AppID, r.Enabled, core.Now()); err != nil {
		httpx.Fail(c, err)
		return
	}
	s.record(c, "alert.create", r)
	httpx.OK(c, gin.H{"item": ruleView{rule: r, Servers: []serverView{}}})
}

func (s *Service) update(c *gin.Context) {
	old, ok := s.existing(c)
	if !ok {
		return
	}
	r, ok := s.read(c)
	if !ok {
		return
	}
	r.ID = old.ID
	ctx := context.WithoutCancel(c.Request.Context())
	s.mu.Lock()
	defer s.mu.Unlock()
	other := r.Metric != old.Metric || r.AppID != old.AppID
	err := s.st.Tx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `UPDATE alert_rules SET metric=?, threshold=?, for_seconds=?, app_id=?, enabled=? WHERE id=?`,
			r.Metric, r.Threshold, r.ForSeconds, r.AppID, r.Enabled, r.ID); err != nil {
			return err
		}
		if !other {
			return nil
		}
		// The history takes its meaning from the rule. Old rows would be shown as something that never happened,
		// and to people who may not see the app they came from.
		_, err := tx.ExecContext(ctx, `DELETE FROM alert_events WHERE rule_id=?`, r.ID)
		return err
	})
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	// A firing alert keeps going when only its limit changes; otherwise it no longer means anything.
	if !r.Enabled || other {
		if err := s.closeAll(ctx, r.ID); err != nil {
			httpx.Fail(c, err)
			return
		}
	}
	s.record(c, "alert.update", r)
	httpx.OK(c, gin.H{"item": ruleView{rule: r, Servers: []serverView{}}})
}

func (s *Service) remove(c *gin.Context) {
	r, ok := s.existing(c)
	if !ok {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, err := s.st.DB.ExecContext(c.Request.Context(), `DELETE FROM alert_rules WHERE id=?`, r.ID); err != nil {
		httpx.Fail(c, err)
		return
	}
	s.forget(r.ID)
	s.record(c, "alert.delete", r)
	httpx.OK(c, nil)
}

func (s *Service) record(c *gin.Context, action string, r rule) {
	s.audit.Record(c.Request.Context(), httpx.User(c), action, "alert", r.ID,
		map[string]any{"metric": r.Metric, "threshold": r.Threshold, "forSeconds": r.ForSeconds, "appId": r.AppID, "enabled": r.Enabled})
}
