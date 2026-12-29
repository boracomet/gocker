package gitsrc

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/shirou/gopsutil/v4/disk"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/httpx"
	"github.com/boracomet/gocker/internal/store"
)

// Code that people send themselves, as a folder or a packed file. Each upload is kept as one .tar.gz until its app
// gets newer code. One that no app uses is removed after a day.

const (
	uploadsAtOnce = 4
	uploadWaits   = 24 * time.Hour // for an app to be made from it
	uploadsKept   = 20             // of one person, while no app uses them
	uploadSilence = time.Minute    // a sender that sends nothing for this long is given up
	uploadSuffix  = ".tar.gz"
	diskReserve   = 256 << 20 // always left free, because a full disk also stops the apps
)

var (
	errUploadGone = core.Conflict("upload_gone", core.T(
		"The code you sent is not here any more: it was used already or waited for more than a day. Please send it again.",
		"Gönderdiğiniz kod artık burada değil: ya kullanıldı ya da bir günden uzun bekledi. Lütfen yeniden gönderin."))
	errCodeMissing = core.Conflict("code_missing", core.T(
		"The code of this app is not on this machine any more, for example because the panel was restored from a backup. Send the folder again.",
		"Bu uygulamanın kodu artık bu makinede değil; örneğin panel bir yedekten geri yüklenmiş olabilir. Klasörü yeniden gönderin."))
	errUploadStopped = core.Bad("file", "upload_stopped", core.T(
		"The connection ended before everything had arrived. Please try again.",
		"Her şey ulaşmadan bağlantı kesildi. Lütfen yeniden deneyin."))
	errNoRoom = core.Unavailable("disk_full", core.T(
		"There is not enough free space on this machine for these files.",
		"Bu makinede bu dosyalar için yeterli boş yer yok."))
)

// Upload is code somebody sent.
type Upload struct {
	ID        string `json:"id"`
	Name      string `json:"name"` // of the folder or file
	Size      int64  `json:"size"` // as it is kept, compressed
	Files     int    `json:"files"`
	CreatedAt int64  `json:"createdAt"`
}

var _ core.CodeKeeper = (*Service)(nil)

func (s *Service) uploadPath(id string) string { return filepath.Join(s.uploadDir, id+uploadSuffix) }

// receiveUpload takes a zip or tar file as the request's body. ?appId= names the app that will get new code; without
// it the code is for a new app.
func (s *Service) receiveUpload(c *gin.Context) {
	ctx, p := c.Request.Context(), httpx.User(c)
	rc := http.NewResponseController(c.Writer)
	up, seen, err := s.takeUpload(ctx, p, uploadRequest{
		name: c.Query("name"), appID: c.Query("appId"), asIs: c.Query("asIs") == "1", size: c.Request.ContentLength,
		body: &patient{r: c.Request.Body, rc: rc},
	})
	if err != nil {
		// A browser may only show our answer once it has sent everything, so the rest of a smaller file is still read.
		_ = rc.SetReadDeadline(time.Now().Add(10 * time.Second))
		_, _ = io.CopyN(io.Discard, c.Request.Body, 64<<20)
		httpx.Fail(c, err)
		return
	}
	_ = rc.SetReadDeadline(time.Time{})
	if !httpx.Still(c) {
		httpx.Fail(c, core.ErrForbidden)
		return
	}
	s.audit.Record(ctx, p, "code.upload", "app", c.Query("appId"), map[string]any{"name": up.Name, "size": up.Size})
	found, problem := s.recognise(ctx, up.ID, "")
	notes := []core.Text{}
	if seen.envFile {
		notes = append(notes, core.T(
			"The .env file is not put into the app. Its values belong under Variables.",
			".env dosyası uygulamaya konmaz. İçindeki değerlerin yeri Değişkenler bölümüdür."))
	}
	if seen.packages {
		notes = append(notes, core.T(
			"The folder node_modules was left out. Gocker installs the packages itself.",
			"node_modules klasörü dışarıda bırakıldı. Paketleri Gocker kendisi kurar."))
	}
	if seen.ignored > 0 {
		notes = append(notes, core.Tf(
			"Files left out because .gitignore names them: %d", ".gitignore'da yazdığı için dışarıda bırakılan dosya sayısı: %d", seen.ignored))
	}
	// The .env file goes back to the person who sent it and nowhere else: it is neither stored nor logged.
	httpx.OK(c, gin.H{"item": up, "found": found, "problem": problem, "notes": notes, "env": seen.env})
}

// inspectUpload looks at another folder of code that no app uses yet.
func (s *Service) inspectUpload(c *gin.Context) {
	sub, err := cleanDir(c.Query("dir"))
	if err == nil {
		err = s.Waiting(c.Request.Context(), c.Param("id"), httpx.User(c).UserID)
	}
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	found, problem := s.recognise(c.Request.Context(), c.Param("id"), sub)
	httpx.OK(c, gin.H{"found": found, "problem": problem})
}

// recognise tells what kind of project an upload is. Not knowing it is no failure: the person fills in the settings.
func (s *Service) recognise(ctx context.Context, id, sub string) (*Detected, core.Text) {
	if s.detect == nil {
		return nil, core.Text{}
	}
	ctx, cancel := context.WithTimeout(ctx, inspectTime)
	defer cancel()
	select {
	case s.inspector <- struct{}{}:
		defer func() { <-s.inspector }()
	case <-ctx.Done():
		return nil, core.ErrTooMany.Message
	}
	d, err := s.lookInto(ctx, sub, func(dir string, o treeOptions) (treeNotes, error) {
		f, _, err := openFile(s.uploadPath(id))
		if err != nil {
			return treeNotes{}, errUploadGone.With(err)
		}
		defer f.Close()
		return extract(f, dir, o)
	})
	if err != nil {
		return nil, httpx.Message(err)
	}
	return &d, core.Text{}
}

type uploadRequest struct {
	name, appID string
	asIs        bool
	size        int64 // -1 = unknown
	body        io.Reader
}

// mayUpload: new code decides what an app runs, just like its settings.
func (s *Service) mayUpload(ctx context.Context, p *core.Principal, appID string) (app core.App, err error) {
	if appID == "" {
		if !p.Can(core.CapAppsCreate) {
			return app, core.ErrForbidden
		}
		return app, nil
	}
	if app, err = s.store.App(ctx, appID); err != nil {
		return app, err
	}
	switch l := p.LevelOn(app); {
	case l < core.LevelView:
		return app, core.ErrNotFound
	case l < core.LevelManage || (app.OnMachine() && !p.Can(core.CapHostRun)):
		return app, core.ErrForbidden
	case app.Source != core.SourceUpload:
		return app, core.ErrNotSent
	}
	return app, nil
}

func (s *Service) takeUpload(ctx context.Context, p *core.Principal, r uploadRequest) (up Upload, seen cleaned, err error) {
	app, err := s.mayUpload(ctx, p, r.appID)
	if err != nil {
		return up, seen, err
	}
	if s.uploadDir == "" {
		return up, seen, errDiskWrite.With(errors.New("no data folder"))
	}
	if r.size > maxTreeBytes {
		return up, seen, errUploadBig
	}
	select {
	case s.uploads <- struct{}{}:
		defer func() { <-s.uploads }()
	default:
		return up, seen, core.ErrTooMany
	}
	if err := os.MkdirAll(s.uploadDir, 0o700); err != nil {
		return up, seen, errDiskWrite.With(err)
	}
	if u, err := disk.Usage(s.uploadDir); err == nil && u.Free < 2*uint64(max(r.size, 0))+diskReserve { // what arrives and what is kept
		return up, seen, errNoRoom
	}
	s.TidyUploads(ctx)

	up = Upload{ID: core.NewID("code"), Name: oneLine(strings.TrimSpace(r.name), 100), CreatedAt: core.Now()}
	if up.Name == "" {
		up.Name = "code"
	}
	raw, tidy := s.uploadPath(up.ID)+".part", s.uploadPath(up.ID)+".new"
	s.arriving(up.ID, true)
	defer s.arriving(up.ID, false)
	defer func() {
		for _, name := range []string{raw, tidy} {
			if rerr := os.Remove(name); rerr != nil && !errors.Is(rerr, fs.ErrNotExist) {
				logWarn("temporary file not removed", name, rerr)
			}
		}
	}()
	if err := saveBody(raw, r.body); err != nil {
		return up, seen, err
	}
	if seen, err = cleanFile(raw, tidy, sending{asIs: r.asIs, root: app.RootDir}); err != nil {
		return up, seen, err
	}
	fi, err := os.Stat(tidy)
	if err == nil {
		err = os.Rename(tidy, s.uploadPath(up.ID))
	}
	if err != nil {
		return up, seen, errDiskWrite.With(err)
	}
	up.Size, up.Files = fi.Size(), seen.files
	_, err = s.store.DB.ExecContext(ctx, `INSERT INTO uploads (id, name, size, files, created_by, created_at) VALUES (?, ?, ?, ?, ?, ?)`,
		up.ID, up.Name, up.Size, up.Files, p.UserID, up.CreatedAt)
	if err != nil {
		return up, seen, errors.Join(err, os.Remove(s.uploadPath(up.ID)))
	}
	return up, seen, nil
}

// saveBody writes at most what Gocker accepts.
func saveBody(name string, body io.Reader) error {
	f, err := os.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return errDiskWrite.With(err)
	}
	src := &readErr{r: body}
	n, err := io.Copy(f, io.LimitReader(src, maxTreeBytes+1))
	err = errors.Join(err, f.Close())
	switch {
	case src.err != nil:
		return errUploadStopped.With(src.err)
	case err != nil:
		return errDiskWrite.With(err)
	case n > maxTreeBytes:
		return errUploadBig
	}
	return nil
}

func cleanFile(from, to string, how sending) (cleaned, error) {
	in, size, err := openFile(from)
	if err != nil {
		return cleaned{}, errDiskWrite.With(err)
	}
	defer in.Close()
	out, err := os.OpenFile(to, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return cleaned{}, errDiskWrite.With(err)
	}
	seen, err := cleanUp(in, size, out, how)
	if cerr := out.Close(); err == nil && cerr != nil {
		err = errDiskWrite.With(cerr)
	}
	return seen, err
}

// patient reads a body of any length. httpx gives a request one minute for all of it; here every piece gets that long.
type patient struct {
	r  io.Reader
	rc *http.ResponseController
}

func (p *patient) Read(b []byte) (int, error) {
	_ = p.rc.SetReadDeadline(time.Now().Add(uploadSilence))
	return p.r.Read(b)
}

// Waiting implements core.CodeKeeper.
func (s *Service) Waiting(ctx context.Context, uploadID, userID string) error {
	var waits bool
	err := s.store.DB.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM uploads WHERE id = ? AND created_by = ? AND app_id IS NULL)`, uploadID, userID).Scan(&waits)
	if err == nil && !waits {
		return errUploadGone
	}
	return err
}

// Give implements core.CodeKeeper.
func (s *Service) Give(ctx context.Context, uploadID, userID, appID string) error {
	err := s.store.Tx(ctx, func(tx *sql.Tx) error {
		r, err := tx.ExecContext(ctx, `UPDATE uploads SET app_id = ? WHERE id = ? AND created_by = ? AND app_id IS NULL`, appID, uploadID, userID)
		if err != nil {
			return err
		}
		if n, err := r.RowsAffected(); err != nil || n == 0 {
			return errors.Join(err, errUploadGone)
		}
		_, err = tx.ExecContext(ctx, `DELETE FROM uploads WHERE app_id = ? AND id <> ?`, appID, uploadID)
		return err
	})
	if store.IsForeignKey(err) { // the app was deleted a moment ago
		return core.ErrNotFound.With(err)
	}
	if err == nil {
		s.TidyUploads(ctx)
	}
	return err
}

// codeOf opens the code of an app.
func (s *Service) codeOf(ctx context.Context, appID string) (up Upload, f *os.File, err error) {
	for try := 0; ; try++ {
		err := s.store.DB.QueryRowContext(ctx, `SELECT id, name, size, files FROM uploads WHERE app_id = ?`, appID).Scan(&up.ID, &up.Name, &up.Size, &up.Files)
		if errors.Is(err, sql.ErrNoRows) {
			return up, nil, errCodeMissing
		}
		if err != nil {
			return up, nil, err
		}
		if f, _, err = openFile(s.uploadPath(up.ID)); err == nil {
			return up, f, nil
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return up, nil, err
		}
		if try == 1 { // the first time newer code may just have taken its place
			return up, nil, errCodeMissing.With(err)
		}
	}
}

// Copy implements core.CodeKeeper.
func (s *Service) Copy(ctx context.Context, fromApp, toApp, userID string) error {
	up, f, err := s.codeOf(ctx, fromApp)
	if err != nil {
		return err
	}
	defer f.Close()
	up.ID, up.CreatedAt = core.NewID("code"), s.now().UnixMilli()
	s.arriving(up.ID, true)
	defer s.arriving(up.ID, false)
	if err = saveBody(s.uploadPath(up.ID), f); err == nil {
		_, err = s.store.DB.ExecContext(ctx, `INSERT INTO uploads (id, app_id, name, size, files, created_by, created_at) VALUES (?, ?, ?, ?, ?, ?, ?)`,
			up.ID, toApp, up.Name, up.Size, up.Files, userID, up.CreatedAt)
	}
	if err != nil {
		if gone := os.Remove(s.uploadPath(up.ID)); !errors.Is(gone, fs.ErrNotExist) {
			err = errors.Join(err, gone)
		}
	}
	return err
}

// Unpack implements core.CodeKeeper.
func (s *Service) Unpack(ctx context.Context, appID, dir string, log io.Writer) (core.Commit, error) {
	up, f, err := s.codeOf(ctx, appID)
	if err != nil {
		return core.Commit{}, err
	}
	defer f.Close()
	say(log, core.Tf("Unpacking %s, files: %d", "%s açılıyor, dosya sayısı: %d", up.Name, up.Files))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return core.Commit{}, errDiskWrite.With(err)
	}
	if _, err := extract(f, dir, fullTree); err != nil {
		if errors.Is(err, errTreeDamaged) {
			err = errCodeMissing.With(err)
		}
		return core.Commit{}, err
	}
	return core.Commit{Message: up.Name}, ctx.Err()
}

func (s *Service) arriving(id string, on bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if on {
		s.coming[id] = true
	} else {
		delete(s.coming, id)
	}
}

// TidyUploads implements core.CodeKeeper: it removes code nobody made an app from, and files no app needs any more.
func (s *Service) TidyUploads(ctx context.Context) {
	if s.uploadDir == "" {
		return
	}
	ctx = context.WithoutCancel(ctx)
	// The files are listed first: one that comes later belongs to an entry this may not know yet.
	files, err := os.ReadDir(s.uploadDir)
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			logWarn("sent code not listed", s.uploadDir, err)
		}
		return
	}
	s.mu.Lock()
	coming := make(map[string]bool, len(s.coming))
	for id := range s.coming {
		coming[id] = true
	}
	s.mu.Unlock()
	_, err = s.store.DB.ExecContext(ctx, `DELETE FROM uploads WHERE app_id IS NULL AND (created_at < ?1
		OR (SELECT COUNT(*) FROM uploads n WHERE n.app_id IS NULL AND n.created_by = uploads.created_by AND n.created_at > uploads.created_at) >= ?2)`,
		s.now().Add(-uploadWaits).UnixMilli(), uploadsKept)
	if err != nil {
		logWarn("old uploads not removed", s.uploadDir, err)
		return
	}
	known, err := s.uploadIDs(ctx)
	if err != nil {
		logWarn("sent code not listed", s.uploadDir, err)
		return
	}
	for _, e := range files {
		id, _, _ := strings.Cut(e.Name(), ".")
		if !strings.HasPrefix(id, "code_") || known[id] || coming[id] {
			continue
		}
		// On Windows a file that is being unpacked cannot be removed; the next time does it.
		if err := os.Remove(filepath.Join(s.uploadDir, e.Name())); err != nil && !errors.Is(err, fs.ErrNotExist) {
			logWarn("sent code not removed", e.Name(), err)
		}
	}
}

func (s *Service) uploadIDs(ctx context.Context) (map[string]bool, error) {
	rows, err := s.store.DB.QueryContext(ctx, `SELECT id FROM uploads`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out[id] = true
	}
	return out, rows.Err()
}
