package main

import (
	"context"
	"crypto/ed25519"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"time"

	"github.com/boracomet/gocker/internal/cli"
	"github.com/boracomet/gocker/internal/config"
	"github.com/boracomet/gocker/internal/core"
)

const (
	runningFile = "running.json" // in the data folder, which only the panel's own user can read
	proofHeader = "X-Gocker-Proof"
)

// running records the health check identity and the pinned endpoint for local CLI traffic.
type running struct {
	Addr  string            `json:"addr"`
	Key   string            `json:"key"`
	Local cli.LocalEndpoint `json:"local"`
}

func (r running) proof(nonce string) string {
	m := hmac.New(sha256.New, []byte(r.Key))
	_, _ = io.WriteString(m, r.Addr+"\n"+nonce)
	return hex.EncodeToString(m.Sum(nil))
}

// announce writes the file and returns what takes it away again.
func announce(cfg config.Config, addr string, local cli.LocalEndpoint) (running, func(), error) {
	local.BrowserURL = "http://" + localAddr(addr)
	r, path := running{Addr: addr, Key: rand.Text(), Local: local}, cfg.Path(runningFile)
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

// listenLocal creates a separate TLS listener so the browser and existing remote CLI addresses keep working.
func listenLocal() (net.Listener, cli.LocalEndpoint, error) {
	var endpoint cli.LocalEndpoint
	public, private, err := ed25519.GenerateKey(nil)
	if err != nil {
		return nil, endpoint, err
	}
	now := time.Now()
	cert := &x509.Certificate{
		NotBefore: now.Add(-time.Minute), NotAfter: now.AddDate(1, 0, 0),
		KeyUsage: x509.KeyUsageDigitalSignature,
	}
	leaf, err := x509.CreateCertificate(rand.Reader, cert, cert, public, private)
	if err != nil {
		return nil, endpoint, err
	}
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return nil, endpoint, err
	}
	sum := sha256.Sum256(leaf)
	endpoint = cli.LocalEndpoint{Addr: l.Addr().String(), Pin: hex.EncodeToString(sum[:])}
	return tls.NewListener(l, &tls.Config{
		MinVersion:   tls.VersionTLS13,
		Certificates: []tls.Certificate{{Certificate: [][]byte{leaf}, PrivateKey: private}},
	}), endpoint, nil
}

func readRunning(cfg config.Config) (running, error) {
	var r running
	b, err := os.ReadFile(cfg.Path(runningFile))
	if err == nil {
		err = json.Unmarshal(b, &r)
	}
	return r, err
}

// findRunning returns the address of the panel that uses this data folder, after that panel has proved who it is.
// This checks service readiness; credential requests use the separate pinned endpoint.
func findRunning(ctx context.Context, cfg config.Config) (addr string, err error) {
	r, err := readRunning(cfg)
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
