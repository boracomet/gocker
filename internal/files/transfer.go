package files

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"path"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/httpx"
)

const (
	atOnce  = 4  // transfers
	kept    = 30 // that are over, for the list
	partial = ".gocker-part-"
	silence = time.Minute // how long an upload may say nothing
)

// What happens with names that are there already.
const (
	ask     = ""
	replace = "replace" // the old one goes to the trash
	both    = "both"    // the new one gets a number
	skip    = "skip"
)

func goodChoice(how string) error {
	if !slices.Contains([]string{ask, replace, both, skip}, how) {
		return errChoice
	}
	return nil
}

var (
	errInside = core.Conflict("into_itself", core.T("A folder cannot go into itself.", "Bir klasör kendi içine konamaz."))
	errSame   = core.Conflict("same_place", core.T("It is in this folder already.", "Zaten bu klasörde."))
	errMany   = core.Conflict("too_many_transfers", core.T("Four transfers are running already. Wait for one to end.", "Zaten dört aktarım sürüyor. Birinin bitmesini bekleyin."))
	errChange = core.Conflict("changed_meanwhile", core.T("The file changed while it was being copied. Please try again.", "Dosya kopyalanırken değişti. Lütfen yeniden deneyin."))
	errEnded  = core.Conflict("rights_ended", core.T("It ended because the person who began it signed out or may no longer do this.", "Başlatan kişi çıkış yaptığı ya da artık yetkisi olmadığı için durduruldu."))
	errStop   = errors.New("canceled")
	errStays  = core.Conflict("original_stays", core.T(
		"Everything was copied, but the original could not be moved to the trash. It is still there.",
		"Her şey kopyalandı, ama asıl öğe çöpe taşınamadı. Hâlâ yerinde duruyor."))
)

// free finds a name that is not taken: "report (2).pdf".
func free(ctx context.Context, d core.Disk, dir, name string) (string, error) {
	ext := path.Ext(name)
	base := strings.TrimSuffix(name, ext)
	if base == "" {
		base, ext = name, ""
	}
	for i := 2; i < 1000; i++ {
		try := path.Join(dir, fmt.Sprintf("%s (%d)%s", base, i, ext))
		if _, err := d.Look(ctx, try, false); errors.Is(err, fs.ErrNotExist) {
			return try, nil
		} else if err != nil {
			return "", err
		}
	}
	return "", errExists
}

// settle gives what has arrived its name. ok is false when it was to be skipped.
func settle(ctx context.Context, d core.Disk, temp, to, how string) (at string, ok bool, err error) {
	for range 3 {
		if err = d.Rename(ctx, temp, to, false); !errors.Is(err, fs.ErrExist) {
			return to, err == nil, err
		}
		switch how {
		case skip:
			return to, false, nil
		case both:
			if to, err = free(ctx, d, path.Dir(to), path.Base(to)); err != nil {
				return to, false, err
			}
		case replace:
			if err := trash(ctx, d, to); err != nil {
				was, look := d.Look(ctx, to, false)
				now, look2 := d.Look(ctx, temp, false)
				if look != nil || look2 != nil || was.Kind != core.FileFile || now.Kind != core.FileFile || errors.Is(err, errClosed) || errors.Is(err, errKept) {
					return to, false, err
				}
				err = d.Rename(ctx, temp, to, true) // the trash is on another disk; replacing it was asked for
				return to, err == nil, err
			}
		default:
			return to, false, err
		}
	}
	return to, false, err
}

// clear takes away what is left of something that did not arrive. A machine that does not answer now gets it done when
// it is back.
func (s *Machines) clear(place, temp string) {
	err := s.cleared(place, temp)
	if err == nil {
		return
	}
	go func() {
		for range 120 { // an hour
			select {
			case <-s.base.Done():
				return
			case <-time.After(s.again):
			}
			if err = s.cleared(place, temp); err == nil {
				return
			}
		}
		slog.Warn("part of a transfer not removed", "server", place, "path", temp, "err", err)
	}()
}

// cleared does it once, on a connection of its own if need be.
func (s *Machines) cleared(place, temp string) error {
	ctx, done := context.WithTimeout(context.WithoutCancel(s.base), 20*time.Second)
	defer done()
	d, err := s.disk(ctx, place)
	if err != nil {
		return err
	}
	f, err := d.Look(ctx, temp, false)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil
	case err != nil:
		return err
	case f.Kind == core.FileFolder:
		return trash(ctx, d, temp)
	}
	return d.Remove(ctx, temp)
}

// patient reads a body of any length. httpx gives a request one minute for all of it; here every piece gets that long.
type patient struct {
	r  io.Reader
	rc *http.ResponseController
}

func (p *patient) Read(b []byte) (int, error) {
	_ = p.rc.SetReadDeadline(time.Now().Add(silence))
	n, err := p.r.Read(b)
	if err != nil && err != io.EOF {
		err = errBroken.With(err)
	}
	return n, err
}

// receive takes one file as the request's body. Its name may have folders in it, which are made when they are missing.
func (s *Machines) receive(c *gin.Context) {
	ctx, place, how := c.Request.Context(), c.Query("place"), c.Query("conflict")
	body := &patient{c.Request.Body, http.NewResponseController(c.Writer)}
	s.mu.Lock()
	s.uploads++
	s.mu.Unlock()
	defer func() { s.mu.Lock(); s.uploads--; s.mu.Unlock() }()
	at, ok, size, err := s.take(ctx, c, place, how, body)
	if err != nil {
		// A browser may only show our answer once it has sent everything, so the rest of a smaller file is still read.
		_ = body.rc.SetReadDeadline(time.Now().Add(10 * time.Second))
		_, _ = io.CopyN(io.Discard, c.Request.Body, 64<<20)
		httpx.Fail(c, told(err))
		return
	}
	_ = body.rc.SetReadDeadline(time.Time{})
	if ok {
		s.o.Audit.Record(ctx, httpx.User(c), "files.upload", "machine", place, map[string]any{"name": s.name(place), "path": at, "size": size})
	}
	httpx.OK(c, gin.H{"path": at, "skipped": !ok})
}

func (s *Machines) take(ctx context.Context, c *gin.Context, place, how string, body io.Reader) (at string, ok bool, size int64, err error) {
	dir, err := goodPath(c.Query("dir"))
	if err != nil {
		return "", false, 0, err
	}
	if err := goodChoice(how); err != nil {
		return "", false, 0, err
	}
	parts := strings.Split(c.Query("name"), "/")
	for _, n := range parts {
		if err := goodName(n); err != nil {
			return "", false, 0, err
		}
	}
	d, err := s.disk(ctx, place)
	if err != nil {
		return "", false, 0, err
	}
	for _, n := range parts[:len(parts)-1] {
		dir = path.Join(dir, n)
		if err := d.Mkdir(ctx, dir); err == nil {
			_ = d.Dress(ctx, dir, 0o755, 0)
		} else if !errors.Is(err, fs.ErrExist) {
			return "", false, 0, err
		}
	}
	to, mode := path.Join(dir, parts[len(parts)-1]), fs.FileMode(0o644)
	if f, err := d.Look(ctx, to, false); err == nil {
		switch {
		case how == ask:
			return to, false, 0, errExists // before the file travels for nothing
		case how == skip:
			_, _ = io.Copy(io.Discard, body)
			return to, false, 0, nil
		case how == replace && f.Kind == core.FileFile:
			mode = f.Mode
		}
	}
	temp := path.Join(dir, partial+core.NewSecret(6))
	w, err := d.Create(ctx, temp)
	if err != nil {
		return to, false, 0, err
	}
	arrived := false
	defer func() {
		if !arrived {
			s.clear(place, temp)
		}
	}()
	size, err = io.CopyBuffer(struct{ io.Writer }{w}, body, make([]byte, 256<<10))
	if e := w.Close(); err == nil {
		err = e
	}
	if err == nil && c.Request.ContentLength >= 0 && size != c.Request.ContentLength {
		err = errBroken
	}
	if err == nil && !httpx.Still(c) { // a big file takes a while
		err = core.ErrForbidden
	}
	if err != nil {
		return to, false, size, err
	}
	_ = d.Dress(ctx, temp, mode, 0)
	to, arrived, err = settle(ctx, d, temp, to, how)
	return to, arrived, size, err
}

// job is a transfer.
type job struct {
	id          string
	from, to    string // machines
	paths       []string
	dir         string
	move        bool
	how         string
	who         *core.Principal
	begun, over atomic.Int64
	files, size atomic.Int64 // in all
	fileN, sent atomic.Int64 // so far
	left        atomic.Int64 // what no copy can be made of, such as devices
	skipped     atomic.Int64
	stop        context.CancelCauseFunc

	state string // "running", "done", "failed" or "canceled"; with err under the lock of Machines
	err   core.Text
}

// running is called with the lock held.
func (s *Machines) running() (n int) {
	for _, j := range s.jobs {
		if j.state == "running" {
			n++
		}
	}
	return n
}

func (s *Machines) transfers(c *gin.Context) {
	s.mu.Lock()
	defer s.mu.Unlock()
	items := []gin.H{}
	for _, j := range slices.Backward(s.jobs) {
		names := []string{}
		for _, p := range j.paths[:min(3, len(j.paths))] {
			names = append(names, path.Base(p))
		}
		items = append(items, gin.H{
			"id": j.id, "from": j.from, "to": j.to, "names": names, "count": len(j.paths), "dir": j.dir, "move": j.move, "state": j.state, "error": j.err,
			"files": j.files.Load(), "filesDone": j.fileN.Load(), "bytes": j.size.Load(), "bytesDone": j.sent.Load(), "left": j.left.Load(), "skipped": j.skipped.Load(),
			"startedAt": j.begun.Load(), "finishedAt": j.over.Load(),
		})
	}
	httpx.OK(c, gin.H{"items": items})
}

func (s *Machines) cancel(c *gin.Context) {
	s.mu.Lock()
	i := slices.IndexFunc(s.jobs, func(j *job) bool { return j.id == c.Param("id") })
	if i >= 0 {
		if j := s.jobs[i]; j.state == "running" {
			j.stop(errStop)
		} else {
			s.jobs = slices.Delete(s.jobs, i, i+1)
		}
	}
	s.mu.Unlock()
	if i < 0 {
		httpx.Fail(c, core.ErrNotFound)
		return
	}
	httpx.OK(c, nil)
}

// transfer begins to copy or move entries to a folder, on the same machine or another. When names are taken and nobody
// has said yet what to do with them, it only answers which.
func (s *Machines) transfer(c *gin.Context) {
	var in struct {
		From     string   `json:"from"`
		Paths    []string `json:"paths"`
		To       string   `json:"to"`
		Dir      string   `json:"dir"`
		Move     bool     `json:"move"`
		Conflict string   `json:"conflict"`
	}
	if !httpx.Bind(c, &in) {
		return
	}
	ctx := c.Request.Context()
	taken, err := func() ([]string, error) {
		if err := goodChoice(in.Conflict); err != nil {
			return nil, err
		}
		from, err := s.disk(ctx, in.From)
		if err != nil {
			return nil, err
		}
		to, err := s.disk(ctx, in.To)
		if err != nil {
			return nil, err
		}
		if in.Dir, err = goodPath(in.Dir); err != nil {
			return nil, err
		}
		if f, err := to.Look(ctx, in.Dir, true); err != nil {
			return nil, err
		} else if f.Kind != core.FileFolder {
			return nil, errNoFolder
		}
		dir, err := to.Real(ctx, in.Dir)
		if err != nil {
			return nil, err
		}
		if len(in.Paths) == 0 {
			return nil, errPath
		}
		taken := []string{}
		for i, p := range in.Paths {
			if p, err = goodPath(p); err != nil {
				return nil, err
			}
			in.Paths[i] = p
			if err := goodBase(p); err != nil {
				return nil, err
			}
			f, err := from.Look(ctx, p, false)
			if err != nil {
				return nil, err
			}
			real, err := realParent(ctx, from, p)
			if err != nil {
				return nil, err
			}
			if in.From == in.To {
				if f.Kind == core.FileFolder && inside(dir, real) {
					return nil, errInside
				}
				if path.Dir(real) == dir && (in.Move || in.Conflict == replace) {
					return nil, errSame
				}
			}
			if in.Move {
				if err := needed(ctx, from, p); err != nil {
					return nil, err
				}
			}
			if _, err := to.Look(ctx, path.Join(in.Dir, path.Base(p)), false); err == nil {
				taken = append(taken, path.Base(p))
			} else if !errors.Is(err, fs.ErrNotExist) {
				return nil, err
			}
		}
		return taken, nil
	}()
	if err != nil {
		httpx.Fail(c, told(err))
		return
	}
	if len(taken) > 0 && in.Conflict == ask {
		httpx.OK(c, gin.H{"taken": taken})
		return
	}
	j := &job{id: core.NewID("mov"), from: in.From, to: in.To, paths: in.Paths, dir: in.Dir, move: in.Move, how: in.Conflict, who: httpx.User(c), state: "running"}
	j.begun.Store(core.Now())
	work, stop := context.WithCancelCause(s.base)
	j.stop = stop
	s.mu.Lock()
	if s.running() >= atOnce {
		s.mu.Unlock()
		stop(nil)
		httpx.Fail(c, errMany)
		return
	}
	for len(s.jobs) >= kept+atOnce {
		i := slices.IndexFunc(s.jobs, func(j *job) bool { return j.state != "running" })
		s.jobs = slices.Delete(s.jobs, i, i+1)
	}
	s.jobs = append(s.jobs, j)
	s.mu.Unlock()
	action := "files.copy"
	if j.move {
		action = "files.move"
	}
	s.o.Audit.Record(ctx, j.who, action, "machine", j.to, map[string]any{"name": s.name(j.to), "from": s.name(j.from), "path": j.paths[0], "count": len(j.paths), "to": j.dir})
	go s.run(work, j)
	httpx.OK(c, gin.H{"id": j.id})
}

// goodBase refuses the top of a machine: it has no name it could get elsewhere.
func goodBase(p string) error {
	if p == "/" || drive.MatchString(p+"/") && strings.Count(p, "/") == 1 {
		return errKept
	}
	return nil
}

func (s *Machines) run(ctx context.Context, j *job) {
	defer j.stop(nil)
	go func() { // whoever may no longer do this does not go on through a transfer that they began before
		tick := time.NewTicker(s.look)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
				if s.o.Still != nil && !s.o.Still(ctx, j.who) && ctx.Err() == nil {
					j.stop(errEnded)
				}
			}
		}
	}()
	err := s.carry(ctx, j)
	state, text := "done", core.Text{}
	if err != nil {
		if ctx.Err() != nil {
			err = context.Cause(ctx)
		}
		state = "failed"
		if errors.Is(err, errStop) || errors.Is(err, context.Canceled) {
			state = "canceled"
		} else {
			text = tell(err)
			slog.Warn("transfer of files failed", "id", j.id, "from", j.from, "to", j.to, "err", err)
		}
	}
	j.over.Store(core.Now())
	s.mu.Lock()
	j.state, j.err = state, text
	s.mu.Unlock()
}

// spot says with which entry something went wrong.
type spot struct {
	path string
	err  error
}

func (e *spot) Error() string { return e.path + ": " + e.err.Error() }
func (e *spot) Unwrap() error { return e.err }

func tell(err error) core.Text {
	var at *spot
	if errors.As(err, &at) {
		return core.Join(": ", core.Plain(at.path), httpx.Message(told(at.err)))
	}
	return httpx.Message(told(err))
}

func (s *Machines) carry(ctx context.Context, j *job) error {
	from, err := s.disk(ctx, j.from)
	if err != nil {
		return err
	}
	to, err := s.disk(ctx, j.to)
	if err != nil {
		return err
	}
	kinds := make([]core.File, len(j.paths))
	for i, p := range j.paths {
		if kinds[i], err = from.Look(ctx, p, false); err != nil {
			return &spot{p, err}
		}
	}
	rest := []int{}
	for i, p := range j.paths { // on one machine moving is only a new name, unless it is another disk
		done := false
		if j.move && j.from == j.to {
			if _, done, err = settle(ctx, to, p, path.Join(j.dir, path.Base(p)), j.how); done {
				continue
			} else if err == nil {
				j.skipped.Add(1)
				continue
			}
			var e *core.Error
			if errors.As(err, &e) || errors.Is(err, fs.ErrExist) || errors.Is(err, fs.ErrPermission) || errors.Is(err, fs.ErrNotExist) {
				return &spot{p, err}
			}
		}
		rest = append(rest, i)
	}
	for _, i := range rest {
		if err := j.count(ctx, from, j.paths[i], kinds[i]); err != nil {
			return err
		}
	}
	for _, i := range rest {
		if err := s.one(ctx, j, from, to, j.paths[i], kinds[i]); err != nil {
			return err
		}
	}
	return nil
}

// one brings one of the chosen entries over. Until all of it is there it has a name that says so.
func (s *Machines) one(ctx context.Context, j *job, from, to core.Disk, p string, f core.File) error {
	goal := path.Join(j.dir, path.Base(p))
	if j.how == skip {
		if _, err := to.Look(ctx, goal, false); err == nil {
			j.skipped.Add(1)
			return nil
		}
	}
	temp := path.Join(j.dir, partial+core.NewSecret(6))
	left := j.left.Load()
	made, err := j.copy(ctx, from, to, p, temp, f)
	if err == nil && made {
		var ok bool
		if _, ok, err = settle(ctx, to, temp, goal, j.how); err != nil {
			err = &spot{goal, err}
		} else if !ok {
			j.skipped.Add(1)
			s.clear(j.to, temp)
			return nil
		}
	}
	if err != nil {
		s.clear(j.to, temp)
		return err
	}
	if j.move && made && j.left.Load() == left { // only when nothing of it was left out
		if err := trash(ctx, from, p); err != nil && !errors.Is(err, errInTrash) { // brought back from there, it may as well stay
			return &spot{p, errStays.With(err)}
		}
	}
	return nil
}

func (j *job) count(ctx context.Context, d core.Disk, p string, f core.File) error {
	switch f.Kind {
	case core.FileFile:
		j.files.Add(1)
		j.size.Add(f.Size)
	case core.FileFolder:
		list, _, err := d.List(ctx, p, -1)
		if err != nil {
			return &spot{p, err}
		}
		for _, one := range list {
			if err := j.count(ctx, d, path.Join(p, one.Name), one); err != nil {
				return err
			}
		}
	}
	return nil
}

// copy makes the same at another place. Links are copied as links, whatever they lead to.
func (j *job) copy(ctx context.Context, from, to core.Disk, p, as string, f core.File) (made bool, err error) {
	if ctx.Err() != nil {
		return false, context.Cause(ctx)
	}
	switch f.Kind {
	case core.FileFolder:
		if err := to.Mkdir(ctx, as); err != nil {
			return false, &spot{as, err}
		}
		list, _, err := from.List(ctx, p, -1)
		if err != nil {
			return true, &spot{p, err}
		}
		for _, one := range list {
			if _, err := j.copy(ctx, from, to, path.Join(p, one.Name), path.Join(as, one.Name), one); err != nil {
				return true, err
			}
		}
	case core.FileFile:
		if err := j.file(ctx, from, to, p, as, f); err != nil {
			return true, err
		}
		j.fileN.Add(1)
	case core.FileLink:
		goal, err := from.ReadLink(ctx, p)
		if err != nil {
			return false, &spot{p, err}
		}
		if err := to.Link(ctx, goal, as); err != nil {
			return false, &spot{as, err}
		}
		return true, nil
	default:
		j.left.Add(1)
		return false, nil
	}
	// Some disks know no permissions. What was made can then only be read by the account, which is the safe side.
	_ = to.Dress(ctx, as, f.Mode, f.ChangedAt)
	return true, nil
}

// counted adds up what passes, and ends when the transfer does.
type counted struct {
	r   io.Reader
	ctx context.Context
	n   *atomic.Int64
	own int64
}

func (r *counted) Read(b []byte) (int, error) {
	if r.ctx.Err() != nil {
		return 0, context.Cause(r.ctx)
	}
	n, err := r.r.Read(b)
	r.own += int64(n)
	r.n.Add(int64(n))
	return n, err
}

func (j *job) file(ctx context.Context, from, to core.Disk, p, as string, f core.File) error {
	in, err := from.Open(ctx, p)
	if err != nil {
		return &spot{p, err}
	}
	defer in.Close()
	out, err := to.Create(ctx, as)
	if err != nil {
		return &spot{as, err}
	}
	r := &counted{r: in, ctx: ctx, n: &j.sent}
	there := false
	if near, ok := out.(interface {
		CopyFrom(from io.Reader, size int64, step func(int64)) (bool, error)
	}); ok {
		there, err = near.CopyFrom(in, f.Size, func(n int64) { r.own += n; j.sent.Add(n) })
	}
	if !there && err == nil {
		_, err = io.CopyBuffer(struct{ io.Writer }{out}, r, make([]byte, 256<<10))
	}
	if e := out.Close(); err == nil {
		err = e
	}
	if err != nil {
		return &spot{p, err}
	}
	if done, err := to.Look(ctx, as, false); err != nil {
		return &spot{as, err}
	} else if done.Size != r.own {
		return &spot{p, errChange.With(errors.New(strconv.FormatInt(done.Size, 10) + " of " + strconv.FormatInt(r.own, 10) + " bytes"))}
	}
	return nil
}
