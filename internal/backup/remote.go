package backup

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/url"
	"path"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/lazyre"
	"github.com/boracomet/gocker/internal/s3"
)

// Copies in a storage somewhere else. Every finished backup is written down in remote_copies and sent by a loop of its
// own, so a slow line never keeps an app stopped. The list of copies outlives the files on this machine.

const (
	settingRemote = "backup.remote"

	sentWaiting = "waiting"
	sentDone    = "done"
	sentFailed  = "failed"

	tellAfter  = 4  // attempts, a quarter of an hour
	lastTry    = 12 // attempts, about two days
	maxRemote  = 365
	maxScanned = 5000
)

// remote is where copies go. The two secrets are sealed.
type remote struct {
	Endpoint  string `json:"endpoint"`
	Region    string `json:"region"`
	Bucket    string `json:"bucket"`
	Folder    string `json:"folder"`
	AccessKey string `json:"accessKey"`
	Secret    string `json:"secret"`
	Pass      string `json:"pass"`
	Salt      string `json:"salt"`
	Apps      bool   `json:"apps"` // not only the panel
	Keep      int    `json:"keep"`
}

// masters remembers the keys made from passphrases, by salt.
type masters struct {
	mu   sync.Mutex
	made map[string][]byte
}

func (m *masters) get(passphrase string, salt []byte) []byte {
	id := string(salt) + passphrase
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.made[id] == nil {
		if m.made == nil || len(m.made) > 8 {
			m.made = map[string][]byte{}
		}
		m.made[id] = master(passphrase, salt)
	}
	return m.made[id]
}

func (s *Service) remote(ctx context.Context) (r remote, on bool, err error) {
	on, err = s.st.Setting(ctx, settingRemote, &r)
	return r, on && r.Bucket != "", err
}

// connected is for the page: people who cannot change the storage should still know that there is one.
func (s *Service) connected(ctx context.Context) bool {
	_, on, err := s.remote(ctx)
	return on && err == nil
}

func (s *Service) bucket(r remote) (*s3.Bucket, error) {
	secret, err := s.st.Box.Open(settingRemote+":secret", r.Secret)
	if err != nil {
		return nil, err
	}
	return &s3.Bucket{Endpoint: r.Endpoint, Region: r.Region, Name: r.Bucket, AccessKey: r.AccessKey, Secret: secret, Pause: s.tm.retry}, nil
}

func (s *Service) passphrase(r remote) (string, error) {
	return s.st.Box.Open(settingRemote+":pass", r.Pass)
}

func (r remote) key(file string) string { return path.Join(r.Folder, file+sealSuffix) }

// sent is one row of remote_copies.
type sent struct {
	ID, Kind, AppID, AppName, File string
	Size                           int64
	Status                         string
	Error                          core.Text
	Attempts                       int
	NextAt, CreatedAt              int64
	Auto                           bool // made by the schedule, so old ones are deleted by themselves
}

const sentCols = `id, kind, app_id, app_name, file, size, status, error, attempts, next_at, created_at, auto`

func (s *Service) sent(ctx context.Context, where string, args ...any) ([]sent, error) {
	rows, err := s.st.DB.QueryContext(ctx, `SELECT `+sentCols+` FROM remote_copies `+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []sent{}
	for rows.Next() {
		var c sent
		var text string
		if err := rows.Scan(&c.ID, &c.Kind, &c.AppID, &c.AppName, &c.File, &c.Size, &c.Status, &text, &c.Attempts, &c.NextAt, &c.CreatedAt, &c.Auto); err != nil {
			return nil, err
		}
		if c.Error, err = core.ReadText(text); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

func (s *Service) sentOne(ctx context.Context, id string) (sent, error) {
	all, err := s.sent(ctx, `WHERE id=?`, id)
	if err == nil && len(all) == 0 {
		err = core.ErrNotFound
	}
	if err != nil {
		return sent{}, err
	}
	return all[0], nil
}

func (s *Service) saveSent(ctx context.Context, c sent) error {
	_, err := s.st.DB.ExecContext(ctx, `UPDATE remote_copies SET size=?, status=?, error=?, attempts=?, next_at=? WHERE id=?`, c.Size, c.Status, c.Error.JSON(), c.Attempts, c.NextAt, c.ID)
	return err
}

func (s *Service) addSent(ctx context.Context, c sent) error {
	_, err := s.st.DB.ExecContext(ctx, `INSERT INTO remote_copies (`+sentCols+`) VALUES (?,?,?,?,?,?,?,?,?,?,?,?) ON CONFLICT (id) DO NOTHING`,
		c.ID, c.Kind, c.AppID, c.AppName, c.File, c.Size, c.Status, c.Error.JSON(), c.Attempts, c.NextAt, c.CreatedAt, c.Auto)
	return err
}

func (s *Service) dropSent(ctx context.Context, id string) error {
	_, err := s.st.DB.ExecContext(ctx, `DELETE FROM remote_copies WHERE id=?`, id)
	return err
}

// queue notes a finished backup for the storage. Copies made before a restore stay here: they are for the next hours.
func (s *Service) queue(ctx context.Context, r record, app core.App) {
	to, on, err := s.remote(ctx)
	if err != nil || !on || r.safety() || r.Kind == kindApp && !to.Apps {
		logIf("storage not looked up", err)
		return
	}
	logIf("copy not planned", s.addSent(ctx, sent{ID: r.ID, Kind: r.Kind, AppID: r.AppID, AppName: app.Name, File: r.File, Status: sentWaiting, CreatedAt: r.CreatedAt, Auto: r.CreatedBy == ""}))
	s.poke()
}

func (s *Service) poke() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// send runs until ctx ends and brings waiting copies to the storage, one after the other.
func (s *Service) send(ctx context.Context) {
	for ctx.Err() == nil {
		next := s.sendDue(ctx)
		t := time.NewTimer(min(max(next, s.tm.retry), time.Hour))
		select {
		case <-ctx.Done():
		case <-t.C:
		case <-s.wake:
		}
		t.Stop()
	}
}

// sendDue returns how long nothing has to be done.
func (s *Service) sendDue(ctx context.Context) time.Duration {
	to, on, err := s.remote(ctx)
	if err != nil || !on {
		logIf("storage not looked up", err)
		return time.Hour
	}
	all, err := s.sent(ctx, `WHERE status=? ORDER BY next_at, created_at`, sentWaiting)
	if err != nil {
		logIf("waiting copies not read", err)
		return time.Minute
	}
	for _, c := range all {
		if wait := time.UnixMilli(c.NextAt).Sub(s.now()); wait > 0 {
			return wait
		}
		if ctx.Err() != nil {
			return 0
		}
		s.sendOne(ctx, to, c)
	}
	return time.Hour
}

func (s *Service) sendOne(ctx context.Context, to remote, c sent) {
	defer s.hold(c.ID)()
	size, err := s.upload3(ctx, to, c)
	if ctx.Err() != nil {
		return // it goes on after the next start
	}
	switch {
	case errors.Is(err, core.ErrNotFound) || errors.Is(err, errFileMissing): // deleted before its turn came
		logIf("copy not forgotten", s.dropSent(ctx, c.ID))
		return
	case err == nil:
		c.Status, c.Size, c.Error = sentDone, size, core.Text{}
	default:
		slog.Warn("backup: copy not sent", "backup", c.ID, "attempt", c.Attempts+1, "err", err)
		c.Attempts++
		c.Error = messageOf(storageError(err))
		c.NextAt = s.now().Add(min(time.Minute<<(c.Attempts-1), 6*time.Hour)).UnixMilli()
		if c.Attempts >= lastTry {
			c.Status = sentFailed
		}
		if c.Attempts == tellAfter || c.Status == sentFailed {
			s.notify(ctx, core.Event{Severity: core.SeverityWarning, AppID: c.AppID, Body: c.Error,
				Title: core.T("A backup could not be sent to the storage", "Bir yedek depolamaya gönderilemedi")})
		}
	}
	logIf("result of the copy not saved", s.saveSent(ctx, c))
	if err == nil && c.Auto {
		logIf("old copies not removed", s.pruneRemote(ctx, to, c.Kind, c.AppID))
	}
}

func (s *Service) upload3(ctx context.Context, to remote, c sent) (int64, error) {
	r, err := s.record(ctx, c.ID)
	if err != nil {
		return 0, err
	}
	f, err := s.openBackup(r)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	b, err := s.bucket(to)
	if err != nil {
		return 0, err
	}
	pass, err := s.passphrase(to)
	if err != nil {
		return 0, err
	}
	salt, err := base64.StdEncoding.DecodeString(to.Salt)
	if err != nil {
		return 0, err
	}
	in, err := newSealed(f, r.Size, s.masters.get(pass, salt), salt)
	if err != nil {
		return 0, err
	}
	ctx, alive, stop := s.stalling(ctx)
	defer stop()
	if err := b.Put(ctx, to.key(c.File), in.size(), func(off, n int64) io.Reader { return &pulse{in.section(off, n), alive} }); err != nil {
		return 0, stalled(ctx, err)
	}
	// Some storages say yes before they have looked. A copy nobody can fetch is worse than none.
	if n, err := b.Size(ctx, to.key(c.File)); err != nil || n != in.size() {
		return 0, errors.Join(err, fmt.Errorf("%d bytes were sent and %d arrived", in.size(), n))
	}
	return in.size(), nil
}

// pulse is watched for data that goes out: after the last byte the storage may take its time, but not for ever.
type pulse struct {
	r io.Reader
	m moving
}

func (p *pulse) Read(b []byte) (int, error) {
	p.m.t.Reset(p.m.limit)
	return p.r.Read(b)
}

// pruneRemote keeps the newest copies that the schedule made.
func (s *Service) pruneRemote(ctx context.Context, to remote, kind, appID string) error {
	all, err := s.sent(ctx, `WHERE kind=? AND app_id=? AND auto=1 AND status=? ORDER BY created_at DESC, id DESC`, kind, appID, sentDone)
	if err != nil || len(all) <= to.Keep {
		return err
	}
	b, err := s.bucket(to)
	if err != nil {
		return err
	}
	for _, c := range all[to.Keep:] {
		if err := b.Delete(ctx, to.key(c.File)); err != nil {
			return err
		}
		if err := s.dropSent(ctx, c.ID); err != nil {
			return err
		}
	}
	return nil
}

// storageError says in plain words what the storage did not like.
func storageError(err error) error {
	var known *core.Error
	if err == nil || errors.As(err, &known) {
		return err
	}
	var e *s3.Error
	if !errors.As(err, &e) {
		return core.Bad("endpoint", "storage_unreachable", core.T(
			"The storage cannot be reached. Check the address and that this machine is online.",
			"Depolamaya ulaşılamıyor. Adresi ve bu makinenin internete bağlı olduğunu kontrol edin.")).With(err)
	}
	switch e.Code {
	case "InvalidAccessKeyId", "SignatureDoesNotMatch", "InvalidAccessKey", "Unauthorized", "401":
		return core.Bad("accessKey", "storage_keys", core.T(
			"The storage does not accept these keys. Copy both again; the secret key is only shown once, when it is made.",
			"Depolama bu anahtarları kabul etmiyor. İkisini de yeniden kopyalayın; gizli anahtar yalnızca oluşturulurken bir kez gösterilir.")).With(err)
	case "AccessDenied", "403":
		return core.Bad("accessKey", "storage_denied", core.T(
			"These keys may not read, write and delete files in this bucket. Allow all three.",
			"Bu anahtarların bu alanda dosya okuma, yazma ve silme izni yok. Üçüne de izin verin.")).With(err)
	case "NoSuchBucket":
		return core.Bad("bucket", "storage_bucket", core.T(
			"There is no bucket with this name. Create it on the page of the storage first.",
			"Bu adda bir alan (bucket) yok. Önce depolamanın sayfasında oluşturun.")).With(err)
	case "PermanentRedirect", "AuthorizationHeaderMalformed", "InvalidRegionName", "301", "307":
		return core.Bad("region", "storage_region", core.T(
			"The bucket is in another region. Use the address and the region that the storage shows for it.",
			"Alan başka bir bölgede. Depolamanın o alan için gösterdiği adresi ve bölgeyi yazın.")).With(err)
	}
	return core.Unavailable("storage_failed", core.Tf("The storage refused this: %s", "Depolama bunu reddetti: %s", e.Code)).With(err)
}

var folderPattern = lazyre.New(`^[A-Za-z0-9._-]+(/[A-Za-z0-9._-]+)*$`)

// checkRemote cleans up what somebody typed.
func checkRemote(r *remote) error {
	r.Endpoint, r.Region = strings.TrimRight(strings.TrimSpace(r.Endpoint), "/"), strings.TrimSpace(r.Region)
	r.Bucket, r.Folder, r.AccessKey = strings.TrimSpace(r.Bucket), strings.Trim(strings.TrimSpace(r.Folder), "/"), strings.TrimSpace(r.AccessKey)
	if r.Endpoint != "" && !strings.Contains(r.Endpoint, "://") {
		r.Endpoint = "https://" + r.Endpoint
	}
	if u, err := url.Parse(r.Endpoint); err == nil && u.Path != "" { // R2 shows the address together with the bucket
		if rest := strings.Trim(u.Path, "/"); rest != "" && (r.Bucket == "" || r.Bucket == rest) {
			r.Bucket, u.Path = rest, ""
			r.Endpoint = u.String()
		}
	}
	if r.Region == "" {
		r.Region = "auto"
	}
	switch {
	case (&s3.Bucket{Endpoint: r.Endpoint}).Check() != nil:
		return core.Bad("endpoint", "bad_endpoint", core.T("Type the address of the storage, for example https://s3.eu-central-1.amazonaws.com.", "Depolamanın adresini yazın, örneğin https://s3.eu-central-1.amazonaws.com."))
	case !regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{1,62}$`).MatchString(r.Bucket):
		return core.Bad("bucket", "bad_bucket", core.T("Type the name of the bucket.", "Alanın (bucket) adını yazın."))
	case r.Folder != "" && (!folderPattern.MatchString(r.Folder) || path.Clean(r.Folder) != r.Folder || strings.HasPrefix(r.Folder, "..") || len(r.Folder) > 200):
		return core.Bad("folder", "bad_folder", core.T("Use letters, digits, dots, dashes and / for the folder.", "Klasör için harf, rakam, nokta, tire ve / kullanın."))
	case r.AccessKey == "" || strings.ContainsAny(r.AccessKey, " /,\r\n"):
		return core.Bad("accessKey", "bad_access_key", core.T("Type the access key.", "Erişim anahtarını yazın."))
	case r.Keep < 1 || r.Keep > maxRemote:
		return core.Bad("keep", "bad_keep", core.Tf("Keep between 1 and %d backups.", "1 ile %d arasında yedek saklayın.", maxRemote))
	}
	return nil
}

// try writes, reads and deletes a small file, so mistakes show up today and not in the first night.
func (s *Service) try(ctx context.Context, r remote) error {
	b, err := s.bucket(r)
	if err != nil {
		return err
	}
	b.Pause = time.Millisecond
	ctx, cancel := context.WithTimeout(ctx, 40*time.Second)
	defer cancel()
	word := []byte("Gocker was here. This file can be deleted.\n")
	key := path.Join(r.Folder, "gocker-test-"+core.NewID("t"))
	if err := b.Put(ctx, key, int64(len(word)), func(off, n int64) io.Reader { return io.NewSectionReader(bytes.NewReader(word), off, n) }); err != nil {
		return storageError(err)
	}
	in, _, err := b.Get(ctx, key)
	if err == nil {
		var got []byte
		got, err = io.ReadAll(io.LimitReader(in, 1000))
		if err = errors.Join(err, in.Close()); err == nil && !bytes.Equal(got, word) {
			err = errors.New("the storage gave back something else")
		}
	}
	return storageError(errors.Join(err, b.Delete(ctx, key)))
}

// scan looks for copies that this panel does not know, usually because it is a new one after the old machine was lost.
func (s *Service) scan(ctx context.Context) (found int, err error) {
	to, on, err := s.remote(ctx)
	if err != nil || !on {
		return 0, errors.Join(err, errNoRemote)
	}
	b, err := s.bucket(to)
	if err != nil {
		return 0, err
	}
	prefix := ""
	if to.Folder != "" {
		prefix = to.Folder + "/"
	}
	all, err := b.List(ctx, prefix, maxScanned)
	if err != nil {
		return 0, storageError(err)
	}
	known := map[string]bool{}
	rows, err := s.sent(ctx, ``)
	if err != nil {
		return 0, err
	}
	for _, c := range rows {
		known[c.ID] = true
	}
	apps, err := s.apps(ctx)
	if err != nil {
		return 0, err
	}
	for _, o := range all {
		file, ok := strings.CutSuffix(strings.TrimPrefix(o.Key, prefix), sealSuffix)
		if !ok || !filePattern.MatchString(file) {
			continue
		}
		slug, mark, id := nameParts(file)
		if id == "" || known[id] {
			continue
		}
		c := sent{ID: id, Kind: kindPanel, File: file, Size: o.Size, Status: sentDone, CreatedAt: o.Modified.UnixMilli(), Auto: mark == markDaily}
		if at, ok := fileTime(file); ok {
			c.CreatedAt = at.UnixMilli()
		}
		if slug != "" {
			c.Kind, c.AppName = kindApp, slug
			for _, a := range apps {
				if a.Slug == slug {
					c.AppID, c.AppName = a.ID, a.Name
				}
			}
		}
		if err := s.addSent(ctx, c); err != nil {
			return found, err
		}
		known[id] = true
		found++
	}
	return found, nil
}

// fetch brings a copy back into the folder on this machine, where it is an ordinary backup again.
func (s *Service) fetch(ctx context.Context, c sent, r *record) error {
	to, on, err := s.remote(ctx)
	if err != nil || !on {
		return errors.Join(err, errNoRemote)
	}
	b, err := s.bucket(to)
	if err != nil {
		return err
	}
	pass, err := s.passphrase(to)
	if err != nil {
		return err
	}
	if err := s.need(s.folder, uint64(max(c.Size, 0))); err != nil {
		return err
	}
	ctx, alive, stop := s.stalling(ctx)
	defer stop()
	in, _, err := b.Get(ctx, to.key(c.File))
	if s3.Code(err) == "NoSuchKey" {
		return errRemoteGone.With(err)
	} else if err != nil {
		return storageError(err)
	}
	defer in.Close()
	plain, err := unseal(&watched{ctxReader{ctx, in}, alive}, func(salt []byte) []byte { return s.masters.get(pass, salt) })
	if err != nil {
		return stalled(ctx, err)
	}
	if err := s.save(r, func(w io.Writer, _ string) error { _, err := io.Copy(w, plain); return err }); err != nil {
		return stalled(ctx, err)
	}
	stop()
	// The same reading as after a crash: from its first to its last byte.
	m, err := s.read(context.WithoutCancel(ctx), r)
	if err == nil && m.App != nil && r.AppID == "" {
		r.AppID = m.App.ID
	}
	return err
}

func newSalt() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return base64.StdEncoding.EncodeToString(b)
}

func (s *Service) remoteStates(ctx context.Context) (map[string]string, error) {
	rows, err := s.st.DB.QueryContext(ctx, `SELECT id, status FROM remote_copies`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var id, status string
		if err := rows.Scan(&id, &status); err != nil {
			return nil, err
		}
		out[id] = status
	}
	return out, rows.Err()
}

var (
	errNoRemote = core.Conflict("no_storage_connected", core.T(
		"No storage is connected yet.",
		"Henüz bağlı bir depolama yok."))
	errRemoteGone = &core.Error{Status: 404, Code: "remote_missing", Message: core.T(
		"This copy is no longer in the storage.",
		"Bu kopya artık depolamada yok.")}
	errAlreadyHere = core.Conflict("already_here", core.T(
		"This backup is already on this machine.",
		"Bu yedek zaten bu makinede."))
	textFetched = core.T("Brought back from the storage", "Depolamadan geri getirildi")
)
