package backup

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	"github.com/boracomet/gocker/internal/core"
)

func variable(s core.ExecSpec, key string) string {
	for _, v := range s.Env {
		if val, ok := strings.CutPrefix(v, key+"="); ok {
			return val
		}
	}
	return ""
}

// giver is the old database. cut makes the connection end early without an error, fail makes the dump end badly.
func giver(holds map[string]string, cut, fail string) Side {
	return func(_ context.Context, s core.ExecSpec) (int, error) {
		db, script := variable(s, "GOCKER_DB"), s.Cmd[2]
		if strings.Contains(script, "SELECT datname FROM") {
			_, _ = io.WriteString(s.Stdout, strings.Join(slices.DeleteFunc(slices.Sorted(maps.Keys(holds)), func(n string) bool { return n == "roles" }), "\n")+"\n")
			return 0, nil
		}
		if db == "*" {
			db = "app"
		}
		if holds[db] == "" {
			return exitEmpty, nil
		}
		_, _ = io.WriteString(s.Stdout, holds[db])
		switch db {
		case cut:
			return 0, nil
		case fail:
			_, _ = io.WriteString(s.Stderr, "ERROR: secret row 42")
			return 1, nil
		}
		_, _ = io.WriteString(s.Stdout, variable(s, "GOCKER_END"))
		return 0, nil
	}
}

// taker is the new one. It only takes what arrived whole, as the scripts for PostgreSQL do.
func taker(t *testing.T, holds map[string]string) Side {
	return func(_ context.Context, s core.ExecSpec) (int, error) {
		if s.Stdin == nil {
			return 0, nil
		}
		if strings.Contains(s.Cmd[2], "GOCKER_SIZE") {
			t.Error("it waits for a size that nobody knows")
		}
		raw, err := io.ReadAll(s.Stdin)
		if err != nil {
			return 0, err // what the driver does then
		}
		lines, ok := strings.CutSuffix(string(raw), ".\n")
		data, err := base64.StdEncoding.DecodeString(strings.ReplaceAll(lines, "\n", ""))
		if !ok || err != nil {
			t.Errorf("sent %q: %v", raw, err)
		}
		if strings.Contains(string(data), "poison") {
			_, _ = io.WriteString(s.Stderr, "ERROR: secret row 42")
			return 1, nil
		}
		text, mark, asked := strings.Cut(string(data), "\nSELECT '")
		if asked {
			_, _ = io.WriteString(s.Stdout, strings.TrimSuffix(mark, "';\n"))
		}
		holds[variable(s, "GOCKER_DB")] = text
		return 0, nil
	}
}

func TestCarry(t *testing.T) {
	carryTick = time.Millisecond
	long := strings.Repeat("a row\n", 40_000)
	old := map[string]string{"roles": "CREATE ROLE x", "app": long, "odd a=b": "x"}
	here, last := map[string]string{}, int64(0)
	wrote, err := Carry(t.Context(), "postgresql", giver(old, "", ""), taker(t, here), func(n int64) { last = n })
	if err != nil || !wrote || !maps.Equal(old, here) || last < int64(len(long)) {
		t.Fatalf("%v %v, %d databases, %d bytes", wrote, err, len(here), last)
	}
	here = map[string]string{}
	if wrote, err = Carry(t.Context(), "mysql", giver(old, "", ""), taker(t, here), nil); err != nil || !wrote || here["*"] != long {
		t.Fatalf("%v %v %d", wrote, err, len(here["*"]))
	}
}

func TestCarryThatGoesWrong(t *testing.T) {
	carryTick = time.Millisecond
	long := strings.Repeat("a row\n", 40_000)
	refuses := func(code int) Side {
		return func(context.Context, core.ExecSpec) (int, error) { return code, nil }
	}
	gone := Side(func(context.Context, core.ExecSpec) (int, error) { return 0, errors.New("EOF") })
	for name, c := range map[string]struct {
		engine   string
		from, to Side
		code     string
		wrote    bool
	}{
		"the connection breaks off":     {"postgresql", giver(map[string]string{"roles": "r", "app": long}, "app", ""), nil, "broke_off", true},
		"the dump ends badly":           {"mongodb", giver(map[string]string{"app": long}, "", "app"), nil, "not_given", true},
		"it breaks off at once":         {"mongodb", giver(map[string]string{"app": "x"}, "app", ""), nil, "broke_off", false},
		"nothing is there":              {"mysql", giver(nil, "", ""), nil, "nothing_there", false},
		"the restore reports an error":  {"mongodb", giver(map[string]string{"app": "poison"}, "", ""), nil, "not_loaded", true},
		"the old one is not reachable":  {"postgresql", gone, nil, "broke_off", false},
		"the new one never gets ready":  {"mongodb", giver(map[string]string{"app": "x"}, "", ""), refuses(1), "not_ready", false},
		"the new one stops in between":  {"mysql", giver(map[string]string{"app": long}, "", ""), refuses(0), "not_loaded", true},
		"a kind that nobody knows":      {"redis", nil, nil, "unknown_database", false},
		"the first database is missing": {"postgresql", giver(map[string]string{"app": "x"}, "", ""), nil, "nothing_there", false},
	} {
		t.Run(name, func(t *testing.T) {
			tries := carryTries
			carryTries = 5
			defer func() { carryTries = tries }()
			here := map[string]string{}
			if c.to == nil {
				c.to = taker(t, here)
			}
			wrote, err := Carry(t.Context(), c.engine, c.from, c.to, nil)
			var e *core.Error
			if !errors.As(err, &e) || e.Code != c.code || wrote != c.wrote {
				t.Fatalf("wrote %v: %v", wrote, err)
			}
			if strings.Contains(e.Message.EN+e.Message.TR, "secret row") || here["app"] != "" || here["*"] != "" {
				t.Errorf("%v %d", e.Message, len(here))
			}
		})
	}
}

func TestCarryIsOnlyDoneWhenAllOfItIs(t *testing.T) {
	carryTick = time.Millisecond
	long := strings.Repeat("a row\n", 40_000)
	early := Side(func(_ context.Context, s core.ExecSpec) (int, error) { // it is content with the first bytes
		if s.Stdin != nil {
			_, _ = io.ReadFull(s.Stdin, make([]byte, 100))
		}
		return 0, nil
	})
	wrote, err := Carry(t.Context(), "mongodb", giver(map[string]string{"app": long}, "app", ""), early, nil)
	if e, ok := errors.AsType[*core.Error](err); !ok || e.Code != "broke_off" || !wrote {
		t.Errorf("the rest never came: %v %v", wrote, err)
	}
	take := taker(t, map[string]string{})
	norights := Side(func(ctx context.Context, s core.ExecSpec) (int, error) {
		if strings.Contains(s.Cmd[2], "GRANT ALL") {
			return 1, nil
		}
		return take(ctx, s)
	})
	wrote, err = Carry(t.Context(), "mysql", giver(map[string]string{"app": "x"}, "", ""), norights, nil)
	if e, ok := errors.AsType[*core.Error](err); !ok || e.Code != "not_loaded" || !wrote {
		t.Errorf("the app cannot read its data: %v %v", wrote, err)
	}
}

func TestCarryIsEnded(t *testing.T) {
	carryTick = time.Millisecond
	ctx, cancel := context.WithCancelCause(t.Context())
	why := errors.New("somebody ended it")
	from := Side(func(ctx context.Context, s core.ExecSpec) (int, error) {
		_, _ = s.Stdout.Write(make([]byte, 100_000))
		cancel(why)
		<-ctx.Done()
		return 0, context.Cause(ctx)
	})
	if _, err := Carry(ctx, "mongodb", from, taker(t, map[string]string{}), nil); !errors.Is(err, why) {
		t.Fatal(err)
	}
}

func TestMarked(t *testing.T) {
	for in, want := range map[string]string{"dataEND": "data", "END": "", "ENDEND": "END"} {
		for name, r := range map[string]io.Reader{"at once": strings.NewReader(in), "bit by bit": iotest.OneByteReader(strings.NewReader(in))} {
			if got, err := io.ReadAll(&marked{r: r, mark: "END"}); err != nil || string(got) != want {
				t.Errorf("%q %s: %q %v", in, name, got, err)
			}
		}
	}
	for _, in := range []string{"", "EN", "data", "dataENDx"} {
		if got, err := io.ReadAll(&marked{r: strings.NewReader(in), mark: "END"}); !errors.Is(err, errCutOff) {
			t.Errorf("%q: %q %v", in, got, err)
		}
	}
}

// The words around the scripts are run by the shell of this machine.
func TestCarryScripts(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no shell here")
	}
	run := func(script string, in io.Reader) (string, error) {
		c := exec.Command(sh, "-c", script)
		c.Env, c.Stdin = append(c.Environ(), "GOCKER_END=mark"), in
		out, err := c.Output()
		return string(out), err
	}
	if got, err := run(whole("set -eu; exec printf data"), nil); err != nil || got != "datamark" {
		t.Errorf("%q %v", got, err)
	}
	for _, bad := range []string{"set -eu; printf data; false; true", "printf data; exit 44"} {
		if got, err := run(whole(bad), nil); err == nil || got != "data" {
			t.Errorf("%s: %q %v", bad, got, err)
		}
	}
	data := bytes.Repeat([]byte{0, 1, 0xff, '\n', '.', '\n'}, 5000)
	c := exec.Command(sh, "-c", unlined(feed+"cat"))
	in, err := c.StdinPipe() // which never says that it ends
	if err != nil {
		t.Fatal(err)
	}
	go func() { _, _ = io.Copy(in, &lined{r: iotest.HalfReader(bytes.NewReader(data))}) }()
	if out, err := c.Output(); err != nil || !bytes.Equal(out, data) {
		t.Errorf("%d of %d bytes: %v", len(out), len(data), err)
	}
	for engine, r := range engines {
		for _, name := range []string{"x", pgRoles} {
			for _, script := range []string{whole(r.dump(name)), unlined(r.load(name))} {
				if out, err := exec.Command(sh, "-n", "-c", script).CombinedOutput(); err != nil || strings.Contains(script, "GOCKER_SIZE") {
					t.Errorf("%s: %v %s\n%s", engine, err, out, script)
				}
			}
		}
	}
}

// Everybody on a machine can read the arguments of the programs in its containers.
func TestNoPasswordInArguments(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil || filepath.Separator != '/' {
		t.Skip("no shell here")
	}
	bin, log := t.TempDir(), filepath.Join(t.TempDir(), "log")
	for _, name := range []string{"psql", "pg_restore", "pg_dump", "pg_dumpall", "mysql", "mysqldump", "mongodump", "mongorestore"} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\necho \"${0##*/} $*\" >> \"$LOG\"; cat >/dev/null; echo 1\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for engine, r := range engines {
		for _, name := range []string{"x", pgRoles} {
			for _, script := range []string{r.names, whole(r.dump(name)), unlined(r.load(name)), r.finish, r.ready} {
				c := exec.Command(sh, "-c", script)
				c.Env = append(c.Environ(), "PATH="+bin+":/usr/bin:/bin", "LOG="+log, "GOCKER_DB=x", "GOCKER_OLD=old", "GOCKER_END=end")
				for _, key := range []string{"POSTGRES_PASSWORD", "MYSQL_ROOT_PASSWORD", "MYSQL_PASSWORD", "MONGO_INITDB_ROOT_PASSWORD"} {
					c.Env = append(c.Env, key+"=hidden-word")
				}
				c.Env, c.Stdin = append(c.Env, "MONGO_INITDB_ROOT_USERNAME=root", "MYSQL_USER=app"), strings.NewReader("eA==\n.\n")
				_ = c.Run()
			}
		}
		raw, err := os.ReadFile(log)
		if err != nil || strings.Contains(string(raw), "hidden-word") {
			t.Errorf("%s: %v\n%s", engine, err, raw)
		}
		_ = os.Remove(log)
	}
}

// When Gocker ends a restore in the middle, the database that was put aside has to come back.
func TestInterruptedPostgresRestoreIsUndone(t *testing.T) {
	bin := t.TempDir()
	for name, script := range map[string]string{
		"psql":       "#!/bin/sh\ncat >> \"$LOG\"; if [ -e \"$LOG.on\" ]; then kill -TERM $PPID; else echo 1; fi\n",
		"pg_restore": "#!/bin/sh\n: > \"$LOG.on\"; kill -HUP $PPID\n",
	} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"sh", "dash", "bash"} {
		sh, err := exec.LookPath(name)
		if err != nil || filepath.Separator != '/' {
			continue
		}
		log := filepath.Join(t.TempDir(), "log")
		c := exec.Command(sh, "-c", unlined(engines["postgresql"].load("app")))
		c.Env = append(c.Environ(), "PATH="+bin+":/usr/bin:/bin", "LOG="+log, "GOCKER_DB=app", "GOCKER_OLD=old")
		c.Stdin = strings.NewReader("eA==\n.\n")
		if err := c.Run(); err == nil {
			t.Errorf("%s: it looks as if all went well", name)
		}
		raw, _ := os.ReadFile(log)
		_, after, _ := strings.Cut(string(raw), `RENAME TO :"old"`)
		if !strings.Contains(after, `DROP DATABASE IF EXISTS :"db"`) || !strings.Contains(after, `RENAME TO :"db"`) || !strings.Contains(after, "ALLOW_CONNECTIONS true") {
			t.Errorf("%s: %s", name, raw)
		}
	}
}
