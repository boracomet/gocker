package deploy

import (
	"context"
	"path"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/gin-gonic/gin"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/httpx"
)

// Files that people write in the panel and the app finds in itself, such as nginx.conf. They are put into every new
// version before it starts, so neither the image nor the code has to change for them.

const (
	maxConfigs    = 20
	maxConfigSize = 256 << 10
)

// dockerFiles are written by the engine itself, whatever lies there.
var dockerFiles = map[string]bool{"/etc/hosts": true, "/etc/hostname": true, "/etc/resolv.conf": true}

type configItem struct {
	Path    string  `json:"path"`
	Content *string `json:"content"` // null keeps the old one
	Secret  bool    `json:"secret"`
}

func (s *Service) getConfigs(c *gin.Context) {
	app, _, ok := s.app(c, core.LevelManage)
	if !ok {
		return
	}
	files, err := s.st.ConfigFiles(c.Request.Context(), app.ID)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	for i := range files {
		if files[i].Secret {
			files[i].Content = ""
		}
	}
	httpx.OK(c, gin.H{"items": files})
}

func (s *Service) putConfigs(c *gin.Context) {
	app, p, ok := s.app(c, core.LevelManage)
	if !ok {
		return
	}
	if app.Driver == core.DriverCompose {
		httpx.Fail(c, core.Conflict("in_compose_file", core.T(
			"The files of this app are described in its compose file, under configs. Change them there.",
			"Bu uygulamanın dosyaları compose dosyasında, configs altında yazılı. Orada değiştirin.")))
		return
	}
	if err := onHost(p, app); err != nil {
		httpx.Fail(c, err) // a file can take the place of the program
		return
	}
	var b struct {
		Items []configItem `json:"items"`
	}
	if !httpx.Bind(c, &b) {
		return
	}
	if b.Items == nil {
		httpx.Fail(c, errNoList)
		return
	}
	ctx := c.Request.Context()
	changed, err := s.saveConfigs(ctx, app, b.Items)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	if len(changed) > 0 {
		s.o.Audit.Record(ctx, p, "app.configs", "app", app.ID, map[string]any{"name": app.Name, "files": changed}) // names only
	}
	httpx.OK(c, gin.H{"needsDeploy": len(changed) > 0})
}

// saveConfigs replaces the files of an app and names those that are different now.
func (s *Service) saveConfigs(ctx context.Context, app core.App, items []configItem) (changed []string, err error) {
	s.saving.Lock()
	defer s.saving.Unlock()
	old, err := s.st.ConfigFiles(ctx, app.ID)
	if err != nil {
		return nil, err
	}
	before := map[string]core.ConfigFile{}
	for _, f := range old {
		before[f.Path] = f
	}
	vols, err := s.st.Volumes(ctx, app.ID)
	if err != nil {
		return nil, err
	}
	if len(items) > maxConfigs {
		return nil, core.Bad("path", "too_many_files", core.Tf("An app can have at most %d files here.", "Bir uygulamanın burada en fazla %d dosyası olabilir.", maxConfigs))
	}
	files := make([]core.ConfigFile, 0, len(items))
	for _, f := range items {
		now := core.ConfigFile{Path: f.Path, Secret: f.Secret}
		if now.Path, err = checkConfigPath(app.Driver, f.Path); err != nil {
			return nil, err
		}
		if err := apart(files, vols, now.Path); err != nil {
			return nil, err
		}
		was, known := before[now.Path]
		switch {
		case f.Content != nil:
			now.Content = *f.Content
		case known && (f.Secret || !was.Secret):
			now.Content = was.Content
		default: // new, or a secret that would become readable
			return nil, core.Bad("content", "missing_content", core.Tf("Please type what is in %s.", "Lütfen %s dosyasının içeriğini yazın.", cut(now.Path, 80)))
		}
		if len(now.Content) > maxConfigSize || !utf8.ValidString(now.Content) || strings.ContainsRune(now.Content, 0) {
			return nil, core.Bad("content", "bad_content", core.Tf("A file here is text and has at most %d KB.", "Buradaki bir dosya metindir ve en fazla %d KB olabilir.", maxConfigSize>>10))
		}
		files = append(files, now)
		if !known || was != now {
			changed = append(changed, now.Path)
		}
		delete(before, now.Path)
	}
	for name := range before { // removed
		changed = append(changed, name)
	}
	if len(changed) == 0 {
		return nil, nil
	}
	slices.Sort(changed)
	return changed, s.st.SetConfigFiles(ctx, app.ID, files)
}

// checkConfigPath returns the tidy form of a path. In a container it is a full one, or begins in the folder the app
// runs in. Without a container only the second kind belongs to the app.
func checkConfigPath(driver, p string) (string, error) {
	p = strings.TrimSpace(p)
	folder := strings.HasSuffix(p, "/")
	if p == "" || folder || len(p) > maxPath || !utf8.ValidString(p) || hasControl(p) || strings.ContainsAny(p, `\:`) || climbs(p) || path.Clean(p) == "." {
		return "", core.Bad("path", "bad_file_path", core.T(
			"Write where the app looks for the file, with its name, for example /etc/nginx/nginx.conf or config/app.toml.",
			"Uygulamanın dosyayı aradığı yeri adıyla birlikte yazın, örneğin /etc/nginx/nginx.conf ya da config/app.toml."))
	}
	p = path.Clean(p)
	if p[0] != '/' {
		return p, nil
	}
	if driver == core.DriverProcess {
		return "", core.Bad("path", "outside_app", core.T(
			"This app runs without a container, so its files can only be in its own folder. Write for example config/app.toml, without a / at the start.",
			"Bu uygulama konteynersiz çalışıyor, bu yüzden dosyaları yalnızca kendi klasöründe olabilir. Başına / koymadan yazın, örneğin config/app.toml."))
	}
	if systemFolders[p] || dockerFiles[p] || below(p, "/proc") || below(p, "/sys") || below(p, "/dev") {
		return "", core.Bad("path", "system_file", core.Tf("%s belongs to the system and cannot be written here.", "%s sisteme ait, buraya yazılamaz.", p))
	}
	return p, nil
}

// apart refuses a file that is there twice, is also a folder of another one, or lies in storage: there it would stay
// after it was deleted here.
func apart(files []core.ConfigFile, vols []core.Volume, p string) error {
	for _, f := range files {
		if below(p, f.Path) || below(f.Path, p) {
			return core.Bad("path", "double_file", core.Tf("%s is here twice, or is a file and a folder at the same time.", "%s burada iki kez var ya da aynı anda hem dosya hem klasör.", p))
		}
	}
	for _, v := range vols {
		if below(p, v.Path) || below(v.Path, p) {
			return core.Bad("path", "file_in_storage", core.Tf(
				"%s lies in the storage folder %s. Put the file somewhere else.",
				"%s, %s depolama klasörünün içinde kalıyor. Dosyayı başka bir yere koyun.", p, v.Path))
		}
	}
	return nil
}

// withFiles adds what people wrote here to the description of a version that is about to start.
func (s *Service) withFiles(ctx context.Context, spec core.InstanceSpec) (core.InstanceSpec, error) {
	if spec.App.Driver == core.DriverCompose {
		return spec, nil
	}
	var err error
	spec.Files, err = s.st.ConfigFiles(ctx, spec.App.ID)
	return spec, err
}
