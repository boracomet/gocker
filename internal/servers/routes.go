package servers

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	"golang.org/x/crypto/ssh"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/engine"
	"github.com/boracomet/gocker/internal/httpx"
	"github.com/boracomet/gocker/internal/lazyre"
	"github.com/boracomet/gocker/internal/store"
)

func (s *Service) Routes(_, api *gin.RouterGroup) {
	api.GET("/places", httpx.Need(core.CapAppsCreate), s.places)
	g := api.Group("/servers", httpx.Need(core.CapServers))
	g.GET("", s.index)
	g.POST("", s.o.Confirm, s.create)
	g.POST("/look", s.look)
	g.PATCH("/:id", s.o.Confirm, s.change)
	g.DELETE("/:id", s.o.Confirm, s.remove)
	g.POST("/:id/check", s.recheck)
	g.POST("/:id/claim", s.o.Confirm, s.claim)
	g.POST("/:id/prepare", s.o.Confirm, s.prepare)
}

// view is a server as the page shows it.
type view struct {
	Row
	State   string    `json:"state"` // new, away, unready, ready
	Problem core.Text `json:"problem"`
	Taken   bool      `json:"taken"` // another panel looks after it
	Checked int64     `json:"checked"`

	OS     string  `json:"os"`
	Arch   string  `json:"arch"`
	Cores  int     `json:"cores"`
	CPU    float64 `json:"cpu"` // percent of all cores, -1 = unknown
	Load   float64 `json:"load"`
	Uptime int64   `json:"uptime"`

	MemTotal  uint64 `json:"memTotal"`
	MemUsed   uint64 `json:"memUsed"`
	MemKnown  bool   `json:"memKnown"`
	DiskTotal uint64 `json:"diskTotal"`
	DiskUsed  uint64 `json:"diskUsed"`

	Engine     string    `json:"engine"`
	Version    string    `json:"version"`
	CanPrepare bool      `json:"canPrepare"` // Gocker can install or open Docker there by itself
	Front      frontView `json:"front"`
	Points     []point   `json:"points"`
	Job        *jobView  `json:"job"`
	Apps       int       `json:"apps"`
}

func (v *server) view(apps int) view {
	v.mu.Lock()
	defer v.mu.Unlock()
	f := v.facts
	out := view{Row: v.row, Problem: v.problem, Checked: v.checked, OS: f.os, Arch: f.arch, Cores: f.cores, CPU: v.cpu, Load: f.load, Uptime: f.uptime,
		MemTotal: f.memTotal, MemUsed: f.memUsed, MemKnown: f.memKnown, DiskTotal: f.diskTotal, DiskUsed: f.diskUsed,
		Engine: v.engine.Engine, Version: v.engine.Version, Front: v.frontLocked(), Points: append([]point{}, v.points...), Apps: apps}
	if out.Addrs == nil {
		out.Addrs = []string{}
	}
	out.Taken = v.link.isTaken()
	switch {
	case v.checked == 0:
		out.State = "new"
	case !v.online:
		out.State = "away"
	case !v.engine.Available:
		out.State, out.Problem = "unready", v.engine.Problem
		out.CanPrepare = f.root && f.kernel == "Linux"
	default:
		out.State = "ready"
	}
	if v.job != nil {
		out.Job = v.job.view()
	}
	return out
}

func (s *Service) index(c *gin.Context) {
	ctx := c.Request.Context()
	s.mu.Lock()
	sleepy := time.Since(s.looked) >= watching
	s.looked = time.Now()
	s.mu.Unlock()
	list := s.list()
	if sleepy {
		for _, v := range list {
			v.poke()
		}
	}
	counts, err := s.counts(ctx)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	key, err := s.publicKey()
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	items := make([]view, 0, len(list))
	for _, v := range list {
		items = append(items, v.view(counts[v.row.ID]))
	}
	httpx.OK(c, gin.H{"items": items, "command": keyCommand(key), "here": counts[""]})
}

func (s *Service) counts(ctx context.Context) (map[string]int, error) {
	apps, err := s.st.Apps(ctx)
	if err != nil {
		return nil, err
	}
	out := map[string]int{}
	for _, a := range apps {
		out[a.ServerID]++
		for _, id := range a.Others() {
			out[id]++
		}
	}
	return out, nil
}

// places lists where an app can run, for everybody who may create one.
func (s *Service) places(c *gin.Context) {
	items := []gin.H{}
	for _, v := range s.list() {
		v.mu.Lock()
		items = append(items, gin.H{"id": v.row.ID, "name": v.row.Name, "ready": v.online && v.engine.Available, "direct": v.row.Direct, "addrs": append([]string{}, v.row.Addrs...)})
		v.mu.Unlock()
	}
	httpx.OK(c, gin.H{"items": items})
}

var (
	hostPattern = lazyre.New(`^[A-Za-z0-9]([A-Za-z0-9.-]{0,251}[A-Za-z0-9])?$`)
	userPattern = lazyre.New(`^[A-Za-z0-9_][A-Za-z0-9_.-]{0,63}$`)
)

func checkAddress(host string, port int) error {
	if net.ParseIP(host) == nil && !hostPattern.MatchString(host) {
		return core.Bad("host", "bad_host", core.T("Write the address of the server, for example 203.0.113.7 or server.example.com.", "Sunucunun adresini yazın, örneğin 203.0.113.7 ya da sunucu.example.com."))
	}
	if port < 1 || port > 65535 {
		return core.Bad("port", "bad_port", core.T("The SSH port is a number from 1 to 65535, usually 22.", "SSH portu 1 ile 65535 arasında bir sayıdır, genellikle 22."))
	}
	return nil
}

func checkName(name string) error {
	if n := len([]rune(name)); n == 0 || n > 60 || strings.ContainsFunc(name, func(r rune) bool { return r < ' ' }) {
		return core.Bad("name", "bad_name", core.T("Give the server a name of up to 60 characters.", "Sunucuya en çok 60 karakterlik bir ad verin."))
	}
	return nil
}

func checkUser(user string) error {
	if !userPattern.MatchString(user) {
		return core.Bad("user", "bad_user", core.T("Write the name of the account on the server, for example root or ubuntu.", "Sunucudaki hesabın adını yazın, örneğin root ya da ubuntu."))
	}
	return nil
}

var errSeen = errors.New("seen")

// look asks a server who it is, so that a person can compare that before anything secret is sent there.
func (s *Service) look(c *gin.Context) {
	var in struct {
		Host string `json:"host"`
		Port int    `json:"port"`
	}
	if !httpx.Bind(c, &in) {
		return
	}
	if in.Port == 0 {
		in.Port = 22
	}
	in.Host, in.Port = splitHost(in.Host, in.Port)
	if err := checkAddress(in.Host, in.Port); err != nil {
		httpx.Fail(c, err)
		return
	}
	var key ssh.PublicKey
	t := target{Host: in.Host, Port: in.Port, User: "gocker"}
	_, err := openWith(c.Request.Context(), t, func(_ string, _ net.Addr, k ssh.PublicKey) error { key = k; return errSeen },
		hostKeyKinds)
	if key == nil {
		slog.Info("server not reached", "err", err)
		httpx.Fail(c, offline("server_away", core.Tf(
			"No SSH server answers at %s. Check the address and the port, and that a firewall lets this machine in.",
			"%s adresinde yanıt veren bir SSH sunucusu yok. Adresi ve portu, güvenlik duvarının bu makineye izin verdiğini kontrol edin.", t.addr())))
		return
	}
	httpx.OK(c, gin.H{"host": in.Host, "port": in.Port, "hostKey": string(bytes.TrimSpace(ssh.MarshalAuthorizedKey(key))), "fingerprint": ssh.FingerprintSHA256(key)})
}

// keyCommand lets the panel in. The key is made of harmless characters only.
func keyCommand(key string) string {
	return "mkdir -p ~/.ssh && chmod 700 ~/.ssh && echo '" + key + "' >> ~/.ssh/authorized_keys && chmod 600 ~/.ssh/authorized_keys"
}

// keyScript does the same once, however often it runs.
func keyScript(key string) string {
	return `set -e; umask 077; mkdir -p "$HOME/.ssh"; f="$HOME/.ssh/authorized_keys"; touch "$f"
if ! grep -qxF '` + key + `' "$f"; then
  [ ! -s "$f" ] || [ -z "$(tail -c 1 "$f")" ] || echo >> "$f"
  echo '` + key + `' >> "$f"
fi
`
}

// unkeyScript takes the panel's key out again and leaves every other line alone.
func unkeyScript(key string) string {
	return `f="$HOME/.ssh/authorized_keys"; [ -f "$f" ] || exit 0; umask 077; t=$(mktemp) || exit 1
grep -vxF '` + key + `' "$f" > "$t" || true
cat "$t" > "$f"; rm -f "$t"
`
}

func (s *Service) create(c *gin.Context) {
	in := struct {
		Name     string `json:"name"`
		Host     string `json:"host"`
		Port     int    `json:"port"`
		User     string `json:"user"`
		HostKey  string `json:"hostKey"`
		Password string `json:"password"` // used once to leave the panel's key there, never stored
		Direct   bool   `json:"direct"`
	}{Port: 22, Direct: true}
	if !httpx.Bind(c, &in) {
		return
	}
	in.Host, in.Port = splitHost(in.Host, in.Port)
	r := Row{ID: core.NewID("srv"), Name: strings.TrimSpace(in.Name), Host: in.Host, Port: in.Port, User: strings.TrimSpace(in.User), HostKey: strings.TrimSpace(in.HostKey), Direct: in.Direct, Addrs: []string{}, CreatedAt: core.Now()}
	if r.Name == "" {
		r.Name = r.Host
	}
	ctx := c.Request.Context()
	err := errors.Join(checkName(r.Name), checkAddress(r.Host, r.Port), checkUser(r.User))
	if err == nil {
		if _, _, kerr := hostKeyConfig(r.HostKey); kerr != nil {
			err = core.Bad("hostKey", "bad_host_key", core.T("Look at the server's identity first.", "Önce sunucunun kimliğine bakın."))
		}
	}
	if err == nil {
		err = s.letIn(ctx, r, in.Password)
	}
	if err == nil {
		err = s.insert(ctx, r)
	}
	if err != nil {
		httpx.Fail(c, first(err))
		return
	}
	v := s.add(r)
	s.o.Audit.Record(ctx, httpx.User(c), "server.add", "server", r.ID, map[string]any{"name": r.Name, "host": r.target().addr(), "user": r.User})
	httpx.OK(c, gin.H{"item": v.view(0)})
}

// insert writes a new server down.
func (s *Service) insert(ctx context.Context, r Row) error {
	_, err := s.st.DB.ExecContext(ctx, `INSERT INTO servers (id, name, host, port, username, host_key, direct, addrs, created_at) VALUES (?,?,?,?,?,?,?,'[]',?)`,
		r.ID, r.Name, r.Host, r.Port, r.User, r.HostKey, r.Direct, r.CreatedAt)
	if store.IsUnique(err) {
		return errNameTaken
	}
	return err
}

func (s *Service) stored(ctx context.Context, id string) (there bool, err error) {
	err = s.st.DB.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM servers WHERE id=?)`, id).Scan(&there)
	return there, err
}

var errNameTaken = core.Conflict("name_taken", core.T("Another server already has this name.", "Bu adı başka bir sunucu kullanıyor."))

// first picks what a person sees out of several errors.
func first(err error) error {
	var e *core.Error
	if errors.As(err, &e) {
		return e
	}
	return err
}

// letIn checks that the panel can sign in, after leaving its key there with the password when one was given.
func (s *Service) letIn(ctx context.Context, r Row, password string) error {
	key, err := s.key()
	if err != nil {
		return err
	}
	if password != "" {
		answer := func(_, _ string, questions []string, _ []bool) ([]string, error) {
			out := make([]string, len(questions))
			for i := range out {
				out[i] = password
			}
			return out, nil
		}
		c, err := open(ctx, r.target(), ssh.Password(password), ssh.KeyboardInteractive(answer))
		if err != nil && strings.Contains(err.Error(), "unable to authenticate") {
			return core.Bad("password", "wrong_password", core.Tf(
				"The server does not accept this password for the account %s. Many servers only allow keys: then use the command instead.",
				"Sunucu %s hesabı için bu parolayı kabul etmiyor. Birçok sunucu yalnızca anahtarla girişe izin verir: o zaman komutu kullanın.", r.User))
		}
		if err != nil {
			return explain(err, r.Name, r.target())
		}
		line, err := s.publicKey()
		if err == nil {
			err = runOn(ctx, c, keyScript(line), io.Discard)
		}
		_ = c.Close()
		if err != nil {
			return core.Unavailable("key_not_left", core.T("The panel's key could not be saved on the server. Use the command instead.", "Panelin anahtarı sunucuya kaydedilemedi. Bunun yerine komutu kullanın.")).With(err)
		}
	}
	c, err := open(ctx, r.target(), ssh.PublicKeys(key))
	if err != nil {
		return explain(err, r.Name, r.target())
	}
	return c.Close()
}

// one finds the server of the route. It answers the request itself when there is none.
func (s *Service) one(c *gin.Context) *server {
	v := s.get(c.Param("id"))
	if v == nil {
		httpx.Fail(c, core.ErrNotFound)
	}
	return v
}

func (s *Service) change(c *gin.Context) {
	v := s.one(c)
	if v == nil {
		return
	}
	var in struct {
		Name   *string `json:"name"`
		Host   *string `json:"host"`
		Port   *int    `json:"port"`
		User   *string `json:"user"`
		Direct *bool   `json:"direct"`
	}
	if !httpx.Bind(c, &in) {
		return
	}
	v.mu.Lock()
	old := v.row
	v.mu.Unlock()
	r := old
	if in.Name != nil {
		r.Name = strings.TrimSpace(*in.Name)
	}
	if in.Port != nil {
		r.Port = *in.Port
	}
	if in.Host != nil {
		r.Host, r.Port = splitHost(*in.Host, r.Port)
	}
	if in.User != nil {
		r.User = strings.TrimSpace(*in.User)
	}
	if in.Direct != nil {
		r.Direct = *in.Direct
	}
	ctx := c.Request.Context()
	err := errors.Join(checkName(r.Name), checkAddress(r.Host, r.Port), checkUser(r.User))
	if err == nil && r.target() != old.target() { // the key it showed stays the same, or it is another server
		err = s.letIn(ctx, r, "")
	}
	if err == nil {
		_, err = s.st.DB.ExecContext(ctx, `UPDATE servers SET name=?, host=?, port=?, username=?, direct=? WHERE id=?`, r.Name, r.Host, r.Port, r.User, r.Direct, r.ID)
		if store.IsUnique(err) {
			err = errNameTaken
		}
	}
	if err != nil {
		httpx.Fail(c, first(err))
		return
	}
	v.mu.Lock()
	r.Addrs = v.row.Addrs
	v.row = r
	v.mu.Unlock()
	if r.target() != old.target() {
		v.link.reset(r.target())
	}
	if r.Direct != old.Direct && s.Changed != nil {
		s.Changed(ctx)
	}
	v.poke()
	s.o.Audit.Record(ctx, httpx.User(c), "server.update", "server", r.ID, map[string]any{"name": r.Name, "host": r.target().addr(), "user": r.User, "direct": r.Direct})
	httpx.OK(c, gin.H{"item": v.view(0)})
}

func (s *Service) remove(c *gin.Context) {
	v := s.one(c)
	if v == nil {
		return
	}
	ctx := c.Request.Context()
	v.mu.Lock()
	r, online := v.row, v.online
	v.mu.Unlock()
	if err := s.letGo(ctx, r); err != nil {
		httpx.Fail(c, err)
		return
	}
	if online { // what we put there goes too, as far as it can be reached
		bg, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		if err := v.drv.RemoveFront(bg); err != nil {
			slog.Warn("front stays on a removed server", "server", r.Name, "err", err)
		}
		if err := s.endBridges(bg, v, r.ID); err != nil {
			slog.Warn("bridges stay on a removed server", "server", r.Name, "err", err)
		}
		if line, err := s.publicKey(); err == nil {
			if err := v.link.run(bg, unkeyScript(line), io.Discard); err != nil {
				slog.Warn("the panel's key stays on a removed server", "server", r.Name, "err", err)
			}
		}
		cancel()
	}
	s.forget(v)
	s.o.Audit.Record(ctx, httpx.User(c), "server.delete", "server", r.ID, map[string]any{"name": r.Name})
	httpx.OK(c, nil)
}

// letGo takes a server out of the table, unless something still needs it there.
func (s *Service) letGo(ctx context.Context, r Row) error {
	counts, err := s.counts(ctx)
	if err != nil {
		return err
	}
	if n := counts[r.ID]; n > 0 {
		return errInUse(n)
	}
	if s.Needed != nil {
		if err := s.Needed(ctx, r.ID); err != nil {
			return err
		}
	}
	// The condition is part of the command: an app may have moved there a moment ago.
	res, err := s.st.DB.ExecContext(ctx, `DELETE FROM servers WHERE id=? AND NOT EXISTS (SELECT 1 FROM apps WHERE server_id=? OR ',' || also_on || ',' LIKE '%,' || ? || ',%')`, r.ID, r.ID, r.ID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		still, err := s.stored(ctx, r.ID)
		if err != nil {
			return err
		}
		if still {
			return errInUse(1)
		}
		return core.ErrNotFound
	}
	if _, err := s.st.DB.ExecContext(ctx, `DELETE FROM left_behind WHERE server_id=?`, r.ID); err != nil {
		slog.Warn("notes about a removed server not removed", "server", r.Name, "err", err)
	}
	return nil
}

func errInUse(apps int) error {
	return core.Conflict("server_in_use", core.Tf("%d apps still run on this server. Move or delete them first. If the server is gone for good, delete them all the same: Gocker then asks whether to forget them.",
		"Bu sunucuda hâlâ %d uygulama var. Önce onları taşıyın ya da silin. Sunucu artık hiç yoksa yine de silin: Gocker bu durumda onları unutup unutmayacağını sorar.", apps))
}

func (s *Service) recheck(c *gin.Context) {
	v := s.one(c)
	if v == nil {
		return
	}
	v.link.mu.Lock()
	v.link.failure = nil
	v.link.mu.Unlock()
	v.mu.Lock()
	v.retryAt = time.Time{}
	v.mu.Unlock()
	s.check(c.Request.Context(), v)
	v.poke()
	httpx.OK(c, gin.H{"item": v.view(0)})
}

// claim makes this panel the one that looks after its servers, after another one did.
func (s *Service) claim(c *gin.Context) {
	v := s.one(c)
	if v == nil {
		return
	}
	ctx := c.Request.Context()
	f, err := v.link.probe(ctx)
	if err != nil && !v.link.isTaken() {
		httpx.Fail(c, err)
		return
	}
	s.mu.Lock()
	s.turn = max(s.turn, f.turn+1)
	turn, all := s.turn, make([]*server, 0, len(s.all))
	for _, o := range s.all {
		all = append(all, o)
	}
	s.mu.Unlock()
	if err := s.st.SetSetting(ctx, core.SettingTurn, turn); err != nil {
		httpx.Fail(c, err)
		return
	}
	for _, o := range all {
		o.link.setTurn(turn)
		o.poke()
	}
	s.o.Audit.Record(ctx, httpx.User(c), "server.claim", "server", v.row.ID, map[string]any{"name": v.name()})
	s.check(ctx, v)
	httpx.OK(c, gin.H{"item": v.view(0)})
}

// job is work on a server that takes minutes. The page reads along.
type job struct {
	over chan struct{} // closed at the end
	err  error         // why it failed, to be read after that

	mu      sync.Mutex
	out     bytes.Buffer
	running bool
	ok      bool
}

// newJob gives a server work, unless it has some already: then it returns that, and mine is false.
func (v *server) newJob() (j *job, mine bool) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.job != nil && v.job.view().Running {
		return v.job, false
	}
	v.job = &job{running: true, over: make(chan struct{})}
	return v.job, true
}

func (j *job) end(err error) {
	j.mu.Lock()
	j.running, j.ok, j.err = false, err == nil, err
	j.mu.Unlock()
	close(j.over)
}

type jobView struct {
	Running bool   `json:"running"`
	OK      bool   `json:"ok"`
	Output  string `json:"output"`
}

func (j *job) Write(p []byte) (int, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.out.Write(p)
	if over := j.out.Len() - 64<<10; over > 0 {
		j.out.Next(over)
	}
	return len(p), nil
}

func (j *job) view() *jobView {
	j.mu.Lock()
	defer j.mu.Unlock()
	return &jobView{j.running, j.ok, strings.ToValidUTF8(j.out.String(), "")}
}

// prepare installs Docker on a server, or lets the account use it.
func (s *Service) prepare(c *gin.Context) {
	v := s.one(c)
	if v == nil {
		return
	}
	v.mu.Lock()
	r := v.row
	v.mu.Unlock()
	j, mine := v.newJob()
	if !mine {
		httpx.Fail(c, core.Conflict("already_running", core.T("This is already running.", "Bu zaten çalışıyor.")))
		return
	}
	s.mu.Lock()
	run := s.run
	works := run != nil && run.Err() == nil
	if works {
		s.wg.Go(func() { s.install(run, v, j) })
	}
	s.mu.Unlock()
	if !works {
		j.end(context.Canceled)
	}
	s.o.Audit.Record(c.Request.Context(), httpx.User(c), "server.prepare", "server", r.ID, map[string]any{"name": r.Name})
	httpx.OK(c, gin.H{"item": v.view(0)})
}

// Tests take others, because these install something and are slow.
var (
	installScript = engine.Prepare
	lockPause     = 15 * time.Second // before the next try while a system updates itself
)

// install does the work of a job, and does it again as long as the system there is busy with an update of its own. apt
// can wait for such a one before it installs, but not before it reads its lists. While it waits it names the lock too, so
// only the line of an error counts.
func (s *Service) install(ctx context.Context, v *server, j *job) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Minute)
	defer cancel()
	var err error
	for {
		said := &job{} // in this try
		err = v.link.run(ctx, installScript, io.MultiWriter(j, said))
		if err == nil || !strings.Contains(said.view().Output, "E: Could not get lock") {
			break
		}
		_, _ = io.WriteString(j, "This system is busy with an update of its own. Gocker waits a moment and tries again.\n")
		rest(ctx, lockPause)
	}
	if err != nil {
		slog.Warn("server not prepared", "server", v.name(), "err", err)
	}
	v.link.reset(v.link.target()) // the rights of the account count from the next sign-in on
	s.check(ctx, v)
	j.end(err)
	v.poke()
}
