package deploy

import (
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/boracomet/gocker/internal/core"
)

func TestSlug(t *testing.T) {
	for in, want := range map[string]string{
		"My Blog":                 "my-blog",
		"Çiğdem'in Şık IŞIĞI İyi": "cigdemin-sik-isigi-iyi",
		"  --A__b..C--  ":         "a-b-c",
		"R&D":                     "r-and-d",
		"şu\u0308":                "su",
		"日本":                      "app",
		"Localhost":               "localhost-app",
		"xn--bad":                 "xn-bad",
		strings.Repeat("ab-", 30): "ab-ab-ab-ab-ab-ab-ab-ab-ab-ab-ab-ab-ab-a",
	} {
		if got := slugFor(in); got != want || len(got) > maxSlug {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
	if got := slugTry(strings.Repeat("a", 40), 12); len(got) != 40 || !strings.HasSuffix(got, "a-12") {
		t.Errorf("long name, twelfth try: %q", got)
	}
}

func TestCheckApp(t *testing.T) {
	git := core.App{Name: "x", Source: core.SourceGit, Driver: core.DriverDocker, Branch: "main", Port: 80, Web: true}
	image := core.App{Name: "x", Source: core.SourceImage, Driver: core.DriverDocker, Image: "nginx", Port: 80, Web: true}
	for _, c := range []struct {
		field string // "" = fine
		base  core.App
		with  func(a *core.App)
	}{
		{"", git, func(a *core.App) { a.Branch = "feature/new-page_2" }},
		{"branch", git, func(a *core.App) { a.Branch = "--upload-pack=x" }},
		{"branch", git, func(a *core.App) { a.Branch = "a..b" }},
		{"branch", git, func(a *core.App) { a.Branch = "a b" }},
		{"branch", git, func(a *core.App) { a.Branch = "a/.b" }},
		{"branch", git, func(a *core.App) { a.Branch = "a.lock" }},
		{"branch", git, func(a *core.App) { a.Branch = "a\nb" }},
		{"", git, func(a *core.App) { a.RootDir = "./apps/web/" }},
		{"rootDir", git, func(a *core.App) { a.RootDir = "../other" }},
		{"rootDir", git, func(a *core.App) { a.RootDir = "a/../../b" }},
		{"rootDir", git, func(a *core.App) { a.RootDir = "/etc" }},
		{"rootDir", git, func(a *core.App) { a.RootDir = `..\x` }},
		{"rootDir", git, func(a *core.App) { a.RootDir = "C:/x" }},
		{"dockerfile", git, func(a *core.App) { a.Dockerfile = "../../Dockerfile" }},
		{"buildMethod", git, func(a *core.App) { a.BuildMethod = core.BuildCommand }},
		{"runCmd", git, func(a *core.App) { a.RunCmd = "a\nb" }},
		{"buildCmd", git, func(a *core.App) { a.BuildCmd = strings.Repeat("a", maxCommand+1) }},
		{"port", git, func(a *core.App) { a.Port = 65536 }},
		{"port", git, func(a *core.App) { a.Port = 0 }},
		{"", git, func(a *core.App) { a.Port, a.Web = 0, false }},
		{"", git, func(a *core.App) { a.HealthPath = "/up?full=1" }},
		{"healthPath", git, func(a *core.App) { a.HealthPath = "up" }},
		{"healthPath", git, func(a *core.App) { a.HealthPath = "//evil.example/x" }},
		{"healthPath", git, func(a *core.App) { a.HealthPath = "/a b" }},
		{"name", git, func(a *core.App) { a.Name = "  " }},
		{"name", git, func(a *core.App) { a.Name = strings.Repeat("ş", maxName+1) }},
		{"", image, func(a *core.App) { a.Image = "ghcr.io/ada/app:1.0" }},
		{"", image, func(a *core.App) { a.Image = "localhost:5000/a/b__c:latest@sha256:" + strings.Repeat("ab", 32) }},
		{"image", image, func(a *core.App) { a.Image = "" }},
		{"image", image, func(a *core.App) { a.Image = "--privileged" }},
		{"image", image, func(a *core.App) { a.Image = "Nginx" }},
		{"image", image, func(a *core.App) { a.Image = "nginx latest" }},
		{"image", image, func(a *core.App) { a.Image = "https://ghcr.io/a/b" }},
		{"image", image, func(a *core.App) { a.Image = "a/../b" }},
		{"", image, func(a *core.App) { a.Image = "ghcr.io/gocker/tool" }},
		{"", image, func(a *core.App) { a.Image = "ada/gocker:1" }},
		{"image", image, func(a *core.App) { a.Image = "gocker/shop:12-abc" }}, // the image of another app
		{"image", image, func(a *core.App) { a.Image = "docker.io/gocker/shop:12" }},
		{"image", image, func(a *core.App) { a.Image = "localhost/gocker/shop:12" }}, // what Podman calls it
		{"image", image, func(a *core.App) { a.Image = "sha256:" + strings.Repeat("ab", 32) }},
	} {
		a := c.base
		c.with(&a)
		err, field := checkApp(&a), ""
		var e *core.Error
		if errors.As(err, &e) {
			field = e.Field
		}
		if field != c.field {
			t.Errorf("%+v: refused %q, want %q", a, field, c.field)
		}
	}
	a := git
	a.RootDir = "./apps/web/"
	if err := checkApp(&a); err != nil || a.RootDir != "apps/web" || a.BuildMethod != core.BuildAuto {
		t.Errorf("cleaned to %+v, %v", a, err)
	}
}

func TestCheckVolumesAndEnv(t *testing.T) {
	for path, ok := range map[string]bool{
		"/data": true, "/var/lib/mysql": true, "/etc/nginx/conf.d": true, "/data/": true,
		"/": false, "/etc": false, "/etc/": false, "/proc/1": false, "/sys": false, "/dev/shm": false, "/var/run": false,
		"data": false, "/a/../etc": false, "/a:ro": false, "": false, `C:\x`: false,
	} {
		if err := checkVolumes([]core.Volume{{Name: "data", Path: path}}); (err == nil) != ok {
			t.Errorf("%q: %v", path, err)
		}
	}
	if checkVolumes([]core.Volume{{Name: "a", Path: "/a"}, {Name: "b", Path: "/a/"}}) == nil || checkVolumes([]core.Volume{{Name: "../a", Path: "/a"}}) == nil {
		t.Error("double or climbing storage accepted")
	}
	auto := core.App{Source: core.SourceGit, Driver: core.DriverDocker, BuildMethod: core.BuildAuto, RootDir: "apps/web"}
	own, image := auto, auto
	own.BuildMethod, image.Source = core.BuildDockerfile, core.SourceImage
	for _, c := range []struct {
		app  core.App
		path string
		ok   bool
	}{{auto, "/app", false}, {auto, "/app/apps/web", false}, {auto, "/app/apps", false}, {auto, "/app/apps/webshop", true}, {auto, "/app/apps/web/uploads", true}, {auto, "/data", true}, {own, "/app", true}, {image, "/app", true}} {
		if err := checkCodeFolder(c.app, []core.Volume{{Name: "data", Path: c.path}}); (err == nil) != c.ok {
			t.Errorf("%s of %s: %v", c.path, c.app.BuildMethod, err)
		}
	}
	many := make([]core.EnvVar, maxEnv+1)
	for i := range many {
		many[i].Key = fmt.Sprintf("K%d", i)
	}
	for name, env := range map[string][]core.EnvVar{
		"too many": many, "bad name": {{Key: "A-B"}}, "twice": {{Key: "A"}, {Key: "A"}},
		"too long": {{Key: "A", Value: strings.Repeat("x", maxEnvValue+1)}}, "zero byte": {{Key: "A", Value: "a\x00b"}},
	} {
		if checkEnv(env) == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if err := checkEnv(append(many[:maxEnv-1:maxEnv-1], core.EnvVar{Key: "_x1", Value: "line\nline"})); err != nil {
		t.Error(err)
	}
}

func TestLinesAreCleanAndMasked(t *testing.T) {
	mask := newMask([]core.EnvVar{
		{Key: "A", Value: "secret", Secret: true}, {Key: "B", Value: "secret-long", Secret: true}, {Key: "C", Value: "abc", Secret: true},
		{Key: "D", Value: "visible-value"}, {Key: "PEM", Value: "-----BEGIN-----\nMIIabcdef\n", Secret: true},
	})
	var got []string
	w := &lineWriter{mask: mask, emit: func(l string) { got = append(got, l) }}
	for _, part := range []string{"x=sec", "ret\ny=secret-long abc visible-value\r\n", "10%\r50%\r100%\n\n", "\x1b[31mred\x1b[0m\x07\n", "MIIabcdef\n", "\xff\n", "no newline"} {
		_, _ = w.Write([]byte(part))
	}
	w.flush()
	want := []string{"x=" + maskText, "y=" + maskText + " abc visible-value", "100%", "red", maskText, "\uFFFD", "no newline"}
	if !slices.Equal(got, want) {
		t.Fatalf("got  %q\nwant %q", got, want)
	}
	// A secret that crosses the place where a long line is cut must not show its first half.
	got = nil
	_, _ = w.Write([]byte(strings.Repeat("a", maxLine-3) + "secret" + strings.Repeat("b", 1<<20)))
	_, _ = w.Write([]byte("tail\nnext\n"))
	if len(got) != 2 || strings.Contains(got[0], "asec") || len(got[0]) > maxLine+len("…") || got[1] != "next" {
		t.Fatalf("%d lines, the first ends with %q", len(got), got[0][len(got[0])-20:])
	}
}

func TestCopyTailDropsPartialRecord(t *testing.T) {
	b := newBench(t)
	mask := newMask([]core.EnvVar{{Value: "secret-crossing", Secret: true}})
	l, err := b.openLog("dep_x", "en", mask, false)
	b.must(err)
	records := strings.Repeat(strings.Repeat("x", 1023)+"\n", 255)
	l.copyTail(strings.NewReader(records + strings.Repeat("x", 1020) + "secret-crossing\n"))
	l.Close()
	got, err := os.ReadFile(b.logPath("dep_x"))
	b.must(err)
	if string(got) != records {
		t.Fatalf("copied %d bytes, want %d bytes from complete records", len(got), len(records))
	}
}

func TestLogFileIsBounded(t *testing.T) {
	b := newBench(t)
	l, err := b.openLog("dep_x", "tr", nil, false)
	b.must(err)
	line := []byte(strings.Repeat("x", 9999) + "\n")
	for range maxLogFile/len(line) + 20 {
		_, _ = l.Write(line)
	}
	l.Say(core.T("lost", "kayıp"))
	l.Close()
	st, err := os.Stat(b.logPath("dep_x"))
	b.must(err)
	end, err := b.readLogEnd("dep_x", 25000)
	b.must(err)
	if st.Size() > maxLogFile+200 || !strings.HasSuffix(end, "saklanmıyor.\n") || !strings.HasPrefix(end, "xxx") || len(end) > 25000 {
		t.Fatalf("%d bytes, ends with %q", st.Size(), end[max(0, len(end)-80):])
	}
	if s, err := b.readLogEnd("dep_never", 100); s != "" || err != nil {
		t.Fatalf("missing log: %q %v", s, err)
	}
}

func TestWatch(t *testing.T) {
	now := time.Now()
	var w watch
	see := func(after time.Duration, running bool, restarts int) news {
		now = now.Add(after)
		return w.observe(now, core.Instance{ID: "i", Running: running, Restarts: restarts}, time.Minute)
	}
	if n := see(0, true, 4); n != (news{}) {
		t.Fatalf("old restarts are not news: %+v", n)
	}
	// The driver restarts it by itself; seen once while it was down and once after: one death.
	see(15*time.Second, false, 4)
	see(15*time.Second, true, 5)
	if w.deaths != 1 {
		t.Fatalf("%d deaths", w.deaths)
	}
	if n := see(15*time.Second, true, 9); !n.crashed || !n.died {
		t.Fatalf("four more restarts: %+v", n)
	}
	if n := see(15*time.Second, true, 11); n.crashed {
		t.Fatal("told twice")
	}
	if n := see(59*time.Second, true, 11); n.recovered {
		t.Fatal("recovered too early")
	}
	if n := see(2*time.Second, true, 11); !n.recovered || w.crashed {
		t.Fatalf("not recovered: %+v", n)
	}
	deaths := w.deaths
	see(15*time.Second, true, -1) // the engine did not tell the number once
	if see(15*time.Second, true, 11); w.deaths != deaths {
		t.Fatal("restarts that were counted already are counted again")
	}
	first := watching(core.Instance{ID: "i", Running: true, Restarts: -1}, now)
	if n := first.observe(now, core.Instance{ID: "i", Running: true, Restarts: 7}, time.Minute); n.died {
		t.Fatal("old restarts are not news, also when they are learned late")
	}
	dead := watching(core.Instance{ID: "i", Running: true, Restarts: -1}, now)
	dead.observe(now, core.Instance{ID: "i", Restarts: -1}, time.Minute)
	if dead.observe(now, core.Instance{ID: "i", Running: true, Restarts: 7}, time.Minute); dead.deaths != 1 {
		t.Fatalf("one death counts as %d", dead.deaths)
	}
	for range 40 {
		w.die(now, 1, 1)
	}
	if w.next.Sub(now) != longestWait {
		t.Fatalf("pause of %s", w.next.Sub(now))
	}
}

// A crash loop with growing pauses is one incident, however the checks fall between the starts.
func TestWatchTellsOneCrashLoopOnce(t *testing.T) {
	for _, engine := range []bool{true, false} { // an engine counts a restart at the end of a run, our own process driver at the next start
		for _, lives := range []time.Duration{time.Second, 20 * time.Second, 40 * time.Second} {
			var w watch
			var told, deaths int
			now := time.Now()
			in := core.Instance{ID: "i", Running: true}
			change, pause := now.Add(lives), time.Second
			for end := now.Add(time.Hour); now.Before(end); now = now.Add(15 * time.Second) {
				for !change.After(now) {
					if in.Running = !in.Running; in.Running {
						change = change.Add(lives)
					} else {
						change, pause = change.Add(pause), min(2*pause, time.Minute)
						deaths++
					}
					if in.Running != engine {
						in.Restarts++
					}
				}
				n := w.observe(now, in, time.Minute)
				if n.crashed {
					told++
				}
				if n.recovered {
					t.Errorf("engine %v, lives %s: called recovered while it still crashes", engine, lives)
				}
			}
			if told != 1 {
				t.Errorf("engine %v, lives %s: told %d times about %d deaths", engine, lives, told, deaths)
			}
		}
	}
}
