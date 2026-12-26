package metrics

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/httpx"
	"github.com/boracomet/gocker/internal/prom"
	"github.com/boracomet/gocker/internal/secret"
	"github.com/boracomet/gocker/internal/store"
	"github.com/boracomet/gocker/internal/store/storetest"
)

func testStore(t *testing.T) *store.Store {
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
	return st
}

func TestCompute(t *testing.T) {
	t0 := time.UnixMilli(1_000_000)
	prev := raw{at: t0, busy: 10, total: 100, cpuOK: true, net: map[string]netCount{"eth0": {100, 100}, "eth1": {900, 900}}, netOK: true}
	cur := raw{at: t0.Add(2 * time.Second), busy: 12, total: 108, cpuOK: true, netOK: true,
		net: map[string]netCount{"eth0": {300, 500}, "eth1": {1, 1}, "new0": {5000, 5000}}}
	r := compute(prev, cur)
	if !r.CPUOK || r.CPU != 25 {
		t.Errorf("cpu = %v", r.CPU)
	}
	if r.NetRx != 100 || r.NetTx != 200 {
		t.Errorf("rates = %d %d: a reset or new interface must not count", r.NetRx, r.NetTx)
	}
	if r.MemOK || r.DiskOK {
		t.Error("unmeasured values marked as measured")
	}
	if compute(raw{}, cur).CPUOK {
		t.Error("a CPU figure without a first reading")
	}
}

func TestRealInterface(t *testing.T) {
	for name, want := range map[string]bool{
		"eth0": true, "enp3s0": true, "en0": true, "Wi-Fi": true, "Ethernet": true, "Local Area Connection": true, "vtnet0": true,
		"lo": false, "lo0": false, "docker0": false, "veth12": false, "br-ab": false, "utun3": false, "wg0": false, "Loopback Pseudo-Interface 1": false, "vEthernet (WSL)": false,
		"wlan0": true, "wlp2s0": true, "Ethernet 2.5G": true, "br0": false, "vmbr0": false, "bond0": false, "team0": false, "lagg0": false,
		"eth0.100": false, "vlan100": false, "lxdbr0": false, "incusbr0": false, "dummy0": false, "macvlan0": false,
	} {
		if realInterface(name) != want {
			t.Errorf("%s: want %v", name, want)
		}
	}
}

func TestRingAndBucket(t *testing.T) {
	r := ring{size: 3}
	b := bucket{width: 10}
	for i := int64(0); i < 60; i += 5 {
		if p, full := b.add(Reading{Sample: Sample{At: i, CPU: float64(i)}}); full {
			r.push(p)
		}
	}
	got := r.since(0)
	if len(got) != 3 || got[0].At != 20 || got[2].At != 40 || got[0].CPU != 22.5 {
		t.Fatalf("%+v", got)
	}
}

func TestStep(t *testing.T) {
	for name, want := range map[string]int{"1h": 60, "24h": 300, "7d": 2700, "30d": 9000} {
		sp := ranges[name]
		if got := stepFor(sp); got != want {
			t.Errorf("%s: step %d, want %d", name, got, want)
		}
		if name != "1h" && int(sp.length/time.Second)/stepFor(sp) > maxPoints {
			t.Errorf("%s: too many points", name)
		}
	}
}

func TestHistoryGapsAndCleaning(t *testing.T) {
	s := New(Options{Store: testStore(t)})
	now := time.UnixMilli(100 * 24 * 3600 * 1000)
	s.now = func() time.Time { return now }
	ctx := context.Background()
	at := func(d time.Duration) int64 { return now.Add(-d).UnixMilli() }
	s.save(ctx, "", 60, Sample{At: at(20 * time.Hour), CPU: 10})
	s.save(ctx, "", 60, Sample{At: at(2 * time.Hour), CPU: 20, DiskUsed: 8})
	s.save(ctx, "", 60, Sample{At: at(30 * time.Hour), CPU: 99})
	s.save(ctx, "", 900, Sample{At: at(31 * 24 * time.Hour), CPU: 99})
	_, pts, err := s.history(ctx, "", ranges["24h"])
	if err != nil || len(pts) != 2 || pts[0].CPU != 10 || pts[1].DiskUsed != 8 {
		t.Fatalf("gaps must stay gaps: %+v %v", pts, err)
	}
	s.clean(ctx)
	var n int
	if err := s.st.DB.QueryRow(`SELECT COUNT(*) FROM metrics`).Scan(&n); err != nil || n != 2 {
		t.Fatalf("rows after cleaning: %d %v", n, err)
	}
	// The ring fills in the minutes that are not stored yet, with the matching step.
	s.ring.push(Sample{At: at(time.Minute), CPU: 40})
	s.save(ctx, "", 60, Sample{At: at(50 * time.Minute), CPU: 30})
	step, pts, err := s.history(ctx, "", ranges["1h"])
	if err != nil || step != 60 || len(pts) != 2 || pts[1].CPU != 40 {
		t.Fatalf("1h after restart: %d %+v %v", step, pts, err)
	}
}

type fakeSource struct {
	mu sync.Mutex
	n  int
}

func (f *fakeSource) read(context.Context) raw {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.n++
	return raw{at: time.Now(), busy: float64(f.n), total: float64(f.n * 4), cpuOK: true, memOK: true, memUsed: 5, memTotal: 10}
}

func TestRunStreamsAndStops(t *testing.T) {
	s := New(Options{Store: testStore(t)})
	s.src, s.prime = &fakeSource{}, time.Millisecond
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { s.Run(ctx); close(done) }()
	ch, stop, err := s.watch("u")
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	select {
	case m := <-ch:
		if p := m.Data.(Sample); p.CPU != 25 {
			t.Errorf("first sample cpu = %v", p.CPU)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no sample")
	}
	if s.interval() != watchedEvery {
		t.Error("watched pace not used")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not end")
	}
	for range ch { // must be closed
	}
	var n int
	if err := s.st.DB.QueryRow(`SELECT COUNT(*) FROM metrics WHERE res=60`).Scan(&n); err != nil || n != 1 {
		t.Errorf("started minute not kept: %d %v", n, err)
	}
}

type fakeDriver struct {
	core.Driver
	list []core.Instance
	err  error
}

func (f fakeDriver) List(context.Context) ([]core.Instance, error) { return f.list, f.err }
func (f fakeDriver) Stats(context.Context, string) (core.InstanceStats, error) {
	return core.InstanceStats{CPUPercent: 10, MemoryBytes: 100}, nil
}

func TestDiskTraffic(t *testing.T) {
	for name, whole := range map[string]bool{
		"sda": true, "nvme0n1": true, "mmcblk0": true, "xvda": true, "vda": true, "disk0": true, "ada0": true, "C:": true,
		"sda1": false, "nvme0n1p2": false, "mmcblk0p1": false, "vda15": false, "dm-0": false, "md0": false, "loop3": false, "zram0": false, "sr0": false,
	} {
		if wholeDisk(name) != whole {
			t.Errorf("%s: %v", name, !whole)
		}
	}
	t0 := time.UnixMilli(1_000_000)
	prev := raw{at: t0, io: map[string]netCount{"sda": {1000, 50}}, ioOK: true}
	r := compute(prev, raw{at: t0.Add(2 * time.Second), io: map[string]netCount{"sda": {1200, 450}, "sdb": {9, 9}}, ioOK: true})
	if !r.IOOK || r.DiskRead != 100 || r.DiskWrite != 200 {
		t.Errorf("%+v", r)
	}
	if compute(raw{at: t0}, prev).IOOK {
		t.Error("a speed without a first reading")
	}

	// An app: the first look only remembers the totals, a container that started again counts from zero.
	at := func(sec int64, n ...uint64) counters {
		return counters{t0.Add(time.Duration(sec) * time.Second), [4]uint64(n)}
	}
	if got := (counters{}).until(at(0, 9, 9, 9, 9)); got != (Rates{}) {
		t.Errorf("first look: %+v", got)
	}
	if got := at(0, 100, 0, 50, 70).until(at(10, 200, 40, 10, 170)); got != (Rates{NetRx: 10, NetTx: 4, DiskWrite: 10}) {
		t.Errorf("second look: %+v", got)
	}
}

func TestSpeedsAreKept(t *testing.T) {
	s := New(Options{Store: testStore(t)})
	now := time.UnixMilli(1_800_000_000_000)
	s.now = func() time.Time { return now }
	s.save(context.Background(), "a", 60, Sample{At: now.Add(-time.Minute).UnixMilli(), DiskRead: 7, DiskWrite: 8, NetRx: 9})
	_, points, err := s.history(context.Background(), "a", ranges["1h"])
	if err != nil || len(points) != 1 || points[0].DiskRead != 7 || points[0].DiskWrite != 8 || points[0].NetRx != 9 {
		t.Fatalf("%+v %v", points, err)
	}
}

func TestAppsAndAccess(t *testing.T) {
	st := testStore(t)
	ctx := context.Background()
	for _, id := range []string{"a", "b"} {
		if err := st.CreateApp(ctx, core.App{ID: id, Slug: id, Name: id, Source: "image", Driver: "docker", CreatedBy: "x"}, nil, nil); err != nil {
			t.Fatal(err)
		}
	}
	s := New(Options{Store: st, Drivers: core.NewDrivers(map[string]core.Driver{
		"docker": fakeDriver{list: []core.Instance{{ID: "1", AppID: "a", Running: true}, {ID: "2", AppID: "a", Running: true}, {ID: "3", AppID: "b", Running: true}, {ID: "4", AppID: "gone", Running: true}}},
		"other":  fakeDriver{err: errors.New("down")},
	})})
	s.sampleApps(ctx)
	if u := s.AppUsage(); len(u) != 2 || u[0].MemoryBytes != 200 || u[0].Instances != 2 {
		t.Fatalf("%+v", u)
	}

	gin.SetMode(gin.TestMode)
	viewA := &core.Principal{UserID: "u", Grants: []core.Grant{{Kind: core.GrantApp, TargetID: "a", Level: core.LevelView}}}
	get := func(p *core.Principal, url string) (int, string) {
		r := gin.New()
		g := r.Group("", func(c *gin.Context) { httpx.SetUser(c, p) })
		s.Routes(nil, g)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, url, nil))
		return w.Code, w.Body.String()
	}
	for url, want := range map[string]int{"/metrics?app=a": 200, "/metrics?app=b": 404, "/metrics?app=nope": 404, "/metrics": 403, "/system": 403, "/metrics/apps": 200, "/metrics/stream": 403} {
		if code, _ := get(viewA, url); code != want {
			t.Errorf("%s: %d, want %d", url, code, want)
		}
	}
	viewA.Caps = []core.Cap{core.CapMonitoring}
	_, body := get(viewA, "/metrics/apps")
	var out struct{ Items []appItem }
	if err := json.Unmarshal([]byte(body), &out); err != nil || len(out.Items) != 1 || out.Items[0].AppID != "a" {
		t.Errorf("only visible apps: %s", body)
	}
	if code, _ := get(viewA, "/metrics?range=2y"); code != 400 {
		t.Error("bad range accepted")
	}
}

// The bytes of a card must not be counted again for the bond, VLAN or bridge on top of it.
func TestCards(t *testing.T) {
	one := netCount{1, 1}
	all := map[string]netCount{"eth0": one, "eth1": one, "bond0": one, "bond0.5": one, "br0": one, "lan": one}
	device := func(name string) bool { return name == "eth0" || name == "eth1" }
	if got := cards(all, device); len(got) != 2 {
		t.Errorf("devices: %v", got)
	}
	// Inside a container no interface is a device; then the names decide.
	if got := cards(all, func(string) bool { return false }); len(got) != 3 || got["bond0"] == one || got["br0"] == one {
		t.Errorf("names: %v", got)
	}
}

func TestReclaimable(t *testing.T) {
	const stats = "13 1 0x01 96 26112 5 9\nname                            type data\nhits                            4    123\nc_min                           4    1000\nsize                            4    9000\n"
	if got := reclaimable(stats); got != 8000 {
		t.Error(got)
	}
	if got := reclaimable("c_min 4 1000\nsize 4 10\n"); got != 0 {
		t.Error("below the minimum:", got)
	}
}

func TestPanicCostsOneFigure(t *testing.T) {
	h := &hostSource{dirs: []string{t.TempDir()}}
	for range 2 {
		h.part("load", func() { panic("index out of range") })
	}
	if !h.broken["load"] {
		t.Error("not noted")
	}
	if r := h.read(context.Background()); !r.memOK || !r.diskOK {
		t.Error("the machine itself is not measured")
	}
}

func TestLiveViewsPerPerson(t *testing.T) {
	s := New(Options{Store: testStore(t)})
	var stops []func()
	for range maxPerPerson {
		_, stop, err := s.watch("greedy")
		if err != nil {
			t.Fatal(err)
		}
		stops = append(stops, stop)
	}
	if _, _, err := s.watch("greedy"); !errors.Is(err, core.ErrTooMany) {
		t.Error("one person took more than their share:", err)
	}
	if _, _, err := s.watch("owner"); err != nil {
		t.Error("somebody else is locked out:", err)
	}
	stops[0]()
	if _, _, err := s.watch("greedy"); err != nil {
		t.Error("a closed view still counts:", err)
	}
}

func TestMachine(t *testing.T) {
	s := New(Options{Store: testStore(t)})
	if m := s.Machine(t.Context()); m.Name == "" || m.Cores < 1 || m.CPU != -1 || m.MemTotal != 0 || m.DiskTotal != 0 {
		t.Errorf("before the first look: %+v", m)
	}
	s.latest = Reading{Sample: Sample{At: 1, CPU: 7, MemUsed: 5, DiskUsed: 6}, CPUOK: true, DiskOK: true, MemTotal: 777, DiskTotal: 888}
	if m := s.Machine(t.Context()); m.CPU != 7 || m.DiskUsed != 6 || m.DiskTotal != 888 || m.MemTotal != 0 {
		t.Errorf("%+v", m)
	}
	for in, want := range map[string]string{"darwin 15.2": "macOS 15.2", "ubuntu 24.04": "Ubuntu 24.04", "": ""} {
		if got := systemName(in); got != want {
			t.Errorf("%q: %q", in, got)
		}
	}
}

func TestAppViewDoesNotShowTheMachine(t *testing.T) {
	st := testStore(t)
	if err := st.CreateApp(context.Background(), core.App{ID: "a", Slug: "a", Name: "a", Source: "image", Driver: "docker", CreatedBy: "maker"}, nil, nil); err != nil {
		t.Fatal(err)
	}
	s := New(Options{Store: st})
	s.latest = Reading{Sample: Sample{At: 1}, MemTotal: 777, DiskTotal: 888}
	gin.SetMode(gin.TestMode)
	view := []core.Grant{{Kind: core.GrantApp, TargetID: "a", Level: core.LevelView}}
	for name, c := range map[string]struct {
		p     *core.Principal
		code  int
		total float64
	}{
		"guest":              {&core.Principal{UserID: "g", Grants: view}, 200, 0},
		"sees the machine":   {&core.Principal{UserID: "m", Grants: view, Caps: []core.Cap{core.CapMonitoring}}, 200, 777},
		"made it, may again": {&core.Principal{UserID: "maker", Caps: []core.Cap{core.CapAppsCreate}}, 200, 0},
		"made it, once":      {&core.Principal{UserID: "maker"}, 404, 0},
	} {
		r := gin.New()
		s.Routes(nil, r.Group("", func(ctx *gin.Context) { httpx.SetUser(ctx, c.p) }))
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/metrics?app=a", nil))
		var out map[string]any
		_ = json.Unmarshal(w.Body.Bytes(), &out)
		if total, _ := out["memoryTotal"].(float64); w.Code != c.code || total != c.total {
			t.Errorf("%s: %d %s", name, w.Code, w.Body.String())
		}
	}
}

func TestPageForOtherPrograms(t *testing.T) {
	st := testStore(t)
	for _, id := range []string{"a", "b"} {
		if err := st.CreateApp(t.Context(), core.App{ID: id, Slug: "slug-" + id, Name: id, Source: "image", Driver: "docker"}, nil, nil); err != nil {
			t.Fatal(err)
		}
	}
	s := New(Options{Store: st, Drivers: core.NewDrivers(map[string]core.Driver{"docker": fakeDriver{list: []core.Instance{{ID: "1", AppID: "a", Running: true}, {ID: "2", AppID: "b", Running: true}}}})})
	s.Export(func(_ context.Context, _ *core.Principal, out *prom.Page) error {
		out.Gauge("more", "From elsewhere.", 1)
		return nil
	})
	s.latest = Reading{Sample: Sample{At: 1, CPU: 25, MemUsed: 5}, CPUOK: true, MemOK: true, MemTotal: 10, Cores: 4}
	s.sampleApps(t.Context())
	gin.SetMode(gin.TestMode)
	p := &core.Principal{UserID: "u", Grants: []core.Grant{{Kind: core.GrantApp, TargetID: "a", Level: core.LevelView}}}
	r := gin.New()
	s.Routes(nil, r.Group("", func(c *gin.Context) { httpx.SetUser(c, p) }))
	get := func() *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/metrics/prometheus", nil))
		return w
	}
	if w := get(); w.Code != 403 {
		t.Error("without the right to see the machine:", w.Code)
	}
	p.Caps = []core.Cap{core.CapMonitoring}
	w := get()
	got := w.Body.String()
	for _, want := range []string{"\ngocker_machine_cpu_ratio 0.25\n", "gocker_machine_memory_total_bytes 10\n", `gocker_app_memory_bytes{app="slug-a"} `, "\nmore 1\n"} {
		if !strings.Contains(got, want) {
			t.Errorf("%q is missing in\n%s", want, got)
		}
	}
	if strings.Contains(got, "slug-b") || strings.Contains(got, "disk_total") || !strings.HasPrefix(w.Header().Get("Content-Type"), "text/plain; version=0.0.4") {
		t.Errorf("another app, or a number nobody measured: %v\n%s", w.Header(), got)
	}
}

func TestFullerDiskCounts(t *testing.T) {
	var r raw
	r.disk(100, 1000, true)
	r.disk(90, 100, false)
	r.disk(500, 1000, false)
	got := compute(raw{}, r)
	if got.FullUsed != 90 || got.FullTotal != 100 {
		t.Errorf("%+v", got)
	}
	if !got.DiskOK || got.DiskUsed != 100 || got.DiskTotal != 1000 {
		t.Errorf("the history has to stay with one disk: %+v", got)
	}
}

// lateDriver lists many apps, and none of them says how it is within the time it gets.
type lateDriver struct {
	fakeDriver
	asked *atomic.Int32
}

func (l lateDriver) Stats(ctx context.Context, _ string) (core.InstanceStats, error) {
	l.asked.Add(1)
	<-ctx.Done()
	return core.InstanceStats{}, ctx.Err()
}

type bareDriver struct{ fakeDriver }

func (bareDriver) Stats(context.Context, string) (core.InstanceStats, error) {
	return core.InstanceStats{MemoryBytes: 1, NoTraffic: true}, nil
}

func TestHalfDeadServerHoldsNobodyUp(t *testing.T) {
	asked := &atomic.Int32{}
	var many []core.Instance
	for range 40 {
		many = append(many, core.Instance{ID: core.NewID("i"), AppID: "far", Running: true})
	}
	one := func(app string) fakeDriver {
		return fakeDriver{list: []core.Instance{{ID: app, AppID: app, Running: true}}}
	}
	s := New(Options{Store: testStore(t), Drivers: core.NewDrivers(map[string]core.Driver{
		"docker": &lateDriver{fakeDriver{list: many}, asked}, "process": &bareDriver{one("bare")}, "compose": &fakeDriver{list: one("near").list}})})
	s.wait = 50 * time.Millisecond
	found := s.collect(context.Background())
	if n := asked.Load(); n > lateMax+statsParallel {
		t.Errorf("asked %d times although nothing came", n)
	}
	if _, ok := found["near"]; !ok || !found["bare"].NoTraffic || found["near"].NoTraffic {
		t.Errorf("%+v", found)
	}
}
