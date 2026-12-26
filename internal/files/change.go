package files

import (
	"io"
	"net/http"
	"path"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/httpx"
)

var (
	errSeveral = core.Conflict("has_copies", core.T(
		"This app runs several times at once, and every copy has files of its own. A file would only reach one of them. Set the number of copies to 1 first, or put the file in the code of the app.",
		"Bu uygulama aynı anda birden çok kez çalışıyor ve her kopyanın kendi dosyaları var. Dosya yalnızca birine ulaşırdı. Önce kopya sayısını 1 yapın ya da dosyayı uygulamanın koduna ekleyin."))
	errNoLength = &core.Error{Status: http.StatusLengthRequired, Code: "no_length", Message: core.T(
		"The program that sends this file has to say how large it is (Content-Length).",
		"Dosyayı gönderen program büyüklüğünü bildirmeli (Content-Length).")}
	errReadOnlyApp = core.Conflict("no_changes", core.T("The files of this app cannot be changed here.", "Bu uygulamanın dosyaları buradan değiştirilemez."))
)

// writable is target for changes.
func (s *Service) writable(c *gin.Context) (t target, w core.FileWriter, ok bool) {
	if t, ok = s.target(c); !ok {
		return t, nil, false
	}
	if t.app.Several() || len(t.app.Others()) > 0 {
		httpx.Fail(c, errSeveral)
		return t, nil, false
	}
	if w, ok = t.drv.(core.FileWriter); !ok {
		httpx.Fail(c, errReadOnlyApp)
	}
	who := httpx.User(c)
	httpx.StillOn(c, s.o.Store.App, t.app.ID, func(a core.App) bool {
		return who.LevelOn(a) >= core.LevelManage && (!a.OnMachine() || who.Can(core.CapHostRun)) && a.Place() == t.app.Place()
	})
	return t, w, ok
}

func (s *Service) note(c *gin.Context, t target, what, at string, size int64) {
	about := map[string]any{"name": t.app.Name, "path": at}
	if size >= 0 {
		about["size"] = size
	}
	if service := c.Query("service"); service != "" {
		about["service"] = service
	}
	s.o.Audit.Record(c.Request.Context(), httpx.User(c), what, "app", t.app.ID, about)
}

// lastLook hands out the end of an upload only when the person may still do this: a big file takes a while.
type lastLook struct {
	r    io.Reader
	left int64
	may  func() bool
}

func (l *lastLook) Read(p []byte) (int, error) {
	n, err := l.r.Read(p)
	if l.left -= int64(n); n > 0 && l.left <= 0 && !l.may() {
		return 0, core.ErrForbidden
	}
	return n, err
}

// add takes one file as the request's body, for the folder in path.
func (s *Service) add(c *gin.Context) {
	rc := http.NewResponseController(c.Writer)
	// fail answers a browser that is still sending: it may only show the answer once it has sent everything.
	fail := func() {
		_ = rc.SetReadDeadline(time.Now().Add(10 * time.Second))
		_, _ = io.CopyN(io.Discard, c.Request.Body, 64<<20)
	}
	t, w, ok := s.writable(c)
	if !ok {
		return
	}
	name, how, size := c.Query("name"), c.Query("conflict"), c.Request.ContentLength
	err := goodName(name)
	switch {
	case err != nil:
	case how != ask && how != replace:
		err = errChoice
	case size < 0:
		err = errNoLength
	}
	kept := false
	if err == nil {
		body := &lastLook{&patient{c.Request.Body, rc}, size, func() bool { return httpx.Still(c) }}
		kept, err = w.PutFile(c.Request.Context(), t.id, t.path, name, size, how == replace, body)
	}
	if err != nil {
		fail()
		httpx.Fail(c, err)
		return
	}
	_ = rc.SetReadDeadline(time.Time{})
	at := path.Join(t.path, name)
	s.note(c, t, "files.upload", at, size)
	httpx.OK(c, gin.H{"path": at, "kept": kept})
}

func (s *Service) addFolder(c *gin.Context) {
	var in struct {
		Name string `json:"name"`
	}
	if !httpx.Bind(c, &in) {
		return
	}
	if err := goodName(in.Name); err != nil {
		httpx.Fail(c, err)
		return
	}
	t, w, ok := s.writable(c)
	if !ok {
		return
	}
	kept, err := w.MakeFolder(c.Request.Context(), t.id, t.path, in.Name)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	at := path.Join(t.path, in.Name)
	s.note(c, t, "files.folder", at, -1)
	httpx.OK(c, gin.H{"path": at, "kept": kept})
}

func (s *Service) remove(c *gin.Context) {
	if c.Query("path") == "" { // "/" goes without saying only when looking
		httpx.Fail(c, errPath)
		return
	}
	t, w, ok := s.writable(c)
	if !ok {
		return
	}
	if err := w.DeleteFile(c.Request.Context(), t.id, t.path); err != nil {
		httpx.Fail(c, err)
		return
	}
	s.note(c, t, "files.delete", t.path, -1)
	httpx.OK(c, nil)
}
