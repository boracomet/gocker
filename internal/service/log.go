package service

import (
	"errors"
	"os"
	"path/filepath"
	"runtime/debug"
	"sync"
)

// FreeBSDOutput takes what Gocker writes before its own log is open, and crashes.
const FreeBSDOutput = "/var/log/gocker.log"

// maxLog is the size at which a log file is put aside. Two are kept, so the log takes at most twice as much.
var maxLog int64 = 5 << 20

// Log is a log file that cannot fill the disk: when it is full it becomes <name>.old and a new one begins.
type Log struct {
	path string
	mu   sync.Mutex
	f    *os.File // nil after a failure; the next line tries again
	size int64
}

// LogFile is the log of a Gocker that nobody else keeps the output of.
func LogFile(dataDir string) string { return filepath.Join(dataDir, "logs", "gocker.log") }

// OpenLog opens or creates a log file and its folder. Crashes of the whole program are written there too.
func OpenLog(path string) (*Log, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	l := &Log{path: path}
	if err := l.open(); err != nil {
		return nil, err
	}
	return l, nil
}

func (l *Log) open() error {
	f, err := os.OpenFile(l.path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	st, err := f.Stat()
	if err != nil {
		return errors.Join(err, f.Close())
	}
	l.f, l.size = f, st.Size()
	_ = debug.SetCrashOutput(f, debug.CrashOptions{}) // the log works without it
	return nil
}

func (l *Log) close() error {
	if l.f == nil {
		return nil
	}
	_ = debug.SetCrashOutput(nil, debug.CrashOptions{}) // Windows does not rename a file that is open
	err := l.f.Close()
	l.f = nil
	return err
}

// Write adds one line.
func (l *Log) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.f != nil && l.size > 0 && l.size+int64(len(p)) > maxLog {
		_ = l.close()
		if err := os.Rename(l.path, l.path+".old"); err != nil {
			_ = os.Truncate(l.path, 0) // rather lose old lines than fill the disk
		}
	}
	if l.f == nil {
		if err := l.open(); err != nil {
			return 0, err
		}
	}
	n, err := l.f.Write(p)
	l.size += int64(n)
	return n, err
}

// Close closes the file.
func (l *Log) Close() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.close()
}

// Trim empties a file that somebody else writes, when it is larger than a log may be. Gocker calls it at every
// start, so crashing again and again does not fill the disk either.
func Trim(path string) {
	if st, err := os.Stat(path); err == nil && st.Size() > maxLog {
		_ = os.Truncate(path, 0)
	}
}

// KeepsOutput reports whether the system behind this name of the service library keeps what a service prints.
func KeepsOutput(platform string) bool { return platform != "windows-service" && platform != "freebsd" }

// WhereLog tells a person how to read Gocker's log: a command, or a file. It is "" where nobody knows.
func WhereLog(platform string, own bool, home, dataDir string) string {
	switch platform {
	case "linux-systemd":
		if own {
			return "journalctl --user -u gocker"
		}
		return "journalctl -u gocker"
	case "linux-procd":
		return "logread -e gocker"
	case "linux-openrc", "linux-rcs", "unix-systemv":
		return "/var/log/gocker.err"
	case "darwin-launchd":
		if own {
			return filepath.Join(home, "gocker.err.log")
		}
		return "/var/log/gocker.err.log"
	}
	if !KeepsOutput(platform) {
		return LogFile(dataDir)
	}
	return ""
}
