package backup

import (
	"archive/tar"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/boracomet/gocker/internal/core"
)

// To go back, a copy of the app that has no network gets the last full copy before the moment and the log from there.
// Its database works through the log and stops at the moment. Then it writes its data out like any database, and from
// there on that is a backup like the others.

const (
	exitOtherMajor = 45

	momentSetup = pgSetup + `dir="${PGDATA:-/var/lib/postgresql/data}/gocker"; umask 077
`
	momentFiles = momentSetup + `[ "$(postgres -V | sed 's/^[^0-9]*\([0-9]*\).*/\1/')" = "$GOCKER_MAJOR" ] || exit 45
mkdir -p "$dir"; cd "$dir"; ` + feed + `tar -xzof -`
	momentLog = momentSetup + `mkdir -p "$dir/pg_wal"; cd "$dir/pg_wal"; ` + feed + `tar -xof -`

	// Nobody can reach it and it is deleted afterwards, so it may be careless with the disk. Its words have to be
	// English because we read them.
	momentStart = momentSetup + `cat >> "$dir/postgresql.auto.conf" <<S

listen_addresses = ''
port = 5432
unix_socket_directories = '/var/run/postgresql'
hba_file = '$dir/pg_hba.conf'
ssl = off
shared_buffers = '128MB'
huge_pages = off
fsync = off
full_page_writes = off
autovacuum = off
hot_standby = off
synchronous_standby_names = ''
archive_mode = off
logging_collector = off
log_destination = 'stderr'
lc_messages = 'C'
primary_conninfo = ''
primary_slot_name = ''
archive_cleanup_command = ''
recovery_end_command = ''
restore_command = 'false'
recovery_target = ''
recovery_target_name = ''
recovery_target_lsn = ''
recovery_target_xid = ''
recovery_target_time = '$GOCKER_AT'
recovery_target_inclusive = on
recovery_target_action = 'promote'
recovery_target_timeline = 'current'
cron.launch_active_jobs = off
S
echo 'local all all trust' > "$dir/pg_hba.conf"
rm -f "$dir/standby.signal"
`
	momentGo = `: > "$dir/recovery.signal"; : > "$dir/gocker.log"
pg_ctl -D "$dir" -l "$dir/gocker.log" -W start >/dev/null`
	// Nothing was finished after the moment, so the log ends before the database could notice that it is there.
	momentToEnd = momentSetup + `printf "\nrecovery_target_time = ''\n" >> "$dir/postgresql.auto.conf"
` + momentGo
	momentLook = momentSetup + `if [ "$(q -c 'SELECT 1' 2>/dev/null)" = 1 ]; then echo ready
elif pg_ctl -D "$dir" status >/dev/null 2>&1; then echo going; cat /proc/[0-9]*/cmdline 2>/dev/null | tr '\0' ' ' | grep -o 'recovering [0-9A-F]*' || true
else echo ended; tail -n 20 "$dir/gocker.log"; fi`

	tooEarly = "before configured recovery target was reached"
)

var (
	errOtherMajor = core.Conflict("other_version", core.T(
		"The app runs another version of PostgreSQL now, which cannot read the history from before.",
		"Uygulama artık PostgreSQL'in başka bir sürümünü çalıştırıyor; o sürüm önceki geçmişi okuyamaz."))
	errNoSuchMoment = core.Bad("at", "no_such_moment", core.T(
		"We cannot go back to that moment. Choose one within the times that are shown.",
		"O ana dönemeyiz. Gösterilen zamanların içinden bir an seçin."))
	errNotSetUp = &core.Error{Status: 500, Code: "moment_failed", Message: core.T(
		"That moment could not be set up again. Nothing was changed; the details are in Gocker's log.",
		"O an yeniden kurulamadı. Hiçbir şey değişmedi; ayrıntılar Gocker günlüğünde.")}
)

// moment is what has to be read to get to a time.
type moment struct {
	at int64
	t  stretch
	b  base
	to uint64 // the log is needed up to here
}

// find looks for a time in the history. Until done is called nothing of it is deleted.
func (h *history) find(at int64) (m moment, done func(), err error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.gone {
		return m, nil, errNoSuchMoment
	}
	for _, t := range h.stretches {
		for _, b := range t.whole() {
			if b.At <= at && at <= t.Until {
				m = moment{at: at, t: t, b: b}
			}
		}
	}
	if m.b.File == "" {
		return m, nil, errNoSuchMoment
	}
	m.to = max(h.upTo(m.t, at), m.b.End)
	h.using++
	return m, func() {
		h.mu.Lock()
		defer h.mu.Unlock()
		h.using--
	}, nil
}

// saveMoment writes a backup of what the database held at a moment.
func (s *Service) saveMoment(ctx context.Context, r *record, app core.App, h *history, m moment) error {
	if err := s.need(s.folder, s.guess(ctx, app.ID)); err != nil {
		return err
	}
	d, drop, err := s.spareServer(ctx, app, momentEngine, "sleep 1000000")
	if err != nil {
		return err
	}
	defer drop()
	d.user = "postgres"
	if err := s.setUp(ctx, d, h, m); err != nil {
		var ended *scriptError
		if errors.As(err, &ended) && ended.code == exitOtherMajor {
			return errOtherMajor
		}
		if known := (*core.Error)(nil); errors.As(err, &known) || ctx.Err() != nil {
			return err
		}
		return errNotSetUp.With(err)
	}
	return s.saveDump(ctx, r, d)
}

// setUp brings an empty database to a moment.
func (s *Service) setUp(ctx context.Context, d *server, h *history, m moment) error {
	send := func(script string, size int64, env []string, in io.Reader) error {
		ctx, alive, stop := s.stalling(ctx)
		defer stop()
		return stalled(ctx, d.run(ctx, script, append(env, fmt.Sprintf("GOCKER_SIZE=%d", size)), &watched{in, alive}, nil))
	}
	f, err := os.Open(filepath.Join(h.folder(m.t), m.b.File))
	if err != nil {
		return err
	}
	defer f.Close()
	if err := send(momentFiles, m.b.Size, []string{fmt.Sprintf("GOCKER_MAJOR=%d", m.t.Major)}, f); err != nil {
		return err
	}
	first, last := m.b.Start/m.t.Segment, (m.to-1)/m.t.Segment
	log, size := h.packLog(ctx, m.t, first, last)
	err = send(momentLog, size, nil, log)
	if err = errors.Join(err, log.Close()); err != nil {
		return err
	}
	at := time.UnixMilli(m.at).UTC().Format("2006-01-02 15:04:05.000") + "+00"
	if err := d.run(ctx, momentStart+momentGo, []string{"GOCKER_AT=" + at}, nil, nil); err != nil {
		return err
	}
	return s.arrived(ctx, d)
}

// packLog reads a part of the log as a tar archive of a known size. The database wants whole files, so the last one is
// filled up with zeros.
func (h *history) packLog(ctx context.Context, t stretch, first, last uint64) (io.ReadCloser, int64) {
	out, in := io.Pipe()
	go func() {
		tw := tar.NewWriter(in)
		err := func() error {
			for n := first; n <= last; n++ {
				if err := tw.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: t.logName(n), Mode: 0o600, Size: int64(t.Segment)}); err != nil {
					return err
				}
				f, err := h.openLog(t, n)
				if err != nil {
					return err
				}
				got, err := io.Copy(tw, io.LimitReader(ctxReader{ctx, f}, int64(t.Segment)))
				if err = errors.Join(err, f.Close()); err != nil {
					return err
				}
				if got < int64(t.Segment) && n < last {
					return fmt.Errorf("the log lacks a part of %s", t.logName(n))
				}
				if _, err := io.CopyN(tw, zeros{}, int64(t.Segment)-got); err != nil {
					return err
				}
			}
			return tw.Close()
		}()
		_ = in.CloseWithError(err)
	}()
	return out, int64(last-first+1)*(512+int64(t.Segment)) + 1024
}

type zeros struct{}

func (zeros) Read(p []byte) (int, error) {
	clear(p)
	return len(p), nil
}

// arrived waits until the database is at its moment.
func (s *Service) arrived(ctx context.Context, d *server) error {
	moved, before, gone, again := time.Now(), "", 0, false
	for {
		if !sleep(ctx, s.tm.look) {
			return context.Cause(ctx)
		}
		var out strings.Builder
		if err := d.run(ctx, momentLook, nil, nil, &atMost{&out, 64 << 10, errors.New("too long an answer")}); err != nil {
			return err
		}
		state, said, _ := strings.Cut(strings.TrimSpace(out.String()), "\n")
		switch {
		case state == "ready":
			return nil
		case state == "ended" && strings.Contains(said, tooEarly) && !again:
			again, gone = true, 0
			if err := d.run(ctx, momentToEnd, nil, nil, nil); err != nil {
				return err
			}
		case state == "ended":
			if gone++; gone > 10 { // for a moment it is not there yet
				return fmt.Errorf("the database ended: %s", said)
			}
			continue
		}
		if out.String() != before {
			before, moved = out.String(), time.Now()
		} else if time.Since(moved) > s.tm.stall {
			return errStalled
		}
	}
}

// runMoment makes the backup of a moment and, when somebody wants that, puts it back at once.
func (s *Service) runMoment(ctx context.Context, r *record, app core.App, h *history, m moment, back bool, userID string) {
	began := time.Now()
	err := s.finish(ctx, r, s.saveMoment(ctx, r, app, h, m))
	bg := context.WithoutCancel(ctx)
	logIf("old entries not removed", s.tidy(bg, r.Kind, r.AppID), "app", r.AppID)
	if ctx.Err() != nil {
		return
	}
	if err != nil {
		if back {
			s.tellRestore(bg, app, core.SeverityWarning, messageOf(err))
		}
		return
	}
	slog.Info("backup: a moment was set up again", "app", app.ID, "took", time.Since(began).Round(time.Second))
	if back {
		s.setRestoring(r.ID)
		defer s.setRestoring("")
		s.runRestore(ctx, *r, app, userID)
	}
}
