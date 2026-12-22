package tunnel

import (
	"log/slog"
	"net/http"
	"net/netip"
	"slices"

	"github.com/boracomet/gocker/internal/core"
)

// Listened is told how opening an address of ExtraListen went. The tunnel's address does not exist while the
// tunnel is off, so that is no problem; every other reason is, and the owner hears about it.
func (s *Service) Listened(addr string, err error) {
	s.listenMu.Lock()
	defer s.listenMu.Unlock()
	before := s.listenErr[addr]
	if err == nil || addrMissing(err) {
		delete(s.listenErr, addr)
		return
	}
	s.listenErr[addr] = err
	if before == nil || before.Error() != err.Error() { // it is tried again every few seconds
		slog.Error("the panel cannot listen on one of its private addresses", "addr", addr, "err", err)
	}
}

// strangerAt returns an address of the panel that another program on this machine holds, or "".
func (s *Service) strangerAt() string {
	wanted := s.ExtraListen()
	s.listenMu.Lock()
	defer s.listenMu.Unlock()
	for _, addr := range wanted {
		if err := s.listenErr[addr]; err != nil && portBusy(err) {
			return addr
		}
	}
	return ""
}

func strangerText(addr string) core.Text {
	return core.Tf(
		"Another program on this machine already answers at http://%[1]s, so the panel cannot. Do not sign in at that address: the page there is not Gocker. Stop that program; Gocker takes the address by itself a few seconds later.",
		"Bu makinedeki başka bir program http://%[1]s adresinde zaten yanıt veriyor, bu yüzden panel orada açılamıyor. O adreste giriş yapmayın: oradaki sayfa Gocker değil. O programı durdurun; Gocker birkaç saniye sonra adresi kendiliğinden alır.", addr)
}

// accessProblem is what the owner should know about who can open the panel, or an empty text.
func (s *Service) accessProblem(r *http.Request, ip netip.Addr) core.Text {
	if s.policy.Load().accessDamaged {
		return core.T("The saved choice of who can open the panel could not be read. To be safe, only this machine can open it now. Choose again and save.",
			"Paneli kimin açabileceğine dair kayıtlı seçim okunamadı. Güvenlik için paneli şu anda yalnızca bu makine açabilir. Yeniden seçip kaydedin.")
	}
	if addr := s.strangerAt(); addr != "" {
		return strangerText(addr)
	}
	if ip.IsLoopback() && s.Mode() != modePublic && forwarded(r) {
		return core.T("You reached this page through another web server or tunnel program on this machine. Gocker sees all its visitors as this machine, so everybody that program lets in can open the sign-in page.",
			"Bu sayfaya bu makinedeki başka bir web sunucusu ya da tünel programı üzerinden ulaştınız. Gocker onun tüm ziyaretçilerini bu makine olarak görür; bu yüzden o programın içeri aldığı herkes giriş sayfasını açabilir.")
	}
	return core.Text{}
}

// forwarded reports whether a program in between says that it passes on somebody else's request.
func forwarded(r *http.Request) bool {
	return slices.ContainsFunc([]string{"X-Forwarded-For", "Forwarded", "X-Real-Ip", "Cf-Connecting-Ip"}, func(h string) bool { return r.Header.Get(h) != "" })
}
