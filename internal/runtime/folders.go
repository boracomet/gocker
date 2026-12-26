package runtime

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	goruntime "runtime"
	"strings"
	"sync"
	"time"

	"github.com/shirou/gopsutil/v4/disk"

	"github.com/boracomet/gocker/internal/core"
)

// An app can have folders of its machine. When a network storage is not mounted, its folder is still there, but empty,
// and an app would fill the disk below it. So the driver looks before every start, and the engine never starts such a
// container by itself: after a restart of the machine it is often earlier than the network.

const folderPatience = 10 * time.Second

var (
	errFolderClosed = core.Bad("folder", "folder_closed", core.T(
		"No app can have this folder: it belongs to the system, holds keys, or leads to Docker or to Gocker itself. Choose a folder with only the files that the app needs.",
		"Bu klasör hiçbir uygulamaya verilemez: sisteme ait, anahtarlar içeriyor ya da Docker'a veya Gocker'ın kendisine açılıyor. Yalnızca uygulamanın ihtiyaç duyduğu dosyaların olduğu bir klasör seçin."))
	errFolderHidden = core.Conflict("folder_not_shared", core.T(
		"Docker cannot reach a folder of the machine that this app has. On macOS and Windows, Docker Desktop has to share it: Settings, Resources, File sharing.",
		"Docker, bu uygulamaya verilen bir makine klasörüne ulaşamıyor. macOS ve Windows'ta klasörün Docker Desktop'ta paylaşılması gerekir: Settings, Resources, File sharing."))
	errFolderInside = core.Conflict("folder_not_visible", core.T(
		"Gocker cannot see the folders of the machine that Docker runs on, because it runs in a container itself or Docker is on another computer. So an app cannot get one.",
		"Gocker, Docker'ın çalıştığı makinenin klasörlerini göremiyor; çünkü kendisi bir konteynerde çalışıyor ya da Docker başka bir bilgisayarda. Bu yüzden bir uygulamaya klasör verilemez."))
)

func errFolderMissing(folder string) *core.Error {
	return core.Conflict("folder_missing", core.Tf(
		"The folder %s is not on the machine, or the account of Gocker may not see it. Is the disk or the network storage connected?",
		"%s klasörü makinede yok ya da Gocker'ın hesabı onu göremiyor. Disk ya da ağ depolama alanı bağlı mı?", folder))
}

func errFolderSilent(folder string) *core.Error {
	return core.Unavailable("folder_silent", core.Tf(
		"The folder %s does not answer. When it is on a network storage, check whether that is switched on and can be reached.",
		"%s klasörü yanıt vermiyor. Bir ağ depolama alanındaysa onun açık ve erişilebilir olduğunu kontrol edin.", folder))
}

// sameFolder refuses a folder that is not the one that somebody gave to the app.
func sameFolder(folder string, was, now core.SeenFolder) error {
	again := func(en, tr string, a ...any) error {
		return core.Conflict("folder_changed", core.Tf(
			en+" The app was not started, so that it does not read or fill the wrong place. When everything is right as it is now, save the folder again under Settings, Storage.",
			tr+" Uygulama yanlış bir yeri okumasın ya da doldurmasın diye başlatılmadı. Şu anki durum doğruysa klasörü Ayarlar, Depolama altında yeniden kaydedin.", a...))
	}
	switch {
	case was.Host != "" && now.Host != "" && was.Host != now.Host:
		return again("The folder %s was given to the app on another computer.", "%s klasörü uygulamaya başka bir bilgisayarda verilmişti.", folder)
	case was.Disk != "" && now.Disk != "" && was.Disk != now.Disk:
		return again("The folder %s was on the storage mounted at %s, and that is not connected now.", "%s klasörü %s konumuna bağlanan depolama alanındaydı ve o şu anda bağlı değil.", folder, was.Disk)
	case was.Disk != "" && was.Disk != "/" && now.Disk == "": // it may be the empty folder below a storage that is away
		return errFolderSilent(folder)
	case was.Real != now.Real:
		return again("The folder %s is a link and leads somewhere else now.", "%s klasörü bir bağlantı ve artık başka bir yere açılıyor.", folder)
	}
	return nil
}

var _ core.FolderLooker = (*Docker)(nil)

// LookFolder implements core.FolderLooker.
func (d *Docker) LookFolder(ctx context.Context, folder string) (core.SeenFolder, error) {
	e, _, err := d.connect(ctx)
	if err != nil {
		return core.SeenFolder{}, err
	}
	return d.lookFolder(ctx, e, folder)
}

func (d *Docker) lookFolder(ctx context.Context, e *engine, folder string) (seen core.SeenFolder, err error) {
	var info struct{ DockerRootDir string }
	if err := e.call(ctx, http.MethodGet, "/info", nil, nil, &info); err != nil {
		return seen, d.engineError(err)
	}
	own := []string{cmp.Or(info.DockerRootDir, "/var/lib/docker"), d.socket(e)}
	if d.opts.Look == nil && d.opts.Dir != "" {
		dir, err := filepath.Abs(d.opts.Dir)
		if err != nil {
			return seen, err
		}
		own = append(own, dir)
		if real, err := filepath.EvalSymlinks(dir); err == nil {
			own = append(own, real)
		}
	}
	if core.ClosedFolder(folder, own...) {
		return seen, errFolderClosed
	}
	ctx, cancel := context.WithTimeout(ctx, folderPatience)
	defer cancel()
	if d.opts.Look != nil {
		seen, err = d.opts.Look(ctx, folder)
	} else if !strings.HasPrefix(e.host, "unix://") && !strings.HasPrefix(e.host, "npipe://") || insideContainer() {
		return seen, errFolderInside
	} else {
		seen, err = lookHere(ctx, folder)
	}
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return seen, errFolderMissing(folder)
	case errors.Is(err, context.DeadlineExceeded):
		return seen, errFolderSilent(folder).With(err)
	case err != nil:
		return seen, err
	case core.ClosedFolder(seen.Real, own...):
		return seen, errFolderClosed
	}
	return seen, nil
}

func insideContainer() bool {
	for _, mark := range []string{"/.dockerenv", "/run/.containerenv"} {
		if _, err := os.Stat(mark); err == nil {
			return true
		}
	}
	return false
}

// hanging are folders whose storage did not answer yet. Asking again would leave one more thread waiting.
var hanging sync.Map

func lookHere(ctx context.Context, folder string) (core.SeenFolder, error) {
	type answer struct {
		seen core.SeenFolder
		err  error
	}
	if _, busy := hanging.LoadOrStore(folder, true); busy {
		return core.SeenFolder{}, context.DeadlineExceeded
	}
	done := make(chan answer, 1)
	go func() {
		defer hanging.Delete(folder)
		seen, err := lookAt(folder)
		done <- answer{seen, err}
	}()
	select {
	case a := <-done:
		return a.seen, a.err
	case <-ctx.Done():
		return core.SeenFolder{}, ctx.Err()
	}
}

func lookAt(folder string) (seen core.SeenFolder, err error) {
	if seen.Real, err = filepath.EvalSymlinks(folder); err != nil {
		return seen, fs.ErrNotExist
	}
	if i, err := os.Stat(seen.Real); err != nil || !i.IsDir() {
		return seen, fs.ErrNotExist
	}
	if _, err := os.ReadDir(seen.Real); errors.Is(err, fs.ErrPermission) { // only the app has to see what is in it
		err = nil
	} else if err != nil {
		return seen, fs.ErrNotExist
	}
	if parts, err := disk.Partitions(true); err == nil {
		if seen.Disk, err = diskOf(filepath.ToSlash(seen.Real), parts); err != nil {
			return seen, err
		}
	}
	if goruntime.GOOS == "linux" {
		id, _ := os.ReadFile("/etc/machine-id")
		seen.Host = HostMark(string(id))
	}
	return seen, nil
}

// diskOf finds what is mounted closest above a path.
func diskOf(p string, parts []disk.PartitionStat) (at string, err error) {
	waiting := false
	for _, one := range parts {
		dir := strings.TrimSuffix(filepath.ToSlash(one.Mountpoint), "/")
		if (dir == "" || core.InFolder(p, dir)) && len(dir)+1 >= len(at) { // of several at one place the last one is on top
			at, waiting = cmp.Or(dir, "/"), one.Fstype == "autofs"
		}
	}
	if waiting { // it is mounted when somebody needs it, and that did not work just now
		return at, fs.ErrNotExist
	}
	return at, nil
}

// HostMark tells computers apart without giving their number away.
func HostMark(machineID string) string {
	if machineID = strings.TrimSpace(machineID); machineID == "" {
		return ""
	}
	sum := sha256.Sum256([]byte("gocker folder " + machineID))
	return hex.EncodeToString(sum[:6])
}

type labelledFolder struct{ Folder, Real, Disk, Host string }

// folderLabel remembers in the container what its folders were.
func folderLabel(folders []core.HostFolder) string {
	out := make([]labelledFolder, len(folders))
	for i, f := range folders {
		out[i] = labelledFolder{f.Folder, f.Real, f.Disk, f.Host}
	}
	b, _ := json.Marshal(out)
	return string(b)
}

// checkFolders looks at the folders of an app before it starts.
func (d *Docker) checkFolders(ctx context.Context, e *engine, folders []core.HostFolder) error {
	for _, f := range folders {
		now, err := d.lookFolder(ctx, e, f.Folder)
		if err == nil {
			err = sameFolder(f.Folder, f.SeenFolder, now)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// checkLabelled is checkFolders for a container that exists.
func (d *Docker) checkLabelled(ctx context.Context, e *engine, c container) error {
	text := c.Config.Labels[labelFolders]
	if text == "" {
		return nil
	}
	var was []labelledFolder
	if err := json.Unmarshal([]byte(text), &was); err != nil {
		return errStartFailed.With(err)
	}
	folders := make([]core.HostFolder, len(was))
	for i, f := range was {
		folders[i] = core.HostFolder{Folder: f.Folder, SeenFolder: core.SeenFolder{Real: f.Real, Disk: f.Disk, Host: f.Host}}
	}
	return d.checkFolders(ctx, e, folders)
}
