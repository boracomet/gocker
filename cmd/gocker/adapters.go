package main

import (
	"github.com/boracomet/gocker/internal/deploy"
	"github.com/boracomet/gocker/internal/proxy"
)

// proxyInfo tells the deploy engine where the proxy listens, so neither package has to know the other.
type proxyInfo struct{ *proxy.Proxy }

func (p proxyInfo) Status() deploy.ProxyStatus {
	st, certs := p.Proxy.Status(), p.Certificates()
	out := deploy.ProxyStatus{HTTP: st.HTTP.Addr, HTTPS: st.HTTPS.Addr, HTTPProblem: st.HTTP.Problem, HTTPSProblem: st.HTTPS.Problem, Certificates: make([]deploy.Certificate, len(certs))}
	for i, c := range certs {
		out.Certificates[i] = deploy.Certificate{Host: c.Host, ExpiresAt: c.ExpiresAt, Error: c.Error, Own: c.Own, NextTry: c.NextTry}
	}
	return out
}
