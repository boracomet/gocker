package runtime

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/boracomet/gocker/internal/core"
)

func TestRegistryOf(t *testing.T) {
	for name, want := range map[string]string{
		"nginx": "docker.io", "me/app": "docker.io", "docker.io/me/app": "docker.io", "index.docker.io/me/app": "docker.io",
		"GHCR.io/me/app": "ghcr.io", "localhost/app": "localhost", "10.0.0.5:5000/app": "10.0.0.5:5000", "registry.example.com/a/b": "registry.example.com",
	} {
		if got := registryOf(name); got != want {
			t.Errorf("%s: %s, want %s", name, got, want)
		}
	}
}

func TestSignInsGoOnlyWhereTheyBelong(t *testing.T) {
	f := newFakeEngine(t)
	d := f.driver("")
	d.opts.Logins = func(context.Context) []Login {
		return []Login{{"docker.io", "hubber", "hubpass"}, {"ghcr.io", "me", "ghpass"}}
	}
	f.pullStream = `{"status":"Pull complete"}`
	for name, want := range map[string]string{"ghcr.io/me/app:1": "ghpass", "me/app:1": "hubpass", "quay.io/me/app:1": ""} {
		if _, err := d.Pull(bg, name, io.Discard); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		raw, _ := base64.URLEncoding.DecodeString(f.headers["POST /images/create"].Get("X-Registry-Auth"))
		var got map[string]string
		_ = json.Unmarshal(raw, &got)
		if got["password"] != want {
			t.Errorf("%s: sent %q", name, raw)
		}
	}
	f.images[appImage] = ownImage(sharedPanel, "app_1")
	f.buildReply = `{"stream":"ok\n"}`
	if _, err := d.Build(bg, buildRequest(t), io.Discard); err != nil {
		t.Fatal(err)
	}
	raw, _ := base64.URLEncoding.DecodeString(f.headers["POST /build"].Get("X-Registry-Config"))
	var all map[string]map[string]string
	if err := json.Unmarshal(raw, &all); err != nil || all[hubServer]["password"] != "hubpass" || all["ghcr.io"]["username"] != "me" {
		t.Errorf("%s %v", raw, err)
	}
}

func TestTryLogin(t *testing.T) {
	d := newFakeEngine(t).driver("")
	if err := d.TryLogin(bg, Login{"ghcr.io", "me", "right"}); err != nil {
		t.Error(err)
	}
	var e *core.Error
	if err := d.TryLogin(bg, Login{"ghcr.io", "me", "wrong"}); !errors.As(err, &e) || e.Code != "login_refused" {
		t.Error(err)
	}
}

func TestTheDockerCommandGetsItsOwnSettings(t *testing.T) {
	home := t.TempDir()
	t.Setenv("DOCKER_CONFIG", home)
	dir, remove, err := cliConfig([]Login{{"ghcr.io", "me", "pass"}})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	var c struct {
		Auths map[string]struct{ Auth string }
		Dirs  []string `json:"cliPluginsExtraDirs"`
	}
	if err := json.Unmarshal(raw, &c); err != nil || c.Auths["ghcr.io"].Auth != base64.StdEncoding.EncodeToString([]byte("me:pass")) || len(c.Dirs) != 1 || !strings.HasPrefix(c.Dirs[0], home) {
		t.Errorf("%s %v", raw, err)
	}
	remove()
	if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
		t.Error("the password stays on the disk")
	}
	if dir, _, err := cliConfig(nil); dir != "" || err != nil {
		t.Error("without a sign-in the usual settings are right")
	}
}
