package cli

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/boracomet/gocker/internal/core"
)

func TestApps(t *testing.T) {
	f := newFake(t)
	signIn(t, f)
	r := gocker(t, "apps")
	r.want(t, 0, "NAME", "Blog", "Running", "#12 a1b2c3d", "https://blog.example.com", "Keeps crashing")
	lines := strings.Split(r.out, "\n")
	if a, b := strings.Index(lines[1], "Running"), strings.Index(lines[2], "Keeps"); width(lines[1][:a]) != width(lines[2][:b]) {
		t.Errorf("the columns do not line up:\n%s", r.out)
	}
	t.Setenv("GOCKER_LANG", "tr_TR.UTF-8")
	gocker(t, "apps").want(t, 0, "DURUM", "Çalışıyor", "Sürekli çöküyor", "Işık Dükkânı (shop)")

	var list appList
	if err := json.Unmarshal([]byte(gocker(t, "apps", "--json").out), &list); err != nil || len(list.Items) != 2 {
		t.Errorf("--json: %v", err)
	}
	f.json("GET /apps", `{"items":[]}`)
	gocker(t, "apps").want(t, 0, "Burada görebileceğiniz bir uygulama yok")
}

func TestMatch(t *testing.T) {
	apps := []appView{
		{App: core.App{ID: "app_1", Slug: "blog", Name: "Blog"}}, {App: core.App{ID: "app_2", Slug: "blog-2", Name: "blog"}},
		{App: core.App{ID: "app_3", Slug: "isik", Name: "IŞIK İstanbul"}}, {App: core.App{ID: "app_4", Slug: "shop", Name: "My Shop"}},
	}
	// A slug that is also the new name of another app: nobody can know which one is meant.
	renamed := []appView{{App: core.App{ID: "app_1", Slug: "blog", Name: "Old blog"}}, {App: core.App{ID: "app_2", Slug: "blog-2", Name: "blog"}}}
	for _, word := range []string{"blog", "Blog"} {
		if a, err := match(renamed, word); err == nil || !strings.Contains(err.Error(), "  app_1   Old blog\n  blog-2  blog") {
			t.Errorf("%s: %s, %v", word, a.ID, err)
		}
	}
	for want, id := range map[string]string{"app_1": "app_1", "old blog": "app_1", "blog-2": "app_2"} {
		if a, err := match(renamed, want); err != nil || a.ID != id {
			t.Errorf("%s: %s, %v", want, a.ID, err)
		}
	}
	for want, id := range map[string]string{"blog": "app_1", "app_2": "app_2", "blog-2": "app_2", "ışık istanbul": "app_3", "my shop": "app_4", "SHOP": "app_4"} {
		if a, err := match(apps, want); err != nil || a.ID != id {
			t.Errorf("%s: %s, %v", want, a.ID, err)
		}
	}
	for want, parts := range map[string][]string{"Blog": {"blog-2", "Several"}, "sho": {"shop", "Did you mean"}, "zzz": {"isik", "blog", "no app called zzz"}, "": {"shop"}} {
		_, err := match(apps, want)
		for _, p := range parts {
			if err == nil || !strings.Contains(err.Error(), p) {
				t.Errorf("%q: %q is missing in %v", want, p, err)
			}
		}
	}
	if _, err := match(nil, "blog"); err == nil {
		t.Error("found an app in an empty list")
	}
}

func TestStartStopRestart(t *testing.T) {
	f := newFake(t)
	signIn(t, f)
	for _, action := range []string{"start", "stop", "restart"} {
		f.json("POST /apps/app_shop/"+action, `{}`)
		gocker(t, action, "ışık dükkânı").want(t, 0, "Işık Dükkânı was "+action)
	}
	f.answer("POST /apps/app_blog/stop", 403, `{"error":{"code":"forbidden","message":{"en":"Your role does not allow this.","tr":"Rolünüz buna izin vermiyor."}}}`)
	gocker(t, "stop", "blog").want(t, 1, "your key may only look")
	f.answer("POST /apps/app_blog/start", 409, `{"error":{"code":"not_deployed","message":{"en":"Deploy it first.","tr":"Önce yayına alın."}}}`)
	gocker(t, "start", "blog").want(t, 1, "Deploy it first.")
	gocker(t, "stop", "nothing").want(t, 1, "no app called nothing", "blog", "shop")
}

func TestOpen(t *testing.T) {
	f := newFake(t)
	signIn(t, f)
	opened := ""
	desk := func(s *session) {
		s.desktop = func() bool { return true }
		s.browse = func(a string) error { opened = a; return nil }
	}
	r := runWith(t, desk, "open", "blog")
	r.want(t, 0, "https://blog.example.com")
	if opened != "https://blog.example.com" {
		t.Errorf("opened %q", opened)
	}
	if r := gocker(t, "open", "blog"); r.out != "https://blog.example.com\n" {
		t.Errorf("without a desktop: %q", r.out)
	}
	gocker(t, "open", "shop").want(t, 1, "has no web address")
	for _, bad := range []string{"file:///etc/passwd", "javascript:alert(1)", "-h", "https://x.example\\u001b]0;x\\u0007"} {
		opened = ""
		f.json("GET /apps", `{"items":[{"id":"app_blog","slug":"blog","name":"Blog","url":"`+bad+`"}]}`)
		if runWith(t, desk, "open", "blog").want(t, 1); opened != "" {
			t.Errorf("opened %q", opened)
		}
	}
}

// Through an SSH tunnel the panel looks like one on this machine, but its apps are not here.
func TestOpenThroughATunnel(t *testing.T) {
	f := newFake(t)
	signIn(t, f)
	port := func(address string) string { return address[strings.LastIndex(address, ":")+1:] }
	open := func(app string) (opened string, r result) {
		f.json("GET /apps", `{"items":[{"id":"app_blog","slug":"blog","name":"Blog","url":"http://blog.localhost:`+app+`"}]}`)
		r = runWith(t, func(s *session) {
			s.desktop = func() bool { return true }
			s.browse = func(a string) error { opened = a; return nil }
		}, "open", "blog")
		r.want(t, 0, "http://blog.localhost:"+app)
		return opened, r
	}
	apps := httptest.NewServer(http.NotFoundHandler())
	if opened, _ := open(port(apps.URL)); opened == "" {
		t.Error("an app on this machine was not opened")
	}
	apps.Close()
	if opened, r := open(port(apps.URL)); opened != "" || !strings.Contains(r.err, "only on the server itself") {
		t.Errorf("opened %q, %s", opened, r.err)
	}
}

func TestStatus(t *testing.T) {
	f := newFake(t)
	signIn(t, f)
	f.json("GET /system", `{"hostname":"web-1","platform":"ubuntu 24.04","cores":4,"memoryTotal":4294967296,"diskTotal":85899345920,"uptimeSeconds":1036800,"now":{"at":1,"cpu":12.4,"memUsed":1288490188,"diskUsed":21474836480}}`)
	f.json("GET /alerts", `{"rules":[{"metric":"disk","firing":true,"value":93.2,"appId":""},{"metric":"cpu","firing":true,"value":null,"appId":"app_blog"},{"metric":"load","firing":false,"value":1},{"metric":"disk","firing":false,"value":10,"appId":"","servers":[{"name":"web-2","firing":true,"value":97},{"name":"web-3","firing":false,"value":5}]},{"metric":"slow","firing":true,"value":2500,"appId":"app_blog"}],"history":[]}`)
	f.json("GET /security", `{"score":82,"checkedAt":1,"items":[{"status":"bad"},{"status":"warn"},{"status":"warn"},{"status":"ok"}]}`)
	gocker(t, "status").want(t, 0, "web-1 · ubuntu 24.04 · 4 cores · up for 12 days", "processor 12%", "1.2 GB / 4.0 GB (30%)", "Running: 1", "Işık Dükkânı: It crashed.",
		"4 open", "web-2: disk use is high (97%)", "Blog: answers are slow (2500 ms)", "disk use is high (93%)", "Blog: processor use is high", "82 of 100 · 1 to fix · 2 better to fix")
	t.Setenv("GOCKER_LANG", "tr_TR.UTF-8")
	gocker(t, "status").want(t, 0, "1,2 GB / 4,0 GB (%30)", "4 açık", "100 üzerinden 82")
	t.Setenv("GOCKER_LANG", "en_US.UTF-8")
	var all map[string]json.RawMessage
	if err := json.Unmarshal([]byte(gocker(t, "status", "--json").out), &all); err != nil || len(all) != 4 {
		t.Errorf("--json: %v, %d parts", err, len(all))
	}

	// What the role may not see is left out; what failed is not hidden.
	for _, p := range []string{"GET /system", "GET /alerts", "GET /security"} {
		f.answer(p, 403, `{"error":{"code":"forbidden","message":{"en":"no","tr":"hayır"}}}`)
	}
	r := gocker(t, "status")
	r.want(t, 0, "Apps")
	for _, p := range []string{"Machine", "Warnings", "Security"} {
		if strings.Contains(r.out, p) {
			t.Errorf("%s is shown to a role that may not see it", p)
		}
	}
	f.answer("GET /security", 500, `{"error":{"code":"internal","message":{"en":"Oops.","tr":"Hata."}}}`)
	gocker(t, "status").want(t, 0, "Security    could not be read")
	gocker(t, "status", "--json").want(t, 1, "Oops.")
}

func TestSecurity(t *testing.T) {
	f := newFake(t)
	signIn(t, f)
	f.json("POST /security/run", `{"score":70,"checkedAt":1700000000000,"items":[
		{"status":"ok","title":{"en":"Fine thing","tr":"İyi şey"}},
		{"status":"unknown","title":{"en":"Firewall","tr":"Güvenlik duvarı"},"why":{"en":"Not readable","tr":"Okunamadı"}},
		{"status":"bad","title":{"en":"Root login","tr":"Root girişi"},"why":{"en":"Anybody can try.","tr":"Herkes deneyebilir."},"fix":{"en":"Turn it off.","tr":"Kapatın."},"commands":[{"label":{"en":"Ubuntu","tr":"Ubuntu"},"command":"sudo a\nsudo b"}]},
		{"status":"ignored","title":{"en":"Old","tr":"Eski"}}]}`)
	r := gocker(t, "security")
	r.want(t, 0, "70 of 100", "Fix this: Root login", "Anybody can try.", "Turn it off.", "      sudo a\n      sudo b\n", "Could not check: Firewall", "Good: 1 · Ignored: 1")
	if strings.Contains(r.out, "Fine thing") || strings.Index(r.out, "Root login") > strings.Index(r.out, "Firewall") {
		t.Errorf("wrong order or too much:\n%s", r.out)
	}
	gocker(t, "security", "--json").want(t, 0, `"score": 70`)

	// The kept result is only for a key that may not ask for a new one.
	f.json("GET /security", `{"score":60,"checkedAt":1700000000000,"items":[]}`)
	f.answer("POST /security/run", 403, `{"error":{"code":"forbidden","message":{"en":"no","tr":"hayır"}}}`)
	gocker(t, "security").want(t, 0, "60 of 100", "10 minutes old")
	f.answer("GET /security", 403, `{"error":{"code":"forbidden","message":{"en":"Not your role.","tr":"hayır"}}}`)
	gocker(t, "security").want(t, 1, "Not your role.")
}

func TestUntrustedNames(t *testing.T) {
	f := newFake(t)
	signIn(t, f)
	f.json("GET /apps", `{"items":[{"id":"app_1","slug":"evil","name":"a\u001b]0;pwned\u0007b\nfake  line\u202e\u009b2J","state":"running\u001b[2J","url":"https://x.example"}]}`)
	for _, args := range [][]string{{"apps"}, {"status"}, {"stop", "none"}, {"apps", "--json"}} {
		if r := gocker(t, args...); strings.ContainsFunc(r.out+r.err, unsafeRune) || args[0] == "apps" && len(args) == 1 && strings.Count(r.out, "\n") != 2 {
			t.Errorf("%v: %q", args, r.out+r.err)
		}
	}
}
