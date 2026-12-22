package main

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"time"

	"github.com/boracomet/gocker/internal/config"
	"github.com/boracomet/gocker/internal/core"
)

const (
	runningFile = "running.json" // in the data folder, which only the panel's own user can read
	proofHeader = "X-Gocker-Proof"
)

// running is what a panel leaves in its data folder while it runs. "gocker login" learns from it where the panel
// really listens, and can make whoever answers there prove that it is this panel before a key goes out.
type running struct {
	Addr string `json:"addr"`
	Key  string `json:"key"`
}

func (r running) proof(nonce string) string {
	m := hmac.New(sha256.New, []byte(r.Key))
	_, _ = io.WriteString(m, r.Addr+"\n"+nonce)
	return hex.EncodeToString(m.Sum(nil))
}

// announce writes the file and returns what takes it away again.
func announce(cfg config.Config, addr string) (running, func(), error) {
	r, path := running{Addr: addr, Key: rand.Text()}, cfg.Path(runningFile)
	b, err := json.Marshal(r)
	if err != nil {
		return r, nil, err
	}
	_ = os.Remove(path) // left behind by a crash, perhaps with other rights
	if err := os.WriteFile(path, b, 0o600); err != nil {
		return r, nil, err
	}
	return r, func() { _ = os.Remove(path) }, nil
}

var errNotRunning = &core.Error{Code: "not_running", Message: core.T(
	"The panel on this machine is not running, so nobody can sign in. Start it first, or look what is wrong: gocker service status",
	"Bu makinedeki panel çalışmıyor, bu yüzden giriş yapılamıyor. Önce onu başlatın ya da sorunun ne olduğuna bakın: gocker service status")}

// findRunning returns the address of the panel that uses this data folder, after that panel has proved who it is.
// Anybody on this machine may listen on a port that is free, and would otherwise be handed the owner's key.
func findRunning(ctx context.Context, cfg config.Config) (addr string, err error) {
	var r running
	b, err := os.ReadFile(cfg.Path(runningFile))
	if err == nil {
		err = json.Unmarshal(b, &r)
	}
	if err != nil || r.Key == "" {
		return "", errNotRunning.With(err)
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	addr, nonce := localAddr(r.Addr), rand.Text()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+addr+"/healthz?nonce="+nonce, nil)
	if err != nil {
		return "", errNotRunning.With(err)
	}
	res, err := (&http.Client{Transport: &http.Transport{DisableKeepAlives: true}}).Do(req) // never through a proxy
	if err != nil {
		return "", errNotRunning.With(err)
	}
	defer res.Body.Close()
	if !hmac.Equal([]byte(res.Header.Get(proofHeader)), []byte(r.proof(nonce))) {
		return "", errNotRunning
	}
	return addr, nil
}
