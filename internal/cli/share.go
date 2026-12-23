package cli

import (
	"context"
	"net/http"
	"time"

	"github.com/boracomet/gocker/internal/core"
)

const shareLimit = 80 * time.Minute // fetching the program on a slow line, then the panel's own limits

// fromIP gives an app a name that holds the machine's IP address, and prints it.
func (s *session) fromIP(ctx context.Context, app appView) error {
	var made struct {
		URL string `json:"url"`
	}
	if _, err := s.panel.call(ctx, http.MethodPost, appPath(app)+"/domains/ip", map[string]string{"address": ""}, &made); err != nil {
		return err
	}
	u, err := webAddress(made.URL)
	if err != nil {
		return err
	}
	s.put(s.out, "", u.String())
	s.note(core.T("This address stays. It needs ports 80 and 443 open to the internet; https follows by itself. Remove it in the panel under Addresses.",
		"Bu adres kalıcıdır. 80 ve 443 portlarının internete açık olması gerekir; https kendiliğinden gelir. Panelde Adresler bölümünden kaldırılır."))
	return nil
}

// temporary asks for a temporary address and prints it as soon as it works.
func (s *session) temporary(ctx context.Context, in input) error {
	if in.has("stop") && in.has("sslip") {
		return misused("Use --stop or --sslip, not both. A name from sslip.io is removed in the panel.", "--stop ya da --sslip kullanın, ikisini birden değil. sslip.io adı panelden kaldırılır.")
	}
	app, err := s.findApp(ctx, in.words[0])
	if err != nil {
		return err
	}
	if in.has("sslip") {
		return s.fromIP(ctx, app)
	}
	path := appPath(app) + "/share"
	if in.has("stop") {
		if _, err := s.panel.call(ctx, http.MethodDelete, path, nil, nil); err != nil {
			return err
		}
		s.good(core.Tf("The temporary address of %s is closed.", "%s uygulamasının geçici adresi kapatıldı.", word(app.Name)))
		return nil
	}
	var now struct {
		Share *shareState `json:"share"`
	}
	if _, err := s.panel.call(ctx, http.MethodPost, path, nil, &now); err != nil {
		return err
	}
	told := ""
	for end := time.Now().Add(shareLimit); ; {
		st := now.Share
		if st == nil {
			return problem("share_closed", "Somebody closed the temporary address.", "Geçici adres biri tarafından kapatıldı.")
		}
		switch {
		case st.Status == "open":
			u, err := webAddress(st.URL)
			if err != nil {
				return err
			}
			s.put(s.out, "", u.String())
			s.note(core.Tf("Everybody who knows this address can open the app. Close it with: gocker share %s --stop", "Bu adresi bilen herkes uygulamayı açabilir. Kapatmak için: gocker share %s --stop", word(app.Slug)))
			return nil
		case st.Status == "failed":
			return &core.Error{Code: "share_failed", Message: st.Problem}
		case time.Now().After(end):
			return problem("share_slow", "The address still does not work. The panel shows how it goes on.", "Adres hâlâ çalışmıyor. Nasıl ilerlediğini panelde görebilirsiniz.")
		case st.Status != told:
			told = st.Status
			if told == "preparing" {
				s.note(core.T("Fetching Cloudflare’s program. This happens only the first time.", "Cloudflare’in programı alınıyor. Bu yalnızca ilk seferde olur."))
			} else {
				s.note(core.T("Waiting until Cloudflare switches the address on. That can take seconds, at busy times 20 minutes or more. It goes on by itself, also when you leave.", "Cloudflare’in adresi açması bekleniyor. Bu birkaç saniye, yoğun zamanlarda 20 dakika ya da daha uzun sürebilir. Siz ayrılsanız da kendiliğinden devam eder."))
			}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(s.every):
		}
		var view struct {
			Item appView `json:"item"`
		}
		if _, err := s.panel.get(ctx, appPath(app), &view); err != nil {
			return err
		}
		now.Share = view.Item.Share
	}
}
