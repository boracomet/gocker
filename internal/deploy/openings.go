package deploy

import (
	"cmp"
	"context"
	"log/slog"
	"net"
	"slices"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/httpx"
	"github.com/boracomet/gocker/internal/store"
)

// Programs that do not speak HTTP, such as game servers, databases and Git over SSH, get a port of the panel's machine.
// What arrives there goes to wherever the app answers at the moment, so a new version takes over as it does for visitors
// of a page. Nobody is asked for a password on the way, so it takes the right over the network to open one.

const maxOpenings = 20 // of one app

// openingView is what the panel shows about one.
type openingView struct {
	core.AppPort
	Open    bool      `json:"open"`    // the port is open and the app behind it runs. Whether a firewall outside lets people through is not known here
	Problem core.Text `json:"problem"` // why not
	Who     core.Text `json:"who"`     // can use it
}

// insidePort is where the app listens for an opening.
func insidePort(app core.App, o core.AppPort) int { return cmp.Or(o.Inside, app.Port) }

// extraPort names a port that the driver has to publish besides the one the app answers at, "" when that one is meant.
func extraPort(app core.App, o core.AppPort) string {
	in := insidePort(app, o)
	switch {
	case app.Driver == core.DriverCompose && o.Service != "":
		return net.JoinHostPort(o.Service, strconv.Itoa(o.Inside))
	case in == app.Port && o.Proto == core.TCP:
		return ""
	}
	return strconv.Itoa(in) + "/" + o.Proto
}

// morePorts lists them for an instance that starts.
func (s *Service) morePorts(ctx context.Context, app core.App) ([]string, error) {
	all, err := s.st.Openings(ctx, app.ID)
	var out []string
	for _, o := range all {
		if key := extraPort(app, o); key != "" && !slices.Contains(out, key) {
			out = append(out, key)
		}
	}
	return out, err
}

// answersAt is where an app answers for an opening right now.
func answersAt(app core.App, o core.AppPort, to target) []string {
	key := extraPort(app, o)
	if own := strconv.Itoa(insidePort(app, o)) + "/" + o.Proto; key == "" && to.ports[own] != "" {
		key = own // the app's port was changed to this one after its container began
	}
	if key == "" {
		return to.everywhere(app)
	}
	if addr := to.ports[key]; addr != "" {
		return []string{addr}
	}
	return nil
}

// openGates hands over all ports there are.
func (s *Service) openGates(ctx context.Context) error {
	if s.o.Gates == nil {
		return nil
	}
	all, err := s.st.Openings(ctx, "")
	if err != nil {
		return err
	}
	out := make([]core.Opening, 0, len(all))
	var guards map[string]core.Guard
	if len(all) > 0 {
		if guards, err = s.st.Guards(ctx, ""); err != nil {
			return err
		}
	}
	targets := s.snapshotTargets()
	for _, o := range all {
		app, err := s.st.App(ctx, o.AppID)
		if err != nil {
			return err
		}
		from, err := networks("from", o.From)
		if err != nil { // never open to everybody by mistake
			slog.Error("a port stays closed, its addresses cannot be read", "port", o.Port, "err", err)
			continue
		}
		out = append(out, core.Opening{ID: o.ID, AppID: app.ID, AppName: app.Name, Port: o.Port, Proto: o.Proto, From: from, Blocked: guards[app.ID].Blocked, Targets: answersAt(app, o, targets[app.ID])})
	}
	s.o.Gates.Open(out)
	return nil
}

func (s *Service) openingView(app core.App, o core.AppPort, to target) openingView {
	v := openingView{AppPort: o}
	if v.From == nil {
		v.From = []string{}
	}
	v.Who = core.Tf("Everybody who can reach this machine can use port %d, also from the internet. Gocker asks nobody for a password there. Only the app itself can do that.",
		"Bu makineye ulaşabilen herkes, internetten de, %d numaralı portu kullanabilir. Gocker orada kimseye parola sormaz. Bunu yalnızca uygulamanın kendisi yapabilir.", o.Port)
	if len(o.From) > 0 {
		v.Who = core.Tf("Only these addresses can use port %d: %s", "%d numaralı portu yalnızca şu adresler kullanabilir: %s", o.Port, strings.Join(o.From, ", "))
	}
	if s.o.Gates != nil {
		v.Problem = s.o.Gates.Trouble(o.ID)
	}
	switch {
	case !v.Problem.IsZero():
	case o.Proto == core.UDP && app.ServerID != "":
		v.Problem = errFarUDP.Message
	case len(answersAt(app, o, to)) > 0:
		v.Open = true
	case app.CurrentID == "" || app.Desired != core.StateRunning || to.addr == "" && len(to.ports) == 0 && app.Port > 0:
		v.Problem = core.T("The app does not run right now. As soon as it does, the port leads to it.", "Uygulama şu anda çalışmıyor. Çalışır çalışmaz port ona götürür.")
	default:
		v.Problem = core.T("Publish the app once more. Its new container then gets this port.", "Uygulamayı bir kez daha yayınlayın. Yeni konteyneri o zaman bu portu alır.")
	}
	return v
}

func (s *Service) listOpenings(c *gin.Context) {
	app, p, ok := s.app(c, core.LevelView)
	if !ok {
		return
	}
	ctx := c.Request.Context()
	all, err := s.st.Openings(ctx, app.ID)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	to, items := s.snapshotTargets()[app.ID], make([]openingView, 0, len(all))
	for _, o := range all {
		v := s.openingView(app, o, to)
		if len(o.From) > 0 && p.LevelOn(app) < core.LevelManage { // as with the pages of the app
			v.From, v.Who = []string{}, core.Tf("Only certain addresses can use port %d.", "%d numaralı portu yalnızca belirli adresler kullanabilir.", o.Port)
		}
		items = append(items, v)
	}
	out := gin.H{"items": items, "addresses": []string{}, "database": s.isDatabase(app), "mayOpen": p.Can(core.CapNetwork) && p.LevelOn(app) >= core.LevelManage && s.o.Gates != nil}
	if len(items) > 0 && s.o.PublicIPs != nil {
		out["addresses"] = addresses(s.o.PublicIPs(ctx))
	}
	httpx.OK(c, out)
}

var (
	errFarUDP = core.Conflict("udp_elsewhere", core.T(
		"This app runs on another server. The connection to it only carries TCP, so a UDP port cannot lead there.",
		"Bu uygulama başka bir sunucuda çalışıyor. Oraya giden bağlantı yalnızca TCP taşır, bu yüzden bir UDP portu oraya götüremez."))
	errComposeUDP = core.Conflict("udp_compose", core.T(
		"For an app of several containers, only TCP ports can be opened here so far.",
		"Birden çok konteynerli bir uygulama için burada şimdilik yalnızca TCP portları açılabilir."))
	errOwnPortOnly = core.Conflict("port_without_container", core.T(
		"This app runs without a container, so only the port it answers at can be opened, and only for TCP.",
		"Bu uygulama konteyner olmadan çalışıyor; bu yüzden yalnızca yanıt verdiği port, o da yalnızca TCP için açılabilir."))
)

func badPort(field string) error {
	return core.Bad(field, "bad_port", core.T("A port is a number between 1 and 65535.", "Port 1 ile 65535 arasında bir sayıdır."))
}

func (s *Service) checkOpening(app core.App, o *core.AppPort) error {
	if o.Proto = cmp.Or(o.Proto, core.TCP); o.Proto != core.TCP && o.Proto != core.UDP {
		return core.Bad("proto", "bad_proto", core.T("Choose TCP or UDP.", "TCP ya da UDP seçin."))
	}
	if o.Port < 1 || o.Port > 65535 {
		return badPort("port")
	}
	if o.Inside < 0 || o.Inside > 65535 || insidePort(app, *o) == 0 {
		return badPort("inside")
	}
	if o.Service != "" {
		d := core.Domain{Service: o.Service, Port: o.Inside}
		if err := checkPart(app, &d); err != nil {
			return err
		}
		o.Service, o.Inside = d.Service, d.Port
	} else if o.Inside == app.Port {
		o.Inside = 0 // so that it follows when this changes
	}
	extra := extraPort(app, *o) != ""
	switch {
	case app.Driver == core.DriverCompose && o.Proto == core.UDP:
		return errComposeUDP
	case app.Driver == core.DriverCompose && extra && o.Service == "":
		return core.Bad("service", "no_such_service", core.T("Choose one of the app's services.", "Uygulamanın servislerinden birini seçin."))
	case app.Driver != core.DriverCompose && app.Driver != core.DriverDocker && extra:
		return errOwnPortOnly
	case app.ServerID != "" && o.Proto == core.UDP:
		return errFarUDP
	}
	nets, err := networks("from", o.From)
	if err != nil {
		return err
	}
	o.From = []string{}
	for _, n := range nets {
		o.From = append(o.From, n.String())
	}
	return nil
}

func (s *Service) addOpening(c *gin.Context) {
	app, p, ok := s.app(c, core.LevelManage)
	if !ok {
		return
	}
	var b struct {
		Port    int      `json:"port"`
		Proto   string   `json:"proto"`
		Service string   `json:"service"`
		Inside  int      `json:"inside"`
		From    []string `json:"from"`
	}
	if !httpx.Bind(c, &b) {
		return
	}
	ctx := c.Request.Context()
	o := core.AppPort{ID: core.NewID("open"), AppID: app.ID, Port: b.Port, Proto: b.Proto, Service: b.Service, Inside: b.Inside, From: b.From, CreatedBy: p.UserID, CreatedAt: core.Now()}
	if err := s.openPort(ctx, app, &o); err != nil {
		httpx.Fail(c, err)
		return
	}
	s.o.Audit.Record(ctx, p, "port.open", "app", app.ID, map[string]any{"name": app.Name, "port": o.Port, "proto": o.Proto, "inside": insidePort(app, o), "from": strings.Join(o.From, ", ")})
	s.applyRoutes(ctx)
	if app.Asleep() { // whoever uses the port could not wake it
		s.wakeSoon(app.ID)
	}
	if o.Service != "" {
		s.spawn(func() { s.openPart(s.base, app.ID, core.Domain{Service: o.Service, Port: o.Inside}) })
	}
	httpx.OK(c, gin.H{"item": s.openingView(app, o, s.snapshotTargets()[app.ID])})
}

func (s *Service) openPort(ctx context.Context, app core.App, o *core.AppPort) error {
	if s.o.Gates == nil {
		return core.Unavailable("no_gates", core.T("This Gocker cannot open ports.", "Bu Gocker port açamıyor."))
	}
	if err := s.checkOpening(app, o); err != nil {
		return err
	}
	all, err := s.st.Openings(ctx, "")
	if err != nil {
		return err
	}
	mine := 0
	for _, x := range all {
		if x.AppID == app.ID {
			mine++
		}
	}
	if mine >= maxOpenings {
		return core.Conflict("too_many_ports", core.Tf("An app can have at most %d open ports.", "Bir uygulamanın en fazla %d açık portu olabilir.", maxOpenings))
	}
	taken := core.Conflict("port_taken", core.Tf("Port %d already leads to an app or belongs to Gocker itself. Choose another one.", "%d numaralı port zaten bir uygulamaya götürüyor ya da Gocker'ın kendisine ait. Başka bir port seçin.", o.Port))
	taken.Field = "port"
	if slices.ContainsFunc(all, func(x core.AppPort) bool { return x.Port == o.Port && x.Proto == o.Proto }) || o.Proto == core.TCP && slices.Contains(s.o.OwnPorts, o.Port) {
		return taken
	}
	if why := s.o.Gates.CanOpen(o.Port, o.Proto); !why.IsZero() {
		e := core.Conflict("port_not_free", why)
		e.Field = "port"
		return e
	}
	if err := s.st.AddOpening(ctx, *o); store.IsUnique(err) {
		return taken
	} else if store.IsForeignKey(err) {
		return core.ErrNotFound.With(err)
	} else if err != nil {
		return err
	}
	return nil
}

// deleteOpening closes a port. That takes no right over the network: it only makes the machine safer.
func (s *Service) deleteOpening(c *gin.Context) {
	app, p, ok := s.app(c, core.LevelManage)
	if !ok {
		return
	}
	ctx := c.Request.Context()
	all, err := s.st.Openings(ctx, app.ID)
	if err == nil {
		err = s.st.DeleteOpening(ctx, app.ID, c.Param("portId"))
	}
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	for _, o := range all {
		if o.ID == c.Param("portId") {
			s.o.Audit.Record(ctx, p, "port.close", "app", app.ID, map[string]any{"name": app.Name, "port": o.Port, "proto": o.Proto})
		}
	}
	s.applyRoutes(ctx)
	httpx.OK(c, nil)
}
