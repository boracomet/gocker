package runtime

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"sync"
	"time"

	"github.com/shirou/gopsutil/v4/process"

	"github.com/boracomet/gocker/internal/core"
)

// instance is one app the process driver looks after. While it is meant to run, one goroutine watches it
// and starts it again when it ends.
type instance struct {
	p               *Process
	id              string
	app, deployment string
	artifact, dir   string
	run, static     string // a shell command, or a folder to serve
	env             map[string]string
	volumes         []string // folders that must exist
	wantsPort       bool
	log             *logFile

	op      sync.Mutex // one begin, halt or retire at a time; guards the next three
	retired bool
	quit    chan time.Duration // carries the grace time; nil when nobody watches
	done    chan struct{}

	mu        sync.Mutex // guards what follows
	child     *child     // nil while nothing runs
	port      int
	startedAt int64
	exit      int
	restarts  int
	last      usage
}

func (in *instance) file(ext string) string {
	return filepath.Join(in.p.dir, "instances", in.id+ext)
}

func (in *instance) view() core.Instance {
	in.mu.Lock()
	defer in.mu.Unlock()
	out := core.Instance{ID: in.id, AppID: in.app, DeploymentID: in.deployment, Running: in.child != nil, ExitCode: in.exit, StartedAt: in.startedAt, Restarts: in.restarts}
	if in.port != 0 {
		out.Addr = net.JoinHostPort("127.0.0.1", strconv.Itoa(in.port))
	}
	return out
}

// begin starts the program and its watcher. An instance that runs already is left alone.
func (in *instance) begin() error {
	in.op.Lock()
	defer in.op.Unlock()
	if in.quit != nil {
		return nil
	}
	if in.retired {
		return core.ErrNotFound
	}
	c, err := in.launch()
	if err != nil {
		return err
	}
	in.quit, in.done = make(chan time.Duration, 1), make(chan struct{})
	go in.watch(c, in.quit, in.done)
	return nil
}

// halt ends the program and its watcher. It returns when both are gone.
func (in *instance) halt(grace time.Duration) {
	in.op.Lock()
	defer in.op.Unlock()
	if in.quit == nil {
		return
	}
	in.quit <- grace
	<-in.done
	in.quit = nil
}

func (in *instance) retire() {
	in.halt(0)
	in.op.Lock()
	in.retired = true
	in.op.Unlock()
	in.log.remove()
}

// launch starts the program once.
func (in *instance) launch() (*child, error) {
	in.mu.Lock()
	port := in.port
	in.mu.Unlock()
	env := make(map[string]string, len(in.env)+3)
	for k, v := range in.env {
		env[k] = v
	}
	for _, v := range in.volumes {
		if err := os.MkdirAll(v, 0o700); err != nil {
			return nil, err
		}
	}
	if in.wantsPort {
		var err error
		if port, err = freePort(port); err != nil { // the same as before when it is still free
			return nil, err
		}
		env["PORT"], env["HOST"] = strconv.Itoa(port), "127.0.0.1"
	}
	var cmd *exec.Cmd
	if in.run != "" {
		cmd = shellCommand(in.run)
	} else {
		cmd = exec.Command(in.p.exe, staticCommand, filepath.Join(in.dir, filepath.FromSlash(in.static)))
	}
	cmd.Dir, cmd.Env = in.dir, envList(env)
	c, err := startChild(cmd, stamper{in.log}, in.home)
	if err != nil {
		return nil, err
	}
	writeNote(in.file(".json"), c.leader, in.dir)
	in.mu.Lock()
	in.child, in.port, in.startedAt, in.last = c, port, c.started.UnixMilli(), usage{}
	in.mu.Unlock()
	return c, nil
}

// watch starts the program again whenever it ends, waiting longer each time it fails quickly.
func (in *instance) watch(c *child, quit <-chan time.Duration, done chan<- struct{}) {
	defer close(done)
	delay := in.p.minDelay
	for {
		select {
		case grace := <-quit:
			c.end(grace)
			in.ended(c)
			return
		case <-c.exited:
		}
		in.ended(c)
		in.sweep(0)
		if in.p.held() {
			in.sweep(<-quit)
			return
		}
		if time.Since(c.started) >= in.p.maxDelay { // it did work for a while
			delay = in.p.minDelay
		}
		fmt.Fprintf(stamper{in.log}, "[gocker] exit code %d, starting again in %s\n", c.code, delay)
		for {
			t := time.NewTimer(delay)
			select {
			case grace := <-quit:
				t.Stop()
				in.sweep(grace)
				return
			case <-t.C:
			}
			if in.p.held() {
				in.sweep(<-quit)
				return
			}
			in.sweep(0) // it would only be in the way, for example on the port
			delay = min(delay*2, in.p.maxDelay)
			in.mu.Lock()
			in.restarts++
			in.mu.Unlock()
			next, err := in.launch()
			if err == nil {
				c = next
				break
			}
			slog.Warn("process: could not start an app again", "instance", in.id, "err", err)
		}
	}
}

func (in *instance) ended(c *child) {
	in.mu.Lock()
	in.child = nil
	select {
	case <-c.exited:
		in.exit = c.code
	default: // the system did not let go of it in time
	}
	in.mu.Unlock()
	removeNote(in.file(".json"))
}

// home is the release folder. Two instances of one release share it, and then nobody can tell whose an orphan is.
func (in *instance) home() string {
	if in.p.uses(func(o *instance) bool { return o != in && o.dir == in.dir && o.view().Running }) {
		return ""
	}
	return in.dir
}

// sweep ends programs of this app that live on although the first one has ended, such as daemons.
func (in *instance) sweep(grace time.Duration) {
	endPrograms(findStrays(program{}, in.home()), grace)
}

// usage is one reading of the processor time of a group.
type usage struct {
	at      time.Time
	cpu     map[int32]float64 // seconds by program
	percent float64
	memory  uint64
}

// Stats adds up the program and everything it started. Network traffic cannot be told apart without containers.
func (p *Process) Stats(ctx context.Context, id string) (core.InstanceStats, error) {
	in, err := p.find(id)
	if err != nil {
		return core.InstanceStats{}, err
	}
	in.mu.Lock()
	c, last := in.child, in.last
	in.mu.Unlock()
	if c == nil {
		return core.InstanceStats{NoTraffic: true}, nil
	}
	if last.at.IsZero() || time.Since(last.at) > maxSample {
		last = measure(ctx, c.group.leader(), usage{})
		select {
		case <-ctx.Done():
			return core.InstanceStats{}, ctx.Err()
		case <-c.exited:
			return core.InstanceStats{NoTraffic: true}, nil
		case <-time.After(p.sampleGap):
		}
	}
	now := last
	if time.Since(last.at) >= min(minSample, p.sampleGap) {
		now = measure(ctx, c.group.leader(), last)
	}
	in.mu.Lock()
	if in.child == c {
		in.last = now
	}
	in.mu.Unlock()
	return core.InstanceStats{CPUPercent: now.percent, MemoryBytes: now.memory, NoTraffic: true}, nil
}

func measure(ctx context.Context, pid int, last usage) usage {
	u := usage{at: time.Now(), cpu: map[int32]float64{}}
	spent := 0.0
	for _, id := range groupPIDs(ctx, pid) {
		proc := &process.Process{Pid: id}
		t, err := proc.TimesWithContext(ctx)
		if err != nil {
			continue // it ended meanwhile
		}
		u.cpu[id] = t.User + t.System
		if d := u.cpu[id] - last.cpu[id]; d > 0 {
			spent += d
		}
		if m, err := proc.MemoryInfoWithContext(ctx); err == nil && m != nil {
			u.memory += m.RSS
		}
	}
	if gap := u.at.Sub(last.at).Seconds(); !last.at.IsZero() && gap > 0 {
		u.percent = spent / gap * 100
	}
	return u
}
