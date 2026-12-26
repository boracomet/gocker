package deploy

import (
	"cmp"
	"context"
	"errors"
	"io"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/boracomet/gocker/internal/backup"
	"github.com/boracomet/gocker/internal/compose"
	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/movein"
)

// The data of apps from another panel comes along by itself when Gocker reaches the machine they run on. Everything over
// there goes on meanwhile and is only read. People can copy again shortly before they change the addresses.

const (
	settingMoved = "movein.data"
	dataStall    = 10 * time.Minute // without a single byte
)

// How far an item or a piece of it is.
const (
	dataWaiting = "waiting"
	dataQueued  = "queued"
	dataCopying = "copying"
	dataDone    = "done"
	dataLater   = "later"  // of a piece: something has to happen first
	dataPartly  = "partly" // of an item: some of it is done, some comes later
	dataFailed  = "failed"
)

// farMachine is a machine whose containers we can look into and read from.
type farMachine interface {
	movein.Engine
	SizeOfNeighbor(ctx context.Context, m core.NeighborMount) (int64, error)
	ExecNeighbor(ctx context.Context, id string, s core.ExecSpec) (int, error)
	ReadNeighborData(ctx context.Context, parts []core.NeighborPart) (io.ReadCloser, error)
}

// movedData is the copying as long as Gocker runs. One app at a time: two would only wait for the same disk and line.
type movedData struct {
	mu      sync.Mutex
	loaded  bool
	working bool
	items   []*movedItem
	queue   []string // apps
	current string
	cancel  context.CancelCauseFunc
}

// movedItem is kept in the settings. It holds no secrets.
type movedItem struct {
	AppID  string        `json:"appId"`
	Kind   string        `json:"kind"`
	Host   string        `json:"host"`   // what it is called over there
	Server string        `json:"server"` // on which it runs there, "" for this machine
	Status string        `json:"status"`
	Error  *core.Text    `json:"error"`
	Again  bool          `json:"again"` // everything is copied once more
	Agreed bool          `json:"-"`     // a person knows that this replaces what the app has stored here
	Ran    bool          `json:"ran"`   // it was stopped here for this and starts when all is well
	At     int64         `json:"at"`    // when the last copy ended
	Pieces []*movedPiece `json:"pieces"`
}

type movedPiece struct {
	movein.Piece
	Status string     `json:"status"`
	Error  *core.Text `json:"error"`
	Size   *int64     `json:"size"` // on the disk over there, nil while nobody knows
	Done   int64      `json:"done"` // bytes that came
	At     int64      `json:"at"`
	Half   bool       `json:"half"` // what is here may be incomplete
}

var (
	errDataBusy = core.Conflict("data_busy", core.T(
		"The data of this app is already being copied, or waits for its turn.", "Bu uygulamanın verileri zaten kopyalanıyor ya da sırasını bekliyor."))
	errDataAgain = core.Conflict("copy_again", core.T(
		"This replaces what the app has stored here. Agree to that first.", "Bu, uygulamanın burada depoladıklarının yerini alır. Önce bunu onaylayın."))
	errDataSince = core.Conflict("copy_again", core.T(
		"The apps here were used before the copy had its turn. Copying now would replace what they have stored since. Start it again if you want that.",
		"Kopyalamaya sıra gelmeden önce buradaki uygulamalar kullanıldı. Şimdi kopyalamak, o zamandan beri depoladıklarının yerini alır. Bunu istiyorsanız kopyalamayı yeniden başlatın."))
	errDataStopped = core.Conflict("copy_stopped", core.T("Somebody stopped the copying.", "Kopyalamayı biri durdurdu."))
	errDataStall   = core.Unavailable("copy_stalled", core.T("No data came for ten minutes.", "On dakika boyunca hiç veri gelmedi."))
	errDataLong    = core.Unavailable("copy_too_long", core.T("Copying took longer than six hours.", "Kopyalama altı saatten uzun sürdü."))
	errFarGone     = core.Conflict("no_server", core.T("The old machine is not in the list of servers any more.", "Eski makine artık sunucu listesinde değil."))
	errFarDatabase = core.Conflict("not_there", core.T(
		"The database does not run on the old machine. It has to run while its data is copied.", "Veritabanı eski makinede çalışmıyor. Verileri kopyalanırken çalışıyor olması gerekir."))
	errFarFiles = core.Unavailable("files_unread", core.T(
		"The files could not be read to the end on the old machine. That also happens when the app there writes at the same moment. Try again, or stop it there first.",
		"Dosyalar eski makinede sonuna kadar okunamadı. Oradaki uygulama aynı anda yazarken de bu olur. Yeniden deneyin ya da önce onu orada durdurun."))
	errFarMissing = core.Conflict("data_missing", core.T(
		"What this app has stored was not found on the old machine any more.", "Bu uygulamanın depoladıkları eski makinede artık bulunamadı."))
	errDataDiffers = core.Unavailable("copy_differs", core.T(
		"The copy is not identical to what arrived.", "Kopya, gelen verilerle aynı çıkmadı."))
	errDataFailed = core.T("The data could not be copied. The details are in Gocker's log.", "Veriler kopyalanamadı. Ayrıntılar Gocker günlüğünde.")

	textDataHalf = core.T(
		"What the app has stored here may be incomplete now. Copy it again before you use the app.",
		"Uygulamanın burada depoladıkları şu an eksik olabilir. Uygulamayı kullanmadan önce yeniden kopyalayın.")
	textDataInterrupted = core.T(
		"Gocker was restarted while the data was copied.", "Veriler kopyalanırken Gocker yeniden başladı.")
	textDataStays = core.T("The app stays stopped until then.", "Uygulama o zamana kadar durdurulmuş olarak kalır.")
	textDataLater = core.T(
		"First publish the app here, or start it: its database has to run while the data comes in. Then copy again.",
		"Önce uygulamayı burada yayınlayın ya da başlatın: veriler gelirken veritabanının çalışıyor olması gerekir. Sonra yeniden kopyalayın.")
)

func textStore(name string) core.Text {
	return core.Tf("“%s” writes its files all the time, so a copy would be damaged while it runs. Stop it on the old machine, then copy again.",
		"“%s” dosyalarına sürekli yazar, bu yüzden çalışırken alınan kopya bozuk olur. Onu eski makinede durdurun, sonra yeniden kopyalayın.", name)
}

func (p *movedPiece) half() bool     { return p.Half }
func (p *movedPiece) halfFile() bool { return p.Half && p.Kind == movein.PieceFiles }

func (i *movedItem) busy() bool { return i.Status == dataQueued || i.Status == dataCopying }

// settled tells from its pieces how far an item is.
func (i *movedItem) settled() string {
	of := map[string]int{}
	for _, p := range i.Pieces {
		of[p.Status]++
	}
	switch {
	case of[dataFailed] > 0:
		return dataFailed
	case of[dataDone] == len(i.Pieces):
		return dataDone
	case of[dataDone]+of[dataLater] > 0:
		return dataPartly
	}
	return dataWaiting
}

func (d *movedData) item(appID string) *movedItem {
	if n := slices.IndexFunc(d.items, func(i *movedItem) bool { return i.AppID == appID }); n >= 0 {
		return d.items[n]
	}
	return nil
}

// seen looks at what is known about the data, moved changes it and writes it down.
func (s *Service) seen(fn func(d *movedData)) error {
	d := &s.data
	d.mu.Lock()
	defer d.mu.Unlock()
	if !d.loaded {
		if _, err := s.st.Setting(context.WithoutCancel(s.base), settingMoved, &d.items); err != nil {
			return err
		}
		d.loaded = true
	}
	fn(d)
	return nil
}

func (s *Service) moved(fn func(d *movedData)) (err error) {
	load := s.seen(func(d *movedData) {
		fn(d)
		err = s.saveMoved(d)
	})
	return cmp.Or(load, err)
}

func (s *Service) saveMoved(d *movedData) error {
	err := s.st.SetSetting(context.WithoutCancel(s.base), settingMoved, d.items)
	if err != nil {
		slog.Error("the state of moved data could not be written down", "err", err)
	}
	return err
}

// resumeMoved says what an earlier run of Gocker could not finish. It is not begun again by itself: a person may have
// changed something here since.
func (s *Service) resumeMoved(ctx context.Context) {
	if there, err := s.st.Setting(ctx, settingMoved, &[]*movedItem{}); err != nil || !there {
		if err != nil {
			slog.Error("the state of moved data could not be read", "err", err)
		}
		return
	}
	_ = s.moved(func(d *movedData) {
		for _, i := range d.items {
			switch i.Status {
			case dataQueued:
				i.Again, i.Status = false, i.settled()
			case dataCopying:
				for _, p := range i.Pieces {
					if p.Status == dataCopying {
						p.Status, p.Error, p.Half = dataFailed, &textDataInterrupted, true
					}
				}
				i.end(textDataInterrupted)
			}
		}
	})
}

// end writes down how copying went, with a sentence when something went wrong.
func (i *movedItem) end(why core.Text) {
	i.Status, i.Error, i.Again, i.At = i.settled(), nil, false, core.Now()
	if !why.IsZero() && (i.Status == dataWaiting || i.Ran) {
		i.Status = dataFailed
	}
	if slices.ContainsFunc(i.Pieces, (*movedPiece).half) {
		why = join(why, textDataHalf)
	}
	if i.Ran {
		why = join(why, textDataStays)
	}
	if !why.IsZero() {
		i.Error = &why
	}
}

// workMoved copies one app after the other until none waits.
func (s *Service) workMoved() {
	for {
		d := &s.data
		d.mu.Lock()
		if s.base.Err() != nil || len(d.queue) == 0 {
			d.working = false
			d.mu.Unlock()
			return
		}
		ctx, cancel := context.WithCancelCause(s.base)
		d.current, d.queue, d.cancel = d.queue[0], d.queue[1:], cancel
		i := d.item(d.current)
		d.mu.Unlock()
		if i != nil {
			s.copyMovedItem(ctx, i)
		}
		cancel(nil)
		d.mu.Lock()
		d.current, d.cancel = "", nil
		d.mu.Unlock()
	}
}

func (s *Service) copyMovedItem(ctx context.Context, i *movedItem) {
	ctx, cancel := context.WithTimeoutCause(ctx, carryTime, errDataLong)
	defer cancel()
	err := s.moved(func(*movedData) {
		i.Status, i.Error = dataCopying, nil
		for _, p := range i.Pieces {
			if i.Again || p.Status != dataDone {
				p.Status, p.Error, p.Done = dataWaiting, nil, 0
				if i.At > 0 { // it has grown since the last copy
					p.Size = nil
				}
			}
		}
	})
	if err == nil { // what is not written down is not begun: nobody would know after a restart
		err = s.copyPieces(ctx, i)
	}
	if s.base.Err() != nil {
		return // the next run of Gocker says that this one was interrupted
	}
	_ = s.moved(func(*movedData) {
		var why core.Text
		if err != nil {
			why = s.sayMoved(ctx, err, i.AppID)
		}
		i.end(why)
	})
}

// sayMoved turns an error into a sentence. What we did not foresee goes into the log.
func (s *Service) sayMoved(ctx context.Context, err error, app string) core.Text {
	if ctx.Err() != nil {
		err = context.Cause(ctx)
	}
	slog.Warn("the data of an app from another panel was not copied", "app", app, "err", err)
	return messageOf(plain(err, "copy_failed", errDataFailed))
}

func (s *Service) farMachine(server string) (farMachine, error) {
	m, ok := s.o.Drivers.Get(core.Place(core.DriverDocker, server)).(farMachine)
	if !ok {
		return nil, errFarGone
	}
	return m, nil
}

func (s *Service) copyPieces(ctx context.Context, i *movedItem) error {
	app, err := s.st.App(ctx, i.AppID)
	if err != nil {
		return err
	}
	far, err := s.farMachine(i.Server)
	if err != nil {
		return err
	}
	if err := s.untilIdle(ctx, app.ID); err != nil {
		return err
	}
	near, err := far.Neighbors(ctx)
	if err != nil {
		return err
	}
	var files []*movedPiece
	for _, p := range i.Pieces {
		if p.Kind != movein.PieceFiles || p.Status == dataDone {
			continue
		}
		if n := slices.IndexFunc(p.Stores, func(service string) bool { _, runs := movein.Live(i.Kind, i.Host, service, near); return runs }); n >= 0 {
			c, _ := movein.Live(i.Kind, i.Host, p.Stores[n], near)
			s.endPiece(p, dataLater, textStore(cmp.Or(p.Stores[n], c.Name)))
			continue
		}
		files = append(files, p)
	}
	// Files first: a database of a project can have its own among them, and it begins anew after that.
	if err := s.copyFiles(ctx, i, app, far, files); err != nil {
		return err
	}
	var failed error
	for _, p := range i.Pieces {
		if p.Kind != movein.PieceDatabase || p.Status == dataDone {
			continue
		}
		if err := s.copyDatabase(ctx, i, p, app, far); err != nil {
			if s.base.Err() != nil {
				return err
			}
			s.endPiece(p, dataFailed, s.sayMoved(ctx, err, app.ID))
			if failed = err; ctx.Err() != nil {
				break
			}
		}
	}
	return failed
}

func (s *Service) endPiece(p *movedPiece, status string, why core.Text) {
	_ = s.moved(func(*movedData) {
		p.Status, p.Error, p.At = status, nil, core.Now()
		if !why.IsZero() {
			p.Error = &why
		}
		p.Half = p.Half && status != dataDone
	})
}

// untilIdle waits for a version of the app that is on its way: a new database starts right after it came.
func (s *Service) untilIdle(ctx context.Context, appID string) error {
	tick := time.NewTicker(s.tm.healthTick)
	defer tick.Stop()
	for l := s.lane(appID); s.isBusy(l); {
		select {
		case <-ctx.Done():
			return context.Cause(ctx)
		case <-tick.C:
		}
	}
	return nil
}

// keepStill lets no new version of the app begin until release is called, and returns the app as it is then. Somebody may
// have published it, or an app that uses it, after the copying was asked for: then what it wrote is not replaced unasked.
func (s *Service) keepStill(ctx context.Context, i *movedItem) (app core.App, release func(), err error) {
	release = s.Hold(i.AppID)
	defer func() {
		if err != nil {
			release()
		}
	}()
	if err = s.untilIdle(ctx, i.AppID); err != nil {
		return app, release, err
	}
	if app, err = s.st.App(ctx, i.AppID); err != nil || i.Agreed {
		return app, release, err
	}
	all, err := s.st.Apps(ctx)
	if err != nil {
		return app, release, err
	}
	asks := false
	if err = s.seen(func(d *movedData) { asks = i.asks(app, d.used(app, all)) }); err == nil && asks {
		err = errDataSince
	}
	return app, release, err
}

// copyFiles replaces storage of the app. It must not run here meanwhile, and starts again only when all of it is here.
func (s *Service) copyFiles(ctx context.Context, i *movedItem, app core.App, far farMachine, files []*movedPiece) (err error) {
	if len(files) == 0 {
		return s.startMoved(ctx, i) // when only that is left from an earlier time
	}
	for _, p := range files {
		if err := s.fits(ctx, far, app, p); err != nil {
			return err
		}
	}
	app, release, err := s.keepStill(ctx, i)
	if err != nil {
		return err
	}
	defer release()
	drv, err := s.driver(ctx, app.Place())
	if err != nil {
		return err
	}
	if was := i.Ran; app.CurrentID != "" {
		if app.Desired == core.StateRunning {
			if err := s.moved(func(*movedData) { i.Ran = true }); err != nil {
				return err
			}
		}
		if err := s.Stop(ctx, app.ID); err != nil {
			_ = s.moved(func(*movedData) { i.Ran = was })
			return err
		}
	}
	replaced := false
	for _, p := range files {
		wrote, err := s.copyStorage(ctx, app, drv, far, p)
		if replaced = replaced || wrote; err == nil {
			s.endPiece(p, dataDone, core.Text{})
			continue
		}
		if s.base.Err() != nil {
			return err
		}
		s.endPiece(p, dataFailed, s.sayMoved(ctx, err, app.ID))
		if replaced {
			_ = s.moved(func(*movedData) { p.Half = true })
		}
		release()
		return errors.Join(err, s.startMoved(ctx, i))
	}
	if replaced && slices.ContainsFunc(files, func(p *movedPiece) bool { return p.Volume == compose.FilesStore }) {
		_ = s.moved(func(*movedData) {
			for _, p := range i.Pieces {
				if p.Inside { // its files went away with the others
					p.Status, p.Done = dataWaiting, 0
				}
			}
		})
	}
	release()
	return s.startMoved(ctx, i)
}

// startMoved lets the app run again, but never with files of which only a part came.
func (s *Service) startMoved(ctx context.Context, i *movedItem) error {
	if !i.Ran || slices.ContainsFunc(i.Pieces, (*movedPiece).halfFile) {
		return nil
	}
	err := s.Start(context.WithoutCancel(ctx), i.AppID)
	_ = s.moved(func(*movedData) { i.Ran = false })
	return err
}

// copyStorage fills one storage. wrote tells whether what was there may be gone.
func (s *Service) copyStorage(ctx context.Context, app core.App, drv core.Driver, far farMachine, p *movedPiece) (wrote bool, err error) {
	if err := s.moved(func(*movedData) { p.Status = dataCopying }); err != nil {
		return false, err
	}
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	parts := make([]core.NeighborPart, 0, len(p.Copies))
	for _, c := range p.Copies {
		parts = append(parts, core.NeighborPart{From: c.From, Into: c.Into})
	}
	in, err := far.ReadNeighborData(ctx, parts)
	if err != nil {
		return false, unread(err)
	}
	defer in.Close()
	src := &arriving{r: in, told: func(n int64) { s.came(p, n) }, stall: time.AfterFunc(dataStall, func() { cancel(errDataStall) })}
	defer src.stall.Stop()
	_, err = pourVolume(ctx, src, drv, app.ID, p.Volume)
	switch {
	case err == nil:
		return true, nil
	case ctx.Err() != nil: // when everything had come already, it may have been put in place
		return src.err == nil, context.Cause(ctx)
	case src.err != nil: // then the storage here keeps what it had
		return false, unread(src.err)
	case errors.Is(err, errNotEqual):
		return true, errDataDiffers.With(err)
	}
	return true, err
}

// unread says why files did not come. The driver over there calls its own machine "this machine".
func unread(err error) error {
	if known, ok := errors.AsType[*core.Error](err); ok && known.Code == errFarMissing.Code {
		return errFarMissing.With(err)
	}
	return plain(err, errFarFiles.Code, errFarFiles.Message)
}

func (s *Service) came(p *movedPiece, n int64) {
	s.data.mu.Lock()
	defer s.data.mu.Unlock()
	p.Done = n
}

// arriving counts what comes from the other machine and remembers why it ended.
type arriving struct {
	r     io.Reader
	n     int64
	told  func(int64)
	stall *time.Timer
	err   error
}

func (a *arriving) Read(p []byte) (int, error) {
	n, err := a.r.Read(p)
	switch {
	case err != nil:
		if a.stall.Stop(); err != io.EOF {
			a.err = err
		}
	case n > 0:
		a.stall.Reset(dataStall)
	}
	if a.n += int64(n); n > 0 {
		a.told(a.n)
	}
	return n, err
}

// copyDatabase lets the running database over there write its data out and the one here read it.
func (s *Service) copyDatabase(ctx context.Context, i *movedItem, p *movedPiece, app core.App, far farMachine) error {
	if err := s.fits(ctx, far, app, p); err != nil {
		return err
	}
	done, err := s.Awake(ctx, app.ID)
	if err != nil {
		return err
	}
	defer done()
	app, release, err := s.keepStill(ctx, i)
	if err != nil {
		return err
	}
	defer release()
	id, run, err := s.runsHere(ctx, app, p.Service)
	if err != nil {
		return err
	}
	if id == "" {
		s.endPiece(p, dataLater, textDataLater)
		return nil
	}
	near, err := far.Neighbors(ctx) // again: with many files it is long ago
	if err != nil {
		return err
	}
	old, ok := movein.Live(i.Kind, i.Host, p.Service, near)
	if !ok {
		return errFarDatabase
	}
	if err := s.moved(func(*movedData) { p.Status, p.Name = dataCopying, old.Name }); err != nil {
		return err
	}
	wrote, err := backup.Carry(ctx, p.Engine,
		func(ctx context.Context, x core.ExecSpec) (int, error) { return far.ExecNeighbor(ctx, old.ID, x) },
		func(ctx context.Context, x core.ExecSpec) (int, error) { return run.Exec(ctx, id, x) },
		func(n int64) { s.came(p, n) })
	if err != nil {
		if wrote {
			_ = s.moved(func(*movedData) { p.Half = true })
		}
		return err
	}
	s.endPiece(p, dataDone, core.Text{})
	return nil
}

// runsHere finds the running container of an app, or of one service of it. id is "" when it does not run.
func (s *Service) runsHere(ctx context.Context, app core.App, service string) (id string, run core.Execer, err error) {
	if app.CurrentID == "" || app.Desired != core.StateRunning {
		return "", nil, nil
	}
	drv, err := s.driver(ctx, app.Place())
	if err != nil {
		return "", nil, err
	}
	run, ok := drv.(core.Execer)
	if !ok {
		return "", nil, errOnlyContainers
	}
	all, err := s.list(ctx, drv)
	if err != nil {
		return "", nil, err
	}
	n := slices.IndexFunc(all, func(in core.Instance) bool {
		return in.AppID == app.ID && in.DeploymentID == app.CurrentID && in.Running
	})
	if n < 0 {
		return "", nil, nil
	}
	if id = all[n].ID; service != "" {
		id += "/" + service
	}
	return id, run, nil
}

// fits measures a piece and refuses it when this machine has no room for it.
func (s *Service) fits(ctx context.Context, far farMachine, app core.App, p *movedPiece) error {
	size := s.sizeThere(p)
	if size == nil {
		s.measure(ctx, far, p)
		size = s.sizeThere(p)
	}
	if app.ServerID != "" || size == nil {
		return nil
	}
	if free := s.roomFor(nil); free > 0 && *size+takeReserve > free {
		return errTakeSpace
	}
	return nil
}

func (s *Service) sizeThere(p *movedPiece) *int64 {
	s.data.mu.Lock()
	defer s.data.mu.Unlock()
	return p.Size
}

func (s *Service) measure(ctx context.Context, far farMachine, p *movedPiece) {
	if len(p.Copies) == 0 {
		return
	}
	sum := int64(0)
	for _, c := range p.Copies {
		n, err := far.SizeOfNeighbor(ctx, c.From)
		if err != nil {
			slog.Warn("the size of some data is not known", "path", c.From.Path, "err", err)
			return
		}
		sum += n
	}
	s.data.mu.Lock()
	defer s.data.mu.Unlock()
	p.Size = &sum
}
