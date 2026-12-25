package runtime

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/boracomet/gocker/internal/core"
)

// execMark is a variable of every command we run. By it the command and its children are found again when they
// have to end: the engine lets them run on when nobody listens any more.
const execMark = "GOCKER_EXEC"

type execRequest struct {
	AttachStdin, AttachStdout, AttachStderr bool
	Tty                                     bool
	Cmd, Env                                []string
	User                                    string `json:",omitempty"`
	ConsoleSize                             []uint `json:",omitempty"`
}

var errNotRunning = core.Conflict("not_running", core.T(
	"The app is not running. Start it and try again.", "Uygulama çalışmıyor. Başlatıp yeniden deneyin."))

// Exec runs a command inside a running container of this panel.
func (d *Docker) Exec(ctx context.Context, id string, s core.ExecSpec) (int, error) {
	e, c, err := d.owned(ctx, id)
	if err != nil {
		return 0, err
	}
	if !c.State.Running || c.State.Restarting {
		return 0, errNotRunning
	}
	return d.exec(ctx, e, c.ID, s)
}

func (d *Docker) exec(ctx context.Context, e *engine, container string, s core.ExecSpec) (int, error) {
	mark := core.NewID("exec")
	r := execRequest{AttachStdin: s.Stdin != nil, AttachStdout: true, AttachStderr: true, Tty: s.TTY, Cmd: s.Cmd, Env: append([]string{execMark + "=" + mark}, s.Env...), User: s.User}
	if s.TTY && s.Size.Rows > 0 && !olderAPI(e.api, "1.42") {
		r.ConsoleSize = []uint{s.Size.Rows, s.Size.Cols}
	}
	var made struct{ ID string }
	if err := e.call(ctx, http.MethodPost, "/containers/"+container+"/exec", nil, r, &made); err != nil {
		if hasStatus(err, http.StatusConflict) {
			err = errNotRunning.With(err)
		}
		return 0, d.engineError(err)
	}
	if !containerID.MatchString(made.ID) {
		return 0, fmt.Errorf("the engine calls the command %q", made.ID)
	}
	err := d.attach(ctx, e, made.ID, s)
	if ctx.Err() != nil {
		d.endExec(context.WithoutCancel(ctx), e, container, mark)
		return 0, context.Cause(ctx)
	}
	if err != nil {
		d.endExec(ctx, e, container, mark)
		return 0, d.engineError(err)
	}
	return execCode(ctx, e, made.ID)
}

// execCode asks how the command ended. Its output can be complete a moment before the engine knows.
func execCode(ctx context.Context, e *engine, id string) (int, error) {
	for wait := 5 * time.Millisecond; ; wait = min(2*wait, time.Second) {
		var x struct {
			Running  bool
			ExitCode int
		}
		if err := e.call(ctx, http.MethodGet, "/exec/"+id+"/json", nil, nil, &x); err != nil {
			return 0, err
		}
		if !x.Running {
			return x.ExitCode, nil
		}
		select {
		case <-time.After(wait):
		case <-ctx.Done():
			return 0, context.Cause(ctx)
		}
	}
}

// attach starts the command and moves its input and output until it ends.
func (d *Docker) attach(ctx context.Context, e *engine, id string, s core.ExecSpec) error {
	conn, src, err := e.hijack(ctx, "/exec/"+id+"/start", map[string]any{"Detach": false, "Tty": s.TTY})
	if err != nil {
		return err
	}
	defer conn.Close()
	defer context.AfterFunc(ctx, func() { conn.Close() })()

	done := make(chan struct{})
	defer close(done)
	if s.TTY {
		go func() {
			if s.Size.Rows > 0 {
				e.resize(ctx, id, s.Size) // older engines do not take it with the command
			}
			for {
				select {
				case size, ok := <-s.Resize:
					if !ok {
						return
					}
					e.resize(ctx, id, size)
				case <-done:
					return
				}
			}
		}()
	}

	sent := make(chan error, 1)
	if s.Stdin == nil {
		sent <- nil
	} else {
		go func() {
			from := &sourceReader{r: s.Stdin}
			_, _ = io.Copy(conn, from) // a command may end without reading everything: its exit code tells
			sent <- from.err
			if from.err != nil {
				conn.Close() // never let half an input look like a whole one
			} else if c, ok := conn.(interface{ CloseWrite() error }); ok {
				_ = c.CloseWrite()
			}
		}()
	}

	stdout, stderr := s.Stdout, s.Stderr
	if stdout == nil {
		stdout = io.Discard
	}
	if stderr == nil {
		stderr = io.Discard
	}
	if s.TTY {
		_, err = io.Copy(stdout, src)
	} else {
		for err == nil {
			err = nextFrame(src, stdout, stderr)
		}
		if err == io.EOF {
			err = nil
		}
	}
	select {
	case failed := <-sent: // the reason lies on our side
		if failed != nil {
			return failed
		}
	default: // the command is done and wants no more
	}
	return err
}

// sourceReader remembers why reading failed, which io.Copy mixes with why writing failed.
type sourceReader struct {
	r   io.Reader
	err error
}

func (s *sourceReader) Read(p []byte) (int, error) {
	n, err := s.r.Read(p)
	if err != nil && err != io.EOF {
		s.err = err
	}
	return n, err
}

func (e *engine) resize(ctx context.Context, id string, s core.TermSize) {
	if s.Rows == 0 || s.Cols == 0 || s.Rows > 1000 || s.Cols > 1000 {
		return
	}
	q := url.Values{"h": {strconv.Itoa(int(s.Rows))}, "w": {strconv.Itoa(int(s.Cols))}}
	_ = e.call(ctx, http.MethodPost, "/exec/"+id+"/resize", q, nil, nil) // it may have ended just now
}

// hijack sends a request and keeps the connection, on which both sides then talk freely.
func (e *engine) hijack(ctx context.Context, path string, in any) (net.Conn, *bufio.Reader, error) {
	raw, err := json.Marshal(in)
	if err != nil {
		return nil, nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://engine/v"+e.api+path, bytes.NewReader(raw))
	if err != nil {
		return nil, nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Connection", "Upgrade")
	req.Header.Set("Upgrade", "tcp")
	conn, err := e.dial(ctx)
	if err != nil {
		return nil, nil, err
	}
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()
	_ = conn.SetDeadline(time.Now().Add(e.quick))
	src := bufio.NewReader(conn)
	err = req.Write(conn)
	var res *http.Response
	if err == nil {
		res, err = http.ReadResponse(src, req)
	}
	if err != nil {
		conn.Close()
		return nil, nil, err
	}
	if res.StatusCode != http.StatusSwitchingProtocols && res.StatusCode != http.StatusOK {
		defer conn.Close()
		why, _ := io.ReadAll(io.LimitReader(res.Body, maxErrorBody))
		var m struct{ Message string }
		if json.Unmarshal(why, &m) != nil || m.Message == "" {
			m.Message = strings.TrimSpace(string(why))
		}
		return nil, nil, &apiError{Status: res.StatusCode, Message: m.Message}
	}
	return conn, src, conn.SetDeadline(time.Time{})
}

// endScript ends every process that carries the mark: first politely, then for good.
const endScript = `for s in HUP TERM KILL; do n=0
for p in /proc/[0-9]*; do if tr '\0' '\n' < "$p/environ" 2>/dev/null | grep -qx "` + execMark + `=$1"; then kill -$s "${p#/proc/}" 2>/dev/null; n=1; fi; done
[ $n = 1 ] || exit 0; sleep 1; done`

// endExec ends a command that nobody listens to any more. An image without a shell keeps it until it ends by itself.
func (d *Docker) endExec(ctx context.Context, e *engine, container, mark string) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	var made struct{ ID string }
	err := e.call(ctx, http.MethodPost, "/containers/"+container+"/exec", nil, execRequest{Cmd: []string{"sh", "-c", endScript, "sh", mark}}, &made)
	if err == nil && containerID.MatchString(made.ID) {
		_ = e.call(ctx, http.MethodPost, "/exec/"+made.ID+"/start", nil, map[string]any{"Detach": true}, nil)
	}
}

var (
	_ core.Execer    = (*Docker)(nil)
	_ core.Sandboxer = (*Docker)(nil)
	_ core.Preparer  = (*Docker)(nil)
	_ core.Imager    = (*Docker)(nil)
)
