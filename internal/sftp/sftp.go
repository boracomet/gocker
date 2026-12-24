// Package sftp speaks the file protocol of SSH, version 3, as every OpenSSH server does. It is the part of it that the
// file manager needs, on top of a channel that is open already.
package sftp

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"path"
	"strings"
	"sync"
	"time"

	"github.com/boracomet/gocker/internal/core"
)

const (
	pInit     = 1
	pVersion  = 2
	pOpen     = 3
	pClose    = 4
	pRead     = 5
	pWrite    = 6
	pLstat    = 7
	pSetstat  = 9
	pOpendir  = 11
	pReaddir  = 12
	pRemove   = 13
	pMkdir    = 14
	pRmdir    = 15
	pRealpath = 16
	pStat     = 17
	pRename   = 18
	pReadlink = 19
	pSymlink  = 20
	pStatus   = 101
	pHandle   = 102
	pData     = 103
	pName     = 104
	pAttrs    = 105
	pExtended = 200

	aSize  = 1
	aOwner = 2
	aMode  = 4
	aTime  = 8
	aMore  = 1 << 31

	oRead  = 1
	oWrite = 2
	oNew   = 8 | 32 // create, and fail when it exists

	chunk     = 32 << 10 // what every server takes at once
	window    = 64       // requests on their way, so that a long distance does not slow a transfer down
	maxPacket = 1 << 20
	helloTime = 15 * time.Second

	extRename = "posix-rename@openssh.com"
	extCopy   = "copy-data"
)

// Error is a refusal of the server.
type Error struct {
	Code uint32
	Text string
}

func (e *Error) Error() string { return fmt.Sprintf("sftp: %s (%d)", e.Text, e.Code) }

func (e *Error) Is(target error) bool {
	return e.Code == 2 && target == fs.ErrNotExist || e.Code == 3 && target == fs.ErrPermission || e.Code == 1 && target == io.EOF
}

var (
	errAnswer = errors.New("sftp: the server answered something else than expected")
	errEnded  = errors.New("sftp: the connection ended")
)

// Client implements core.Disk. Many may use it at the same time.
type Client struct {
	out io.WriteCloser
	end func()

	writing sync.Mutex

	mu      sync.Mutex
	next    uint32
	waiting map[uint32]chan answer
	err     error // why it ended

	over chan struct{}
	ext  map[string]bool
}

type answer struct {
	kind byte
	body buffer
}

// New begins the conversation. end is called when it is over, whoever ended it.
func New(ctx context.Context, in io.Reader, out io.WriteCloser, end func()) (*Client, error) {
	c := &Client{out: out, end: end, waiting: map[uint32]chan answer{}, over: make(chan struct{}), ext: map[string]bool{}}
	ctx, done := context.WithTimeout(ctx, helloTime)
	defer done()
	stop := context.AfterFunc(ctx, func() { c.fail(ctx.Err()) })
	defer stop()
	err := c.send(pInit, binary.BigEndian.AppendUint32(nil, 3))
	if err == nil {
		var kind byte
		var b buffer
		if kind, b, err = packet(in); err == nil && kind != pVersion {
			err = errAnswer
		}
		if err == nil {
			b.number()
			for len(b.b) > 0 && !b.bad {
				name := b.text()
				_ = b.text()
				c.ext[name] = true
			}
		}
	}
	if err != nil {
		if ctx.Err() != nil {
			err = ctx.Err()
		}
		c.fail(err)
		return nil, err
	}
	go c.read(in)
	return c, nil
}

// Over is closed when the connection ended.
func (c *Client) Over() <-chan struct{} { return c.over }

func (c *Client) Close() error { c.fail(errEnded); return nil }

func (c *Client) fail(err error) {
	c.mu.Lock()
	first := c.err == nil
	if first {
		c.err = err
		close(c.over)
	}
	c.mu.Unlock()
	if first {
		_ = c.out.Close()
		if c.end != nil {
			c.end()
		}
	}
}

func packet(in io.Reader) (byte, buffer, error) {
	var head [5]byte
	if _, err := io.ReadFull(in, head[:]); err != nil {
		return 0, buffer{}, err
	}
	n := binary.BigEndian.Uint32(head[:])
	if n < 1 || n > maxPacket {
		return 0, buffer{}, errAnswer // as when a login script prints something first
	}
	b := make([]byte, n-1)
	_, err := io.ReadFull(in, b)
	return head[4], buffer{b: b}, err
}

func (c *Client) read(in io.Reader) {
	for {
		kind, b, err := packet(in)
		if err != nil {
			c.fail(fmt.Errorf("%w: %w", errEnded, err))
			return
		}
		id := b.number()
		c.mu.Lock()
		ch := c.waiting[id]
		delete(c.waiting, id)
		c.mu.Unlock()
		if ch != nil {
			ch <- answer{kind, b} // it has room for this one
		}
	}
}

func (c *Client) send(kind byte, body []byte) error {
	raw := make([]byte, 5, 5+len(body))
	binary.BigEndian.PutUint32(raw, uint32(len(body)+1))
	raw[4] = kind
	raw = append(raw, body...)
	c.writing.Lock()
	defer c.writing.Unlock()
	_, err := c.out.Write(raw)
	return err
}

// ask sends a request. Its answer comes through the channel.
func (c *Client) ask(kind byte, parts ...any) (chan answer, error) {
	ch := make(chan answer, 1)
	c.mu.Lock()
	if c.err != nil {
		defer c.mu.Unlock()
		return nil, c.err
	}
	c.next++
	id := c.next
	c.waiting[id] = ch
	c.mu.Unlock()
	body := binary.BigEndian.AppendUint32(nil, id)
	for _, p := range parts {
		switch v := p.(type) {
		case uint32:
			body = binary.BigEndian.AppendUint32(body, v)
		case uint64:
			body = binary.BigEndian.AppendUint64(body, v)
		case string:
			body = append(binary.BigEndian.AppendUint32(body, uint32(len(v))), v...)
		case []byte:
			body = append(binary.BigEndian.AppendUint32(body, uint32(len(v))), v...)
		}
	}
	if err := c.send(kind, body); err != nil {
		c.fail(fmt.Errorf("%w: %w", errEnded, err))
		return nil, err
	}
	return ch, nil
}

// wait returns the answer. A refusal is an error, and so is an answer of another kind than want.
func (c *Client) wait(ctx context.Context, ch chan answer, want byte) (buffer, error) {
	var a answer
	select {
	case a = <-ch:
	case <-ctx.Done():
		return buffer{}, context.Cause(ctx)
	case <-c.over:
		select {
		case a = <-ch:
		default:
			c.mu.Lock()
			defer c.mu.Unlock()
			return buffer{}, c.err
		}
	}
	if a.kind == pStatus {
		code, text := a.body.number(), a.body.text()
		if code != 0 {
			return buffer{}, &Error{code, text}
		}
	}
	if a.kind != want || a.body.bad {
		return buffer{}, errAnswer
	}
	return a.body, nil
}

func (c *Client) call(ctx context.Context, want, kind byte, parts ...any) (buffer, error) {
	ch, err := c.ask(kind, parts...)
	if err != nil {
		return buffer{}, err
	}
	return c.wait(ctx, ch, want)
}

// buffer takes an answer apart. bad tells that it was too short.
type buffer struct {
	b   []byte
	bad bool
}

func (b *buffer) take(n uint32) []byte {
	if b.bad || uint64(n) > uint64(len(b.b)) {
		b.bad, b.b = true, nil
		return nil
	}
	out := b.b[:n]
	b.b = b.b[n:]
	return out
}

func (b *buffer) number() uint32 {
	if v := b.take(4); v != nil {
		return binary.BigEndian.Uint32(v)
	}
	return 0
}

func (b *buffer) long() uint64 {
	if v := b.take(8); v != nil {
		return binary.BigEndian.Uint64(v)
	}
	return 0
}

func (b *buffer) text() string { return string(b.take(b.number())) }

// file reads the attributes of an entry.
func (b *buffer) file(name string) core.File {
	f := core.File{Name: name, Kind: core.FileOther}
	flags := b.number()
	if flags&aSize != 0 {
		f.Size = int64(b.long())
	}
	if flags&aOwner != 0 {
		b.long()
	}
	if flags&aMode != 0 {
		mode := b.number()
		f.Mode = fs.FileMode(mode & 0o777)
		switch mode & 0o170000 {
		case 0o040000:
			f.Kind = core.FileFolder
		case 0o100000:
			f.Kind = core.FileFile
		case 0o120000:
			f.Kind = core.FileLink
		}
	}
	if flags&aTime != 0 {
		b.number()
		f.ChangedAt = int64(b.number()) * 1000
	}
	if flags&aMore != 0 {
		for range b.number() {
			if b.bad {
				break
			}
			_, _ = b.text(), b.text()
		}
	}
	return f
}

// name reads the answer to a question for one path.
func (c *Client) name(ctx context.Context, kind byte, p string) (string, error) {
	b, err := c.call(ctx, pName, kind, p)
	if err != nil {
		return "", err
	}
	n, name := b.number(), b.text()
	if n != 1 || b.bad {
		return "", errAnswer
	}
	return name, nil
}

func (c *Client) Home(ctx context.Context) (string, error) { return c.name(ctx, pRealpath, ".") }

func (c *Client) Real(ctx context.Context, p string) (string, error) {
	if _, err := c.Look(ctx, p, true); err != nil { // not every server minds when there is nothing
		return "", err
	}
	return c.name(ctx, pRealpath, p)
}

func (c *Client) ReadLink(ctx context.Context, p string) (string, error) {
	return c.name(ctx, pReadlink, p)
}

func (c *Client) Look(ctx context.Context, p string, follow bool) (core.File, error) {
	kind := byte(pLstat)
	if follow {
		kind = pStat
	}
	b, err := c.call(ctx, pAttrs, kind, p)
	if err != nil {
		return core.File{}, err
	}
	f := b.file(path.Base(p))
	if b.bad {
		return f, errAnswer
	}
	return f, nil
}

func (c *Client) List(ctx context.Context, dir string, limit int) (list []core.File, more bool, err error) {
	b, err := c.call(ctx, pHandle, pOpendir, dir)
	if err != nil {
		return nil, false, err
	}
	h := b.text()
	defer c.release(h)
	list = []core.File{}
	for {
		b, err := c.call(ctx, pName, pReaddir, h)
		if errors.Is(err, io.EOF) {
			return list, false, nil
		} else if err != nil {
			return nil, false, err
		}
		for range b.number() {
			name := b.text()
			_ = b.text() // as "ls -l" would show it
			f := b.file(name)
			switch {
			case b.bad:
				return nil, false, errAnswer
			case name == "." || name == "..":
				continue
			case name == "" || strings.ContainsAny(name, "/\x00"):
				return nil, false, errAnswer // a name that leads elsewhere: whoever copies the folder would write there
			case len(list) == limit:
				return list, true, nil
			}
			list = append(list, f)
		}
	}
}

// release gives a handle back, also when the one who asked has gone.
func (c *Client) release(h string) {
	if ch, err := c.ask(pClose, h); err == nil {
		go func() {
			select {
			case <-ch:
			case <-c.over:
			}
		}()
	}
}

func (c *Client) do(ctx context.Context, kind byte, parts ...any) error {
	_, err := c.call(ctx, pStatus, kind, parts...)
	return err
}

func (c *Client) Mkdir(ctx context.Context, p string) error {
	err := c.do(ctx, pMkdir, p, uint32(aMode), uint32(0o700))
	return c.exists(ctx, err, p)
}

// exists finds out whether a failure without a reason is that something of the name was there.
func (c *Client) exists(ctx context.Context, err error, p string) error {
	var e *Error
	if errors.As(err, &e) && e.Code == 4 {
		if _, look := c.Look(ctx, p, false); look == nil {
			return fmt.Errorf("%w: %w", fs.ErrExist, err)
		}
	}
	return err
}

func (c *Client) Rename(ctx context.Context, from, to string, replace bool) error {
	if !replace { // the server refuses it by itself, but some do so only for files
		if _, err := c.Look(ctx, to, false); err == nil {
			return fs.ErrExist
		} else if !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		return c.exists(ctx, c.do(ctx, pRename, from, to), to)
	}
	if c.ext[extRename] {
		return c.do(ctx, pExtended, extRename, from, to)
	}
	if err := c.do(ctx, pRemove, to); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return c.do(ctx, pRename, from, to)
}

func (c *Client) Remove(ctx context.Context, p string) error {
	f, err := c.Look(ctx, p, false)
	if err != nil {
		return err
	}
	if f.Kind == core.FileFolder {
		return c.do(ctx, pRmdir, p)
	}
	return c.do(ctx, pRemove, p)
}

// Link names the target first, as OpenSSH reads it: the draft of the protocol says it the other way round.
func (c *Client) Link(ctx context.Context, to, p string) error { return c.do(ctx, pSymlink, to, p) }

func (c *Client) Dress(ctx context.Context, p string, mode fs.FileMode, changedAt int64) error {
	if changedAt <= 0 {
		return c.do(ctx, pSetstat, p, uint32(aMode), uint32(mode.Perm()))
	}
	at := uint32(changedAt / 1000)
	return c.do(ctx, pSetstat, p, uint32(aMode|aTime), uint32(mode.Perm()), at, at)
}

func (c *Client) Open(ctx context.Context, p string) (io.ReadCloser, error) {
	b, err := c.call(ctx, pHandle, pOpen, p, uint32(oRead), uint32(0))
	if err != nil {
		return nil, err
	}
	return &reader{c: c, ctx: ctx, h: b.text(), size: 1}, nil
}

func (c *Client) Create(ctx context.Context, p string) (io.WriteCloser, error) {
	b, err := c.call(ctx, pHandle, pOpen, p, uint32(oWrite|oNew), uint32(aMode), uint32(0o600))
	if err != nil {
		return nil, c.exists(ctx, err, p)
	}
	return &writer{c: c, ctx: ctx, h: b.text()}, nil
}

// reader asks for the next pieces before the first has arrived.
type reader struct {
	c    *Client
	ctx  context.Context
	h    string
	at   uint64 // of the next request
	size int    // how many requests may be on their way: few at first, most files are small
	sent []piece
	have []byte
	err  error
	shut bool
}

type piece struct {
	at uint64
	n  uint32
	ch chan answer
}

func (r *reader) ask(at uint64, n uint32) (piece, error) {
	ch, err := r.c.ask(pRead, r.h, at, n)
	return piece{at, n, ch}, err
}

func (r *reader) Read(p []byte) (int, error) {
	for len(r.have) == 0 {
		if r.err != nil {
			return 0, r.err
		}
		r.err = r.fetch()
	}
	n := copy(p, r.have)
	r.have = r.have[n:]
	return n, nil
}

func (r *reader) fetch() error {
	for len(r.sent) < r.size {
		one, err := r.ask(r.at, chunk)
		if err != nil {
			return err
		}
		r.sent, r.at = append(r.sent, one), r.at+chunk
	}
	one := r.sent[0]
	r.sent = r.sent[1:]
	b, err := r.c.wait(r.ctx, one.ch, pData)
	if errors.Is(err, io.EOF) {
		return io.EOF
	} else if err != nil {
		return err
	}
	data := b.take(b.number())
	if b.bad || len(data) == 0 || uint32(len(data)) > one.n {
		return errAnswer
	}
	if got := uint32(len(data)); got < one.n { // the end, or a server that gives less than it was asked for
		rest, err := r.ask(one.at+uint64(got), one.n-got)
		if err != nil {
			return err
		}
		r.sent = append([]piece{rest}, r.sent...)
	} else {
		r.size = min(2*r.size, window)
	}
	r.have = data
	return nil
}

func (r *reader) Close() error {
	if !r.shut {
		r.shut = true
		r.c.release(r.h)
	}
	return nil
}

// writer sends pieces without waiting for each. Whether all of them arrived is known when Close returns.
type writer struct {
	c    *Client
	ctx  context.Context
	h    string
	at   uint64
	sent []chan answer
	err  error
	shut bool
}

func (w *writer) settle(left int) {
	for len(w.sent) > left && w.err == nil {
		_, w.err = w.c.wait(w.ctx, w.sent[0], pStatus)
		w.sent = w.sent[1:]
	}
}

func (w *writer) Write(p []byte) (int, error) {
	done := 0
	for len(p) > 0 {
		if w.settle(window - 1); w.err != nil {
			return done, w.err
		}
		n := min(len(p), chunk)
		ch, err := w.c.ask(pWrite, w.h, w.at, p[:n])
		if err != nil {
			w.err = err
			return done, err
		}
		w.sent, w.at, done, p = append(w.sent, ch), w.at+uint64(n), done+n, p[n:]
	}
	return done, nil
}

func (w *writer) Close() error {
	if w.shut {
		return w.err
	}
	w.shut = true
	w.settle(0)
	if w.err != nil {
		w.c.release(w.h)
		return w.err
	}
	w.err = w.c.do(w.ctx, pClose, w.h) // some disks only tell now that they are full
	return w.err
}

// CopyFrom lets the server copy a file itself, so that the bytes do not travel to the panel and back. ok is false when
// it cannot, or when the file is on another machine; nothing has happened then.
func (w *writer) CopyFrom(from io.Reader, size int64, step func(int64)) (ok bool, err error) {
	r, mine := from.(*reader)
	if !mine || r.c != w.c || !w.c.ext[extCopy] || w.at != 0 || r.at != 0 {
		return false, nil
	}
	const part = 64 << 20 // the server does nothing else meanwhile
	for size > 0 {
		n := min(size, part)
		if w.err = w.c.do(w.ctx, pExtended, extCopy, r.h, w.at, uint64(n), w.h, w.at); w.err != nil {
			return true, w.err
		}
		w.at, size = w.at+uint64(n), size-n
		step(n)
	}
	return true, nil
}
