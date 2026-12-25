package deploy

import (
	"context"
	"errors"
	"net"
	"net/http"
	"os"
	"time"

	"github.com/boracomet/gocker/internal/core"
)

// probeClient asks a new version whether it works. It never uses a proxy and never follows a redirect elsewhere.
var probeClient = &http.Client{
	Transport:     &http.Transport{DisableKeepAlives: true, Proxy: nil},
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

// startTime is how long a new version may take to answer. Some ready-made apps prepare a lot at their first start.
func (s *Service) startTime(app core.App) time.Duration {
	if app.TemplateID != "" && s.o.Template != nil {
		if t, ok := s.o.Template(app.TemplateID); ok {
			return max(s.tm.health, t.StartTime)
		}
	}
	return s.tm.health
}

// waitHealthy waits until a new instance works. It returns early when the instance has ended.
func (s *Service) waitHealthy(ctx context.Context, drv core.Driver, app core.App, host string, inst core.Instance) (core.Instance, error) {
	return s.waitLonger(ctx, drv, app, host, inst, nil)
}

// waitLonger does the same, but gives one that runs and does not answer yet more time, and says so: it may be preparing
// its data, and ending it in the middle of that could leave them half made.
func (s *Service) waitLonger(ctx context.Context, drv core.Driver, app core.App, host string, inst core.Instance, say func(core.Text)) (core.Instance, error) {
	limit := s.startTime(app)
	trouble := max(s.tm.sortOut, limit)
	tick := time.NewTicker(s.tm.healthTick)
	defer tick.Stop()
	begin := time.Now()
	settled := begin
	restarts := inst.Restarts
	patient := app.Driver == core.DriverCompose // its parts may fail a few times until the ones they need are there
	for {
		var last error
		// A driver that does not answer for a moment is no reason to give up: only a clear answer counts.
		if now, err := s.find(ctx, drv, inst.ID); err == nil {
			if now == nil {
				return inst, diedError(-1)
			}
			if restarts < 0 { // it was not known before
				restarts = now.Restarts
			}
			if !now.Running || now.Restarts > restarts {
				last = diedError(now.ExitCode)
				if !patient || time.Since(begin) > trouble {
					return inst, last
				}
				restarts, settled = now.Restarts, time.Now()
			}
			if now.Addr != "" {
				inst.Addr = now.Addr
			}
			inst.Ports = now.Ports
		}
		switch {
		case last != nil:
		case app.Port > 0:
			last = probe(ctx, app, host, inst.Addr)
		case time.Since(settled) < s.tm.settle:
			last = errSettling
		}
		if last == nil {
			return inst, nil
		}
		if waited := time.Since(begin); waited >= limit {
			if say == nil || !notYet(last) || waited >= s.tm.slow {
				return inst, waitedFor(waited, last)
			}
			say(stillWaiting(app, s.tm.slow))
			limit = s.tm.slow
			tick.Reset(4 * s.tm.healthTick)
		}
		select {
		case <-ctx.Done():
			return inst, context.Cause(ctx)
		case <-tick.C:
		}
	}
}

func stillWaiting(app core.App, most time.Duration) core.Text {
	text := core.Tf("The app runs but does not answer yet. Some apps prepare a lot when they start, so Gocker goes on waiting, up to %d minutes in all.",
		"Uygulama çalışıyor ama henüz yanıt vermiyor. Bazı uygulamalar açılırken uzun süre hazırlanır, bu yüzden Gocker toplam %d dakikaya kadar bekler.", int(most.Minutes()))
	if app.Driver == core.DriverProcess {
		return text
	}
	return join(text, core.Tf("If it does not listen on port %d, cancel this and correct the port in its settings.",
		"%d numaralı portu dinlemiyorsa bunu iptal edip ayarlardan portu düzeltin.", app.Port))
}

var errStillStarting = errors.New("deploy: it says that it is not ready")

// notYet tells whether an app that runs may only need more time.
func notYet(err error) bool { return isCode(err, "no_answer") || errors.Is(err, errStillStarting) }

// waitedFor adds to the reason how long the app had.
func waitedFor(d time.Duration, err error) error {
	var e *core.Error
	if d < time.Second || !errors.As(err, &e) {
		return err
	}
	with := *e
	with.Message = join(core.Tf("Gocker waited %d seconds.", "Gocker %d saniye bekledi.", int(d.Seconds())), e.Message)
	if d >= 2*time.Minute {
		with.Message = join(core.Tf("Gocker waited %d minutes.", "Gocker %d dakika bekledi.", int(d.Minutes())), e.Message)
	}
	return &with
}

var errSettling = core.Unavailable("not_ready", core.T("The app did not stay up.", "Uygulama ayakta kalamadı."))

// probe asks once. nil means the app works.
func probe(ctx context.Context, app core.App, host, addr string) error {
	if addr == "" {
		return noPortError(app)
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if !app.Web {
		if !portOpen(ctx, addr) {
			return noPortError(app)
		}
		return nil
	}
	path := app.HealthPath
	if path == "" {
		path = "/"
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+addr+path, nil)
	if err != nil {
		return err
	}
	req.Host = host
	req.Header.Set("User-Agent", "Gocker health check")
	res, err := probeClient.Do(req)
	if err != nil {
		if portOpen(ctx, addr) {
			return core.Unavailable("no_http", core.Tf(
				"Something listens on port %d, but it does not answer like a web page. If this app has no web page, turn that off in its settings.",
				"%d numaralı portu dinleyen bir şey var ama bir web sayfası gibi yanıt vermiyor. Bu uygulamanın web sayfası yoksa ayarlarından bunu kapatın.", app.Port)).With(err)
		}
		return noPortError(app).With(err)
	}
	_ = res.Body.Close()
	var why error
	if res.StatusCode >= 502 && res.StatusCode <= 504 {
		why = errStillStarting
	}
	if app.HealthPath == "" {
		if res.StatusCode < 500 {
			return nil
		}
		return core.Unavailable("answers_error", core.Tf(
			"The app started but answers with an error (%d). Often a variable is missing or it cannot reach its database.",
			"Uygulama başladı ama hata ile yanıt veriyor (%d). Çoğu zaman bir değişken eksiktir ya da veritabanına ulaşamıyordur.", res.StatusCode)).With(why)
	}
	if res.StatusCode >= 200 && res.StatusCode < 400 {
		return nil
	}
	return core.Unavailable("health_error", core.Tf(
		"The health check address %s answered with %d instead of OK. Check the address in the app's settings.",
		"Sağlık kontrolü adresi %s, “tamam” yerine %d yanıtı verdi. Adresi uygulamanın ayarlarından kontrol edin.", app.HealthPath, res.StatusCode)).With(why)
}

// portOpen reports whether an app is behind addr. Docker's own port forwarder accepts a connection
// even when nothing listens inside the container, and then closes it at once: that does not count.
func portOpen(ctx context.Context, addr string) bool {
	var d net.Dialer
	conn, err := d.DialContext(ctx, "tcp", addr)
	if err != nil {
		return false
	}
	defer conn.Close()
	_ = conn.SetReadDeadline(time.Now().Add(300 * time.Millisecond))
	n, err := conn.Read(make([]byte, 1))
	return n > 0 || errors.Is(err, os.ErrDeadlineExceeded)
}

func noPortError(app core.App) *core.Error {
	if app.Driver == core.DriverProcess {
		return core.Unavailable("no_answer", core.T(
			"Nothing answered on the port Gocker chose for this app. An app that runs directly on the machine must listen on 127.0.0.1 and on the port in the PORT variable, for example process.env.PORT. A missing variable can also keep an app from starting.",
			"Gocker'ın bu uygulama için seçtiği portta yanıt veren olmadı. Doğrudan makinede çalışan bir uygulama 127.0.0.1 adresini ve PORT değişkenindeki portu dinlemelidir, örneğin process.env.PORT. Eksik bir değişken de uygulamanın açılmasını engelleyebilir."))
	}
	return core.Unavailable("no_answer", core.Tf(
		"Nothing answered on port %d. Usually the app listens on another port, or only on localhost: make it listen on 0.0.0.0 and check the port in its settings. A missing variable can also keep an app from starting.",
		"%d numaralı portta yanıt veren olmadı. Genellikle uygulama başka bir portu ya da yalnızca localhost adresini dinliyordur: 0.0.0.0 adresini dinlemesini sağlayın ve ayarlardaki portu kontrol edin. Eksik bir değişken de uygulamanın açılmasını engelleyebilir.", app.Port))
}

func diedError(exitCode int) error {
	return core.Unavailable("app_ended", join(core.T("The app stopped right after it was started.", "Uygulama başlatıldıktan hemen sonra kapandı."), endText(exitCode)))
}

// endText guesses in plain words why an app ended.
func endText(exitCode int) core.Text {
	switch exitCode {
	case -1:
		return core.T("Its last lines in the log may say why. Often a variable is missing.",
			"Nedenini günlükteki son satırları söyleyebilir. Çoğu zaman bir değişken eksiktir.")
	case 0:
		return core.T("It ended without an error, so the start command probably finishes instead of staying open like a server does.",
			"Hata vermeden bitti; büyük olasılıkla başlatma komutu bir sunucu gibi açık kalmak yerine işini bitirip çıkıyor.")
	case 126, 127:
		return core.T("The start command was not found. Check it in the app's settings.",
			"Başlatma komutu bulunamadı. Uygulamanın ayarlarından kontrol edin.")
	case 137:
		return core.T("The system ended it, usually because it needed more memory than it may use. Raise the memory limit in its settings.",
			"Sistem onu kapattı; genellikle izin verilenden çok bellek istediği içindir. Ayarlarından bellek sınırını yükseltin.")
	}
	return core.Tf("It ended with error code %d. The last lines of its log usually say why; often a variable is missing.",
		"%d hata koduyla kapandı. Nedenini genellikle günlüğünün son satırları söyler; çoğu zaman bir değişken eksiktir.", exitCode)
}

func crashText(exitCode int) core.Text {
	return join(core.T("The app keeps stopping by itself. We keep starting it again, less and less often.",
		"Uygulama kendiliğinden kapanıp duruyor. Onu giderek daha seyrek aralıklarla yeniden başlatmaya devam ediyoruz."), endText(exitCode))
}
