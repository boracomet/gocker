package main

import (
	"errors"
	"log/slog"
	"os"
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
