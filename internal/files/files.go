// Package files shows the files inside the containers of apps and lets people download them.
package files

import (
	"io"
	"log/slog"
	"mime"
	"net/http"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/httpx"
	"github.com/boracomet/gocker/internal/store"
)

// Options is what New needs.
type Options struct {
	Store   *store.Store
	Drivers *core.Drivers
	Audit   core.Auditor
	Confirm gin.HandlerFunc
}

// Service implements httpx.Module.
type Service struct{ o Options }

func New(o Options) *Service { return &Service{o} }

func (s *Service) Routes(_, api *gin.RouterGroup) {
	// Files can hold passwords and what visitors entrusted to the app, so the person has to be there, as for a terminal.
	g := api.Group("/apps/:id/files", s.o.Confirm)
	g.GET("", s.list)
	g.GET("/content", s.content)
}

var (
	errNoContainer = core.Conflict("no_container", core.T(
		"This app runs directly on the machine, so there is no container to look into.",
		"Bu uygulama doğrudan makinede çalışıyor; içine bakılacak bir konteyner yok."))
	errSeveral = core.Conflict("several_containers", core.T(
		"The files of a project with several containers cannot be shown here yet. The terminal reaches each of them.",
		"Birden çok konteyneri olan projelerin dosyaları burada henüz gösterilemiyor. Terminal her birine ulaşır."))
	errNotRunning = core.Conflict("not_running", core.T("The app is not running. Start it and try again.", "Uygulama çalışmıyor. Başlatıp yeniden deneyin."))
	errPath       = core.Bad("path", "bad_path", core.T("Type a whole path that begins with /.", "/ ile başlayan tam bir yol yazın."))
)

type target struct {
	app  core.App
	drv  core.Filer
	id   string // of the container
	path string
}

func (s *Service) target(c *gin.Context) (t target, ok bool) {
	ctx := c.Request.Context()
	err := func() (err error) {
		if t.app, err = s.o.Store.App(ctx, c.Param("id")); err != nil {
			return err
		}
		switch l := httpx.User(c).LevelOn(t.app); { // who may change the app could run a version that shows its files
		case l < core.LevelView:
			return core.ErrNotFound
		case l < core.LevelManage:
			return core.ErrForbidden
		}
		p := c.DefaultQuery("path", "/")
		if !path.IsAbs(p) || len(p) > 4096 || strings.ContainsRune(p, 0) {
			return errPath
		}
		t.path = path.Clean(p)
		drv := s.o.Drivers.Get(t.app.Place())
		if t.drv, ok = drv.(core.Filer); !ok && t.app.Driver == core.DriverCompose {
			return errSeveral
		} else if !ok {
			return errNoContainer
		}
		if t.id, err = core.LiveInstance(ctx, drv, t.app); err == nil && t.id == "" {
			err = errNotRunning
		}
		return err
	}()
	if err != nil {
		httpx.Fail(c, err)
		return t, false
	}
	return t, true
}

func (s *Service) list(c *gin.Context) {
	t, ok := s.target(c)
	if !ok {
		return
	}
	ctx := c.Request.Context()
	items, more, err := t.drv.Files(ctx, t.id, t.path)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	vols, err := s.o.Store.Volumes(ctx, t.app.ID)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	kept := []string{}
	for _, v := range vols {
		kept = append(kept, path.Clean(v.Path))
	}
	httpx.OK(c, gin.H{"path": t.path, "items": items, "more": more, "kept": kept})
}

func (s *Service) content(c *gin.Context) {
	t, ok := s.target(c)
	if !ok {
		return
	}
	ctx := c.Request.Context()
	f, body, err := t.drv.ReadFile(ctx, t.id, t.path)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	defer body.Close()
	s.o.Audit.Record(ctx, httpx.User(c), "files.download", "app", t.app.ID, map[string]any{"name": t.app.Name, "path": t.path})
	name, kind := f.Name, "application/octet-stream"
	if f.Kind == core.FileFolder {
		if name == "/" {
			name = t.app.Slug
		}
		name, kind = name+".tar", "application/x-tar"
	} else {
		c.Header("Content-Length", strconv.FormatInt(f.Size, 10))
	}
	as := mime.FormatMediaType("attachment", map[string]string{"filename": strings.ToValidUTF8(name, "_")})
	if as == "" {
		as = "attachment"
	}
	c.Header("Content-Disposition", as)
	c.Header("Content-Type", kind)
	c.Header("X-Content-Type-Options", "nosniff")
	c.Header("Cache-Control", "no-store")
	if _, err := io.Copy(c.Writer, body); err != nil && ctx.Err() == nil {
		slog.Warn("download of a file broke off", "app", t.app.ID, "err", err)
		// The end of the answer cannot be sent any more, so the browser does not take a part for the whole.
		_ = http.NewResponseController(c.Writer).SetWriteDeadline(time.Now())
	}
}
