package proxy

import (
	"html/template"
	"log/slog"
	"net/http"
	"strings"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/lang"
)

// page is what a visitor sees instead of an app. It never tells how the server works inside.
type page struct {
	status int
	title  core.Text
	what   core.Text // what happened
	todo   core.Text // what the visitor can do
	again  bool      // offer to load the page again
	home   bool      // or rather the first page of the site
	form   *passForm // ask for the password
	owners bool      // the owner's own words may take the place of these
	soon   bool      // it is worth asking again in a few seconds
	reload bool      // the page does that by itself
	riddle string    // for the browser to solve, see proveJS
}

func pageUnknown() page {
	return page{status: http.StatusNotFound,
		title: core.T("There is nothing at this address", "Bu adreste bir şey yok"),
		what:  core.T("You reached the server, but no site uses this name.", "Sunucuya ulaştınız ama bu adı kullanan bir site yok."),
		todo:  core.T("Check the address for a typing mistake. If this is your site, add this name to your app in the panel.", "Adreste yazım hatası olup olmadığına bakın. Site sizinse bu adı panelde uygulamanıza ekleyin."),
	}
}

func pageStopped(name string) page {
	return page{status: http.StatusServiceUnavailable, again: true, owners: true,
		title: named(name, "%s is stopped", "%s şu anda durdurulmuş"),
		what:  core.T("This app is not running at the moment. Nothing is wrong with your device or your connection.", "Bu uygulama şu anda çalışmıyor. Cihazınızda ya da bağlantınızda bir sorun yok."),
		todo:  core.T("Please come back later. If this is your app, start it in the panel.", "Lütfen daha sonra tekrar gelin. Uygulama sizinse panelden başlatın."),
	}
}

func pageUnreachable(name string) page {
	return page{status: http.StatusBadGateway, again: true, owners: true,
		title: named(name, "%s is not answering", "%s yanıt vermiyor"),
		what:  core.T("The app may still be starting, or it has a problem. Nothing is wrong with your device or your connection.", "Uygulama henüz açılıyor olabilir ya da bir sorunu vardır. Cihazınızda ya da bağlantınızda bir sorun yok."),
		todo:  core.T("Wait a minute and try again. If this is your app, its log in the panel tells more.", "Bir dakika bekleyip tekrar deneyin. Uygulama sizinse paneldeki günlüğü daha fazlasını söyler."),
	}
}

func pageNeedsTLS() page {
	return page{status: http.StatusServiceUnavailable, again: true,
		title: core.T("The secure connection is not ready", "Güvenli bağlantı hazır değil"),
		what:  core.T("This address only opens over a secure connection (https), and that is not available right now.", "Bu adres yalnızca güvenli bağlantıyla (https) açılır ve bu bağlantı şu anda kullanılamıyor."),
		todo:  core.T("Try again in a few minutes. If this is your server, open the panel on the machine itself to see why.", "Birkaç dakika sonra tekrar deneyin. Sunucu sizinse nedenini görmek için paneli o makinenin kendisinde açın."),
	}
}

func pageStarting() page {
	return page{status: http.StatusServiceUnavailable, again: true,
		title: core.T("This server is starting", "Bu sunucu açılıyor"),
		what:  core.T("It does not know its sites yet. Nothing is wrong with your device or your connection.", "Henüz sitelerini tanımıyor. Cihazınızda ya da bağlantınızda bir sorun yok."),
		todo:  core.T("Wait a moment and try again.", "Biraz bekleyip tekrar deneyin."),
	}
}

func pageBusy() page {
	return page{status: http.StatusServiceUnavailable, again: true,
		title: core.T("Too many visitors at the moment", "Şu anda çok fazla ziyaretçi var"),
		what:  core.T("This server cannot answer more requests at the same time. Nothing is wrong with your device or your connection.", "Bu sunucu aynı anda daha fazla isteğe yanıt veremiyor. Cihazınızda ya da bağlantınızda bir sorun yok."),
		todo:  core.T("Wait a minute and try again.", "Bir dakika bekleyip tekrar deneyin."),
	}
}

func pageIncomplete() page {
	return page{status: http.StatusRequestTimeout,
		title: core.T("Your request did not arrive completely", "İsteğiniz eksik ulaştı"),
		what:  core.T("The connection was interrupted or too slow, so nothing was changed.", "Bağlantı kesildi ya da çok yavaştı, bu yüzden hiçbir şey değiştirilmedi."),
		todo:  core.T("Check your connection, go back and send it again.", "Bağlantınızı kontrol edin, geri dönüp yeniden gönderin."),
	}
}

// named puts an app's name into a title. The name is a person's own words, so it is escaped by the template.
func named(name, enFormat, trFormat string) core.Text {
	if name = strings.TrimSpace(name); name == "" {
		return core.Tf(enFormat, trFormat, core.T("This app", "Bu uygulama"))
	}
	return core.Tf(enFormat, trFormat, name)
}

var pageHTML = template.Must(template.New("page").Parse(`<!doctype html>
<html lang="{{.Lang}}">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<meta name="robots" content="noindex">
{{if .Reload}}<meta http-equiv="refresh" content="2">
{{end}}<meta name="color-scheme" content="light dark">
<title>{{.Title}}</title>
<style>
:root{--bg:#f6f8fa;--card:#fff;--line:#e2e8ee;--text:#17212b;--soft:#566573;--main:#0b6e99;--bad:#b3261e}
@media (prefers-color-scheme:dark){:root{--bg:#10161c;--card:#18212a;--line:#28343f;--text:#e8eef3;--soft:#a3b1bd;--main:#5cc0ea;--bad:#ff9d94}}
*{box-sizing:border-box}
body{margin:0;min-height:100vh;display:grid;place-items:center;padding:24px;background:var(--bg);color:var(--text);font:17px/1.55 system-ui,-apple-system,"Segoe UI",Roboto,sans-serif}
main{width:100%;max-width:30rem;background:var(--card);border:1px solid var(--line);border-radius:16px;padding:32px;overflow-wrap:anywhere}
h1{margin:0 0 12px;font-size:1.45rem;line-height:1.25}
p{margin:0 0 12px;color:var(--soft)}
a{display:inline-block;margin-top:8px;padding:10px 18px;border:1px solid var(--main);border-radius:10px;color:var(--main);font-weight:600;text-decoration:none}
a:focus-visible,input:focus-visible,button:focus-visible{outline:3px solid var(--main);outline-offset:3px}
form{margin-top:20px;display:grid;gap:8px}
label{font-weight:600}
input,button{font:inherit;width:100%;padding:11px 14px;border-radius:10px;border:1px solid var(--soft);background:var(--bg);color:var(--text)}
button{margin-top:8px;border-color:var(--main);background:var(--main);color:var(--card);font-weight:600;cursor:pointer}
.what{white-space:pre-line}
.wrong{margin:0;color:var(--bad);font-weight:600}
</style>
</head>
<body><main><h1>{{.Title}}</h1><p class="what">{{.What}}</p>{{with .Todo}}<p>{{.}}</p>{{end}}{{with .Form}}<form method="post" action="{{.Action}}">{{with $.Wrong}}<p class="wrong" role="alert">{{.}}</p>{{end}}<label for="p">{{$.Label}}</label><input id="p" type="password" name="{{.Field}}" autocomplete="current-password" maxlength="{{.Max}}" required autofocus><button>{{$.Enter}}</button></form>{{end}}{{with .Again}}<a href="{{$.Where}}">{{.}}</a>{{end}}</main>{{with .Riddle}}<script data-q="{{.}}">{{$.Prove}}</script>{{end}}</body>
</html>
`))

// showPage answers people with a small page and programs with one line of text.
func showPage(w http.ResponseWriter, r *http.Request, p page) {
	if a, ok := w.(*answer); ok {
		p = inOwnWords(p, a.notice)
	}
	locale := lang.Accept(r.Header.Values("Accept-Language"))
	h := w.Header()
	h.Set("Cache-Control", "no-store")
	h.Set("Vary", "Accept, Accept-Language")
	h.Set("X-Content-Type-Options", "nosniff")
	if p.again {
		h.Set("Retry-After", "30")
	}
	if p.soon {
		h.Set("Retry-After", "5")
	}
	if !readsPages(r) {
		h.Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(p.status)
		_, _ = w.Write([]byte(oneLine(p.title.In(locale), p.what.In(locale))))
		return
	}
	h.Set("Content-Type", "text/html; charset=utf-8")
	send, script := "'none'", ""
	if p.form != nil {
		send = "'self'"
	}
	if p.riddle != "" {
		script = "script-src '" + proveHash + "'; "
	}
	h.Set("Content-Security-Policy", "default-src 'none'; "+script+"style-src 'unsafe-inline'; base-uri 'none'; frame-ancestors 'none'; form-action "+send)
	w.WriteHeader(p.status)
	again := ""
	if p.again {
		again = core.T("Try again", "Tekrar dene").In(locale)
	}
	show := map[string]any{"Lang": lang.Tag(locale), "Title": p.title.In(locale), "What": p.what.In(locale), "Todo": p.todo.In(locale), "Again": again, "Where": "", "Reload": p.reload, "Riddle": p.riddle, "Prove": template.JS(proveJS)}
	if p.home {
		show["Where"] = "/"
	}
	if p.form != nil {
		show["Form"], show["Wrong"] = p.form, p.form.wrong.In(locale)
		show["Label"], show["Enter"] = core.T("Password", "Parola").In(locale), core.T("Open the site", "Siteyi aç").In(locale)
	}
	err := pageHTML.Execute(w, show)
	if err != nil {
		slog.Debug("page not sent", "err", err)
	}
}
