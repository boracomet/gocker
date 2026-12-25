package deploy

import (
	"context"
	"database/sql"
	"net/url"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/httpx"
	"github.com/boracomet/gocker/internal/store"
)

// redirect is a name whose visitors are sent to another address, for example www.example.com to example.com.
type redirect struct {
	ID        string    `json:"id"`
	Host      string    `json:"host"`
	Target    string    `json:"target"`
	HTTPS     bool      `json:"https"`
	KeepPath  bool      `json:"keepPath"`
	Permanent bool      `json:"permanent"`
	CreatedAt int64     `json:"createdAt"`
	Problem   core.Text `json:"problem"` // of its certificate
}

const maxRedirects = 200

func (s *Service) redirects(ctx context.Context) ([]redirect, error) {
	rows, err := s.st.DB.QueryContext(ctx, `SELECT id, host, target, https, keep_path, permanent, created_at FROM redirects ORDER BY host`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []redirect{}
	for rows.Next() {
		var r redirect
		if err := rows.Scan(&r.ID, &r.Host, &r.Target, &r.HTTPS, &r.KeepPath, &r.Permanent, &r.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *Service) isRedirect(ctx context.Context, host string) (yes bool, err error) {
	err = s.st.DB.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM redirects WHERE host=?)`, host).Scan(&yes)
	return yes, err
}

func (s *Service) listRedirects(c *gin.Context) {
	all, err := s.redirects(c.Request.Context())
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	for _, cert := range s.proxyStatus().Certificates {
		for i := range all {
			if all[i].Host == cert.Host {
				all[i].Problem = cert.Error
			}
		}
	}
	httpx.OK(c, gin.H{"items": all})
}

// cleanTarget accepts a whole address without a name and password in it.
func cleanTarget(in string) (string, error) {
	in = strings.TrimSpace(in)
	if in != "" && !strings.Contains(in, "://") {
		in = "https://" + in
	}
	u, err := url.Parse(in)
	if err != nil || u.Scheme != "http" && u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.Fragment != "" || len(in) > 2000 {
		return "", core.Bad("target", "bad_target", core.T("Type a whole address, for example https://example.com.", "Tam bir adres yazın, örneğin https://example.com."))
	}
	return u.String(), nil
}

func (s *Service) addRedirect(c *gin.Context) {
	b := struct {
		Host      string `json:"host"`
		Target    string `json:"target"`
		HTTPS     bool   `json:"https"`
		KeepPath  bool   `json:"keepPath"`
		Permanent bool   `json:"permanent"`
	}{HTTPS: true, KeepPath: true, Permanent: true}
	if !httpx.Bind(c, &b) {
		return
	}
	ctx := c.Request.Context()
	host, err := cleanHost(b.Host)
	if err == nil {
		b.Target, err = cleanTarget(b.Target)
	}
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	if u, _ := url.Parse(b.Target); strings.EqualFold(u.Hostname(), host) {
		httpx.Fail(c, core.Bad("target", "redirect_loop", core.T("A name cannot lead to itself.", "Bir ad kendisine götüremez.")))
		return
	}
	if s.panelName(host) {
		httpx.Fail(c, errTaken())
		return
	}
	r := redirect{ID: core.NewID("red"), Host: host, Target: b.Target, HTTPS: b.HTTPS, KeepPath: b.KeepPath, Permanent: b.Permanent, CreatedAt: core.Now()}
	err = s.st.Tx(ctx, func(tx *sql.Tx) error {
		var taken bool
		var n int
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM domains WHERE host=?), (SELECT COUNT(*) FROM redirects)`, host).Scan(&taken, &n); err != nil {
			return err
		}
		if taken {
			return errTaken()
		}
		if n >= maxRedirects {
			return core.Conflict("too_many_redirects", core.Tf("There can be at most %d redirects.", "En fazla %d yönlendirme olabilir.", maxRedirects))
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO redirects (id, host, target, https, keep_path, permanent, created_at) VALUES (?,?,?,?,?,?,?)`,
			r.ID, r.Host, r.Target, r.HTTPS, r.KeepPath, r.Permanent, r.CreatedAt)
		return err
	})
	if store.IsUnique(err) {
		err = errTaken()
	}
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	s.o.Audit.Record(ctx, httpx.User(c), "redirect.add", "settings", "redirects", map[string]any{"host": r.Host, "target": r.Target})
	s.applyRoutes(ctx)
	httpx.OK(c, gin.H{"item": r, "dns": s.checkDNS(ctx, r.Host)})
}

func (s *Service) deleteRedirect(c *gin.Context) {
	ctx := c.Request.Context()
	var host string
	err := s.st.DB.QueryRowContext(ctx, `SELECT host FROM redirects WHERE id=?`, c.Param("id")).Scan(&host)
	if err == nil {
		_, err = s.st.DB.ExecContext(ctx, `DELETE FROM redirects WHERE id=?`, c.Param("id"))
	}
	if err != nil {
		httpx.Fail(c, store.NotFound(err))
		return
	}
	s.o.Audit.Record(ctx, httpx.User(c), "redirect.delete", "settings", "redirects", map[string]any{"host": host})
	s.applyRoutes(ctx)
	httpx.OK(c, nil)
}

// FreeName reads a name that shall lead to something else than an app, and refuses one that is in use. Mine is the name
// that thing has already, "" when it has none.
func (s *Service) FreeName(ctx context.Context, typed, mine string) (string, error) {
	host, err := cleanHost(typed)
	if err != nil || host == mine {
		return host, err
	}
	var used bool
	if err := s.st.DB.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM domains WHERE host=?) OR EXISTS (SELECT 1 FROM redirects WHERE host=?)`, host, host).Scan(&used); err != nil {
		return "", err
	}
	if used || s.panelName(host) {
		return "", errTaken()
	}
	return host, nil
}

// NameLeads tells whether a name leads to this machine, and has its certificate tried for again soon.
func (s *Service) NameLeads(ctx context.Context, host string) (bool, core.Text) {
	r := s.checkDNS(ctx, host)
	if len(r.Found) > 0 && s.o.Proxy != nil {
		s.o.Proxy.Retry(host)
	}
	return r.OK, r.Message
}
