package deploy

import (
	"cmp"
	"compress/gzip"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/httpx"
)

// The output of an instance goes together with it. Before that its end is written to a file, so that people can still
// read what an earlier version said. Nothing has to run for this while an app works.

const (
	keepText    = 2 << 20 // the end of what one instance wrote
	keepRoom    = 5 << 20 // all files of one app together; they are compressed
	diskBlock   = 4 << 10 // the least a file takes on the disk
	foundText   = 4 << 20 // the most a search answers with
	keepTime    = 8 * time.Second
	keepSecrets = 200 // values that older versions knew

	keyPastSecrets = "deploy.past_secrets." // sealed: secret values that any version of the app was started with
)

// outLine is a line of an app with the time when it was written.
type outLine struct {
	at   time.Time
	text string
}

// readOutput takes stamped output apart. A line without a time belongs to the one before it.
func readOutput(from io.Reader, mask *strings.Replacer, emit func(outLine)) error {
	w := &lineWriter{mask: mask, stamped: true}
	w.emit = func(line string) { emit(outLine{w.at, line}) }
	_, err := io.Copy(w, from)
	w.flush()
	return err
}

// cutStamp takes the time off the start of a line.
func (w *lineWriter) cutStamp(s string) string {
	if stamp, rest, _ := strings.Cut(s, " "); len(stamp) >= 20 {
		if at, err := time.Parse(time.RFC3339Nano, stamp); err == nil {
			w.at = at
			return rest
		}
	}
	return s
}

func (s *Service) outputDir(appID string) string {
	return filepath.Join(s.o.DataDir, "logs", "apps", appID)
}

// oldOutput is one file with what an instance wrote. Its name holds the time of the last line, the version and a mark
// of the instance.
type oldOutput struct {
	name       string
	last       time.Time
	deployment string
	mark       string
	size       int64
}

func markOf(instanceID string) string {
	h := fnv.New64a()
	h.Write([]byte(instanceID))
	return hex.EncodeToString(h.Sum(nil))
}

// oldOutputs lists the files of an app, the oldest first.
func (s *Service) oldOutputs(appID string) []oldOutput {
	entries, _ := os.ReadDir(s.outputDir(appID)) // none is normal
	var out []oldOutput
	for _, e := range entries {
		p := strings.Split(e.Name(), ".")
		if len(p) != 4 || p[3] != "gz" {
			continue
		}
		at, err := strconv.ParseInt(p[0], 10, 64)
		info, ierr := e.Info()
		if err == nil && ierr == nil {
			out = append(out, oldOutput{e.Name(), time.UnixMicro(at), p[1], p[2], info.Size()})
		}
	}
	slices.SortFunc(out, func(a, b oldOutput) int { return cmp.Or(a.last.Compare(b.last), strings.Compare(a.name, b.name)) })
	return out
}

// keepOutput saves what an instance wrote, before it is removed. It never stands in the way of that.
// deployment is the version it belongs to, "" when the instance knows that itself.
func (s *Service) keepOutput(ctx context.Context, drv core.Driver, id, deployment string) {
	ctx, cancel := context.WithTimeout(ctx, keepTime)
	defer cancel()
	in, err := s.find(ctx, drv, id)
	if err != nil || in == nil {
		return
	}
	app, err := s.st.App(ctx, in.AppID)
	if err != nil || s.leaving(app.ID) {
		return // with the app goes what it wrote
	}
	logs, err := drv.Logs(ctx, id, core.LogOptions{Tail: fromStart, Stamped: true})
	if err == nil {
		defer context.AfterFunc(ctx, func() { _ = logs.Close() })()
		err = errors.Join(s.saveOutput(ctx, app, cmp.Or(deployment, in.DeploymentID), id, logs), logs.Close())
	}
	if err != nil {
		slog.Warn("output of an old version not kept", "app", app.ID, "instance", id, "err", err)
	}
}

func (s *Service) leaving(appID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	l := s.lanes[appID]
	return l != nil && l.deleted
}

// saveOutput writes the end of it to a file and makes room.
func (s *Service) saveOutput(ctx context.Context, app core.App, deployment, id string, logs io.Reader) error {
	mask, err := s.maskOf(ctx, app.ID)
	if err != nil {
		return err // without it secrets could end up in the file
	}
	if strings.ContainsAny(deployment, `./\`) {
		deployment = "" // it becomes part of a file name
	}
	old, mark := s.oldOutputs(app.ID), markOf(id)
	var after time.Time
	if app.Driver == core.DriverCompose && len(old) > 0 { // some of its containers go on, and what they wrote is here already
		after = old[len(old)-1].last
	}
	var text []byte
	var last time.Time
	rerr := readOutput(logs, mask, func(l outLine) {
		if l.at.IsZero() {
			l.at = time.Now()
		}
		if l.at = l.at.Truncate(time.Microsecond); !l.at.After(after) {
			return
		}
		last = l.at
		text = append(append(append(l.at.UTC().AppendFormat(text, time.RFC3339Nano), ' '), l.text...), '\n')
		if len(text) > 2*keepText {
			text = lastLines(text)
		}
	})
	if text = lastLines(text); len(text) == 0 {
		return rerr
	}
	dir := s.outputDir(app.ID)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, "new-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name()) // when it could not be finished
	z := gzip.NewWriter(f)
	_, err = z.Write(text)
	if err = errors.Join(err, z.Close(), f.Close()); err != nil {
		return err
	}
	if err := os.Rename(f.Name(), filepath.Join(dir, fmt.Sprintf("%016d.%s.%s.gz", last.UnixMicro(), deployment, mark))); err != nil {
		return err
	}
	if app.Driver != core.DriverCompose { // an earlier try to remove the same instance
		for _, o := range old {
			if o.mark == mark && !o.last.Equal(last) {
				os.Remove(filepath.Join(dir, o.name))
			}
		}
	}
	room := int64(keepRoom)
	for _, o := range slices.Backward(s.oldOutputs(app.ID)) {
		if room -= max(o.size, diskBlock); room < 0 {
			os.Remove(filepath.Join(dir, o.name))
		}
	}
	if _, err := s.st.App(ctx, app.ID); errors.Is(err, core.ErrNotFound) { // it was deleted meanwhile
		s.dropOutput(app.ID)
	}
	return rerr
}

// lastLines cuts text to its end, from the start of a line.
func lastLines(text []byte) []byte {
	if len(text) <= keepText {
		return text
	}
	rest := text[len(text)-keepText-1:]
	return append(text[:0], rest[slices.Index(rest, '\n')+1:]...)
}

// earlierLogs is a driver whose apps end together with Gocker. Their output is still there at the next start.
type earlierLogs interface {
	EarlierLogs(ctx context.Context, take func(id, appID, deploymentID string, log io.Reader))
}

func (s *Service) keepEarlier() {
	drv, ok := s.o.Drivers.Get(core.DriverProcess).(earlierLogs)
	if !ok {
		return
	}
	ctx := context.WithoutCancel(s.base) // the driver stops between two of them
	drv.EarlierLogs(s.base, func(id, appID, deployment string, log io.Reader) {
		app, err := s.st.App(ctx, appID)
		if err == nil {
			err = s.saveOutput(ctx, app, deployment, id, log)
		}
		if err != nil && !errors.Is(err, core.ErrNotFound) {
			slog.Warn("output from before the last start not kept", "app", appID, "err", err)
		}
	})
}

// tidyOutput deletes files that were not finished when Gocker ended.
func (s *Service) tidyOutput() {
	half, _ := filepath.Glob(filepath.Join(s.outputDir("*"), "new-*"))
	for _, f := range half {
		os.Remove(f)
	}
}

func (s *Service) dropOutput(appID string) {
	if err := os.RemoveAll(s.outputDir(appID)); err != nil {
		slog.Warn("output of a deleted app not removed", "app", appID, "err", err)
	}
}

func (s *Service) pastSecrets(ctx context.Context, appID string) (values []string, err error) {
	raw, err := s.st.SecretSetting(ctx, keyPastSecrets+appID)
	if err != nil || raw == "" {
		return nil, err
	}
	return values, json.Unmarshal([]byte(raw), &values)
}

// notePastSecrets remembers the secret values of a version that is about to start: long after others took their place,
// its output is still hidden where it shows one of them.
func (s *Service) notePastSecrets(ctx context.Context, appID string, env []core.EnvVar) error {
	known, err := s.pastSecrets(ctx, appID)
	if err != nil {
		return err
	}
	used, err := s.liveSecrets(ctx, appID)
	if err != nil {
		return err
	}
	n := len(known)
	for _, v := range append(slices.Clone(used), env...) {
		if v.Secret && len(v.Value) >= minMask && !slices.Contains(known, v.Value) {
			known = append(known, v.Value)
		}
	}
	if len(known) == n {
		return nil
	}
	raw, err := json.Marshal(known[max(0, len(known)-keepSecrets):])
	if err != nil {
		return err
	}
	return s.st.SetSecretSetting(ctx, keyPastSecrets+appID, string(raw))
}

// foundLine is a line that a search found.
type foundLine struct {
	At      int64  `json:"at"`
	Version int    `json:"version"` // number of the deployment, 0 = not known
	Line    string `json:"line"`
}

// logSearch collects the newest lines that fit.
type logSearch struct {
	want     string // in small letters
	from, to time.Time
	limit    int
	hits     []foundLine
	size     int // of their text
	more     bool
}

func (q *logSearch) add(version int, l outLine) {
	if !q.from.IsZero() && l.at.Before(q.from) || !q.to.IsZero() && l.at.After(q.to) ||
		q.want != "" && !strings.Contains(strings.ToLower(l.text), q.want) {
		return
	}
	at := int64(0)
	if !l.at.IsZero() {
		at = l.at.UnixMilli()
	}
	q.hits = append(q.hits, foundLine{at, version, l.text})
	if q.size += len(l.text); len(q.hits) >= 2*q.limit || q.size >= 2*foundText {
		q.cut()
	}
}

func (q *logSearch) cut() {
	slices.SortStableFunc(q.hits, func(a, b foundLine) int { return cmp.Compare(a.At, b.At) })
	q.size = 0
	for i, l := range slices.Backward(q.hits) {
		if q.size += len(l.Line); len(q.hits)-i > q.limit || q.size > foundText {
			q.size -= len(l.Line)
			q.hits, q.more = slices.Delete(q.hits, 0, i+1), true
			break
		}
	}
}

// searchLogs looks through what an app writes and what its earlier versions wrote.
func (s *Service) searchLogs(c *gin.Context) {
	app, _, ok := s.app(c, core.LevelView)
	if !ok {
		return
	}
	limit, ok := number(c, "limit", 1000, 1, 5000)
	if !ok {
		return
	}
	q := &logSearch{want: strings.ToLower(strings.TrimSpace(c.Query("q"))), limit: limit, hits: []foundLine{}}
	for name, at := range map[string]*time.Time{"from": &q.from, "to": &q.to} {
		raw := c.Query(name)
		if raw == "" {
			continue
		}
		ms, err := strconv.ParseInt(raw, 10, 64)
		if err != nil {
			httpx.Fail(c, core.Bad(name, "bad_time", core.T("Please choose a day and a time.", "Lütfen bir gün ve saat seçin.")))
			return
		}
		*at = time.UnixMilli(ms)
	}
	if !q.from.IsZero() && !q.to.IsZero() && q.to.Before(q.from) {
		httpx.Fail(c, core.Bad("to", "bad_time", core.T("The end lies before the beginning.", "Bitiş, başlangıçtan önce.")))
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), time.Minute)
	defer cancel()
	missing, err := s.findLines(ctx, app, q)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	q.cut()
	httpx.OK(c, gin.H{"items": q.hits, "more": q.more, "missing": missing})
}

// findLines reads the instances that are there first and the files then, so that one that is removed meanwhile is not
// missed. missing tells that something could not be read.
func (s *Service) findLines(ctx context.Context, app core.App, q *logSearch) (missing bool, err error) {
	mask, err := s.maskOf(ctx, app.ID)
	if err != nil {
		return false, err
	}
	numbers, err := s.numbers(ctx, app.ID)
	if err != nil {
		return false, err
	}
	compose, files := app.Driver == core.DriverCompose, s.oldOutputs(app.ID)
	var after time.Time
	if compose && len(files) > 0 {
		after = files[len(files)-1].last
	}
	read := map[string]bool{}
	o := core.LogOptions{Tail: fromStart, Stamped: true, Since: q.from, Until: q.to}
	if !q.to.IsZero() {
		o.Until = q.to.Add(time.Second)
	}
	for _, server := range append([]string{app.ServerID}, app.Others()...) {
		drv := s.o.Drivers.Get(core.Place(app.Driver, server))
		if drv == nil || app.CurrentID == "" {
			missing = missing || app.CurrentID != ""
			continue
		}
		all, err := s.list(ctx, drv)
		if err != nil {
			missing = true
			continue
		}
		for _, in := range all {
			if in.AppID != app.ID {
				continue
			}
			logs, err := drv.Logs(ctx, in.ID, o)
			if err == nil {
				stop := context.AfterFunc(ctx, func() { _ = logs.Close() })
				err = readOutput(logs, mask, func(l outLine) {
					if l.at.Truncate(time.Microsecond).After(after) || l.at.IsZero() {
						q.add(numbers[in.DeploymentID], l)
					}
				})
				stop()
				_ = logs.Close()
				read[markOf(in.ID)] = !compose
			}
			missing = missing || err != nil && !errors.Is(err, core.ErrNotFound)
		}
	}
	if !compose {
		files = s.oldOutputs(app.ID)
	}
	for _, f := range slices.Backward(files) {
		if read[f.mark] || f.last.Before(q.from) {
			continue
		}
		if ctx.Err() != nil {
			return true, nil // the newest are there
		}
		if err := s.readKept(app.ID, f, mask, func(l outLine) { q.add(numbers[f.deployment], l) }); err != nil && !errors.Is(err, os.ErrNotExist) {
			slog.Warn("kept output not read", "app", app.ID, "file", f.name, "err", err)
			missing = true
		}
	}
	return missing, nil
}

func (s *Service) readKept(appID string, o oldOutput, mask *strings.Replacer, emit func(outLine)) error {
	f, err := os.Open(filepath.Join(s.outputDir(appID), o.name))
	if err != nil {
		return err
	}
	defer f.Close()
	z, err := gzip.NewReader(f)
	if err != nil {
		return err
	}
	return readOutput(z, mask, emit) // it was hidden before it was kept, but more may be a secret by now
}

// numbers returns the numbers of an app's versions by ID.
func (s *Service) numbers(ctx context.Context, appID string) (map[string]int, error) {
	rows, err := s.st.DB.QueryContext(ctx, `SELECT id, number FROM deployments WHERE app_id=?`, appID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int{}
	for rows.Next() {
		var id string
		var n int
		if err := rows.Scan(&id, &n); err != nil {
			return nil, err
		}
		out[id] = n
	}
	return out, rows.Err()
}
