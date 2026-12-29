package runtime

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/boracomet/gocker/internal/core"
)

// Logs streams a container's output. With Follow it also survives restarts of the container.
func (d *Docker) Logs(ctx context.Context, id string, o core.LogOptions) (io.ReadCloser, error) {
	e, c, err := d.owned(ctx, id)
	if err != nil {
		return nil, err
	}
	return d.openLogs(ctx, e, c, o.Follow, o.Stamped, logQuery(o))
}

func logQuery(o core.LogOptions) url.Values {
	q := url.Values{"tail": {strconv.Itoa(tailOf(o))}}
	for name, at := range map[string]time.Time{"since": o.Since, "until": o.Until} {
		if !at.IsZero() {
			q.Set(name, unixTime(at))
		}
	}
	return q
}

// unixTime is how the engine wants to be told a time.
func unixTime(t time.Time) string { return fmt.Sprintf("%d.%09d", t.Unix(), t.Nanosecond()) }

// openLogs reads from where q says. With stamps, every line starts with its time.
func (d *Docker) openLogs(ctx context.Context, e *engine, c container, follow, stamps bool, q url.Values) (io.ReadCloser, error) {
	ctx, cancel := context.WithCancel(ctx)
	l := &dockerLogs{ctx: ctx, cancel: cancel, e: e, id: c.ID, follow: follow, stamps: stamps, started: c.State.StartedAt, retry: time.Second}
	if err := l.open(c.Config.Tty, q); err != nil {
		cancel()
		return nil, d.engineError(err)
	}
	return l, nil
}

// dockerLogs turns the engine's framed stream into lines while it is read; it needs no goroutine.
type dockerLogs struct {
	ctx     context.Context
	cancel  context.CancelFunc
	e       *engine
	id      string
	follow  bool
	stamps  bool
	started time.Time // of the run we are reading
	retry   time.Duration

	body io.ReadCloser
	src  *bufio.Reader
	tty  bool
	out  bytes.Buffer
	err  error // why the stream ended, while there are still lines to hand out
	// Output and errors arrive mixed; a line cut into frames must not swallow a piece of the other stream.
	stdout, stderr *lineWriter
}

func (l *dockerLogs) open(tty bool, q url.Values) error {
	q.Set("stdout", "1")
	q.Set("stderr", "1")
	if l.follow {
		q.Set("follow", "1")
	}
	if l.stamps {
		q.Set("timestamps", "1")
	}
	res, err := l.e.do(l.ctx, http.MethodGet, "/containers/"+l.id+"/logs", q, nil, "")
	if err != nil {
		return err
	}
	l.body, l.tty = res.Body, tty
	l.src = bufio.NewReaderSize(res.Body, 32<<10)
	l.stdout, l.stderr = toLines(&l.out), toLines(&l.out)
	l.stdout.stamped, l.stderr.stamped = l.stamps, l.stamps
	return nil
}

func (l *dockerLogs) Read(p []byte) (int, error) {
	for l.out.Len() == 0 {
		if l.err == nil {
			if l.err = l.next(); l.err != nil {
				_ = l.stdout.Flush()
				_ = l.stderr.Flush()
			}
			continue
		}
		if l.ctx.Err() != nil {
			return 0, io.EOF
		}
		if l.err != io.EOF {
			return 0, l.err
		}
		if !l.follow || !l.reopen() {
			return 0, io.EOF
		}
		l.err = nil
	}
	return l.out.Read(p)
}

// next reads one frame: a byte for the stream, three empty ones and four with the length, then the text.
// A container with a terminal sends plain text instead.
func (l *dockerLogs) next() error {
	if l.tty {
		buf := make([]byte, 4<<10)
		n, err := l.src.Read(buf)
		_, _ = l.stdout.Write(buf[:n])
		return err
	}
	return nextFrame(l.src, l.stdout, l.stderr)
}

func nextFrame(src io.Reader, stdout, stderr io.Writer) error {
	var head [8]byte
	if _, err := io.ReadFull(src, head[:]); err != nil {
		return err // io.EOF between two frames is the normal end
	}
	w := stdout
	switch head[0] {
	case 0, 1:
	case 2:
		w = stderr
	case 3: // the engine itself failed, for example because the log file is damaged
		why, _ := io.ReadAll(io.LimitReader(src, min(int64(binary.BigEndian.Uint32(head[4:])), maxErrorBody)))
		_, _ = stderr.Write([]byte("[engine] " + strings.TrimSpace(string(why)) + "\n"))
		return errors.New("the engine could not read the log")
	default:
		return fmt.Errorf("unknown output stream %d", head[0])
	}
	_, err := io.CopyN(w, src, int64(binary.BigEndian.Uint32(head[4:])))
	if errors.Is(err, io.EOF) {
		err = io.ErrUnexpectedEOF
	}
	return err
}

// reopen waits until a container that ended runs again. It gives up when the container is gone.
func (l *dockerLogs) reopen() bool {
	l.body.Close()
	t := time.NewTimer(l.retry)
	defer t.Stop()
	for {
		select {
		case <-l.ctx.Done():
			return false
		case <-t.C:
		}
		c, err := l.e.inspect(l.ctx, l.id)
		if err != nil {
			return false
		}
		if !c.State.StartedAt.Equal(l.started) {
			l.started = c.State.StartedAt
			return l.open(c.Config.Tty, url.Values{"since": {unixTime(l.started)}}) == nil
		}
		t.Reset(2 * l.retry)
	}
}

// Close ends the stream. Cancelling the request also frees its connection.
func (l *dockerLogs) Close() error {
	l.cancel()
	return nil
}
