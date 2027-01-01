package backup

import (
	"context"
	"log/slog"
	"slices"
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

	Panel *bool     `json:"panel"` // left out: as it was
	Only  *[]string `json:"only"`  // with apps: these and no others, [] = all; left out: as it was
}

// placeView is a place as the page shows it.
type placeView struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	remoteView
}

func (r remote) view(apps map[string]core.App) placeView {
	panel, only := !r.NoPanel, slices.DeleteFunc(append([]string{}, r.Only...), func(id string) bool { _, there := apps[id]; return !there })
	some := r.Apps && (len(r.Only) == 0 || len(only) > 0) // or a list of deleted apps would look like all of them
	return placeView{r.ID, placeOf(r), remoteView{r.Endpoint, r.HostKey, r.Region, r.Bucket, r.Folder, r.AccessKey, some, r.Keep, r.Try, &panel, &only}}
}

type copyView struct {
	ID        string `json:"id"`
	Backup    string `json:"backup"` // its ID on this machine
	Place     string `json:"place"`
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
	places, err := s.places(ctx)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	apps, err := s.apps(ctx)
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
		copies = append(copies, copyView{v.ID, v.backup(), v.Place, v.Kind, v.AppName, v.Size, v.Status, v.Error.In(p.Locale), v.CreatedAt, v.NextAt, here[v.backup()], v.Tried.seen(p)})
	}
	views := []placeView{}
	for _, r := range places {
		views = append(views, r.view(apps))
	}
	out := gin.H{"on": len(places) > 0, "copies": copies, "places": views}
	if len(places) > 0 && places[0].ID == "" { // for programs from before there could be several
		out["settings"] = views[0].remoteView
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
	places, err := s.places(ctx)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	id := c.Query("place")
	if id == "new" {
		if id = ""; slices.ContainsFunc(places, func(r remote) bool { return r.ID == "" }) {
			id = core.NewID("plc")
		}
	} else if id != "" && !slices.ContainsFunc(places, func(r remote) bool { return r.ID == id }) {
		httpx.Fail(c, core.ErrNotFound)
		return
	}
	var old remote
	on := false
	for _, r := range places {
		if r.ID == id {
			old, on = r, true
		}
	}
	if !on && len(places) >= maxPlaces {
		httpx.Fail(c, errManyPlaces)
		return
	}
	next := remote{ID: id, Only: old.Only, NoPanel: old.NoPanel, Endpoint: in.Endpoint, HostKey: in.HostKey, Region: in.Region, Bucket: in.Bucket, Folder: in.Folder, AccessKey: in.AccessKey, Apps: in.Apps, Keep: in.Keep, Try: in.Try, Secret: old.Secret, Pass: old.Pass, Salt: old.Salt}
	if in.Panel != nil {
		next.NoPanel = !*in.Panel
	}
	if in.Only != nil {
		apps, err := s.apps(ctx)
		if err != nil {
			httpx.Fail(c, err)
			return
		}
		next.Only = slices.DeleteFunc(uniq(*in.Only), func(id string) bool { _, there := apps[id]; return !there })
		if len(*in.Only) > 0 && len(next.Only) == 0 { // or a list of deleted apps would mean all of them
			httpx.Fail(c, errNothingGoes)
			return
		}
	}
	if next.NoPanel && !next.Apps {
		httpx.Fail(c, errNothingGoes)
		return
	}
	if err := checkRemote(&next); err != nil {
		httpx.Fail(c, err)
		return
	}
	if slices.ContainsFunc(places, func(r remote) bool { return r.ID != id && r.same(next) }) {
		httpx.Fail(c, errSamePlace)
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
	if err := s.savePlace(ctx, next); err != nil {
		httpx.Fail(c, err)
		return
	}
	_, err = s.st.DB.ExecContext(ctx, `UPDATE remote_copies SET next_at=0 WHERE status=? AND place=?`, sentWaiting, id)
	logIf("waiting copies not hurried", err)
	s.audit(ctx, p, "backup.storage", "", map[string]any{"endpoint": next.Endpoint, "bucket": next.Bucket, "new": !on})
	s.poke()
	httpx.OK(c, nil)
}

func askSecret(r remote) core.Text {
	if r.signsIn() {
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
	s.showHost(c, in.Endpoint)
}

func (s *Service) showHost(c *gin.Context, endpoint string) {
	u, err := boxURL(strings.TrimRight(strings.TrimSpace(endpoint), "/"))
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	key := ""
	if u.Scheme == "sftp" {
		key, err = lookAtKey(c.Request.Context(), hostPort(u, "22"))
	} else {
		key, err = lookAtCert(c.Request.Context(), u)
	}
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
	r, err := s.place(ctx, c.Query("place"))
	if err == nil {
		err = s.dropPlace(ctx, r.ID)
	}
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	s.audit(ctx, httpx.User(c), "backup.storage_off", "", map[string]any{"endpoint": r.Endpoint, "bucket": r.Bucket})
	httpx.OK(c, nil)
}

func (s *Service) scanRemote(c *gin.Context) {
	n := 0
	to, err := s.place(c.Request.Context(), c.Query("place"))
	if err == nil {
		n, err = s.scan(c.Request.Context(), to)
	}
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
	switch old, err := s.record(ctx, v.backup()); {
	case err == nil && old.Status != statusFailed:
		httpx.Fail(c, errAlreadyHere)
		return
	case err == nil:
		if err := s.forget(ctx, v.backup()); err != nil {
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
	r := &record{ID: v.backup(), Kind: v.Kind, AppID: v.AppID, File: v.File, Status: statusRunning, From: textFetched, CreatedBy: p.UserID, CreatedAt: v.CreatedAt}
	end := s.hold(r.ID)
	done := func() { end(); <-s.upload }
	if err := s.insert(ctx, *r); err != nil {
		done()
		httpx.Fail(c, err)
		return
	}
	if !s.launch(func(ctx context.Context) {
		defer done()
		v.Error = core.Text{}
		if err := s.bringBack(ctx, v, r); err != nil {
			v.Error = messageOf(err)
		}
		logIf("result of the copy not saved", s.saveSent(context.WithoutCancel(ctx), v))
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
	to, err := s.place(ctx, v.Place)
	if err == nil && v.Status != sentDone {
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
	end := s.hold(v.backup())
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
	if s.held(v.backup()) {
		httpx.Fail(c, errInUse)
		return
	}
	to, err := s.place(ctx, v.Place)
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
