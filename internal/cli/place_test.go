package cli

import (
	"net/http"
	"strings"
	"testing"
)

func TestCreateElsewhere(t *testing.T) {
	f := newFake(t)
	signIn(t, f)
	newApp(f)
	dir := project(t)
	f.json("POST /uploads", arrived+`{"dockerfile":true,"port":80}}`)
	gocker(t, "create", "Site", dir, "--on", "berlin").want(t, 1) // GET /places is not there
	f.json("GET /places", `{"items":[]}`)
	gocker(t, "create", "Site", dir, "--on", "berlin").want(t, 1, "knows no other machine")
	f.json("GET /places", `{"items":[{"id":"srv_1","name":"Berlin","ready":true},{"id":"srv_2","name":"Old","ready":false},{"id":"srv_3","name":"Twin","ready":true},{"id":"srv_4","name":"twin","ready":true}]}`)
	gocker(t, "create", "Site", dir, "--on", "Paris").want(t, 1, "no server called Paris", "Berlin")
	gocker(t, "create", "Site", dir, "--on", "Twin").want(t, 1, "Several servers", "srv_4")
	gocker(t, "create", "Site", dir, "--on", "old").want(t, 1, "not ready")
	gocker(t, "create", "Site", dir, "--on", "berlin", "--no-container").want(t, 2)
	if all := strings.Join(f.requests(), " "); strings.Contains(all, "/uploads") {
		t.Error("sent for nothing")
	}
	f.json("GET /drivers", `{"items":[{"name":"docker","available":false}]}`) // of the panel's machine, which does not matter
	gocker(t, "create", "Site", dir, "--on", "berlin", "--memory", "512", "--cpu", "0,5", "--storage", "/data, /var/My Files,/x/data").want(t, 0, "Created Site")
	want := `{"buildMethod":"dockerfile","cpuMilli":500,"dockerfile":"Dockerfile","driver":"docker","memoryMb":512,"name":"Site","port":80,"serverId":"srv_1","source":"upload","uploadId":"code_1","volumes":[{"name":"data","path":"/data"},{"name":"my-files","path":"/var/My Files"},{"name":"data-2","path":"/x/data"}],"web":true}`
	if got := f.body("POST /apps"); got != want {
		t.Errorf("got %s", got)
	}
	for _, args := range []string{"--memory x", "--cpu 0", "--cpu NaN", "--storage data", "--storage /", "--template postgres --port 1", "--template postgres --storage /data", "--cpu 0.01"} {
		gocker(t, append([]string{"create", "Site"}, strings.Fields(args)...)...).want(t, 2)
	}
}

func TestCreateComposeWithLimits(t *testing.T) {
	f := newFake(t)
	signIn(t, f)
	newApp(f)
	f.json("POST /uploads", arrived+`{"compose":{"file":"compose.yaml","service":"web","port":80,"services":[{"name":"web"},{"name":"db"}]}}}`)
	gocker(t, "create", "Site", project(t), "--memory", "512").want(t, 1, "compose.yaml", "Leave out --memory")
	if strings.Contains(strings.Join(f.requests(), " "), "POST /apps") {
		t.Error("the app was made without the limit")
	}
}

func TestCreateFromTemplate(t *testing.T) {
	f := newFake(t)
	signIn(t, f)
	newApp(f)
	gocker(t, "create", "Site", "--template", "postgres").want(t, 0, "Created Site", "is live")
	if got := f.body("POST /apps"); got != `{"name":"Site","source":"template","templateId":"postgres"}` {
		t.Error(got)
	}
	if strings.Contains(strings.Join(f.requests(), " "), "/uploads") {
		t.Error("the folder was sent")
	}
}

func TestLogsOfAPart(t *testing.T) {
	f := newFake(t)
	signIn(t, f)
	f.json("GET /apps", `{"items":[{"id":"app_1","slug":"shop","name":"Shop","driver":"compose","currentDeploymentId":"d"},
		{"id":"app_2","slug":"api","name":"Api","driver":"docker","copies":3,"currentDeploymentId":"d","machines":[{"serverId":"","name":{"en":"This machine","tr":"Bu makine"}},{"serverId":"srv_1","name":{"en":"Berlin","tr":"Berlin"}}]},
		{"id":"app_3","slug":"one","name":"One","driver":"docker","copies":1,"currentDeploymentId":"d"}]}`)
	f.json("GET /apps/app_1/services", `{"items":[{"service":"web"},{"service":"worker"}]}`)
	for _, c := range []struct{ args, asks, says string }{
		{"shop", "app_1/logs?tail=300", "--service NAME"},
		{"shop --service worker", "app_1/logs?service=worker&tail=300", ""},
		{"shop --service cron", "", "no service called cron"},
		{"api", "app_2/logs?tail=300", "copy 1 of 3"},
		{"api --copy 3 --on berlin", "app_2/logs?copy=3&server=srv_1&tail=300", "copy 3 of 3"},
		{"api --on", "", "value after"},
		{"api --on paris", "", "does not run on paris"},
		{"api --copy 4", "", "last one is number 3"},
		{"api --copy 0", "", "from 1"},
		{"api --service web", "", "has no services"},
		{"api --trial", "app_2/logs?version=trial&tail=300", ""},
		{"api --trial --copy 2", "", "goes without"},
		{"one --copy 2", "", "last one is number 1"},
		{"one --on berlin", "", "one machine only"},
	} {
		for _, id := range []string{"app_1", "app_2", "app_3"} {
			f.answer("GET /apps/"+id+"/logs", 409, `{"error":{"code":"x","message":{"en":"Enough.","tr":"x"}}}`)
		}
		before := len(f.requests())
		r := gocker(t, append([]string{"logs"}, strings.Fields(c.args)...)...)
		if !strings.Contains(r.err, c.says) {
			t.Errorf("%s: %s", c.args, r.err)
		}
		asked := strings.Join(f.requests()[before:], "\n")
		if c.asks == "" && strings.Contains(asked, "/logs") || !strings.Contains(asked, c.asks) {
			t.Errorf("%s: asked\n%s", c.args, asked)
		}
	}
}

func TestTrial(t *testing.T) {
	f := newFake(t)
	signIn(t, f)
	deploying(f)
	gocker(t, "trial", "blog").want(t, 1, "gocker deploy blog --trial")
	gocker(t, "deploy", "blog", "--trial", "--no-wait").want(t, 0)
	if got := f.body("POST /apps/app_blog/deploy"); got != `{"commitSha":"","trial":true}` {
		t.Error(got)
	}
	f.json("GET /apps", `{"items":[{"id":"app_blog","slug":"blog","name":"Blog","url":"https://blog.example.com","trial":{"version":{"id":"d9","number":9},"percent":0,"key":"abc"}}]}`)
	gocker(t, "trial", "blog").want(t, 0, "Version 9 of Blog is on trial", "Only people with its link", "https://blog.example.com/?gocker-try=abc")
	f.json("PATCH /apps/app_blog/trial", `{"trial":{"version":{"id":"d9","number":9},"percent":10,"key":""}}`)
	gocker(t, "trial", "blog", "--percent", "10").want(t, 0, "Visitors who get it: 10%")
	if got := f.body("PATCH /apps/app_blog/trial"); got != `{"percent":10}` {
		t.Error(got)
	}
	f.json("POST /apps/app_blog/trial/open", `{}`)
	f.json("DELETE /apps/app_blog/trial", `{}`)
	gocker(t, "trial", "blog", "--open").want(t, 0, "Everybody gets version 9 of Blog")
	gocker(t, "trial", "blog", "--end").want(t, 0, "trial of version 9 is over")
	gocker(t, "trial", "blog", "--end", "--open").want(t, 2)
	gocker(t, "trial", "blog", "--percent", "101").want(t, 2)
}

func TestDomain(t *testing.T) {
	f := newFake(t)
	signIn(t, f)
	f.json("GET /apps/app_blog/domains", `{"items":[]}`)
	gocker(t, "domain", "blog").want(t, 0, "has no domain", "gocker domain blog www.example.com")
	f.json("POST /apps/app_blog/domains", `{"item":{"id":"dom_1","host":"www.example.com","status":"pending"}}`)
	f.json("POST /apps/app_blog/domains/dom_1/check", `{"ok":false,"message":{"en":"Point it at 203.0.113.7.","tr":"x"}}`)
	gocker(t, "domain", "blog", "www.example.com").want(t, 0, "www.example.com belongs to Blog now", "Point it at 203.0.113.7.")
	if got := f.body("POST /apps/app_blog/domains"); got != `{"host":"www.example.com","https":true}` {
		t.Error(got)
	}
	f.json("GET /apps/app_blog/domains", `{"items":[{"id":"dom_1","host":"www.example.com","status":"error","lastError":"{\"en\":\"No certificate.\",\"tr\":\"x\"}"},{"id":"dom_2","host":"b.example.com","status":"active","lastError":""}]}`)
	gocker(t, "domain", "blog").want(t, 0, "www.example.com", "No certificate.", "Works")
	gocker(t, "domain", "blog", "--remove", "a.example.com").want(t, 1, "has no domain a.example.com")
	f.json("DELETE /apps/app_blog/domains/dom_1", `{}`)
	gocker(t, "domain", "blog", "--remove", "WWW.example.com").want(t, 0, "does not lead to Blog any more")
	gocker(t, "domain", "blog", "x", "--remove", "y").want(t, 2)
}

func TestStatusShowsServers(t *testing.T) {
	f := newFake(t)
	signIn(t, f)
	f.json("GET /servers", `{"items":[{"name":"Berlin","state":"ready","cpu":12,"memKnown":true,"memTotal":1073741824,"memUsed":536870912,"diskTotal":0,"apps":2},{"name":"Old","state":"away","cpu":-1,"apps":1}],"command":"","here":0}`)
	gocker(t, "status").want(t, 0, "Servers     2", "Berlin: apps: 2 · processor 12% · memory 512 MB / 1.0 GB (50%)", "Old: apps: 1 · does not answer")
	f.answer("GET /servers", http.StatusForbidden, `{"error":{"code":"forbidden","message":{"en":"No.","tr":"x"}}}`)
	if r := gocker(t, "status"); strings.Contains(r.out, "Servers") {
		t.Error(r.out)
	}
}
