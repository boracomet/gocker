package scan

import (
	"archive/tar"
	"bytes"
	"context"
	"database/sql"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/boracomet/gocker/internal/core"
)

const bookworm = "ID=debian\nVERSION_ID=\"12\"\nPRETTY_NAME=\"Debian GNU/Linux 12 (bookworm)\"\n"

// box is the content of an image: files, and folders by their name with a slash behind it.
type box map[string]string

func (b box) open(_ context.Context, name string) (core.File, io.ReadCloser, error) {
	if text, ok := b[name]; ok {
		return core.File{Name: filepath.Base(name), Kind: core.FileFile, Size: int64(len(text))}, io.NopCloser(strings.NewReader(text)), nil
	}
	var out bytes.Buffer
	w := tar.NewWriter(&out)
	found := false
	for file, text := range b {
		if rest, ok := strings.CutPrefix(file, name+"/"); ok {
			found = true
			_ = w.WriteHeader(&tar.Header{Name: filepath.Base(name) + "/" + rest, Mode: 0o600, Size: int64(len(text)), Typeflag: tar.TypeReg})
			_, _ = io.WriteString(w, text)
		}
	}
	_ = w.Close()
	if found {
		return core.File{Name: filepath.Base(name), Kind: core.FileFolder}, io.NopCloser(&out), nil
	}
	return core.File{}, nil, core.Bad("path", "no_file", core.T("no", "yok"))
}

// yard is a driver whose containers are boxes.
type yard struct {
	core.Driver
	runs   []core.Instance
	images []core.Image
	boxes  map[string]box
	broken error
	opened int
}

func (y *yard) List(context.Context) ([]core.Instance, error)        { return y.runs, y.broken }
func (y *yard) Images(context.Context, string) ([]core.Image, error) { return y.images, nil }
func (y *yard) ReadFile(ctx context.Context, id, name string) (core.File, io.ReadCloser, error) {
	y.opened++
	return y.boxes[id].open(ctx, name)
}

func names(list []pkg) string {
	var out []string
	for _, p := range list {
		out = append(out, p.Eco+" "+p.Name+" "+p.Version)
	}
	return strings.Join(out, "\n")
}

func TestReadImage(t *testing.T) {
	dpkg := `Package: libssl3
Status: install ok installed
Source: openssl
Version: 3.0.11-1~deb12u2
Description: Secure Sockets Layer toolkit
 Version: not this one

Package: libc6
Status: install ok installed
Source: glibc (2.36-9+deb12u3)
Version: 2.36-9+deb12u3+b1

Package: gone
Status: deinstall ok config-files
Version: 1.0

Package: linux-libc-dev
Status: install ok installed
Source: linux
Version: 6.1.0-1

Package: openssl
Status: install ok installed
Version: 3.0.11-1~deb12u2
`
	apk := "C:Q1\nP:libcrypto3\nV:3.1.4-r1\no:openssl\nF:lib\n\nP:busybox\nV:1.36.1-r2\n\nP:linux-pam\nV:1.5.2-r1\n"
	for name, c := range map[string]struct {
		box        box
		want, note string
		count      int
	}{
		"debian": {box{"/etc/os-release": bookworm, "/var/lib/dpkg/status": dpkg},
			"Debian:12 openssl 3.0.11-1~deb12u2\nDebian:12 glibc 2.36-9+deb12u3", "", 2},
		"no package manager": {box{"/usr/lib/os-release": bookworm, "/var/lib/dpkg/status.d/tzdata": "Package: tzdata\nVersion: 2024a-0\n",
			"/var/lib/dpkg/status.d/tzdata.md5sums": "Package: no\nVersion: 1\n"}, "Debian:12 tzdata 2024a-0", "", 1},
		"alpine": {box{"/etc/os-release": "ID=alpine\nVERSION_ID=3.18.4", "/lib/apk/db/installed": apk},
			"Alpine:v3.18 openssl 3.1.4-r1\nAlpine:v3.18 busybox 1.36.1-r2\nAlpine:v3.18 linux-pam 1.5.2-r1", "", 3},
		"one program":  {box{"/app": "x"}, "", "no list of its packages", 0},
		"old rpm":      {box{"/etc/os-release": "ID=centos\nVERSION_ID=8", "/var/lib/rpm/Packages": "x"}, "", "old form", 0},
		"nobody knows": {box{"/etc/os-release": "ID=kali\nVERSION_ID=2026.1", "/var/lib/dpkg/status": dpkg}, "", "nothing about this system", 2},
		"long lines":   {box{"/etc/os-release": bookworm, "/var/lib/dpkg/status": "Package: a\nConffiles: " + strings.Repeat("x", 100_000) + "\nVersion: 1\n"}, "Debian:12 a 1", "", 1},
	} {
		im := Image{File: "img"}
		list, err := readImage(context.Background(), c.box.open, t.TempDir(), &im)
		if err != nil || names(list) != c.want || im.Packages != c.count || !strings.Contains(im.Note.EN, c.note) || (c.note == "") != im.Note.IsZero() {
			t.Errorf("%s: %v, %d packages, %q\n%s", name, err, im.Packages, im.Note.EN, names(list))
		}
		for _, p := range list {
			if p.File != "img" {
				t.Errorf("%s: %+v", name, p)
			}
		}
	}
	away := errors.New("away")
	if _, err := readImage(context.Background(), func(context.Context, string) (core.File, io.ReadCloser, error) { return core.File{}, nil, away }, t.TempDir(), &Image{}); !errors.Is(err, away) {
		t.Errorf("a container that cannot be read is not an empty one: %v", err)
	}
	if _, err := io.ReadAll(&shortened{r: strings.NewReader("12345"), left: 4}); !errors.Is(err, errListTooLong) {
		t.Errorf("cut off without a word: %v", err)
	}
}

// header writes what rpm keeps about a package.
func header(name, version, release, source string, epoch uint32) []byte {
	var index, data []byte
	entry := func(tag, kind uint32, value []byte) {
		for _, n := range []uint32{tag, kind, uint32(len(data)), 1} {
			index = binary.BigEndian.AppendUint32(index, n)
		}
		data = append(data, value...)
	}
	for tag, s := range []string{name, version, release} {
		entry(uint32(1000+tag), 6, append([]byte(s), 0))
	}
	if epoch > 0 {
		entry(1003, 4, binary.BigEndian.AppendUint32(nil, epoch))
	}
	entry(1044, 6, append([]byte(source), 0))
	out := binary.BigEndian.AppendUint32(nil, uint32(len(index)/16))
	out = binary.BigEndian.AppendUint32(out, uint32(len(data)))
	return append(append(out, index...), data...)
}

func TestReadRPM(t *testing.T) {
	file := filepath.Join(t.TempDir(), "rpmdb.sqlite")
	db, err := sql.Open("sqlite", "file:"+file+"?_pragma=journal_mode(wal)&_pragma=wal_autocheckpoint(0)")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err = db.Exec(`CREATE TABLE Packages (hnum INTEGER PRIMARY KEY, blob BLOB NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	broken := header("broken", "1", "1", "", 0)
	binary.BigEndian.PutUint32(broken, 1<<30)
	if _, err = db.Exec(`PRAGMA wal_checkpoint(TRUNCATE)`); err != nil {
		t.Fatal(err)
	}
	for _, b := range [][]byte{
		header("openssl-libs", "3.0.7", "24.el9", "openssl-3.0.7-24.el9.src.rpm", 1),
		header("gpg-pubkey", "1", "1", "", 0), header("kernel-headers", "5.14", "1", "kernel-5.14-1.src.rpm", 0), broken, {1, 2},
		header("tzdata", "2024a", "1.el9", "", 0),
	} {
		if _, err = db.Exec(`INSERT INTO Packages (blob) VALUES (?)`, b); err != nil {
			t.Fatal(err)
		}
	}
	raw, err := os.ReadFile(file) // while it is still open: all packages are only in the second file, as in real images
	if err != nil {
		t.Fatal(err)
	}
	last, err := os.ReadFile(file + "-wal")
	if err != nil || len(last) == 0 {
		t.Fatal(len(last), err)
	}
	for id, want := range map[string]string{
		"rocky": "Rocky Linux:9 openssl 1:3.0.7-24.el9\nRocky Linux:9 tzdata 2024a-1.el9",
		"rhel": "Red Hat:enterprise_linux:9::baseos openssl-libs 1:3.0.7-24.el9\nRed Hat:enterprise_linux:9::appstream openssl-libs 1:3.0.7-24.el9\n" +
			"Red Hat:enterprise_linux:9::baseos tzdata 2024a-1.el9\nRed Hat:enterprise_linux:9::appstream tzdata 2024a-1.el9",
	} {
		dir := filepath.Join(t.TempDir(), "new")
		im := Image{}
		in := box{"/etc/os-release": "ID=" + id + "\nVERSION_ID=9.6", "/var/lib/rpm/rpmdb.sqlite": string(raw), "/usr/lib/sysimage/rpm/rpmdb.sqlite": string(raw)}
		if id == "rocky" { // and somebody has put a list of another system beside it
			in["/var/lib/rpm/rpmdb.sqlite-wal"], in["/var/lib/dpkg/status"] = string(last), "Package: a\nVersion: 1\n"
		} else { // the first one is there, but empty
			in["/usr/lib/sysimage/rpm/rpmdb.sqlite-wal"] = string(last)
		}
		list, err := readImage(context.Background(), in.open, dir, &im)
		if err != nil || names(list) != want || im.Packages != 2 {
			t.Errorf("%s: %v, %d packages\n%s", id, err, im.Packages, names(list))
		}
	}
}

func (b *bench) images(place string, y *yard) {
	b.s.o.Drivers.Set(place, y)
}

// cve is an entry as osv.dev has it for the packages of a system.
func cve(eco, name, number, fixed, extra string) string {
	r := "0"
	if fixed != "" {
		r += " " + fixed
	}
	return entry(eco, name, `"details":"Something is wrong.\nMore.","upstream":[`+number+`]`+extra, r)
}

func TestImageOfReadyMadeApp(t *testing.T) {
	b := newBench(t)
	b.must(b.st.SetSetting(context.Background(), settingsKey, Settings{Online: true, AfterDeploy: true}))
	const worst, bad = `,"severity":[{"type":"CVSS_V3","score":"CVSS:3.1/AV:N/AC:L/PR:N/UI:N/S:U/C:H/I:H/A:H"}]`, `,"severity":[{"type":"CVSS_V3","score":"CVSS:3.1/AV:N/AC:L/PR:N/UI:N/S:U/C:N/I:N/A:H"}]`
	b.osv.hits["openssl@3.0.11-1"] = []string{"DEBIAN-CVE-1", "DEBIAN-CVE-2", "DEBIAN-CVE-3", "DSA-7", "DEBIAN-CVE-4"}
	b.osv.entries["DEBIAN-CVE-1"] = cve("Debian:12", "openssl", `"CVE-1"`, "3.0.13-1", worst)
	b.osv.entries["DEBIAN-CVE-2"] = cve("Debian:12", "openssl", `"CVE-2"`, "3.0.14-1", bad)
	b.osv.entries["DEBIAN-CVE-3"] = cve("Debian:12", "openssl", `"CVE-3"`, "", bad)
	b.osv.entries["DEBIAN-CVE-4"] = `"upstream":["CVE-4"],"affected":[{"package":{"ecosystem":"Debian:12","name":"openssl"},"ranges":[{"type":"ECOSYSTEM","events":[{"introduced":"0"},{"fixed":"3.0.15-1"}]}],"ecosystem_specific":{"urgency":"unimportant"}}]` + worst
	b.osv.entries["DSA-7"] = cve("Debian:12", "openssl", `"CVE-1","CVE-2"`, "3.0.14-1", worst)
	b.app("app_1", func(a *core.App) { a.Source, a.RepoID, a.Image = core.SourceImage, "", "nginx:1.25" })
	y := &yard{images: []core.Image{{Container: "c", Name: "nginx:1.25"}}, boxes: map[string]box{"c": {
		"/etc/os-release": bookworm, "/var/lib/dpkg/status": "Package: libssl3\nStatus: install ok installed\nSource: openssl\nVersion: 3.0.11-1\n"}}}
	b.images(core.DriverDocker, y)
	if v := b.get("app_1"); v.Status != "never" {
		t.Errorf("%+v", v)
	}
	if code, raw := b.call("owner", "POST", "/apps/app_1/scan", ""); code != 409 {
		t.Error("there is nothing to look into before the first version: ", code, raw)
	}
	d := b.version("app_1", "")
	y.runs = []core.Instance{{ID: "old", AppID: "app_1", DeploymentID: "dep_old", Running: true}, {ID: "c", AppID: "app_1", DeploymentID: d}}
	b.run()
	b.news()
	b.wait("scan", func() bool { return b.get("app_1").Status == "done" })
	v := b.get("app_1")
	if want := "critical nginx:1.25 openssl 3.0.11-1 CVE-1 fixed:3.0.13-1\nhigh nginx:1.25 openssl 3.0.11-1 CVE-2 fixed:3.0.14-1\nlow nginx:1.25 openssl 3.0.11-1 CVE-4 fixed:3.0.15-1"; brief(v.Findings) != want {
		t.Errorf("got\n%s", brief(v.Findings))
	}
	if len(v.Images) != 1 || v.Images[0].System != "Debian GNU/Linux 12 (bookworm)" || v.Images[0].Packages != 1 || v.Images[0].Unfixed != (Counts{High: 1}) || v.Images[0].Over || len(v.Notes) != 0 || !v.Online {
		t.Errorf("%+v", v)
	}
	f := v.Findings[0]
	if f.Kind != KindImage || f.Link != "https://osv.dev/vulnerability/DEBIAN-CVE-1" || !strings.Contains(f.Fix.EN, "newest copy of this image") || !strings.Contains(f.Detail.EN, "Something is wrong.") {
		t.Errorf("%+v", f)
	}
	b.with(func() {
		if len(b.told) != 1 || !strings.Contains(b.told[0].Body.EN, "New: 1 urgent.") || len(b.took) != 0 {
			t.Errorf("only what is urgent in an image is worth a message: %+v", b.told)
		}
	})
	if code, raw := b.call("owner", "POST", "/apps/app_1/scan/ignore", `{"key":"`+f.Key+`","ignored":true}`); code != 200 {
		t.Error(code, raw)
	}
	if _, raw := b.call("owner", "GET", "/scans", ""); !strings.Contains(raw, `"counts":{"critical":0,"high":1,"medium":0,"low":1}`) {
		t.Error(raw)
	}

	// The same version is not looked at again, the next one is. What was ignored stays so when the image is newer.
	opened := y.opened
	b.s.look(context.Background(), true)
	y.images[0].Name = "nginx:1.26"
	d = b.version("app_1", "")
	y.runs[1].DeploymentID = d
	if y.opened != opened {
		t.Error("looked at the same version twice")
	}
	b.news()
	b.wait("second scan", func() bool {
		v := b.get("app_1")
		return v.Status == "done" && len(v.Images) == 1 && v.Images[0].Name == "nginx:1.26"
	})
	if v := b.get("app_1"); v.Findings[0].Key != f.Key || !v.Findings[0].Ignored || v.Counts != (Counts{High: 1, Low: 1}) {
		t.Errorf("%+v", v)
	}

	// A hole without a fix comes into the list on the day it gets one, without opening the image again.
	opened = y.opened
	b.osv.with(func() {
		b.osv.revision = "2"
		b.osv.entries["DEBIAN-CVE-3"] = cve("Debian:12", "openssl", `"CVE-3"`, "3.0.16-1", worst)
	})
	b.s.askAgain(context.Background(), "app_1")
	if v := b.get("app_1"); len(v.Findings) != 4 || v.Images[0].Unfixed != (Counts{}) || y.opened != opened {
		t.Errorf("%+v", v)
	}
	b.with(func() {
		if len(b.told) != 2 {
			t.Errorf("told %d times", len(b.told))
		}
	})
}

func TestImageOfBuiltApp(t *testing.T) {
	b := newBench(t)
	b.app("app_1")
	b.code["c1"] = map[string]string{"a.txt": token(1)}
	y := &yard{images: []core.Image{{Container: "c"}}, boxes: map[string]box{"c": {
		"/etc/os-release": "ID=debian\nVERSION_ID=10\nPRETTY_NAME=\"Debian GNU/Linux 10 (buster)\"", "/var/lib/dpkg/status": "Package: a\nVersion: 1\n"}}}
	b.images(core.DriverDocker, y)
	y.runs = []core.Instance{{ID: "c", AppID: "app_1", DeploymentID: b.version("app_1", "c1"), Running: true}}
	b.run()
	b.news()
	v := b.scanned("app_1", "c1")
	if brief(v.Findings) != "critical a.txt\nhigh " || !strings.Contains(v.Findings[1].Title.EN, "Debian GNU/Linux 10 (buster) gets no security fixes any more") ||
		!strings.Contains(v.Findings[1].Fix.EN, "FROM line") || !v.Images[0].Over || v.Online || len(b.osv.asked) != 0 {
		t.Errorf("an old system is worth saying without asking anybody: %+v", v)
	}

	// The same code in another version: only the image is new.
	y.boxes["c"]["/etc/os-release"] = bookworm
	y.runs[0].DeploymentID = b.version("app_1", "c1")
	b.news()
	b.wait("second scan", func() bool { v := b.get("app_1"); return v.Status == "done" && !v.Images[0].Over })
	b.with(func() {
		if len(b.took) != 1 {
			t.Errorf("the code was checked out %d times", len(b.took))
		}
	})
	if v := b.get("app_1"); brief(v.Findings) != "critical a.txt" || v.Files != 1 {
		t.Errorf("%+v", v)
	}
	// Whoever presses the button gets a look at everything.
	b.call("owner", "POST", "/apps/app_1/scan", "")
	b.wait("checkout", func() bool { n := 0; b.with(func() { n = len(b.took) }); return n == 2 })
	b.wait("third scan", func() bool { return b.get("app_1").Status == "done" })

	// When the engine does not answer, what is known about the code stays and the page says what is missing.
	y.broken = fmt.Errorf("engine away")
	b.version("app_1", "c1")
	b.news()
	b.wait("note", func() bool { v := b.get("app_1"); return v.Status == "done" && len(v.Notes) == 1 })
	if v := b.get("app_1"); brief(v.Findings) != "critical a.txt" || len(v.Images) != 0 {
		t.Errorf("%+v", v)
	}
	again, err := b.s.unscanned(context.Background(), false)
	later, err2 := b.s.unscanned(context.Background(), true)
	if err != nil || err2 != nil || len(again) != 0 || len(later) != 1 {
		t.Errorf("tried again at once or never: %v %v %v %v", again, later, err, err2)
	}
}

func TestImagesOfProject(t *testing.T) {
	b := newBench(t)
	b.must(b.st.SetSetting(context.Background(), settingsKey, Settings{Online: true, AfterDeploy: true}))
	b.osv.hits["busybox@1.36-r2"] = []string{"ALPINE-CVE-9"}
	b.osv.entries["ALPINE-CVE-9"] = cve("Alpine:v3.22", "busybox", `"CVE-9"`, "1.36-r5", "")
	alpine := box{"/etc/os-release": "ID=alpine\nVERSION_ID=3.22.1", "/lib/apk/db/installed": "P:busybox\nV:1.36-r2\n\n"}
	b.app("app_1", func(a *core.App) { a.Source, a.RepoID, a.Driver = core.SourceCompose, "", core.DriverCompose })
	y := &yard{images: []core.Image{{Container: "w", Service: "web"}, {Container: "d", Name: "redis:7", Service: "cache"}}, boxes: map[string]box{"w": alpine, "d": alpine}}
	b.images(core.DriverCompose, y)
	y.runs = []core.Instance{{ID: "app_1", AppID: "app_1", DeploymentID: b.version("app_1", ""), Running: true}}
	b.run()
	b.news()
	b.wait("scan", func() bool { return b.get("app_1").Status == "done" })
	v := b.get("app_1")
	if brief(v.Findings) != "medium cache: redis:7 busybox 1.36-r2 CVE-9 fixed:1.36-r5\nmedium web busybox 1.36-r2 CVE-9 fixed:1.36-r5" || v.Findings[0].Key == v.Findings[1].Key || !strings.Contains(v.Findings[0].Fix.EN, "compose file") || !strings.Contains(v.Findings[1].Fix.EN, "FROM line") {
		t.Errorf("%s\n%+v", brief(v.Findings), v)
	}
	if len(b.osv.asked) != 1 {
		t.Errorf("asked %d times about one package", len(b.osv.asked))
	}
}

func TestReadyMadeAppWithoutContainer(t *testing.T) {
	b := newBench(t)
	b.app("app_1", func(a *core.App) { a.Source, a.RepoID = core.SourceImage, "" })
	b.app("app_2", func(a *core.App) { a.Source, a.RepoID, a.Driver = core.SourceImage, "", core.DriverProcess })
	b.images(core.DriverDocker, &yard{runs: []core.Instance{{ID: "x", AppID: "app_1", DeploymentID: "dep_old", Running: true}}})
	b.version("app_1", "")
	b.run()
	b.news()
	b.wait("end", func() bool { return b.get("app_1").Status == "failed" })
	if v := b.get("app_1"); !strings.Contains(v.Error.EN, "no container") {
		t.Errorf("%+v", v)
	}
	if v := b.get("app_2"); v.Status != "unsupported" {
		t.Errorf("%+v", v)
	}
}

func TestSeverityOfSystems(t *testing.T) {
	for name, c := range map[string]struct{ text, want string }{
		"Ubuntu's own word":   {`"affected":[{"package":{"ecosystem":"Ubuntu:22.04:LTS"}}],"severity":[{"type":"CVSS_V3","score":"CVSS:3.1/AV:N/AC:L/PR:N/UI:N/S:U/C:H/I:H/A:H"},{"type":"Ubuntu","score":"negligible"}]`, Low},
		"in front of a title": {`"affected":[{"package":{"ecosystem":"Rocky Linux:9"}}],"summary":"Important: openssl security update"`, High},
		"only for systems":    {`"affected":[{"package":{"ecosystem":"PyPI"}}],"summary":"Critical: read this"`, ""},
	} {
		var v osvEntry
		if err := json.Unmarshal([]byte(`{"id":"X-1",`+c.text+`}`), &v); err != nil {
			t.Fatal(name, err)
		}
		if got := v.shorten("").severity; got != c.want {
			t.Errorf("%s: %q, want %q", name, got, c.want)
		}
	}
}
