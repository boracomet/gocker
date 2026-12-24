package main

import (
	"context"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/boracomet/gocker/internal/config"
)

// The whole program moves to another data folder: its file is made in the panel and read by the command line there.
func TestPanelMoves(t *testing.T) {
	cfg, b := startGocker(t)
	b.call("POST", "/backups/move", m{"passphrase": "a password for the move"}, nil, 200)
	eventually(t, "the file of the move", 20*time.Second, func() bool {
		var v struct{ Step, Problem string }
		b.call("GET", "/backups/move", nil, &v, 200)
		if v.Problem != "" {
			t.Fatal(v.Problem)
		}
		return v.Step == "ready"
	})
	res, err := b.c.Get(b.base + "/backups/move/file")
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if res.StatusCode != 200 || len(raw) == 0 {
		t.Fatalf("status %d, %d bytes", res.StatusCode, len(raw))
	}
	file := filepath.Join(t.TempDir(), "gocker-move.enc")
	if err := os.WriteFile(file, raw, 0o600); err != nil {
		t.Fatal(err)
	}

	// The old one says where the panel went, whatever address somebody opens.
	b.call("POST", "/backups/move/rest", m{}, nil, 200)
	resting := func() bool {
		res, err := http.Get("http://" + cfg.PanelAddr + "/apps")
		if err != nil {
			return false // it changes over
		}
		defer res.Body.Close()
		page, _ := io.ReadAll(res.Body)
		return res.StatusCode == http.StatusServiceUnavailable && strings.Contains(string(page), "gocker wake")
	}
	eventually(t, "the old panel to rest", 20*time.Second, resting)
	if err := healthcheck(t.Context(), cfg); err != nil {
		t.Errorf("a resting panel is not a broken one: %v", err)
	}

	next := config.Config{DataDir: t.TempDir(), PanelAddr: freeAddr(t), HTTPAddr: freeAddr(t), HTTPSAddr: "off"}
	if _, err := takeMove(next, file, "another password"); err == nil {
		t.Fatal("opened with a wrong password")
	}
	if yes, err := takeMove(next, file, "a password for the move"); !yes || err != nil {
		t.Fatal(yes, err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- serve(ctx, next) }()
	defer func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("serve: %v", err)
		}
	}()
	eventually(t, "the panel in its new place", 20*time.Second, func() bool { return healthcheck(ctx, next) == nil })
	n := newBrowser(t, next.PanelAddr)
	n.call("POST", "/auth/login", m{"email": "owner@example.com", "password": e2ePassword}, nil, 200)
	var v struct{ Arrival *struct{ Done bool } }
	n.call("GET", "/backups/move", nil, &v, 200)
	if v.Arrival == nil {
		t.Error("the new panel does not say where it came from")
	}

	if err := wake(t.Context(), cfg); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the old panel to go on", 20*time.Second, func() bool {
		res, err := b.c.Get(b.base + "/me")
		if err != nil {
			return false // it changes over, and nobody answers for a moment
		}
		res.Body.Close()
		return res.StatusCode == http.StatusOK
	})
	if err := wake(t.Context(), cfg); err == nil {
		t.Error("a panel that does not rest was woken")
	}
}
