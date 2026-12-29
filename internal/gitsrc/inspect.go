package gitsrc

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/httpx"
)

const inspectTime = 2 * time.Minute

// inspect looks at the code of a branch and tells what kind of project it is.
func (s *Service) inspect(c *gin.Context, r repoRow) {
	branch := c.Query("branch")
	if branch == "" {
		branch = r.DefaultBranch
	}
	sub, err := cleanDir(c.Query("dir"))
	if err == nil {
		err = checkBranch(branch)
	}
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	if s.detect == nil {
		httpx.Fail(c, core.Unavailable("inspect_unavailable", core.T("This Gocker cannot recognise projects. Please fill in the settings by hand.", "Bu Gocker projeleri tanıyamıyor. Lütfen ayarları elle doldurun.")))
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), inspectTime)
	defer cancel()
	select {
	case s.inspector <- struct{}{}:
		defer func() { <-s.inspector }()
	case <-ctx.Done():
		httpx.Fail(c, core.ErrTooMany)
		return
	}
	// A big repository takes longer to download than the server normally allows for an answer.
	_ = http.NewResponseController(c.Writer).SetWriteDeadline(time.Now().Add(inspectTime + 10*time.Second))
	d, err := s.look(ctx, r.Repo, branch, sub)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, d)
}

// tempFolder makes an empty folder for one temporary checkout.
func (s *Service) tempFolder() (string, error) {
	if s.inspectDir == "" {
		return os.MkdirTemp("", "gocker-inspect-")
	}
	s.sweep.Do(s.removeLeftovers)
	if err := os.MkdirAll(s.inspectDir, 0o700); err != nil {
		return "", err
	}
	return os.MkdirTemp(s.inspectDir, "")
}

// removeLeftovers deletes checkouts of an earlier run that was killed before it could tidy up. It runs
// once, before the first new checkout is made.
func (s *Service) removeLeftovers() {
	if s.inspectDir == "" {
		return // a shared folder: we cannot tell what is ours
	}
	if err := os.RemoveAll(s.inspectDir); err != nil {
		logWarn("temporary folders not removed", s.inspectDir, err)
	}
}

func (s *Service) look(ctx context.Context, r core.Repo, branch, sub string) (Detected, error) {
	return s.lookInto(ctx, sub, func(dir string, o treeOptions) (treeNotes, error) {
		_, p, err := s.download(ctx, r, branch, "", dir, o, func(string) {})
		return p.note, err
	})
}

// lookInto recognises the project in the folder sub of the code that fetch puts into a temporary folder.
func (s *Service) lookInto(ctx context.Context, sub string, fetch func(dir string, o treeOptions) (treeNotes, error)) (d Detected, err error) {
	tmp, err := s.tempFolder()
	if err != nil {
		return d, errDiskWrite.With(err)
	}
	defer func() {
		if rerr := os.RemoveAll(tmp); rerr != nil {
			logWarn("temporary folder not removed", tmp, rerr)
		}
	}()
	o := fullTree
	o.peek, o.under = true, sub
	note, err := fetch(tmp, o)
	if err != nil {
		return d, err
	}
	// A link in the repository may stand for the folder; it was checked to stay inside.
	dir := filepath.Join(tmp, filepath.FromSlash(sub))
	if fi, err := os.Stat(dir); err != nil || !fi.IsDir() {
		return d, core.Bad("dir", "dir_not_found", core.Tf("There is no folder “%s” in this branch.", "Bu dalda “%s” klasörü yok.", sub))
	}
	d, err = s.detect(ctx, tmp, sub)
	if err != nil {
		var known *core.Error
		if !errors.As(err, &known) {
			err = core.Unavailable("inspect_failed", core.T("We could not recognise this project. Please fill in the settings by hand.", "Bu projeyi tanıyamadık. Lütfen ayarları elle doldurun.")).With(err)
		}
		return d, err
	}
	if d.Notes == nil {
		d.Notes = []core.Text{}
	}
	if note.hidden {
		d.Notes = append(d.Notes, noteHidden)
	}
	return d, nil
}
