package movein

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/goccy/go-yaml"

	"github.com/boracomet/gocker/internal/compose"
	"github.com/boracomet/gocker/internal/core"
)

const uuid = "vgsco4o0k4sw8kkgw4cwkw0g"

func item(panel, kind, host string, more ...func(*Item)) Item {
	i := Item{ID: "id-" + host, Kind: kind, Name: "Shop", Host: host, Source: core.SourceGit, App: core.App{Driver: core.DriverDocker}}
	for _, f := range more {
		f(&i)
	}
	if i.Kind == KindDatabase {
		i.setDatabaseFor()
	}
	i.places(panel)
	return i
}

func (i *Item) setDatabaseFor() {
	i.Source = core.SourceTemplate
	i.note(noteData)
}

func one(t *testing.T, i Item, s *oldServer) Holding {
	t.Helper()
	all := OnServer([]Item{i}, s.all, s.services)
	if err := Settle(t.Context(), s, all); err != nil || len(all) != 1 {
		t.Fatal(all, err)
	}
	return all[0]
}

func env(i Item) string {
	var out []string
	for _, v := range i.Env {
		s := v.Key + "=" + v.Value
		if v.Secret {
			s += "*"
		}
		out = append(out, s)
	}
	return strings.Join(out, " ")
}

func copies(h Holding) string {
	var out []string
	for _, c := range h.Copies {
		from := c.From.Name
		if c.From.Kind == core.MountBind {
			from = c.From.Source
		}
		out = append(out, strings.TrimSuffix(fmt.Sprintf("%s>%s/%s", from, c.Volume, c.Into), "/"))
	}
	return strings.Join(out, " ")
}

func volumes(i Item) string {
	var out []string
	for _, v := range i.Volumes {
		out = append(out, v.Name+":"+v.Path)
	}
	return strings.Join(out, " ")
}

func names(all []core.Neighbor) string {
	var out []string
	for _, n := range all {
		out = append(out, n.Name)
	}
	slices.Sort(out)
	return strings.Join(out, " ")
}

func has(notes []core.Text, part string) bool {
	return slices.ContainsFunc(notes, func(n core.Text) bool { return strings.Contains(n.EN, part) })
}

func same(t *testing.T, what, got, want string) {
	t.Helper()
	if got != want {
		t.Errorf("%s:\n got %s\nwant %s", what, got, want)
	}
}

func TestAppOfCoolify(t *testing.T) {
	marks := labels("coolify.managed", "true", "coolify.applicationId", "7", "coolify.pullRequestId", "0")
	s := &oldServer{all: []core.Neighbor{
		box(uuid+"-102030405060", uuid+":abc", marks, stopped),
		box(uuid+"-112030405060", uuid+":def", marks, own("DATABASE_URL", "postgres://u:p@db:5432/x", "PORT", "3000", "HOST", "0.0.0.0", "COOLIFY_FQDN", "x", "SOURCE_COMMIT", "def", "HIDDEN_KEY", "sesame"),
			volume(uuid+"_uploads", "/app/uploads"), bind("/srv/media", "/media"), bind("/data/coolify/applications/"+uuid+"/app.toml", "/etc/app.toml"),
			bind("/srv/known.conf", "/etc/known.conf"), bind("/var/run/docker.sock", "/var/run/docker.sock"), bind("/etc/localtime", "/etc/localtime"), port("0.0.0.0", 2525, 25)),
		box(uuid+"-pr-4", uuid+":pr", labels("coolify.managed", "true", "coolify.applicationId", "7", "coolify.pullRequestId", "4")),
		box("other-112030405060", "nginx", marks, bind("/srv/media", "/m")),
	}, files: map[string]string{"id-" + uuid + "-112030405060:/etc/app.toml": "a = 1"}}
	h := one(t, item(Coolify, KindApp, uuid, func(i *Item) {
		i.App.Port, i.App.Web = 3000, true
		i.Env = []core.EnvVar{{Key: "DATABASE_URL", Value: "{{project.DB}}"}, {Key: "NEW", Value: "1"}, {Key: "HIDDEN_KEY", Secret: true}}
		i.Files = []core.ConfigFile{{Path: "/etc/known.conf", Content: "x"}}
		i.note(noteFiles)
		i.note(noteDocker)
	}), s)
	same(t, "main", h.Main, "id-"+uuid+"-112030405060")
	same(t, "old", names(h.Old), uuid+"-102030405060 "+uuid+"-112030405060 "+uuid+"-pr-4")
	same(t, "env", env(h.Item), "DATABASE_URL=postgres://u:p@db:5432/x* NEW=1 HIDDEN_KEY=sesame* HOST=0.0.0.0")
	same(t, "volumes", volumes(h.Item), "uploads:/app/uploads media:/media")
	same(t, "copies", copies(h), uuid+"_uploads>uploads /srv/media>media")
	if len(h.Files) != 2 || h.Files[1].Path != "/etc/app.toml" || h.Files[1].Content != "a = 1" || !h.Files[1].Secret {
		t.Errorf("files: %+v", h.Files)
	}
	if len(h.Reaches) != 1 || !has(h.Reaches, "steer Docker") || has(h.Notes, "steer Docker") || has(h.Notes, "stored files stay") || has(h.Notes, "app.toml") {
		t.Errorf("reaches %+v, notes %+v", h.Reaches, h.Notes)
	}
	for _, want := range []string{"shared the storage of /media", "Ports it opened"} {
		if !has(h.Notes, want) {
			t.Errorf("no note about %q", want)
		}
	}
	if h.Source != core.SourceGit || !h.Blocked.IsZero() {
		t.Errorf("%s, %s", h.Source, h.Blocked.EN)
	}
}

func TestAppOfDokploy(t *testing.T) {
	host := "shop-web-abc123"
	s := &oldServer{
		all: []core.Neighbor{
			box(host+".1.old", "nginx:1.27", inService(host), stopped),
			box(host+".1.new", "nginx:1.27", inService(host), own("A", "b"), bind("/etc/dokploy/applications/"+host+"/files/site.conf", "/data/site.conf"), volume("web-data", "/data")),
			box("preview-"+host+"-x1y2z3.1.a", "p", inService("preview-"+host+"-x1y2z3")),
		},
		services: []core.NeighborService{{Name: host, Replicas: 1}, {Name: "preview-" + host + "-x1y2z3", Replicas: 1}, {Name: host + "-other", Replicas: 1}},
	}
	i := item(Dokploy, KindApp, host, func(i *Item) {
		i.Source, i.Image = core.SourceImage, "nginx:latest"
		i.Env = []core.EnvVar{{Key: "A", Value: "${{project.A}}"}, {Key: "B", Value: "${{project.B}}"}}
		i.note(noteOpen([]string{"A", "B"}))
		i.Files = []core.ConfigFile{{Path: "/data/site.conf", Content: "x"}}
	})
	h := one(t, i, s)
	same(t, "image", h.Image, "nginx:1.27")
	same(t, "old", names(h.Old), "preview-"+host+"-x1y2z3.1.a "+host+".1.new")
	same(t, "env", env(h.Item), "A=b B=${{project.B}}")
	same(t, "copies", copies(h), "web-data>data /etc/dokploy/applications/"+host+"/files/site.conf>data/site.conf")
	if len(h.Services) != 2 || len(h.Files) != 0 || !has(h.Notes, "Fill them in: B.") || has(h.Notes, "A, B") || has(i.Notes, "Fill them in: B.") {
		t.Errorf("services %+v, files %+v, notes %+v", h.Services, h.Files, h.Notes)
	}

	s.all = nil
	if h = one(t, i, s); h.Blocked.IsZero() {
		t.Error("it runs on another machine of the group")
	}
	s.services[0].Replicas, s.services[1].Replicas = 0, 0
	if h = one(t, i, s); !h.Blocked.IsZero() || !has(h.Notes, "no container") || h.Image != "nginx:latest" || h.Main != "" {
		t.Errorf("stopped: %+v", h.Item)
	}
	i.Server = "far"
	if h = one(t, i, s); !strings.Contains(h.Blocked.EN, "“far”") || len(h.Services) != 0 {
		t.Errorf("on another server: %+v", h.Blocked)
	}
}

func TestWithoutCode(t *testing.T) {
	s := &oldServer{all: []core.Neighbor{box(uuid, "sha256:0123", labels("coolify.managed", "true")), box(uuid+"2", "ghcr.io/a/b:1@sha256:0123")}}
	i := item(Coolify, KindApp, uuid, func(i *Item) { i.Blocked = blockedTyped })
	if h := one(t, i, s); h.Blocked.IsZero() {
		t.Error("an image without a name cannot be asked for")
	}
	i.Host += "2"
	if h := one(t, i, s); !h.Blocked.IsZero() || h.Source != core.SourceImage || h.Image != "ghcr.io/a/b:1" || !has(h.Notes, "goes on with the version") {
		t.Errorf("%+v", h.Item)
	}
}

func TestDatabases(t *testing.T) {
	s := &oldServer{all: []core.Neighbor{
		box("pg", "postgres:16-alpine", own("POSTGRES_PASSWORD", "secret"), volume("postgres-data-pg", "/var/lib/postgresql/data"), stopped),
		box("gis", "postgis/postgis:17-3.5", volume("gis", "/var/lib/postgresql/data"), started("postgres", "-c", "max_connections=200")),
		box("cache", "redis:7.2", started("redis-server", "--requirepass", "p$w' d", "--appendonly", "yes"), own("REDIS_PASSWORD", "p$w' d"), volume("redis-data-cache", "/data")),
		box("queue.1.a", "redis:8", inService("queue"), started("/bin/sh", "-c", "exec redis-server --requirepass 'pw'"), volume("queue-data", "/data")),
		box("events", "clickhouse/clickhouse-server:25", own("CLICKHOUSE_USER", "default"), volume("ch", "/var/lib/clickhouse")),
		box("pg-proxy", "nginx:stable-alpine", port("0.0.0.0", 5432, 5432)),
	}, services: []core.NeighborService{{Name: "queue", Replicas: 1}}}
	pg := one(t, item(Coolify, KindDatabase, "pg", func(i *Item) {
		i.Template, i.Image, i.Volumes = "postgresql", "postgres:17", []core.Volume{{Name: "data", Path: "/var/lib/postgresql"}}
		i.Env = []core.EnvVar{{Key: "POSTGRES_PASSWORD", Value: "wrong", Secret: true}}
	}), s)
	same(t, "image", pg.Template+" "+pg.Image, "postgresql postgres:16-alpine")
	same(t, "volumes", volumes(pg.Item), "data:/var/lib/postgresql/data")
	same(t, "env", env(pg.Item), "POSTGRES_PASSWORD=secret*")
	same(t, "old", names(pg.Old), "pg pg-proxy")
	if pg.Main != "id-pg" || has(pg.Notes, "data stays") || !has(pg.Notes, "stopped in the old panel") || !has(pg.Notes, "Ports") {
		t.Errorf("%s, %+v", pg.Main, pg.Notes)
	}
	gis := one(t, item(Dokploy, KindDatabase, "gis", func(i *Item) { i.Image = "postgis/postgis:17-3.5" }), s)
	same(t, "gis", gis.Template+" "+gis.Source+" "+gis.App.RunCmd, "postgresql template "+start+"postgres -c max_connections=200")

	valkey := func(i *Item) {
		i.Template = "valkey"
		i.Env = []core.EnvVar{{Key: "VALKEY_PASSWORD", Value: "old", Secret: true}}
		i.note(noteCache)
		i.note(notePassword)
	}
	cache := one(t, item(Coolify, KindDatabase, "cache", valkey), s)
	same(t, "cache", cache.Template+cache.Source+" "+cache.Image+" "+cache.App.RunCmd, "image redis:7.2 "+start+`redis-server --requirepass "$REDIS_PASSWORD" --appendonly yes`)
	same(t, "cache env", env(cache.Item), "REDIS_PASSWORD=p$w' d*")
	same(t, "cache copies", copies(cache), "redis-data-cache>data")
	if has(cache.Notes, "begins empty") || cache.App.Port != 6379 {
		t.Errorf("%d, %+v", cache.App.Port, cache.Notes)
	}
	queue := one(t, item(Dokploy, KindDatabase, "queue", valkey), s)
	same(t, "queue", queue.App.RunCmd, start+`redis-server --requirepass "$REDIS_PASSWORD"`)
	same(t, "queue env", env(queue.Item), "REDIS_PASSWORD=pw*")
	events := one(t, item(Coolify, KindDatabase, "events", func(i *Item) { i.Blocked = blockedEngine("ClickHouse") }), s)
	if !events.Blocked.IsZero() || events.Source != core.SourceImage || events.App.RunCmd != "" || volumes(events.Item) != "clickhouse:/var/lib/clickhouse" {
		t.Errorf("%+v", events.Item)
	}
}

func TestCommand(t *testing.T) {
	for want, args := range map[string][]string{
		"":                             nil,
		start + "-c a=b":               {"-c", "a=b"},
		start + "mongod --replSet rs0": {"docker-entrypoint.sh", "mongod", "--replSet", "rs0"},
		start + `mysqld 'it'\''s'`:     {"mysqld", "it's"},
		`exec bash -c "$(printf 'a 100%%\n\047b\047 \\ &')"`: {"bash", "-c", "a 100%\n'b' \\ &"},
	} {
		same(t, "command", command(args, "", ""), want)
	}
}

func composeItem(panel, host, source, text string) Item {
	return item(panel, KindCompose, host, func(i *Item) {
		if i.Source = source; source == core.SourceCompose {
			i.setCompose(text)
		} else {
			i.App.Driver, i.Compose.Text, i.Compose.File = core.DriverCompose, text, "docker-compose.yml"
		}
	})
}

// service reads one service of the compose file of an item.
func service(t *testing.T, i Item, name string) map[string]any {
	t.Helper()
	var doc struct {
		Services map[string]map[string]any
		Volumes  map[string]any
	}
	if err := yaml.Unmarshal([]byte(i.Compose.Text), &doc); err != nil {
		t.Fatalf("%v\n%s", err, i.Compose.Text)
	}
	if _, err := compose.Peek([]byte(i.Compose.Text)); err != nil {
		t.Fatal(err)
	}
	return doc.Services[name]
}

func TestServiceOfCoolify(t *testing.T) {
	part := func(name string) func(*core.Neighbor) {
		return labels("coolify.managed", "true", "coolify.serviceId", "3", "com.docker.compose.project", uuid, "com.docker.compose.service", name, "com.docker.compose.project.working_dir", "/data/coolify/services/"+uuid)
	}
	s := &oldServer{all: []core.Neighbor{
		box("web-"+uuid, "wordpress:6", part("web"), own("DB_PASS", "tops$cret", "DB_HOST", "db", "SERVICE_PASSWORD_DB", "tops$cret", "MODE", "a$b", "COOLIFY_URL", "x", "SERVICE_NAME_DB", "db-"+uuid),
			volume(uuid+"_wp", "/var/www/html"), bind("/data/coolify/services/"+uuid+"/conf", "/conf"), bind("/srv/big", "/big"), volume("shared", "/shared"), volume("9f8e7d", "/cache")),
		box("db-"+uuid, "mariadb:11", part("db"), own("MARIADB_PASSWORD", "tops$cret", "SERVICE_PASSWORD_DB", "tops$cret"), volume(uuid+"_db-data", "/var/lib/mysql"), bind("/etc/localtime", "/etc/localtime")),
	}}
	h := one(t, func() Item {
		i := composeItem(Coolify, uuid, core.SourceCompose, `services:
  web:
    image: wordpress:6
    env_file: .env
    environment:
      - DB_PASS=${SERVICE_PASSWORD_DB}
      - DB_HOST=${DB_HOST:-db}
      - MODE=other
    volumes:
      - wp:/var/www/html
      - ./conf:/conf:ro
      - /srv/big:/big
      - type: volume
        source: shared
        target: /shared
    networks: [coolify]
  db:
    image: mariadb:11
    environment:
      MARIADB_PASSWORD: ${SERVICE_PASSWORD_DB}
    volumes: ['db-data:/var/lib/mysql', '/etc/localtime:/etc/localtime:ro']
volumes:
  wp:
  db-data:
  shared:
    external: true
networks:
  coolify:
    external: true
`)
		i.Env = []core.EnvVar{{Key: "SERVICE_PASSWORD_DB", Value: "", Secret: true}}
		i.note(noteFiles)
		i.note(noteProject)
		return i
	}(), s)
	same(t, "adopt", h.Adopt["web"]+" "+h.Adopt["db"], "id-web-"+uuid+" id-db-"+uuid)
	same(t, "env", env(h.Item), "SERVICE_PASSWORD_DB=tops$cret*")
	same(t, "copies", copies(h), "/data/coolify/services/"+uuid+"/conf>compose-files/conf /srv/big>compose-files/files/big /etc/localtime>compose-files/files/localtime "+
		uuid+"_db-data>db-data shared>shared 9f8e7d>web-cache "+uuid+"_wp>wp")
	web := service(t, h.Item, "web")
	same(t, "volumes", fmt.Sprint(web["volumes"]), "[wp:/var/www/html ./conf:/conf:ro ./files/big:/big map[source:shared target:/shared type:volume] map[source:web-cache target:/cache type:volume]]")
	same(t, "environment", fmt.Sprint(web["environment"]), "map[DB_HOST:${DB_HOST:-db} DB_PASS:${SERVICE_PASSWORD_DB} MODE:a$$b SERVICE_PASSWORD_DB:${SERVICE_PASSWORD_DB}]")
	if web["env_file"] != nil || strings.Contains(h.Compose.Text, "external") {
		t.Errorf("left over:\n%s", h.Compose.Text)
	}
	if len(h.Reaches) != 0 || has(h.Notes, "stay") {
		t.Errorf("reaches %+v, notes %+v", h.Reaches, h.Notes)
	}
}

func TestComposeOfDokploy(t *testing.T) {
	host, root := "tools-abc123", "/etc/dokploy/compose/tools-abc123"
	part := func(name string) func(*core.Neighbor) {
		return labels("com.docker.compose.project", host, "com.docker.compose.service", name, "com.docker.compose.project.working_dir", root+"/code")
	}
	s := &oldServer{all: []core.Neighbor{
		box(host+"-app-1", "portainer/portainer-ce:2", part("app"), bind("/var/run/docker.sock", "/var/run/docker.sock"), bind(root+"/files/app.ini", "/app.ini"), bind(root+"/code/data", "/data"), bind("/run/secrets-of-app", "/x"), bind(root+"/files/key", "/run/secrets/key")),
	}, files: map[string]string{}}
	text := "services:\n  app:\n    image: portainer/portainer-ce:2\n    volumes:\n      - /var/run/docker.sock:/var/run/docker.sock\n      - ../files/app.ini:/app.ini\n      - ./data:/data\n    secrets: [key]\nsecrets:\n  key:\n    file: ../files/key\n"
	h := one(t, composeItem(Dokploy, host, core.SourceCompose, text), s)
	same(t, "copies", copies(h), root+"/code/data>compose-files/data "+root+"/files/app.ini>compose-files/files/app.ini "+root+"/files/key>compose-files/files/key")
	same(t, "volumes", fmt.Sprint(service(t, h.Item, "app")["volumes"]), "[/var/run/docker.sock:/var/run/docker.sock ./files/app.ini:/app.ini ./data:/data map[source:/run/secrets-of-app target:/x type:bind]]")
	if !strings.Contains(h.Compose.Text, "file: ./files/key") || !has(h.Reaches, "app uses a file or folder of the machine that is not part of the project: /var/run/docker.sock") || len(h.Reaches) != 2 || has(h.Notes, "stay behind") {
		t.Errorf("%+v %+v\n%s", h.Reaches, h.Notes, h.Compose.Text)
	}

	// The same from a repository, whose file the old panel does not tell. It lies on this machine.
	s.all = append(s.all, box("dokploy.1.a", "dokploy/dokploy", inService("dokploy"), bind("/etc/dokploy", "/etc/dokploy")))
	far := composeItem(Dokploy, host, core.SourceGit, "")
	h = one(t, far, s)
	if h.Source != core.SourceGit || h.Adopt["app"] == "" || copies(h) != root+"/code/data>compose-files/data" || len(h.Reaches) != 4 {
		t.Errorf("not readable: %s, %s, %+v", h.Source, copies(h), h.Reaches)
	}
	if _, ok := h.Typed(); ok {
		t.Error("nobody knows its file")
	}
	s.files["id-dokploy.1.a:"+root+"/code/docker-compose.yml"] = text
	h = one(t, far, s)
	if h.Source != core.SourceCompose || h.Compose.File != "" || len(h.Copies) != 3 || !has(h.Notes, "kept here from now on") {
		t.Errorf("read: %s, %s, %+v", h.Source, copies(h), h.Notes)
	}

	// A file that asks for nothing special stays in the repository until somebody wants it here.
	s.all[0].Mounts = []core.NeighborMount{{Kind: core.MountBind, Source: root + "/code/deploy/data", Path: "/data"}, {Kind: core.MountVolume, Name: host + "_db", Path: "/db"}, {Kind: core.MountVolume, Name: "ffff", Path: "/lost"}}
	s.all[0].Labels["com.docker.compose.project.working_dir"] = root + "/code/deploy"
	far = item(Dokploy, KindCompose, host, func(i *Item) { i.Compose.File = "deploy/compose.yml" })
	s.files["id-dokploy.1.a:"+root+"/code/deploy/compose.yml"] = "services:\n  app:\n    image: a\n    volumes: ['./data:/data', 'db:/db']\nvolumes: {db: {}}\n"
	h = one(t, far, s)
	if h.Source != core.SourceGit || copies(h) != root+"/code/deploy/data>compose-files/deploy/data "+host+"_db>db" || len(h.Reaches) != 0 || !has(h.Notes, "stores something at /lost") {
		t.Errorf("kept: %s, %s, %+v, %+v", h.Source, copies(h), h.Reaches, h.Notes)
	}
	here, ok := h.Typed()
	if !ok || here.Source != core.SourceCompose || here.Compose.File != "" || copies(here) != "ffff>app-lost "+root+"/code/deploy/data>compose-files/data "+host+"_db>db" {
		t.Errorf("typed: %v, %s, %s", ok, here.Source, copies(here))
	}
}

func TestStackAndPreviews(t *testing.T) {
	host := "stack-abc123"
	s := &oldServer{
		all: []core.Neighbor{
			box(host+"_web.1.x", "nginx:1", inService(host+"_web"), labels("com.docker.stack.namespace", host), volume(host+"_data", "/data")),
			box("w", "x", labels("com.docker.compose.project", uuid+"-pr-3", "com.docker.compose.service", "web")),
			box("m", "x", labels("com.docker.compose.project", uuid, "com.docker.compose.service", "web")),
		},
		services: []core.NeighborService{{Name: host + "_web", Labels: map[string]string{"com.docker.stack.namespace": host}, Replicas: 1}},
	}
	h := one(t, composeItem(Dokploy, host, core.SourceCompose, "services: {web: {image: 'nginx:1', volumes: ['data:/data']}}\nvolumes: {data: }\n"), s)
	if h.Adopt["web"] != "id-"+host+"_web.1.x" || len(h.Services) != 1 || copies(h) != host+"_data>data" {
		t.Errorf("%+v, %s", h.Adopt, copies(h))
	}
	h = one(t, composeItem(Coolify, uuid, core.SourceCompose, "services: {web: {image: x}}\n"), s)
	if h.Adopt["web"] != "id-m" || names(h.Old) != "m w" {
		t.Errorf("%+v, %s", h.Adopt, names(h.Old))
	}
	h = one(t, composeItem(Coolify, "gone", core.SourceCompose, "services: {web: {image: x, privileged: true, volumes: ['./a:/a']}}\n"), s)
	if len(h.Adopt) != 0 || !has(h.Notes, "no container") || !has(h.Notes, "stay behind") || !has(h.Reaches, "privileged") {
		t.Errorf("%+v, %+v, %+v", h.Adopt, h.Notes, h.Reaches)
	}
}

func TestPortThatNobodyWroteDown(t *testing.T) {
	ports := func(of ...int) func(*core.Neighbor) {
		return func(n *core.Neighbor) {
			n.Ports = append(n.Ports, core.NeighborPort{Port: 53, Protocol: "udp"})
			for _, p := range of {
				n.Ports = append(n.Ports, core.NeighborPort{Port: p, Protocol: "tcp"})
			}
		}
	}
	part := func(name string) func(*core.Neighbor) {
		return labels("com.docker.compose.project", uuid, "com.docker.compose.service", name)
	}
	s := &oldServer{all: []core.Neighbor{box("web-"+uuid, "nginx", part("web"), ports(443, 80)), box("api-"+uuid, "x", part("api"), ports(3000))}}
	i := composeItem(Coolify, uuid, core.SourceCompose, "services: {web: {image: nginx}, api: {image: x}}\n")
	i.App.Web, i.App.Port, i.App.Compose.Service = true, 0, "web"
	i.Domains = []core.Domain{{Host: "a.example.com", Service: "web"}, {Host: "b.example.com", Service: "api"}, {Host: "c.example.com", Service: "api", Port: 9000}}
	h := one(t, i, s)
	if h.App.Port != 80 || h.Domains[0].Port != 80 || h.Domains[1].Port != 3000 || h.Domains[2].Port != 9000 {
		t.Errorf("port %d, domains %+v", h.App.Port, h.Domains)
	}
	if h.Idle() {
		t.Error("it runs")
	}
}

func TestAddressesFromLabels(t *testing.T) {
	s := &oldServer{all: []core.Neighbor{box(uuid, "nginx", labels("traefik.enable", "true", "traefik.http.routers.a.rule", "Host(`a.example.com`) || Host(`b.example.com`)", "traefik.http.routers.a.entrypoints", "web",
		"traefik.http.routers.s.rule", "Host(`a.example.com`)", "traefik.http.routers.s.tls", "true", "traefik.http.services.x.loadbalancer.server.port", "8080"))}}
	h := one(t, item(Coolify, KindApp, uuid), s)
	if len(h.Domains) != 2 || !h.Domains[0].HTTPS || h.Domains[1].HTTPS || h.App.Port != 8080 || !h.App.Web {
		t.Errorf("%+v, %d", h.Domains, h.App.Port)
	}
}

func TestSettled(t *testing.T) {
	p := project{env: map[string]string{"A": "1", "E": ""}}
	for in, want := range map[string]string{"$A-${A}": "1-1", "$$A": "$A", "${B:-x${A}}": "x1", "${E-x}|${E:-x}": "|x", "${A:+y}${B:+y}": "y", "${A:?no}": "1", "a$": "a$", "${A": "${A", "$ ": "$ "} {
		same(t, in, p.settled(in), want)
	}
}

// moody is an engine that answers every question about a file with the same error.
type moody struct {
	*oldServer
	err error
}

func (m moody) ReadNeighborFile(context.Context, string, string) ([]byte, error) { return nil, m.err }

func TestAFileThatCannotBeReadIsNoFolder(t *testing.T) {
	made := func() []Holding {
		return []Holding{{Item: Item{Volumes: []core.Volume{{Name: "conf", Path: "/etc/app.conf"}}}, Main: "x",
			Copies: []Copy{{From: core.NeighborMount{Kind: core.MountBind, Source: "/srv/app.conf", Path: "/etc/app.conf"}, Volume: "conf"}}}}
	}
	silent := core.Unavailable("containers_unavailable", core.T("away", "yok"))
	if err := Settle(t.Context(), moody{&oldServer{}, silent}, made()); !errors.Is(err, silent) {
		t.Errorf("an engine that is away: %v", err)
	}
	broken := errors.New("unexpected EOF")
	if err := Settle(t.Context(), moody{&oldServer{}, broken}, made()); !errors.Is(err, broken) {
		t.Errorf("an answer that breaks off: %v", err)
	}
	all := made()
	if err := Settle(t.Context(), moody{&oldServer{}, core.Conflict("file_too_large", core.T("large", "büyük"))}, all); err != nil || len(all[0].Volumes) != 0 || len(all[0].Notes) != 1 {
		t.Errorf("a large file: %+v %v", all[0], err)
	}
	all = made()
	if err := Settle(t.Context(), moody{&oldServer{}, core.ErrNotFound}, all); err != nil || len(all[0].Volumes) != 1 || len(all[0].Copies) != 1 {
		t.Errorf("a folder: %+v %v", all[0], err)
	}
}

func TestAProjectOnAnotherMachineIsNotToldToCopy(t *testing.T) {
	i := Item{Kind: KindCompose, Host: "shop", Server: "second", Notes: []core.Text{noteProject}}
	if h := hold(i, nil, nil); h.Blocked.IsZero() || len(h.Notes) > 0 || len(i.Notes) != 1 {
		t.Errorf("blocked %v, notes %+v", h.Blocked.EN, h.Notes)
	}
}
