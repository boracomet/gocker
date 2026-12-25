package backup

import (
	"context"
	"log/slog"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/httpx"
)

func (s *Service) remoteRoutes(g *gin.RouterGroup) {
	r := g.Group("/remote", httpx.Need(core.CapAll)) // the panel's own backup goes there, with every secret in it
	r.GET("", s.getRemote)
	r.PUT("", s.o.Person, s.putRemote) // copies of the whole panel go there
	r.DELETE("", s.o.Confirm, s.deleteRemote)
	r.POST("/look", s.lookRemote)
	r.POST("/scan", s.scanRemote)
	r.POST("/copies/:id/fetch", s.o.Confirm, s.fetchCopy)
	r.POST("/copies/:id/retry", s.retryCopy)
	r.POST("/copies/:id/try", s.tryCopy)
	r.DELETE("/copies/:id", s.o.Confirm, s.deleteCopy)
}

type remoteView struct {
	Endpoint  string `json:"endpoint"`
	HostKey   string `json:"hostKey"`
	Region    string `json:"region"`
	Bucket    string `json:"bucket"`
	Folder    string `json:"folder"`
	AccessKey string `json:"accessKey"`
	Apps      bool   `json:"apps"`
	Keep      int    `json:"keep"`
	Try       bool   `json:"try"`
}

type copyView struct {
	ID        string `json:"id"`
	Kind      string `json:"kind"`
	AppName   string `json:"appName"`
	Size      int64  `json:"size"`
	Status    string `json:"status"`
	Error     string `json:"error"`
	CreatedAt int64  `json:"createdAt"`
	NextAt    int64  `json:"nextAt"`
	Here      bool   `json:"here"`  // the file is on this machine too
	Tried     *tried `json:"tried"` // null when nobody has read it there yet
}

func (s *Service) getRemote(c *gin.Context) {
	ctx, p := c.Request.Context(), httpx.User(c)
	r, on, err := s.remote(ctx)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	all, err := s.sent(ctx, `ORDER BY created_at DESC, id DESC`)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	here := map[string]bool{}
	local, err := s.records(ctx, `WHERE status<>'failed'`)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	for _, b := range local {
		here[b.ID] = true
	}
	copies := make([]copyView, 0, len(all))
	for _, v := range all {
		copies = append(copies, copyView{v.ID, v.Kind, v.AppName, v.Size, v.Status, v.Error.In(p.Locale), v.CreatedAt, v.NextAt, here[v.ID], v.Tried.seen(p)})
	}
	out := gin.H{"on": on, "copies": copies}
	if on {
		out["settings"] = remoteView{r.Endpoint, r.HostKey, r.Region, r.Bucket, r.Folder, r.AccessKey, r.Apps, r.Keep, r.Try}
	}
	httpx.OK(c, out)
}

func (s *Service) putRemote(c *gin.Context) {
	var in struct {
		remoteView
		Secret     string `json:"secret"`     // "" = as it is
		Passphrase string `json:"passphrase"` // "" = as it is
	}
	if !httpx.Bind(c, &in) {
		return
	}
	ctx, p := c.Request.Context(), httpx.User(c)
	s.planning.Lock()
	defer s.planning.Unlock()
	old, on, err := s.remote(ctx)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	next := remote{Endpoint: in.Endpoint, HostKey: in.HostKey, Region: in.Region, Bucket: in.Bucket, Folder: in.Folder, AccessKey: in.AccessKey, Apps: in.Apps, Keep: in.Keep, Try: in.Try, Secret: old.Secret, Pass: old.Pass, Salt: old.Salt}
	if err := checkRemote(&next); err != nil {
		httpx.Fail(c, err)
		return
	}
	if in.Secret = strings.TrimSpace(in.Secret); in.Secret != "" {
		next.Secret = s.st.Box.Seal(settingRemote+":secret", in.Secret)
	} else if next.Secret == "" || next.Endpoint != old.Endpoint || next.HostKey != old.HostKey || next.AccessKey != old.AccessKey { // never sign for another address with a key that nobody typed again
		httpx.Fail(c, core.Bad("secret", "bad_secret", askSecret(next)))
		return
	}
	switch {
	case in.Passphrase != "" && len([]rune(in.Passphrase)) < minPassphrase:
		httpx.Fail(c, shortPassphrase())
		return
	case in.Passphrase != "":
		next.Pass, next.Salt = s.st.Box.Seal(settingRemote+":pass", in.Passphrase), newSalt()
	case next.Pass == "":
		httpx.Fail(c, core.Bad("passphrase", "no_passphrase", core.T("Choose a passphrase. The copies are encrypted with it before they leave this machine.", "Bir parola seçin. Kopyalar bu makineden çıkmadan önce onunla şifrelenir.")))
		return
	}
	if err := s.try(ctx, next); err != nil {
		slog.Warn("backup: storage not accepted", "err", err)
		httpx.Fail(c, err)
		return
	}
	if err := s.st.SetSetting(ctx, settingRemote, next); err != nil {
		httpx.Fail(c, err)
		return
	}
	_, err = s.st.DB.ExecContext(ctx, `UPDATE remote_copies SET next_at=0 WHERE status=?`, sentWaiting)
	logIf("waiting copies not hurried", err)
	s.audit(ctx, p, "backup.storage", "", map[string]any{"endpoint": next.Endpoint, "bucket": next.Bucket, "new": !on})
	s.poke()
	httpx.OK(c, nil)
}

func askSecret(r remote) core.Text {
	if r.isBox() {
		return core.T("Type the password.", "Parolayı yazın.")
	}
	return core.T("Type the secret key.", "Gizli anahtarı yazın.")
}

// lookRemote shows how a computer proves itself, so that somebody can compare it before a password is sent there.
func (s *Service) lookRemote(c *gin.Context) {
	var in struct {
		Endpoint string `json:"endpoint"`
	}
	if !httpx.Bind(c, &in) {
		return
	}
	addr, err := boxAddr(strings.TrimRight(strings.TrimSpace(in.Endpoint), "/"))
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	key, err := lookAt(c.Request.Context(), addr)
	if err != nil {
		httpx.Fail(c, storageError(err))
		return
	}
	httpx.OK(c, gin.H{"hostKey": key})
}

// deleteRemote forgets the storage. The files in it stay, and with the same settings a scan finds them again.
func (s *Service) deleteRemote(c *gin.Context) {
	ctx := c.Request.Context()
	s.planning.Lock()
	defer s.planning.Unlock()
	if err := s.drop(ctx, settingRemote); err != nil {
		httpx.Fail(c, err)
		return
	}
	if _, err := s.st.DB.ExecContext(ctx, `DELETE FROM remote_copies`); err != nil {
		httpx.Fail(c, err)
		return
	}
	s.audit(ctx, httpx.User(c), "backup.storage_off", "", nil)
	httpx.OK(c, nil)
}

func (s *Service) scanRemote(c *gin.Context) {
	n, err := s.scan(c.Request.Context())
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, gin.H{"found": n})
}

func (s *Service) copyOf(c *gin.Context) (sent, bool) {
	v, err := s.sentOne(c.Request.Context(), c.Param("id"))
	if err != nil {
		httpx.Fail(c, err)
		return v, false
	}
	return v, true
}

func (s *Service) fetchCopy(c *gin.Context) {
	v, ok := s.copyOf(c)
	if !ok {
		return
	}
	ctx, p := context.WithoutCancel(c.Request.Context()), httpx.User(c)
	switch old, err := s.record(ctx, v.ID); {
	case err == nil && old.Status != statusFailed:
		httpx.Fail(c, errAlreadyHere)
		return
	case err == nil:
		if err := s.forget(ctx, v.ID); err != nil {
			httpx.Fail(c, err)
			return
		}
	}
	select {
	case s.upload <- struct{}{}:
	default:
		httpx.Fail(c, errBusy)
		return
	}
	r := &record{ID: v.ID, Kind: v.Kind, AppID: v.AppID, File: v.File, Status: statusRunning, From: textFetched, CreatedBy: p.UserID, CreatedAt: v.CreatedAt}
	end := s.hold(r.ID)
	done := func() { end(); <-s.upload }
	if err := s.insert(ctx, *r); err != nil {
		done()
		httpx.Fail(c, err)
		return
	}
	if !s.launch(func(ctx context.Context) {
		defer done()
		err := s.fetch(ctx, v, r)
		bg := context.WithoutCancel(ctx)
		if err == nil {
			r.Status = statusDone
			if err = s.settle(bg, r); err == nil {
				_, err = s.st.DB.ExecContext(bg, `UPDATE backups SET app_id=? WHERE id=?`, r.AppID, r.ID)
			}
		}
		v.Error = core.Text{}
		if err != nil {
			slog.Warn("backup: copy not brought back", "backup", v.ID, "err", err)
			v.Error = messageOf(err)
			logIf("file not removed", s.removeFile(*r), "backup", r.ID)
			logIf("entry not removed", s.forget(bg, r.ID), "backup", r.ID)
		}
		logIf("result of the copy not saved", s.saveSent(bg, v))
	}) {
		logIf("entry not removed", s.forget(ctx, r.ID))
		done()
		httpx.Fail(c, errClosing)
		return
	}
	s.audit(ctx, p, "backup.fetch", v.ID, map[string]any{"kind": v.Kind, "app": v.AppName})
	httpx.OK(c, nil)
}

// tryCopy reads a copy in the storage to its end and keeps nothing of it.
func (s *Service) tryCopy(c *gin.Context) {
	v, ok := s.copyOf(c)
	if !ok {
		return
	}
	ctx := c.Request.Context()
	to, on, err := s.remote(ctx)
	switch {
	case err == nil && !on:
		err = errNoRemote
	case err == nil && v.Status != sentDone:
		err = errNotReady
	}
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	select {
	case s.upload <- struct{}{}:
	default:
		httpx.Fail(c, errBusy)
		return
	}
	end := s.hold(v.ID)
	done := func() { end(); <-s.upload }
	if !s.launch(func(ctx context.Context) {
		defer done()
		s.openCopy(ctx, to, v)
	}) {
		done()
		httpx.Fail(c, errClosing)
		return
	}
	s.audit(ctx, httpx.User(c), "backup.try_copy", v.ID, map[string]any{"kind": v.Kind, "app": v.AppName})
	httpx.OK(c, nil)
}

func (s *Service) retryCopy(c *gin.Context) {
	v, ok := s.copyOf(c)
	if !ok {
		return
	}
	if v.Status != sentDone {
		v.Status, v.Attempts, v.NextAt, v.Error = sentWaiting, 0, 0, core.Text{}
		if err := s.saveSent(c.Request.Context(), v); err != nil {
			httpx.Fail(c, err)
			return
		}
		s.poke()
	}
	httpx.OK(c, nil)
}

func (s *Service) deleteCopy(c *gin.Context) {
	v, ok := s.copyOf(c)
	if !ok {
		return
	}
	ctx := c.Request.Context()
	if s.held(v.ID) {
		httpx.Fail(c, errInUse)
		return
	}
	to, on, err := s.remote(ctx)
	if err == nil && !on {
		err = errNoRemote
	}
	if err == nil {
		b, berr := s.depot(to, s.tm.retry)
		if err = berr; err == nil {
			err = storageError(b.Delete(ctx, to.key(v.File)))
		}
	}
	if err == nil {
		err = s.dropSent(context.WithoutCancel(ctx), v.ID)
	}
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	s.audit(ctx, httpx.User(c), "backup.delete_copy", v.ID, map[string]any{"kind": v.Kind, "app": v.AppName})
	httpx.OK(c, nil)
}
