package backup

import (
	"context"
	"io"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/httpx"
)

// receive takes the file of an app backup as the request's body and lists it as a backup of the app in ?appId=.
func (s *Service) receive(c *gin.Context) {
	ctx, p := c.Request.Context(), httpx.User(c)
	body := &patient{c.Request.Body, http.NewResponseController(c.Writer), s.tm.silence}
	r, app, err := s.takeIn(ctx, p, c.Query("appId"), c.Request.ContentLength, body)
	if err != nil {
		// A browser may only show our answer once it has sent everything, so the rest of a smaller file is still read.
		_ = body.rc.SetReadDeadline(time.Now().Add(10 * time.Second))
		_, _ = io.CopyN(io.Discard, c.Request.Body, 64<<20)
		httpx.Fail(c, err)
		return
	}
	_ = body.rc.SetReadDeadline(time.Time{})
	s.audit(ctx, p, "backup.upload", r.ID, map[string]any{"app": app.Name})
	httpx.OK(c, gin.H{"item": s.view(*r, app, p)})
}

func (s *Service) takeIn(ctx context.Context, p *core.Principal, appID string, size int64, body io.Reader) (*record, core.App, error) {
	app, err := s.target(ctx, p, kindApp, appID)
	if err == nil {
		err = s.full(ctx, kindApp, app.ID)
	}
	if err == nil {
		err = s.need(s.folder, uint64(max(size, 0)))
	}
	if err != nil {
		return nil, app, err
	}
	leave, ok := s.enter()
	if !ok {
		return nil, app, errClosing
	}
	defer leave()
	select {
	case s.upload <- struct{}{}:
		defer func() { <-s.upload }()
	default:
		return nil, app, errBusy
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	defer context.AfterFunc(s.base, cancel)()
	r, end, err := s.begin(ctx, kindApp, app, p.UserID, markUpload)
	if err != nil {
		return nil, app, err
	}
	defer end()
	if err = s.saveUpload(ctx, r, app, body); err != nil {
		bg := context.WithoutCancel(ctx)
		logIf("file not removed", s.removeFile(*r), "backup", r.ID)
		logIf("entry not removed", s.forget(bg, r.ID), "backup", r.ID)
	}
	return r, app, err
}

// saveUpload keeps the body when it is a whole and harmless backup that fits the app. It is checked while it arrives,
// with the same rules as before a restore, so a wrong file is refused at its beginning.
func (s *Service) saveUpload(ctx context.Context, r *record, app core.App, body io.Reader) error {
	var m *manifest
	err := s.save(r, func(w io.Writer, _ string) (err error) {
		m, err = unpack(ctx, io.TeeReader(body, w), kindApp, func(m *manifest) error {
			if m.App == nil {
				return errDamaged
			}
			// Unpacked it has to fit on this disk. That also ends small files that would grow without limit.
			if err := s.need(s.folder, m.size()); err != nil {
				return err
			}
			return s.volumesExist(ctx, app, m)
		}, func(_ manifestFile, in io.Reader) error { return checkVolume(in) })
		return err
	})
	if err != nil {
		return err
	}
	if _, err := s.st.App(ctx, app.ID); err != nil { // deleted while the file was on its way
		return err
	}
	r.Status, r.From = statusDone, textUploaded(m)
	return s.settle(ctx, r)
}

// patient reads a body of any length. httpx gives a request one minute for all of it; here every piece gets that long.
type patient struct {
	r    io.Reader
	rc   *http.ResponseController
	wait time.Duration
}

func (p *patient) Read(b []byte) (int, error) {
	_ = p.rc.SetReadDeadline(time.Now().Add(p.wait))
	n, err := p.r.Read(b)
	if err != nil && err != io.EOF {
		err = errUploadStopped.With(err)
	}
	return n, err
}
