package movein

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/boracomet/gocker/internal/core"
)

const goodKey = "3|abcdefgh"

// panel answers questions from a list. What is not in it does not exist.
type panel struct {
	*httptest.Server
	mu    sync.Mutex
	pages map[string]string
	asked []string
	busy  int // answers "too many requests" that often
}

func newPanel(t *testing.T, header, value string, pages map[string]string) *panel {
	p := &panel{pages: pages}
	p.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p.mu.Lock()
		defer p.mu.Unlock()
		p.asked = append(p.asked, r.URL.RequestURI())
		body, ok := p.pages[r.URL.RequestURI()]
		switch {
		case r.Method != "GET":
			t.Errorf("%s: the other panel is only read", r.Method)
		case r.Header.Get(header) != value:
			w.WriteHeader(401)
		case p.busy > 0:
			p.busy--
			w.Header().Set("Retry-After", "1")
			w.WriteHeader(429)
		case !ok:
			w.WriteHeader(404)
		default:
			fmt.Fprint(w, body)
		}
	}))
	t.Cleanup(p.Close)
	return p
}

func brief(i Item) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s %s/%s %s", i.Kind, i.Project, i.Environment, i.Source)
	for _, s := range []string{i.Template, i.Image, i.Repo, i.App.Branch, i.App.RootDir, i.App.BuildMethod, i.App.Dockerfile, i.Compose.File} {
		if s != "" {
			b.WriteString(" " + s)
		}
	}
	fmt.Fprintf(&b, "\nport %d web %v %s memory %d cpu %d", i.App.Port, i.App.Web, i.App.HealthPath, i.App.MemoryMB, i.App.CPUMilli)
	for _, c := range []string{i.App.BuildCmd, i.App.RunCmd, i.App.BeforeCmd, i.App.Compose.Service} {
		if c != "" {
			b.WriteString(" [" + c + "]")
		}
	}
	for _, e := range i.Env {
		fmt.Fprintf(&b, "\n%s=%s", e.Key, e.Value)
		if e.Secret {
			b.WriteString(" secret")
		}
		if e.Build {
			b.WriteString(" build")
		}
	}
	for _, v := range i.Volumes {
		fmt.Fprintf(&b, "\n%s on %s", v.Name, v.Path)
	}
	for _, f := range i.Files {
		fmt.Fprintf(&b, "\nfile %s: %s", f.Path, f.Content)
	}
	for _, d := range i.Domains {
		fmt.Fprintf(&b, "\n%s %v %s:%d", d.Host, d.HTTPS, d.Service, d.Port)
	}
	for _, x := range i.Tasks {
		fmt.Fprintf(&b, "\ntask %s [%s] at [%s] in [%s] for %d %v", x.Name, x.Command, x.Schedule, x.Service, x.Timeout, x.Enabled)
	}
	if !i.Blocked.IsZero() {
		b.WriteString("\nblocked: " + i.Blocked.EN)
	}
	return b.String()
}

func check(t *testing.T, i Item, want string, notes ...string) {
	t.Helper()
	if got := brief(i); got != want {
		t.Errorf("%s\n--- got\n%s\n--- want\n%s", i.Name, got, want)
	}
	if len(i.Notes) != len(notes) {
		t.Errorf("%s: %d notes, want %d: %+v", i.Name, len(i.Notes), len(notes), i.Notes)
		return
	}
	for n, w := range notes {
		if !strings.Contains(i.Notes[n].EN, w) || i.Notes[n].TR == "" {
			t.Errorf("%s: note %q, want %q", i.Name, i.Notes[n].EN, w)
		}
	}
}

func byName(r Result) map[string]Item {
	out := map[string]Item{}
	for _, i := range r.Items {
		out[i.Name] = i
	}
	return out
}

func quote(s string) string { b, _ := json.Marshal(s); return string(b) }

func coolifyPages() map[string]string {
	compose := "services:\n  n8n:\n    image: n8nio/n8n\n    exclude_from_hc: true\n    networks: [coolify]\n    volumes:\n      - type: bind\n        source: ./a\n        target: /a\n        content: hello\nnetworks:\n  coolify:\n    external: true\n"
	return map[string]string{
		"/api/v1/projects":    `[{"id":1,"uuid":"p1","name":"Shop"}]`,
		"/api/v1/projects/p1": `{"id":1,"uuid":"p1","environments":[{"id":7,"name":"production"},{"id":8,"name":"staging"}]}`,
		"/api/v1/databases": `[
			{"uuid":"db1aaaaaaaa","name":"main","database_type":"standalone-postgresql","image":"postgres:16-alpine","environment_id":7,"limits_memory":"0","limits_cpus":"0","postgres_user":"postgres","postgres_password":"p@ss","postgres_db":"shop"},
			{"uuid":"db2","name":"maps","database_type":"standalone-postgresql","image":"postgis/postgis:16-3.4","environment_id":7,"postgres_user":"g","postgres_password":"x","postgres_db":"g"},
			{"uuid":"db3","name":"legacy","type":"standalone-mysql","image":"mysql:8","environment_id":7,"mysql_user":"root","mysql_password":"a","mysql_root_password":"b","mysql_database":"old"},
			{"uuid":"db4","name":"cache","database_type":"standalone-dragonfly","environment_id":8,"dragonfly_password":"qu\"ote"},
			{"uuid":"db5","name":"numbers","database_type":"standalone-clickhouse","environment_id":8}]`,
		"/api/v1/applications": `[
			{"uuid":"app1","name":"web","environment_id":7,"build_pack":"nixpacks","git_repository":"acme/shop","git_branch":"main","base_directory":"/apps/web","build_command":"npm run build","start_command":"npm start","install_command":"npm ci --force","ports_exposes":"3000,9000","ports_mappings":null,"fqdn":"https://shop.example.com,http://www.example.com:3000,http://app1.203.0.113.5.sslip.io","health_check_enabled":true,"health_check_path":"/health","limits_memory":"512m","limits_cpus":"0.5","pre_deployment_command":"npm run migrate"},
			{"uuid":"app2","name":"api","environment_id":8,"build_pack":"dockerfile","git_repository":"git@git.example.com:acme/api.git","git_branch":"dev","base_directory":"/","dockerfile_location":"/docker/Dockerfile","ports_exposes":"8080","fqdn":null,"health_check_enabled":false,"health_check_path":"/","is_http_basic_auth_enabled":true,"ports_mappings":"8080:8080","post_deployment_command":"./seed"},
			{"uuid":"app3","name":"image","environment_id":7,"build_pack":"dockerimage","git_repository":"coollabsio/coolify","docker_registry_image_name":"ghcr.io/acme/x","docker_registry_image_tag":"sha256-` + strings.Repeat("a", 64) + `","ports_exposes":"80"},
			{"uuid":"app4","name":"typed","environment_id":7,"build_pack":"dockerfile","dockerfile":"FROM scratch","git_repository":"coollabsio/coolify"},
			{"uuid":"app5","name":"stack","environment_id":7,"build_pack":"dockercompose","git_repository":"https://gitlab.com/acme/stack","git_branch":"main","base_directory":"/","docker_compose_location":"/docker-compose.yaml","docker_compose_raw":"services:\n  web:\n    image: a\n","docker_compose_domains":"{\"web\":{\"domain\":\"https://stack.example.com:8080\"}}","fqdn":""}]`,
		"/api/v1/applications/app1/envs": `[
			{"key":"DATABASE_URL","value":"postgres://postgres:p%40ss@db1aaaaaaaa:5432/shop","real_value":"x","is_preview":false,"is_buildtime":true,"is_runtime":true},
			{"key":"DATABASE_URL","value":"preview","is_preview":true},
			{"key":"NPM_TOKEN","value":"abc","is_buildtime":true,"is_runtime":false},
			{"key":"REGION","value":"{{project.REGION}}","real_value":"'eu'"},
			{"key":"bad-name","value":"1"},{"key":"NIXPACKS_NODE_VERSION","value":"22"},{"key":"EMPTY","value":null}]`,
		"/api/v1/applications/app1/storages": `{"persistent_storages":[{"name":"app1-uploads","mount_path":"/srv/uploads","host_path":null},{"name":"x","mount_path":"/srv/logs/","host_path":"/var/logs"}],
			"file_storages":[{"fs_path":"/data/coolify/a.conf","mount_path":"/etc/a.conf","content":"a=1","is_directory":false},{"fs_path":"/data/pics","mount_path":"/pics","is_directory":true},{"mount_path":"/var/run/docker.sock","is_directory":true}]}`,
		"/api/v1/applications/app1/scheduled-tasks": `[{"uuid":"t1","name":"clean","command":"npm run clean","frequency":"daily","container":null,"timeout":300,"enabled":true},
			{"uuid":"t2","name":"report","command":"npm run report","frequency":"0 9 ? * MON-FRI","container":"","timeout":null,"enabled":false},{"uuid":"t3","name":"nothing","command":""}]`,
		"/api/v1/services/srv1/scheduled-tasks": `[{"uuid":"t4","name":"export","command":"n8n export:workflow --all","frequency":"every_minute","container":"n8n-srv1","timeout":60,"enabled":true}]`,
		"/api/v1/applications/app2/envs":        `[]`,
		"/api/v1/services":                      `[{"uuid":"srv1","name":"flows","environment_id":7,"docker_compose_raw":` + quote(compose) + `}]`,
		"/api/v1/services/srv1":                 `{"uuid":"srv1","applications":[{"name":"n8n","fqdn":"https://n8n.example.com:5678"}]}`,
		"/api/v1/services/srv1/envs":            `[{"key":"SERVICE_PASSWORD_N8N","value":"s3"}]`,
	}
}

func TestCoolify(t *testing.T) {
	p := newPanel(t, "Authorization", "Bearer "+goodKey, coolifyPages())
	p.busy = 2
	r, err := Read(context.Background(), Coolify, p.URL+"/project/abc?x=1", " "+goodKey+"\n", nil)
	if err != nil {
		t.Fatal(err)
	}
	all := byName(r)
	if len(all) != 11 || len(r.Notes) != 0 {
		t.Fatalf("%d items, notes %+v", len(all), r.Notes)
	}
	check(t, all["main"], "database Shop/production template postgresql\nport 0 web false  memory 0 cpu 0\nPOSTGRES_DB=shop\nPOSTGRES_USER=postgres\nPOSTGRES_PASSWORD=p@ss secret", "Its data stays")
	check(t, all["maps"], "database Shop/production image postgis/postgis:16-3.4\nport 5432 web false  memory 0 cpu 0\nPOSTGRES_DB=g\nPOSTGRES_USER=g\nPOSTGRES_PASSWORD=x secret\ndata on /var/lib/postgresql/data", "Its data stays")
	check(t, all["legacy"], "database Shop/production template mysql\nport 0 web false  memory 0 cpu 0\nMYSQL_DATABASE=old\nMYSQL_ROOT_PASSWORD=b secret", "Its data stays")
	check(t, all["cache"], "database Shop/staging template valkey\nport 0 web false  memory 0 cpu 0", "gets a new one", "It begins empty here")
	check(t, all["numbers"], "database Shop/staging \nport 0 web false  memory 0 cpu 0\nblocked: Gocker has no ready-made clickhouse. Make an app from its image instead.")
	check(t, all["web"], `app Shop/production git https://github.com/acme/shop main apps/web
port 3000 web true /health memory 512 cpu 500 [npm run build] [npm start] [npm run migrate]
DATABASE_URL=postgres://postgres:p%40ss@db1aaaaaaaa:5432/shop secret
NPM_TOKEN=abc secret build
REGION=eu
EMPTY=
uploads on /srv/uploads
logs on /srv/logs
pics on /pics
file /etc/a.conf: a=1
shop.example.com true :0
www.example.com false :0
task clean [npm run clean] at [@daily] in [] for 300 true
task report [npm run report] at [0 9 * * MON-FRI] in [] for 86400 false`, "npm ci --force", "names that do not work here and stay behind: bad-name", "NIXPACKS_NODE_VERSION", "/srv/logs was the folder /var/logs", "/pics was the folder", "steer Docker itself", "stored files stay")
	check(t, all["api"], "app Shop/staging git git@git.example.com:acme/api.git dev dockerfile docker/Dockerfile\nport 0 web false  memory 0 cpu 0", "./seed", "Who can open it", "stay closed")
	check(t, all["image"], "app Shop/production image ghcr.io/acme/x@sha256:"+strings.Repeat("a", 64)+"\nport 0 web false  memory 0 cpu 0")
	check(t, all["typed"], "app Shop/production git\nport 0 web false  memory 0 cpu 0\nblocked: "+blockedTyped.EN)
	check(t, all["stack"], "compose Shop/production git https://gitlab.com/acme/stack main docker-compose.yaml\nport 8080 web true  memory 0 cpu 0 [web]\nstack.example.com true web:8080", "no commands for it")
	check(t, all["flows"], "compose Shop/production compose\nport 5678 web true  memory 0 cpu 0 [n8n]\nSERVICE_PASSWORD_N8N=s3 secret\nn8n.example.com true n8n:5678\ntask export [n8n export:workflow --all] at [* * * * *] in [n8n] for 60 true", "made some of its files", "no commands for it")
	if got := all["flows"].Compose.Text; strings.Contains(got, "coolify") || strings.Contains(got, "exclude") || strings.Contains(got, "hello") || !strings.Contains(got, "source: ./a") {
		t.Errorf("compose file:\n%s", got)
	}

	// Only what somebody chose is asked about in detail.
	p.asked = nil
	if _, err := Read(context.Background(), Coolify, p.URL, goodKey, func(id string) bool { return id == "app2" }); err != nil {
		t.Fatal(err)
	}
	if n := slices.IndexFunc(p.asked, func(s string) bool { return strings.Contains(s, "app1") || strings.Contains(s, "srv1") }); n >= 0 {
		t.Errorf("asked %s", p.asked[n])
	}
}

func TestCoolifyKeyWithoutPasswords(t *testing.T) {
	pages := coolifyPages()
	pages["/api/v1/databases"] = `[{"uuid":"d","name":"main","database_type":"standalone-postgresql","environment_id":7}]`
	pages["/api/v1/applications/app1/envs"] = `[{"key":"DATABASE_URL"},{"key":"X"}]`
	p := newPanel(t, "Authorization", "Bearer "+goodKey, pages)
	r, err := Read(context.Background(), Coolify, p.URL, goodKey, nil)
	if err != nil || len(r.Notes) != 1 || !strings.Contains(r.Notes[0].EN, "read:sensitive") {
		t.Errorf("%+v %v", r.Notes, err)
	}
}

func TestDokploy(t *testing.T) {
	raw := "services:\n  web:\n    image: a\n    networks:\n      - dokploy-network\n      - default\n    volumes:\n      - ../files/a:/a\nnetworks:\n  dokploy-network:\n    external: true\n"
	p := newPanel(t, "x-api-key", goodKey, map[string]string{
		"/api/project.all": `[{"name":"Blog","env":"REGION=eu","environments":[{"name":"production","env":"STAGE=live",
			"applications":[{"applicationId":"a1","name":"site","appName":"blog-site-x1"},{"applicationId":"a2","name":"sent"},{"applicationId":"a3","name":"ready"},{"applicationId":"a4","name":"gone"},{"applicationId":"a5","name":"lab"}],
			"compose":[{"composeId":"c1","name":"typed"},{"composeId":"c2","name":"repo"}],
			"postgres":[{"postgresId":"d1","name":"pg"}],"mongo":[{"mongoId":"d2","name":"docs"}],"libsql":[{"libsqlId":"d3","name":"lite"}]}]},
			{"name":"Old","applications":[],"redis":[{"redisId":"d4","name":"queue"}]}]`,
		"/api/application.one?applicationId=a1": `{"name":"site","appName":"blog-site-x1","sourceType":"github","owner":"acme","repository":"blog","branch":"main","buildPath":"/","buildType":"dockerfile","dockerfile":"./Dockerfile.prod","command":null,"replicas":3,"memoryLimit":"536870912","cpuLimit":"500000000",
			"env":"# comment\nREGION=${{project.REGION}}\nSTAGE=${{environment.STAGE}}\nURL=\"https://x/${{REGION2}}\"\nREGION2=us\nDATABASE_URL=postgresql://u:pw@blog-pg-z9:5432/db\nLOST=${{project.NONE}}\nexport KEY='two\nlines'","buildSecrets":"NPM=1",
			"domains":[{"host":"blog.example.com","https":true,"port":3000,"path":"/"},{"host":"a-b.traefik.me","https":false,"port":3000},{"host":"pr.example.com","port":1,"domainType":"preview"}],
			"mounts":[{"type":"volume","volumeName":"blog-data","mountPath":"/data"},{"type":"bind","hostPath":"/srv/pics","mountPath":"/pics"},{"type":"file","content":"x","filePath":"a","mountPath":"/etc/a"}],"ports":[],"security":[{"username":"u"}]}`,
		"/api/application.one?applicationId=a2":             `{"name":"sent","sourceType":"drop"}`,
		"/api/application.one?applicationId=a3":             `{"name":"ready","sourceType":"docker","dockerImage":"registry.example.com/a:1","username":"u","replicas":1,"domains":[],"mounts":[],"ports":[{}]}`,
		"/api/application.one?applicationId=a5":             `{"name":"lab","sourceType":"gitlab","gitlabOwner":"acme","gitlabRepository":"lab","gitlabPathNamespace":"acme/team/lab","gitlabBranch":"dev","gitlabBuildPath":"/web","gitlab":{"gitlabUrl":"https://git.example.com/"},"buildType":"static","publishDirectory":"dist"}`,
		"/api/compose.one?composeId=c1":                     `{"name":"typed","appName":"blog-typed-q","sourceType":"raw","composeType":"docker-compose","composeFile":` + quote(raw) + `,"env":"A=1","domains":[{"host":"t.example.com","https":true,"port":80,"serviceName":"web"}],"mounts":[]}`,
		"/api/compose.one?composeId=c2":                     `{"name":"repo","sourceType":"git","customGitUrl":"https://git.example.com/a/b.git","customGitBranch":"main","composePath":"./docker-compose.yml","composeFile":` + quote(raw) + `,"composeType":"stack"}`,
		"/api/schedule.list?id=a1&scheduleType=application": `[{"scheduleId":"s1","name":"clean","cronExpression":"0 3 * * *","command":"npm run clean","shellType":"bash","scheduleType":"application","serviceName":null,"timezone":"Europe/Istanbul","enabled":true}]`,
		"/api/schedule.list?id=c1&scheduleType=compose":     `[{"scheduleId":"s2","name":"look","cronExpression":"*/5 * * * *","command":"ls","serviceName":"web","enabled":false}]`,
		"/api/postgres.one?postgresId=d1":                   `{"name":"pg","appName":"blog-pg-z9","databaseName":"db","databaseUser":"u","databasePassword":"pw","dockerImage":"postgres:15"}`,
		"/api/mongo.one?mongoId=d2":                         `{"name":"docs","appName":"docs-1","databaseUser":"m","databasePassword":"pw","dockerImage":"mongo:7"}`,
		"/api/redis.one?redisId=d4":                         `{"name":"queue","appName":"queue-1","databasePassword":"pw","dockerImage":"redis:7","memoryLimit":"1g"}`,
	})
	r, err := Read(context.Background(), Dokploy, strings.TrimPrefix(p.URL, "http://")+"/x", goodKey, nil)
	if err == nil {
		t.Error("an address without http:// is meant to be https")
	}
	if r, err = Read(context.Background(), Dokploy, p.URL+"/dashboard/projects", goodKey, nil); err != nil {
		t.Fatal(err)
	}
	all := byName(r)
	if len(all) != 11 || all["pg"].Host != "blog-pg-z9" {
		t.Fatalf("%d items, %+v", len(all), all["pg"])
	}
	check(t, all["site"], `app Blog/production git https://github.com/acme/blog main dockerfile Dockerfile.prod
port 3000 web true  memory 512 cpu 500
REGION=eu
STAGE=live
URL=https://x/us
REGION2=us
DATABASE_URL=postgresql://u:pw@blog-pg-z9:5432/db secret
LOST=${{project.NONE}}
KEY=two
lines
NPM=1 secret build
data on /data
pics on /pics
file /etc/a: x
blog.example.com true :0
task clean [npm run clean] at [0 3 * * *] in [] for 86400 true`, "Fill them in: LOST", "3 times", "/pics was the folder /srv/pics", "stored files stay", "Who can open it")
	check(t, all["sent"], "app Blog/production git\nport 0 web false  memory 0 cpu 0\nblocked: "+blockedSent.EN)
	check(t, all["ready"], "app Blog/production image registry.example.com/a:1\nport 0 web false  memory 0 cpu 0", "needs a sign-in", "stay closed")
	check(t, all["gone"], "app Blog/production \nport 0 web false  memory 0 cpu 0\nblocked: "+blockedNoSource.EN)
	check(t, all["lab"], "app Blog/production git https://git.example.com/acme/team/lab dev web\nport 0 web false  memory 0 cpu 0", "plain pages")
	check(t, all["typed"], "compose Blog/production compose\nport 80 web true  memory 0 cpu 0 [web]\nA=1\nt.example.com true web:80\ntask look [ls] at [*/5 * * * *] in [web] for 86400 false", "made some of its files", "no commands for it")
	if got := all["typed"].Compose.Text; strings.Contains(got, "dokploy") || !strings.Contains(got, "- default") {
		t.Errorf("compose file:\n%s", got)
	}
	check(t, all["repo"], "compose Blog/production git https://git.example.com/a/b.git main docker-compose.yml\nport 0 web false  memory 0 cpu 0", "stack for several", "asks for a network", "no commands for it")
	check(t, all["pg"], "database Blog/production template postgresql\nport 0 web false  memory 0 cpu 0\nPOSTGRES_DB=db\nPOSTGRES_USER=u\nPOSTGRES_PASSWORD=pw secret", "Its data stays")
	check(t, all["docs"], "database Blog/production template mongodb\nport 0 web false  memory 0 cpu 0\nMONGO_INITDB_ROOT_USERNAME=m\nMONGO_INITDB_ROOT_PASSWORD=pw secret", "Its data stays")
	check(t, all["lite"], "database Blog/production \nport 0 web false  memory 0 cpu 0\nblocked: "+blockedEngine("libSQL").EN)
	check(t, all["queue"], "database Old/production template valkey\nport 0 web false  memory 1024 cpu 0\nVALKEY_PASSWORD=pw secret", "It begins empty here")
}

func TestReadRefuses(t *testing.T) {
	away := httptest.NewServer(nil)
	away.Close()
	moved := false
	to := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { moved = true }))
	defer to.Close()
	answer := func(f http.HandlerFunc) string { s := httptest.NewServer(f); t.Cleanup(s.Close); return s.URL }
	for name, c := range map[string]struct {
		panel, address, key, code string
	}{
		"panel":        {"heroku", "http://x", "k", "bad_panel"},
		"no address":   {Coolify, " ", "k", "bad_address"},
		"a file":       {Coolify, "file:///etc/passwd", "k", "bad_address"},
		"a sign-in":    {Coolify, "http://a:b@x", "k", "bad_address"},
		"no key":       {Coolify, "http://x", " ", "missing_key"},
		"odd key":      {Coolify, "http://x", "a\r\nHost: b", "bad_key"},
		"away":         {Coolify, away.URL, "k", "panel_away"},
		"wrong key":    {Dokploy, answer(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(401) }), "k", "bad_key"},
		"another page": {Dokploy, answer(func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, "<html>") }), "k", "other_panel"},
		"no such page": {Coolify, answer(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(404) }), "k", "other_panel"},
		"broken":       {Coolify, answer(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(502) }), "k", "panel_away"},
		"slow": {Coolify, answer(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Retry-After", "3600")
			w.WriteHeader(429)
		}), "k", "panel_slow"},
		"leads away": {Coolify, answer(func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, to.URL, 302) }), "k", "address_moved"},
	} {
		_, err := Read(context.Background(), c.panel, c.address, c.key, nil)
		var e *core.Error
		if !errors.As(err, &e) || e.Code != c.code {
			t.Errorf("%s: %v, want %s", name, err, c.code)
		}
	}
	if moved {
		t.Error("the key went to another address")
	}
}

func TestNumbers(t *testing.T) {
	for s, want := range map[string]int{"0": 0, "": 0, "512m": 512, "512M": 512, "1.5g": 1536, "2GB": 2048, "1Gi": 1024, "536870912": 512, "524288k": 512, "20m": 64, "x": 0, "-5m": 0} {
		if got := memory(s); got != want {
			t.Errorf("memory %q: %d, want %d", s, got, want)
		}
	}
	for s, want := range map[string]int{"0": 0, "": 0, "0.5": 500, "2": 2000, "500000000": 500, "0.01": 50, "two": 0} {
		if got := cores(s); got != want {
			t.Errorf("cores %q: %d, want %d", s, got, want)
		}
	}
	for s, want := range map[string]int{"3000": 3000, "3000,80": 3000, "8080:80": 80, "": 0, "x": 0, "99999": 0} {
		if got := firstPort(s); got != want {
			t.Errorf("port %q: %d, want %d", s, got, want)
		}
	}
}

func TestKeysAndServers(t *testing.T) {
	p := newPanel(t, "Authorization", "Bearer "+goodKey, map[string]string{
		"/api/v1/projects": `[]`, "/api/v1/databases": `[{"uuid":"d1","name":"far","database_type":"standalone-redis"}]`, "/api/v1/services": `[]`,
		"/api/v1/applications": `[
			{"uuid":"a1","name":"closed","build_pack":"nixpacks","git_repository":"git@git.example.com:a/b.git","private_key_id":4},
			{"uuid":"a2","name":"image","build_pack":"dockerimage","docker_registry_image_name":"nginx","private_key_id":4}]`,
		"/api/v1/security/keys":        `[{"id":0,"private_key":"other"},{"id":4,"private_key":"-----BEGIN KEY-----\nx\n"}]`,
		"/api/v1/servers":              `[{"uuid":"s0","name":"localhost","ip":"host.docker.internal","is_coolify_host":true},{"uuid":"s1","name":"second","ip":"203.0.113.9"}]`,
		"/api/v1/servers/s1/resources": `[{"uuid":"d1","type":"standalone-redis"}]`,
	})
	r, err := Read(context.Background(), Coolify, p.URL, goodKey, nil)
	if err != nil {
		t.Fatal(err)
	}
	all := byName(r)
	if all["closed"].RepoKey != "-----BEGIN KEY-----\nx\n" || all["image"].RepoKey != "" || all["far"].Server != "second" || all["closed"].Server != "" {
		t.Errorf("servers %q %q", all["far"].Server, all["closed"].Server)
	}
	if raw, _ := json.Marshal(all["closed"]); strings.Contains(string(raw), "BEGIN KEY") {
		t.Error("the key is written down")
	}

	p = newPanel(t, "x-api-key", goodKey, map[string]string{
		"/api/project.all":                      `[{"name":"P","environments":[{"name":"production","applications":[{"applicationId":"a1","name":"closed"},{"applicationId":"a2","name":"far"}]}]}]`,
		"/api/application.one?applicationId=a1": `{"name":"closed","appName":"closed-x","sourceType":"git","customGitUrl":"git@git.example.com:a/b.git","customGitSSHKeyId":"k 1","serverId":null}`,
		"/api/application.one?applicationId=a2": `{"name":"far","appName":"far-x","sourceType":"docker","dockerImage":"nginx","serverId":"s1","server":{"name":"second"}}`,
		"/api/sshKey.one?sshKeyId=k+1":          `{"sshKeyId":"k 1","privateKey":"secret"}`,
	})
	if r, err = Read(context.Background(), Dokploy, p.URL, goodKey, nil); err != nil {
		t.Fatal(err)
	}
	if all = byName(r); all["closed"].RepoKey != "secret" || all["closed"].Server != "" || all["far"].Server != "second" {
		t.Errorf("servers %q %q", all["far"].Server, all["closed"].Server)
	}
}

func TestKeysOfACloudMachineAreNoPanel(t *testing.T) {
	_, err := Read(t.Context(), Coolify, "http://169.254.169.254", "key", nil)
	if err == nil {
		t.Fatal("asked")
	}
	for e := err; e != nil; e = errors.Unwrap(e) {
		if strings.Contains(e.Error(), "not allowed") {
			return
		}
	}
	t.Errorf("%v", err)
}
