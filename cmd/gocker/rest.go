package main

import (
	"context"
	"errors"
	"fmt"
	"html/template"
	"log/slog"
	"net/http"
	"time"

	"github.com/boracomet/gocker/internal/backup"
	"github.com/boracomet/gocker/internal/config"
	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/lang"
	"github.com/boracomet/gocker/internal/listen"
)

var restPage = template.Must(template.New("").Parse(`<!DOCTYPE html>
<html lang="{{.Lang}}"><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><title>Gocker</title>
<style>:root{color-scheme:light dark}body{font:16px/1.6 system-ui,sans-serif;max-width:34rem;margin:15vh auto;padding:0 1.25rem}h1{font-size:1.5rem;line-height:1.3}code{font:.95em ui-monospace,monospace;overflow-wrap:anywhere}p.s{opacity:.75}</style>
<h1>{{.Title}}</h1><p>{{.Text}}</p><p class="s">{{.Back}} <code>gocker wake</code></p></html>`))

// rest answers for a panel that lives on another computer now, until somebody wakes it or stops Gocker. It looks after
// nothing: no app, no server, no schedule.
func rest(ctx context.Context, cfg config.Config, since time.Time) error {
	l, err := listen.TCP(cfg.PanelAddr)
	if err != nil {
		return fmt.Errorf("the panel cannot listen on %s: %w", cfg.PanelAddr, err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { _, _ = fmt.Fprint(w, "ok") })
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		in := lang.Accept(r.Header.Values("Accept-Language"))
		h := w.Header()
		h.Set("Content-Type", "text/html; charset=utf-8")
		h.Set("Cache-Control", "no-store")
		h.Set("Vary", "Accept-Language")
		h.Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'")
		w.WriteHeader(http.StatusServiceUnavailable)
		_ = restPage.Execute(w, map[string]string{
			"Lang":  in,
			"Title": core.T("This panel moved to another computer", "Bu panel başka bir bilgisayara taşındı").In(in),
			"Text": core.Tf("It rests here since %s and looks after nothing any more. Open the panel on the new computer.",
				"%s tarihinden beri burada dinleniyor ve artık hiçbir şeye bakmıyor. Paneli yeni bilgisayarda açın.", since.Format("2006-01-02 15:04")).In(in),
			"Back": core.T("Did the move not work out? Then this command brings the panel and its apps back here:",
				"Taşıma olmadı mı? Bu komut paneli ve uygulamalarını burada geri getirir:").In(in),
		})
	})
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second, IdleTimeout: time.Minute, MaxHeaderBytes: 16 << 10}
	failed := make(chan error, 1)
	go func() { failed <- srv.Serve(l) }()
	slog.Info("this panel moved to another computer and rests; gocker wake brings it back", "panel", "http://"+cfg.PanelAddr, "data", cfg.DataDir)
	defer srv.Close()
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case err := <-failed:
			return err
		case <-tick.C:
			if _, still := backup.Resting(cfg.DataDir); !still {
				return nil
			}
		}
	}
}

// wake ends the rest of a panel. The program that serves it notices by itself.
func wake(ctx context.Context, cfg config.Config) error {
	cfg, err := existing(cfg)
	if err != nil {
		return err
	}
	if _, yes := backup.Resting(cfg.DataDir); !yes {
		return errors.New(say("this panel does not rest, so there is nothing to wake", "bu panel dinlenmiyor, uyandıracak bir şey yok"))
	}
	st, err := openStore(cfg)
	if err != nil {
		return err
	}
	defer st.Close()
	if _, err := backup.Wake(ctx, cfg.DataDir, st); err != nil {
		return err
	}
	fmt.Println(say("The panel goes on here, and the apps of this computer start again. The servers belong to this panel again: stop Gocker on the other computer.",
		"Panel burada devam ediyor ve bu bilgisayardaki uygulamalar yeniden başlıyor. Sunucular yeniden bu panele ait: diğer bilgisayardaki Gocker'ı durdurun."))
	return nil
}

// takeMove prepares a file that another panel made for its move. The next start of Gocker puts it in place.
func takeMove(cfg config.Config, file, passphrase string) (yes bool, err error) {
	release, err := backup.Lock(cfg.DataDir)
	if err != nil {
		return false, err
	}
	defer release()
	if yes, err = backup.Unpack(context.Background(), file, passphrase, cfg.DataDir); yes && err == nil {
		fmt.Println(say("Everything was checked. Start Gocker now: it takes over the panel, its apps and their data. Sign in with your old account.",
			"Her şey kontrol edildi. Şimdi Gocker'ı başlatın: paneli, uygulamalarını ve verilerini devralır. Eski hesabınızla giriş yapın."))
	}
	return yes, err
}
