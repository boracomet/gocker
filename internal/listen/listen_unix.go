//go:build !windows

package listen

import (
	"net"
	"os"
	"strconv"
	"strings"
	"sync"

	"golang.org/x/sys/unix"
)

// variable names the open ports for the next program: "3=127.0.0.1:7878,4=:443".
const variable = "GOCKER_SOCKETS"

var (
	mu     sync.Mutex
	open   = map[string]*net.TCPListener{}
	handed = adopt(os.Getenv(variable))
	kept   = map[string]*os.File{}
)

func adopt(list string) map[string]*os.File {
	_ = os.Unsetenv(variable) // no program that we start may see it
	out := map[string]*os.File{}
	for part := range strings.SplitSeq(list, ",") {
		number, addr, ok := strings.Cut(part, "=")
		fd, err := strconv.Atoi(number)
		if !ok || err != nil || fd < 3 {
			continue
		}
		unix.CloseOnExec(fd)
		out[addr] = os.NewFile(uintptr(fd), addr)
	}
	return out
}

// TCP is net.Listen for an address that shall stay open while Gocker is replaced.
func TCP(addr string) (net.Listener, error) {
	mu.Lock()
	defer mu.Unlock()
	if f := handed[addr]; f != nil {
		delete(handed, addr)
		l, err := net.FileListener(f)
		_ = f.Close()
		if t, ok := l.(*net.TCPListener); ok && err == nil {
			open[addr] = t
			return t, nil
		}
	}
	l, err := net.Listen("tcp", addr)
	if t, ok := l.(*net.TCPListener); ok {
		open[addr] = t
	}
	return l, err
}

// Rest closes what an earlier program left open and this one does not use.
func Rest() {
	mu.Lock()
	defer mu.Unlock()
	for addr, f := range handed {
		_ = f.Close()
		delete(handed, addr)
	}
}

// Keep holds on to every open port, also after its server has stopped. Call it before the servers stop.
func Keep() {
	mu.Lock()
	defer mu.Unlock()
	for addr, l := range open {
		if f, err := l.File(); err == nil { // an error means that it was closed long ago
			kept[addr] = f
		}
	}
}

// Env is what the next program needs to take over the ports that were kept. Call it right before that starts.
func Env() []string {
	mu.Lock()
	defer mu.Unlock()
	var list []string
	for addr, f := range kept {
		c, err := f.SyscallConn() // f.Fd() would make the port block
		if err != nil {
			continue
		}
		_ = c.Control(func(fd uintptr) {
			if _, err := unix.FcntlInt(fd, unix.F_SETFD, 0); err == nil {
				list = append(list, strconv.Itoa(int(fd))+"="+addr)
			}
		})
	}
	if list == nil {
		return nil
	}
	return []string{variable + "=" + strings.Join(list, ",")}
}
