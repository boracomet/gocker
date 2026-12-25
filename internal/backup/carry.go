package backup

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"time"

	"github.com/boracomet/gocker/internal/core"
)

// A database can also go straight from one container into another, on whichever machines they are: one writes its data
// out, the other reads it at the same time. Nobody knows the size before. So a word that nobody can guess marks the end
// of what the first one wrote, and without it the data counts as broken off.

// Side runs a command in the container of one of the two databases.
type Side func(ctx context.Context, s core.ExecSpec) (code int, err error)

// Exec implements core.Execer.
func (f Side) Exec(ctx context.Context, _ string, s core.ExecSpec) (int, error) { return f(ctx, s) }

const carryStall = 10 * time.Minute

var (
	carryTick  = time.Second // how often a database that is still starting is asked
	carryTries = 120

	errCutOff    = errors.New("the data broke off before its end")
	errNotAsked  = errors.New("the program did not come to the end of the data")
	errNoCarry   = core.Conflict("unknown_database", core.T("Gocker does not know how to copy this kind of database.", "Gocker bu tür bir veritabanını nasıl kopyalayacağını bilmiyor."))
	errNotGiven  = core.Conflict("not_given", core.T("The old database did not hand its data out. The details are in Gocker's log.", "Eski veritabanı verilerini vermedi. Ayrıntılar Gocker günlüğünde."))
	errBrokeOff  = core.Unavailable("broke_off", core.T("The connection to the old database broke off before everything was copied.", "Her şey kopyalanmadan önce eski veritabanıyla bağlantı koptu."))
	errNothingIn = core.Conflict("nothing_there", core.T("The old database holds nothing that could be copied.", "Eski veritabanında kopyalanacak bir şey yok."))
	errAsleep    = core.Conflict("not_ready", core.T("The new database does not take commands yet. Look at its log, then try again.", "Yeni veritabanı henüz komut almıyor. Günlüğüne bakın, sonra yeniden deneyin."))
)

// CanCarry tells whether Carry knows a kind of database, called as in the catalogue.
func CanCarry(engine string) bool { _, ok := engines[engine]; return ok }

// Carry copies everything of a running database into another running one of the same kind. told hears how many bytes have
// come so far. wrote says whether the new database may have been changed, which counts when there is an error.
func Carry(ctx context.Context, engine string, from, to Side, told func(int64)) (wrote bool, err error) {
	r, ok := engines[engine]
	if !ok {
		return false, errNoCarry
	}
	src, dst := &server{recipe: r, engine: engine, drv: from}, &server{recipe: r, engine: engine, drv: to}
	if err := dst.awake(ctx); err != nil {
		return false, err
	}
	parts, err := src.parts(ctx)
	if err != nil {
		return false, given(ctx, err)
	}
	c := &counter{told: told}
	for _, name := range parts {
		touched, err := carryOne(ctx, src, dst, name, c)
		if wrote = wrote || touched; err != nil {
			return wrote, err
		}
	}
	if dst.finish != "" {
		if err := dst.run(ctx, dst.finish, nil, nil, nil); err != nil {
			return true, errNotLoaded.With(fmt.Errorf("rights of the app's user: %w", err))
		}
	}
	return true, nil
}

// awake waits until the database answers three times in a row: some start once more after their set-up.
func (d *server) awake(ctx context.Context) error {
	for n, inARow := 1, 0; ; n++ {
		err := d.run(ctx, d.ready, nil, nil, nil)
		if ctx.Err() != nil {
			return context.Cause(ctx)
		}
		var ended *scriptError
		if err != nil && !errors.As(err, &ended) {
			return err // it does not even run
		}
		if inARow++; err != nil {
			inARow = 0
		}
		if inARow == 3 {
			return nil
		}
		if n >= carryTries {
			return errAsleep.With(err)
		}
		sleep(ctx, carryTick)
	}
}

// given says that the old database is the reason.
func given(ctx context.Context, err error) error {
	var ended *scriptError
	var known *core.Error
	switch {
	case ctx.Err() != nil:
		return context.Cause(ctx)
	case errors.As(err, &known):
		return err
	case errors.As(err, &ended) && ended.code == exitEmpty:
		return errNothingIn
	case errors.As(err, &ended):
		return errNotGiven.With(err)
	}
	return errBrokeOff.With(err)
}

func carryOne(ctx context.Context, src, dst *server, name string, c *counter) (touched bool, err error) {
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	alive := moving{time.AfterFunc(carryStall, func() { cancel(errStalled) }), carryStall}
	defer alive.t.Stop()

	end := core.NewSecret(32)
	pr, pw := io.Pipe()
	done := make(chan struct{})
	go func() {
		defer close(done)
		pw.CloseWithError(src.run(ctx, whole(src.dump(name)), []string{"GOCKER_DB=" + printable(name), "GOCKER_END=" + end}, nil, pw))
	}()
	defer func() {
		cancel(nil)
		pr.Close()
		<-done
	}()

	data := &marked{r: &watched{io.TeeReader(pr, c), alive}, mark: end}
	// The new database stays as it is when the old one cannot even begin.
	if err := data.begin(); err != nil {
		return false, given(ctx, err)
	}
	env := []string{"GOCKER_DB=" + printable(name), "GOCKER_OLD=gocker_old_" + strings.ToLower(core.NewID("db")[3:])}
	in, said := io.Reader(data), &tail{max: 4000}
	if dst.engine == "mysql" || dst.engine == "mariadb" { // text that ends early looks complete to it, so it has to answer at the end
		in = io.MultiReader(data, strings.NewReader("\nSELECT '"+end+"';\n"))
	}
	err = dst.run(ctx, unlined(dst.recipe.load(name)), env, &lined{r: in}, said)
	if err == nil {
		_, err = io.Copy(io.Discard, data) // it may have stopped before the last bytes, but they have to be there
	}
	if why := data.broken(); why != nil {
		return true, given(ctx, why)
	}
	switch {
	case ctx.Err() != nil:
		return true, context.Cause(ctx)
	case err != nil:
		return true, errNotLoaded.With(err)
	case in != io.Reader(data) && !strings.Contains(string(said.b), end):
		return true, errNotLoaded.With(errNotAsked)
	}
	return true, nil
}

// whole prints the mark after everything a script wrote, but only when it ended well.
func whole(script string) string {
	return "(\n" + script + "\n)\ncode=$?; [ $code = 0 ] || exit $code\n" + `printf %s "$GOCKER_END"`
}

// unlined makes a script read lines of base64 up to one with a dot. Some systems cannot tell a command where its input ends.
func unlined(script string) string {
	return strings.Replace(script, feed, `sed -n '/^\.$/q;p' | base64 -d | `, 1)
}

// lined writes its input as unlined wants it.
type lined struct {
	r    io.Reader
	out  []byte
	ends bool
}

func (l *lined) Read(p []byte) (int, error) {
	if len(l.out) == 0 {
		if l.ends {
			return 0, io.EOF
		}
		raw := make([]byte, 6<<10)
		n, err := io.ReadFull(l.r, raw)
		if err != nil && err != io.EOF && err != io.ErrUnexpectedEOF {
			return 0, err
		}
		if n > 0 {
			l.out = append(base64.StdEncoding.AppendEncode(l.out, raw[:n]), '\n')
		}
		if err != nil {
			l.out, l.ends = append(l.out, ".\n"...), true
		}
	}
	n := copy(p, l.out)
	l.out = l.out[n:]
	return n, nil
}

// marked passes on what comes before the mark. An end without it is an error. It may be read from two sides, because a
// command that has ended does not wait for whoever still sends it something.
type marked struct {
	mu   sync.Mutex
	r    io.Reader
	mark string
	buf  []byte
	err  error
}

func (m *marked) begin() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.fill()
	if m.err == io.EOF {
		return nil
	}
	return m.err
}

// fill reads until something is there that is surely not the mark.
func (m *marked) fill() {
	for m.err == nil && len(m.buf) <= len(m.mark) {
		more := make([]byte, 32<<10)
		n, err := m.r.Read(more)
		m.buf = append(m.buf, more[:n]...)
		if m.err = err; err == io.EOF && string(m.buf[max(0, len(m.buf)-len(m.mark)):]) != m.mark {
			m.err = errCutOff
		}
	}
}

func (m *marked) Read(p []byte) (int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.fill(); len(m.buf) > len(m.mark) && (m.err == nil || m.err == io.EOF) {
		n := copy(p, m.buf[:len(m.buf)-len(m.mark)])
		m.buf = m.buf[n:]
		return n, nil
	}
	return 0, m.err
}

// broken is why not everything came, nil as long as nothing went wrong.
func (m *marked) broken() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.err == io.EOF {
		return nil
	}
	return m.err
}

// counter adds up what goes through it.
type counter struct {
	n    int64
	told func(int64)
}

func (c *counter) Write(p []byte) (int, error) {
	if c.n += int64(len(p)); c.told != nil {
		c.told(c.n)
	}
	return len(p), nil
}
