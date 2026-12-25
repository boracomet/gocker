package deploy

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net"
	"time"

	"github.com/boracomet/gocker/internal/core"
)

// Certificates of names whose visitors go straight to another server are renewed there, by its own web server. Only
// opening such a name like a browser tells whether that still works.

const (
	locksEvery = 24 * time.Hour
	locksFirst = 10 * time.Minute // after a start
)

// lock is how long the certificate of a name is valid.
type lock struct{ from, until time.Time }

// readLock opens an encrypted connection the way a browser does.
func readLock(ctx context.Context, host string) (lock, error) {
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	conn, err := (&tls.Dialer{Config: &tls.Config{ServerName: host}}).DialContext(ctx, "tcp", net.JoinHostPort(host, "443"))
	if err != nil {
		return lock{}, err
	}
	defer conn.Close()
	c := conn.(*tls.Conn).ConnectionState().PeerCertificates[0]
	return lock{c.NotBefore, c.NotAfter}, nil
}

// checkLocks looks at every name in use whose certificate lies on another server.
func (s *Service) checkLocks() {
	names, err := s.st.Domains(s.base, "")
	if err != nil {
		return
	}
	for _, d := range names {
		if !d.HTTPS || d.Status == domainPending || s.base.Err() != nil {
			continue
		}
		app, err := s.st.App(s.base, d.AppID)
		if err != nil || !s.straight(app, d) {
			continue
		}
		if own := s.kept(d.Host); own != nil && s.now().Before(own.Leaf.NotAfter) {
			if d.LastError != "" && s.withOwn(s.base, d.Host) { // from the time before it
				s.setDomain(s.base, d.Host, domainActive, core.Text{})
			}
			continue // internal/certs warns before that one ends
		}
		s.checkLock(d)
	}
}

func (s *Service) checkLock(d core.Domain) {
	l, err := s.readLock(s.base, d.Host)
	if s.base.Err() != nil {
		return
	}
	status, severity, why := domainActive, "", core.Text{}
	var bad *tls.CertificateVerificationError
	switch {
	case errors.As(err, &bad):
		status, severity = domainError, core.SeverityCritical
		why = core.T("Browsers warn every visitor, because the certificate on the server is not valid. Check that the name leads to the server and that its ports 80 and 443 are open.",
			"Tarayıcılar her ziyaretçiyi uyarıyor, çünkü sunucudaki sertifika geçerli değil. Adın sunucuya götürdüğünü ve sunucunun 80 ile 443 portlarının açık olduğunu kontrol edin.")
		var invalid x509.CertificateInvalidError
		if errors.As(err, &invalid) && invalid.Reason == x509.Expired {
			why = core.T("The certificate on the server has run out, so browsers warn every visitor. Check that the name leads to the server and that its ports 80 and 443 are open.",
				"Sunucudaki sertifikanın süresi doldu, bu yüzden tarayıcılar her ziyaretçiyi uyarıyor. Adın sunucuya götürdüğünü ve sunucunun 80 ile 443 portlarının açık olduğunu kontrol edin.")
		}
	case err != nil: // the site is away, which says nothing about its certificate
		return
	case l.until.Sub(s.now()) < l.until.Sub(l.from)/6: // it should have been renewed when a third was left
		severity = core.SeverityWarning
		why = core.Tf("The server has not renewed this certificate, and it ends on %s. After that browsers warn every visitor. Check that the name leads to the server and that its ports 80 and 443 are open.",
			"Sunucu bu sertifikayı yenilemedi ve süresi %s tarihinde bitiyor. Sonrasında tarayıcılar her ziyaretçiyi uyarır. Adın sunucuya götürdüğünü ve sunucunun 80 ile 443 portlarının açık olduğunu kontrol edin.", l.until.UTC().Format(time.DateOnly))
	}
	before := ""
	s.changeDomain(s.base, d.Host, func(now string) (string, core.Text) {
		before = now
		return status, why
	})
	if severity != "" && (d.LastError != why.JSON() || before != status) { // once, not every day
		s.notifyCertificate(s.base, d.Host, severity, why)
	}
}
