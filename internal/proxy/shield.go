package proxy

import (
	"crypto/sha256"
	"encoding/base64"
	"net/http"
	"net/netip"

	"github.com/boracomet/gocker/internal/core"
)

// Shield keeps attackers away from the apps. Admit is asked before a request goes to an app and Seen is told how it
// ended; both are called for every request, by many at once, and must be quick.
type Shield interface {
	Admit(Caller) Stop
	Seen(c Caller, status int)
	// Knock tells whether somebody may use a port that is open for an app. There is no Request.
	Knock(Caller) bool
	// Riddle is what the browser of a visitor has to work on when Admit said Prove.
	Riddle(Caller) string
}

// Caller is who asks for something.
type Caller struct {
	Addr    netip.Addr // where he comes from
	Home    netip.Addr // what counts as one visitor; not valid for this machine and web servers in front of it
	AppID   string     // "" when no app has this name
	Request *http.Request

	// Only known when the request is over, for Seen:
	Door  bool // the answer came from Gocker at the door of the app, for example the question for its password
	Wrong bool // a password was given there that is not right, or that nobody looked at after too many of them
}

// Stop is why somebody does not get through.
type Stop int

const (
	Pass    Stop = iota
	Banned       // his address was shut out
	Abroad       // the app is closed for his country
	TooFast      // more requests than any person makes
	Prove        // the app may be under attack: his browser has to show that it is one
)

// HumanCookie is what a browser that solved the riddle comes back with.
const HumanCookie = "gocker_human"

func (p *Proxy) caller(r *http.Request, app string) Caller {
	v := p.visitor(r)
	return Caller{Addr: v.addr.WithZone(""), Home: p.home(v.addr), AppID: app, Request: r}
}

// held shows a page instead of the app when the visitor may not get through.
func (p *Proxy) held(w http.ResponseWriter, c Caller) bool {
	var page page
	switch p.o.Shield.Admit(c) {
	case Pass:
		return false
	case Banned:
		page = pageBanned()
	case Abroad:
		page = pageAbroad()
	case TooFast:
		page = pageFlood()
	default:
		page = pageProve()
		page.riddle = p.o.Shield.Riddle(c)
	}
	showPage(w, c.Request, page)
	return true
}

func pageBanned() page {
	return page{status: http.StatusForbidden,
		title: core.T("Your address is blocked for a while", "Adresiniz bir süreliğine engellendi"),
		what:  core.T("Requests that look like an attack came from your internet connection. Another device in your network may be the cause.", "İnternet bağlantınızdan saldırıya benzeyen istekler geldi. Nedeni ağınızdaki başka bir cihaz olabilir."),
		todo:  core.T("Try again later or over another connection. If this is your site, unblock the address in the panel under Firewall.", "Daha sonra ya da başka bir bağlantıyla tekrar deneyin. Site sizinse engeli panelde Güvenlik duvarı bölümünden kaldırın."),
	}
}

func pageAbroad() page {
	return page{status: http.StatusForbidden,
		title: core.T("This site is not available in your country", "Bu site ülkenizde açılmıyor"),
		what:  core.T("Its owner chose the countries it can be opened from.", "Hangi ülkelerden açılacağını sitenin sahibi seçti."),
		todo:  core.T("If you use a VPN, turn it off and try again.", "VPN kullanıyorsanız kapatıp tekrar deneyin."),
	}
}

func pageFlood() page {
	return page{status: http.StatusTooManyRequests, again: true,
		title: core.T("Too many requests from your address", "Adresinizden çok fazla istek geldi"),
		what:  core.T("Your connection asked for more pages than the server allows in a short time.", "Bağlantınız kısa sürede sunucunun izin verdiğinden fazla sayfa istedi."),
		todo:  core.T("Wait a minute and try again.", "Bir dakika bekleyip tekrar deneyin."),
	}
}

func pageProve() page {
	return page{status: http.StatusServiceUnavailable,
		title: core.T("One moment, your browser is being checked", "Bir saniye, tarayıcınız denetleniyor"),
		what:  core.T("This site gets unusually many requests. The page opens by itself.", "Bu siteye alışılmadık sayıda istek geliyor. Sayfa kendiliğinden açılacak."),
		todo:  core.T("If nothing happens, allow JavaScript and cookies for this site and load the page again.", "Bir şey olmazsa bu site için JavaScript ve çerezlere izin verip sayfayı yeniden yükleyin."),
	}
}

// proveHash allows that one script and no other.
var proveHash = func() string {
	h := sha256.Sum256([]byte(proveJS))
	return "sha256-" + base64.StdEncoding.EncodeToString(h[:])
}()

// proveJS looks for a number that ends the riddle's checksum in 16 zero bits: a moment for one browser, but work for a
// program that opens thousands of pages. Solved in shield.go of the package shield, which must count the same way.
const proveJS = `(function(){var q=document.currentScript.dataset.q,n=0,h,i,s;for(;;n++){s=q+"."+n;h=2166136261;for(i=0;i<s.length;i++)h=Math.imul(h^s.charCodeAt(i),16777619);h^=h>>>15;h=Math.imul(h,2246822519);h^=h>>>13;if(!(h&65535))break}document.cookie="` + HumanCookie + `="+s+";path=/;max-age=7200;samesite=lax";if(document.cookie.indexOf("` + HumanCookie + `=")>=0)location.reload()})()`
