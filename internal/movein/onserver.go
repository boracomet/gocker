package movein

import (
	"cmp"
	"context"
	"io"
	"net"
	"path"
	"slices"
	"strconv"
	"strings"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/lazyre"
)

// Engine is what this package needs from the engine of this machine.
type Engine interface {
	Neighbors(ctx context.Context) ([]core.Neighbor, error)
	NeighborServices(ctx context.Context) ([]core.NeighborService, error)
	AskNeighbor(ctx context.Context, id string, stdin io.Reader, cmd ...string) (string, error)
	ReadNeighborFile(ctx context.Context, id, path string) ([]byte, error)
}

// Found is another panel on this machine.
type Found struct {
	Panel   string
	Version string // "" when it does not say
	Address string // where its API answers this machine

	Own, OwnServices     []string // containers and Swarm services of the panel itself, without its web server
	Proxy, ProxyServices []string // the same for its web server on 80 and 443
	Certs                CertPlace
	Problem              core.Text // why it cannot be converted right now

	database string // the container that keeps its data
	asks     string // the container in which it runs
	login    [2]string
}

// CertPlace is the file in which a web server keeps its certificates. Container is "" when there is none.
type CertPlace struct{ Container, Path string }

// Find looks for Coolify and Dokploy among the containers of this machine.
func Find(ctx context.Context, e Engine) ([]Found, error) {
	all, err := e.Neighbors(ctx)
	if err != nil {
		return nil, err
	}
	services, err := e.NeighborServices(ctx)
	if err != nil {
		return nil, err
	}
	var out []Found
	if f, ok := findCoolify(all); ok {
		out = append(out, f)
	}
	if f, ok := findDokploy(all, services); ok {
		out = append(out, f)
	}
	for n := range out {
		f := &out[n]
		if f.Problem.IsZero() && f.Version == "" {
			f.Version = version(ctx, e, *f)
		}
	}
	return out, nil
}

var (
	coolifyOwn = []string{"coolify", "coolify-realtime", "coolify-sentinel", "coolify-redis", "coolify-db"} // in the order in which they are stopped
	dokployOwn = []string{"dokploy", "dokploy-monitoring", "dokploy-redis", "dokploy-postgres"}
)

// Gone tells whether nothing of a panel is left on this machine. While it replaces itself by a newer version its main
// container is away for a moment, but its database stays.
func Gone(ctx context.Context, e Engine, panel string) (bool, error) {
	own := dokployOwn
	if panel == Coolify {
		own = coolifyOwn
	}
	all, err := e.Neighbors(ctx)
	if err != nil {
		return false, err
	}
	services, err := e.NeighborServices(ctx)
	if err != nil {
		return false, err
	}
	return !slices.ContainsFunc(all, func(n core.Neighbor) bool { return slices.Contains(own, cmp.Or(n.Service, n.Name)) }) &&
		!slices.ContainsFunc(services, func(s core.NeighborService) bool { return slices.Contains(own, s.Name) }), nil
}

func findCoolify(all []core.Neighbor) (Found, bool) {
	f := Found{Panel: Coolify}
	named := func(name string) *core.Neighbor {
		if n := slices.IndexFunc(all, func(n core.Neighbor) bool { return n.Name == name && n.Service == "" }); n >= 0 {
			return &all[n]
		}
		return nil
	}
	main := named("coolify")
	if main == nil || !strings.Contains(main.Image, "coolify") {
		return f, false
	}
	for _, name := range coolifyOwn {
		if named(name) != nil {
			f.Own = append(f.Own, name)
		}
	}
	for _, n := range all { // the web server can have a helper beside it
		if n.Name == "coolify-proxy" {
			f.Proxy = append(f.Proxy, n.Name)
			f.Certs.of(n)
		} else if strings.HasPrefix(n.Name, "coolify-proxy-") { // nobody has to wait for its end while the sites are away
			f.Own = append(f.Own, n.Name)
		}
	}
	f.asks, f.Version, f.Address = main.ID, tagVersion(main.Image), address(*main, 8080, 8000)
	switch db := named("coolify-db"); {
	case !main.Running || (db != nil && !db.Running):
		f.Problem = notRunning("Coolify")
	case db != nil:
		f.database = db.ID
	}
	return f, true
}

func findDokploy(all []core.Neighbor, services []core.NeighborService) (Found, bool) {
	f := Found{Panel: Dokploy}
	var main, db *core.Neighbor
	for n := range all {
		c := &all[n]
		name := cmp.Or(c.Service, c.Name)
		if (name == "dokploy" && strings.Contains(c.Image, "dokploy")) && (main == nil || c.Running) {
			main = c
		}
		if name == "dokploy-postgres" && (db == nil || c.Running) {
			db = c
		}
		if name == "dokploy-traefik" && (f.Certs.Container == "" || c.Running) {
			f.Certs = CertPlace{}
			f.Certs.of(*c)
		}
	}
	there := main != nil
	for _, name := range dokployOwn {
		if slices.ContainsFunc(services, func(s core.NeighborService) bool { return s.Name == name }) {
			f.OwnServices = append(f.OwnServices, name)
			there = there || name == "dokploy"
		} else if slices.ContainsFunc(all, func(n core.Neighbor) bool { return n.Name == name && n.Service == "" }) {
			f.Own = append(f.Own, name)
		}
	}
	if !there {
		return f, false
	}
	if slices.ContainsFunc(services, func(s core.NeighborService) bool { return s.Name == "dokploy-traefik" }) {
		f.ProxyServices = []string{"dokploy-traefik"}
	}
	if slices.ContainsFunc(all, func(n core.Neighbor) bool { return n.Name == "dokploy-traefik" && n.Service == "" }) {
		f.Proxy = []string{"dokploy-traefik"}
	}
	switch {
	case main == nil || !main.Running || (db != nil && !db.Running):
		f.Problem = notRunning("Dokploy")
		return f, true
	case main.Service != "" && len(f.OwnServices) == 0:
		f.Problem = core.T(
			"This machine is only a helper in a group of machines. Install Gocker on the machine that leads the group.",
			"Bu makine, bir makine grubunda yalnızca yardımcı. Gocker'ı gruba yöneten makineye kurun.")
	}
	f.asks, f.Version, f.Address = main.ID, tagVersion(main.Image), address(*main, 3000, 3000)
	if db != nil {
		f.database, f.login = db.ID, [2]string{cmp.Or(db.Env["POSTGRES_USER"], "dokploy"), cmp.Or(db.Env["POSTGRES_DB"], db.Env["POSTGRES_USER"], "dokploy")}
	}
	return f, true
}

func notRunning(panel string) core.Text {
	return core.Tf("%s is on this machine, but parts of it are stopped. Start it first: Gocker asks it for your apps.",
		"%s bu makinede var ama bazı bölümleri durmuş. Önce onu başlatın: Gocker uygulamalarınızı ona sorar.", panel)
}

// of finds the certificates of a web server. Only Traefik keeps them in one file that we can read.
func (p *CertPlace) of(n core.Neighbor) {
	if p.Container != "" || !strings.Contains(n.Image, "traefik") {
		return
	}
	for _, arg := range n.Command {
		if at := strings.Index(arg, ".acme.storage="); at >= 0 {
			*p = CertPlace{n.Name, arg[at+len(".acme.storage="):]}
			return
		}
	}
	for _, m := range n.Mounts {
		switch m.Path {
		case "/traefik":
			*p = CertPlace{n.Name, "/traefik/acme.json"}
		case "/etc/dokploy/traefik/dynamic", "/etc/dokploy/traefik", "/etc/dokploy":
			*p = CertPlace{n.Name, "/etc/dokploy/traefik/dynamic/acme.json"}
		}
	}
}

// address is where this machine reaches a port of a container. usual is the port people publish it on.
func address(n core.Neighbor, port, usual int) string {
	at := func(host string, port int) string { return "http://" + net.JoinHostPort(host, strconv.Itoa(port)) }
	for _, p := range n.Ports {
		if p.Port != port || p.HostPort == 0 || p.Protocol == "udp" {
			continue
		}
		if ip := net.ParseIP(p.HostIP); ip != nil && !ip.IsUnspecified() && !ip.IsLoopback() {
			return at(p.HostIP, p.HostPort)
		}
		return at("127.0.0.1", p.HostPort)
	}
	// Somebody closed the port. An ordinary network is open to this machine all the same, one of Swarm is not.
	if n.Service == "" {
		for _, name := range slices.Sorted(keysOf(n.Networks)) {
			if ip := n.Networks[name]; ip != "" {
				return at(ip, port)
			}
		}
	}
	return at("127.0.0.1", usual)
}

var (
	versionTag  = lazyre.New(`:v?(\d+\.\d[0-9A-Za-z.-]*)(?:@|$)`)
	versionFile = lazyre.New(`["']?(?:version|coolify)["']?\s*(?::|=>)\s*["']v?(\d+\.\d[0-9A-Za-z.-]*)["']`)
)

func tagVersion(image string) string {
	if m := versionTag.FindStringSubmatch(image); m != nil {
		return m[1]
	}
	return ""
}

// version looks into the files of a panel whose image is just called "latest".
func version(ctx context.Context, e Engine, f Found) string {
	files := []string{"/app/package.json"}
	if f.Panel == Coolify {
		files = []string{"/var/www/html/release.json", "/var/www/html/config/constants.php"}
	}
	for _, name := range files {
		if raw, err := e.ReadNeighborFile(ctx, f.asks, name); err == nil {
			if m := versionFile.FindSubmatch(raw); m != nil {
				return string(m[1])
			}
		}
	}
	return ""
}

// Copy is storage that an app takes along.
type Copy struct {
	From   core.NeighborMount
	Volume string // its name in the new app, compose.FilesStore for files beside a compose file
	Into   string // the folder in that volume, "" for the volume itself
}

// Holding is an item together with what really runs of it on this machine.
type Holding struct {
	Item
	Old      []core.Neighbor        // its containers
	Services []core.NeighborService // its Swarm services
	Main     string                 // ID of the container whose image an app or a database takes over
	Adopt    map[string]string      // the same for a compose project, by service
	Copies   []Copy
	Reaches  []core.Text // what it reaches on the machine itself: a person has to agree
	Built    bool        // its image was made on this machine and may be nowhere else

	live []core.Neighbor // its containers without previews, the newest that runs first
	told Item            // as the old panel described it
	near []core.Neighbor
	apps []core.NeighborService
}

// Idle tells whether nothing of it runs in the old panel. Somebody may have stopped it for a reason.
func (h Holding) Idle() bool {
	return !slices.ContainsFunc(h.Old, func(n core.Neighbor) bool { return n.Running }) &&
		!slices.ContainsFunc(h.Services, func(s core.NeighborService) bool { return s.Replicas > 0 })
}

// OnServer compares what the old panel told with what really runs, and makes every item like the latter.
func OnServer(items []Item, neighbors []core.Neighbor, services []core.NeighborService) []Holding {
	out := make([]Holding, 0, len(items))
	for _, i := range items {
		out = append(out, hold(i, neighbors, services))
	}
	return out
}

func hold(i Item, neighbors []core.Neighbor, services []core.NeighborService) Holding {
	h := Holding{Item: i, told: i, near: neighbors, apps: services}
	h.Notes, h.Env, h.Volumes, h.Files = slices.Clone(i.Notes), slices.Clone(i.Env), slices.Clone(i.Volumes), slices.Clone(i.Files)
	h.Domains = slices.Clone(i.Domains)
	h.forget(noteProject) // on the same machine its storage comes along, and from another one it cannot come at all
	if i.Server != "" {
		h.Blocked = core.Tf("It runs on another machine, “%s”. Only apps on this machine can be taken over.",
			"Başka bir makinede çalışıyor: “%s”. Yalnızca bu makinedeki uygulamalar devralınabilir.", i.Server)
		return h
	}
	if i.Host == "" {
		return h
	}
	var live []core.Neighbor // without previews of change requests
	for _, s := range services {
		mine, preview := i.owns(core.Neighbor{Service: s.Name, Labels: s.Labels})
		if !mine {
			continue
		}
		h.Services = append(h.Services, s)
		if s.Replicas > 0 && !preview && !s.Global && !slices.ContainsFunc(neighbors, func(n core.Neighbor) bool { return n.Service == s.Name }) {
			h.Blocked = core.T(
				"It runs on another machine of the group, or could not start on this one. Bring it to this machine in the old panel first.",
				"Gruptaki başka bir makinede çalışıyor ya da bu makinede başlayamadı. Önce eski panelde onu bu makineye getirin.")
		}
	}
	for _, n := range neighbors {
		mine, preview := i.owns(n)
		// Swarm leaves the containers of earlier versions lying around.
		if !mine || (n.Service != "" && !n.Running && slices.ContainsFunc(neighbors, func(o core.Neighbor) bool { return o.Service == n.Service && o.Running })) {
			continue
		}
		h.Old = append(h.Old, n)
		if !preview && n.Name != i.Host+"-proxy" {
			live = append(live, n)
		}
	}
	running := func(n core.Neighbor) bool { return n.Running }
	slices.SortStableFunc(live, func(a, b core.Neighbor) int { // the names of newer ones come later
		if a.Running != b.Running {
			return map[bool]int{true: -1, false: 1}[a.Running]
		}
		return strings.Compare(b.Name, a.Name)
	})
	h.live = live
	switch {
	case len(live) == 0 && h.Blocked.IsZero():
		h.note(core.T(
			"It has no container on this machine right now. Its settings come along, but no version that runs and nothing that it stored.",
			"Şu anda bu makinede konteyneri yok. Ayarları gelir, ama çalışan bir sürümü ve depoladığı bir şey gelmez."))
	case len(live) > 0 && !slices.ContainsFunc(live, running):
		h.note(core.T("It is stopped in the old panel right now.", "Şu anda eski panelde durmuş durumda."))
	}
	if h.Kind == KindCompose {
		h.project(live)
	} else if len(live) > 0 {
		h.single(live[0])
	}
	if len(live) == 0 {
		return h
	}
	h.names(live)
	h.ports(live)
	h.shared(neighbors)
	if (h.Kind != KindCompose || len(h.Reaches) == 0) && slices.ContainsFunc(h.Old, open) { // a file that is trusted opens them again
		h.note(notePorts)
	}
	return h
}

func open(n core.Neighbor) bool {
	return slices.ContainsFunc(n.Ports, func(p core.NeighborPort) bool { return p.HostPort > 0 && !strings.HasPrefix(p.HostIP, "127.") })
}

// owns tells whether a container belongs to the item, and whether it only shows a change request.
func (i *Item) owns(n core.Neighbor) (mine, preview bool) {
	l, host := n.Labels, i.Host
	pull := l["coolify.pullRequestId"]
	preview = pull != "" && pull != "0"
	if n.Service != "" {
		// Dokploy shortens the name in front of a preview.
		if strings.HasPrefix(n.Service, "preview-"+host[:min(len(host), 32)]+"-") && i.Kind == KindApp {
			return true, true
		}
		return n.Service == host || l["com.docker.stack.namespace"] == host, preview
	}
	project := l["com.docker.compose.project"]
	switch {
	case n.Name == host || n.Name == host+"-proxy", project == host,
		l["coolify.applicationUuid"] == host, l["coolify.serviceUuid"] == host, l["coolify.databaseUuid"] == host:
		return true, preview
	case strings.HasPrefix(project, host+"-pr-"):
		return true, true
	}
	// Before Coolify wrote its own numbers on the containers, only their names told.
	return l["coolify.managed"] != "" && (strings.HasPrefix(n.Name, host+"-") || strings.HasSuffix(n.Name, "-"+host) || strings.Contains(n.Name, "-"+host+"-")), preview
}

// theirs recognises variables that the old panel adds for itself.
func (i *Item) theirs(key, value string) bool {
	switch key {
	case "SOURCE_COMMIT", "DOCKER_CONFIG":
		return true
	case "APP_NAME", "COMPOSE_PROJECT_NAME":
		return value == i.Host
	}
	return strings.HasPrefix(key, "COOLIFY_")
}

// forget takes out notes that are not true any more.
func (i *Item) forget(notes ...core.Text) {
	i.Notes = slices.DeleteFunc(i.Notes, func(n core.Text) bool {
		return slices.ContainsFunc(notes, func(x core.Text) bool { return n.EN == x.EN || (x.Key != "" && n.Key == x.Key) })
	})
}

func (h *Holding) reach(t core.Text) {
	if !slices.ContainsFunc(h.Reaches, func(n core.Text) bool { return n.EN == t.EN }) {
		h.Reaches = append(h.Reaches, t)
	}
}

// single takes over an app or a database that is one container.
func (h *Holding) single(c core.Neighbor) {
	h.Main = c.ID
	h.settle(c)
	if h.Kind == KindDatabase {
		h.database(c)
	} else {
		h.image(c)
	}
	h.storage(c)
	if len(h.Copies) > 0 {
		h.forget(noteFiles)
	}
	h.forget(noteDocker) // it is among what it reaches
}

// image gives an app from an image the one that runs, and keeps one alive whose code is not known.
func (h *Holding) image(c core.Neighbor) {
	name := imageName(c.Image)
	switch {
	case !h.Blocked.IsZero():
		if name == "" {
			return
		}
		h.Blocked, h.Source, h.Template, h.Image, h.Repo, h.Built = core.Text{}, core.SourceImage, "", name, "", true
		h.App.BuildMethod, h.App.Dockerfile, h.App.BuildCmd = "", "", ""
		h.note(core.T(
			"Its code is not known here, so it goes on with the version that runs now. For a new version make an app from its code.",
			"Kodu burada bilinmiyor, bu yüzden şu anda çalışan sürümle devam eder. Yeni bir sürüm için kodundan bir uygulama açın."))
	case h.Source == core.SourceImage && name != "":
		h.Image = name
	}
	if slices.ContainsFunc(h.Notes, func(n core.Text) bool { return n.EN == noteRegistry.EN }) {
		h.forget(noteRegistry)
		h.note(core.T(
			"Its image needs a sign-in. Add that under Settings → Private images, so that new versions can be downloaded.",
			"İmajı için giriş gerekiyor. Yeni sürümlerin indirilebilmesi için bunu Ayarlar → Özel imajlar bölümüne ekleyin."))
	}
}

// imageName is how people wrote an image. Swarm adds a checksum to it, which would keep updates away.
func imageName(image string) string {
	if strings.HasPrefix(image, "sha256:") {
		return ""
	}
	name, _, _ := strings.Cut(image, "@")
	if strings.Contains(path.Base(name), ":") {
		return name
	}
	return image
}

// settle gives the variables the values the container really has.
func (h *Holding) settle(c core.Neighbor) {
	known := map[string]bool{}
	for n := range h.Env {
		v := &h.Env[n]
		known[v.Key] = true
		if real, ok := c.Env[v.Key]; ok && !v.Build && real != v.Value {
			v.Value, v.Secret = real, v.Secret || private(v.Key, real)
		}
	}
	for _, key := range slices.Sorted(keysOf(c.OwnEnv)) {
		value := c.OwnEnv[key]
		if known[key] || h.theirs(key, value) || !envKey.MatchString(key) || strings.ContainsRune(value, 0) || key == "PORT" && value == strconv.Itoa(h.App.Port) {
			continue
		}
		h.Env = append(h.Env, core.EnvVar{Key: key, Value: value, Secret: private(key, value)})
	}
	h.opened()
}

// opened says again which variables have no value, because the container may have known some.
func (h *Holding) opened() {
	var open []string
	for _, v := range h.Env {
		if unknown(v.Value) {
			open = append(open, v.Key)
		}
	}
	was := len(h.Notes)
	h.forget(noteOpen(nil))
	if len(open) > 0 && len(h.Notes) < was {
		h.note(noteOpen(open))
	}
}

func unknown(value string) bool { return strings.Contains(value, "${{") }

// database keeps the program that wrote the data: another version may not read it.
func (h *Holding) database(c core.Neighbor) {
	name := imageName(c.Image)
	if !h.Blocked.IsZero() || h.Template == ours["redis"] {
		h.fast(c, name)
		return
	}
	if h.Template == "" { // PostgreSQL with extensions
		h.Template = "postgresql"
	}
	h.Source, h.App.Port, h.Volumes = core.SourceTemplate, 0, nil
	h.Image = cmp.Or(name, h.Image)
	if run := command(c.Command, "", ""); run != "" {
		h.App.RunCmd = run
	}
	h.forget(noteData)
	if slices.ContainsFunc(h.Env, func(v core.EnvVar) bool { return strings.HasSuffix(v.Key, "PASSWORD") && v.Value != "" }) {
		h.forget(notePassword)
	}
}

// fast is a store like Redis, or a database that we have no ready-made one of. It stays exactly what it is.
func (h *Holding) fast(c core.Neighbor, name string) {
	redis := h.Template == ours["redis"]
	if name == "" && !redis {
		return
	}
	h.Blocked, h.Source, h.Template, h.Image, h.Volumes = core.Text{}, core.SourceImage, "", name, nil
	h.forget(noteCache, notePassword, noteData)
	key, pass := "", ""
	h.Env = slices.DeleteFunc(h.Env, func(v core.EnvVar) bool {
		if v.Key == "VALKEY_PASSWORD" {
			pass = v.Value
		}
		return v.Key == "VALKEY_PASSWORD"
	})
	if redis {
		h.App.Port = 6379
		pass = cmp.Or(asked(c.Command), pass)
	}
	for _, v := range h.Env {
		if pass != "" && v.Value == pass && envKey.MatchString(v.Key) {
			key = v.Key
			break
		}
	}
	if key == "" && pass != "" {
		key = "REDIS_PASSWORD"
		h.Env = slices.DeleteFunc(h.Env, func(v core.EnvVar) bool { return v.Key == key })
		h.Env = append(h.Env, core.EnvVar{Key: key, Value: pass, Secret: true})
	}
	h.App.RunCmd = command(c.Command, key, pass)
}

var requirepass = lazyre.New(`--requirepass[= ]+(?:'([^']*)'|"([^"]*)"|([^\s'"]+))`)

// asked is the password in the command of a store.
func asked(cmd []string) string {
	for n, arg := range cmd {
		if arg == "--requirepass" && n+1 < len(cmd) {
			return cmd[n+1]
		}
		if m := requirepass.FindStringSubmatch(arg); m != nil {
			return cmp.Or(m[1], m[2], m[3])
		}
	}
	return ""
}

var plainWord = lazyre.New(`^[A-Za-z0-9_./:=,@%+-]+$`)

func quoted(s string) string {
	if plainWord.MatchString(s) {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// command writes what a database was started with as one line for a shell. The password comes in by the variable key,
// so that it is not in the settings that people see.
func command(args []string, key, pass string) string {
	if len(args) == 0 {
		return ""
	}
	hide := func(s string) string {
		if pass == "" || !strings.Contains(s, pass) {
			return quoted(s)
		}
		before, after, _ := strings.Cut(s, pass)
		out := `"$` + key + `"`
		if before != "" {
			out = quoted(before) + out
		}
		if after != "" {
			out += quoted(after)
		}
		return out
	}
	if len(args) == 3 && args[1] == "-c" && strings.HasSuffix(args[0], "sh") { // a shell did it before, too
		line := strings.TrimSpace(args[2])
		if pass != "" {
			line = requirepass.ReplaceAllStringFunc(line, func(string) string { return `--requirepass "$` + key + `"` })
		}
		if strings.ContainsAny(line, ";&|<>\r\n") {
			return "exec " + quoted(args[0]) + ` -c "$(printf '` + strings.NewReplacer(`\`, `\\`, "%", "%%", "'", `\047`, "\r", "", "\n", `\n`).Replace(line) + `')"`
		}
		return start + strings.TrimPrefix(strings.TrimPrefix(line, "exec "), "docker-entrypoint.sh ")
	}
	if strings.HasSuffix(args[0], "entrypoint.sh") {
		args = args[1:]
	}
	words := make([]string, len(args))
	for n, arg := range args {
		if words[n] = hide(arg); strings.ContainsAny(arg, "\r\n") {
			return ""
		}
	}
	return start + strings.Join(words, " ")
}

// The start script of an image gives up the rights of root. Not every image has one.
const start = "exec $(command -v docker-entrypoint.sh || command -v entrypoint.sh) "

// names adds the addresses that somebody wrote by hand for the web server of the old panel.
func (h *Holding) names(live []core.Neighbor) {
	if len(h.Domains) > 0 {
		return
	}
	for _, c := range live {
		service := ""
		if h.Kind == KindCompose {
			service = serviceOf(c, h.Host)
		}
		for _, r := range routes(c.Labels) {
			h.addDomain(r.host, "", service, r.port, r.secure)
		}
	}
}

// ports finds out which port answers the visitors when nobody wrote it down. The web server of the old panel then takes
// the lowest one that the image names.
func (h *Holding) ports(live []core.Neighbor) {
	of := func(service string) int {
		for _, c := range live {
			if h.Kind == KindCompose && serviceOf(c, h.Host) != service {
				continue
			}
			for _, r := range routes(c.Labels) {
				if r.port > 0 {
					return r.port
				}
			}
			low := 0
			for _, p := range c.Ports {
				if p.Protocol != "udp" && p.Port > 0 && (low == 0 || p.Port < low) {
					low = p.Port
				}
			}
			if low > 0 {
				return low
			}
		}
		return 0
	}
	if h.App.Web && h.App.Port == 0 && (h.Kind != KindCompose || h.App.Compose.Service != "") {
		h.App.Port = of(h.App.Compose.Service)
	}
	if h.Kind != KindCompose {
		return
	}
	for n := range h.Domains {
		if d := &h.Domains[n]; d.Port == 0 && d.Service != "" {
			d.Port = of(d.Service)
		}
	}
}

type route struct {
	host   string
	port   int
	secure bool
}

var hostRule = lazyre.New("Host(?:SNI)?\\(([^)]*)\\)")

// routes reads the labels of Traefik.
func routes(l map[string]string) (out []route) {
	if l["traefik.enable"] == "false" {
		return nil
	}
	port := 0
	for _, key := range slices.Sorted(keysOf(l)) {
		if strings.HasPrefix(key, "traefik.http.services.") && strings.HasSuffix(key, ".loadbalancer.server.port") {
			port = cmp.Or(port, firstPort(l[key]))
		}
	}
	for _, key := range slices.Sorted(keysOf(l)) {
		router, ok := strings.CutSuffix(key, ".rule")
		if !ok || !strings.HasPrefix(key, "traefik.http.routers.") {
			continue
		}
		secure := l[router+".tls"] == "true" || l[router+".tls.certresolver"] != ""
		for _, m := range hostRule.FindAllStringSubmatch(l[key], -1) {
			for _, host := range strings.Split(m[1], ",") {
				host = strings.Trim(host, " `\"'")
				if n := slices.IndexFunc(out, func(r route) bool { return r.host == host }); n >= 0 {
					out[n].secure = out[n].secure || secure
				} else if host != "" {
					out = append(out, route{host, port, secure})
				}
			}
		}
	}
	return out
}

// shared says when another app uses the same storage: from now on each has its own.
func (h *Holding) shared(neighbors []core.Neighbor) {
	for _, c := range h.Copies {
		for _, n := range neighbors {
			if slices.ContainsFunc(h.Old, func(o core.Neighbor) bool { return o.ID == n.ID }) || strings.HasPrefix(n.Name, "coolify") || strings.HasPrefix(cmp.Or(n.Service, n.Name), "dokploy") {
				continue
			}
			for _, m := range n.Mounts {
				if m.Kind == c.From.Kind && (m.Kind == core.MountVolume && m.Name == c.From.Name || m.Kind == core.MountBind && m.Source == c.From.Source) {
					h.note(core.Tf("It shared the storage of %s with %s. Here each of them gets a copy of its own.",
						"%s alanını %s ile paylaşıyordu. Burada her biri kendi kopyasını alır.", c.From.Path, n.Name))
				}
			}
		}
	}
}
