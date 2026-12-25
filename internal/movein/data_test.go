package movein

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/boracomet/gocker/internal/core"
)

func TestSteps(t *testing.T) {
	db := Item{Kind: KindDatabase, Template: "postgresql", Host: "shop-main-z9", Volumes: []core.Volume{{Name: "data", Path: "/x"}}}
	s := db.Steps("main", "label=a=b")
	if len(s) != 2 || !strings.HasPrefix(s[0].Command, `docker exec $(docker ps -q --filter 'name=^/?shop-main-z9([.-][0-9]|$)' | head -n 1) sh -c 'exec pg_dump `) ||
		!strings.HasSuffix(s[0].Command, `' > main.dump`) || !strings.HasPrefix(s[1].Command, `docker exec -i $(docker ps -q --filter label=a=b | head -n 1) sh -c 'exec pg_restore `) {
		t.Errorf("%v", s)
	}
	if s := (Item{Kind: KindDatabase, Image: "postgis/postgis:17-3.5", Host: "g"}).Steps("g", "label=a=b"); len(s) != 2 {
		t.Errorf("%v", s)
	}
	app := Item{Kind: KindApp, Host: "w", Volumes: []core.Volume{{Name: "up", Path: "/my app/up"}, {Name: "odd", Path: "/a'b"}}}
	if s := app.Steps("web", "label=a=b"); len(s) != 2 || !strings.Contains(s[0].Command, `:'/my app/up' - > web-up.tar`) || !strings.Contains(s[1].Command, `:'/my app' < web-up.tar`) {
		t.Errorf("%v", s)
	}
	for _, i := range []Item{{Kind: KindDatabase, Template: "valkey", Host: "r"}, {Kind: KindDatabase, Template: "mysql"}, {Kind: KindDatabase, Template: "mysql", Host: "x; reboot"}, {Kind: KindCompose, Host: "c", Volumes: app.Volumes}} {
		if s := i.Steps("a", "label=a=b"); len(s) != 0 {
			t.Errorf("%+v: %v", i, s)
		}
	}
}

func TestLoad(t *testing.T) {
	for engine, want := range map[string]string{"postgresql": "exec psql -q ", "mysql": "exec mysql ", "mariadb": "exec mariadb ", "mongodb": "exec mongorestore "} {
		s := Load(engine, "label=a=b", []core.Volume{{Name: "data", Path: "/x"}})
		if len(s) == 0 || !strings.HasPrefix(s[0].Command, "docker exec -i $(docker ps -q --filter label=a=b | head -n 1) sh -c '"+want) || !strings.Contains(s[0].Command, "' < dump.") {
			t.Errorf("%s: %v", engine, s)
		}
	}
	s := Load("wordpress", "label=a=b", []core.Volume{{Name: "up", Path: "/my app/up"}, {Name: "odd", Path: "/a'b"}})
	if len(s) != 1 || !strings.Contains(s[0].Command, `docker cp ./up/. "$app":'/my app/up' &&`) || !strings.HasSuffix(s[0].Command, `chown -R "$owner" '/my app/up'`) {
		t.Errorf("%v", s)
	}
	if s := Load("", "label=a=b", nil); len(s) != 0 {
		t.Errorf("nothing to fill, but %v", s)
	}
}

// TestRealSteps runs those commands between containers that are named like those of the old panels. It runs in CI only:
//
//	GOCKER_DOCKER_TEST=1 go test -run TestRealSteps ./internal/movein/
func TestRealSteps(t *testing.T) {
	if os.Getenv("GOCKER_DOCKER_TEST") != "1" {
		t.Skip("set GOCKER_DOCKER_TEST=1 to use the docker command of this machine")
	}
	dir := t.TempDir()
	sh := func(command string) (string, error) {
		c := exec.Command("sh", "-c", command)
		c.Dir = dir
		out, err := c.CombinedOutput()
		return strings.TrimSpace(string(out)), err
	}
	must := func(command string) string {
		t.Helper()
		out, err := sh(command)
		if err != nil {
			t.Fatalf("%s: %v %s", command, err, out)
		}
		return out
	}
	start := func(name, options string) {
		t.Helper()
		t.Cleanup(func() { _, _ = sh("docker rm -f -v " + name) })
		must("docker run -d --name " + name + " --label gocker.movein.test=" + name + " " + options)
	}
	t.Run("postgresql", func(t *testing.T) {
		start("gm-pg-x1.1.abc", "-e POSTGRES_USER=u -e POSTGRES_PASSWORD='o l\"d' -e POSTGRES_DB=shop postgres:16-alpine")
		start("gm-pg-new", "-e POSTGRES_USER=v -e POSTGRES_PASSWORD=new -e POSTGRES_DB=shop postgres:18-alpine")
		ask := func(name, user, q string) (string, error) {
			return sh("docker exec " + name + " psql -h 127.0.0.1 -U " + user + " -d shop -Atc \"" + q + "\"") // the first start answers only on its socket
		}
		for _, x := range [][2]string{{"gm-pg-x1.1.abc", "u"}, {"gm-pg-new", "v"}} {
			for end := time.Now().Add(2 * time.Minute); ; time.Sleep(time.Second) {
				if out, err := ask(x[0], x[1], "select 1"); err == nil {
					break
				} else if time.Now().After(end) {
					t.Fatal(out)
				}
			}
		}
		if out, err := ask("gm-pg-x1.1.abc", "u", "create table t (n text); insert into t values ('çay')"); err != nil {
			t.Fatal(out)
		}
		for range 2 { // somebody may bring the data a second time, right before the switch
			for _, s := range (Item{Kind: KindDatabase, Template: "postgresql", Host: "gm-pg-x1"}).Steps("main", "label=gocker.movein.test=gm-pg-new") {
				must(s.Command)
			}
		}
		if out, err := ask("gm-pg-new", "v", "select n from t"); err != nil || out != "çay" {
			t.Errorf("%s %v", out, err)
		}
		if err := os.WriteFile(filepath.Join(dir, "dump.sql"), []byte("create table s (n text); insert into s values ('süt');"), 0o600); err != nil {
			t.Fatal(err)
		}
		must(Load("postgresql", "label=gocker.movein.test=gm-pg-new", nil)[0].Command)
		if out, err := ask("gm-pg-new", "v", "select n from s"); err != nil || out != "süt" {
			t.Errorf("a file with SQL: %s %v", out, err)
		}
	})
	t.Run("folder", func(t *testing.T) {
		start("gm-web-20260101", "alpine:3.22 sh -c 'mkdir -p /srv/up/in && echo hello > /srv/up/in/a && chown 1000:1001 /srv/up/in/a && touch /ready && sleep 600'")
		start("gm-web-new", "-v /srv/up alpine:3.22 sleep 600")
		must("for i in 1 2 3 4 5 6 7 8 9 10; do docker exec gm-web-20260101 test -e /ready && exit 0; sleep 1; done; exit 1")
		for _, s := range (Item{Kind: KindApp, Host: "gm-web", Volumes: []core.Volume{{Name: "up", Path: "/srv/up"}}}).Steps("web", "label=gocker.movein.test=gm-web-new") {
			must(s.Command)
		}
		if out := must("docker exec gm-web-new sh -c 'cat /srv/up/in/a; stat -c %u:%g /srv/up/in/a'"); out != "hello\n1000:1001" {
			t.Errorf("%s", out)
		}
		must("docker exec gm-web-new chown 1000:1001 /srv/up && mkdir up && echo mine > up/b")
		must(Load("", "label=gocker.movein.test=gm-web-new", []core.Volume{{Name: "up", Path: "/srv/up"}})[0].Command)
		if out := must("docker exec gm-web-new sh -c 'cat /srv/up/b; stat -c %u:%g /srv/up /srv/up/b'"); out != "mine\n1000:1001\n1000:1001" {
			t.Errorf("a folder from this machine: %s", out)
		}
	})
}
