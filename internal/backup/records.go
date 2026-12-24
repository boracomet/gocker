package backup

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/lazyre"
	"github.com/boracomet/gocker/internal/store"
)

const (
	statusRunning = "running"
	statusDone    = "done"
	statusFailed  = "failed"

	// Part of the file name, so it is still known when only the file is left. Without one a person made it.
	markDaily  = "-daily"
	markSafety = "-before-restore" // made by itself before a restore replaced the data
	markUpload = "-uploaded"
	markMoment = "-moment" // an earlier moment of a database, set up again

	foundBy = "found" // CreatedBy of a file that lay in the folder without an entry

	maxListed = 200 // per target; the limits below keep every target under it
	maxByHand = 50  // backups of one target that only a person deletes
	maxFailed = 10  // failed attempts of one target
	minSafety = 3   // copies made before a restore that always stay
	safetyAge = 30 * 24 * time.Hour
)

// record is one row of the backups table.
type record struct {
	ID, Kind, AppID, File string
	Size                  int64
	SHA256, Status        string
	From                  core.Text // where it comes from, when it is not an ordinary backup
	Note                  core.Text // why it failed, or what to know about a finished one
	CreatedBy             string    // a person, "" for the schedule, or foundBy
	CreatedAt             int64
	Tried                 trial // when somebody last opened it to see whether it works
}

// safety tells that this copy was made by itself before a restore.
func (r record) safety() bool {
	_, mark, _ := nameParts(r.File)
	return mark == markSafety
}

// sentences is what the column "error" holds.
type sentences struct {
	Note  core.Text `json:"note,omitzero"`
	From  core.Text `json:"from,omitzero"`
	Tried trial     `json:"tried,omitzero"`
}

const recordCols = `id, kind, app_id, file, size, sha256, status, error, created_by, created_at`

func scanRecord(scan func(...any) error) (r record, err error) {
	var raw string
	if err = scan(&r.ID, &r.Kind, &r.AppID, &r.File, &r.Size, &r.SHA256, &r.Status, &raw, &r.CreatedBy, &r.CreatedAt); err != nil || raw == "" {
		return r, err
	}
	var t sentences
	err = json.Unmarshal([]byte(raw), &t)
	r.Note, r.From, r.Tried = t.Note, t.From, t.Tried
	return r, err
}

func (r record) sentences() (string, error) {
	if r.Note.IsZero() && r.From.IsZero() && r.Tried.At == 0 {
		return "", nil
	}
	raw, err := json.Marshal(sentences{r.Note, r.From, r.Tried})
	return string(raw), err
}

func (s *Service) records(ctx context.Context, where string, args ...any) ([]record, error) {
	rows, err := s.st.DB.QueryContext(ctx, `SELECT `+recordCols+` FROM backups `+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []record
	for rows.Next() {
		r, err := scanRecord(rows.Scan)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *Service) record(ctx context.Context, id string) (record, error) {
	r, err := scanRecord(s.st.DB.QueryRowContext(ctx, `SELECT `+recordCols+` FROM backups WHERE id=?`, id).Scan)
	return r, store.NotFound(err)
}

// draft is a backup that nobody knows about yet.
func (s *Service) draft(kind string, app core.App, userID, mark string) *record {
	now := s.now()
	r := &record{ID: core.NewID("bak"), Kind: kind, AppID: app.ID, Status: statusRunning, CreatedBy: userID, CreatedAt: now.UnixMilli()}
	r.File = fileName(kind, app.Slug, now, mark, r.ID)
	if mark == markSafety {
		r.From = textBeforeRestore
	}
	return r
}

// begin writes down that a backup is on its way. Until end is called its file is protected.
func (s *Service) begin(ctx context.Context, kind string, app core.App, userID, mark string) (r *record, end func(), err error) {
	r = s.draft(kind, app, userID, mark)
	// Held before the row exists, so the clean-up after a restart cannot take it for an interrupted one.
	end = s.hold(r.ID)
	if err := s.insert(ctx, *r); err != nil {
		end()
		return nil, nil, err
	}
	return r, end, nil
}

func (s *Service) insert(ctx context.Context, r record) error {
	text, err := r.sentences()
	if err != nil {
		return err
	}
	_, err = s.st.DB.ExecContext(ctx, `INSERT INTO backups (`+recordCols+`) VALUES (?,?,?,?,?,?,?,?,?,?)`,
		r.ID, r.Kind, r.AppID, r.File, r.Size, r.SHA256, r.Status, text, r.CreatedBy, r.CreatedAt)
	return err
}

// settle writes the result of a backup, but only while it still counts as running.
func (s *Service) settle(ctx context.Context, r *record) error {
	text, err := r.sentences()
	if err != nil {
		return err
	}
	return s.durably(ctx, `UPDATE backups SET size=?, sha256=?, status=?, error=?, finished_at=? WHERE id=? AND status='running'`,
		r.Size, r.SHA256, r.Status, text, s.now().UnixMilli(), r.ID)
}

// setNote replaces the sentence next to a finished backup.
func (s *Service) setNote(ctx context.Context, id string, t core.Text) error {
	r, err := s.record(ctx, id)
	if err != nil {
		return err
	}
	r.Note = t
	return s.amend(ctx, r)
}

// amend saves the state and the sentences of a backup that already ended.
func (s *Service) amend(ctx context.Context, r record) error {
	text, err := r.sentences()
	if err != nil {
		return err
	}
	_, err = s.st.DB.ExecContext(ctx, `UPDATE backups SET status=?, error=? WHERE id=?`, r.Status, text, r.ID)
	return err
}

func (s *Service) forget(ctx context.Context, id string) error {
	_, err := s.st.DB.ExecContext(ctx, `DELETE FROM backups WHERE id=?`, id)
	return err
}

// newest returns the last complete backup of an app. Rows are counted in the order they were made: the clock
// of a machine can be wrong for a while.
func (s *Service) newest(ctx context.Context, appID string) (record, bool) {
	r, err := scanRecord(s.st.DB.QueryRowContext(ctx, `SELECT `+recordCols+` FROM backups WHERE kind='app' AND app_id=? AND status='done' ORDER BY rowid DESC LIMIT 1`, appID).Scan)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		logIf("could not look up the last backup", err, "app", appID)
	}
	return r, err == nil
}

// full refuses one more backup that only a person can delete, once there are many of them.
func (s *Service) full(ctx context.Context, kind, appID string) error {
	all, err := s.records(ctx, `WHERE kind=? AND app_id=? AND status<>'failed' AND created_by NOT IN ('', ?)`, kind, appID, foundBy)
	if err != nil {
		return err
	}
	n := 0
	for _, r := range all {
		if !r.safety() {
			n++
		}
	}
	if n >= maxByHand {
		return errTooMany
	}
	return nil
}

// durably runs one statement whose result survives a power cut as soon as it returns. The database normally
// gives that up for speed, but here files are deleted or overwritten right afterwards because of what it says.
func (s *Service) durably(ctx context.Context, query string, args ...any) error {
	if s.st.Postgres() { // it always waits for the disk
		_, err := s.st.DB.ExecContext(ctx, query, args...)
		return err
	}
	c, err := s.st.DB.Conn(ctx)
	if err != nil {
		return err
	}
	defer c.Close()
	// fullfsync only means something on macOS, whose normal flush stops at the disk's own memory.
	if _, err := c.ExecContext(ctx, `PRAGMA synchronous=FULL; PRAGMA fullfsync=ON`); err != nil {
		return err
	}
	defer func() {
		_, err := c.ExecContext(context.WithoutCancel(ctx), `PRAGMA synchronous=NORMAL; PRAGMA fullfsync=OFF`)
		logIf("database connection stays slow", err)
	}()
	_, err = c.ExecContext(ctx, query, args...)
	return err
}

// fileName tells a person who finds the file later what it is.
func fileName(kind, slug string, at time.Time, mark, id string) string {
	what := "panel"
	if kind == kindApp {
		what = "app-" + slug
	}
	return "gocker-" + what + "-" + at.Format("20060102-150405") + mark + "-" + id + ".tar.gz"
}

var filePattern = lazyre.New(`^gocker-(?:panel|app-([a-z0-9-]{1,63}))-\d{8}-\d{6}(-daily|-before-restore|-uploaded|-moment)?-(bak_[a-z0-9]+)\.tar\.gz$`)

// nameParts reads a file name again. The slug of a panel backup is empty, and so is everything of a name that
// we never gave.
func nameParts(file string) (slug, mark, id string) {
	if m := filePattern.FindStringSubmatch(file); m != nil {
		return m[1], m[2], m[3]
	}
	return "", "", ""
}

var timePattern = lazyre.New(`-(\d{8}-\d{6})(?:-|$)`)

// fileTime reads from a file name when the backup was made.
func fileTime(file string) (time.Time, bool) {
	all := timePattern.FindAllStringSubmatch(file, -1)
	if len(all) == 0 {
		return time.Time{}, false
	}
	at, err := time.ParseInLocation("20060102-150405", all[len(all)-1][1], time.Local)
	return at, err == nil
}
