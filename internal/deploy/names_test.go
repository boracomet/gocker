package deploy

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/store/storetest"
)

// fakeNamer remembers where names lead.
type fakeNamer struct {
	mu       sync.Mutex
	everyone bool
	more     []string // domains at a company without a tunnel
	shared   []string // those of them that are for everybody
	fail     error
	at       map[string]string
	open     bool
	problem  core.Text
	woken    int
}

func (f *fakeNamer) Zones() []string { return append([]string{"example.com"}, f.more...) }
func (f *fakeNamer) Everyone() []string {
	if f.everyone {
		return append([]string{"example.com"}, f.shared...)
	}
	return f.shared
}
func (f *fakeNamer) Tunnels() []string { return []string{"example.com"} }
func (f *fakeNamer) set(host, to string, replace bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fail != nil && !replace {
		return f.fail
	}
	f.at[host] = to
	return nil
}
func (f *fakeNamer) Lead(_ context.Context, host string, ips []string, replace bool) error {
	return f.set(host, strings.Join(ips, " "), replace)
}
func (f *fakeNamer) Through(_ context.Context, host string, replace bool) error {
	return f.set(host, "tunnel", replace)
}
func (f *fakeNamer) Forget(_ context.Context, host string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fail != nil {
		return f.fail
	}
	delete(f.at, host)
	return nil
}
func (f *fakeNamer) Tunnel(string) (bool, core.Text) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.open, f.problem
}
func (f *fakeNamer) Wake() { f.mu.Lock(); f.woken++; f.mu.Unlock() }
func (f *fakeNamer) all() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return fmt.Sprint(f.at)
}

func TestNamesMadeHere(t *testing.T) {
	w := newWeb(t)
	n := &fakeNamer{at: map[string]string{}}
	app := w.addApp(nil, nil, nil)
	w.live(app.ID)
	a := "/apps/" + app.ID + "/domains"
	if status, code, _ := w.call("owner", "POST", a, `{"host":"a.example.com","via":"tunnel"}`); status != 403 || code != "no_domains" {
		t.Errorf("without an account: %d %s", status, code)
	}
	w.o.Names, w.o.RecordIPs = n, func(context.Context) []string { return []string{"203.0.113.7"} }
	if status, code, _ := w.call("owner", "POST", a, `{"host":"a.example.com","via":"magic"}`); status != 400 || code != "bad_choice" {
		t.Errorf("a strange way: %d %s", status, code)
	}
	n.fail = core.Conflict("record_exists", core.T("taken", "dolu"))
	if status, code, _ := w.call("owner", "POST", a, `{"host":"a.example.com","via":"record"}`); status != 409 || code != "record_exists" {
		t.Errorf("a name that leads elsewhere: %d %s", status, code)
	}
	if ds, _ := w.st.Domains(bg, app.ID); len(ds) != 0 {
		t.Fatal("the name was kept although it leads elsewhere", ds)
	}
	w.ok("owner", "POST", a, `{"host":"a.example.com","via":"record","replace":true}`)
	n.fail = nil
	w.ok("owner", "POST", a, `{"host":"t.example.com","via":"tunnel","https":false}`)
	if got := n.all(); got != "map[a.example.com:203.0.113.7 t.example.com:tunnel]" {
		t.Error(got)
	}
	through := func() (out []string) {
		for _, r := range w.router.all() {
			for _, h := range r.Hosts {
				if h.Tunnel {
					out = append(out, h.Host)
				}
			}
		}
		return out
	}
	if got := through(); !slices.Equal(got, []string{"t.example.com"}) {
		t.Error("through the tunnel:", got)
	}
	status := func(host string) string {
		ds, _ := w.st.Domains(bg, app.ID)
		for _, d := range ds {
			if d.Host == host {
				why, _ := core.ReadText(d.LastError)
				return d.Status + " " + why.EN
			}
		}
		return "gone"
	}
	if got := status("t.example.com"); got != "pending " {
		t.Error(got)
	}
	n.open = true
	w.TunnelsChanged()
	if got := status("t.example.com"); got != "active " {
		t.Error(got)
	}
	n.open, n.problem = false, core.T("broken", "bozuk")
	w.TunnelsChanged()
	if got := status("t.example.com"); got != "error broken" {
		t.Error(got)
	}
	var id string
	ds, _ := w.st.Domains(bg, app.ID)
	for _, d := range ds {
		if d.Host == "t.example.com" {
			id = d.ID
		}
		if d.Via == core.ViaTunnel && w.domainURL(app, d) != "https://t.example.com" {
			t.Error(w.domainURL(app, d))
		}
	}
	delete(n.at, "t.example.com") // somebody removed it at Cloudflare
	if out := w.ok("owner", "POST", a+"/"+id+"/check", ""); out["ok"] != false || !strings.Contains(fmt.Sprint(out["message"]), "broken") || n.at["t.example.com"] != "tunnel" {
		t.Error(out, n.all())
	}
	w.ok("owner", "DELETE", a+"/"+id, "")
	w.until("the record is gone", func() bool { return n.all() == "map[a.example.com:203.0.113.7]" })
	w.ok("owner", "DELETE", "/apps/"+app.ID, "")
	w.until("the other one too", func() bool { return n.all() == "map[]" })
}

func TestWhoMayMakeNames(t *testing.T) {
	b := newBench(t)
	b.o.Names = &fakeNamer{at: map[string]string{}}
	admin, dev := &core.Principal{UserID: "a", Caps: []core.Cap{core.CapSettings}}, &core.Principal{UserID: "d"}
	if len(b.zones(admin)) != 1 || len(b.zones(dev)) != 0 || b.mayLead(dev, core.ViaRecord, "a.example.com") == nil || b.mayLead(dev, "", "a.example.com") != nil {
		t.Error("only administrators at first")
	}
	b.o.Names.(*fakeNamer).everyone = true
	if len(b.zones(dev)) != 1 || b.mayLead(dev, core.ViaTunnel, "a.example.com") != nil {
		t.Error("the switch does nothing")
	}
}

// Whoever only manages an app may use the domains, but not take a site of somebody else offline.
func TestOnlyAdministratorsReplaceRecords(t *testing.T) {
	w := newWeb(t)
	n := &fakeNamer{at: map[string]string{"www.example.com": "198.51.100.1"}, everyone: true, fail: core.Conflict("record_exists", core.T("taken", "dolu"))}
	w.o.Names, w.o.RecordIPs = n, func(context.Context) []string { return []string{"203.0.113.7"} }
	app := w.addApp(nil, nil, nil)
	dev := &core.Principal{UserID: "d"}
	for _, via := range []string{core.ViaRecord, core.ViaTunnel} {
		want := core.Domain{Host: "www.example.com", Via: via, HTTPS: true}
		_, err := w.attach(bg, dev, app, want, true)
		if e := (*core.Error)(nil); !errors.As(err, &e) || e.Code != "record_not_yours" || e.Status != 403 {
			t.Errorf("%s: %v", via, err)
		}
	}
	if got := n.all(); got != "map[www.example.com:198.51.100.1]" {
		t.Error(got)
	}
	admin := &core.Principal{UserID: "a", Caps: []core.Cap{core.CapSettings}}
	if _, err := w.attach(bg, admin, app, core.Domain{Host: "www.example.com", Via: core.ViaRecord, HTTPS: true}, true); err != nil {
		t.Error(err)
	}
}

// Something broke off in the middle, so a record may be there although the app did not get the name.
func TestAFailedNameIsForgotten(t *testing.T) {
	w := newWeb(t)
	n := &slowNamer{fakeNamer: &fakeNamer{at: map[string]string{}, fail: core.Unavailable("company_away", core.T("away", "yok"))}}
	n.meanwhile = func() { n.at["a.example.com"] = "203.0.113.7" } // it is there, but the answer got lost
	w.o.Names, w.o.RecordIPs = n, func(context.Context) []string { return []string{"203.0.113.7"} }
	app := w.addApp(nil, nil, nil)
	if _, code, _ := w.call("owner", "POST", "/apps/"+app.ID+"/domains", `{"host":"a.example.com","via":"record"}`); code != "company_away" {
		t.Error(code)
	}
	n.mu.Lock()
	n.fail = nil
	n.mu.Unlock()
	w.leadDue()
	w.until("what may be there to be removed", func() bool { return n.all() == "map[]" })
}

// Gocker can be killed between taking a name from an app and removing its record. Then the next start has to know of it.
func TestANameIsNotedBeforeItGoes(t *testing.T) {
	storetest.FileOnly(t)
	w := newWeb(t)
	w.o.Names, w.o.RecordIPs = &fakeNamer{at: map[string]string{}}, func(context.Context) []string { return []string{"203.0.113.7"} }
	one, two := w.addApp(nil, nil, nil), w.addApp(nil, nil, nil)
	w.ok("owner", "POST", "/apps/"+one.ID+"/domains", `{"host":"a.example.com","via":"record"}`)
	w.ok("owner", "POST", "/apps/"+two.ID+"/domains", `{"host":"b.example.com","via":"record"}`)
	if _, err := w.st.DB.Exec(`CREATE TRIGGER too_early BEFORE DELETE ON domains WHEN NOT EXISTS (SELECT 1 FROM names_due WHERE host=OLD.host)
		BEGIN SELECT RAISE(ABORT, 'nobody would remember the record'); END`); err != nil {
		t.Fatal(err)
	}
	ds, _ := w.st.Domains(bg, one.ID)
	w.ok("owner", "DELETE", "/apps/"+one.ID+"/domains/"+ds[0].ID, "")
	w.ok("owner", "DELETE", "/apps/"+two.ID, "")
}

// Every account decides for itself who may use its domains, and a name belongs to the longest domain.
func TestDomainsOfSeveralAccounts(t *testing.T) {
	w := newWeb(t)
	n := &fakeNamer{at: map[string]string{}, more: []string{"example.org", "shop.example.org", "example.net"}, shared: []string{"example.org"}}
	w.o.Names, w.o.RecordIPs = n, func(context.Context) []string { return []string{"203.0.113.7"} }
	admin, dev := &core.Principal{UserID: "a", Caps: []core.Cap{core.CapSettings}}, &core.Principal{UserID: "d"}
	for _, c := range []struct {
		who       *core.Principal
		via, host string
		want      string
	}{
		{dev, core.ViaRecord, "a.example.org", ""}, {dev, core.ViaRecord, " https://A.Example.org/ ", ""}, {dev, core.ViaRecord, "*.example.org", ""},
		{dev, core.ViaRecord, "a.shop.example.org", "domain_not_shared"}, {dev, core.ViaRecord, "a.example.com", "domain_not_shared"},
		{dev, core.ViaRecord, "a.example.edu", "domain_not_connected"}, {dev, core.ViaRecord, "", "missing_host"},
		{dev, core.ViaTunnel, "a.example.org", "no_tunnel"}, {admin, core.ViaTunnel, "a.example.net", "no_tunnel"},
		{admin, core.ViaRecord, "a.shop.example.org", ""}, {admin, core.ViaTunnel, "a.example.com", ""},
	} {
		code := ""
		if e := (*core.Error)(nil); errors.As(w.mayLead(c.who, c.via, c.host), &e) {
			code = e.Code
		}
		if code != c.want {
			t.Errorf("%s %s %s: %q, want %q", c.who.UserID, c.via, c.host, code, c.want)
		}
	}
	app := w.addApp(nil, nil, nil)
	w.live(app.ID)
	out := w.ok("owner", "GET", "/apps/"+app.ID+"/domains", "")
	if got := fmt.Sprint(out["zones"], out["tunnels"], out["recordIps"]); got != "[example.com example.org shop.example.org example.net] [example.com] [203.0.113.7]" {
		t.Error(got)
	}
	w.ok("owner", "POST", "/apps/"+app.ID+"/domains", `{"host":"a.example.org","via":"record"}`)
	if n.all() != "map[a.example.org:203.0.113.7]" {
		t.Error(n.all())
	}
	if _, code, _ := w.call("owner", "PUT", "/address", `{"host":"example.org","via":"tunnel"}`); code != "no_tunnel" {
		t.Error(code)
	}
	w.ok("owner", "PUT", "/address", `{"host":"apps.example.org","via":"record"}`)
	if got := fmt.Sprint(w.ok("owner", "GET", "/address", "")["tunnels"]); got != "[example.com]" {
		t.Error(got)
	}
}

// The DNS company can be away in the very moment an app moves or a name is deleted.
func TestNamesFollowLater(t *testing.T) {
	b, _, _, _ := twoMachines(t)
	n := &fakeNamer{at: map[string]string{"a.example.com": "203.0.113.7", "old.example.com": "203.0.113.7"}, fail: errors.New("away")}
	b.o.Names, b.o.RecordIPs = n, func(context.Context) []string { return []string{"203.0.113.7"} }
	app := b.addApp(nil, nil, stored)
	b.must(b.st.AddDomain(bg, core.Domain{ID: "dom_a", AppID: app.ID, Host: "a.example.com", Via: core.ViaRecord, Status: domainActive}))
	b.live(app.ID)
	if d := b.move(app.ID, "srv_far"); d.Status != core.DeployLive {
		t.Fatalf("%+v", d)
	}
	b.leadNoLonger([]core.Domain{{Host: "old.example.com", Via: core.ViaRecord}, {Host: "panel.example.com", Via: core.ViaRecord}})
	b.o.PanelNames = func() []string { return []string{"panel.example.com"} } // it has another use now
	text := func() string {
		all, err := b.st.Domains(bg, app.ID)
		b.must(err)
		if all[0].Status != domainActive {
			t.Errorf("%+v", all[0])
		}
		return all[0].LastError
	}
	b.until("people to be told", func() bool { return strings.Contains(text(), "keeps trying") })
	b.shutdown()
	b.wg.Wait()

	fronts, names, panel := b.o.Fronts, b.o.Names, b.o.PanelNames
	n.mu.Lock()
	n.fail, n.at["panel.example.com"] = nil, "203.0.113.7"
	n.mu.Unlock()
	b.Service = b.open(b.st, b.o.DataDir)
	b.o.Fronts, b.o.Names, b.o.PanelNames = fronts, names, panel
	b.leadDue()
	if got := n.all(); got != "map[a.example.com:203.0.113.99 panel.example.com:203.0.113.7]" || text() != "" {
		t.Errorf("%s, %q", got, text())
	}
	var due int
	b.must(b.st.DB.QueryRow(`SELECT COUNT(*) FROM names_due`).Scan(&due))
	if due != 0 {
		t.Errorf("%d names are still due", due)
	}

	n.mu.Lock()
	n.fail = core.Conflict("record_exists", core.T("somebody changed it", "biri değiştirdi"))
	n.mu.Unlock()
	b.must(b.due(bg, b.st.DB, app.ID))
	b.leadDue()
	b.must(b.st.DB.QueryRow(`SELECT COUNT(*) FROM names_due`).Scan(&due))
	if due != 0 || !strings.Contains(text(), "somebody changed it") || strings.Contains(text(), "keeps trying") {
		t.Errorf("%d due, %q", due, text())
	}
}

// slowNamer does something else in the middle of a change.
type slowNamer struct {
	*fakeNamer
	meanwhile func()
}

func (n *slowNamer) during() {
	if do := n.meanwhile; do != nil {
		n.meanwhile = nil
		do()
	}
}
func (n *slowNamer) Lead(ctx context.Context, host string, ips []string, replace bool) error {
	n.during()
	return n.fakeNamer.Lead(ctx, host, ips, replace)
}
func (n *slowNamer) Forget(ctx context.Context, host string) error {
	n.during()
	return n.fakeNamer.Forget(ctx, host)
}

// A name can be deleted or given to another app in the very moment its record is being changed.
func TestNamesChangeWhileTheirRecordsDo(t *testing.T) {
	b := newBench(t)
	n := &slowNamer{fakeNamer: &fakeNamer{at: map[string]string{}}}
	b.o.Names, b.o.RecordIPs = n, func(context.Context) []string { return []string{"203.0.113.7"} }
	app := b.addApp(nil, nil, nil)
	name := core.Domain{ID: "dom_a", AppID: app.ID, Host: "a.example.com", Via: core.ViaRecord, Status: domainActive}
	b.must(b.st.AddDomain(bg, name))
	b.must(b.due(bg, b.st.DB, app.ID))
	n.meanwhile = func() {
		b.must(b.st.DeleteDomain(bg, app.ID, name.ID))
		b.leadNoLonger([]core.Domain{name})
	}
	b.leadDue()
	b.until("the record of the deleted name to go", func() bool { return n.all() == "map[]" })
	b.wg.Wait()

	b.leading.Lock() // so that only the look below does it
	b.leadNoLonger([]core.Domain{name})
	n.meanwhile = func() {
		b.must(b.st.AddDomain(bg, name))
		b.must(n.fakeNamer.Lead(bg, name.Host, []string{"203.0.113.7"}, false))
	}
	b.leading.Unlock()
	b.wg.Wait()
	if got := n.all(); got != "map[a.example.com:203.0.113.7]" {
		t.Error("the new app lost its record:", got)
	}
}

func TestNameWithoutLockIsLookedUpAgain(t *testing.T) {
	b := newBench(t)
	app := b.addApp(nil, nil, nil)
	for _, d := range []core.Domain{{Host: "new.example.com", CreatedAt: core.Now()}, {Host: "old.example.com", CreatedAt: 1}} {
		d.ID, d.AppID, d.Status = core.NewID("dom"), app.ID, domainPending
		b.must(b.st.AddDomain(bg, d))
	}
	b.o.LookupHost = func(context.Context, string) ([]string, error) { return []string{"203.0.113.7"}, nil }
	b.lookAtNames()
	all, err := b.st.Domains(bg, app.ID)
	b.must(err)
	for _, d := range all {
		if want := map[string]string{"new.example.com": domainActive, "old.example.com": domainPending}[d.Host]; d.Status != want {
			t.Errorf("%s is %s", d.Host, d.Status)
		}
	}
}

// TestNamesFollowAMove: the record shows the new machine, a name of the tunnel stays with the panel.
func TestNamesFollowAMove(t *testing.T) {
	b, _, there, fronts := twoMachines(t)
	n := &fakeNamer{at: map[string]string{"a.example.com": "203.0.113.7", "t.example.com": "tunnel", "*.example.com": "203.0.113.7"}}
	b.o.Names, b.o.RecordIPs = n, func(context.Context) []string { return []string{"203.0.113.7"} }
	there.with(func() {
		there.behave = func(_ core.InstanceSpec, i *core.Instance) error {
			i.ID, i.Addr = "0123456789abcdef", b.good
			return nil
		}
	})
	app := b.addApp(nil, nil, nil)
	for host, via := range map[string]string{"a.example.com": core.ViaRecord, "t.example.com": core.ViaTunnel, "*.example.com": core.ViaRecord} {
		b.must(b.st.AddDomain(bg, core.Domain{ID: core.NewID("dom"), AppID: app.ID, Host: host, Via: via, Status: domainPending}))
	}
	b.live(app.ID)
	if d := b.move(app.ID, "srv_far"); d.Status != core.DeployLive {
		t.Fatalf("%+v", d)
	}
	b.until("the record follows", func() bool {
		return n.all() == "map[*.example.com:203.0.113.7 a.example.com:203.0.113.99 t.example.com:tunnel]"
	})
	far, here := fronts.of("srv_far"), b.router.hosts(app.ID)
	if len(far) != 1 || len(far[0].Hosts) != 1 || far[0].Hosts[0].Host != "a.example.com" || !slices.Contains(here, "t.example.com:false") || !slices.Contains(here, "*.example.com:false") || slices.Contains(here, "a.example.com:false") {
		t.Errorf("there %+v, here %v", far, here)
	}
}

func TestFollow(t *testing.T) {
	b := newBench(t)
	b.tm.logLook = 5 * time.Millisecond
	app := b.addApp(nil, []core.EnvVar{{Key: "TOKEN", Value: "hunter2-hunter2", Secret: true}}, nil)
	prefix := strings.Repeat("x", maxLine-6)
	b.drv.with(func() { b.drv.logs = "one\ntoken hunter2-hunter2\n" + prefix + "hunter2-hunter2\n" })
	first := b.live(app.ID)
	ctx, cancel := context.WithCancel(t.Context())
	lines, ended := make(chan string, 10000), make(chan struct{})
	go func() {
		defer close(ended)
		b.Follow(ctx, app.ID, func(service, line string) {
			select {
			case lines <- service + "|" + line:
			default:
			}
		})
	}()
	for _, want := range []string{"|one", "|token " + maskText, "|" + prefix + "••…"} {
		if got := <-lines; got != want {
			t.Errorf("%q, want %q", got, want)
		}
	}
	asked := func() core.LogOptions {
		b.drv.mu.Lock()
		defer b.drv.mu.Unlock()
		return b.drv.asked
	}
	if o := asked(); !o.New || !o.Follow {
		t.Errorf("an app that ran before: %+v", o)
	}
	// A new version is read from its beginning.
	second := b.live(app.ID)
	if first.InstanceID == second.InstanceID {
		t.Fatal("the same instance")
	}
	b.until("the new version is read", func() bool {
		b.drv.mu.Lock()
		defer b.drv.mu.Unlock()
		return b.drv.whole[second.InstanceID]
	})
	// So is a copy that starts beside it.
	b.copies(app.ID, 2)
	b.reconcile(bg)
	a, err := b.st.App(bg, app.ID)
	b.must(err)
	copied := b.besides(a)
	if len(copied) != 1 {
		t.Fatalf("copies: %+v", copied)
	}
	b.until("the copy is read", func() bool {
		b.drv.mu.Lock()
		defer b.drv.mu.Unlock()
		return b.drv.whole[copied[0].ID]
	})
	cancel()
	<-ended
}

// TestOwnRecordNeedsNobody: who let Gocker make the record is not sent to the domain provider.
func TestOwnRecordNeedsNobody(t *testing.T) {
	b := newBench(t)
	b.o.PublicIPs = func(context.Context) []string { return []string{"203.0.113.7"} }
	var found []string
	var fail error
	b.o.LookupHost = func(context.Context, string) ([]string, error) { return found, fail }
	look := func(via string) string {
		return b.checkDNSOf(bg, core.App{}, core.Domain{Host: "a.example.com", Via: via}).Message.EN
	}
	for _, found = range [][]string{nil, {"198.51.100.1"}, {"203.0.113.7", "198.51.100.1"}} {
		if own, other := look(core.ViaRecord), look(""); !strings.Contains(own, "has created the DNS record") || !strings.Contains(other, "domain provider") {
			t.Errorf("%v: %q, by hand %q", found, own, other)
		}
	}
	if found = []string{"203.0.113.7"}; look(core.ViaRecord) != look("") {
		t.Error("a name that leads here:", look(core.ViaRecord))
	}
	if fail = errors.New("no network"); look(core.ViaRecord) != look("") {
		t.Error("the DNS is silent:", look(core.ViaRecord))
	}
}

func TestNameWithAStar(t *testing.T) {
	w := newWeb(t)
	n := &fakeNamer{at: map[string]string{}}
	w.o.Names = n
	w.o.RecordIPs = func(context.Context) []string { return []string{"203.0.113.10"} }
	w.o.PublicIPs = w.o.RecordIPs
	asked := make(chan string, 9)
	w.o.LookupHost = func(_ context.Context, host string) ([]string, error) { asked <- host; return nil, nil }
	app := w.addApp(nil, nil, nil)
	w.live(app.ID)
	a := "/apps/" + app.ID + "/domains"
	for body, want := range map[string]string{
		`{"host":"*.example.org"}`: "star_needs_dns", `{"host":"*.com","https":false}`: "bad_host", `{"host":"a.*.example.com"}`: "wildcard",
		`{"host":"*.a*.example.com"}`: "wildcard", `{"host":"*.localhost","https":false}`: "localhost", `{"host":"*"}`: "wildcard",
	} {
		if _, code, _ := w.call("owner", "POST", a, body); code != want {
			t.Errorf("%s: %s", body, code)
		}
	}
	d := w.ok("owner", "POST", a, `{"host":"*.Example.com","via":"record"}`)["item"].(map[string]any)
	if d["host"] != "*.example.com" || n.all() != "map[*.example.com:203.0.113.10]" {
		t.Error(d, n.all())
	}
	if host := <-asked; host != "gocker-check.example.com" {
		t.Error("looked up:", host)
	}
	w.ok("owner", "POST", a, `{"host":"*.example.org","https":false}`)
	r := w.ok("owner", "POST", a+"/"+w.domain(app.ID, "*.example.org").ID+"/check", "")
	if m := fmt.Sprint(r["message"]); !strings.Contains(m, "type A with the name *.example.org and the value 203.0.113.10") {
		t.Error(m)
	}
	// It works, but nobody can open a star. A new version is asked for one of its names.
	w.OnCert("*.example.com", nil)
	if v := w.ok("owner", "GET", "/apps/"+app.ID, "")["item"].(map[string]any); strings.Contains(fmt.Sprint(v["url"]), "*") {
		t.Error(v["url"])
	}
	if h := w.hostOf(bg, app); h != "www.example.com" {
		t.Error(h)
	}
	if w.domain(app.ID, "*.example.com").Status != domainActive {
		t.Error("not active")
	}
	routes, _, err := w.routes(bg)
	if err != nil || !strings.Contains(fmt.Sprint(routes), "*.example.com") {
		t.Error(routes, err)
	}
}

func (w *web) domain(appID, host string) core.Domain {
	ds, err := w.st.Domains(bg, appID)
	i := slices.IndexFunc(ds, func(d core.Domain) bool { return d.Host == host })
	if err != nil || i < 0 {
		w.t.Fatal(host, ds, err)
	}
	return ds[i]
}

// noNames is a panel without any account that looks after domains, as every new one.
type noNames struct{ *fakeNamer }

func (noNames) Zones() []string    { return nil }
func (noNames) Everyone() []string { return nil }

// The pages count what is in the lists. They do not open at all when one is null.
func TestNoAccountForDomainsYet(t *testing.T) {
	w := newWeb(t)
	w.o.Names = noNames{&fakeNamer{at: map[string]string{}}}
	app := w.addApp(nil, nil, nil)
	for _, path := range []string{"/address", "/apps/" + app.ID + "/domains"} {
		if _, list := w.ok("owner", "GET", path, "")["zones"].([]any); !list {
			t.Errorf("%s: zones is no list", path)
		}
	}
}
