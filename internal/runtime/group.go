package runtime

import (
	"context"
	"io"
	"os"
	"os/exec"
	"slices"
	"sync"
	"time"
)

const (
	killWait  = 10 * time.Second // how long to wait for the system after a kill
	drainWait = 2 * time.Second  // for output of programs that left the group
	pollEvery = 20 * time.Millisecond
)

// child is a running program together with everything it started.
type child struct {
	cmd     *exec.Cmd
	group   *group
	exited  chan struct{} // closed when the program has ended and its children were killed
	started time.Time
	code    int // valid after exited
	err     error

	leader program
	home   func() string // the folder whose orphans belong to this child; nil for none

	mu     sync.Mutex
	until  time.Time // when it was asked to stop: how long everything may take
	strays []program // what left the group
}

// program is one running program. The start keeps it apart from a later one with the same number.
type program struct {
	pid   int
	start string
}

func (p program) alive() bool {
	now, err := systemStart(p.pid)
	return err == nil && now == p.start
}

func anyAlive(list []program) bool { return slices.ContainsFunc(list, program.alive) }

// endPrograms asks every program to stop and kills those that are still there after grace.
func endPrograms(list []program, grace time.Duration) {
	if grace > 0 {
		for _, p := range list {
			p.ask()
		}
	}
	for end := time.Now().Add(grace); time.Now().Before(end) && anyAlive(list); time.Sleep(pollEvery) {
	}
	for _, p := range list {
		p.kill()
	}
}

// startChild runs cmd as the head of its own group. Its output goes to out line by line, from one goroutine.
func startChild(cmd *exec.Cmd, out io.Writer, home func() string) (*child, error) {
	r, w, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	// Plain files instead of writers: then Wait returns when the program ends, even if a child keeps the output open.
	cmd.Stdout, cmd.Stderr = w, w
	g, err := startGroup(cmd)
	w.Close()
	if err != nil {
		r.Close()
		return nil, err
	}
	c := &child{cmd: cmd, group: g, exited: make(chan struct{}), started: time.Now(), home: home}
	c.leader.pid = g.leader()
	c.leader.start, _ = systemStart(g.leader()) // unknown is fine: then only its group is ended
	copied := make(chan struct{})
	go func() {
		defer close(copied)
		lines := toLines(out)
		_, _ = io.Copy(lines, r)
		_ = lines.Flush()
	}()
	go func() {
		defer close(c.exited)
		c.err = cmd.Wait()
		c.code = exitCode(cmd.ProcessState)
		c.endRest()
		t := time.AfterFunc(drainWait, func() { r.Close() })
		<-copied
		t.Stop()
		r.Close()
		g.close()
	}()
	return c, nil
}

// endRest makes sure that nothing stays behind. The first program is often a shell, which ends at once when it is
// asked to; what it started still has the promised time to save its work.
func (c *child) endRest() {
	c.mu.Lock()
	until, strays := c.until, c.strays
	c.mu.Unlock()
	for time.Now().Before(until) && (c.group.alive() || anyAlive(strays)) {
		time.Sleep(pollEvery)
	}
	c.group.kill()
	endPrograms(strays, 0)
}

// end asks everything to stop and kills it after grace.
func (c *child) end(grace time.Duration) {
	home := ""
	if c.home != nil {
		home = c.home()
	}
	strays := findStrays(c.leader, home) // now, because nobody can tell whose they were once their parents are gone
	until := time.Now().Add(grace)
	c.mu.Lock()
	c.until, c.strays = until, strays
	c.mu.Unlock()
	asked := grace > 0 && c.group.terminate()
	if grace > 0 {
		for _, p := range strays {
			p.ask()
		}
	}
	if !asked || !c.exits(grace) {
		c.group.kill()
		c.exits(killWait)
	}
	// Usually endRest has seen to the strays by now. When the first program ended by itself a moment ago, it did not know them.
	for time.Now().Before(until) && anyAlive(strays) {
		time.Sleep(pollEvery)
	}
	endPrograms(strays, 0)
}

// exits waits until the program has ended, or for so long.
func (c *child) exits(limit time.Duration) bool {
	t := time.NewTimer(limit)
	defer t.Stop()
	select {
	case <-c.exited:
		return true
	case <-t.C:
		return false
	}
}

// runToEnd runs cmd and waits for it. When ctx ends, the whole group is stopped.
func runToEnd(ctx context.Context, cmd *exec.Cmd, out io.Writer) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	c, err := startChild(cmd, out, nil)
	if err != nil {
		return err
	}
	return c.wait(ctx)
}

func (c *child) wait(ctx context.Context) error {
	select {
	case <-c.exited:
		return c.err
	case <-ctx.Done():
		c.end(5 * time.Second)
		return ctx.Err()
	}
}
