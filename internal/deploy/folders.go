package deploy

import (
	"context"
	"errors"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/gin-gonic/gin"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/httpx"
)

// A folder of the machine is a door out of the container. So it is no part of the settings that apps are copied,
// exported or made from: it has a table and a route of its own, and only people who look after everything use that.

const maxFolders = 20

var (
	errFolderPath = core.Bad("folder", "bad_folder", core.T(
		"Type the whole path of the folder on the machine, for example /mnt/photos, without .. in it.",
		"Klasörün makinedeki tam yolunu yazın, örneğin /mnt/photos. Yolda .. olmasın."))
	errFolderProcess = core.Conflict("folder_not_needed", core.T(
		"This app runs directly on the machine, without a container. It can open the folders there by itself.",
		"Bu uygulama konteynersiz, doğrudan makinede çalışıyor. Oradaki klasörleri kendisi açabilir."))
	errFolderCompose = core.Conflict("in_compose_file", core.T(
		"The storage of this app is described in its compose file. Folders of the machine stand there too, and the file has to be trusted for that.",
		"Bu uygulamanın depolama alanları compose dosyasında yazılı. Makinenin klasörleri de orada durur; bunun için dosyaya güvenilmesi gerekir."))
	errFolderPreview = core.Conflict("folder_preview", core.T(
		"A preview runs code that nobody has checked yet, so it never gets a folder of the machine.",
		"Bir önizleme henüz kimsenin kontrol etmediği kodu çalıştırır, bu yüzden makinenin bir klasörünü asla alamaz."))
	errFolderCopies = core.Conflict("folder_copies", core.T(
		"This app may write to a folder of the machine, and several copies must not write there at once. Let it only read the folder, or run it once.",
		"Bu uygulama makinenin bir klasörüne yazabiliyor ve birkaç kopya oraya aynı anda yazmamalı. Klasörü salt okunur yapın ya da uygulamayı bir kez çalıştırın."))
	errFolderSpread = core.Conflict("folder_spread", core.T(
		"This app has a folder of its machine, and that is not on the other machines. Take the folder away first; people who look after the whole panel can do that under Settings, Storage.",
		"Bu uygulamanın kendi makinesinde bir klasörü var ve o klasör öteki makinelerde yok. Önce klasörü kaldırın; bunu tüm paneli yönetenler Ayarlar, Depolama altında yapabilir."))
	errFolderElsewhere = core.Conflict("folder_elsewhere", core.T(
		"A folder of this app is on another machine than the app. Take it away or choose it again under Settings, Storage.",
		"Bu uygulamanın bir klasörü, uygulamanın bulunduğu makinede değil. Ayarlar, Depolama altında kaldırın ya da yeniden seçin."))
)

// checkFolders looks at the list that somebody wrote. The driver looks at the folders themselves.
func checkFolders(folders []core.HostFolder) error {
	if len(folders) > maxFolders {
		return core.Bad("folders", "too_many_folders", core.Tf("An app can have at most %d folders of the machine.", "Bir uygulamanın makineden en fazla %d klasörü olabilir.", maxFolders))
	}
	for i := range folders {
		f := &folders[i]
		slashed := strings.ReplaceAll(f.Folder, `\`, "/")
		if len(f.Folder) > maxPath || !utf8.ValidString(f.Folder) || hasControl(f.Folder) || climbs(slashed) || !(path.IsAbs(f.Folder) || filepath.IsAbs(f.Folder)) || strings.HasPrefix(slashed, "//") {
			return errFolderPath
		}
		if path.IsAbs(f.Folder) {
			f.Folder = path.Clean(f.Folder)
		} else {
			f.Folder = filepath.Clean(f.Folder)
		}
		one := []core.Volume{{Name: "folder", Path: f.Path}}
		if err := checkVolumes(one); err != nil {
			return err
		}
		f.Path = one[0].Path
		if slices.ContainsFunc(folders[:i], func(o core.HostFolder) bool { return o.Path == f.Path }) {
			return core.Bad("folders", "double_volume", core.T("Two folders have the same place in the app.", "İki klasörün uygulamadaki yeri aynı."))
		}
	}
	return nil
}

// besides refuses folders at a place where the app has storage already.
func besides(folders []core.HostFolder, vols []core.Volume) error {
	for _, f := range folders {
		if slices.ContainsFunc(vols, func(v core.Volume) bool { return v.Path == f.Path }) {
			return core.Conflict("double_volume", core.Tf(
				"%s in the app is storage and a folder of the machine at the same time. Give one of them another place.",
				"Uygulamadaki %s hem depolama alanı hem de makinenin bir klasörü. Birine başka bir yer verin.", f.Path))
		}
	}
	return nil
}

// asVolumes is for the checks that only need the places in the app.
func asVolumes(folders []core.HostFolder) []core.Volume {
	out := make([]core.Volume, len(folders))
	for i, f := range folders {
		out[i] = core.Volume{Path: f.Path}
	}
	return out
}

func writes(folders []core.HostFolder) bool {
	return slices.ContainsFunc(folders, func(f core.HostFolder) bool { return !f.ReadOnly })
}

// foldersFit tells whether an app may run where and as often as its settings say with the folders it has.
func foldersFit(a core.App, folders []core.HostFolder) error {
	switch {
	case len(folders) > 0 && len(a.Others()) > 0:
		return errFolderSpread
	case writes(folders) && a.Several():
		return errFolderCopies
	}
	return nil
}

// folderReason is what people need to know when a folder kept an app from starting.
func folderReason(err error) core.Text {
	var e *core.Error
	if errors.As(err, &e) && strings.HasPrefix(e.Code, "folder_") {
		return e.Message
	}
	return core.Text{}
}

// addFolders gives a version that is about to start the folders of its app.
func (s *Service) addFolders(ctx context.Context, spec *core.InstanceSpec) (err error) {
	if spec.App.Driver != core.DriverDocker || spec.App.Preview.Of != "" {
		return nil
	}
	if spec.Folders, err = s.st.HostFolders(ctx, spec.App.ID); err != nil {
		return err
	}
	if slices.ContainsFunc(spec.Folders, func(f core.HostFolder) bool { return f.ServerID != spec.App.ServerID }) {
		return errFolderElsewhere
	}
	return besides(spec.Folders, spec.Volumes)
}

func (s *Service) putFolders(c *gin.Context) {
	app, p, ok := s.app(c, core.LevelManage)
	if !ok {
		return
	}
	var b struct {
		Items []struct {
			Folder   string `json:"folder"`
			Path     string `json:"path"`
			ReadOnly *bool  `json:"readOnly"`
		} `json:"items"`
	}
	if !httpx.Bind(c, &b) {
		return
	}
	if b.Items == nil {
		httpx.Fail(c, errNoList)
		return
	}
	folders := make([]core.HostFolder, len(b.Items))
	for i, f := range b.Items {
		folders[i] = core.HostFolder{Folder: f.Folder, Path: f.Path, ReadOnly: f.ReadOnly == nil || *f.ReadOnly}
	}
	ctx := c.Request.Context()
	changed, err := s.saveFolders(ctx, app.ID, folders)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	if changed {
		s.o.Audit.Record(ctx, p, "app.folders", "app", app.ID, map[string]any{"name": app.Name, "folders": folders})
	}
	httpx.OK(c, gin.H{"items": folders, "needsDeploy": changed})
}

func (s *Service) saveFolders(ctx context.Context, appID string, now []core.HostFolder) (changed bool, err error) {
	// The app must not move or get copies between the look at it and the change.
	l := s.lane(appID)
	if err := s.acquireIdle(ctx, l); err != nil {
		return false, err
	}
	defer s.release(l)
	s.saving.Lock()
	defer s.saving.Unlock()
	app, err := s.st.App(ctx, appID)
	if err != nil {
		return false, err
	}
	if len(now) > 0 {
		if err := s.lookFolders(ctx, app, now); err != nil {
			return false, err
		}
	}
	old, err := s.st.HostFolders(ctx, appID)
	if err != nil {
		return false, err
	}
	slices.SortFunc(now, func(a, b core.HostFolder) int { return strings.Compare(a.Path, b.Path) })
	if slices.Equal(old, now) {
		return false, nil
	}
	return true, s.st.SetHostFolders(ctx, appID, now)
}

// lookFolders checks folders for an app and notes what they are now.
func (s *Service) lookFolders(ctx context.Context, app core.App, folders []core.HostFolder) error {
	switch {
	case app.Driver == core.DriverProcess:
		return errFolderProcess
	case app.Driver != core.DriverDocker:
		return errFolderCompose
	case app.Preview.Of != "":
		return errFolderPreview
	}
	if err := checkFolders(folders); err != nil {
		return err
	}
	if err := foldersFit(app, folders); err != nil {
		return err
	}
	vols, err := s.st.Volumes(ctx, app.ID)
	if err != nil {
		return err
	}
	if err := besides(folders, vols); err != nil {
		return err
	}
	if err := checkCodeFolder(app, asVolumes(folders)); err != nil {
		return err
	}
	files, err := s.st.ConfigFiles(ctx, app.ID)
	if err != nil {
		return err
	}
	for _, f := range files {
		if err := apart(nil, asVolumes(folders), f.Path); err != nil {
			return err
		}
	}
	drv, err := s.driver(ctx, app.Place())
	if err != nil {
		return err
	}
	look, ok := drv.(core.FolderLooker)
	if !ok {
		return errOnlyContainers
	}
	for i := range folders {
		f := &folders[i]
		if f.SeenFolder, err = look.LookFolder(ctx, f.Folder); err != nil {
			return err
		}
		f.ServerID = app.ServerID
	}
	return nil
}
