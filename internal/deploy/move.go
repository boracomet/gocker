package deploy

import (
	"archive/tar"
	"cmp"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"path"
	"path/filepath"
	"slices"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/httpx"
	"github.com/boracomet/gocker/internal/runtime"
)

// An app moves to another machine as a deployment: the same version starts there, and only when it works the visitors
// follow. Its data is copied while the app is stopped, read back and compared. The old data stays where it was until
// somebody deletes it.

// mover is a driver whose images and storage can go to another machine.
type mover interface {
	core.Driver
	Machine(ctx context.Context) (runtime.Machine, error)
	StoredVolumes(ctx context.Context, appID string) ([]string, error)
	HasImage(ctx context.Context, artifact string) (bool, error)
	SaveImage(ctx context.Context, artifact string) (io.ReadCloser, error)
	LoadImage(ctx context.Context, artifact string, r io.Reader) error
}

// storer is a driver that knows the storage of its apps. A project of several containers has one, too.
type storer interface {
	StoredVolumes(ctx context.Context, appID string) ([]string, error)
}

var _, _ storer = (*runtime.Docker)(nil), (*runtime.Compose)(nil)

const carryTime = 6 * time.Hour // for all data of one app

var (
	errOnlyContainers = core.Conflict("not_movable", core.T(
		"Only apps in containers can move to another machine. This one runs directly on this machine.",
		"Başka bir makineye yalnızca konteynerdeki uygulamalar taşınabilir. Bu uygulama doğrudan bu makinede çalışıyor."))
	errOldProject = core.Conflict("not_movable", core.T(
		"This project existed before Gocker, and its files lie in a folder of this machine. Create it anew as an app to be able to move it.",
		"Bu proje Gocker'dan önce de vardı ve dosyaları bu makinenin bir klasöründe duruyor. Taşıyabilmek için onu yeni bir uygulama olarak oluşturun."))
	errAlreadyThere = core.Conflict("already_there", core.T("The app already runs there.", "Uygulama zaten orada çalışıyor."))
	errSameEngine   = core.Conflict("same_machine", core.T(
		"Both addresses lead to the same Docker, so there is nothing to move.",
		"İki adres de aynı Docker'a çıkıyor, bu yüzden taşınacak bir şey yok."))
	errNoServer = core.Bad("serverId", "no_server", core.T("This server is not in the list any more.", "Bu sunucu artık listede yok."))
	errNotEqual = core.Unavailable("copy_differs", core.T(
		"The copy of the data is not identical to the original, so the app stays where it is. Nothing was lost.",
		"Verinin kopyası aslıyla aynı çıkmadı, bu yüzden uygulama yerinde kaldı. Hiçbir şey kaybolmadı."))
)

func (r *rollout) moving() bool { return r.d.Trigger == core.TriggerMove }

// serverName is what people call a machine.
func (s *Service) serverName(id string) string {
	if id != "" && s.o.Fronts != nil {
		if n := s.o.Fronts.Name(id); n != "" {
			return n
		}
	}
	return id
}

func (s *Service) whereText(id string) core.Text {
	if id == "" {
		return core.T("the panel's machine", "panelin makinesi")
	}
	return core.Plain(s.serverName(id))
}

// checkPlace tells whether an app can run on a server.
func (s *Service) checkPlace(driver, server string) error {
	switch {
	case server == "":
		return nil
	case driver == core.DriverProcess:
		return errOnlyContainers
	case s.o.Drivers.Get(core.Place(driver, server)) == nil:
		return errNoServer
	}
	return nil
}

// Move takes an app to another machine, "" for the one the panel runs on.
func (s *Service) Move(ctx context.Context, appID, server, userID string) (*core.Deployment, error) {
	app, err := s.st.App(ctx, appID)
	if err != nil {
		return nil, err
	}
	switch {
	case app.Driver == core.DriverProcess:
		return nil, errOnlyContainers
	case app.Compose.Project != "":
		return nil, errOldProject
	case app.ServerID == server:
		return nil, errAlreadyThere
	}
	if err := s.checkPlace(app.Driver, server); err != nil {
		return nil, err
	}
	if folders, err := s.st.HostFolders(ctx, app.ID); err != nil {
		return nil, err
	} else if len(folders) > 0 {
		return nil, errFolderSpread
	}
	if t, _, err := s.onTrial(ctx, app.ID); err != nil || t != nil {
		return nil, cmp.Or(err, error(errMoveTrial))
	}
	if app.CurrentID == "" { // nothing runs yet, so there is nothing to carry
		return nil, errNotDeployed
	}
	cur, err := s.st.Deployment(ctx, app.CurrentID)
	if err != nil {
		return nil, err
	}
	return s.enqueue(ctx, app, core.Deployment{Trigger: core.TriggerMove, CreatedBy: userID, ServerID: server,
		Branch: cur.Branch, CommitSHA: cur.CommitSHA, CommitMessage: cur.CommitMessage, CommitAuthor: cur.CommitAuthor, MadeFor: cur.MadeFor})
}

// bring makes the live version available on the new machine.
func (r *rollout) bring(ctx context.Context) error {
	src, ok := r.from.(mover)
	dst, ok2 := r.drv.(mover)
	if !ok || !ok2 {
		return errOnlyContainers
	}
	if r.lost {
		r.say(core.T("Its machine does not answer. The copy on the other one takes over.", "Uygulamanın makinesi yanıt vermiyor. Yerini öteki makinedeki kopya alıyor."))
		cur, err := r.s.st.Deployment(ctx, r.app.CurrentID)
		if err != nil {
			return err
		}
		r.d.Artifact = cur.Artifact
		text, err := r.s.st.VersionSettings(ctx, cur.ID)
		if err != nil {
			return err
		}
		return r.follow(ctx, text)
	}
	here, err := src.Machine(ctx)
	if err != nil {
		return err
	}
	there, err := dst.Machine(ctx)
	if err != nil {
		return err
	}
	if here.ID != "" && here.ID == there.ID {
		return errSameEngine
	}
	cur, err := r.s.st.Deployment(ctx, r.app.CurrentID)
	if err != nil {
		return err
	}
	r.say(join(core.T("Moving to:", "Taşınıyor:"), r.s.whereText(r.d.ServerID)))
	if r.app.Driver == core.DriverCompose {
		return r.bringParts(ctx, cur.Artifact, here.Platform == there.Platform)
	}
	copied := func() error {
		if here.Platform != there.Platform || cur.Artifact == "" {
			return errors.ErrUnsupported
		}
		r.say(core.T("Copying the program.", "Program kopyalanıyor."))
		if err := copyImage(ctx, src, dst, cur.Artifact); err != nil {
			return err
		}
		r.d.Artifact = cur.Artifact
		text, err := r.s.st.VersionSettings(ctx, cur.ID)
		if err != nil {
			return err
		}
		return r.follow(ctx, text)
	}
	if r.app.HasCode() {
		err := copied()
		if err == nil || ctx.Err() != nil {
			return err
		}
		if !errors.Is(err, errors.ErrUnsupported) {
			slog.Warn("image not copied, building it again", "app", r.app.ID, "err", err)
		}
		r.say(core.T("Building the same version on the new machine.", "Aynı sürüm yeni makinede hazırlanıyor."))
		return r.build(ctx)
	}
	ref := cur.Artifact
	if ref == "" {
		ref = r.app.Image
	}
	r.say(core.Tf("Downloading %s", "%s indiriliyor", ref))
	r.d.Artifact, err = r.drv.Pull(ctx, ref, r.log)
	if err != nil && ctx.Err() == nil {
		if cerr := copied(); cerr == nil {
			return nil
		}
		return plain(err, "pull_failed", core.Tf(
			"We could not download %s on the new machine. Check that it can reach the internet.",
			"%s yeni makinede indirilemedi. O makinenin internete çıkabildiğini kontrol edin.", ref))
	}
	return err
}

// bringParts does it for a project of several containers. Its files are the same on every machine; its images are
// built anew when the other machine has another kind of processor.
func (r *rollout) bringParts(ctx context.Context, artifact string, same bool) (err error) {
	src, ok := r.from.(*runtime.Compose)
	dst, ok2 := r.drv.(*runtime.Compose)
	if !ok || !ok2 {
		return errOnlyContainers
	}
	if same {
		r.say(core.T("Copying the program.", "Program kopyalanıyor."))
		if r.d.Artifact, err = dst.Bring(ctx, src, r.app, artifact, r.d.ID, r.log); err == nil || ctx.Err() != nil {
			return err
		}
		slog.Warn("images not copied, building them again", "app", r.app.ID, "err", err)
	}
	r.say(core.T("Building the same version on the new machine.", "Aynı sürüm yeni makinede hazırlanıyor."))
	dir := filepath.Join(r.s.o.DataDir, "work", r.d.ID)
	defer func() {
		if err := removeTree(dir); err != nil {
			slog.Warn("work folder not removed", "dir", dir, "err", err)
		}
	}()
	if err := src.Unpack(ctx, artifact, dir); err != nil {
		return err
	}
	return r.make(ctx, dir)
}

func copyImage(ctx context.Context, src, dst mover, artifact string) error {
	in, err := src.SaveImage(ctx, artifact)
	if err != nil {
		return err
	}
	defer in.Close()
	return dst.LoadImage(ctx, artifact, in)
}

// carry copies the app's storage. The app must be stopped.
func (r *rollout) carry(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, carryTime)
	defer cancel()
	r.s.endRuns(r.s.lane(r.app.ID)) // what they still write would stay behind
	names, err := r.s.everyVolume(ctx, r.app.ID)
	if err != nil {
		return err
	}
	found, err := r.from.(mover).StoredVolumes(ctx, r.app.ID)
	if err != nil {
		return err
	}
	for _, n := range found {
		if !slices.Contains(names, n) {
			names = append(names, n)
		}
	}
	// Written down first: whatever happens from here on, somebody has to know that data lies there.
	if err := noteLeft(ctx, r.s.st.DB, r.app.ID, r.d.ServerID); err != nil {
		return err
	}
	r.wrote = true
	for i, n := range names {
		r.say(core.Tf("Copying the data, part %d of %d.", "Veriler kopyalanıyor, bölüm %d / %d.", i+1, len(names)))
		size, err := copyVolume(ctx, r.from, r.drv, r.app.ID, r.app.ID, n)
		if errors.Is(err, core.ErrNotFound) {
			continue // never used
		}
		if err != nil {
			return plain(err, "copy_failed", core.T("The data could not be copied, so the app stays where it is. Nothing was lost.",
				"Veriler kopyalanamadı, bu yüzden uygulama yerinde kaldı. Hiçbir şey kaybolmadı."))
		}
		r.say(core.Tf("Copied and compared: %s", "Kopyalandı ve karşılaştırıldı: %s", sizeText(size)))
	}
	return nil
}

func sizeText(n int64) string {
	switch {
	case n >= 1<<30:
		return fmt.Sprintf("%.1f GB", float64(n)/(1<<30))
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
	}
	return fmt.Sprintf("%d KB", (n+1023)/1024)
}

// copyVolume copies one storage and reads the copy back to compare every file. It returns the size of the files.
func copyVolume(ctx context.Context, src, dst core.Driver, from, to, name string) (int64, error) {
	in, err := src.ReadVolume(ctx, from, name)
	if err != nil {
		return 0, err
	}
	defer in.Close()
	return pourVolume(ctx, in, dst, to, name)
}

// pourVolume replaces a storage with an archive and reads it back.
func pourVolume(ctx context.Context, in io.Reader, dst core.Driver, appID, name string) (int64, error) {
	pr, pw := io.Pipe()
	type result struct {
		sum  string
		size int64
		err  error
	}
	sent := make(chan result, 1)
	go func() {
		sum, size, err := fingerprint(pr)
		_, _ = io.Copy(io.Discard, pr)
		sent <- result{sum, size, err}
	}()
	err := dst.WriteVolume(ctx, appID, name, io.TeeReader(in, pw))
	if err == nil { // what follows the last file, so that the reader above sees the end too
		_, err = io.Copy(pw, in)
	}
	pw.CloseWithError(err)
	was := <-sent
	if err = errors.Join(err, was.err); err != nil {
		return 0, err
	}
	back, err := dst.ReadVolume(ctx, appID, name)
	if err != nil {
		return 0, err
	}
	defer back.Close()
	sum, _, err := fingerprint(back)
	if err != nil {
		return 0, err
	}
	if sum != was.sum {
		return 0, errNotEqual
	}
	return was.size, nil
}

// fingerprint sums up a tar archive: the name, kind, rights, owner and content of everything in it, in any order.
func fingerprint(r io.Reader) (string, int64, error) {
	var lines []string
	var size int64
	for in := tar.NewReader(r); ; {
		h, err := in.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return "", 0, err
		}
		content := sha256.New()
		n, err := io.Copy(content, in)
		if err != nil {
			return "", 0, err
		}
		size += n
		kind := h.Typeflag
		if kind == '\x00' {
			kind = tar.TypeReg
		}
		switch kind {
		case tar.TypeReg, tar.TypeDir, tar.TypeSymlink, tar.TypeLink:
		default:
			continue // sockets and the like are made anew by the program they belong to
		}
		link := h.Linkname
		if kind == tar.TypeLink {
			link = path.Clean("/" + link)
		}
		lines = append(lines, fmt.Sprintf("%q %c %o %d %d %q %d %x", path.Clean("/"+h.Name), kind, h.Mode&0o7777, h.Uid, h.Gid, link, n, content.Sum(nil)))
	}
	slices.Sort(lines)
	all := sha256.New()
	for _, l := range lines {
		_, _ = io.WriteString(all, l+"\n")
	}
	return hex.EncodeToString(all.Sum(nil)), size, nil
}

// clear removes what a move that failed has put on the new machine.
func (r *rollout) clear(ctx context.Context) {
	if !r.wrote { // what lies there is from an earlier time, and nobody asked to delete it
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Minute)
	defer cancel()
	if err := r.s.dropData(ctx, r.drv, r.app.ID, r.d.ServerID); err != nil {
		slog.Warn("data of a move that failed not removed", "app", r.app.ID, "server", r.d.ServerID, "err", err)
	}
}

// moved notes together with the switch what has to follow it, so that nothing is forgotten if Gocker ends right after.
func (r *rollout) moved(ctx context.Context) []func(*sql.Tx) error {
	if !r.moving() || r.old == nil {
		return nil
	}
	return []func(*sql.Tx) error{func(tx *sql.Tx) error {
		err := errors.Join(r.s.due(ctx, tx, r.app.ID), forgetLeft(ctx, tx, r.app.ID, r.d.ServerID))
		if r.data {
			err = errors.Join(err, noteLeft(ctx, tx, r.app.ID, r.old.ServerID))
		}
		return err
	}}
}

// leave tidies up the old machine after a move.
func (r *rollout) leave(ctx context.Context) {
	if !r.moving() {
		return
	}
	ctx = context.WithoutCancel(ctx)
	from, app := "", r.app.ID
	if r.old != nil {
		from = r.old.ServerID
	}
	if r.data {
		r.say(join(core.T("The old data is still on:", "Eski veriler hâlâ şurada:"), r.s.whereText(from)))
	}
	r.app.ServerID = r.d.ServerID
	if _, err := r.s.st.DB.ExecContext(ctx, `UPDATE apps SET also_on=? WHERE id=?`, alsoOn(r.app.Others()), app); err != nil {
		slog.Error("list of machines not tidied", "app", app, "err", err)
	}
	r.s.leadAgain(r.app)
	r.s.spawn(func() { // the old version still finishes its last requests
		t := time.NewTimer(r.s.tm.drain + r.s.tm.grace + r.s.tm.settle)
		defer t.Stop()
		select {
		case <-t.C:
			r.s.pruneAway(app, r.d.ServerID)
		case <-r.s.base.Done():
		}
	})
}

// pruneAway removes the stored versions of an app from every machine but the one it runs on.
func (s *Service) pruneAway(appID, server string) {
	ctx, cancel := context.WithTimeout(s.base, s.tm.prune)
	defer cancel()
	app, err := s.st.App(ctx, appID)
	if err != nil {
		return // deleted meanwhile
	}
	others, err := s.ids(ctx, `SELECT DISTINCT server_id FROM deployments WHERE app_id=? AND server_id<>? AND artifact<>''`, appID, server)
	if err != nil {
		slog.Warn("old versions on other machines not looked up", "app", appID, "err", err)
		return
	}
	for _, other := range others {
		drv := s.o.Drivers.Get(core.Place(app.Driver, other))
		if drv == nil {
			continue
		}
		drop, err := s.ids(ctx, `SELECT DISTINCT artifact FROM deployments WHERE app_id=? AND server_id=? AND artifact<>''`, appID, other)
		if err != nil {
			continue
		}
		for _, a := range drop {
			s.dropArtifact(ctx, drv, appID, other, a)
		}
	}
}

func noteLeft(ctx context.Context, db execer, appID, server string) error {
	_, err := db.ExecContext(ctx, `INSERT INTO left_behind (app_id, server_id, at) VALUES (?,?,?) ON CONFLICT (app_id, server_id) DO UPDATE SET at=excluded.at`, appID, server, core.Now())
	return err
}

func forgetLeft(ctx context.Context, db execer, appID, server string) error {
	_, err := db.ExecContext(ctx, `DELETE FROM left_behind WHERE app_id=? AND server_id=?`, appID, server)
	return err
}

// dropData deletes the storage of an app on a machine and the note about it.
func (s *Service) dropData(ctx context.Context, drv core.Driver, appID, server string) error {
	m, ok := drv.(storer)
	if !ok {
		return errOnlyContainers
	}
	names, err := m.StoredVolumes(ctx, appID)
	if err != nil {
		return err
	}
	for _, n := range names {
		if err := drv.RemoveVolume(ctx, appID, n); err != nil {
			return err
		}
	}
	return forgetLeft(ctx, s.st.DB, appID, server)
}

// dropLeft deletes what an app left on other machines, and returns those where that did not work.
func (s *Service) dropLeft(ctx context.Context, appID string) (failed []string) {
	items, err := s.leftBehind(ctx, appID)
	if err != nil {
		slog.Warn("data on other machines not looked up", "app", appID, "err", err)
	}
	app, err := s.st.App(ctx, appID)
	if err != nil {
		return nil
	}
	for _, l := range items {
		drv, err := s.driver(ctx, core.Place(app.Driver, l.ServerID))
		if err == nil {
			err = s.dropData(ctx, drv, appID, l.ServerID)
		}
		if err != nil {
			slog.Warn("data of a deleted app stays until its machine answers", "app", appID, "server", s.serverName(l.ServerID), "err", err)
			failed = append(failed, l.ServerID)
		}
	}
	return failed
}

// left is data of an app on a machine where it does not run any more.
type left struct {
	ServerID string    `json:"serverId"`
	Name     core.Text `json:"name"`
	At       int64     `json:"at"`
}

func (s *Service) leftBehind(ctx context.Context, appID string) ([]left, error) {
	rows, err := s.st.DB.QueryContext(ctx, `SELECT l.server_id, l.at FROM left_behind l JOIN apps a ON a.id=l.app_id WHERE l.app_id=? AND l.server_id<>a.server_id ORDER BY l.at`, appID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []left{}
	for rows.Next() {
		var l left
		if err := rows.Scan(&l.ServerID, &l.At); err != nil {
			return nil, err
		}
		l.Name = s.whereText(l.ServerID)
		out = append(out, l)
	}
	return out, rows.Err()
}

func (s *Service) moveApp(c *gin.Context) {
	app, p, ok := s.app(c, core.LevelManage)
	if !ok {
		return
	}
	var b struct {
		ServerID string `json:"serverId"`
	}
	if !httpx.Bind(c, &b) {
		return
	}
	ctx := c.Request.Context()
	d, err := s.Move(ctx, app.ID, b.ServerID, p.UserID)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	s.o.Audit.Record(ctx, p, "app.move", "app", app.ID, map[string]any{"name": app.Name, "from": s.serverName(app.ServerID), "to": s.serverName(b.ServerID)})
	httpx.OK(c, gin.H{"deployment": d})
}

func (s *Service) getLeft(c *gin.Context) {
	app, _, ok := s.app(c, core.LevelManage)
	if !ok {
		return
	}
	items, err := s.leftBehind(c.Request.Context(), app.ID)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, gin.H{"items": items})
}

func (s *Service) deleteLeft(c *gin.Context) {
	app, p, ok := s.app(c, core.LevelManage)
	if !ok {
		return
	}
	ctx, server := c.Request.Context(), c.Query("server")
	items, err := s.leftBehind(ctx, app.ID)
	if err == nil && !slices.ContainsFunc(items, func(l left) bool { return l.ServerID == server }) {
		err = core.ErrNotFound
	}
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	// Nobody may move the app back while its data there is being deleted.
	l := s.lane(app.ID)
	if err := s.acquireIdle(ctx, l); err != nil {
		httpx.Fail(c, err)
		return
	}
	defer s.release(l)
	now, err := s.st.App(ctx, app.ID)
	if err == nil && now.ServerID == server {
		err = core.ErrNotFound // it lives there again
	}
	var drv core.Driver
	if err == nil {
		drv, err = s.driver(ctx, core.Place(app.Driver, server))
	}
	if err == nil {
		err = s.dropData(context.WithoutCancel(ctx), drv, app.ID, server)
	}
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	s.o.Audit.Record(ctx, p, "app.left_delete", "app", app.ID, map[string]any{"name": app.Name, "server": s.serverName(server)})
	httpx.OK(c, nil)
}

// direct tells whether visitors of an app reach its server without passing through this machine.
// Those of an app on several machines always pass through here, because only this machine reaches all of them.
func (s *Service) direct(app core.App) bool { return len(app.Others()) == 0 && s.fronted(app) }

// fronted tells whether the server of an app receives visitors itself.
func (s *Service) fronted(app core.App) bool {
	return app.ServerID != "" && s.o.Fronts != nil && s.o.Fronts.Direct(app.ServerID)
}

// straight tells that for the visitors of one name. Those of the tunnel arrive here, wherever the app runs, and so do
// those of a name with a star: only Gocker can get the certificate for it.
func (s *Service) straight(app core.App, d core.Domain) bool {
	return d.Via != core.ViaTunnel && !core.IsStar(d.Host) && s.direct(app)
}

// answersSafely opens an encrypted connection the way a browser does.
func answersSafely(ctx context.Context, host string) bool {
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	conn, err := (&tls.Dialer{Config: &tls.Config{ServerName: host}}).DialContext(ctx, "tcp", net.JoinHostPort(host, "443"))
	if err != nil {
		return false
	}
	_ = conn.Close()
	return true
}

// answersWithOwn tells whether a name answers with the certificate people brought along for it. The authority of a company
// is nothing this machine has to know.
func (s *Service) answersWithOwn(ctx context.Context, host string) bool {
	own := s.kept(host)
	if own == nil {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	conn, err := (&tls.Dialer{Config: &tls.Config{ServerName: host, InsecureSkipVerify: true}}).DialContext(ctx, "tcp", net.JoinHostPort(host, "443")) // only compared
	if err != nil {
		return false
	}
	defer conn.Close()
	return conn.(*tls.Conn).ConnectionState().PeerCertificates[0].Equal(own.Leaf)
}
