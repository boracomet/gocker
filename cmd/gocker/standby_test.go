package main

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/boracomet/gocker/internal/backup"
	"github.com/boracomet/gocker/internal/config"
)

// A Gocker without an account becomes the standby of a panel, keeps waiting over a restart, and is an ordinary new one
// again when that panel lets it go.
func TestStandsBy(t *testing.T) {
	cfg := config.Config{DataDir: t.TempDir(), PanelAddr: freeAddr(t), HTTPAddr: freeAddr(t), HTTPSAddr: "off"}
	start := func() (stop func()) {
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error, 1)
		go func() { done <- serve(ctx, cfg) }()
		eventually(t, "Gocker to answer", 20*time.Second, func() bool { return healthcheck(ctx, cfg) == nil })
		return func() {
			cancel()
			if err := <-done; err != nil {
				t.Errorf("serve: %v", err)
			}
		}
	}
	page := func() (int, string) {
		res, err := http.Get("http://" + cfg.PanelAddr + "/")
		if err != nil {
			return 0, "" // it changes over
		}
		defer res.Body.Close()
		raw, _ := io.ReadAll(res.Body)
		return res.StatusCode, string(raw)
	}
	waiting := func() bool {
		status, text := page()
		return status == http.StatusServiceUnavailable && strings.Contains(text, "gocker takeover")
	}

	stop := start()
	if err := takeOver(cfg); err == nil {
		t.Error("an ordinary Gocker took over from nobody")
	}
	s, end, err := people(cfg)
	if err != nil {
		t.Fatal(err)
	}
	token, _, err := s.SetupToken(t.Context())
	end()
	if err != nil {
		t.Fatal(err)
	}
	b := newBrowser(t, cfg.PanelAddr)
	secret := strings.Repeat("s", 40)
	news := m{"secret": secret, "from": "old-box", "after": 5, "signs": []string{"203.0.113.9:443"}, "others": []string{}}
	invitation := m{"token": "wrong"}
	for k, v := range news {
		invitation[k] = v
	}
	b.call("POST", "/setup/standby", invitation, nil, 400)
	invitation["token"] = token
	b.call("POST", "/setup/standby", invitation, nil, 200)
	eventually(t, "Gocker to stand by", 20*time.Second, waiting)
	if _, text := page(); !strings.Contains(text, "old-box") {
		t.Error("the page does not say for whom it waits")
	}
	if err := printSetup(t.Context(), cfg); err == nil {
		t.Error("it offers an account")
	}
	stop()

	stop = start()
	defer func() { stop() }()
	if !waiting() {
		t.Fatal("after a restart it does not stand by any more")
	}
	b.call("POST", "/standby/news", news, nil, 200)
	if err := takeOver(cfg); err == nil {
		t.Error("it took over without a copy")
	}
	b.call("POST", "/standby/end", news, nil, 200)
	eventually(t, "an ordinary new panel", 20*time.Second, func() bool {
		status, _ := page()
		return status == http.StatusOK && !backup.StandsBy(cfg.DataDir)
	})
	b.call("POST", "/standby/news", news, nil, 409)
}
