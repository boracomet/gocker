package runtime

import (
	"context"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	goruntime "runtime"
	"sync"
)

// bridge gives the docker command on this machine a way to an engine on another one: a socket in a private folder
// that only the account Gocker runs as can open. end closes it.
func bridge(ctx context.Context, dial func(context.Context) (net.Conn, error)) (host string, end func(), err error) {
	if goruntime.GOOS == "windows" {
		return "", nil, errors.New("the docker command on Windows cannot use such a socket")
	}
	dir, err := os.MkdirTemp("", "gkr") // short: the address of a socket may only have about 100 characters
	if err != nil {
		return "", nil, err
	}
	name := filepath.Join(dir, "s")
	l, err := net.Listen("unix", name)
	if err != nil {
		_ = os.RemoveAll(dir)
		return "", nil, err
	}
	ctx, cancel := context.WithCancel(ctx)
	var wg sync.WaitGroup
	wg.Go(func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			wg.Go(func() {
				defer c.Close()
				far, err := dial(ctx)
				if err != nil {
					return
				}
				Join(ctx, c, far)
			})
		}
	})
	return "unix://" + name, func() {
		cancel()
		_ = l.Close()
		wg.Wait()
		_ = os.RemoveAll(dir)
	}, nil
}

// Join connects two ends until both are done or ctx is over, and closes them. When one side has said everything, the
// other one may still answer.
func Join(ctx context.Context, a, b net.Conn) {
	defer a.Close()
	defer b.Close()
	stop := context.AfterFunc(ctx, func() { _ = a.Close(); _ = b.Close() })
	defer stop()
	var wg sync.WaitGroup
	one := func(to, from net.Conn) {
		_, err := io.Copy(to, from)
		if half, ok := to.(interface{ CloseWrite() error }); ok && err == nil {
			_ = half.CloseWrite()
			return
		}
		_ = to.Close()
		_ = from.Close()
	}
	wg.Go(func() { one(a, b) })
	wg.Go(func() { one(b, a) })
	wg.Wait()
}
