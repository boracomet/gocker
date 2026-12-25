package deploy

import (
	"net/mail"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/httpx"
)

// SettingProxyEmail is the settings key of the address certificate authorities write to.
const SettingProxyEmail = "proxy.email"

// ProxyInfo tells how the proxy is doing.
type ProxyInfo interface {
	Status() ProxyStatus
	Retry(host string) // try for a certificate again soon, because a person asked

	// Another panel on this machine may have the ports for visitors until its apps are here.
	Yield(on bool)
	Listening() bool
	TakeCerts(all map[string][]byte) (n int, err error)
}

// ProxyStatus is where the proxy listens and which certificates it holds.
type ProxyStatus struct {
	HTTP         string    // listen address, e.g. ":80"
	HTTPS        string    // "" or "off" when there is no https
	HTTPProblem  core.Text // why it is not listening there, empty when it is
	HTTPSProblem core.Text
	Certificates []Certificate
}

// secure tells whether visitors can use https.
func (st ProxyStatus) secure() bool {
	return st.HTTPS != "" && st.HTTPS != "off" && st.HTTPSProblem.IsZero()
}

// Certificate is one certificate, or the reason why there is none.
type Certificate struct {
	Host      string
	ExpiresAt int64 // unix milliseconds
	Error     core.Text
	Own       bool  // people brought it along
	NextTry   int64 // when it is asked for again by itself, 0 while nothing is wrong
}

func (s *Service) proxyStatus() ProxyStatus {
	if s.o.Proxy == nil {
		return ProxyStatus{}
	}
	return s.o.Proxy.Status()
}

func (s *Service) getProxy(c *gin.Context) {
	ctx, p := c.Request.Context(), httpx.User(c)
	var email string
	if _, err := s.st.Setting(ctx, SettingProxyEmail, &email); err != nil {
		httpx.Fail(c, err)
		return
	}
	st := s.proxyStatus()
	certs := make([]gin.H, 0, len(st.Certificates))
	for _, cert := range st.Certificates {
		certs = append(certs, gin.H{"host": cert.Host, "expiresAt": cert.ExpiresAt, "error": cert.Error.In(localeFor(p)), "own": cert.Own, "nextTry": cert.NextTry})
	}
	ips := []string{}
	if s.o.PublicIPs != nil {
		ips = addresses(s.o.PublicIPs(ctx))
	}
	httpx.OK(c, gin.H{"http": st.HTTP, "https": st.HTTPS, "httpProblem": st.HTTPProblem, "httpsProblem": st.HTTPSProblem, "email": email, "publicIps": ips, "certificates": certs})
}

func (s *Service) putProxy(c *gin.Context) {
	var b struct {
		Email string `json:"email"`
	}
	if !httpx.Bind(c, &b) {
		return
	}
	b.Email = strings.TrimSpace(b.Email)
	if b.Email != "" {
		if a, err := mail.ParseAddress(b.Email); err != nil || a.Address != b.Email || len(b.Email) > 254 {
			httpx.Fail(c, core.Bad("email", "bad_email", core.T("This is not a valid mail address.", "Bu geçerli bir e-posta adresi değil.")))
			return
		}
	}
	ctx := c.Request.Context()
	if err := s.st.SetSetting(ctx, SettingProxyEmail, b.Email); err != nil {
		httpx.Fail(c, err)
		return
	}
	s.o.Audit.Record(ctx, httpx.User(c), "proxy.update", "settings", SettingProxyEmail, map[string]any{"email": b.Email})
	s.getProxy(c)
}
