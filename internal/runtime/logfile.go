package runtime

import (
	"bytes"
	"context"
	"io"
	"os"
	"sync"
	"time"
)

const maxLogFile = 10 << 20 // per file; two are kept

// logFile is an app's output on disk: the current file and the one before it. Readers find their place by the number
// of bytes ever written, so following continues when the files are switched. A file is only open while it is used,
// because Windows cannot rename a file somebody has open.
type logFile struct {
	path string
	max  int64

	mu      sync.Mutex
	f       *os.File
	start   int64 // position of the current file's first byte
	size    int64 // of the current file
	oldSize int64 // of the previous file
	closed  bool
	changed chan struct{} // closed and replaced whenever something happens
}

func newLogFile(path string, limit int64) (*logFile, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, err
	}
	return &logFile{path: path, max: limit, f: f, changed: make(chan struct{})}, nil
}

func (l *logFile) wake() {
	close(l.changed)
	l.changed = make(chan struct{})
}

// Write appends whole lines. A full disk must not stop the app, so errors are swallowed.
func (l *logFile) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed {
		return len(p), nil
	}
	if l.size > 0 && l.size+int64(len(p)) > l.max {
		l.rotate()
	}
	if l.f == nil { // the disk was full when the files were switched
		l.open()
	}
	if l.f != nil {
		n, _ := l.f.Write(p)
		l.size += int64(n)
	}
	l.wake()
	return len(p), nil
}

func (l *logFile) rotate() {
	if l.f != nil {
		l.f.Close()
	}
	oldSize := l.size
	if os.Rename(l.path, l.path+".1") != nil {
		oldSize = 0
	}
	l.start += l.size
	l.size, l.oldSize = 0, oldSize
	l.open()
}

func (l *logFile) open() {
	f, err := os.OpenFile(l.path, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if l.f = f; err != nil {
		l.f = nil
	}
}

func (l *logFile) oldest() int64 { return l.start - l.oldSize }
func (l *logFile) end() int64    { return l.start + l.size }

// readAt fills p from a position. It returns fewer bytes at the end of a file and none at the end of the log.
func (l *logFile) readAt(p []byte, pos int64) (int, error) {
	name, offset, left := l.path, pos-l.start, l.end()-pos
	if pos < l.start {
		name, offset, left = l.path+".1", pos-l.oldest(), l.start-pos
	}
	if left <= 0 {
		return 0, nil
	}
	f, err := os.Open(name)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	n, err := f.ReadAt(p[:min(int64(len(p)), left)], offset)
	if n > 0 {
		err = nil
	}
	return n, err
}

// tail returns the position where the last n lines start.
func (l *logFile) tail(n int) (int64, error) {
	pos := l.end()
	buf := make([]byte, 32<<10)
	for first := true; pos > l.oldest(); first = false {
		from := max(l.oldest(), pos-int64(len(buf)))
		if pos > l.start { // stay inside one file per step
			from = max(from, l.start)
		}
		chunk := buf[:pos-from]
		if _, err := l.readAt(chunk, from); err != nil {
			return 0, err
		}
		if first && chunk[len(chunk)-1] == '\n' { // the end of the last line does not start another one
			chunk = chunk[:len(chunk)-1]
		}
		for i := bytes.LastIndexByte(chunk, '\n'); i >= 0; i = bytes.LastIndexByte(chunk[:i], '\n') {
			if n--; n == 0 {
				return from + int64(i) + 1, nil
			}
		}
		pos = from
	}
	return pos, nil
}

// close ends the log for writers and followers; the files stay.
func (l *logFile) close() {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed {
		return
	}
	l.closed = true
	if l.f != nil {
		l.f.Close()
	}
	l.wake()
}

// remove ends the log and deletes the files.
func (l *logFile) remove() {
	l.close()
	l.mu.Lock()
	defer l.mu.Unlock()
	os.Remove(l.path)
	os.Remove(l.path + ".1")
}

// stampForm is how every line of an app starts in the file. All stamps are equally long.
const stampForm = "2006-01-02T15:04:05.000000Z "

// stamper writes lines with their time.
type stamper struct{ l *logFile }

func (s stamper) Write(p []byte) (int, error) {
	_, _ = s.l.Write(append(time.Now().UTC().AppendFormat(make([]byte, 0, len(stampForm)+len(p)), stampForm), p...))
	return len(p), nil
}

// reader streams the last lines and, with follow, everything that comes until ctx ends. cut takes the first bytes of
// every line away.
func (l *logFile) reader(ctx context.Context, lines int, follow bool, cut int) (io.ReadCloser, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	pos, err := l.end(), error(nil)
	if lines > 0 {
		pos, err = l.tail(lines)
	}
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(ctx)
	return &logReader{l: l, ctx: ctx, cancel: cancel, pos: pos, stop: l.end(), follow: follow, cut: cut, left: cut}, nil
}

type logReader struct {
	l      *logFile
	ctx    context.Context
	cancel context.CancelFunc
	pos    int64
	stop   int64 // where a reader that does not follow ends
	follow bool
	cut    int
	left   int // of the bytes to take away from this line
}

// trim takes the start of every line away.
func (r *logReader) trim(p []byte) int {
	if r.cut == 0 {
		return len(p)
	}
	n := 0
	for _, b := range p {
		if r.left > 0 && b != '\n' {
			r.left--
			continue
		}
		if b == '\n' {
			r.left = r.cut
		}
		p[n] = b
		n++
	}
	return n
}

func (r *logReader) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	room := p
	for {
		if r.ctx.Err() != nil {
			return 0, io.EOF
		}
		p = room
		r.l.mu.Lock()
		if r.l.closed {
			r.l.mu.Unlock()
			return 0, io.EOF
		}
		if oldest := r.l.oldest(); r.pos < oldest { // a slow reader loses what was deleted
			r.pos, r.left = oldest, r.cut
		}
		if !r.follow {
			p = p[:min(int64(len(p)), max(0, r.stop-r.pos))]
		}
		n, err := 0, error(nil)
		if len(p) > 0 {
			n, err = r.l.readAt(p, r.pos)
		}
		r.pos += int64(n)
		changed := r.l.changed
		r.l.mu.Unlock()
		if kept := r.trim(p[:n]); kept > 0 || err != nil {
			return kept, err
		}
		if n > 0 {
			continue
		}
		if !r.follow {
			return 0, io.EOF
		}
		select {
		case <-r.ctx.Done():
		case <-changed:
		}
	}
}

func (r *logReader) Close() error {
	r.cancel()
	return nil
}
