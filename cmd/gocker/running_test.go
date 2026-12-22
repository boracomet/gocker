package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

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
	me, gone, err := announce(cfg, s.Listener.Addr().String())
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
