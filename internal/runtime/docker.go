package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	goruntime "runtime"
	"sync"
	"time"

	"github.com/boracomet/gocker/internal/core"
)

// DockerOptions configures NewDocker.
type DockerOptions struct {
	// Host is the engine's address, like DOCKER_HOST. Empty = DOCKER_HOST, then the usual places.
	Host string
	// Dir keeps the random name of this panel, which marks its containers. Without it every panel
	// on the same engine shares one name.
	Dir string
	// Logins returns the sign-ins for registries with private images; nil when there are none.
	Logins func(ctx context.Context) []Login

	// The rest is for an engine on another machine. Dial replaces Host and reaches that engine. Panel returns the name
	// this panel already goes by, so that images and storage are known on every machine. Forward turns an address on
	// that machine into one that works here.
	Dial    func(ctx context.Context) (net.Conn, error)
	Panel   func() (string, error)
	Forward func(addr string) string
	Socket  func() string                                                     // of that engine, on its own machine
	Look    func(ctx context.Context, folder string) (core.SeenFolder, error) // at a folder there; fs.ErrNotExist when it is missing

	// Store holds a second copy of the panel's name, for a damaged file. It may be nil.
	Store interface {
		Setting(ctx context.Context, key string, v any) (bool, error)
		SetSetting(ctx context.Context, key string, v any) error
	}
}

// Docker runs apps in containers, with Docker or anything that speaks its API.
type Docker struct {
	opts      DockerOptions
	sampleGap time.Duration                    // between the two readings a first CPU figure needs
	cli       func(ctx context.Context) string // finds a docker command with BuildKit, "" = none

	mu       sync.Mutex
	eng      *engine
	bound    string // the engine used first; a panel never moves to another one by itself
	failure  error
	failedAt time.Time
	state    *panelState
	buildx   string // path of a docker command with buildx, once found

	helpers map[string]bool // helper containers this program works with right now, by ID

	netLock chan struct{}        // holds one token; unlike with a mutex, waiting for it can be given up
	asked   map[string]time.Time // when the network of a room was needed last, by its name; guarded by netLock
	fronts  chan struct{}        // the same, for whoever changes the front
	statsMu sync.Mutex
	stats   map[string]statsEntry
}

var _ core.Driver = (*Docker)(nil)

// NewDocker returns the driver. It connects when it is first used and keeps trying after that.
func NewDocker(o DockerOptions) *Docker {
	d := &Docker{opts: o, sampleGap: 500 * time.Millisecond, netLock: make(chan struct{}, 1), asked: map[string]time.Time{}, fronts: make(chan struct{}, 1), stats: map[string]statsEntry{}, helpers: map[string]bool{}}
	d.cli = d.findBuildx
	return d
}

// Name returns core.DriverDocker.
func (d *Docker) Name() string { return core.DriverDocker }

// panelState is kept in <Dir>/docker.json.
type panelState struct {
	Panel string `json:"panel"`
	// Pulled lists images this panel downloaded. Only those may be deleted later: the others belong to the person.
	Pulled []string `json:"pulled"`
	// Tags holds the names these downloads also got, such as nginx:1.29. An image stays as long as one is left.
	Tags map[string][]string `json:"tags,omitempty"`
	// Bases lists what a name in a FROM line stood for, the newest last.
	Bases map[string][]string `json:"bases,omitempty"`
}

const sharedPanel = "default"

// loadState must be called with d.mu held.
func (d *Docker) loadState() (*panelState, error) {
	if d.state != nil {
		return d.state, nil
	}
	if d.opts.Dir == "" {
		d.state = &panelState{Panel: sharedPanel}
		return d.state, nil
	}
	name := d.secondName()
	if d.opts.Panel != nil {
		var err error
		if name, err = d.opts.Panel(); err != nil {
			return nil, err
		}
	}
	raw, err := os.ReadFile(d.stateFile())
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, errPanelFile.With(err)
	}
	var st panelState
	if err == nil {
		if err := json.Unmarshal(raw, &st); err != nil || !idPattern.MatchString(st.Panel) {
			// Making up a new name would orphan every running app.
			if st = (panelState{Panel: name}); name == "" {
				return nil, errPanelFile.With(errors.New("docker.json has no valid panel name"))
			}
			slog.Warn("docker: docker.json was damaged and is written again", "file", d.stateFile())
			if err := d.saveState(&st); err != nil {
				return nil, errPanelFile.With(err)
			}
		}
	} else {
		st.Panel = core.NewID("pnl")
		if err := d.saveState(&st); err != nil {
			return nil, errPanelFile.With(err)
		}
	}
	if d.opts.Panel != nil {
		st.Panel = name
	} else if d.opts.Store != nil && st.Panel != name {
		if err := d.opts.Store.SetSetting(context.Background(), settingPanel, st.Panel); err != nil {
			slog.Warn("docker: no second copy of the panel's name", "err", err)
		}
	}
	d.state = &st
	return d.state, nil
}

const settingPanel = "docker.panel"

// secondName reads the panel's name from the database, "" when that does not know it.
func (d *Docker) secondName() (name string) {
	if d.opts.Store == nil {
		return ""
	}
	if _, err := d.opts.Store.Setting(context.Background(), settingPanel, &name); err != nil || !idPattern.MatchString(name) {
		return ""
	}
	return name
}

// PanelName is what this panel marks its containers with.
func (d *Docker) PanelName() (string, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	st, err := d.loadState()
	if err != nil {
		return "", err
	}
	return st.Panel, nil
}

func (d *Docker) stateFile() string { return filepath.Join(d.opts.Dir, "docker.json") }

func (d *Docker) saveState(st *panelState) error {
	if d.opts.Dir == "" {
		return nil
	}
	return writeJSON(d.stateFile(), st)
}

// writeJSON replaces a small private file in one step.
func writeJSON(name string, v any) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(name), 0o700); err != nil {
		return err
	}
	tmp := name + ".tmp"
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(raw)
	if err == nil {
		err = f.Sync() // or a power cut can leave an empty file under the name
	}
	if err = errors.Join(err, f.Close()); err != nil {
		return err
	}
	return os.Rename(tmp, name)
}

// remember changes the state and saves it.
func (d *Docker) remember(change func(*panelState)) {
	d.mu.Lock()
	defer d.mu.Unlock()
	st, err := d.loadState()
	if err != nil {
		return
	}
	change(st)
	if err := d.saveState(st); err != nil {
		slog.Warn("docker: could not remember a downloaded image", "err", err)
	}
}

// look reads the state.
func (d *Docker) look(read func(*panelState)) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if st, err := d.loadState(); err == nil {
		read(st)
	}
}

// connect returns a working engine and this panel's name. A failure is remembered for two seconds,
// so that many callers do not each try every address.
func (d *Docker) connect(ctx context.Context) (*engine, string, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	st, err := d.loadState()
	if err != nil {
		return nil, "", err
	}
	if d.eng != nil {
		return d.eng, st.Panel, nil
	}
	if d.failure != nil && time.Since(d.failedAt) < 2*time.Second {
		return nil, "", d.failure
	}
	var failure error = fs.ErrNotExist
	for _, host := range d.hosts() {
		var e *engine
		var err error
		if d.opts.Dial != nil {
			e = engineOver(host, d.opts.Dial)
		} else {
			e, err = newEngine(host)
		}
		if err == nil {
			err = e.probe(ctx)
		}
		if err == nil {
			e.down = func() { d.forget(e) }
			d.eng, d.bound, d.failure = e, host, nil
			return e, st.Panel, nil
		}
		if ctx.Err() != nil {
			return nil, "", ctx.Err()
		}
		if errors.Is(failure, fs.ErrNotExist) { // the first engine that is there but does not work tells the most
			failure = err
		}
	}
	d.failure, d.failedAt = unavailable(explain(failure, goruntime.GOOS, findDocker() != "")).With(failure), time.Now()
	return nil, "", d.failure
}

func (d *Docker) forget(e *engine) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.eng == e {
		d.eng = nil
	}
}

// Bound returns the address of the engine that answered first, or "". The panel stays with it until it starts again.
func (d *Docker) Bound() string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.bound
}

func (d *Docker) hosts() []string {
	switch {
	case d.opts.Dial != nil:
		return []string{farHost}
	case d.bound != "":
		return []string{d.bound}
	case d.opts.Host != "":
		return []string{d.opts.Host}
	case os.Getenv("DOCKER_HOST") != "":
		return []string{os.Getenv("DOCKER_HOST")}
	}
	home, _ := os.UserHomeDir()
	return usualHosts(goruntime.GOOS, home, os.Getenv("XDG_RUNTIME_DIR"))
}

// usualHosts lists where Docker Desktop, OrbStack, Colima, Rancher Desktop and Podman listen.
func usualHosts(goos, home, runtimeDir string) []string {
	if goos == "windows" {
		return []string{"npipe:////./pipe/docker_engine", "npipe:////./pipe/podman-machine-default"}
	}
	sockets := []string{"/var/run/docker.sock"}
	if home != "" {
		for _, s := range []string{"/.docker/run/docker.sock", "/.orbstack/run/docker.sock", "/.colima/default/docker.sock", "/.rd/docker.sock"} {
			sockets = append(sockets, home+s)
		}
	}
	if runtimeDir != "" {
		sockets = append(sockets, runtimeDir+"/docker.sock", runtimeDir+"/podman/podman.sock")
	}
	sockets = append(sockets, "/run/podman/podman.sock", "/var/run/podman/podman.sock")
	for i := range sockets {
		sockets[i] = "unix://" + sockets[i]
	}
	return sockets
}

// Status tells whether containers can be used and, when not, what to do.
func (d *Docker) Status(ctx context.Context) core.DriverStatus {
	st := core.DriverStatus{Name: core.DriverDocker, Engine: "Docker"}
	e, _, err := d.connect(ctx)
	if err == nil {
		// Ask again: the engine may have been stopped since the last request.
		if err = e.probeAgain(ctx); err != nil {
			d.forget(e)
			err = unavailable(explain(err, goruntime.GOOS, true)).With(err)
		}
	}
	if err == nil {
		if e.podman {
			st.Engine = "Podman"
		}
		st.Available, st.Version = true, e.version
		return st
	}
	if errors.Is(err, errPanelFile) {
		st.Problem = errPanelFile.Message
		return st
	}
	h := explain(err, goruntime.GOOS, findDocker() != "")
	st.Problem, st.Fix, st.HelpURL, st.State = h.problem, h.fix, h.url, h.state
	return st
}

// probeAgain checks a connected engine without changing it: others may be using it right now.
func (e *engine) probeAgain(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, probeTime)
	defer cancel()
	res, err := e.do(ctx, "GET", "/_ping", nil, nil, "")
	if err != nil {
		return err
	}
	return res.Body.Close()
}

// help explains to a person why containers cannot be used.
type help struct {
	problem, fix core.Text
	url          string
	state        string
}

func unavailable(h help) *core.Error {
	return core.Unavailable(codeUnavailable, core.Join(" ", h.problem, h.fix))
}

const codeUnavailable = "containers_unavailable"

// told finds what the connection to another machine said about itself, inside of what we made of it.
func told(err error) *core.Error {
	var e *core.Error
	for errors.As(err, &e) {
		if e.Code != codeUnavailable {
			return e
		}
		err = e.Err
	}
	return nil
}

func explain(err error, goos string, installed bool) help {
	where := map[string]string{
		"darwin":  "https://docs.docker.com/desktop/setup/install/mac-install/",
		"windows": "https://docs.docker.com/desktop/setup/install/windows-install/",
		"freebsd": "https://podman.io/docs/installation",
	}[goos]
	if where == "" {
		where = "https://docs.docker.com/engine/install/"
	}
	if e := told(err); e != nil {
		return help{problem: e.Message}
	}
	switch {
	case errors.Is(err, errRemoteEngine):
		return help{core.T("The DOCKER_HOST setting points to another machine, or to an address Gocker cannot use.", "DOCKER_HOST ayarı başka bir makineyi ya da Gocker'ın kullanamadığı bir adresi gösteriyor."),
			core.T("Gocker needs Docker on the same machine. Remove DOCKER_HOST and restart Gocker.", "Gocker, Docker'ın aynı makinede olmasını gerektirir. DOCKER_HOST ayarını kaldırıp Gocker'ı yeniden başlatın."), where, ""}
	case errors.Is(err, errWindowsContainers):
		return help{core.T("Docker is set to Windows containers.", "Docker, Windows konteynerlerine ayarlı."),
			core.T("Right-click the Docker icon next to the clock and choose “Switch to Linux containers”.", "Saatin yanındaki Docker simgesine sağ tıklayıp “Switch to Linux containers” seçeneğini seçin."), where, ""}
	case errors.Is(err, errOldEngine):
		return help{core.T("The installed Docker version is too old.", "Kurulu Docker sürümü çok eski."),
			core.T("Update Docker and try again.", "Docker'ı güncelleyip tekrar deneyin."), where, ""}
	case errors.Is(err, fs.ErrPermission) && goos == "windows":
		return help{core.T("Docker is running, but Gocker is not allowed to use it.", "Docker çalışıyor ama Gocker'ın onu kullanma izni yok."),
			core.T("Add your Windows user to the “docker-users” group, sign out of Windows and in again.", "Windows kullanıcınızı “docker-users” grubuna ekleyin, ardından Windows oturumunu kapatıp yeniden açın."), where, ""}
	case errors.Is(err, fs.ErrPermission):
		return help{core.T("Docker is running, but Gocker is not allowed to use it.", "Docker çalışıyor ama Gocker'ın onu kullanma izni yok."),
			core.T("Add the user that runs Gocker to the “docker” group (sudo usermod -aG docker <user>) and restart Gocker.", "Gocker'ı çalıştıran kullanıcıyı “docker” grubuna ekleyin (sudo usermod -aG docker <kullanıcı>) ve Gocker'ı yeniden başlatın."),
			"https://docs.docker.com/engine/install/linux-postinstall/", ""}
	}
	missing := errors.Is(err, fs.ErrNotExist) && !installed
	switch goos {
	case "darwin":
		if missing {
			return help{core.T("Docker is not installed on this Mac.", "Bu Mac'te Docker kurulu değil."),
				core.T("Install Docker Desktop or OrbStack and open it once.", "Docker Desktop ya da OrbStack kurun ve bir kez açın."), where, core.EngineMissing}
		}
		return help{core.T("Docker is installed but not running.", "Docker kurulu ama çalışmıyor."),
			core.T("Open Docker Desktop or OrbStack and wait until it says it is running.", "Docker Desktop'ı ya da OrbStack'i açın ve çalıştığını söyleyene kadar bekleyin."), where, core.EngineStopped}
	case "windows":
		if missing {
			return help{core.T("Docker is not installed on this computer.", "Bu bilgisayarda Docker kurulu değil."),
				core.T("Install Docker Desktop and open it once.", "Docker Desktop'ı kurun ve bir kez açın."), where, core.EngineMissing}
		}
		return help{core.T("Docker is installed but not running.", "Docker kurulu ama çalışmıyor."),
			core.T("Open Docker Desktop and wait until it says it is running.", "Docker Desktop'ı açın ve çalıştığını söyleyene kadar bekleyin."), where, core.EngineStopped}
	case "freebsd":
		return help{core.T("No container engine answers on this machine.", "Bu makinede yanıt veren bir konteyner motoru yok."),
			core.T("Install Podman and start its service (service podman_service start), or run apps directly on this machine without containers.", "Podman'ı kurup hizmetini başlatın (service podman_service start) ya da uygulamaları konteyner olmadan doğrudan bu makinede çalıştırın."), where, ""}
	}
	if missing {
		return help{core.T("Docker is not installed on this server.", "Bu sunucuda Docker kurulu değil."),
			core.T("Install Docker by following the guide for your Linux version, then come back here.", "Linux sürümünüze uygun kılavuzu izleyerek Docker'ı kurun, sonra buraya dönün."), where, core.EngineMissing}
	}
	return help{core.T("Docker is installed but not running.", "Docker kurulu ama çalışmıyor."),
		core.T("Start it with: sudo systemctl start docker", "Şu komutla başlatın: sudo systemctl start docker"), where, core.EngineStopped}
}
