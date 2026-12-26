// Package files shows the files inside the containers of apps and lets people download, add and delete them.
package files

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/boracomet/gocker/internal/compose"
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
	Awake   core.Awake // wakes an app that sleeps, for as long as somebody uses it
}

// Service implements httpx.Module.
type Service struct{ o Options }

func New(o Options) *Service { return &Service{o} }

func (s *Service) Routes(_, api *gin.RouterGroup) {
	// Files can hold passwords and what visitors entrusted to the app, so the person has to be there, as for a terminal.
	g := api.Group("/apps/:id/files", s.o.Confirm)
	g.GET("", s.list)
	g.GET("/content", s.content)
	g.POST("/content", s.add)
	g.POST("/folders", s.addFolder)
	g.DELETE("", s.remove)
}

var (
	errNoContainer = core.Conflict("no_container", core.T(
		"This app runs directly on the machine, so there is no container to look into.",
		"Bu uygulama doğrudan makinede çalışıyor; içine bakılacak bir konteyner yok."))
	errNotRunning = core.Conflict("not_running", core.T("The app is not running. Start it and try again.", "Uygulama çalışmıyor. Başlatıp yeniden deneyin."))
	errPath       = core.Bad("path", "bad_path", core.T("Type a whole path that begins with /.", "/ ile başlayan tam bir yol yazın."))
)

type target struct {
	app  core.App
	drv  core.Filer
	id   string // of the container
	path string
	kept []string // folders in it that outlive a version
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
		drv, service := s.o.Drivers.Get(t.app.Place()), c.Query("service")
		if t.drv, ok = drv.(core.Filer); !ok {
			return errNoContainer
		}
		done, err := s.o.Awake.Keep(ctx, t.app.ID)
		if err != nil {
			return err
		}
		context.AfterFunc(ctx, done) // the request ends with the last byte of a file
		if t.app.Driver == core.DriverCompose {
			if t.app.OnMachine() && !httpx.User(c).Can(core.CapHostRun) { // the files of the machine may be in there
				return core.ErrForbidden
			}
			if service != "" && !compose.ServiceName.MatchString(service) {
				return core.ErrNotFound
			}
			part, err := drv.(core.Grouper).Part(ctx, t.app.ID, service)
			if t.id, t.kept = part.ID, part.Kept; service == "" && errors.Is(err, core.ErrNotFound) {
				err = errNotRunning
			}
			return err
		}
		if service != "" {
			return core.ErrNotFound
		}
		vols, err := s.o.Store.Volumes(ctx, t.app.ID)
		if err != nil {
			return err
		}
		t.kept = []string{}
		for _, v := range vols {
			t.kept = append(t.kept, path.Clean(v.Path))
		}
		folders, err := s.o.Store.HostFolders(ctx, t.app.ID)
		if err != nil {
			return err
		}
		for _, f := range folders { // they are not in a version either
			t.kept = append(t.kept, path.Clean(f.Path))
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
	httpx.OK(c, gin.H{"path": t.path, "items": items, "more": more, "kept": t.kept})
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
	what := map[string]any{"name": t.app.Name, "path": t.path}
	if service := c.Query("service"); service != "" {
		what["service"] = service
	}
	s.o.Audit.Record(ctx, httpx.User(c), "files.download", "app", t.app.ID, what)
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
