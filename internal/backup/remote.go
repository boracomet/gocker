package backup

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"slices"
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
	settingRemote = "backup.remote" // the first place
	settingPlaces = "backup.places" // a list of the others

	sentWaiting = "waiting"
	sentDone    = "done"
	sentFailed  = "failed" // an earlier version gave up; now they go on as long as the file is here

	tellAfter  = 4 // attempts, a quarter of an hour
	maxRemote  = 365
	maxPlaces  = 10
	maxScanned = 5000
)

// remote is where copies go. The two secrets are sealed. With an address that begins with sftp://, davs:// or ftps:// it
// is a folder on another computer: AccessKey is the user there, Secret the password, or for SFTP a private key, and
// region and bucket are empty.
type remote struct {
	ID        string `json:"id,omitempty"` // "" = the first one
	Endpoint  string `json:"endpoint"`
	HostKey   string `json:"hostKey,omitempty"` // how that computer proves itself
	Region    string `json:"region"`
	Bucket    string `json:"bucket"`
	Folder    string `json:"folder"`
	AccessKey string `json:"accessKey"`
	Secret    string `json:"secret"`
	Pass      string `json:"pass"`
	Salt      string `json:"salt"`
	Apps      bool   `json:"apps"` // not only the panel
	Keep      int    `json:"keep"`
	Try       bool   `json:"try"` // read the newest copy there once a month

	Only    []string `json:"only,omitempty"`    // with Apps: these and no others; empty = all, also later ones
	NoPanel bool     `json:"noPanel,omitempty"` // the panel does not go there
}

// wants tells whether backups of a target go to this place.
func (r remote) wants(kind, appID string) bool {
	if kind == kindPanel {
		return !r.NoPanel
	}
	return r.Apps && (len(r.Only) == 0 || slices.Contains(r.Only, appID))
}

// same tells whether two entries mean the same folder. Each of them would delete what the other one keeps.
func (r remote) same(o remote) bool {
	return strings.EqualFold(r.Endpoint, o.Endpoint) && r.Bucket == o.Bucket && r.Folder == o.Folder && (!r.signsIn() || r.AccessKey == o.AccessKey)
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
	return r, on && r.Endpoint != "", err
}

// places are all storages that are connected, the first one first.
func (s *Service) places(ctx context.Context) ([]remote, error) {
	first, on, err := s.remote(ctx)
	if err != nil {
		return nil, err
	}
	var all []remote
	if _, err := s.st.Setting(ctx, settingPlaces, &all); err != nil {
		return nil, err
	}
	if on {
		first.ID = ""
		all = slices.Insert(all, 0, first)
	}
	return all, nil
}

func (s *Service) place(ctx context.Context, id string) (remote, error) {
	all, err := s.places(ctx)
	if err != nil {
		return remote{}, err
	}
	if i := slices.IndexFunc(all, func(r remote) bool { return r.ID == id }); i >= 0 {
		return all[i], nil
	}
	return remote{}, errNoRemote
}

// savePlace adds a place or replaces the one with its ID.
func (s *Service) savePlace(ctx context.Context, r remote) error {
	if r.ID == "" {
		return s.st.SetSetting(ctx, settingRemote, r)
	}
	var all []remote
	if _, err := s.st.Setting(ctx, settingPlaces, &all); err != nil {
		return err
	}
	return s.st.SetSetting(ctx, settingPlaces, withPlace(all, r))
}

func withPlace(all []remote, r remote) []remote {
	if i := slices.IndexFunc(all, func(o remote) bool { return o.ID == r.ID }); i >= 0 {
		all[i] = r
		return all
	}
	return append(all, r)
}

// dropPlace forgets a place and the copies in it.
func (s *Service) dropPlace(ctx context.Context, id string) error {
	if id == "" {
		if err := s.drop(ctx, settingRemote); err != nil {
			return err
		}
	} else {
		var all []remote
		if _, err := s.st.Setting(ctx, settingPlaces, &all); err != nil {
			return err
		}
		if err := s.st.SetSetting(ctx, settingPlaces, slices.DeleteFunc(all, func(r remote) bool { return r.ID == id })); err != nil {
			return err
		}
	}
	_, err := s.st.DB.ExecContext(ctx, `DELETE FROM remote_copies WHERE place=?`, id)
	return err
}

// connected is for the page: people who cannot change the storage should still know that there is one.
func (s *Service) connected(ctx context.Context) bool {
	all, err := s.places(ctx)
	return len(all) > 0 && err == nil
}

func (s *Service) depot(r remote, pause time.Duration) (depot, error) {
	secret, err := s.st.Box.Open(settingRemote+":secret", r.Secret)
	if err != nil {
		return nil, err
	}
	if r.signsIn() {
		u, err := boxURL(r.Endpoint)
		if err != nil {
			return nil, err
		}
		switch u.Scheme {
		case "davs":
			return newDAV(u, r.AccessKey, secret, r.HostKey), nil
		case "ftps":
			if strings.ContainsAny(secret, "\r\n\x00") { // a line of its own would be a command
				return nil, errBoxLogin
			}
			return &ftps{hostPort(u, "21"), u.Hostname(), r.AccessKey, secret, r.HostKey}, nil
		}
		return &box{addr: hostPort(u, "22"), user: r.AccessKey, password: secret, hostKey: r.HostKey}, nil
	}
	return &s3.Bucket{Endpoint: r.Endpoint, Region: r.Region, Name: r.Bucket, AccessKey: r.AccessKey, Secret: secret, Pause: pause}, nil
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
	Tried                          trial
	Place                          string // the storage it is in, see remote.ID
}

// copyID is the key of a row: the same backup can be in several places.
func copyID(backup, place string) string {
	if place == "" {
		return backup
	}
	return backup + "." + place
}

// backup is the ID that the copy has as a backup on this machine.
func (c sent) backup() string {
	id, _, _ := strings.Cut(c.ID, ".")
	return id
}

const sentCols = `id, kind, app_id, app_name, file, size, status, error, attempts, next_at, created_at, auto, tried, place`

func (s *Service) sent(ctx context.Context, where string, args ...any) ([]sent, error) {
	rows, err := s.st.DB.QueryContext(ctx, `SELECT `+sentCols+` FROM remote_copies `+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []sent{}
	for rows.Next() {
		var c sent
		var text, tried string
		if err := rows.Scan(&c.ID, &c.Kind, &c.AppID, &c.AppName, &c.File, &c.Size, &c.Status, &text, &c.Attempts, &c.NextAt, &c.CreatedAt, &c.Auto, &tried, &c.Place); err != nil {
			return nil, err
		}
		if c.Error, err = core.ReadText(text); err != nil {
			return nil, err
		}
		if tried != "" {
			if err := json.Unmarshal([]byte(tried), &c.Tried); err != nil {
				return nil, err
			}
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
	_, err := s.st.DB.ExecContext(ctx, `UPDATE remote_copies SET size=?, status=?, error=?, attempts=?, next_at=?, tried=? WHERE id=?`, c.Size, c.Status, c.Error.JSON(), c.Attempts, c.NextAt, c.Tried.JSON(), c.ID)
	return err
}

func (s *Service) addSent(ctx context.Context, c sent) error {
	_, err := s.st.DB.ExecContext(ctx, `INSERT INTO remote_copies (`+sentCols+`) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?) ON CONFLICT (id) DO NOTHING`,
		c.ID, c.Kind, c.AppID, c.AppName, c.File, c.Size, c.Status, c.Error.JSON(), c.Attempts, c.NextAt, c.CreatedAt, c.Auto, c.Tried.JSON(), c.Place)
	return err
}

func (s *Service) dropSent(ctx context.Context, id string) error {
	_, err := s.st.DB.ExecContext(ctx, `DELETE FROM remote_copies WHERE id=?`, id)
	return err
}

// queue notes a finished backup for the storage. Copies made before a restore stay here: they are for the next hours.
func (s *Service) queue(ctx context.Context, r record, app core.App) {
	all, err := s.places(ctx)
	if err != nil || r.safety() {
		logIf("storage not looked up", err)
		return
	}
	for _, to := range all {
		if to.wants(r.Kind, r.AppID) {
			logIf("copy not planned", s.addSent(ctx, sent{ID: copyID(r.ID, to.ID), Kind: r.Kind, AppID: r.AppID, AppName: app.Name, File: r.File, Status: sentWaiting, CreatedAt: r.CreatedAt, Auto: r.CreatedBy == "", Place: to.ID}))
		}
	}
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
	_, err := s.st.DB.ExecContext(ctx, `UPDATE remote_copies SET status=?, attempts=0, next_at=0 WHERE status=?`, sentWaiting, sentFailed)
	logIf("copies that were given up not planned again", err)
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
	all, err := s.places(ctx)
	if err != nil {
		logIf("storage not looked up", err)
		return time.Hour
	}
	rest := time.Hour
	for _, to := range all { // one that takes nothing must not hold up the others
		rest = min(rest, s.sendTo(ctx, to))
	}
	return rest
}

// sendTo does the same for one place.
func (s *Service) sendTo(ctx context.Context, to remote) time.Duration {
	out := s.outage(to.ID)
	all, err := s.sent(ctx, `WHERE status=? AND place=? ORDER BY next_at, attempts, created_at`, sentWaiting, to.ID) // while all wait together, one bad file is not asked for every time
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
		was := out.tries > 0
		away := s.sendOne(ctx, to, c)
		if !away {
			*out = outage{}
		}
		if away || was { // the others wait as well, or need not wait any longer
			return 0
		}
	}
	return time.Hour
}

// outage is what the loop that sends knows about a storage that takes nothing from us. All copies wait together then, and
// people hear of it once.
type outage struct {
	tries int // in a row
	told  bool
}

func (s *Service) outage(place string) *outage {
	if s.outages[place] == nil {
		if s.outages == nil {
			s.outages = map[string]*outage{}
		}
		s.outages[place] = &outage{}
	}
	return s.outages[place]
}

// takesNothing names the place when there are several.
func (s *Service) takesNothing(ctx context.Context, to remote) core.Text {
	if all, err := s.places(ctx); err == nil && len(all) > 1 {
		return core.Tf("The storage %s takes no backups", "%s depolaması yedekleri almıyor", placeOf(to))
	}
	return core.T("The storage takes no backups", "Depolama yedekleri almıyor")
}

// sendOne sends one copy. It reports whether the storage as a whole is the problem.
func (s *Service) sendOne(ctx context.Context, to remote, c sent) (away bool) {
	defer s.hold(c.backup())()
	out := s.outage(to.ID)
	size, err := s.upload3(ctx, to, c)
	if ctx.Err() != nil {
		return false // it goes on after the next start
	}
	switch {
	case errors.Is(err, core.ErrNotFound) || errors.Is(err, errFileMissing): // deleted before its turn came
		if b, err := s.depot(to, s.tm.retry); err == nil {
			b.Tidy(ctx, to.key(c.File))
		}
		logIf("copy not forgotten", s.dropSent(ctx, c.ID))
		return out.tries > 0
	case err == nil:
		c.Status, c.Size, c.Error = sentDone, size, core.Text{}
		if out.tries > 0 {
			_, err := s.st.DB.ExecContext(ctx, `UPDATE remote_copies SET next_at=0 WHERE status=? AND place=?`, sentWaiting, to.ID)
			logIf("waiting copies not hurried", err)
		}
	default:
		slog.Warn("backup: copy not sent", "backup", c.ID, "attempt", c.Attempts+1, "err", err)
		err = storageError(err)
		away = refusesAll(err)
		c.Attempts++
		c.Error = messageOf(err)
		tries := c.Attempts
		if away {
			out.tries++
			tries = out.tries
		}
		c.NextAt = s.now().Add(min(time.Minute<<min(tries-1, 10), 6*time.Hour)).UnixMilli()
		switch {
		case away && !out.told && c.Attempts <= tellAfter && max(tries, c.Attempts) >= tellAfter: // with more attempts it was said before
			out.told = true
			s.notify(ctx, core.Event{Severity: core.SeverityWarning, Body: join(c.Error, textKeepsTrying),
				Title: s.takesNothing(ctx, to)})
		case !away && c.Attempts == tellAfter:
			s.notify(ctx, core.Event{Severity: core.SeverityWarning, AppID: c.AppID, Body: join(c.Error, textKeepsTrying),
				Title: core.T("A backup could not be sent to the storage", "Bir yedek depolamaya gönderilemedi")})
		}
		if away {
			_, err := s.st.DB.ExecContext(ctx, `UPDATE remote_copies SET next_at=?, error=? WHERE status=? AND place=? AND next_at<?`, c.NextAt, c.Error.JSON(), sentWaiting, to.ID, c.NextAt)
			logIf("waiting copies not put off", err)
		}
	}
	logIf("result of the copy not saved", s.saveSent(ctx, c))
	if err == nil && c.Auto {
		logIf("old copies not removed", s.pruneRemote(ctx, to, c.Kind, c.AppID))
		s.openNow(ctx, to, c)
	}
	return away
}

// refusesAll tells whether no other copy would fare better.
func refusesAll(err error) bool {
	for _, code := range []string{"storage_unreachable", "storage_keys", "storage_denied", "storage_bucket", "storage_region", "storage_busy", errOtherKey.Code, errStalled.Code} {
		if hasCode(err, code) {
			return true
		}
	}
	return false
}

func (s *Service) upload3(ctx context.Context, to remote, c sent) (int64, error) {
	r, err := s.record(ctx, c.backup())
	if err != nil {
		return 0, err
	}
	f, err := s.openBackup(r)
	if known := (*core.Error)(nil); err != nil && !errors.As(err, &known) {
		err = errUnreadable.With(err)
	}
	if err != nil {
		return 0, err
	}
	defer f.Close()
	b, err := s.depot(to, s.tm.retry)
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
	if n, err := b.Size(ctx, to.key(c.File)); err != nil {
		return 0, stalled(ctx, err)
	} else if n != in.size() {
		return 0, errNotWhole.With(fmt.Errorf("%d bytes were sent and %d arrived", in.size(), n))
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
	if kind == kindApp && s.stillEmpty(ctx, appID) {
		return nil
	}
	all, err := s.sent(ctx, `WHERE place=? AND kind=? AND app_id=? AND auto=1 AND status=? ORDER BY created_at DESC, id DESC`, to.ID, kind, appID, sentDone)
	if err != nil {
		return err
	}
	plan, err := s.schedule(ctx)
	if err != nil {
		return err
	}
	if all = surplus(all, to.Keep, plan.recent(to.Keep), func(c sent) int64 { return c.CreatedAt }); len(all) == 0 {
		return nil
	}
	b, err := s.depot(to, s.tm.retry)
	if err != nil {
		return err
	}
	for _, c := range all {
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
	if e.Status >= 500 || e.Status == http.StatusTooManyRequests {
		return core.Unavailable("storage_busy", core.Tf("The storage is not working right now. It says: %s", "Depolama şu anda çalışmıyor. Yanıtı: %s", e.Code)).With(err)
	}
	return core.Unavailable("storage_failed", core.Tf("The storage refused this: %s", "Depolama bunu reddetti: %s", e.Code)).With(err)
}

var folderPattern = lazyre.New(`^[A-Za-z0-9._-]+(/[A-Za-z0-9._-]+)*$`)

// checkRemote cleans up what somebody typed.
func checkRemote(r *remote) error {
	r.Endpoint, r.Region = strings.TrimRight(strings.TrimSpace(r.Endpoint), "/"), strings.TrimSpace(r.Region)
	r.Bucket, r.Folder, r.AccessKey = strings.TrimSpace(r.Bucket), strings.Trim(strings.TrimSpace(r.Folder), "/"), strings.TrimSpace(r.AccessKey)
	if r.signsIn() {
		return checkBox(r)
	}
	r.HostKey = ""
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
	case r.AccessKey == "" || strings.ContainsAny(r.AccessKey, " /,\r\n"):
		return core.Bad("accessKey", "bad_access_key", core.T("Type the access key.", "Erişim anahtarını yazın."))
	}
	return checkFolder(r)
}

func checkFolder(r *remote) error {
	switch {
	case r.Folder != "" && (!folderPattern.MatchString(r.Folder) || path.Clean(r.Folder) != r.Folder || strings.HasPrefix(r.Folder, "..") || len(r.Folder) > 200):
		return core.Bad("folder", "bad_folder", core.T("Use letters, digits, dots, dashes and / for the folder.", "Klasör için harf, rakam, nokta, tire ve / kullanın."))
	case r.Keep < 1 || r.Keep > maxRemote:
		return core.Bad("keep", "bad_keep", core.Tf("Keep between 1 and %d backups.", "1 ile %d arasında yedek saklayın.", maxRemote))
	}
	return nil
}

func checkBox(r *remote) error {
	r.Region, r.Bucket, r.HostKey = "", "", strings.TrimSpace(r.HostKey)
	u, err := boxURL(r.Endpoint)
	if err != nil {
		return err
	}
	switch {
	case r.AccessKey == "" || strings.ContainsAny(r.AccessKey, "\r\n\x00"):
		return core.Bad("accessKey", "bad_user", core.T("Type the user name.", "Kullanıcı adını yazın."))
	case r.HostKey == "" && u.Scheme == "sftp": // nobody else vouches for such a computer
		return core.Bad("endpoint", "host_key_needed", core.T("Look at the fingerprint of this computer first and say that it is the right one.", "Önce bu bilgisayarın parmak izine bakın ve doğru olduğunu onaylayın."))
	}
	return checkFolder(r)
}

// try writes, reads and deletes a small file, so mistakes show up today and not in the first night.
func (s *Service) try(ctx context.Context, r remote) error {
	b, err := s.depot(r, time.Millisecond)
	if err != nil {
		return err
	}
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
func (s *Service) scan(ctx context.Context, to remote) (found int, err error) {
	b, err := s.depot(to, s.tm.retry)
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
	rows, err := s.sent(ctx, `WHERE place=?`, to.ID)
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
		c, slug, ok := copyIn(o, prefix)
		c.ID, c.Place = copyID(c.ID, to.ID), to.ID
		if !ok || known[c.ID] {
			continue
		}
		for _, a := range apps {
			if slug != "" && a.Slug == slug {
				c.AppID, c.AppName = a.ID, a.Name
			}
		}
		if err := s.addSent(ctx, c); err != nil {
			return found, err
		}
		known[c.ID] = true
		found++
	}
	return found, nil
}

// withCopy hands the plain content of a copy to use while it arrives.
func (s *Service) withCopy(ctx context.Context, to remote, c sent, use func(plain io.Reader) error) error {
	b, err := s.depot(to, s.tm.retry)
	if err != nil {
		return err
	}
	pass, err := s.passphrase(to)
	if err != nil {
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
	if err == nil {
		err = use(plain)
	}
	return stalled(ctx, err)
}

// fetch brings a copy back into the folder on this machine, where it is an ordinary backup again.
func (s *Service) fetch(ctx context.Context, c sent, r *record) error {
	to, err := s.place(ctx, c.Place)
	if err != nil {
		return err
	}
	if err := s.need(s.folder, uint64(max(c.Size, 0))); err != nil {
		return err
	}
	if err := s.withCopy(ctx, to, c, func(plain io.Reader) error {
		return s.save(r, func(w io.Writer, _ string) error { _, err := io.Copy(w, plain); return err })
	}); err != nil {
		return err
	}
	// The same reading as after a crash: from its first to its last byte.
	m, err := s.read(context.WithoutCancel(ctx), r)
	if err == nil {
		bindFetchedApp(r, m)
	}
	return err
}

// bindFetchedApp keeps a copy with conflicting ownership available only to full-access users.
func bindFetchedApp(r *record, m *manifest) {
	if r.Kind != kindApp {
		return
	}
	if r.AppID != "" && r.AppID != m.App.ID {
		r.AppID, r.Note = "", errOthersCopy.Message
		return
	}
	r.AppID = m.App.ID
}

// openNow reads the copy that was just sent once a month, when somebody wants that.
func (s *Service) openNow(ctx context.Context, to remote, c sent) {
	if to.Try && s.trialDue(ctx, "copy:"+copyID(cmp.Or(c.AppID, kindPanel), to.ID), copyEvery) {
		s.openCopy(ctx, to, c)
	}
}

// openCopy reads a copy from the storage to its end, the way it would be brought back, and keeps nothing of it.
func (s *Service) openCopy(ctx context.Context, to remote, c sent) {
	err := s.withCopy(ctx, to, c, func(plain io.Reader) error {
		_, err := unpack(ctx, plain, c.Kind, nil, func(v manifestFile, in io.Reader) error {
			if c.Kind == kindPanel {
				return nil // unpack compares the checksum
			}
			return checkData(v, in)
		})
		if err == nil {
			_, err = io.Copy(io.Discard, plain) // the last piece proves that nothing is missing
		}
		return err
	})
	if ctx.Err() != nil {
		return
	}
	c.Tried = trial{At: s.now().UnixMilli(), OK: err == nil, Text: textCopyOpened}
	if err != nil {
		slog.Error("backup: a copy could not be read from the storage", "backup", c.ID, "err", err)
		c.Tried.Bad = hasCode(err, errDamaged.Code) || hasCode(err, errWrongPassphrase.Code) || hasCode(err, errRemoteGone.Code)
		if c.Tried.Text = messageOf(err); hasCode(err, errDamaged.Code) {
			c.Tried.Text = errCopyBroken.Message
		}
		title := core.T("A copy in the storage could not be read", "Depolamadaki bir kopya okunamadı")
		if c.Tried.Bad {
			title = core.T("A copy in the storage does not work", "Depolamadaki bir kopya çalışmıyor")
		}
		s.notify(ctx, core.Event{Severity: core.SeverityWarning, AppID: c.AppID, Body: c.Tried.Text, Title: title})
	}
	logIf("result of reading a copy not saved", s.saveSent(ctx, c))
}

func newSalt() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return base64.StdEncoding.EncodeToString(b)
}

// remoteStates tells of each backup how its copies elsewhere are doing.
func (s *Service) remoteStates(ctx context.Context) (map[string]string, error) {
	rows, err := s.sent(ctx, ``)
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for _, c := range rows { // one good copy is enough to say that there is one
		if id := c.backup(); out[id] != sentDone {
			out[id] = c.Status
		}
	}
	return out, nil
}

var (
	errNoRemote = core.Conflict("no_storage_connected", core.T(
		"No storage is connected yet.",
		"Henüz bağlı bir depolama yok."))
	errSamePlace = core.Bad("folder", "same_place", core.T(
		"This place is connected already. Choose another bucket or another folder.",
		"Bu yer zaten bağlı. Başka bir kova ya da başka bir klasör seçin."))
	errNothingGoes = core.Bad("only", "nothing_chosen", core.T(
		"Choose what goes there: the panel, apps or both.",
		"Oraya neyin gideceğini seçin: panel, uygulamalar ya da ikisi."))
	errManyPlaces = core.Conflict("too_many_places", core.Tf(
		"Up to %d places can be connected.", "En fazla %d yer bağlanabilir.", maxPlaces))
	errRemoteGone = &core.Error{Status: 404, Code: "remote_missing", Message: core.T(
		"This copy is no longer in the storage.",
		"Bu kopya artık depolamada yok.")}
	errCopyBroken = core.Conflict("copy_broken", core.T(
		"This copy is damaged and could not be brought back. Make a new backup now.",
		"Bu kopya bozulmuş, geri getirilemezdi. Şimdi yeni bir yedek alın."))
	textCopyOpened = core.T(
		"It was read from the storage to its end, and the passphrase opens it.",
		"Depolamadan sonuna kadar okundu ve parola onu açıyor.")
	errAlreadyHere = core.Conflict("already_here", core.T(
		"This backup is already on this machine.",
		"Bu yedek zaten bu makinede."))
	textKeepsTrying = core.T(
		"Gocker keeps trying as long as the backup is on this machine.",
		"Yedek bu makinede durduğu sürece Gocker denemeye devam eder.")
	textFetched = core.T("Brought back from the storage", "Depolamadan geri getirildi")
)
