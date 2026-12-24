// Package registry keeps the sign-ins for places that hand out private images.
package registry

import (
	"context"
	"log/slog"
	"net"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/httpx"
	"github.com/boracomet/gocker/internal/lazyre"
	"github.com/boracomet/gocker/internal/runtime"
	"github.com/boracomet/gocker/internal/store"
)

// Hub is how the sign-in for Docker Hub is stored.
const Hub = "docker.io"

// Service implements httpx.Module.
type Service struct{ o Options }

// Options is what New needs.
type Options struct {
	Store   *store.Store
	Audit   core.Auditor
	Confirm gin.HandlerFunc
	Try     func(ctx context.Context, l runtime.Login) error // asks the registry whether a sign-in is right
}

func New(o Options) *Service { return &Service{o} }

func (s *Service) Routes(_, api *gin.RouterGroup) {
	g := api.Group("/registries", httpx.Need(core.CapSettings))
	g.GET("", s.list)
	g.PUT("", s.o.Confirm, s.put)
	g.DELETE("/:id", s.o.Confirm, s.delete)
}

type entry struct {
	ID        string `json:"id"`
	Host      string `json:"host"`
	Username  string `json:"username"`
	CreatedAt int64  `json:"createdAt"`
	secret    string
}

func (s *Service) all(ctx context.Context) ([]entry, error) {
	rows, err := s.o.Store.DB.QueryContext(ctx, `SELECT id, host, username, secret_enc, created_at FROM registries ORDER BY host`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []entry{}
	for rows.Next() {
		var e entry
		if err := rows.Scan(&e.ID, &e.Host, &e.Username, &e.secret, &e.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

func scope(host string) string { return "registry:" + host }

// Logins returns every sign-in that can be read, for the driver.
func (s *Service) Logins(ctx context.Context) []runtime.Login {
	all, err := s.all(ctx)
	if err != nil {
		slog.Error("registries not read", "err", err)
		return nil
	}
	var out []runtime.Login
	for _, e := range all {
		pass, err := s.o.Store.Box.Open(scope(e.Host), e.secret)
		if err != nil {
			slog.Error("the password of a registry cannot be read", "registry", e.Host, "err", err)
			continue
		}
		out = append(out, runtime.Login{Host: e.Host, Username: e.Username, Password: pass})
	}
	return out
}

func (s *Service) list(c *gin.Context) {
	all, err := s.all(c.Request.Context())
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, gin.H{"items": all})
}

var hostPattern = lazyre.New(`^[a-z0-9]([a-z0-9.-]{0,251}[a-z0-9])?$`)

// cleanHost turns what people paste into the name that stands at the beginning of an image.
func cleanHost(in string) (string, bool) {
	h := strings.ToLower(strings.TrimSpace(in))
	h = strings.TrimPrefix(strings.TrimPrefix(h, "https://"), "http://")
	h, _, _ = strings.Cut(h, "/")
	switch h {
	case "", Hub, "hub.docker.com", "index.docker.io", "registry-1.docker.io", "registry.hub.docker.com":
		return Hub, in != ""
	}
	name, port := h, ""
	if n, p, err := net.SplitHostPort(h); err == nil {
		name, port = n, ":"+p
	}
	// The first part of an image is only a host when it has a dot or a port.
	if !hostPattern.MatchString(name) || !strings.Contains(name, ".") && port == "" && name != "localhost" || strings.Trim(port, ":0123456789") != "" {
		return "", false
	}
	return name + port, true
}

func (s *Service) put(c *gin.Context) {
	var in struct {
		Host     string `json:"host"`
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if !httpx.Bind(c, &in) {
		return
	}
	host, ok := cleanHost(in.Host)
	in.Username = strings.TrimSpace(in.Username)
	switch {
	case !ok:
		httpx.Fail(c, core.Bad("host", "bad_host", core.T("Type the address of the registry, for example ghcr.io.", "Deponun adresini yazın, örneğin ghcr.io.")))
		return
	case in.Username == "" || len(in.Username) > 200:
		httpx.Fail(c, core.Bad("username", "missing_username", core.T("Type the user name.", "Kullanıcı adını yazın.")))
		return
	case in.Password == "" || len(in.Password) > 16<<10: // a key file of Google is long
		httpx.Fail(c, core.Bad("password", "missing_password", core.T("Type the password or access token.", "Parolayı ya da erişim anahtarını yazın.")))
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 40*time.Second)
	defer cancel()
	if err := s.o.Try(ctx, runtime.Login{Host: host, Username: in.Username, Password: in.Password}); err != nil {
		httpx.Fail(c, err)
		return
	}
	_, err := s.o.Store.DB.ExecContext(ctx, `INSERT INTO registries (id, host, username, secret_enc, created_at) VALUES (?,?,?,?,?)
		ON CONFLICT (host) DO UPDATE SET username=excluded.username, secret_enc=excluded.secret_enc`,
		core.NewID("reg"), host, in.Username, s.o.Store.Box.Seal(scope(host), in.Password), core.Now())
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	s.o.Audit.Record(ctx, httpx.User(c), "registry.save", "settings", "registries", map[string]any{"host": host, "username": in.Username})
	httpx.OK(c, nil)
}

func (s *Service) delete(c *gin.Context) {
	ctx := c.Request.Context()
	var host string
	err := s.o.Store.DB.QueryRowContext(ctx, `SELECT host FROM registries WHERE id=?`, c.Param("id")).Scan(&host)
	if err == nil {
		_, err = s.o.Store.DB.ExecContext(ctx, `DELETE FROM registries WHERE id=?`, c.Param("id"))
	}
	if err != nil {
		httpx.Fail(c, store.NotFound(err))
		return
	}
	s.o.Audit.Record(ctx, httpx.User(c), "registry.delete", "settings", "registries", map[string]any{"host": host})
	httpx.OK(c, nil)
}
