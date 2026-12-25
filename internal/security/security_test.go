package security

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/httpx"
	"github.com/boracomet/gocker/internal/secret"
	"github.com/boracomet/gocker/internal/store"
	"github.com/boracomet/gocker/internal/store/storetest"
)

// fake describes a machine: files and command output keyed by "name arg arg".
type fake struct {
	goos     string
	files    map[string]string
	denied   []string
	programs []string
	output   map[string]string
	codes    map[string]int
	ports    []listener
	admin    bool
	ages     map[string]time.Duration // how old a file is; the others are new
	private  private
	cloud    bool // a cloud company hands out keys here
	kept     bool // and Gocker's firewall keeps containers away from them
}

// anySSH is an SSH server as a normal account sees it: a port without a program.
var anySSH = []listener{{ip: "0.0.0.0", port: 22}}

type info struct {
	fs.FileInfo
	at time.Time
}

func (i info) ModTime() time.Time { return i.at }
func (i info) Mode() fs.FileMode  { return 0o700 }

var testNow = time.UnixMilli(1_700_000_000_000)

func (f fake) env() *env {
	return &env{
		goos: f.goos, admin: f.admin,
		private: func(context.Context) (private, bool) { return f.private, true },
		cloud:   func(context.Context) bool { return f.cloud }, keysKept: func() bool { return f.kept },
		run: func(_ context.Context, name string, args ...string) (string, int, error) {
			key := strings.Join(append([]string{name}, args...), " ")
			out, ok := f.output[key]
			if !ok {
				return "", -1, exec.ErrNotFound
			}
			return out, f.codes[key], nil
		},
		has: func(n string) bool { return slices.Contains(f.programs, n) },
		read: func(p string) (string, error) {
			if slices.Contains(f.denied, p) {
				return "", fs.ErrPermission
			}
			if v, ok := f.files[p]; ok {
				return v, nil
			}
			return "", fs.ErrNotExist
		},
		glob: func(pattern string) []string {
			var out []string
			for _, p := range slices.Concat(f.denied, keys(f.files)) {
				if ok, _ := path.Match(pattern, p); ok {
					out = append(out, p)
				}
			}
			slices.Sort(out)
			return out
		},
		stat: func(p string) (fs.FileInfo, error) {
			if _, ok := f.files[p]; ok {
				return info{at: testNow.Add(-f.ages[p])}, nil
			}
			return nil, fs.ErrNotExist
		},
		listeners: func(context.Context) ([]listener, error) { return f.ports, nil },
		diskSpace: func(context.Context, string) (uint64, uint64, error) { return 50, 100, nil },
		getenv:    func(string) string { return "" },
		now:       func() time.Time { return testNow },
	}
}

func keys(m map[string]string) []string {
	out := []string{}
	for k := range m {
		out = append(out, k)
	}
	return out
}

func status(c *Check) string {
	if c == nil {
		return "none"
	}
	return c.Status
}

func TestSSH(t *testing.T) {
	const main, drop = "/etc/ssh/sshd_config", "/etc/ssh/sshd_config.d/50-x.conf"
	inc := "Include sshd_config.d/*.conf\n"
	for name, c := range map[string]struct {
		main, drop     string
		denied         bool
		password, root string
	}{
		"defaults":           {main: "# nothing\n", password: "bad", root: "ok"},
		"hardened":           {main: "PasswordAuthentication no\nKbdInteractiveAuthentication no\nPermitRootLogin no\n", password: "ok", root: "ok"},
		"first value wins":   {main: inc + "PasswordAuthentication yes\nPermitRootLogin yes\n", drop: "PasswordAuthentication=no\nKbdInteractiveAuthentication no\nPermitRootLogin no\n", password: "ok", root: "ok"},
		"pam still asks":     {main: "PasswordAuthentication no\nUsePAM yes\n", password: "bad", root: "ok"},
		"key and code":       {main: "PasswordAuthentication no\nUsePAM yes\nAuthenticationMethods publickey,keyboard-interactive\nPermitRootLogin yes\n", password: "warn", root: "warn"},
		"root with keys":     {main: "PasswordAuthentication no\nKbdInteractiveAuthentication no\nPermitRootLogin yes\n", password: "ok", root: "ok"},
		"root by password":   {main: "PermitRootLogin yes\n", password: "bad", root: "bad"},
		"match reopens":      {main: "PasswordAuthentication no\nKbdInteractiveAuthentication no\nMatch User bob\n  PasswordAuthentication yes\n  PermitRootLogin yes\n", password: "warn", root: "warn"},
		"unreadable include": {main: inc + "PasswordAuthentication no\n", denied: true, password: "unknown", root: "unknown"},
		"set before include": {main: "PasswordAuthentication yes\nPermitRootLogin yes\n" + inc, denied: true, password: "bad", root: "bad"},
	} {
		f := fake{goos: "linux", files: map[string]string{main: c.main}, ports: anySSH}
		if c.drop != "" {
			f.files[drop] = c.drop
		}
		if c.denied {
			f.denied = []string{drop}
		}
		e := f.env()
		if got := status(sshPassword(context.Background(), e)); got != c.password {
			t.Errorf("%s: password %s, want %s", name, got, c.password)
		}
		if got := status(sshRoot(context.Background(), e)); got != c.root {
			t.Errorf("%s: root %s, want %s", name, got, c.root)
		}
	}
	if sshPassword(context.Background(), fake{goos: "linux"}.env()) != nil {
		t.Error("a check without an SSH server")
	}
}

func TestFirewallNeverLocksOutSSH(t *testing.T) {
	f := fake{goos: "linux", ports: []listener{{ip: "0.0.0.0", port: 2222}}, programs: []string{"ufw", "apt-get", "systemctl"}, files: map[string]string{
		"/etc/ufw/ufw.conf": "ENABLED=no\n", "/etc/ssh/sshd_config": "Port 2222\nPort 22; rm -rf /\n",
	}}
	c := firewall(context.Background(), f.env())
	if c.Status != "bad" {
		t.Fatal(c.Status)
	}
	var all []string
	for _, x := range c.Commands {
		all = append(all, x.Command)
	}
	want := []string{"sudo ufw allow 2222/tcp", "sudo ufw allow 80,443/tcp", "sudo ufw enable"}
	if !slices.Equal(all, want) {
		t.Errorf("%q", all)
	}
	f.files["/etc/ufw/ufw.conf"] = "ENABLED=yes\n"
	if c = firewall(context.Background(), f.env()); c.Status != "ok" {
		t.Error("enabled ufw", c.Status)
	}
	// Nothing recognisable and no rights to read the rules: say so.
	if c = firewall(context.Background(), fake{goos: "linux"}.env()); c.Status != "unknown" {
		t.Error("guessed", c.Status)
	}
}

func TestOtherSystems(t *testing.T) {
	ctx := context.Background()
	mac := fake{goos: "darwin", output: map[string]string{
		"/usr/libexec/ApplicationFirewall/socketfilterfw --getglobalstate": "Firewall is disabled. (State = 0)",
		"fdesetup status": "FileVault is On.",
		"defaults read /Library/Preferences/com.apple.SoftwareUpdate LastUpdatesAvailable": "2\n",
	}}.env()
	win := fake{goos: "windows", output: map[string]string{
		`powershell.exe -NoProfile -NonInteractive -Command Get-NetFirewallProfile | ForEach-Object { "$($_.Name)=$($_.Enabled)" }`: "Domain=True\r\nPublic=False\r\n",
	}}.env()
	bsd := fake{goos: "freebsd", files: map[string]string{"/etc/rc.conf": "pf_enable=\"YES\" # on\n"}}.env()
	for name, c := range map[string]struct{ got, want string }{
		"mac firewall":   {status(firewall(ctx, mac)), "warn"},
		"mac disk":       {status(encryption(ctx, mac)), "ok"},
		"mac updates":    {status(updates(ctx, mac)), "warn"},
		"mac clock":      {status(clockSync(ctx, mac)), "unknown"},
		"win firewall":   {status(firewall(ctx, win)), "bad"},
		"win updates":    {status(updates(ctx, win)), "unknown"},
		"bsd firewall":   {status(firewall(ctx, bsd)), "ok"},
		"nothing to ask": {status(encryption(ctx, fake{goos: "linux"}.env())), "unknown"},
	} {
		if c.got != c.want {
			t.Errorf("%s: %s, want %s", name, c.got, c.want)
		}
	}
}

func TestUpdatesAndDisk(t *testing.T) {
	ctx := context.Background()
	apt := fake{goos: "linux", programs: []string{"apt-get"}, files: map[string]string{"/var/lib/apt/lists": ""},
		output: map[string]string{"apt-get -s -o Debug::NoLocking=true --with-new-pkgs upgrade": "Reading...\nInst a (1)\nInst b (2)\nConf a\n"}}
	if c := updates(ctx, apt.env()); c.Status != "warn" || !strings.HasSuffix(c.Title.EN, ": 2") {
		t.Error(c.Status, c.Title.EN)
	}
	apt.files = nil
	if c := updates(ctx, apt.env()); c.Status != "unknown" {
		t.Error("an old list must not say all is well", c.Status)
	}
	tree := fake{goos: "linux", output: map[string]string{"lsblk -J -o TYPE,MOUNTPOINT": `{"blockdevices":[{"type":"disk","children":[{"type":"part","children":[{"type":"crypt","children":[{"type":"lvm","mountpoint":"/"}]}]}]}]}`}}
	if c := encryption(ctx, tree.env()); c.Status != "ok" {
		t.Error("luks", c.Status)
	}
}

func TestPorts(t *testing.T) {
	list := func(ports ...listener) *Check {
		return openPorts(context.Background(), fake{goos: "linux", ports: ports}.env())
	}
	if c := list(listener{ip: "127.0.0.1", port: 5432}, listener{ip: "0.0.0.0", port: 443}, listener{ip: "::", port: 22}, listener{ip: "10.0.0.2", port: 6379}); c.Status != "ok" {
		t.Error(c.Status, c.Why.EN)
	}
	if c := list(listener{ip: "0.0.0.0", port: 8000, process: "x"}); c.Status != "warn" {
		t.Error(c.Status)
	}
	if c := list(listener{ip: "::", port: 2375, process: "dockerd"}); c.Status != "bad" || !strings.Contains(c.Why.EN, "2375 (Docker API, dockerd)") {
		t.Error(c.Status, c.Why.EN)
	}
	if c := list(listener{ip: "203.0.113.5", port: 3306}); c.Status != "bad" {
		t.Error("public address", c.Status)
	}
}

func TestScore(t *testing.T) {
	items := []Check{{Status: "ok", weight: 2}, {Status: "bad", weight: 1}, {Status: "warn", weight: 1}, {Status: "unknown", weight: 50}, {Status: "ignored", weight: 50}}
	if got := score(items); got != 63 {
		t.Errorf("score %d", got)
	}
	if score(nil) != 0 {
		t.Error("nothing checked")
	}
}

func TestSlowAndAbsentChecks(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	release := make(chan struct{})
	defer close(release)
	got := runChecks(ctx, nil, []check{
		{id: "slow", look: func(context.Context, *env) *Check { <-release; return nil }},
		{id: "none", look: func(context.Context, *env) *Check { return nil }},
	})
	if len(got) != 1 || got[0].Status != "unknown" || got[0].Commands == nil {
		t.Fatalf("%+v", got)
	}
}

// Every system must give a complete list with both languages and never fail.
func TestEveryTextInBothLanguages(t *testing.T) {
	s := newService(t)
	for _, goos := range []string{"linux", "darwin", "windows", "freebsd"} {
		for _, programs := range [][]string{nil, {"apt-get", "ufw"}, {"apk"}} {
			f := fake{goos: goos, programs: programs, ports: anySSH, files: map[string]string{"/etc/ssh/sshd_config": "Include sshd_config.d/*.conf\n", "/etc/rc.conf": "", "/etc/crontab": ""}}
			e := f.env()
			if goos == "windows" {
				e.run = func(context.Context, string, ...string) (string, int, error) { return "", -1, errors.New("no") }
			}
			for _, c := range runChecks(context.Background(), e, s.checks) {
				texts := []core.Text{c.Title, c.Why}
				if c.Status == "bad" || c.Status == "warn" {
					texts = append(texts, c.Fix)
				}
				for _, x := range c.Commands {
					texts = append(texts, x.Label)
					if x.Command == "" {
						t.Errorf("%s %s: empty command", goos, c.ID)
					}
				}
				for _, x := range texts {
					if x.EN == "" || x.TR == "" || strings.Contains(x.EN+x.TR, "%!") {
						t.Errorf("%s %s: bad text %+v", goos, c.ID, x)
					}
				}
			}
		}
	}
}

func TestAppsWithoutABackup(t *testing.T) {
	s := newService(t)
	ctx, e := t.Context(), fake{goos: "linux"}.env()
	look := func(want string) {
		t.Helper()
		if c := s.appBackups(ctx, e); status(c) != want {
			t.Errorf("%+v, want %s", c, want)
		}
	}
	do := func(query string, args ...any) {
		t.Helper()
		if _, err := s.o.Store.DB.ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	add := func(id, driver string, age time.Duration, vols ...core.Volume) {
		t.Helper()
		a := core.App{ID: id, Slug: id, Name: id, Source: "image", Driver: driver, CurrentID: "d", Desired: "running", CreatedBy: "x", CreatedAt: testNow.Add(-age).UnixMilli()}
		if err := s.o.Store.CreateApp(ctx, a, nil, vols); err != nil {
			t.Fatal(err)
		}
	}
	day := 24 * time.Hour
	disk := core.Volume{Name: "data", Path: "/data"}
	add("plain", "docker", 30*day)
	add("new", "docker", time.Hour, disk)
	look("none")
	add("db", "docker", 30*day, disk)
	look("warn")
	backup := `INSERT INTO backups (id, kind, app_id, file, status, created_at) VALUES (?, 'app', 'db', ?, ?, ?)`
	do(backup, "b1", "f1", "done", testNow.Add(-10*day).UnixMilli())
	do(backup, "b2", "f2", "failed", testNow.UnixMilli())
	look("warn")
	do(backup, "b3", "f3", "done", testNow.Add(-day).UnixMilli())
	look("ok")
	add("project", "compose", 30*day)
	look("warn")
	do(`INSERT INTO settings (key, value) VALUES ('backup.nothing.project', 'true')`)
	look("ok")
}

func newService(t *testing.T) *Service {
	t.Helper()
	dir := t.TempDir()
	box, err := secret.Open(dir, "test")
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(storetest.Source(t, filepath.Join(dir, "db")), box)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	s := New(Options{Store: st, Access: func() string { return "public" }, Audit: st, DataDir: dir, MailReady: func() bool { return false }})
	s.env = fake{goos: "linux"}.env()
	s.listen = func() (string, bool, error) { return "127.0.0.1:7878", false, nil }
	return s
}

func TestRoutes(t *testing.T) {
	s := newService(t)
	ctx := context.Background()
	for _, id := range []string{"mine", "hidden"} {
		if err := s.o.Store.CreateApp(ctx, core.App{ID: id, Slug: id, Name: id, Source: "image", Driver: "docker", CurrentID: "d", Desired: "running", CreatedBy: "x"}, nil, nil); err != nil {
			t.Fatal(err)
		}
	}
	gin.SetMode(gin.TestMode)
	do := func(p *core.Principal, method, url string) (int, report, string) {
		r := gin.New()
		g := r.Group("", func(c *gin.Context) { httpx.SetUser(c, p) })
		s.Routes(nil, g)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(method, url, nil))
		var out report
		_ = json.Unmarshal(w.Body.Bytes(), &out)
		return w.Code, out, w.Body.String()
	}
	find := func(r report, id string) string {
		for _, c := range r.Items {
			if c.ID == id {
				return c.Status
			}
		}
		return "none"
	}
	looker := &core.Principal{UserID: "u", Caps: []core.Cap{core.CapSecurity}, Grants: []core.Grant{{Kind: core.GrantApp, TargetID: "mine", Level: core.LevelView}}}
	owner := &core.Principal{UserID: "o", Caps: []core.Cap{core.CapAll}}

	if code, _, _ := do(&core.Principal{}, http.MethodGet, "/security"); code != 403 {
		t.Error("no capability", code)
	}
	code, got, body := do(looker, http.MethodGet, "/security")
	if code != 200 || find(got, "panel.https") != "bad" || find(got, "apps.memory") != "warn" || got.Score <= 0 || strings.Contains(body, "hidden") {
		t.Fatalf("%d %s", code, body)
	}
	if code, _, _ := do(looker, http.MethodPost, "/security/panel.https/ignore"); code != 403 {
		t.Error("ignore needs settings", code)
	}
	if code, _, _ := do(owner, http.MethodPost, "/security/nope/ignore"); code != 404 {
		t.Error("unknown id", code)
	}
	if code, _, _ := do(owner, http.MethodPost, "/security/panel.https/ignore"); code != 200 {
		t.Fatal(code)
	}
	before := got.Score
	_, got, _ = do(owner, http.MethodGet, "/security")
	if find(got, "panel.https") != "ignored" || got.Score <= before {
		t.Error("ignored still counts", got.Score, before)
	}
	checked := got.CheckedAt
	s.now = func() time.Time { return time.Now().Add(time.Second) }
	_, got, _ = do(owner, http.MethodPost, "/security/run")
	if got.CheckedAt <= checked {
		t.Error("did not run again")
	}
	do(owner, http.MethodDelete, "/security/panel.https/ignore")
	if _, got, _ = do(owner, http.MethodGet, "/security"); find(got, "panel.https") != "bad" {
		t.Error("still ignored")
	}
}

func TestNobodyIsTold(t *testing.T) {
	s := newService(t)
	if c := s.told(t.Context(), nil); c.Status != "warn" || c.Link != "/notifications/channels" {
		t.Errorf("%+v", c)
	}
	add := `INSERT INTO channels (id, kind, name, config_enc, events, enabled, created_at) VALUES (?,'mail','x','','["app.crashed"]',?,1)`
	for id, on := range map[string]int{"off": 0, "on": 1} {
		if _, err := s.o.Store.DB.Exec(add, id, on); err != nil {
			t.Fatal(err)
		}
	}
	if c := s.told(t.Context(), nil); c.Status != "ok" {
		t.Errorf("%+v", c)
	}
}
