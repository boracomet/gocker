package main

import (
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/boracomet/gocker/internal/cli"
	"github.com/boracomet/gocker/internal/config"
	gservice "github.com/boracomet/gocker/internal/service"
)

// Nobody sees what a Windows service prints: why it did not start must be in the log file.
func TestFailedStartIsInTheLog(t *testing.T) {
	defer slog.SetDefault(slog.Default())
	cfg := config.Config{DataDir: t.TempDir(), PanelAddr: "127.0.0.1:0", HTTPAddr: "off", HTTPSAddr: "off"}
	if err := os.WriteFile(cfg.Path("gocker.db"), nil, 0o600); err != nil { // a database without its key
		t.Fatal(err)
	}
	var logged *cli.ExitError
	if err := serveWithLog(t.Context(), cfg); !errors.As(err, &logged) {
		t.Fatalf("got %v", err)
	}
	b, err := os.ReadFile(gservice.LogFile(cfg.DataDir))
	if err != nil || !strings.Contains(string(b), "Gocker stopped") || !strings.Contains(string(b), "The encryption key is missing") {
		t.Fatalf("%v: %s", err, b)
	}
}

func TestNoSecondGockerOfAnotherKind(t *testing.T) {
	home := t.TempDir()
	if serviceOf(home) {
		t.Fatal("found a service in an empty folder")
	}
	unit := filepath.Join(home, ".config/systemd/user/gocker.service")
	if err := os.MkdirAll(filepath.Dir(unit), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(unit, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if !serviceOf(home) {
		t.Error("the service of one person was not found")
	}
}

func TestTerminalThatEndsWithTheService(t *testing.T) {
	for groups, want := range map[string]bool{
		"0::/system.slice/gocker.service\n": true,
		"12:cpu:/\n1:name=systemd:/user.slice/user-1000.slice/user@1000.service/app.slice/gocker.service\n0::/\n": true,
		"0::/system.slice/gocker.service/shell\n":                 true,
		"0::/user.slice/user-0.slice/session-4.scope\n":           false,
		"0::/system.slice/not-gocker.service\n":                   false,
		"0::/system.slice/run-gocker.service-of-somebody.scope\n": false,
		"": false,
	} {
		if endsWithService(groups) != want {
			t.Errorf("%q", groups)
		}
	}
}

func TestSettingsOutliveAFailedChange(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root keeps them in the folder of the machine, where a Gocker may be installed")
	}
	home := t.TempDir()
	for _, k := range []string{"HOME", "XDG_CONFIG_HOME", "AppData"} {
		t.Setenv(k, home)
	}
	const db = "postgres://g:p@db/gocker"
	t.Setenv("GOCKER_DATA", filepath.Join(home, "data"))
	t.Setenv("GOCKER_DB", db)
	cfg, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	broken := errors.New("no room on the disk")
	if err := swapService(cfg, func() error { return nil }, func() error { return broken }); !errors.Is(err, broken) {
		t.Fatal(err)
	}
	t.Setenv("GOCKER_DATA", "")
	t.Setenv("GOCKER_DB", "")
	if cfg, err = config.Load(); err != nil || cfg.Source() != db || cfg.DataDir != filepath.Join(home, "data") {
		t.Errorf("the next try does not know the settings any more: %+v %v", cfg, err)
	}
}
