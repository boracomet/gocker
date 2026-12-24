package share

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/lazyre"
	"github.com/boracomet/gocker/internal/runtime"
)

// proofPath is a page of Gocker, not of the app: with it the address checks itself from the internet.
const proofPath = "/.well-known/gocker-share/"

var givenHost = lazyre.New(`^[a-z0-9]+(-[a-z0-9]+)*\.trycloudflare\.com$`)

// serve keeps one address open until ctx ends or it is lost.
func (s *Service) serve(ctx context.Context, appID string, a *address) error {
	select {
	case <-s.ready:
	case <-ctx.Done():
		return ctx.Err()
	}
	exe, err := s.program(ctx)
	if err != nil {
		return err
	}
	s.change(appID, a, func(st *State) { st.Status = Connecting })

	proof := core.NewSecret(16)
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return err
	}
	base, cut := context.WithCancel(context.WithoutCancel(ctx))
	srv := &http.Server{
		Handler: prove(proof, s.o.Handler(appID)), ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 2 * time.Minute, MaxHeaderBytes: 64 << 10,
		BaseContext: func(net.Listener) context.Context { return base }, ErrorLog: slog.NewLogLogger(slog.Default().Handler(), slog.LevelDebug),
	}
	served := make(chan struct{})
	go func() { defer close(served); _ = srv.Serve(l) }()
	defer func() {
		cut() // ends WebSockets too
		_ = srv.Close()
		<-served
	}()

	info, err := freeAddr()
	if err != nil {
		return err
	}
	home, err := s.makeDir("home")
	if err != nil {
		return err
	}
	config := filepath.Join(s.o.Dir, "empty.yml") // without it the program reads what the person has set up for a tunnel of their own
	if err := os.WriteFile(config, []byte("{}\n"), 0o600); err != nil {
		return err
	}
	said := &tail{}
	tool, err := runtime.StartTool(exe, []string{"tunnel", "--config", config, "--no-autoupdate", "--grace-period", "2s",
		"--metrics", info, "--url", "http://" + l.Addr().String()}, nil, home, filepath.Join(s.o.Dir, core.NewID("run")+".json"), said)
	if err != nil {
		return err
	}
	defer tool.Stop(s.tm.grace)
	t := &link{info: info, tool: tool, said: said}
	defer t.http.CloseIdleConnections()

	host, err := s.connect(ctx, t)
	if err != nil {
		return err
	}
	if err := s.waitReached(ctx, t, host, proof); err != nil {
		return err
	}
	slog.Info("temporary address is open", "app", appID, "host", host)
	s.change(appID, a, func(st *State) { st.Status, st.URL = Open, "https://"+host })
	return s.watch(ctx, appID, a, t)
}

// prove answers the check of the address itself; everything else goes to the app.
func prove(proof string, app http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == proofPath+proof {
			w.Header().Set("Cache-Control", "no-store")
			_, _ = io.WriteString(w, proof)
			return
		}
		app.ServeHTTP(w, r)
	})
}

// link is a running cloudflared. It answers questions about itself on an address of this machine.
type link struct {
	info string
	tool *runtime.Tool
	said *tail
	http http.Transport
}

func (t *link) ask(ctx context.Context, path string) (int, []byte) {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+t.info+path, nil)
	if err != nil {
		return 0, nil
	}
	res, err := t.http.RoundTrip(req)
	if err != nil {
		return 0, nil
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(res.Body, 4<<10))
	return res.StatusCode, b
}

// host is the address Cloudflare has given out, "" while there is none.
func (t *link) host(ctx context.Context) string {
	var v struct {
		Hostname string `json:"hostname"`
	}
	if code, b := t.ask(ctx, "/quicktunnel"); code != http.StatusOK || json.Unmarshal(b, &v) != nil || !givenHost.MatchString(v.Hostname) {
		return ""
	}
	return v.Hostname
}

func (t *link) connected(ctx context.Context) bool {
	code, _ := t.ask(ctx, "/ready")
	return code == http.StatusOK
}

// connect waits until Cloudflare has given out an address and the connection stands.
func (s *Service) connect(ctx context.Context, t *link) (string, error) {
	host := ""
	for end := time.Now().Add(s.tm.connect); ; {
		if host == "" {
			host = t.host(ctx)
		}
		if host != "" && t.connected(ctx) {
			return host, nil
		}
		if time.Now().After(end) {
			if host == "" {
				return "", errNoAddress.With(t.said.err())
			}
			return "", errNoConnection.With(t.said.err())
		}
		if err := t.pause(ctx, s.tm.tick); err != nil {
			if err == errEnded { //nolint:errorlint // our own value
				err = t.said.why()
			}
			return "", err
		}
	}
}

// waitReached waits until a request from the internet arrives here. Nobody should get an address before that: a
// browser that asks too early remembers for a while that the name does not exist.
//
// Cloudflare may switch a new address on only after many minutes (github.com/cloudflare/cloudflared/issues/1835).
// Patience is the only cure: a second try gets another address and starts at the end of the queue.
func (s *Service) waitReached(ctx context.Context, t *link, host, proof string) error {
	start := time.Now()
	for last := start; ; {
		if s.reached(ctx, host, proofPath+proof, proof) {
			return nil
		}
		waited := time.Since(start)
		if waited > s.tm.reach {
			return errNotReachable.With(t.said.err())
		}
		if t.connected(ctx) {
			last = time.Now()
		} else if time.Since(last) > s.tm.lost {
			return errLost
		}
		if err := t.pause(ctx, max(s.tm.try, min(waited/30, 20*time.Second))); err != nil {
			return err
		}
	}
}

// watch looks after an open address. cloudflared connects again by itself; we only say how it is.
func (s *Service) watch(ctx context.Context, appID string, a *address, t *link) error {
	last := time.Now()
	for {
		if err := t.pause(ctx, s.tm.watch); err != nil {
			return err
		}
		status := Open
		if t.connected(ctx) {
			last = time.Now()
		} else if status = Connecting; time.Since(last) > s.tm.lost {
			return errLost
		}
		if ctx.Err() == nil {
			s.change(appID, a, func(st *State) { st.Status = status })
		}
	}
}

// pause waits. It returns early with an error when the program or ctx ends.
func (t *link) pause(ctx context.Context, d time.Duration) error {
	w := time.NewTimer(d)
	defer w.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.tool.Done():
		return errEnded
	case <-w.C:
		return nil
	}
}

// reachedFromOutside asks for a page through Cloudflare. It connects to Cloudflare under a name that always exists and
// only then says which site it wants, so no name server learns too early that the new name does not exist yet.
func reachedFromOutside(ctx context.Context, host, path, want string) bool {
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	d := net.Dialer{Timeout: 5 * time.Second}
	tr := &http.Transport{DisableKeepAlives: true, TLSHandshakeTimeout: 5 * time.Second, DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
		return d.DialContext(ctx, network, "trycloudflare.com:443")
	}}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://"+host+path, nil)
	if err != nil {
		return false
	}
	res, err := tr.RoundTrip(req)
	if err != nil {
		slog.Debug("temporary address not reached yet", "host", host, "err", err)
		return false
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(res.Body, 256))
	return res.StatusCode == http.StatusOK && string(b) == want
}

func freeAddr() (string, error) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return "", err
	}
	defer l.Close()
	return l.Addr().String(), nil
}

// tail keeps the last lines the program printed, for the log when something goes wrong.
type tail struct {
	mu    sync.Mutex
	lines []string
}

func (t *tail) Write(b []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	for line := range bytes.Lines(b) {
		if text := strings.TrimSpace(string(line)); text != "" {
			t.lines = append(t.lines, text[:min(len(text), 400)])
		}
	}
	t.lines = t.lines[max(0, len(t.lines)-12):]
	return len(b), nil
}

func (t *tail) text() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return strings.Join(t.lines, "\n")
}

func (t *tail) err() error { return ended(t.text()) }

type ended string

func (e ended) Error() string { return "cloudflared said: " + string(e) }

// why explains an end before there was an address.
func (t *tail) why() error {
	text := t.text()
	switch {
	case strings.Contains(text, "429") || strings.Contains(text, "1015"):
		return errTooOften.With(t.err())
	case strings.Contains(text, "trycloudflare.com"): // it could not ask for one
		return errNoAddress.With(t.err())
	}
	return errNotStarted.With(t.err())
}
