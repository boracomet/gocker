package catalog

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/boracomet/gocker/internal/core"
)

// sh runs a template's own command after swap has put test folders and harmless programs into it.
func sh(t *testing.T, id string, swap []string, env ...string) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the command runs inside a container; here there is no sh to try it")
	}
	tpl, _ := Get(id)
	for i := 0; i < len(swap); i += 2 {
		if !strings.Contains(tpl.Command, swap[i]) {
			t.Fatalf("the command has no %q", swap[i])
		}
	}
	c := exec.Command("sh", "-c", strings.NewReplacer(swap...).Replace(tpl.Command))
	c.Env = append(os.Environ(), env...)
	out, err := c.CombinedOutput()
	if err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	return string(out)
}

func write(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for name, text := range files {
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// Without a limit of its own Valkey grows until the system ends it, and again after every start.
func TestValkeyKnowsItsMemoryLimit(t *testing.T) {
	for name, c := range map[string]struct {
		files map[string]string
		want  string
	}{
		"limit":             {map[string]string{"memory.max": "268435456\n"}, "maxmemory 187904815\n"},
		"no limit":          {map[string]string{"memory.max": "max\n"}, ""},
		"older Linux":       {map[string]string{"memory/memory.limit_in_bytes": "268435456\n"}, "maxmemory 187904815\n"},
		"older, no limit":   {map[string]string{"memory/memory.limit_in_bytes": "9223372036854771712\n"}, "maxmemory 6456360425798340197\n"},
		"nothing to go by":  {nil, ""},
		"something strange": {map[string]string{"memory.max": "\n"}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			write(t, dir, c.files)
			got := sh(t, "valkey", []string{"/sys/fs/cgroup", dir, "/tmp/start.conf", filepath.Join(dir, "start.conf"),
				"exec docker-entrypoint.sh valkey-server - <", "cat"}, "VALKEY_PASSWORD=abcdefghjkmn")
			if want := "requirepass \"abcdefghjkmn\"\nappendonly yes\n" + c.want; got != want {
				t.Errorf("got %q, want %q", got, want)
			}
		})
	}
}

// After an interrupted first start the image alone would open the setup page to every visitor. What was
// finished once must never be touched, even when its settings file got damaged.
func TestNextcloudInstallsAgainOnlyWhenItNeverFinished(t *testing.T) {
	const half, done = "<?php\n$CONFIG = array (\n  'dbtype' => 'sqlite3',\n);\n", "<?php\n$CONFIG = array (\n  'installed' => true,\n);\n"
	for name, c := range map[string]struct {
		files map[string]string
		again bool
	}{
		"only the files were copied": {map[string]string{"version.php": "x"}, true},
		"interrupted in the middle":  {map[string]string{"version.php": "x", "config/config.php": half, "data/nextcloud.db": "x", "data/nextcloud.db-wal": "x"}, true},
		"finished":                   {map[string]string{"version.php": "x", "config/config.php": done, "data/.ncdata": "x", "data/nextcloud.db": "x"}, false},
		"data in another folder":     {map[string]string{"version.php": "x", "config/config.php": done, "data/nextcloud.db": "x"}, false},
		"damaged settings":           {map[string]string{"version.php": "x", "config/config.php": "", "data/.ncdata": "x", "data/nextcloud.db": "x"}, false},
		"first start":                {nil, false},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			write(t, dir, c.files)
			if got := sh(t, "nextcloud", []string{"/var/www/html", dir, "exec /entrypoint.sh", "echo"}); got != "apache2-foreground\n" {
				t.Errorf("starts %q", got)
			}
			for f := range c.files {
				_, err := os.Stat(filepath.Join(dir, f))
				gone, wanted := errors.Is(err, os.ErrNotExist), c.again && !strings.HasPrefix(f, "config/")
				if gone != wanted {
					t.Errorf("%s: gone is %v, want %v", f, gone, wanted)
				}
			}
		})
	}
}

func TestSlowAppsGetTimeToStart(t *testing.T) {
	for _, id := range []string{"nextcloud", "metabase"} {
		if tpl, _ := Get(id); tpl.StartTime < 5*time.Minute {
			t.Errorf("%s may take only %v", id, tpl.StartTime)
		}
	}
}

func TestSecureCookieFollowsTheAddress(t *testing.T) {
	n8n, _ := Get("n8n")
	for address, want := range map[string]string{"": "false", "http://n8n.example.com": "false", "https://n8n.example.com": "true"} {
		env, err := n8n.Render("n8n", map[string]string{"address": address})
		if err != nil || value(env, "N8N_SECURE_COOKIE") != want {
			t.Errorf("%q: %v %v", address, value(env, "N8N_SECURE_COOKIE"), err)
		}
	}
}

// Values the app itself refuses must be refused in the form, where a sentence can explain it.
func TestValuesTheAppWouldRefuse(t *testing.T) {
	for _, c := range []struct{ id, field, value, hint string }{
		{"mysql", "user", "root", "root"},
		{"mariadb", "user", "root", "root"},
		{"mysql", "user", "roots", ""},
		{"mariadb", "user", "my user", "small letters"},
		{"mongodb", "user", "root", ""},
		{"metabase", "encryptionKey", "abcdefghijklmno", "16"},
		{"metabase", "encryptionKey", "abcdefghijklmnop", ""},
		{"metabase", "encryptionKey", "", ""}, // made by us
	} {
		tpl, _ := Get(c.id)
		_, err := tpl.Render("x", map[string]string{c.field: c.value})
		if c.hint == "" {
			if err != nil {
				t.Errorf("%s: %q was refused: %v", c.id, c.value, err)
			}
			continue
		}
		var e *core.Error
		if !errors.As(err, &e) || e.Field != c.field || !strings.Contains(e.Message.EN, c.hint) {
			t.Errorf("%s: %q: %v", c.id, c.value, err)
		}
	}
}
