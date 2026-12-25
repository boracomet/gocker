package security

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/shirou/gopsutil/v4/disk"
	"github.com/shirou/gopsutil/v4/net"
	"github.com/shirou/gopsutil/v4/process"

	"github.com/boracomet/gocker/internal/core"
)

const (
	maxOutput = 256 << 10
	listLimit = 3 * time.Second
)

// listener is one TCP port that something waits on.
type listener struct {
	ip      string
	port    uint32
	process string // "" when we may not see it
}

// env is everything the checks know about the machine, so tests can describe any system.
type env struct {
	goos  string
	admin bool
	// run returns the output and exit code; err means the program could not run at all.
	run       func(ctx context.Context, name string, args ...string) (string, int, error)
	has       func(name string) bool
	read      func(path string) (string, error)
	glob      func(pattern string) []string
	stat      func(path string) (fs.FileInfo, error)
	listeners func(ctx context.Context) ([]listener, error)
	diskSpace func(ctx context.Context, path string) (free, total uint64, err error)
	getenv    func(string) string
	now       func() time.Time
	// private is what a firewall must let in for private access to the panel; ok is false when that is not known.
	private func(ctx context.Context) (p private, ok bool)
	// cloud tells whether a cloud company hands out keys inside this machine, keysKept that Gocker's firewall keeps
	// containers away from them.
	cloud    func(ctx context.Context) bool
	keysKept func() bool
	far      bool // it is another server
}

func hostEnv() *env {
	return &env{
		goos: runtime.GOOS, admin: isAdmin(), run: runCommand, read: readLimited, stat: os.Stat,
		has:    func(name string) bool { _, ok := findProgram(name, isAdmin()); return ok },
		glob:   func(p string) []string { m, _ := filepath.Glob(p); return m },
		getenv: os.Getenv, now: time.Now, listeners: listening, cloud: atCloud, keysKept: func() bool { return false },
		diskSpace: func(ctx context.Context, path string) (uint64, uint64, error) {
			u, err := disk.UsageWithContext(ctx, path)
			if err != nil {
				return 0, 0, err
			}
			return u.Free, u.Total, nil
		},
	}
}

// once returns a copy for one run that lists the open ports a single time; five checks ask for them.
func (e *env) once(ctx context.Context) *env {
	if e == nil {
		return nil
	}
	list := sync.OnceValues(func() ([]listener, error) {
		ctx, cancel := context.WithTimeout(ctx, listLimit) // shorter than a check, so the others can still answer
		defer cancel()
		return e.listeners(ctx)
	})
	c := *e
	c.listeners = func(context.Context) ([]listener, error) { return list() }
	return &c
}

// findProgram also looks where administration tools live, which a normal account's PATH often misses.
// An administrator skips programs that somebody else could have put there or changed: Homebrew, for one,
// makes /usr/local/bin a folder of a normal account.
func findProgram(name string, admin bool) (string, bool) {
	if runtime.GOOS == "windows" {
		p, err := exec.LookPath(name)
		return p, err == nil
	}
	tries := []string{name}
	if !filepath.IsAbs(name) {
		tries = nil
		for _, dir := range append(filepath.SplitList(os.Getenv("PATH")), "/usr/sbin", "/sbin", "/usr/local/sbin", "/usr/local/bin") {
			if filepath.IsAbs(dir) {
				tries = append(tries, filepath.Join(dir, name))
			}
		}
	}
	for _, p := range tries {
		if _, err := exec.LookPath(p); err == nil && (!admin || onlyRootWrites(p)) {
			return p, true
		}
	}
	return "", false
}

type capped struct{ b strings.Builder }

// Write keeps the first maxOutput bytes and swallows the rest so the program can finish.
func (c *capped) Write(p []byte) (int, error) {
	c.b.Write(p[:max(0, min(len(p), maxOutput-c.b.Len()))])
	return len(p), nil
}

func runCommand(ctx context.Context, name string, args ...string) (string, int, error) {
	path, ok := findProgram(name, isAdmin())
	if !ok {
		return "", -1, exec.ErrNotFound
	}
	c := exec.CommandContext(ctx, path, args...)
	// English output, so that it can be read.
	c.Env = append(core.Environ(), "LC_ALL=C", "LANG=C")
	c.WaitDelay = time.Second
	out := &capped{}
	c.Stdout, c.Stderr = out, out
	err := c.Run()
	var exit *exec.ExitError
	if errors.As(err, &exit) && ctx.Err() == nil {
		return out.b.String(), exit.ExitCode(), nil
	}
	if err != nil {
		return "", -1, err
	}
	return out.b.String(), 0, nil
}

func readLimited(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	// Only regular files: a pipe or device would block or never end.
	if i, err := f.Stat(); err != nil || !i.Mode().IsRegular() {
		return "", errors.Join(err, fs.ErrInvalid)
	}
	b, err := io.ReadAll(io.LimitReader(f, maxOutput))
	return string(b), err
}

func listening(ctx context.Context) ([]listener, error) {
	conns, err := net.ConnectionsWithContext(ctx, "tcp")
	if err != nil {
		return nil, err
	}
	names := map[int32]string{}
	out := []listener{}
	for _, c := range conns {
		if c.Status != "LISTEN" {
			continue
		}
		name, seen := names[c.Pid]
		if !seen && c.Pid > 0 {
			if p, err := process.NewProcessWithContext(ctx, c.Pid); err == nil {
				name, _ = p.NameWithContext(ctx)
			}
			names[c.Pid] = name
		}
		out = append(out, listener{ip: c.Laddr.IP, port: c.Laddr.Port, process: name})
	}
	return out, nil
}
