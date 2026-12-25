package mcp

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/events"
	"github.com/boracomet/gocker/internal/httpx"
)

// keys: "full" may do everything, "look" only looks.
type keys struct{}

func (keys) Authenticate(r *http.Request, _ string) (*core.Principal, error) {
	switch r.Header.Get("Authorization") {
	case "Bearer full":
		return &core.Principal{UserID: "u", TokenID: "t", Caps: []core.Cap{core.CapAll}}, nil
	case "Bearer look":
		return &core.Principal{UserID: "u", TokenID: "t", ReadOnly: true, Caps: []core.Cap{core.CapAll}}, nil
	}
	return nil, core.ErrUnauthorized
}

// panel answers like the modules the tools ask.
type panel struct {
	did   []string
	asked string // for which log
}

func (p *panel) Routes(_, api *gin.RouterGroup) {
	say := func(body string) gin.HandlerFunc {
		return func(c *gin.Context) {
			raw, _ := io.ReadAll(c.Request.Body)
			p.did = append(p.did, strings.TrimSpace(c.Request.Method+" "+strings.TrimPrefix(c.Request.URL.RequestURI(), "/api/v1")+" "+string(raw)))
			c.Data(200, "application/json", []byte(body))
		}
	}
	api.GET("/me", func(c *gin.Context) { httpx.OK(c, nil) })
	api.GET("/apps", say(`{"items":[{"id":"app_1","slug":"blog","name":"My Blog","state":"running","url":"https://b","secretStuff":1,"driver":"docker","copies":3},{"id":"app_2","slug":"b2","name":"Same","driver":"compose"},{"id":"app_3","slug":"b3","name":"same"}]}`))
	api.GET("/apps/:id", say(`{"item":{"id":"app_1"},"connection":[{"value":"db","secret":false},{"value":"hunter2","secret":true}]}`))
	api.POST("/apps/:id/run", p.run)
	api.POST("/apps/:id/deploy", say(`{"deployment":{"id":"dep_1"}}`))
	api.PATCH("/apps/:id/trial", say(`{"trial":{"percent":5}}`))
	api.POST("/apps/:id/trial/open", say(`{"deployment":{"id":"dep_1"}}`))
	api.DELETE("/apps/:id/trial", say(`{"deployment":{"id":"dep_1"}}`))
	api.GET("/apps/:id/env", say(`{"items":[{"key":"A","value":"1","secret":false,"build":false},{"key":"P","value":"","secret":true,"build":true}]}`))
	api.PUT("/apps/:id/env", say(`{"needsDeploy":true}`))
	api.POST("/apps", say(`{"item":{"id":"app_9"}}`))
	api.GET("/repos", say(`{"items":[{"id":"r1","defaultBranch":"trunk"}]}`))
	api.GET("/deployments/:id", say(`{"item":{"id":"dep_1","status":"failed"},"log":"one\ntwo"}`))
	api.GET("/places", say(`{"items":[{"id":"srv_1","name":"Berlin"},{"id":"srv_2","name":"Twin"},{"id":"srv_3","name":"twin"}]}`))
	api.GET("/servers", say(`{"items":[{"name":"Berlin","state":"away"}]}`))
	api.GET("/system", func(c *gin.Context) { httpx.Fail(c, core.ErrForbidden) })
	api.GET("/apps/:id/logs", func(c *gin.Context) {
		p.asked = c.Request.URL.RawQuery
		out := make(chan events.Message, 3)
		out <- events.Message{Event: "log", Data: map[string]string{"line": "first " + c.Query("tail")}}
		out <- events.Message{Event: "other", Data: 1}
		out <- events.Message{Event: "log", Data: map[string]string{"line": "second"}}
		httpx.Stream(c, out) // and stays open
	})
}

func (p *panel) run(c *gin.Context) {
	out := make(chan events.Message)
	go func() {
		defer close(out)
		out <- events.Message{Event: "log", Data: map[string]string{"line": "begin"}}
		select {
		case <-c.Request.Context().Done():
		case <-time.After(300 * time.Millisecond): // much longer than quiet
			out <- events.Message{Event: "exit", Data: map[string]int{"code": 3}}
		}
	}()
	httpx.Stream(c, out)
}

func setup(t *testing.T) (*httptest.Server, *panel) {
	var h http.Handler
	s := New("1.2.3", func() http.Handler { return h })
	s.quiet = 50 * time.Millisecond
	p := &panel{}
	h = httpx.New(httpx.Options{Auth: keys{}, Modules: []httpx.Module{p, s}})
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return srv, p
}

func post(t *testing.T, srv *httptest.Server, key, body string) (int, map[string]any) {
	t.Helper()
	r, _ := http.NewRequest("POST", srv.URL+"/api/v1/mcp", strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	if key != "" {
		r.Header.Set("Authorization", "Bearer "+key)
	}
	res, err := http.DefaultClient.Do(r)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	var out map[string]any
	_ = json.NewDecoder(res.Body).Decode(&out)
	return res.StatusCode, out
}

// use calls a tool and returns its text and whether it is an error.
func use(t *testing.T, srv *httptest.Server, key, name, args string) (string, bool) {
	t.Helper()
	code, out := post(t, srv, key, fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":%q,"arguments":%s}}`, name, args))
	r, _ := out["result"].(map[string]any)
	list, _ := r["content"].([]any)
	if code != 200 || len(list) != 1 {
		t.Fatalf("%s: %d %v", name, code, out)
	}
	text, _ := list[0].(map[string]any)["text"].(string)
	return text, r["isError"] == true
}

func TestProtocol(t *testing.T) {
	srv, _ := setup(t)
	for _, key := range []string{"", "wrong"} {
		if code, _ := post(t, srv, key, `{"jsonrpc":"2.0","id":1,"method":"ping"}`); code != 401 && !(key == "" && code == 403) {
			t.Errorf("key %q: %d", key, code)
		}
	}
	_, out := post(t, srv, "look", `{"jsonrpc":"2.0","id":"x","method":"initialize","params":{"protocolVersion":"2025-03-26"}}`)
	r, _ := out["result"].(map[string]any)
	if out["id"] != "x" || r["protocolVersion"] != "2025-03-26" || r["instructions"] == "" {
		t.Errorf("%v", out)
	}
	_, out = post(t, srv, "look", `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"1999-01-01"}}`)
	if r, _ = out["result"].(map[string]any); r["protocolVersion"] != versions[0] {
		t.Errorf("%v", out)
	}
	if code, _ := post(t, srv, "look", `{"jsonrpc":"2.0","method":"notifications/initialized"}`); code != 202 {
		t.Errorf("a notification: %d", code)
	}
	for body, want := range map[string]float64{`{"jsonrpc":"2.0","id":1,"method":"nothing"}`: -32601, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"x"}}`: -32602, `[1`: -32700} {
		_, out := post(t, srv, "look", body)
		if e, _ := out["error"].(map[string]any); e["code"] != want {
			t.Errorf("%s: %v", body, out)
		}
	}
	_, out = post(t, srv, "look", `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)
	r, _ = out["result"].(map[string]any)
	list, _ := r["tools"].([]any)
	if len(list) != len(tools) {
		t.Fatalf("%d tools", len(list))
	}
	seen := map[string]bool{}
	for _, x := range tools {
		if seen[x.name] || x.title == "" || x.about == "" || x.call == nil || x.looks && x.breaks {
			t.Errorf("%+v", x.name)
		}
		seen[x.name] = true
	}
}

func TestTools(t *testing.T) {
	srv, p := setup(t)
	last := func() string { return p.did[len(p.did)-1] }
	if text, bad := use(t, srv, "look", "list_apps", `{}`); bad || !strings.Contains(text, `"slug":"blog"`) || strings.Contains(text, "secretStuff") {
		t.Errorf("%v %s", bad, text)
	}
	if text, bad := use(t, srv, "full", "get_app", `{"app":"my blog"}`); bad || strings.Contains(text, "hunter2") || !strings.Contains(text, `"db"`) {
		t.Errorf("%v %s", bad, text)
	}
	if text, bad := use(t, srv, "full", "deploy_app", `{"app":"blog"}`); bad || !strings.Contains(text, "dep_1") || last() != `POST /apps/app_1/deploy {"trial":false}` {
		t.Errorf("%v %s %s", bad, text, last())
	}
	n := len(p.did)
	if text, bad := use(t, srv, "look", "deploy_app", `{"app":"blog"}`); !bad || len(p.did) != n+1 { // only the list of apps
		t.Errorf("a key that may only look: %s %q", text, p.did[n:])
	}
	for _, args := range []string{`{"app":"none"}`, `{"app":"same"}`, `{"app":""}`, `{"app":"blog","more":1}`} {
		if text, bad := use(t, srv, "full", "deploy_app", args); !bad || text == "" {
			t.Errorf("%s: %s", args, text)
		}
	}
	if text, bad := use(t, srv, "full", "machine", `{}`); !bad || !strings.Contains(text, core.ErrForbidden.Message.EN) {
		t.Errorf("%v %s", bad, text)
	}
	if text, bad := use(t, srv, "full", "machine", `{"servers":true}`); bad || !strings.Contains(text, "Berlin") {
		t.Errorf("%v %s", bad, text)
	}
	begin := time.Now()
	if text, bad := use(t, srv, "look", "app_logs", `{"app":"blog","lines":5000}`); bad || text != "first 1000\nsecond\n" || time.Since(begin) > 3*time.Second {
		t.Errorf("%v %q after %s", bad, text, time.Since(begin))
	}
	if text, _ := use(t, srv, "look", "get_deployment", `{"deployment":"dep_1"}`); !strings.HasSuffix(text, "Log:\none\ntwo") {
		t.Errorf("%s", text)
	}
}

func TestLogsOfAPart(t *testing.T) {
	srv, p := setup(t)
	for _, x := range [][2]string{
		{`{"app":"blog","copy":3}`, "copy=3&tail=200"},
		{`{"app":"blog","copy":2,"trial":true}`, ""},
		{`{"app":"blog","trial":true}`, "tail=200&version=trial"},
		{`{"app":"b2","service":"worker"}`, "service=worker&tail=200"},
		{`{"app":"blog","copy":4}`, ""}, // the panel would show the first one
		{`{"app":"blog","service":"worker"}`, ""},
	} {
		p.asked = ""
		if text, bad := use(t, srv, "look", "app_logs", x[0]); bad != (x[1] == "") || p.asked != x[1] {
			t.Errorf("%s: asked %q, %s", x[0], p.asked, text)
		}
	}
}

// An assistant that reads only until it is quiet would end a command in the middle of its work.
func TestCommandIsNotCutOff(t *testing.T) {
	srv, _ := setup(t)
	if text, bad := use(t, srv, "full", "panel_request", `{"method":"POST","path":"/apps/app_1/run","body":{"command":"x"}}`); bad || !strings.Contains(text, `"code":3`) || strings.Contains(text, "stopped") {
		t.Errorf("%v %s", bad, text)
	}
}

func TestCreateElsewhere(t *testing.T) {
	srv, p := setup(t)
	use(t, srv, "full", "create_app", `{"name":"x","image":"a","server":"berlin","memory":512,"storage":["/data","/b/data"]}`)
	for _, part := range []string{"POST /apps ", `"serverId":"srv_1"`, `"memoryMb":512`, `"volumes":[{"name":"data","path":"/data"},{"name":"data-2","path":"/b/data"}]`} {
		if last := p.did[len(p.did)-1]; !strings.Contains(last, part) {
			t.Errorf("%s is missing in %s", part, last)
		}
	}
	if text, bad := use(t, srv, "full", "create_app", `{"name":"x","template":"postgres","storage":["/data"]}`); !bad || !strings.Contains(text, "ready-made") {
		t.Errorf("the folders of the template would be lost: %s", text)
	}
	for _, name := range []string{"Paris", "Twin"} {
		if text, bad := use(t, srv, "full", "create_app", `{"name":"x","image":"a","server":"`+name+`"}`); !bad || !strings.Contains(text, "Berlin (srv_1)") || strings.HasPrefix(p.did[len(p.did)-1], "POST") {
			t.Errorf("%s: %s", name, text)
		}
	}
}

func TestChangingTools(t *testing.T) {
	srv, p := setup(t)
	last := func() string { return p.did[len(p.did)-1] }
	use(t, srv, "full", "set_variable", `{"app":"blog","key":"A","value":"2"}`)
	if last() != `PUT /apps/app_1/env {"items":[{"key":"A","value":"2","secret":false},{"key":"P","value":null,"secret":true}]}` {
		t.Errorf("%s", last())
	}
	use(t, srv, "full", "set_variable", `{"app":"blog","key":"P","value":"new"}`)
	if last() != `PUT /apps/app_1/env {"items":[{"key":"A","value":null,"secret":false},{"key":"P","value":"new","secret":true}]}` {
		t.Errorf("a secret became readable: %s", last())
	}
	use(t, srv, "full", "remove_variable", `{"app":"blog","key":"A"}`)
	if last() != `PUT /apps/app_1/env {"items":[{"key":"P","value":null,"secret":true}]}` {
		t.Errorf("%s", last())
	}
	if _, bad := use(t, srv, "full", "remove_variable", `{"app":"blog","key":"Z"}`); !bad {
		t.Error("removed what is not there")
	}
	use(t, srv, "full", "create_app", `{"name":"x","repo":"r1","env":{"K":"v"}}`)
	if !strings.Contains(last(), `"branch":"trunk"`) || !strings.Contains(last(), `{"key":"K","value":"v","secret":false}`) || !strings.Contains(last(), `"source":"git"`) || !strings.Contains(last(), `"web":true`) {
		t.Errorf("%s", last())
	}
	for _, args := range []string{`{"name":"x"}`, `{"name":"x","image":"a","template":"b"}`} {
		if _, bad := use(t, srv, "full", "create_app", args); !bad {
			t.Errorf("%s went through", args)
		}
	}
	for _, x := range [][3]string{
		{"deploy_app", `{"app":"blog","trial":true}`, `POST /apps/app_1/deploy {"trial":true}`},
		{"share_trial", `{"app":"blog","percent":0}`, `PATCH /apps/app_1/trial {"percent":0}`},
		{"share_trial", `{"app":"blog","addresses":["203.0.113.0/24"]}`, `PATCH /apps/app_1/trial {"from":["203.0.113.0/24"]}`},
		{"share_trial", `{"app":"blog","percent":25,"addresses":[]}`, `PATCH /apps/app_1/trial {"from":[],"percent":25}`},
		{"open_trial", `{"app":"blog"}`, "POST /apps/app_1/trial/open"},
		{"end_trial", `{"app":"blog"}`, "DELETE /apps/app_1/trial"},
	} {
		if text, bad := use(t, srv, "full", x[0], x[1]); bad || last() != x[2] {
			t.Errorf("%s: %s, %s", x[0], last(), text)
		}
	}
	if slices.ContainsFunc(tools, func(x tool) bool { return strings.Contains(x.name, "delete") }) {
		t.Error("deleting needs a person")
	}
}

func TestNewest(t *testing.T) {
	long := strings.Repeat("0123456789\n", 20000)
	if got := newest(long); len(got) > maxText || !strings.HasPrefix(got, "…\n0123456789\n") || newest("a") != "a" {
		t.Errorf("%d", len(got))
	}
}

func TestAnything(t *testing.T) {
	srv, p := setup(t)
	last := func() string { return p.did[len(p.did)-1] }
	if text, bad := use(t, srv, "full", "panel_request", `{"method":"PUT","path":"/api/v1/apps/app_1/env","body":{"items":[]}}`); bad || last() != `PUT /apps/app_1/env {"items":[]}` {
		t.Errorf("%v %s %s", bad, text, last())
	}
	if text, bad := use(t, srv, "full", "panel_request", `{"method":"GET","path":"/repos"}`); bad || !strings.Contains(text, "trunk") {
		t.Errorf("%v %s", bad, text)
	}
	n := len(p.did)
	if text, bad := use(t, srv, "look", "panel_request", `{"method":"PUT","path":"/apps/app_1/env","body":{"items":[]}}`); !bad || len(p.did) != n {
		t.Errorf("a key that may only look: %s", text)
	}
	if text, bad := use(t, srv, "full", "panel_request", `{"method":"GET","path":"/system"}`); !bad || !strings.Contains(text, core.ErrForbidden.Message.EN) {
		t.Errorf("%v %s", bad, text)
	}
	begin := time.Now()
	if text, bad := use(t, srv, "look", "panel_request", `{"method":"GET","path":"/apps/app_1/logs?tail=7"}`); bad || !strings.Contains(text, "first 7") || !strings.Contains(text, "second") || time.Since(begin) > 3*time.Second {
		t.Errorf("a live stream: %v %q after %s", bad, text, time.Since(begin))
	}
	for _, path := range []string{"", "/", "/mcp", "/api/v1/mcp", "//example.com/x", "/apps/../mcp", "/apps/%2e%2e/mcp"} {
		if text, bad := use(t, srv, "full", "panel_request", fmt.Sprintf(`{"method":"GET","path":%q}`, path)); !bad {
			t.Errorf("%q: %s", path, text)
		}
	}
	text, _ := use(t, srv, "look", "panel_guide", `{}`)
	for _, c := range []string{"Base path `/api/v1`", "- Firewall", "- Backups"} {
		if !strings.Contains(text, c) {
			t.Errorf("the guide lacks %q", c)
		}
	}
	if text, _ = use(t, srv, "look", "panel_guide", `{"about":"firewall"}`); !strings.Contains(text, "/firewall/ports/keep") || strings.Contains(text, "## Backups") {
		t.Errorf("%s", text)
	}
	if text, _ = use(t, srv, "look", "panel_guide", `{"about":"rollback"}`); !strings.Contains(text, "rollback") || len(text) > 5000 {
		t.Errorf("%d %s", len(text), text)
	}
}
