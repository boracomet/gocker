package backup

import (
	"cmp"
	"context"
	"errors"
	"io"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/httpx"
	"github.com/boracomet/gocker/internal/s3"
	"github.com/boracomet/gocker/internal/secret"
	"github.com/boracomet/gocker/internal/store"
)

// A machine is gone, and only the copies in the storage are left. On a new machine the first page takes the way to that
// storage: the panel's own copy comes back like one that moved, and then every app gets its newest copy.

// lostPanel is what the manifest of such an arrival says besides that of a move.
type lostPanel struct {
	Storage remote `json:"storage"` // sealed with the key of the panel that comes back
}

var (
	errNoPanelThere = core.Conflict("no_panel_there", core.T(
		"There is no copy of a panel in this place. Check the bucket and the folder.",
		"Burada bir panel kopyası yok. Alanı (bucket) ve klasörü kontrol edin."))
	errOthersCopy = core.Conflict("others_copy", core.T(
		"The app in this copy does not match the app listed for it in storage.",
		"Bu kopyadaki uygulama, depolamada bu kopya için listelenen uygulamayla eşleşmiyor."))
)

func (s *Service) lostRoutes(open *gin.RouterGroup) {
	open.POST("/setup/lost/host", s.lostHost)
	open.POST("/setup/lost/look", s.lostLook)
	open.POST("/setup/lost", s.lostBack)
}

// wayBack is what somebody types to get there.
type wayBack struct {
	Token      string `json:"token"`
	Endpoint   string `json:"endpoint"`
	HostKey    string `json:"hostKey"`
	Region     string `json:"region"`
	Bucket     string `json:"bucket"`
	Folder     string `json:"folder"`
	AccessKey  string `json:"accessKey"`
	Secret     string `json:"secret"`
	Passphrase string `json:"passphrase"`
	Copy       string `json:"copy"` // the one of the panel to take, "" = the newest
}

// remote checks what was typed. The secrets are sealed with the key of this still empty panel.
func (in *wayBack) remote(box *secret.Box) (remote, error) {
	r := remote{Endpoint: in.Endpoint, HostKey: in.HostKey, Region: in.Region, Bucket: in.Bucket, Folder: in.Folder, AccessKey: in.AccessKey, Apps: true, Keep: 14}
	if err := checkRemote(&r); err != nil {
		return r, err
	}
	in.Secret = strings.TrimSpace(in.Secret)
	if in.Secret == "" {
		return r, core.Bad("secret", "bad_secret", askSecret(r))
	}
	if in.Passphrase == "" {
		return r, core.Bad("passphrase", "no_passphrase", core.T("Type the passphrase of the copies.", "Kopyaların parolasını yazın."))
	}
	r.Secret, r.Pass, r.Salt = box.Seal(settingRemote+":secret", in.Secret), box.Seal(settingRemote+":pass", in.Passphrase), newSalt()
	return r, nil
}

func (s *Service) lostHost(c *gin.Context) {
	var in struct {
		Token    string `json:"token"`
		Endpoint string `json:"endpoint"`
	}
	if httpx.Bind(c, &in) && s.newcomer(c, in.Token) {
		s.showHost(c, in.Endpoint)
	}
}

// there lists the copies in a storage, the newest first: those of the panel, and the newest of each app by its short name.
func (s *Service) there(ctx context.Context, to remote) (panels []sent, apps map[string]sent, err error) {
	b, err := s.depot(to, s.tm.retry)
	if err != nil {
		return nil, nil, err
	}
	prefix := ""
	if to.Folder != "" {
		prefix = to.Folder + "/"
	}
	all, err := b.List(ctx, prefix, maxScanned)
	if err != nil {
		return nil, nil, storageError(err)
	}
	apps = map[string]sent{}
	for _, o := range all {
		c, slug, ok := copyIn(o, prefix)
		switch {
		case !ok:
		case slug == "":
			panels = append(panels, c)
		case c.CreatedAt >= apps[slug].CreatedAt:
			apps[slug] = c
		}
	}
	slices.SortFunc(panels, func(a, b sent) int { return cmp.Or(cmp.Compare(b.CreatedAt, a.CreatedAt), strings.Compare(b.ID, a.ID)) })
	return panels, apps, nil
}

// copyIn reads from its name what a file in the storage is.
func copyIn(o s3.Object, prefix string) (c sent, slug string, ok bool) {
	file, ok := strings.CutSuffix(strings.TrimPrefix(o.Key, prefix), sealSuffix)
	if !ok || !filePattern.MatchString(file) {
		return c, "", false
	}
	slug, mark, id := nameParts(file)
	if id == "" {
		return c, "", false
	}
	c = sent{ID: id, Kind: kindPanel, File: file, Size: o.Size, Status: sentDone, CreatedAt: o.Modified.UnixMilli(), Auto: mark == markDaily}
	if at, ok := fileTime(file); ok {
		c.CreatedAt = at.UnixMilli()
	}
	if slug != "" {
		c.Kind, c.AppName = kindApp, slug
	}
	return c, slug, true
}

// opens tells a wrong passphrase from a damaged file, which shows only while the first piece is read.
func opens(err error) error {
	if errors.Is(err, errWrongPassphrase) {
		return errWrongPassphrase.With(err)
	}
	return err
}

// lostLook tells what there is to come back, and proves that the passphrase opens it.
func (s *Service) lostLook(c *gin.Context) {
	var in wayBack
	if !httpx.Bind(c, &in) || !s.newcomer(c, in.Token) {
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), time.Minute)
	defer cancel()
	to, err := in.remote(s.st.Box)
	var panels []sent
	var apps map[string]sent
	if err == nil {
		panels, apps, err = s.there(ctx, to)
	}
	if err == nil && len(panels) == 0 {
		err = errNoPanelThere
	}
	if err == nil {
		err = opens(s.withCopy(ctx, to, panels[0], func(plain io.Reader) error { _, err := peek(plain, kindPanel); return err }))
	}
	if err != nil {
		slog.Warn("backup: nothing could be brought back from a storage", "err", err)
		httpx.Fail(c, err)
		return
	}
	type one struct {
		ID        string `json:"id,omitempty"`
		Name      string `json:"name,omitempty"`
		Size      int64  `json:"size"`
		CreatedAt int64  `json:"createdAt"`
	}
	out := struct {
		Panels []one `json:"panels"`
		Apps   []one `json:"apps"`
	}{[]one{}, []one{}}
	for _, v := range panels {
		out.Panels = append(out.Panels, one{ID: v.ID, Size: v.Size, CreatedAt: v.CreatedAt})
	}
	for slug, v := range apps {
		out.Apps = append(out.Apps, one{Name: slug, Size: v.Size, CreatedAt: v.CreatedAt})
	}
	slices.SortFunc(out.Apps, func(a, b one) int { return strings.Compare(a.Name, b.Name) })
	httpx.OK(c, out)
}

// lostBack fetches the panel and checks it. When all is well this one starts again as that panel.
func (s *Service) lostBack(c *gin.Context) {
	var in wayBack
	if !httpx.Bind(c, &in) || !s.newcomer(c, in.Token) {
		return
	}
	to, err := in.remote(s.st.Box)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	if !s.tryTake() {
		httpx.Fail(c, errBusy)
		return
	}
	defer s.give()
	m, err := s.fetchLost(context.WithoutCancel(c.Request.Context()), to, in)
	if err != nil {
		slog.Warn("backup: the panel could not be brought back from a storage", "err", err)
		logIf("files not removed", os.RemoveAll(filepath.Join(s.o.DataDir, arrivalFolder)))
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, gin.H{"from": m.Move.From, "apps": len(m.Move.Apps)})
	time.AfterFunc(s.tm.leave, s.o.Again)
}

// fetchLost leaves everything ready for Land.
func (s *Service) fetchLost(ctx context.Context, to remote, in wayBack) (*manifest, error) {
	panels, copies, err := s.there(ctx, to)
	if err != nil {
		return nil, err
	}
	at := slices.IndexFunc(panels, func(c sent) bool { return in.Copy == "" || c.ID == in.Copy })
	if at < 0 {
		return nil, errNoPanelThere
	}
	folder := s.arrivalPath(arrivalNew)
	if err := errors.Join(os.RemoveAll(filepath.Join(s.o.DataDir, arrivalFolder)), os.MkdirAll(folder, 0o700)); err != nil {
		return nil, err
	}
	if err := s.need(folder, 3*uint64(max(panels[at].Size, 0))); err != nil { // it is unpacked beside itself to look into it
		return nil, err
	}
	name := filepath.Join(folder, panelName)
	if err := s.withCopy(ctx, to, panels[at], func(plain io.Reader) error {
		return createFile(name, func(w io.Writer) error { _, err := io.Copy(&roomWriter{s: s, w: w}, plain); return err })
	}); err != nil {
		return nil, opens(err)
	}
	m := newManifest(kindMove, time.UnixMilli(panels[at].CreatedAt))
	m.Move = &manifestMove{From: placeOf(to), Apps: []movedApp{}, Lost: &lostPanel{}}
	if m.Move.Apps, m.Move.Lost.Storage, err = s.readLost(ctx, name, to, in, copies); err != nil {
		return nil, err
	}
	f, err := os.Open(name)
	if err != nil {
		return nil, err
	}
	sum, n, err := sumOf(ctx, f)
	_ = f.Close()
	if err != nil {
		return nil, err
	}
	m.Files = []manifestFile{{Name: panelName, Size: n, SHA256: sum}}
	return &m, s.setReady(&m)
}

// placeOf names a storage in a few words.
func placeOf(to remote) string {
	host := to.Endpoint
	if u, err := url.Parse(to.Endpoint); err == nil && u.Host != "" {
		host = u.Hostname()
	}
	return strings.Trim(strings.Join([]string{host, to.Bucket, to.Folder}, "/"), "/")
}

// readLost looks into the copy of the panel: which apps ran beside it, and how it keeps the way to the storage.
func (s *Service) readLost(ctx context.Context, name string, to remote, in wayBack, copies map[string]sent) ([]movedApp, remote, error) {
	none := func(err error) ([]movedApp, remote, error) { return nil, remote{}, err }
	f, err := os.Open(name)
	if err != nil {
		return none(err)
	}
	defer f.Close()
	tmp, err := os.MkdirTemp(s.o.DataDir, restorePrefix)
	if err != nil {
		return none(err)
	}
	defer os.RemoveAll(tmp)
	if _, err := s.openPanel(ctx, f, tmp); err != nil {
		return none(err)
	}
	box, err := secret.Open(tmp, os.Getenv("GOCKER_SECRET"))
	if err != nil {
		return none(err)
	}
	st, err := store.Open(filepath.Join(tmp, dbName), box)
	if err != nil {
		return none(err)
	}
	defer st.Close()
	old := &Service{st: st}
	if was, err := old.places(ctx); err != nil {
		return none(err)
	} else if len(was) > 0 {
		at := max(slices.IndexFunc(was, func(r remote) bool { return r.same(to) }), 0)
		if was[at].ID != "" && !was[at].same(to) { // a place it did not know becomes the first one
			was[at].ID = ""
		}
		to.ID, to.Apps, to.Keep, to.Try, to.Only, to.NoPanel = was[at].ID, was[at].Apps, was[at].Keep, was[at].Try, was[at].Only, was[at].NoPanel
	}
	to.Secret, to.Pass = box.Seal(settingRemote+":secret", in.Secret), box.Seal(settingRemote+":pass", in.Passphrase)
	apps, _, _, err := old.ours(ctx)
	if err != nil {
		return none(err)
	}
	slices.Reverse(apps) // a database has to be there before those who use it
	out := []movedApp{}
	for _, a := range apps {
		v := movedApp{ID: a.ID, Run: a.CurrentID != "" && a.Desired == core.StateRunning, Backup: copies[a.Slug].ID}
		if a.CurrentID != "" {
			d, err := st.Deployment(ctx, a.CurrentID)
			if err != nil {
				return none(err)
			}
			v.Commit = d.CommitSHA
		}
		out = append(out, v)
	}
	return out, to, nil
}

// bringBack makes a copy in the storage an ordinary backup of this machine again. Nothing of it stays when that fails.
func (s *Service) bringBack(ctx context.Context, v sent, r *record) error {
	err := s.fetch(ctx, v, r)
	bg := context.WithoutCancel(ctx)
	if err == nil {
		r.Status = statusDone
		err = s.settle(bg, r)
	}
	if err != nil {
		slog.Warn("backup: copy not brought back", "backup", v.ID, "err", err)
		logIf("file not removed", s.removeFile(*r), "backup", r.ID)
		logIf("entry not removed", s.forget(bg, r.ID), "backup", r.ID)
	}
	return err
}

// listPlaces finds out what lies in the storage that a lost panel came from, and in its other ones, so that old copies
// there are deleted in time.
func (s *Service) listPlaces(ctx context.Context, a *arrival) error {
	all, err := s.places(ctx)
	if err != nil {
		return err
	}
	for _, to := range all {
		if _, err := s.scan(ctx, to); err != nil && to.ID == a.Place {
			return err
		} else if err != nil {
			slog.Warn("backup: another storage could not be looked through", "err", err)
		}
	}
	a.Listed = true
	return nil
}

// bringLost gets the copy of an app that came back with a lost panel, unless it is here already.
func (s *Service) bringLost(ctx context.Context, a *arrival, id string, app core.App) error {
	switch old, err := s.record(ctx, id); {
	case err == nil && old.Status == statusDone:
		if old.AppID != app.ID {
			return errOthersCopy
		}
		return nil
	case err == nil:
		if err := s.forget(ctx, id); err != nil {
			return err
		}
	case !errors.Is(err, core.ErrNotFound):
		return err
	}
	if !a.Listed {
		if err := s.listPlaces(ctx, a); err != nil {
			return err
		}
	}
	v, err := s.sentOne(ctx, copyID(id, a.Place))
	if errors.Is(err, core.ErrNotFound) {
		err = errRemoteGone
	}
	if err != nil {
		return err
	}
	defer s.hold(id)()
	r := &record{ID: v.backup(), Kind: v.Kind, AppID: app.ID, File: v.File, Status: statusRunning, From: textFetched, CreatedAt: v.CreatedAt}
	if err := s.insert(ctx, *r); err != nil {
		return err
	}
	if err := s.bringBack(ctx, v, r); err != nil {
		return err
	}
	if r.AppID != app.ID {
		logIf("file not removed", s.removeFile(*r), "backup", r.ID)
		logIf("entry not removed", s.forget(ctx, r.ID), "backup", r.ID)
		return errOthersCopy
	}
	return nil
}

// stillEmpty tells that an app came back without its data so far. What it holds now must not push its good copies out.
func (s *Service) stillEmpty(ctx context.Context, appID string) bool {
	a, there, err := s.arrival(ctx)
	return err != nil || there && a.Lost && slices.ContainsFunc(a.Apps, func(v arrivedApp) bool { return v.ID == appID && v.Backup != "" && !v.Data })
}
