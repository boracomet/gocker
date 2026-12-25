package movein

import (
	"fmt"
	"strings"
	"testing"

	"github.com/boracomet/gocker/internal/core"
)

func pieces(all []Piece) string {
	var out []string
	for _, p := range all {
		s := p.Kind + " " + p.Engine + p.Volume
		if p.Service != "" {
			s += "@" + p.Service
		}
		for _, c := range p.Copies {
			s += " " + strings.TrimPrefix(c.From.Name+c.From.Source, c.From.Name+"/var/lib/docker/volumes/") + ">" + c.Into
		}
		if p.Stores != nil {
			s += fmt.Sprintf(" not while %q", p.Stores)
		}
		if p.Inside {
			s += " inside"
		}
		out = append(out, s)
	}
	return strings.Join(out, "\n")
}

func afar(t *testing.T, i Item, s *oldServer) Holding {
	t.Helper()
	i.Server = "worker"
	all := Afar([]Item{i}, s.all, s.services)
	if err := Settle(t.Context(), s, all); err != nil {
		t.Fatal(err)
	}
	if i.Server != "worker" {
		t.Error("the list of the old panel was changed")
	}
	return all[0]
}

func TestAfarDatabase(t *testing.T) {
	s := &oldServer{all: []core.Neighbor{box(uuid, "postgres:17", labels("coolify.managed", "true"), volume("pg-1", "/var/lib/postgresql/data"), bind("/srv/pg.conf", "/etc/pg.conf"))}}
	i := item(Coolify, KindDatabase, uuid, func(i *Item) { i.Template = "postgresql" })
	came, all := afar(t, i, s).Come()
	same(t, "pieces", pieces(all), "database postgresql pg-1/_data>")
	if came.Template != "postgresql" || came.Image != "" || has(came.Notes, "Its data stays") || !has(i.Notes, "Its data stays") {
		t.Errorf("%+v", came)
	}

	// A cache begins empty, and what is blocked or not there stays as the old panel tells it.
	i.Template = "valkey"
	if _, all := afar(t, i, s).Come(); len(all) != 0 {
		t.Errorf("%+v", all)
	}
	i.Blocked = core.T("no", "hayır")
	if came, all := afar(t, i, s).Come(); len(all) != 0 || came.Blocked.IsZero() || came.Source == core.SourceImage {
		t.Errorf("%+v %+v", came, all)
	}
	i.Blocked, i.Host = core.Text{}, "somewhere-else"
	if h := afar(t, i, s); h.Found() {
		t.Error("found")
	} else if came, all := h.Come(); len(all) != 0 || !has(came.Notes, "Its data stays") {
		t.Errorf("%+v %+v", came, all)
	}
}

func TestAfarApp(t *testing.T) {
	s := &oldServer{all: []core.Neighbor{box("shop-abc123.1.x", "shop:3", inService("shop-abc123"), volume("up", "/app/uploads"), bind("/srv/app.toml", "/etc/app.toml"), bind("/var/run/docker.sock", "/var/run/docker.sock"))},
		services: []core.NeighborService{{Name: "shop-abc123", Replicas: 1, Labels: map[string]string{}}}, files: map[string]string{"id-shop-abc123.1.x:/etc/app.toml": "a=1"}}
	i := item(Dokploy, KindApp, "shop-abc123", func(i *Item) { i.Source, i.Image = core.SourceImage, "shop:2"; i.note(noteFiles) })
	came, all := afar(t, i, s).Come()
	same(t, "pieces", pieces(all), "files uploads up/_data>")
	same(t, "volumes", volumes(came), "uploads:/app/uploads")
	if came.Image != "shop:3" || len(came.Files) != 1 || has(came.Notes, "stay on the old") || !has(came.Notes, "steer Docker") {
		t.Errorf("%+v", came)
	}
	// Its image was made over there. No registry has it.
	i.Blocked = core.T("no code", "kod yok")
	if came, _ := afar(t, i, s).Come(); came.Blocked.IsZero() {
		t.Error("an image from another machine is used")
	}
	s.all[0].Image = "getmeili/meilisearch:v1"
	i.Blocked = core.Text{}
	_, all = afar(t, i, s).Come()
	same(t, "a store", pieces(all), `files uploads up/_data> not while [""]`)
}

func TestAfarProject(t *testing.T) {
	host, root := "tools-abc123", "/etc/dokploy/compose/tools-abc123"
	part := func(name string) func(*core.Neighbor) {
		return labels("com.docker.compose.project", host, "com.docker.compose.service", name, "com.docker.compose.project.working_dir", root+"/code")
	}
	s := &oldServer{all: []core.Neighbor{
		box(host+"-web-1", "web:1", part("web"), volume("up", "/up"), bind(root+"/code/web.conf", "/web.conf")),
		box(host+"-db-1", "docker.io/library/mariadb:11", part("db"), bind(root+"/code/db", "/var/lib/mysql"), bind(root+"/code/init", "/docker-entrypoint-initdb.d")),
		box(host+"-pg-1", "pgvector/pgvector:pg17", part("pg"), volume("pg", "/data"), own("PGDATA", "/data/here")),
		box(host+"-cache-1", "redis:7", part("cache"), volume("cache", "/data")),
		box(host+"-odd-1", "timescale/timescaledb:2", part("odd"), volume("odd", "/var/lib/postgresql/data")),
	}}
	text := "services:\n  web:\n    image: web:1\n    volumes: ['up:/up', './web.conf:/web.conf']\n  db:\n    image: mariadb:11\n    volumes: ['./db:/var/lib/mysql', './init:/docker-entrypoint-initdb.d']\n" +
		"  pg:\n    image: pgvector/pgvector:pg17\n    volumes: ['pg:/data']\n  cache:\n    image: redis:7\n    volumes: ['cache:/data']\n  odd:\n    image: timescale/timescaledb:2\n    volumes: ['odd:/var/lib/postgresql/data']\nvolumes: {up: {}, pg: {}, cache: {}, odd: {}}\n"
	came, all := afar(t, composeItem(Dokploy, host, core.SourceCompose, text), s).Come()
	same(t, "pieces", pieces(all), "database mariadb@db "+root+"/code/db>db inside\ndatabase postgresql@pg pg/_data>\nfiles cache cache/_data> not while [\"cache\"]\n"+
		"files compose-files "+root+"/code/init>init "+root+"/code/web.conf>web.conf\nfiles odd odd/_data> not while [\"odd\"]\nfiles up up/_data>")
	if !strings.Contains(came.Compose.Text, "./web.conf") {
		t.Errorf("%s", came.Compose.Text)
	}

	for service, want := range map[string]string{"web": host + "-web-1", "db": host + "-db-1", "none": ""} {
		if n, ok := Live(KindCompose, host, service, s.all); n.Name != want || ok != (want != "") {
			t.Errorf("%s: %q %v", service, n.Name, ok)
		}
	}
	s.all[0].Running = false
	if _, ok := Live(KindCompose, host, "web", s.all); ok {
		t.Error("it is stopped")
	}
	marks := labels("coolify.managed", "true")
	n, ok := Live(KindApp, uuid, "", []core.Neighbor{box(uuid+"-1", "a", marks), box(uuid+"-2", "a", marks), box(uuid+"-3", "a", marks, stopped)})
	if !ok || n.Name != uuid+"-2" {
		t.Errorf("%v %q", ok, n.Name)
	}
}

func TestEngineOf(t *testing.T) {
	for image, want := range map[string]string{"postgres:17": "postgresql", "library/postgres": "postgresql", "docker.io/library/mongo:8@sha256:abc": "mongodb", "mysql": "mysql", "registry.example.com:5000/postgres:17": "",
		"bitnami/mariadb:11": "", "supabase/postgres:15": "", "sha256:abc": "", "postgis/postgis:17-3.5": "postgresql"} {
		if got := EngineOf(image); got != want {
			t.Errorf("%s: %q", image, got)
		}
	}
	for image, want := range map[string]bool{"postgres:17": false, "bitnami/postgresql:17": true, "redis:7": true, "prodrigestivill/postgres-backup-local": false, "wordpress:6": false, "clickhouse/clickhouse-server": true} {
		if storesData(image) != want {
			t.Errorf("%s: %v", image, !want)
		}
	}
}
