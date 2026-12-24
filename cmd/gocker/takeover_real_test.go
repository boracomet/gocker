package main

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"io/fs"
	"maps"
	"math/big"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/boracomet/gocker/internal/config"
)

const (
	oldPassword = "only-for-this-test-7"
	oldCompose  = "services:\n  web:\n    image: nginx:alpine\n    volumes:\n      - kept:/kept\n      - ./pages:/usr/share/nginx/html\nvolumes:\n  kept:\n"
	oldCode     = "https://github.com/crccheck/docker-hello-world" // a Dockerfile with a small web server, built in seconds
	oldBranch   = "master"

	safeName = "safe.example.test" // the only name with a certificate
)

// What visitors see under each name.
var oldPages = map[string]string{
	"blog.example.test":  "two apples from the blog",
	"site.example.test":  "Hello World",
	"tools.example.test": "three pears from the tools",
}

// oldPanel is a real Coolify or Dokploy on this machine.
type oldPanel struct {
	*testing.T
	which, at           string
	base, header, value string
	hosts               map[string]string // name of an app → what the names of its containers contain
	cert                m                 // as its web server writes one down
	rawCert             []byte
}

func (o *oldPanel) send(method, path string, body any) any {
	o.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		o.Fatal(err)
	}
	req, err := http.NewRequest(method, o.base+path, bytes.NewReader(raw))
	if err != nil {
		o.Fatal(err)
	}
	req.Header.Set(o.header, o.value)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	res, err := (&http.Client{Timeout: 5 * time.Minute}).Do(req)
	if err != nil {
		o.Fatal(err)
	}
	defer res.Body.Close()
	text, _ := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if res.StatusCode >= 300 {
		o.Fatalf("%s %s: %d %.1500s", method, path, res.StatusCode, text)
	}
	var out any
	_ = json.Unmarshal(text, &out) // some answers are empty
	return out
}

// dig follows keys and positions into an answer, "" when there is nothing.
func dig(v any, path ...any) string {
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

// sh runs a command on this machine and returns what it prints.
func (o *oldPanel) sh(name string, args ...string) string {
	o.Helper()
	var said bytes.Buffer
	c := exec.Command(name, args...)
	c.Stderr = &said
	out, err := c.Output()
	if err != nil {
		o.Fatalf("%s %v: %v: %.2000s", name, args, err, said.String())
	}
	return strings.TrimSpace(string(out))
}

func (o *oldPanel) fillCoolify() {
	server := dig(o.send("GET", "/servers", nil), 0, "uuid")
	project := dig(o.send("POST", "/projects", m{"name": "Shop"}), "uuid")
	create := func(path, name string, more m) string {
		o.Helper()
		in := m{"server_uuid": server, "project_uuid": project, "environment_name": "production", "name": name}
		maps.Copy(in, more)
		id := dig(o.send("POST", path, in), "uuid")
		if id == "" {
			o.Fatalf("Coolify gives %s no name", name)
		}
		o.hosts[name] = id
		return id
	}
	db := create("/databases/postgresql", "Shop data", m{"image": "postgres:17-alpine", "postgres_user": "shop", "postgres_password": oldPassword, "postgres_db": "goods", "instant_deploy": true})
	cache := create("/databases/redis", "Shop cache", m{"image": "redis:7-alpine", "redis_password": oldPassword, "instant_deploy": true})

	blog := create("/applications/dockerimage", "Blog", m{"docker_registry_image_name": "nginx", "docker_registry_image_tag": "alpine", "ports_exposes": "80",
		"domains": "http://blog.example.test,https://" + safeName, "instant_deploy": false})
	for k, v := range map[string]string{"DATABASE_URL": "postgres://shop:" + oldPassword + "@" + db + ":5432/goods", "REDIS_URL": "redis://default:" + oldPassword + "@" + cache + ":6379/0", "GREETING": "hello there"} {
		o.send("POST", "/applications/"+blog+"/envs", m{"key": k, "value": v})
	}
	o.send("POST", "/applications/"+blog+"/storages", m{"type": "persistent", "name": "content", "mount_path": "/usr/share/nginx/html"})
	o.send("POST", "/applications/"+blog+"/start", nil)

	site := create("/applications/public", "Site", m{"git_repository": oldCode, "git_branch": oldBranch, "build_pack": "dockerfile", "ports_exposes": "8000",
		"domains": "http://site.example.test", "instant_deploy": false})
	o.send("POST", "/applications/"+site+"/start", nil)

	tools := create("/services", "Tools", m{"docker_compose_raw": base64.StdEncoding.EncodeToString([]byte(oldCompose)), "instant_deploy": false,
		"urls": []m{{"name": "web", "url": "http://tools.example.test"}}})
	o.send("POST", "/services/"+tools+"/start", nil)
}

func (o *oldPanel) fillDokploy() {
	o.send("POST", "/project.create", m{"name": "Shop"})
	place := dig(o.send("GET", "/project.all", nil), 0, "environments", 0, "environmentId")
	// find returns the ID of something that was just made, and notes what its containers are called.
	find := func(list, kind, name string) string {
		o.Helper()
		all, _ := o.send("GET", "/environment.one?"+url.Values{"environmentId": {place}}.Encode(), nil).(map[string]any)
		there, _ := all[list].([]any)
		for _, x := range there {
			if dig(x, "name") == name {
				id := dig(x, kind+"Id")
				o.hosts[name] = dig(o.send("GET", "/"+kind+".one?"+url.Values{kind + "Id": {id}}.Encode(), nil), "appName")
				return id
			}
		}
		o.Fatalf("%s is not there", name)
		return ""
	}
	o.send("POST", "/postgres.create", m{"name": "Shop data", "environmentId": place, "databaseName": "goods", "databaseUser": "shop",
		"databasePassword": oldPassword, "dockerImage": "postgres:17-alpine", "appName": "shop-data"})
	o.send("POST", "/postgres.deploy", m{"postgresId": find("postgres", "postgres", "Shop data")})
	o.send("POST", "/redis.create", m{"name": "Shop cache", "environmentId": place, "databasePassword": oldPassword, "dockerImage": "redis:7-alpine", "appName": "shop-cache"})
	o.send("POST", "/redis.deploy", m{"redisId": find("redis", "redis", "Shop cache")})

	o.send("POST", "/application.create", m{"name": "Blog", "environmentId": place})
	blog := find("applications", "application", "Blog")
	o.send("POST", "/application.saveDockerProvider", m{"applicationId": blog, "dockerImage": "nginx:alpine", "username": nil, "password": nil, "registryUrl": nil})
	o.send("POST", "/application.saveEnvironment", m{"applicationId": blog, "buildArgs": nil, "buildSecrets": nil, "createEnvFile": false,
		"env": "DATABASE_URL=postgres://shop:" + oldPassword + "@" + o.hosts["Shop data"] + ":5432/goods\nREDIS_URL=redis://default:" + oldPassword + "@" + o.hosts["Shop cache"] + ":6379/0\nGREETING=\"hello there\""})
	o.send("POST", "/mounts.create", m{"type": "volume", "volumeName": "content", "mountPath": "/usr/share/nginx/html", "serviceId": blog, "serviceType": "application"})
	o.send("POST", "/domain.create", m{"host": "blog.example.test", "applicationId": blog, "port": 80, "path": "/", "https": false, "certificateType": "none"})
	o.send("POST", "/domain.create", m{"host": safeName, "applicationId": blog, "port": 80, "path": "/", "https": true, "certificateType": "none"})
	o.send("POST", "/application.deploy", m{"applicationId": blog})

	o.send("POST", "/application.create", m{"name": "Site", "environmentId": place})
	site := find("applications", "application", "Site")
	o.send("POST", "/application.saveGitProvider", m{"applicationId": site, "customGitUrl": oldCode, "customGitBranch": oldBranch, "customGitBuildPath": "/", "watchPaths": []string{}, "enableSubmodules": false})
	o.send("POST", "/application.saveBuildType", m{"applicationId": site, "buildType": "dockerfile", "dockerfile": "Dockerfile", "dockerContextPath": nil, "dockerBuildStage": nil,
		"herokuVersion": nil, "railpackVersion": nil, "publishDirectory": nil})
	o.send("POST", "/domain.create", m{"host": "site.example.test", "applicationId": site, "port": 8000, "path": "/", "https": false, "certificateType": "none"})
	o.send("POST", "/application.deploy", m{"applicationId": site})

	o.send("POST", "/compose.create", m{"name": "Tools", "environmentId": place, "composeType": "docker-compose", "sourceType": "raw", "composeFile": oldCompose})
	tools := find("compose", "compose", "Tools")
	o.send("POST", "/compose.update", m{"composeId": tools, "sourceType": "raw", "composeFile": oldCompose})
	o.send("POST", "/domain.create", m{"host": "tools.example.test", "composeId": tools, "serviceName": "web", "domainType": "compose", "port": 80, "path": "/", "https": false, "certificateType": "none"})
	o.send("POST", "/compose.deploy", m{"composeId": tools})
}

// container is the running one of an app in the old panel.
func (o *oldPanel) container(name string) string {
	o.Helper()
	id := ""
	eventually(o.T, "a container of "+name+" in the old panel", 10*time.Minute, func() bool {
		var ids []string
		for l := range strings.Lines(o.sh("docker", "ps", "--no-trunc", "--filter", "name="+o.hosts[name], "--format", `{{.ID}} {{.Label "dev.gocker.managed"}}`)) {
			if f := strings.Fields(l); len(f) == 1 {
				ids = append(ids, f[0])
			}
		}
		if len(ids) == 1 {
			id = ids[0]
		}
		return id != ""
	})
	return id
}

// visit asks whoever has port 80 of this machine for the first page under a name.
func visit(host string) (int, string) {
	req, _ := http.NewRequest("GET", "http://127.0.0.1:80/", nil)
	req.Host = host
	c := http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{DisableKeepAlives: true}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, err := c.Do(req)
	if err != nil {
		return 0, err.Error()
	}
	defer res.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	return res.StatusCode, string(body)
}

func (o *oldPanel) sitesAnswer(when string, limit time.Duration) {
	o.Helper()
	for host, want := range oldPages {
		var code int
		var body string
		if !soon(limit, func() bool { code, body = visit(host); return code == 200 && strings.Contains(body, want) }) {
			o.Fatalf("%s %s answers %d: %.300s", when, host, code, body)
		}
	}
}

func soon(limit time.Duration, ok func() bool) bool {
	for end := time.Now().Add(limit); ; time.Sleep(200 * time.Millisecond) {
		if ok() {
			return true
		}
		if time.Now().After(end) {
			return false
		}
	}
}

// The files that have to come along, as somebody sees them who looks closely.
const (
	putBlog = `cd /usr/share/nginx/html && echo 'two apples from the blog' > index.html && chmod 644 index.html && echo precious > kept.txt &&
		chown 1234:4321 kept.txt && chmod 640 kept.txt && touch -t 202001020304.05 kept.txt && ln -sf kept.txt link`
	lookBlog = `cd /usr/share/nginx/html && cat kept.txt index.html && readlink link && stat -c '%n %u:%g %a %Y' kept.txt index.html`
	putTools = `mkdir -p /kept/deep && echo 'very old' > /kept/deep/file && chown -R 1234:4321 /kept/deep && chmod 600 /kept/deep/file && touch -t 202001020304.05 /kept/deep/file &&
		echo 'three pears from the tools' > /usr/share/nginx/html/index.html && chmod 644 /usr/share/nginx/html/index.html`
	lookTools = `cat /kept/deep/file /usr/share/nginx/html/index.html && stat -c '%n %u:%g %a %Y' /kept/deep /kept/deep/file /usr/share/nginx/html/index.html`
)

// goods is what the databases answer to somebody in the same place as an app, who uses its variables.
func (o *oldPanel) goods(app string) (rows, key string) {
	o.Helper()
	env := map[string]string{}
	var list []string
	if err := json.Unmarshal([]byte(o.sh("docker", "inspect", "-f", "{{json .Config.Env}}", app)), &list); err != nil {
		o.Fatal(err)
	}
	for _, l := range list {
		k, v, _ := strings.Cut(l, "=")
		env[k] = v
	}
	if env["GREETING"] != "hello there" {
		o.Errorf("the variable GREETING is %q", env["GREETING"])
	}
	// A new database needs a moment until it lets anybody in.
	ask := func(args ...string) string {
		o.Helper()
		var out []byte
		if !soon(90*time.Second, func() bool {
			var err error
			out, err = exec.Command("docker", append([]string{"run", "--rm", "--network", "container:" + app}, args...)...).CombinedOutput()
			return err == nil
		}) {
			o.Fatalf("%s does not reach its database: %s", args[0], out)
		}
		return strings.TrimSpace(string(out))
	}
	return ask("postgres:17-alpine", "psql", env["DATABASE_URL"], "-Atc", "SELECT name FROM goods ORDER BY name"),
		ask("redis:7-alpine", "redis-cli", "--no-auth-warning", "-u", env["REDIS_URL"], "GET", "fruit")
}

// putData gives every app something to lose.
func (o *oldPanel) putData() {
	o.Helper()
	o.sh("docker", "exec", o.container("Blog"), "sh", "-ec", putBlog)
	o.sh("docker", "exec", o.container("Tools"), "sh", "-ec", putTools)
	db := o.container("Shop data")
	eventually(o.T, "the database of the old panel", 3*time.Minute, func() bool {
		return exec.Command("docker", "exec", db, "pg_isready", "-h", "127.0.0.1", "-U", "shop", "-d", "goods").Run() == nil
	})
	o.sh("docker", "exec", db, "psql", "-U", "shop", "-d", "goods", "-c", "CREATE TABLE goods (name text)", "-c", "INSERT INTO goods VALUES ('two apples')")
	if got := o.sh("docker", "exec", "-e", "REDISCLI_AUTH="+oldPassword, o.container("Shop cache"), "redis-cli", "SET", "fruit", "a pear"); got != "OK" {
		o.Fatalf("Redis says %q", got)
	}
	o.unharmed("before anything happened")
}

// unharmed looks at everything through the old panel: web server, apps, files and databases.
func (o *oldPanel) unharmed(when string) {
	o.Helper()
	o.sitesAnswer(when, 5*time.Minute)
	if rows, key := o.goods(o.container("Blog")); rows != "two apples" || key != "a pear" {
		o.Errorf("%s the old databases hold %q and %q", when, rows, key)
	}
	eventually(o.T, "the old panel itself "+when, 5*time.Minute, func() bool {
		res, err := http.Get(o.at + "/api/health")
		return err == nil && res.Body.Close() == nil && res.StatusCode == 200
	})
}

// everything is what runs on the machine without us: restart policies of containers, replicas of services.
func (o *oldPanel) everything() map[string]string {
	o.Helper()
	out := map[string]string{}
	for l := range strings.Lines(o.sh("docker", "ps", "--format", `{{.Names}}|{{.Label "dev.gocker.managed"}}|{{.Label "com.docker.swarm.service.name"}}`)) {
		if name, rest, _ := strings.Cut(strings.TrimSpace(l), "|"); rest == "|" {
			out[name] = o.policy(name)
		}
	}
	if o.which == "dokploy" {
		for l := range strings.Lines(o.sh("docker", "service", "ls", "--format", "{{.Name}}|{{.Replicas}}")) {
			name, replicas, _ := strings.Cut(strings.TrimSpace(l), "|")
			out["service "+name] = replicas
		}
	}
	// What the panels start for a moment has no policy.
	maps.DeleteFunc(out, func(_, v string) bool { return v == "" || v == "no" })
	return out
}

func (o *oldPanel) policy(name string) string {
	out, err := exec.Command("docker", "inspect", "-f", "{{.HostConfig.RestartPolicy.Name}}", name).Output()
	if err != nil { // it has just ended
		return ""
	}
	return strings.TrimSpace(string(out))
}

func (o *oldPanel) asBefore(when string, before map[string]string) {
	o.Helper()
	var now map[string]string
	if !soon(4*time.Minute, func() bool { now = o.everything(); return maps.Equal(now, before) }) {
		o.Errorf("%s other things run than before:\n%v\nbefore:\n%v", when, now, before)
	}
}

// front is the web server of the old panel.
func (o *oldPanel) front() string {
	return map[string]string{"coolify": "coolify-proxy", "dokploy": "dokploy-traefik"}[o.which]
}

// atRest makes sure that nothing of the old apps and their web server runs or could start by itself.
func (o *oldPanel) atRest(before map[string]string) {
	o.Helper()
	for name := range before {
		service, isService := strings.CutPrefix(name, "service ")
		wanted := name == o.front()
		for _, host := range o.hosts {
			wanted = wanted || strings.Contains(name, host)
		}
		state := ""
		if isService {
			state = o.sh("docker", "service", "inspect", "-f", "{{json .Spec.Mode}}", service)
		} else {
			state = strings.TrimPrefix(o.sh("docker", "inspect", "-f", "{{.State.Running}} {{.HostConfig.RestartPolicy.Name}}", name), "false ")
		}
		if resting := state == "no" || state == `{"Replicated":{"Replicas":0}}`; !resting && wanted {
			o.Errorf("%s of the old panel is not at rest: %s", name, state)
		} else if !resting {
			o.Logf("%s of the old panel goes on: %s", name, state)
		}
	}
	for name, host := range o.hosts {
		for l := range strings.Lines(o.sh("docker", "ps", "--filter", "name="+host, "--format", `{{.Names}} {{.Label "dev.gocker.managed"}}`)) {
			if len(strings.Fields(l)) == 1 {
				o.Errorf("%s still runs in the old panel: %s", name, l)
			}
		}
	}
}

// keys are the API keys of the old panel, and whether its API is open at all.
func (o *oldPanel) keys() string {
	o.Helper()
	db, ask := "coolify-db", "SELECT id::text FROM personal_access_tokens UNION ALL SELECT 'open ' || is_api_enabled::text FROM instance_settings ORDER BY 1"
	if o.which == "dokploy" {
		db, ask = o.sh("docker", "ps", "-q", "--filter", "label=com.docker.swarm.service.name=dokploy-postgres"), "SELECT id FROM apikey ORDER BY 1"
	}
	return o.sh("docker", "exec", db, "sh", "-c", `psql -U "$POSTGRES_USER" -d "$POSTGRES_DB" -Atc "`+ask+`"`)
}

// folders are the places on the disk where the old apps keep their data.
func (o *oldPanel) folders(names ...string) (out []string) {
	o.Helper()
	for _, name := range names {
		var mounts []struct{ Type, Source string }
		if err := json.Unmarshal([]byte(o.sh("docker", "inspect", "-f", "{{json .Mounts}}", o.container(name))), &mounts); err != nil {
			o.Fatal(err)
		}
		for _, v := range mounts {
			if st, err := os.Stat(v.Source); err == nil && st.IsDir() && (v.Type == "volume" || v.Type == "bind") {
				out = append(out, v.Source)
			}
		}
	}
	return out
}

// prints is one number for each folder, with names, contents, owners, rights and times of all that is in it.
func (o *oldPanel) prints(folders []string) map[string]string {
	o.Helper()
	out := map[string]string{}
	for _, f := range folders {
		out[f] = o.sh("bash", "-o", "pipefail", "-ec", `tar --sort=name --numeric-owner -C "$1" -cf - . | sha256sum`, "bash", f)
	}
	return out
}

// makeCertificate stands in for the certificate that the web server of the old panel would have for a real name.
func (o *oldPanel) makeCertificate() {
	o.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		o.Fatal(err)
	}
	like := &x509.Certificate{SerialNumber: big.NewInt(7), Subject: pkix.Name{CommonName: safeName}, DNSNames: []string{safeName}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(60 * 24 * time.Hour)}
	raw, err := x509.CreateCertificate(rand.Reader, like, like, &key.PublicKey, key)
	if err != nil {
		o.Fatal(err)
	}
	der, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		o.Fatal(err)
	}
	o.rawCert, o.cert = raw, m{"domain": m{"main": safeName}, "Store": "default",
		"certificate": pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: raw}), "key": pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: der})}
}

// putCertificate writes it into the file of that web server, which may have replaced the file since the last time.
func (o *oldPanel) putCertificate() {
	o.Helper()
	file := map[string]string{"coolify": "/data/coolify/proxy/acme.json", "dokploy": "/etc/dokploy/traefik/dynamic/acme.json"}[o.which]
	all := map[string]m{}
	b, err := os.ReadFile(file)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		o.Fatal(err)
	}
	if len(bytes.TrimSpace(b)) > 0 {
		if err := json.Unmarshal(b, &all); err != nil {
			o.Fatalf("%s: %v", file, err)
		}
	}
	if all["letsencrypt"] == nil {
		all["letsencrypt"] = m{"Account": nil}
	}
	all["letsencrypt"]["Certificates"] = []m{o.cert}
	if err := os.WriteFile(file, must(json.Marshal(all)), 0o600); err != nil {
		o.Fatal(err)
	}
}

// newcomer is a Gocker that was started as a program of its own.
type newcomer struct {
	*testing.T
	exe, log string
	cfg      config.Config
	cmd      *exec.Cmd
	ended    chan error
	b        *browser
}

func (g *newcomer) command(args ...string) *exec.Cmd {
	c := exec.Command(g.exe, args...)
	c.Env = append(os.Environ(), "GOCKER_DATA="+g.cfg.DataDir, "GOCKER_ADDR="+g.cfg.PanelAddr, "GOCKER_HTTP="+g.cfg.HTTPAddr, "GOCKER_HTTPS="+g.cfg.HTTPSAddr, "GOCKER_DB=", "GOCKER_SECRET=")
	return c
}

func (g *newcomer) start() {
	g.Helper()
	log, err := os.OpenFile(g.log, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		g.Fatal(err)
	}
	defer log.Close()
	g.cmd, g.ended = g.command("serve"), make(chan error, 1)
	g.cmd.Stdout, g.cmd.Stderr = log, log
	if err := g.cmd.Start(); err != nil {
		g.Fatal(err)
	}
	cmd, ended := g.cmd, g.ended
	go func() { ended <- cmd.Wait() }()
	eventually(g.T, "the panel to answer", time.Minute, func() bool {
		res, err := http.Get("http://" + g.cfg.PanelAddr + "/healthz")
		return err == nil && res.Body.Close() == nil && res.StatusCode == 200
	})
}

// end sends a signal and waits. The program may already be gone.
func (g *newcomer) end(how os.Signal) {
	_ = g.cmd.Process.Signal(how)
	select {
	case err := <-g.ended:
		g.ended <- err
	case <-time.After(time.Minute):
		_ = g.cmd.Process.Kill()
		g.Error("Gocker does not stop")
	}
}

func (g *newcomer) signUp() {
	g.Helper()
	out, err := g.command("setup-token").CombinedOutput()
	code := regexp.MustCompile(`token=(\S+)`).FindSubmatch(out)
	if err != nil || code == nil {
		g.Fatalf("no setup code: %v", err)
	}
	g.b = newBrowser(g.T, g.cfg.PanelAddr)
	g.b.c.Timeout = 5 * time.Minute // the old panel is asked for everything while somebody waits
	g.b.call("POST", "/setup", m{"token": string(code[1]), "name": "Ada", "email": "owner@example.com", "password": e2ePassword, "locale": "en"}, nil, 200)
}

type said struct{ EN string }

type takingOver struct {
	Panel, Phase     string
	Keep             []string // what of the old folder must not be deleted
	DownFrom, DownTo int64
	Error            *said
	Items            []struct {
		ID, Kind, Name, AppID, Status string
		Error                         *said
		Notes                         []said
		Domains                       []struct {
			Host string
			OK   *bool
		}
	}
	Commands []struct {
		Title   said
		Command string
	}
}

func (st takingOver) String() string {
	var b strings.Builder
	b.WriteString(st.Phase)
	if st.Error != nil {
		b.WriteString(": " + st.Error.EN)
	}
	for _, i := range st.Items {
		b.WriteString("\n  " + i.Name + " (" + i.Kind + "): " + i.Status)
		if i.Error != nil {
			b.WriteString(": " + i.Error.EN)
		}
		for _, n := range i.Notes {
			b.WriteString("\n    note: " + n.EN)
		}
		for _, d := range i.Domains {
			b.WriteString("\n    " + d.Host)
			if d.OK != nil && !*d.OK {
				b.WriteString(" does not answer")
			}
		}
	}
	return b.String()
}

func (st takingOver) has(status ...string) bool {
	for _, i := range st.Items {
		if slices.Contains(status, i.Status) {
			return true
		}
	}
	return false
}

func (g *newcomer) state() (st takingOver) {
	g.Helper()
	var out struct{ State *takingOver }
	g.b.call("GET", "/takeover", nil, &out, 200)
	if out.State != nil {
		st = *out.State
	}
	return st
}

// follow waits until the conversion has come to one of the phases, and says how long each took.
func (g *newcomer) follow(limit time.Duration, phases ...string) takingOver {
	g.Helper()
	var st takingOver
	last, since := "", time.Now()
	for end := since.Add(limit); ; time.Sleep(150 * time.Millisecond) {
		if st = g.state(); st.Phase != last {
			if last != "" {
				g.Logf("%s took %v", last, time.Since(since).Round(100*time.Millisecond))
			}
			last, since = st.Phase, time.Now()
		}
		if slices.Contains(phases, st.Phase) {
			return st
		}
		over := slices.Contains([]string{"asking", "live", "done", "returned", "failed"}, st.Phase)
		if over || time.Now().After(end) {
			g.Fatalf("waited for %v, but it is %v", phases, st)
		}
	}
}

func (g *newcomer) confirmed(path string, in any, out any) {
	g.Helper()
	g.b.call("POST", "/auth/confirm", m{"password": e2ePassword}, nil, 200)
	g.b.call("POST", path, in, out, 200)
}

// ours is the running container of an app here.
func (o *oldPanel) ours(app, service string) string {
	o.Helper()
	args := []string{"ps", "-q", "--no-trunc", "--filter", "label=dev.gocker.app=" + app}
	if service != "" {
		args = append(args, "--filter", "label=dev.gocker.service="+service)
	}
	ids := strings.Fields(o.sh("docker", args...))
	if len(ids) != 1 {
		o.Fatalf("%d containers of the app %s run here", len(ids), app)
	}
	return ids[0]
}

// watch visits every site all the time and says afterwards how long each was away.
func watch(t *testing.T) (stop func()) {
	over := make(chan struct{})
	var all sync.WaitGroup
	for host, want := range oldPages {
		all.Go(func() {
			good, worst := time.Now(), time.Duration(0)
			for {
				if code, body := visit(host); code == 200 && strings.Contains(body, want) {
					worst, good = max(worst, time.Since(good)), time.Now()
				}
				select {
				case <-over:
					t.Logf("%s was away for %v at most", host, max(worst, time.Since(good)).Round(100*time.Millisecond))
					return
				case <-time.After(100 * time.Millisecond):
				}
			}
		})
	}
	return func() { close(over); all.Wait() }
}

// TestRealTakeover turns a server of Coolify or Dokploy into one of ours, and back. It stops everything on this machine,
// so it belongs on one that nobody needs, and runs as root:
// Actions → Real apps → Run workflow, with "takeover".
func TestRealTakeover(t *testing.T) {
	which := os.Getenv("GOCKER_TAKEOVER_TEST")
	if which == "" {
		t.Skip("set GOCKER_TAKEOVER_TEST to coolify or dokploy, and GOCKER_TAKEOVER_URL, GOCKER_TAKEOVER_KEY and GOCKER_TAKEOVER_PROGRAM, for a fresh panel on this machine")
	}
	o := &oldPanel{T: t, which: which, at: os.Getenv("GOCKER_TAKEOVER_URL"), hosts: map[string]string{}}
	key, exe, log := os.Getenv("GOCKER_TAKEOVER_KEY"), os.Getenv("GOCKER_TAKEOVER_PROGRAM"), os.Getenv("GOCKER_TAKEOVER_LOG")
	if log == "" {
		log = filepath.Join(t.TempDir(), "gocker.log")
	}
	switch which {
	case "coolify":
		o.base, o.header, o.value = o.at+"/api/v1", "Authorization", "Bearer "+key
		o.fillCoolify()
	case "dokploy":
		o.base, o.header, o.value = o.at+"/api", "x-api-key", key
		o.fillDokploy()
	default:
		t.Fatalf("no panel is called %q", which)
	}
	began := time.Now()
	o.putData()
	if which == "coolify" { // as it is after an installation
		o.sh("docker", "exec", "coolify", "php", "artisan", "tinker", "--execute", `App\Models\InstanceSettings::first()->update(["is_api_enabled" => false]);`)
	}
	t.Logf("the old panel had everything online after %v", time.Since(began).Round(time.Second))
	before, keys := o.everything(), o.keys()
	t.Logf("before: %v", before)
	files := map[string]string{
		"Blog":  o.sh("docker", "exec", o.container("Blog"), "sh", "-ec", lookBlog),
		"Tools": o.sh("docker", "exec", o.container("Tools"), "sh", "-ec", lookTools),
	}
	folders := o.folders("Blog", "Tools")
	databases := o.folders("Shop data", "Shop cache")
	if len(folders) < 3 || len(databases) < 2 {
		t.Fatalf("the old apps keep their data in %v and %v", folders, databases)
	}
	prints := o.prints(folders)

	g := &newcomer{T: t, exe: exe, log: log, cfg: config.Config{DataDir: filepath.Join(t.TempDir(), "data"), PanelAddr: freeAddr(t), HTTPAddr: ":80", HTTPSAddr: ":443"}}
	g.start()
	t.Cleanup(func() { g.end(os.Interrupt) })
	g.signUp()
	o.sitesAnswer("with Gocker installed", 10*time.Second) // it waits for its ports and disturbs nobody

	var found struct {
		Found []struct {
			Panel, Version string
			Problem        *said
		}
		State *takingOver
	}
	g.b.call("GET", "/takeover", nil, &found, 200)
	if len(found.Found) != 1 || found.Found[0].Panel != which || found.Found[0].Problem != nil || found.State != nil {
		t.Fatalf("found: %+v", found)
	}
	t.Logf("found %s %s", found.Found[0].Panel, found.Found[0].Version)

	// choose looks at the old panel and takes everything along.
	type item struct {
		ID, Kind, Name string
		Volumes        int
		Size           int64
		Domains        []string
		Notes, Reaches []said
		Blocked        *said
	}
	choose := func() (chosen []m) {
		t.Helper()
		var look struct {
			Items   []item
			Notes   []said
			Space   struct{ Needed, Free int64 }
			Problem *said
		}
		g.b.call("POST", "/takeover/look", m{"panel": which}, &look, 200)
		kinds := map[string]string{"Shop data": "database", "Shop cache": "database", "Blog": "app", "Site": "app", "Tools": "compose"}
		for _, i := range look.Items {
			t.Logf("%+v", i)
			if i.Kind != kinds[i.Name] || i.Blocked != nil || len(i.Reaches) > 0 || (i.Volumes == 0) != (i.Name == "Site") {
				t.Errorf("%s was read as %+v", i.Name, i)
			}
			delete(kinds, i.Name)
			chosen = append(chosen, m{"id": i.ID, "trust": false, "repoId": ""})
		}
		if len(kinds) > 0 || look.Problem != nil || look.Space.Needed == 0 || look.Space.Free == 0 {
			t.Fatalf("not found: %v; %+v", kinds, look)
		}
		if now := o.keys(); now != keys {
			t.Errorf("the keys of the old panel are not what they were: %q, before %q", now, keys)
		}
		return chosen
	}

	// arrived looks at everything that has to be here now.
	arrived := func(st takingOver) map[string]string {
		t.Helper()
		t.Logf("%v\naway for %v", st, time.Duration(st.DownTo-st.DownFrom)*time.Millisecond)
		apps := map[string]string{}
		for _, i := range st.Items {
			apps[i.Name] = i.AppID
			if i.Status != "live" || i.Error != nil {
				t.Errorf("%s is not live", i.Name)
			}
			for _, d := range i.Domains {
				if d.OK == nil || !*d.OK {
					t.Errorf("%s was not reachable", d.Host)
				}
			}
		}
		o.atRest(before)
		o.sitesAnswer("here", 30*time.Second)
		blog := o.ours(apps["Blog"], "")
		if rows, key := o.goods(blog); rows != "two apples" || key != "a pear" {
			t.Errorf("the databases hold %q and %q here", rows, key)
		}
		if got := o.sh("docker", "exec", blog, "sh", "-ec", lookBlog); got != files["Blog"] {
			t.Errorf("the files of the blog:\n%s\nbefore:\n%s", got, files["Blog"])
		}
		if got := o.sh("docker", "exec", o.ours(apps["Tools"], "web"), "sh", "-ec", lookTools); got != files["Tools"] {
			t.Errorf("the files of the tools:\n%s\nbefore:\n%s", got, files["Tools"])
		}
		if now := o.prints(folders); !maps.Equal(now, prints) {
			t.Errorf("the old data was changed: %v, before %v", now, prints)
		}
		conn, err := tls.DialWithDialer(&net.Dialer{Timeout: 10 * time.Second}, "tcp", "127.0.0.1:443", &tls.Config{ServerName: safeName, InsecureSkipVerify: true}) // it is ours, and compared here
		if err != nil {
			t.Errorf("no secure connection: %v", err)
		} else {
			if got := conn.ConnectionState().PeerCertificates[0].Raw; !bytes.Equal(got, o.rawCert) {
				t.Error("the certificate of the old web server did not come along")
			}
			_ = conn.Close()
		}
		if !soon(30*time.Second, func() bool { return o.sh("docker", "ps", "-aq", "--filter", "label=dev.gocker.helper") == "" }) {
			t.Error("helpers were left behind")
		}
		return apps
	}
	// home looks at everything after the way back.
	home := func(st takingOver) {
		t.Helper()
		if st.Error != nil {
			t.Errorf("back with a problem: %v", st)
		}
		if left := o.sh("docker", "ps", "-q", "--filter", "label=dev.gocker.app"); left != "" {
			t.Errorf("apps still run here: %s", left)
		}
		o.asBefore("after the way back", before)
		o.unharmed("after the way back")
		if now := o.keys(); now != keys {
			t.Errorf("the keys of the old panel are not what they were: %q, before %q", now, keys)
		}
	}
	forget := func() {
		t.Helper()
		g.confirmed("/takeover/forget", m{}, nil)
		var apps struct{ Items []struct{ Name string } }
		g.b.call("GET", "/apps", nil, &apps, 200)
		if st := g.state(); st.Phase != "" || len(apps.Items) > 0 {
			t.Errorf("not forgotten: %v, %+v", st, apps)
		}
	}

	// The first time, without trouble.
	o.makeCertificate()
	chosen := choose()
	o.putCertificate()
	stop := watch(t)
	g.confirmed("/takeover/start", m{"panel": which, "items": chosen}, nil)
	st := g.follow(20*time.Minute, "live")
	o.sitesAnswer("live", 30*time.Second)
	stop()
	apps := arrived(st)

	// What is written here now must not reach the old data.
	rest := o.prints(databases)
	o.sh("docker", "exec", o.ours(apps["Shop data"], ""), "psql", "-U", "shop", "-d", "goods", "-c", "INSERT INTO goods VALUES ('one plum')", "-c", "CHECKPOINT")
	o.sh("docker", "exec", "-e", "REDISCLI_AUTH="+oldPassword, o.ours(apps["Shop cache"], ""), "sh", "-ec", "redis-cli SET fruit 'a plum' && redis-cli SAVE")
	o.sh("docker", "exec", o.ours(apps["Blog"], ""), "sh", "-ec", "echo more >> /usr/share/nginx/html/kept.txt")
	if now := o.prints(slices.Concat(folders, databases)); !maps.Equal(now, merged(prints, rest)) {
		t.Errorf("a new app writes to the old data: %v, before %v and %v", now, prints, rest)
	}

	// The next version of an app comes from its repository.
	var repos struct {
		Items []struct {
			CloneURL, LastError string
			Apps                int
		}
	}
	g.b.call("GET", "/repos", nil, &repos, 200)
	if len(repos.Items) != 1 || !strings.HasPrefix(repos.Items[0].CloneURL, oldCode) || repos.Items[0].LastError != "" || repos.Items[0].Apps != 1 {
		t.Errorf("the repositories: %+v", repos)
	}
	g.b.call("POST", "/apps/"+apps["Site"]+"/deploy", m{}, nil, 200)
	site{t, g.b, g.cfg, apps["Site"], ""}.waitLiveWithin(2, 10*time.Minute)
	o.sitesAnswer("with a new version", 30*time.Second)

	g.confirmed("/takeover/back", m{}, nil)
	home(g.follow(15*time.Minute, "returned"))
	forget()

	// The power goes out, first before anything is stopped, then in the middle of the copies.
	for _, moment := range []string{"preparing", "copying"} {
		chosen := choose()
		o.putCertificate()
		g.confirmed("/takeover/start", m{"panel": which, "items": chosen}, nil)
		if moment == "copying" {
			var st takingOver
			for st = g.state(); !st.has("copying", "starting"); st = g.state() {
				if !slices.Contains([]string{"preparing", "switching"}, st.Phase) {
					t.Fatalf("too late to interrupt it: %v", st)
				}
			}
			t.Logf("interrupted: %v", st)
		}
		g.end(os.Kill)
		time.Sleep(2 * time.Second)
		g.start()
		if moment == "preparing" {
			if st := g.follow(time.Minute, "failed"); st.Error == nil {
				t.Errorf("nobody is told that it was interrupted: %v", st)
			}
			o.asBefore("after an interrupted preparation", before)
			o.unharmed("after an interrupted preparation")
			forget()
			continue
		}
		arrived(g.follow(20*time.Minute, "live"))
	}
	var done takingOver
	g.b.call("POST", "/takeover/done", m{}, &done, 200)
	if done.Phase != "done" || len(done.Commands) == 0 {
		t.Fatalf("done: %+v", done)
	}
	folder := map[string]string{"coolify": "/data/coolify", "dokploy": "/etc/dokploy"}[o.which]
	if last := done.Commands[len(done.Commands)-1].Command; len(done.Keep) > 0 || last != "sudo rm -rf "+folder {
		t.Errorf("everything was copied, so the old folder can go: %q, still needed: %q", last, done.Keep)
	}
	for _, c := range done.Commands {
		t.Logf("%s\n%s", c.Title.EN, c.Command)
	}
	g.confirmed("/takeover/back", m{}, nil)
	home(g.follow(15*time.Minute, "returned"))
}

func merged(all ...map[string]string) map[string]string {
	out := map[string]string{}
	for _, one := range all {
		maps.Copy(out, one)
	}
	return out
}
