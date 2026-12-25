package deploy

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/httpx"
	"github.com/boracomet/gocker/internal/runtime"
)

// Whoever deletes an app may keep its data. The engines still have it, and here people find it again.

type storeLister interface {
	StoredOf(ctx context.Context, known func(appID string) bool) (map[string][]runtime.Stored, error)
}

var _ storeLister = (*runtime.Docker)(nil)

// kept is the data of a deleted app on one machine.
type kept struct {
	AppID    string    `json:"appId"`
	App      string    `json:"app"` // "" when nobody remembers its name
	ServerID string    `json:"serverId"`
	Server   core.Text `json:"server"`
	At       int64     `json:"at"`   // when it was deleted, 0 = not known
	Size     int64     `json:"size"` // bytes, -1 = not known
	Parts    []string  `json:"parts"`
}

// keptData asks all machines. away are those that did not answer.
func (s *Service) keptData(ctx context.Context) (all []kept, away []core.Text, err error) {
	apps, err := s.st.Apps(ctx)
	if err != nil {
		return nil, nil, err
	}
	known := map[string]bool{}
	for _, a := range apps {
		known[a.ID] = true
	}
	gone, err := s.goneApps(ctx)
	if err != nil {
		return nil, nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	all, away = []kept{}, []core.Text{}
	var mu sync.Mutex
	var asking sync.WaitGroup
	for place := range s.o.Drivers.All() {
		server := core.ServerOf(place)
		drv, ok := s.o.Drivers.Get(place).(storeLister)
		if !ok || place != core.Place(core.DriverDocker, server) {
			continue
		}
		asking.Go(func() {
			found, err := drv.StoredOf(ctx, func(id string) bool {
				return known[id] || slices.ContainsFunc(gone, func(g goneApp) bool { return g.id == id && g.server == server && g.data }) // that goes by itself
			})
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				away = append(away, s.whereText(server))
			}
			for id, list := range found {
				k := kept{AppID: id, ServerID: server, Server: s.whereText(server)}
				for _, v := range list {
					k.Parts = append(k.Parts, v.Name)
					if v.Size < 0 || k.Size < 0 {
						k.Size = -1
					} else {
						k.Size += v.Size
					}
				}
				all = append(all, k)
			}
		})
	}
	asking.Wait()
	for i := range all {
		if all[i].App, all[i].At, err = s.deletedApp(ctx, all[i].AppID); err != nil {
			return nil, nil, err
		}
	}
	slices.SortFunc(all, func(a, b kept) int {
		return cmp.Or(cmp.Compare(b.At, a.At), strings.Compare(a.AppID, b.AppID), strings.Compare(a.ServerID, b.ServerID))
	})
	return all, away, nil
}

// deletedApp looks up in the audit list what an app was called and when it was deleted.
func (s *Service) deletedApp(ctx context.Context, id string) (name string, at int64, err error) {
	var raw string
	err = s.st.DB.QueryRowContext(ctx, `SELECT at, detail FROM audit_log WHERE action='app.delete' AND target_id=? ORDER BY at DESC LIMIT 1`, id).Scan(&at, &raw)
	if errors.Is(err, sql.ErrNoRows) {
		return "", 0, nil
	}
	var d struct{ Name string }
	if err == nil {
		err = json.Unmarshal([]byte(raw), &d)
	}
	return d.Name, at, err
}

func (s *Service) listKept(c *gin.Context) {
	items, away, err := s.keptData(c.Request.Context())
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, gin.H{"items": items, "away": away})
}

// keptAt finds the data of a deleted app on a machine. That of an app in the panel is never touched here.
func (s *Service) keptAt(ctx context.Context, id, server string) (drv core.Driver, names []string, err error) {
	if _, err := s.st.App(ctx, id); !errors.Is(err, core.ErrNotFound) {
		return nil, nil, cmp.Or(err, error(core.ErrNotFound))
	}
	if drv, err = s.driver(ctx, core.Place(core.DriverDocker, server)); err != nil {
		return nil, nil, err
	}
	m, ok := drv.(storer)
	if !ok {
		return nil, nil, core.ErrNotFound
	}
	if names, err = m.StoredVolumes(ctx, id); err == nil && len(names) == 0 {
		err = core.ErrNotFound
	}
	return drv, names, err
}

func (s *Service) deleteKept(c *gin.Context) {
	ctx, id, server := c.Request.Context(), c.Param("id"), c.Query("server")
	drv, names, err := s.keptAt(ctx, id, server)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	name, _, err := s.deletedApp(ctx, id)
	for _, n := range names {
		err = errors.Join(err, drv.RemoveVolume(context.WithoutCancel(ctx), id, n))
	}
	if err != nil {
		httpx.Fail(c, plain(err, "delete_failed", core.T("Not everything could be deleted. Please try again.", "Her şey silinemedi. Lütfen yeniden deneyin.")))
		return
	}
	s.o.Audit.Record(ctx, httpx.User(c), "kept.delete", "app", id, map[string]any{"name": name, "server": s.serverName(server)})
	httpx.OK(c, nil)
}

var errKeptStop = core.Conflict("stop_first", core.T(
	"Stop this app first. What it has stored so far is replaced, and it must not write meanwhile.",
	"Önce bu uygulamayı durdurun. Şimdiye kadar sakladıkları değiştirilir ve bu sırada yazmaması gerekir."))

// useKept copies the data of a deleted app into another app. The kept data stays until somebody deletes it.
func (s *Service) useKept(c *gin.Context) {
	var b struct {
		ServerID string `json:"serverId"`
		To       string `json:"to"`
	}
	if !httpx.Bind(c, &b) {
		return
	}
	ctx, id := c.Request.Context(), c.Param("id")
	app, err := s.st.App(ctx, b.To)
	if err == nil {
		err = s.giveKept(ctx, id, b.ServerID, app)
	}
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	name, _, _ := s.deletedApp(ctx, id)
	s.o.Audit.Record(ctx, httpx.User(c), "kept.use", "app", app.ID, map[string]any{"name": app.Name, "from": name})
	httpx.OK(c, nil)
}

func (s *Service) giveKept(ctx context.Context, id, server string, app core.App) error {
	if app.Driver == core.DriverProcess || app.Compose.Project != "" {
		return errOnlyContainers
	}
	from, names, err := s.keptAt(ctx, id, server)
	if err != nil {
		return err
	}
	l := s.lane(app.ID)
	if err := s.acquireIdle(ctx, l); err != nil {
		return err
	}
	defer s.release(l)
	if app, err = s.st.App(ctx, app.ID); err != nil {
		return err
	}
	if app.CurrentID != "" && app.Desired != core.StateStopped {
		return errKeptStop
	}
	to, err := s.driver(ctx, app.Place())
	if err != nil {
		return err
	}
	has, err := s.everyVolume(ctx, app.ID)
	if err != nil {
		return err
	}
	if m, ok := to.(storer); ok {
		more, err := m.StoredVolumes(ctx, app.ID)
		if err != nil {
			return err
		}
		has = append(has, more...)
	}
	for _, n := range names {
		if !slices.Contains(has, n) {
			return &core.Error{Status: http.StatusConflict, Code: "no_such_storage", Message: core.Tf(
				"%s has no storage called “%s”, so it would never see this data. Give it storage with this name in its settings first.",
				"%s uygulamasının “%s” adlı bir depolaması yok, bu yüzden bu verileri hiç göremez. Önce ayarlarından bu adla bir depolama verin.", app.Name, n)}
		}
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), carryTime)
	defer cancel()
	for _, n := range names {
		if _, err := copyVolume(ctx, from, to, id, app.ID, n); err != nil {
			return plain(err, "copy_failed", core.T("The data could not be copied completely. The kept data is untouched; please try again.",
				"Veriler tam olarak kopyalanamadı. Saklanan verilere dokunulmadı; lütfen yeniden deneyin."))
		}
	}
	return nil
}
