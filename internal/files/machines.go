package files

import (
	"archive/zip"
	"context"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"mime"
	"net/http"
	"os"
	"os/user"
	"path"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/httpx"
	"github.com/boracomet/gocker/internal/store"
)

const (
	settingLocal = "files.machine"
	shown        = 5000            // entries of a folder
	trashName    = ".gocker-trash" // in the home folder of the account
)

// Servers knows the other machines.
type Servers interface {
	Name(id string) string // "" when there is no such server
	Disk(ctx context.Context, id string) (core.Disk, error)
}

// MachineOptions is what NewMachines needs.
type MachineOptions struct {
	Store   *store.Store
	Servers Servers
	Audit   core.Auditor
	Confirm gin.HandlerFunc
	Session gin.HandlerFunc                                   // refuses keys
	Still   func(ctx context.Context, p *core.Principal) bool // may this person still do what they could when they began?
	DataDir string                                            // the panel's own folder, closed for everybody
}

// Machines is the file manager: the files of this machine and of the servers, and what is on its way between them.
// Nothing is deleted for good here. What people delete or replace goes to a folder in the home of the account.
type Machines struct {
	o     MachineOptions
	base  context.Context
	stop  context.CancelFunc
	look  time.Duration // how often a transfer asks whether the person may still do this
	again time.Duration // how long until the next try to take away what is left of one

	mu      sync.Mutex
	jobs    []*job
	uploads int
}

func NewMachines(o MachineOptions) *Machines {
	s := &Machines{o: o, look: 10 * time.Second, again: 30 * time.Second}
	s.base, s.stop = context.WithCancel(context.Background())
	return s
}

// Run ends the transfers when the panel stops.
func (s *Machines) Run(ctx context.Context) {
	<-ctx.Done()
	s.stop()
}

// Busy reports whether files are on their way.
func (s *Machines) Busy() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.uploads > 0 || s.running() > 0
}

func (s *Machines) Routes(_, api *gin.RouterGroup) {
	g := api.Group("/files", httpx.Need(core.CapAll), s.o.Session)
	g.GET("", s.list)
	g.GET("/machine", s.status)
	g.PUT("/machine", s.o.Confirm, s.allow)
	g.GET("/content", s.o.Confirm, s.content)
	g.POST("/content", s.o.Confirm, s.receive)
	g.POST("/folders", s.o.Confirm, s.mkdir)
	g.POST("/rename", s.o.Confirm, s.rename)
	g.POST("/trash", s.o.Confirm, s.discard)
	g.DELETE("/trash", s.o.Confirm, s.emptyTrash)
	g.GET("/transfers", s.transfers)
	g.POST("/transfers", s.o.Confirm, s.transfer)
	g.DELETE("/transfers/:id", s.cancel)
}

var (
	errOff = core.Conflict("files_off", core.T(
		"The files of this machine are switched off. An owner or administrator can switch them on.",
		"Bu makinenin dosyaları kapalı. Bir sahip ya da yönetici açabilir."))
	errNone   = &core.Error{Status: 404, Code: "no_file", Message: core.T("There is nothing with this name any more.", "Bu adda bir şey artık yok.")}
	errDenied = core.Conflict("no_permission", core.T(
		"The account Gocker uses on that machine may not do this.",
		"Gocker'ın o makinede kullandığı hesabın buna izni yok."))
	errExists   = core.Conflict("exists", core.T("There is already something with this name.", "Bu adda bir şey zaten var."))
	errNoFolder = core.Bad("path", "not_a_folder", core.T("This is not a folder.", "Bu bir klasör değil."))
	errNoFile   = core.Bad("path", "not_a_file", core.T("This is not a file that can be read.", "Bu, okunabilecek bir dosya değil."))
	errName     = core.Bad("name", "bad_name", core.T("This name does not work. Leave out / and characters that cannot be seen.", "Bu ad olmaz. / ve görünmeyen karakterler kullanmayın."))
	errKept     = core.Conflict("kept", core.T(
		"The system or your account needs this folder, so it stays where it is.",
		"Bu klasör sisteme ya da hesabınıza gerekli; olduğu yerde kalır."))
	errInTrash = core.Conflict("in_trash", core.T(
		"This is in the trash already. Empty the trash to delete it for good.",
		"Bu zaten çöpte. Kalıcı olarak silmek için çöpü boşaltın."))
	errTrash = core.Conflict("no_trash", core.T(
		"This could not be moved to the trash, so nothing was deleted. Often it is on another disk than the home folder.",
		"Bu çöpe taşınamadı; hiçbir şey silinmedi. Çoğu zaman ana klasörden başka bir diskte olduğu içindir."))
	errBroken = &core.Error{Status: 400, Code: "upload_broken", Message: core.T("The file did not arrive completely, so it was not kept. Please try again.", "Dosyanın tamamı gelmedi, bu yüzden saklanmadı. Lütfen yeniden deneyin.")}
	errChoice = core.Bad("conflict", "bad_choice", core.T("Choose what happens with names that are there already.", "Zaten var olan adlar için ne yapılacağını seçin."))
)

// told turns an error of a disk into one that people can read.
func told(err error) error {
	var e *core.Error
	switch {
	case err == nil, errors.As(err, &e), errors.Is(err, context.Canceled):
		return err
	case errors.Is(err, fs.ErrNotExist):
		return errNone.With(err)
	case errors.Is(err, fs.ErrPermission):
		return errDenied.With(err)
	case errors.Is(err, fs.ErrExist):
		return errExists.With(err)
	case errors.Is(err, fs.ErrInvalid):
		return errPath.With(err)
	}
	return core.Conflict("refused", core.Tf("The machine could not do this: %s", "Makine bunu yapamadı: %s", err.Error())).With(err)
}

func (s *Machines) allowed(ctx context.Context) (on bool, err error) {
	_, err = s.o.Store.Setting(ctx, settingLocal, &on)
	return on, err
}

func (s *Machines) status(c *gin.Context) {
	on, err := s.allowed(c.Request.Context())
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	name := ""
	if u, err := user.Current(); err == nil {
		name = u.Username
	}
	httpx.OK(c, gin.H{"machine": on, "user": name, "everything": os.Geteuid() == 0})
}

func (s *Machines) allow(c *gin.Context) {
	var in struct {
		Machine bool `json:"machine"`
	}
	if !httpx.Bind(c, &in) {
		return
	}
	ctx := c.Request.Context()
	if err := s.o.Store.SetSetting(ctx, settingLocal, in.Machine); err != nil {
		httpx.Fail(c, err)
		return
	}
	s.o.Audit.Record(ctx, httpx.User(c), "files.allow", "settings", "files", map[string]any{"machine": in.Machine})
	httpx.OK(c, nil)
}

// disk gives the files of a machine, "" is this one.
func (s *Machines) disk(ctx context.Context, id string) (core.Disk, error) {
	if id != "" { // the panel's key opens that machine anyway, so there is no switch for it
		if s.o.Servers == nil || s.o.Servers.Name(id) == "" {
			return nil, core.ErrNotFound
		}
		return s.o.Servers.Disk(ctx, id)
	}
	on, err := s.allowed(ctx)
	if err == nil && !on {
		err = errOff
	}
	return local{s.o.DataDir}, err
}

// name is what the activity list calls a machine.
func (s *Machines) name(id string) string {
	if id == "" || s.o.Servers == nil {
		return ""
	}
	return s.o.Servers.Name(id)
}

func goodPath(p string) (string, error) {
	if !path.IsAbs(p) || len(p) > 4096 || strings.ContainsRune(p, 0) {
		return "", errPath
	}
	return path.Clean(p), nil
}

func goodName(n string) error {
	if n == "" || n == "." || n == ".." || len(n) > 255 || strings.ContainsFunc(n, func(r rune) bool { return r == '/' || r < ' ' || r == 0x7f }) {
		return errName
	}
	return nil
}

func (s *Machines) list(c *gin.Context) {
	ctx := c.Request.Context()
	d, err := s.disk(ctx, c.Query("place"))
	if err != nil {
		httpx.Fail(c, told(err))
		return
	}
	home, err := d.Home(ctx)
	if err != nil {
		httpx.Fail(c, told(err))
		return
	}
	p := c.Query("path")
	switch p {
	case "":
		p = home
	case "~trash":
		p = path.Join(home, trashName)
		if _, err := d.Look(ctx, p, false); errors.Is(err, fs.ErrNotExist) {
			httpx.OK(c, gin.H{"path": p, "home": home, "trash": p, "items": []core.File{}, "more": false})
			return
		}
	}
	if p, err = goodPath(p); err != nil {
		httpx.Fail(c, err)
		return
	}
	f, err := d.Look(ctx, p, true)
	if err == nil && f.Kind != core.FileFolder {
		err = errNoFolder
	}
	var items []core.File
	more := false
	if err == nil {
		items, more, err = d.List(ctx, p, shown)
	}
	if err != nil {
		httpx.Fail(c, told(err))
		return
	}
	httpx.OK(c, gin.H{"path": p, "home": home, "trash": path.Join(home, trashName), "items": items, "more": more})
}

// content sends one file as it is, and a folder or several entries as a zip.
func (s *Machines) content(c *gin.Context) {
	ctx, place := c.Request.Context(), c.Query("place")
	paths := c.QueryArray("path")
	d, err := s.disk(ctx, place)
	files := make([]core.File, len(paths))
	for i := range paths {
		if err == nil {
			paths[i], err = goodPath(paths[i])
		}
		if err == nil {
			files[i], err = d.Look(ctx, paths[i], true)
		}
	}
	if err == nil && len(paths) == 0 {
		err = errPath
	}
	if err != nil {
		httpx.Fail(c, told(err))
		return
	}
	name, single := files[0].Name, len(paths) == 1 && files[0].Kind != core.FileFolder
	var body io.ReadCloser
	if single {
		if files[0].Kind != core.FileFile {
			httpx.Fail(c, errNoFile)
			return
		}
		if body, err = d.Open(ctx, paths[0]); err != nil {
			httpx.Fail(c, told(err))
			return
		}
		defer body.Close()
		if files[0].Size > 0 { // some files of the system say 0 and hold something
			c.Header("Content-Length", strconv.FormatInt(files[0].Size, 10))
		}
	} else {
		if len(paths) > 1 || name == "/" {
			name = "files"
		}
		name += ".zip"
	}
	s.o.Audit.Record(ctx, httpx.User(c), "files.download", "machine", place, map[string]any{"name": s.name(place), "path": paths[0], "count": len(paths)})
	as := mime.FormatMediaType("attachment", map[string]string{"filename": strings.ToValidUTF8(name, "_")})
	if as == "" {
		as = "attachment"
	}
	c.Header("Content-Disposition", as)
	c.Header("Content-Type", "application/octet-stream")
	c.Header("X-Content-Type-Options", "nosniff")
	c.Header("Cache-Control", "no-store")
	if single {
		var in io.Reader = body
		if files[0].Size > 0 {
			in = io.LimitReader(body, files[0].Size) // it may be growing
		}
		_, err = io.Copy(c.Writer, in)
	} else {
		z := zip.NewWriter(c.Writer)
		for i, p := range paths {
			if err == nil {
				err = pack(ctx, z, d, p, files[i], zipName(files[i].Name))
			}
		}
		if err == nil {
			err = z.Close()
		}
	}
	if err != nil {
		if ctx.Err() == nil {
			slog.Warn("download of a file broke off", "server", place, "err", err)
		}
		// The end of the answer cannot be sent any more, so the browser does not take a part for the whole.
		_ = http.NewResponseController(c.Writer).SetWriteDeadline(time.Now())
	}
}

// zipName takes away what Windows would read as the way to another folder.
func zipName(n string) string { return strings.NewReplacer(`\`, "_", ":", "_", "/", "").Replace(n) }

func pack(ctx context.Context, z *zip.Writer, d core.Disk, p string, f core.File, as string) error {
	head := &zip.FileHeader{Name: as, Method: zip.Store, Modified: time.UnixMilli(f.ChangedAt)}
	switch f.Kind {
	case core.FileFolder:
		head.Name += "/"
		head.SetMode(fs.ModeDir | f.Mode)
		if _, err := z.CreateHeader(head); err != nil {
			return err
		}
		list, _, err := d.List(ctx, p, -1)
		if errors.Is(err, errClosed) || errors.Is(err, errView) { // it stays empty, the rest is still wanted
			return nil
		}
		for _, one := range list {
			if err != nil {
				break
			}
			err = pack(ctx, z, d, path.Join(p, one.Name), one, as+"/"+zipName(one.Name))
		}
		return err
	case core.FileFile:
		in, err := d.Open(ctx, p)
		if err != nil {
			return err
		}
		defer in.Close()
		head.SetMode(f.Mode)
		w, err := z.CreateHeader(head)
		if err == nil {
			_, err = io.Copy(w, in)
		}
		return err
	}
	return nil // links and devices stay out
}

func (s *Machines) mkdir(c *gin.Context) {
	var in struct {
		Place string `json:"place"`
		Path  string `json:"path"` // of the folder it goes into
		Name  string `json:"name"`
	}
	if !httpx.Bind(c, &in) {
		return
	}
	ctx := c.Request.Context()
	d, err := s.disk(ctx, in.Place)
	if err == nil {
		err = goodName(in.Name)
	}
	if err == nil {
		in.Path, err = goodPath(in.Path)
	}
	p := path.Join(in.Path, in.Name)
	if err == nil {
		err = d.Mkdir(ctx, p)
	}
	if err != nil {
		httpx.Fail(c, told(err))
		return
	}
	_ = d.Dress(ctx, p, 0o755, 0) // as "mkdir" would leave it
	s.o.Audit.Record(ctx, httpx.User(c), "files.folder", "machine", in.Place, map[string]any{"name": s.name(in.Place), "path": p})
	httpx.OK(c, gin.H{"path": p})
}

func (s *Machines) rename(c *gin.Context) {
	var in struct {
		Place string `json:"place"`
		Path  string `json:"path"`
		Name  string `json:"name"`
	}
	if !httpx.Bind(c, &in) {
		return
	}
	ctx := c.Request.Context()
	d, err := s.disk(ctx, in.Place)
	if err == nil {
		err = goodName(in.Name)
	}
	if err == nil {
		in.Path, err = goodPath(in.Path)
	}
	if err == nil {
		err = needed(ctx, d, in.Path)
	}
	if err == nil {
		err = d.Rename(ctx, in.Path, path.Join(path.Dir(in.Path), in.Name), false)
	}
	if err != nil {
		httpx.Fail(c, told(err))
		return
	}
	s.o.Audit.Record(ctx, httpx.User(c), "files.rename", "machine", in.Place, map[string]any{"name": s.name(in.Place), "path": in.Path, "to": in.Name})
	httpx.OK(c, nil)
}

func (s *Machines) discard(c *gin.Context) {
	var in struct {
		Place string   `json:"place"`
		Paths []string `json:"paths"`
	}
	if !httpx.Bind(c, &in) {
		return
	}
	ctx := c.Request.Context()
	d, err := s.disk(ctx, in.Place)
	done := 0
	for _, p := range in.Paths {
		if err == nil {
			p, err = goodPath(p)
		}
		if err == nil {
			err = trash(ctx, d, p)
		}
		if err == nil {
			done++
			s.o.Audit.Record(ctx, httpx.User(c), "files.trash", "machine", in.Place, map[string]any{"name": s.name(in.Place), "path": p})
		}
	}
	if err != nil {
		httpx.Fail(c, told(err))
		return
	}
	httpx.OK(c, gin.H{"count": done})
}

// emptyTrash deletes for good what is in the trash of one machine.
func (s *Machines) emptyTrash(c *gin.Context) {
	ctx, place := c.Request.Context(), c.Query("place")
	d, err := s.disk(ctx, place)
	if err != nil {
		httpx.Fail(c, told(err))
		return
	}
	home, err := d.Home(ctx)
	root := path.Join(home, trashName)
	if err == nil {
		var f core.File
		if f, err = d.Look(ctx, root, false); err == nil && f.Kind != core.FileFolder { // a link somebody put there
			err = errNoFolder
		}
	}
	if err == nil {
		s.o.Audit.Record(ctx, httpx.User(c), "files.trash_empty", "machine", place, map[string]any{"name": s.name(place)})
		err = removeInside(ctx, d, root)
	}
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		httpx.Fail(c, told(err))
		return
	}
	httpx.OK(c, gin.H{})
}

// removeInside deletes everything in a folder. A link is deleted itself, never what it leads to. What somebody else takes
// away meanwhile does not keep the rest.
func removeInside(ctx context.Context, d core.Disk, dir string) error {
	for {
		list, more, err := d.List(ctx, dir, shown)
		if err != nil {
			return err
		}
		for _, f := range list {
			p := path.Join(dir, f.Name)
			if f.Kind == core.FileFolder {
				_ = d.Dress(ctx, p, 0o700, 0) // some programs protect their folders from changes
				if err := removeInside(ctx, d, p); err != nil && !errors.Is(err, fs.ErrNotExist) {
					return err
				}
			}
			if err := d.Remove(ctx, p); err != nil && !errors.Is(err, fs.ErrNotExist) {
				return err
			}
		}
		if !more || len(list) == 0 {
			return nil
		}
	}
}

// inside tells whether a clean path is a folder or lies in it.
func inside(p, folder string) bool {
	return p == folder || strings.HasPrefix(p, strings.TrimSuffix(folder, "/")+"/")
}

// realParent resolves the links on the way to an entry, but not the entry itself.
func realParent(ctx context.Context, d core.Disk, p string) (string, error) {
	if p == "/" {
		return p, nil
	}
	up, err := d.Real(ctx, path.Dir(p))
	return path.Join(up, path.Base(p)), err
}

// needed refuses to take away the folders at the top of a system and those the home folder is in.
func needed(ctx context.Context, d core.Disk, p string) error {
	home, err := d.Home(ctx)
	if err != nil {
		return err
	}
	real, err := realParent(ctx, d, p)
	if err != nil {
		return err
	}
	for _, p := range []string{p, real} {
		top := strings.Count(p, "/") == 1
		if len(p) > 2 && runtime.GOOS == "windows" && drive.MatchString(p) {
			top = strings.Count(p, "/") <= 2
		}
		if top || inside(home, p) {
			return errKept
		}
	}
	return nil
}

// trash moves an entry to a folder of its own in the trash of that machine, where it keeps its name.
func trash(ctx context.Context, d core.Disk, p string) error {
	if err := needed(ctx, d, p); err != nil {
		return err
	}
	if _, err := d.Look(ctx, p, false); err != nil {
		return err
	}
	home, err := d.Home(ctx)
	if err != nil {
		return err
	}
	root := path.Join(home, trashName)
	real, err := realParent(ctx, d, p)
	if err != nil {
		return err
	}
	if inside(p, root) || inside(real, root) {
		return errInTrash
	}
	if err := d.Mkdir(ctx, root); err != nil && !errors.Is(err, fs.ErrExist) {
		return err
	}
	if f, err := d.Look(ctx, root, false); err != nil {
		return err
	} else if f.Kind != core.FileFolder { // a link somebody put there
		return errTrash
	}
	box := path.Join(root, time.Now().Format("2006-01-02 15.04.05")+" "+core.NewSecret(3))
	if err := d.Mkdir(ctx, box); err != nil {
		return err
	}
	if err := d.Rename(ctx, p, path.Join(box, path.Base(p)), false); err != nil {
		_ = d.Remove(ctx, box) // it is empty
		var e *core.Error
		if errors.As(err, &e) || errors.Is(err, fs.ErrPermission) {
			return err
		}
		return errTrash.With(err)
	}
	return nil
}
