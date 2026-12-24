package servers

import (
	"context"
	"errors"
	"sync"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/sftp"
)

// disk is the conversation about the files of a server. There is one for everybody: a server allows only a few
// sessions over one connection, and terminals need them too.
type disk struct {
	mu sync.Mutex
	c  *sftp.Client
}

// Disk gives the files of a server, as the account of the panel sees them there.
func (s *Service) Disk(ctx context.Context, id string) (core.Disk, error) {
	v := s.get(id)
	if v == nil {
		return nil, errGone
	}
	return v.link.disk(ctx)
}

func (l *link) disk(ctx context.Context) (*sftp.Client, error) {
	l.files.mu.Lock() // whoever comes second waits for the first and uses what it made
	defer l.files.mu.Unlock()
	if c := l.files.c; c != nil {
		select {
		case <-c.Over():
		default:
			return c, nil
		}
	}
	l.files.c = nil
	conn, err := l.connect(ctx)
	if err != nil {
		return nil, err
	}
	failed := func(err error) error {
		if ctx.Err() != nil {
			return context.Cause(ctx)
		}
		return explain(err, l.name(), l.target())
	}
	se, err := conn.NewSession()
	if err != nil {
		return nil, failed(err)
	}
	in, err := se.StdoutPipe()
	if err != nil {
		_ = se.Close()
		return nil, err
	}
	out, err := se.StdinPipe()
	if err != nil {
		_ = se.Close()
		return nil, err
	}
	if err := se.RequestSubsystem("sftp"); err != nil {
		_ = se.Close()
		return nil, l.noFiles(err)
	}
	c, err := sftp.New(ctx, in, out, func() { _ = se.Close() })
	if err != nil {
		if ctx.Err() != nil {
			return nil, context.Cause(ctx)
		}
		return nil, l.noFiles(err)
	}
	l.files.c = c
	return c, nil
}

func (l *link) noFiles(err error) error {
	if l.isClosed() {
		return errors.Join(errGone, err)
	}
	return offline("server_no_files", core.Tf(
		"The SSH settings of the server %s do not offer its files. The line \"Subsystem sftp internal-sftp\" in /etc/ssh/sshd_config there switches that on.",
		"%s sunucusunun SSH ayarları dosyalara erişim sunmuyor. Orada /etc/ssh/sshd_config dosyasındaki \"Subsystem sftp internal-sftp\" satırı bunu açar.", l.name())).With(err)
}

func (l *link) isClosed() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.closed
}
