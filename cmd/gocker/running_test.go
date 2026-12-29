package main

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"github.com/boracomet/gocker/internal/cli"
	"github.com/boracomet/gocker/internal/config"
)

// The owner's key may only go to the panel that uses this data folder, not to whoever listens on its port.
func TestOnlyTheRunningPanelIsFound(t *testing.T) {
	cfg := config.Config{DataDir: t.TempDir()}
	if _, err := findRunning(t.Context(), cfg); err == nil {
		t.Error("found a panel that does not run")
	}
	var me running
	honest := true
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if honest {
			w.Header().Set(proofHeader, me.proof(r.URL.Query().Get("nonce")))
		}
	}))
	defer s.Close()
	me, gone, err := announce(cfg, s.Listener.Addr().String(), cli.LocalEndpoint{})
	if err != nil {
		t.Fatal(err)
	}
	if addr, err := findRunning(t.Context(), cfg); err != nil || addr != me.Addr {
		t.Errorf("%s, %v", addr, err)
	}
	honest = false
	if _, err := findRunning(t.Context(), cfg); err == nil {
		t.Error("somebody else on the panel's port was taken for the panel")
	}
	gone()
	if _, err := os.Stat(cfg.Path(runningFile)); err == nil {
		t.Error("the file is still there after the end")
	}
}

func TestLocalCLISurvivesPanelRestart(t *testing.T) {
	cfg := newConfig(t)
	t.Setenv("GOCKER_DATA", cfg.DataDir)
	t.Setenv("GOCKER_URL", "")
	t.Setenv("GOCKER_TOKEN", "")
	t.Setenv("SUDO_UID", "")
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", dir)
	t.Setenv("APPDATA", dir)
	t.Setenv("HOME", dir)

	stop := runGocker(t, cfg)
	signIn(t, cfg)
	run := func(args ...string) {
		t.Helper()
		var output bytes.Buffer
		ok, err := cli.Run(t.Context(), cli.Env{Args: args, Stderr: &output, Stdout: &output, LocalToken: localToken})
		if !ok || err != nil {
			t.Fatalf("gocker %v: %v: %s", args, err, output.String())
		}
	}
	run("login")
	run("apps")
	stop()
	runGocker(t, cfg)
	run("apps")
}
