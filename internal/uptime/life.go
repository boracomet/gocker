package uptime

import (
	"context"
	"log/slog"
	"net/http"
	"net/url"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/httpx"
)

// A panel cannot tell anybody that it is gone. So it can open an address of a service elsewhere for as long as it is
// well, and that service speaks up when nothing comes any more.

const (
	settingLife   = "uptime.life"   // the address, sealed: whoever knows it can give the sign too
	settingLifeAt = "uptime.lifeAt" // the last sign that arrived

	lifeEvery = 5 * time.Minute
	lifeRetry = time.Minute // also after a start, when the web server is only opening its ports
)

type life struct {
	Host    string `json:"host"` // "" = off
	LastAt  int64  `json:"lastAt"`
	Problem string `json:"problem"`
}

// runLife does nothing at all while no address is set.
func (s *Service) runLife(ctx context.Context) {
	wait := lifeRetry
	for {
		at, err := s.st.SecretSetting(ctx, settingLife)
		if err != nil && ctx.Err() == nil {
			slog.Warn("the address for the sign of life was not read", "err", err)
		}
		t := time.NewTimer(wait)
		if at == "" && err == nil {
			t.Stop() // only somebody who sets an address wakes it
		}
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-s.lifeSoon:
			t.Stop()
			wait = lifeEvery // it was just tried
		case <-t.C:
			if wait = lifeEvery; at == "" || !s.sign(ctx, at).IsZero() {
				wait = lifeRetry
			}
		}
	}
}

// sign gives one sign, but only when the panel really does its work, and returns why there was none.
func (s *Service) sign(ctx context.Context, at string) (why core.Text) {
	defer func() {
		s.mu.Lock()
		s.lifeWhy = why
		s.mu.Unlock()
	}()
	if s.o.Well != nil && !s.o.Well() {
		return core.T("No sign was sent, because the web server for your apps does not listen.", "Uygulamalarınızın web sunucusu dinlemediği için işaret gönderilmedi.")
	}
	var before int64
	_, err := s.st.Setting(ctx, settingLifeAt, &before)
	if err == nil {
		err = s.st.SetSetting(ctx, settingLifeAt, before) // a full disk is no good health either
	}
	if err != nil {
		slog.Warn("no sign of life", "err", err)
		return core.T("No sign was sent, because the database cannot be written.", "Veritabanına yazılamadığı için işaret gönderilmedi.")
	}
	const seconds = 15
	tctx, cancel := context.WithTimeout(ctx, seconds*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(tctx, http.MethodGet, at, nil)
	if err != nil {
		return core.T("The address is not valid.", "Adres geçerli değil.")
	}
	req.Header.Set("User-Agent", "Gocker-Uptime")
	res, err := s.http.Do(req)
	if err != nil {
		return reason(err, seconds)
	}
	_ = res.Body.Close()
	if res.StatusCode >= 300 {
		return core.Tf("It answered with the error %d.", "%d hatasıyla yanıt verdi.", res.StatusCode)
	}
	if err := s.st.SetSetting(ctx, settingLifeAt, s.now().UnixMilli()); err != nil {
		slog.Warn("sign of life not noted", "err", err)
	}
	return core.Text{}
}

func (s *Service) life(ctx context.Context, locale string) (l life, err error) {
	at, err := s.st.SecretSetting(ctx, settingLife)
	if err != nil || at == "" {
		return l, err
	}
	if u, err := url.Parse(at); err == nil {
		l.Host = u.Host
	}
	s.mu.Lock()
	l.Problem = s.lifeWhy.In(locale)
	s.mu.Unlock()
	_, err = s.st.Setting(ctx, settingLifeAt, &l.LastAt)
	return l, err
}

func (s *Service) getLife(c *gin.Context) {
	l, err := s.life(c.Request.Context(), httpx.User(c).Locale)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, l)
}

// setLife keeps an address and tries it at once.
func (s *Service) setLife(c *gin.Context) {
	var in struct {
		URL string `json:"url"`
	}
	if !httpx.Bind(c, &in) {
		return
	}
	at, host := "", ""
	if in.URL != "" {
		u, err := address(in.URL)
		if err != nil {
			httpx.Fail(c, err)
			return
		}
		at, host = u.String(), u.Host
	}
	ctx := context.WithoutCancel(c.Request.Context())
	if err := s.st.SetSecretSetting(ctx, settingLife, at); err != nil {
		httpx.Fail(c, err)
		return
	}
	if err := s.st.SetSetting(ctx, settingLifeAt, int64(0)); err != nil {
		httpx.Fail(c, err)
		return
	}
	s.o.Audit.Record(ctx, httpx.User(c), "check.life", "check", "", map[string]any{"host": host})
	if at != "" {
		s.sign(ctx, at)
	}
	select {
	case s.lifeSoon <- struct{}{}:
	default:
	}
	s.getLife(c)
}
