package movein

import (
	"bytes"
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

// maker fills a real panel through its own API.
type maker struct {
	*testing.T
	base, header, value string
}

func (m maker) send(method, path string, body any) any {
	m.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		m.Fatal(err)
	}
	req, err := http.NewRequest(method, m.base+path, bytes.NewReader(raw))
	if err != nil {
		m.Fatal(err)
	}
	req.Header.Set(m.header, m.value)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		m.Fatal(err)
	}
	defer res.Body.Close()
	text, _ := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if res.StatusCode >= 300 {
		m.Fatalf("%s %s: %d %.1500s", method, path, res.StatusCode, text)
	}
	var out any
	if err := json.Unmarshal(text, &out); err != nil {
		m.Logf("%s %s: %.300s", method, path, text)
	}
	return out
}

// pick follows keys and positions into an answer, "" when there is nothing.
func pick(v any, path ...any) string {
	for _, p := range path {
		switch p := p.(type) {
		case string:
			m, _ := v.(map[string]any)
			v = m[p]
		case int:
			l, _ := v.([]any)
			if p >= len(l) {
				return ""
			}
			v = l[p]
		}
	}
	s, _ := v.(string)
	return s
}

const (
	realCompose  = "services:\n  web:\n    image: traefik/whoami:v1.11\n    ports: ['80']\n    volumes: ['kept:/kept']\nvolumes:\n  kept:\n"
	realPassword = "only-for-this-test-7"
)

func (m maker) coolify() (host string) {
	server := pick(m.send("GET", "/servers", nil), 0, "uuid")
	project := pick(m.send("POST", "/projects", map[string]any{"name": "Shop"}), "uuid")
	with := func(more map[string]any) map[string]any {
		out := map[string]any{"server_uuid": server, "project_uuid": project, "environment_name": "production", "instant_deploy": false}
		for k, v := range more {
			out[k] = v
		}
		return out
	}
	db := pick(m.send("POST", "/databases/postgresql", with(map[string]any{"name": "Shop data", "image": "postgres:17-alpine",
		"postgres_user": "shop", "postgres_password": realPassword, "postgres_db": "goods", "instant_deploy": true})), "uuid")
	if db == "" {
		db = pick(m.send("GET", "/databases", nil), 0, "uuid")
	}
	blog := pick(m.send("POST", "/applications/dockerimage", with(map[string]any{"name": "Blog", "docker_registry_image_name": "traefik/whoami",
		"docker_registry_image_tag": "v1.11", "ports_exposes": "80", "domains": "https://blog.example.com"})), "uuid")
	for k, v := range map[string]string{"DATABASE_URL": "postgres://shop:" + realPassword + "@" + db + ":5432/goods", "GREETING": "hello there"} {
		m.send("POST", "/applications/"+blog+"/envs", map[string]any{"key": k, "value": v})
	}
	m.send("POST", "/applications/"+blog+"/storages", map[string]any{"type": "persistent", "name": "content", "mount_path": "/var/lib/blog"})
	m.send("POST", "/applications/public", with(map[string]any{"name": "Site", "git_repository": "https://github.com/octocat/Hello-World",
		"git_branch": "master", "build_pack": "nixpacks", "ports_exposes": "3000"}))
	m.send("POST", "/services", with(map[string]any{"name": "Tools", "docker_compose_raw": base64.StdEncoding.EncodeToString([]byte(realCompose))}))
	m.send("POST", "/applications/"+blog+"/scheduled-tasks", map[string]any{"name": "Look", "command": "/whoami --help", "frequency": "daily", "timeout": 120, "enabled": true})
	for _, s := range m.send("GET", "/services", nil).([]any) {
		m.send("POST", "/services/"+pick(s, "uuid")+"/scheduled-tasks", map[string]any{"name": "Look in", "command": "/whoami --help", "frequency": "*/5 * * * *", "container": "web", "enabled": false})
	}
	return db
}

func (m maker) dokploy() (host string) {
	m.send("POST", "/project.create", map[string]any{"name": "Shop"})
	place := pick(m.send("GET", "/project.all", nil), 0, "environments", 0, "environmentId")
	find := func(kind, id, name string) string {
		all, _ := m.send("GET", "/environment.one?"+url.Values{"environmentId": {place}}.Encode(), nil).(map[string]any)
		list, _ := all[kind].([]any)
		for _, x := range list {
			if pick(x, "name") == name {
				return pick(x, id)
			}
		}
		m.Fatalf("%s %s is not there", kind, name)
		return ""
	}
	m.send("POST", "/postgres.create", map[string]any{"name": "Shop data", "environmentId": place, "databaseName": "goods", "databaseUser": "shop",
		"databasePassword": realPassword, "dockerImage": "postgres:17-alpine", "appName": "shop-data"})
	db := find("postgres", "postgresId", "Shop data")
	m.send("POST", "/postgres.deploy", map[string]any{"postgresId": db})
	host = pick(m.send("GET", "/postgres.one?"+url.Values{"postgresId": {db}}.Encode(), nil), "appName")

	m.send("POST", "/application.create", map[string]any{"name": "Blog", "environmentId": place})
	blog := find("applications", "applicationId", "Blog")
	m.send("POST", "/application.saveDockerProvider", map[string]any{"applicationId": blog, "dockerImage": "traefik/whoami:v1.11", "username": nil, "password": nil, "registryUrl": nil})
	m.send("POST", "/application.saveEnvironment", map[string]any{"applicationId": blog, "buildArgs": nil, "buildSecrets": nil, "createEnvFile": false,
		"env": "DATABASE_URL=postgres://shop:" + realPassword + "@" + host + ":5432/goods\nGREETING=\"hello there\""})
	m.send("POST", "/mounts.create", map[string]any{"type": "volume", "volumeName": "content", "mountPath": "/var/lib/blog", "serviceId": blog, "serviceType": "application"})
	m.send("POST", "/domain.create", map[string]any{"host": "blog.example.com", "applicationId": blog, "port": 80, "path": "/", "https": true, "certificateType": "none"})
	m.send("POST", "/application.create", map[string]any{"name": "Site", "environmentId": place})
	m.send("POST", "/application.saveGitProvider", map[string]any{"applicationId": find("applications", "applicationId", "Site"),
		"customGitUrl": "https://github.com/octocat/Hello-World", "customGitBranch": "master", "customGitBuildPath": "/", "watchPaths": nil, "enableSubmodules": false})
	m.send("POST", "/compose.create", map[string]any{"name": "Tools", "environmentId": place, "composeType": "docker-compose", "sourceType": "raw", "composeFile": realCompose})
	tools := find("compose", "composeId", "Tools")
	m.send("POST", "/compose.update", map[string]any{"composeId": tools, "sourceType": "raw", "composeFile": realCompose})
	m.send("POST", "/schedule.create", map[string]any{"name": "Look", "command": "/whoami --help", "cronExpression": "0 0 * * *", "shellType": "sh", "scheduleType": "application", "applicationId": blog, "enabled": true})
	m.send("POST", "/schedule.create", map[string]any{"name": "Look in", "command": "/whoami --help", "cronExpression": "*/5 * * * *", "shellType": "sh", "scheduleType": "compose", "composeId": tools, "serviceName": "web", "enabled": false})
	return host
}

// TestRealPanel reads a real panel, and brings the data of its database along with the commands that people get to see.
func TestRealPanel(t *testing.T) {
	which := os.Getenv("GOCKER_MOVEIN_TEST")
	if which == "" {
		t.Skip("set GOCKER_MOVEIN_TEST to coolify or dokploy, and GOCKER_MOVEIN_URL and GOCKER_MOVEIN_KEY, for a fresh panel on this machine")
	}
	at, key := os.Getenv("GOCKER_MOVEIN_URL"), os.Getenv("GOCKER_MOVEIN_KEY")
	fill := cmp.Or(os.Getenv("GOCKER_MOVEIN_FILL"), key) // a key that may also write
	var host string
	if which == Coolify {
		host = maker{t, at + "/api/v1", "Authorization", "Bearer " + fill}.coolify()
	} else {
		host = maker{t, at + "/api", "x-api-key", fill}.dokploy()
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	r, err := Read(ctx, which, at+"/dashboard", key, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range r.Notes {
		t.Errorf("note about all: %s", n.EN)
	}
	items := byName(r)
	for _, i := range r.Items {
		t.Logf("%s (%s)\n%s", i.Name, i.Host, brief(i))
		for _, n := range i.Notes {
			t.Logf("  note: %s", n.EN)
		}
	}
	if len(r.Items) != 4 {
		t.Errorf("%d items", len(r.Items))
	}
	for name, lines := range map[string][]string{
		"Shop data": {"database Shop/production template postgresql", "POSTGRES_DB=goods", "POSTGRES_USER=shop", "POSTGRES_PASSWORD=" + realPassword + " secret"},
		"Blog": {"app Shop/production image traefik/whoami:v1.11", "port 80 web true", "DATABASE_URL=postgres://shop:" + realPassword + "@" + host + ":5432/goods secret",
			"GREETING=hello there", " on /var/lib/blog", "blog.example.com true"},
		"Site":  {"app Shop/production git https://github.com/octocat/Hello-World master"},
		"Tools": {"compose Shop/production compose"},
	} {
		got := brief(items[name])
		for _, line := range lines {
			if !strings.Contains(got+"\n", line) {
				t.Errorf("%s has no %q:\n%s", name, line, got)
			}
		}
	}
	daily := map[string]string{Coolify: "@daily] in [] for 120", Dokploy: "0 0 * * *] in [] for 86400"}[which]
	if got := brief(items["Blog"]); !strings.Contains(got, "task Look [/whoami --help] at ["+daily+" true") {
		t.Errorf("the scheduled task of the app:\n%s", got)
	}
	if got := brief(items["Tools"]); !strings.Contains(got, "task Look in [/whoami --help] at [*/5 * * * *] in [web] for ") || !strings.HasSuffix(got, " false") {
		t.Errorf("the scheduled task of the project:\n%s", got)
	}
	if text := items["Tools"].Compose.Text; !strings.Contains(text, "traefik/whoami:v1.11") || !strings.Contains(text, "/kept") {
		t.Errorf("compose text:\n%s", text)
	}
	if items["Shop data"].Host != host || host == "" {
		t.Fatalf("the database is called %q, not %q", items["Shop data"].Host, host)
	}
	if _, err := Read(ctx, which, at, "3|wrong", nil); err == nil || !strings.Contains(err.Error(), "bad_key") {
		t.Errorf("a wrong key: %v", err)
	}

	if spent := os.Getenv("GOCKER_MOVEIN_SPENT"); spent != "" { // a key that may not ask any more
		if _, err := Read(ctx, which, at, spent, nil); err == nil || !strings.Contains(err.Error(), "panel_slow") {
			t.Errorf("a key without requests left: %v", err)
		}
	}

	run := func(cmd string) string {
		t.Helper()
		out, err := exec.CommandContext(ctx, "bash", "-ec", cmd).CombinedOutput()
		if err != nil {
			t.Fatalf("%s\n%v\n%s", cmd, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	t.Chdir(t.TempDir())
	const mark = "dev.gocker.app=movein-test"
	steps := items["Shop data"].Steps("shop-data", "label="+mark)
	if len(steps) != 2 {
		t.Fatalf("steps %+v", steps)
	}
	ready := func(find string) string {
		t.Helper()
		for ctx.Err() == nil {
			if id := run(find); id != "" && exec.CommandContext(ctx, "docker", "exec", id, "pg_isready", "-h", "127.0.0.1", "-U", "shop", "-d", "goods").Run() == nil {
				return id
			}
			time.Sleep(time.Second)
		}
		t.Fatal("the database did not start: " + run("docker ps -a"))
		return ""
	}
	there := ready(`docker ps -q --filter 'name=` + host + `' | head -n 1`)
	run("docker exec " + there + ` psql -U shop -d goods -c "CREATE TABLE goods (name text)" -c "INSERT INTO goods VALUES ('two apples')"`)
	run("docker run -d --name movein-here --label " + mark + " -e POSTGRES_USER=shop -e POSTGRES_DB=goods -e POSTGRES_PASSWORD=" + realPassword + " postgres:18-alpine")
	t.Cleanup(func() { _ = exec.Command("docker", "rm", "-fv", "movein-here").Run() })
	here := ready("docker ps -q --filter label=" + mark)
	for _, s := range steps {
		t.Logf("%s\n%s", s.Title.EN, s.Command)
		run(s.Command)
	}
	if got := run("docker exec " + here + ` psql -U shop -d goods -Atc "SELECT name FROM goods"`); got != "two apples" {
		t.Errorf("the new database holds %q", got)
	}
}
