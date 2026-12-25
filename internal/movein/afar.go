package movein

import (
	"cmp"
	"slices"
	"strings"

	"github.com/boracomet/gocker/internal/compose"
	"github.com/boracomet/gocker/internal/core"
)

// The old panel can be on another machine that Gocker reaches. Its apps are made here as the old panel tells them, and
// what they have stored is copied from there while they go on.

// The kinds of a Piece.
const (
	PieceDatabase = "database" // it writes its data out by itself while it runs
	PieceFiles    = "files"
)

// Piece is one part of what an app has stored over there.
type Piece struct {
	Kind    string   `json:"kind"`
	Engine  string   `json:"engine,omitempty"`  // of a database, as the catalogue calls it
	Service string   `json:"service,omitempty"` // of a database in a compose project
	Name    string   `json:"name,omitempty"`    // of the container with the database
	Volume  string   `json:"volume,omitempty"`  // the storage here that files go into
	Copies  []Copy   `json:"copies"`            // the files; of a database where it keeps them, which only tells its size
	Stores  []string `json:"stores,omitempty"`  // services that must not run while their files are copied, "" for the app itself
	Inside  bool     `json:"inside,omitempty"`  // the database keeps its data among the files of its project
}

// Afar is OnServer for the containers of another machine.
func Afar(items []Item, neighbors []core.Neighbor, services []core.NeighborService) []Holding {
	items = slices.Clone(items)
	for n := range items {
		items[n].Server = ""
	}
	return OnServer(items, neighbors, services)
}

// Found tells whether a container of the item is there.
func (h Holding) Found() bool { return len(h.live) > 0 }

// Come returns the item as it is made here when its data is copied from another machine, and what there is to copy. Its
// image stays over there, so an item without a source we can reach stays blocked.
func (h Holding) Come() (Item, []Piece) {
	if !h.Found() || !h.told.Blocked.IsZero() || !h.Blocked.IsZero() {
		return h.told, nil
	}
	i, pieces := h.told, h.pieces()
	if h.Kind != KindDatabase { // a ready-made one here is not made like its container there
		i = h.Item
	}
	i.Notes = slices.Clone(i.Notes)
	if h.Kind == KindApp {
		for _, t := range h.Reaches {
			i.note(t)
		}
	}
	if len(pieces) > 0 {
		i.forget(noteData, noteFiles)
	}
	return i, pieces
}

// part is a container of the item with the name it has in the compose file.
type part struct {
	service string
	core.Neighbor
}

func (h Holding) parts() (out []part) {
	if h.Kind != KindCompose {
		return []part{{"", h.live[0]}}
	}
	for _, name := range slices.Sorted(keysOf(h.Adopt)) {
		if n := slices.IndexFunc(h.live, func(c core.Neighbor) bool { return c.ID == h.Adopt[name] }); n >= 0 {
			out = append(out, part{name, h.live[n]})
		}
	}
	return out
}

func (h Holding) pieces() (out []Piece) {
	parts, kept := h.parts(), map[int]bool{} // kept are the copies that a database brings by itself
	for _, p := range parts {
		engine := EngineOf(p.Image)
		if h.Kind == KindDatabase {
			engine = cmp.Or(h.told.Template, "postgresql")
		}
		if _, ok := dumps[engine]; !ok {
			continue
		}
		d := Piece{Kind: PieceDatabase, Engine: engine, Service: p.service, Name: p.Name, Copies: []Copy{}}
		for n, c := range h.Copies {
			if m, ok := p.mounts(c.From); ok && holdsData(engine, p.Env["PGDATA"], m.Path) {
				d.Copies, kept[n] = append(d.Copies, c), true
				d.Inside = d.Inside || c.Volume == compose.FilesStore
			}
		}
		out = append(out, d)
	}
	if h.Kind == KindDatabase {
		return out
	}
	for n, c := range h.Copies {
		if kept[n] {
			continue
		}
		at := slices.IndexFunc(out, func(p Piece) bool { return p.Kind == PieceFiles && p.Volume == c.Volume })
		if at < 0 {
			at, out = len(out), append(out, Piece{Kind: PieceFiles, Volume: c.Volume, Copies: []Copy{}})
		}
		f := &out[at]
		f.Copies = append(f.Copies, c)
		for _, p := range parts {
			if _, ok := p.mounts(c.From); ok && storesData(p.Image) && !slices.Contains(f.Stores, p.service) {
				f.Stores = append(f.Stores, p.service)
			}
		}
	}
	return out
}

func (p part) mounts(from core.NeighborMount) (core.NeighborMount, bool) {
	n := slices.IndexFunc(p.Mounts, func(m core.NeighborMount) bool {
		return m.Kind == from.Kind && m.Name == from.Name && m.Source == from.Source
	})
	if n < 0 {
		return core.NeighborMount{}, false
	}
	return p.Mounts[n], true
}

// EngineOf names the database in an official image, "" when it is another image. Only those keep their password where the
// commands that copy a database look for it.
func EngineOf(image string) string {
	name := imageName(image)
	if at := strings.LastIndexByte(name, ':'); at > strings.LastIndexByte(name, '/') {
		name = name[:at]
	}
	name = strings.TrimPrefix(strings.TrimPrefix(name, "docker.io/"), "library/")
	switch name {
	case "postgres", "postgis/postgis", "pgvector/pgvector", "imresamu/postgis":
		return "postgresql"
	case "mysql", "mariadb":
		return name
	case "mongo":
		return "mongodb"
	}
	return ""
}

func holdsData(engine, pgdata, at string) bool {
	for _, dir := range map[string][]string{
		"postgresql": {"/var/lib/postgresql", pgdata}, "mysql": {"/var/lib/mysql"}, "mariadb": {"/var/lib/mysql"}, "mongodb": {"/data/db", "/data/configdb"},
	}[engine] {
		if dir != "" && (below(at, dir) || below(dir, at)) {
			return true
		}
	}
	return false
}

var stores = []string{"postgres", "timescale", "mysql", "mariadb", "percona", "mongo", "redis", "valkey", "keydb", "dragonfly", "memcached", "clickhouse",
	"elasticsearch", "opensearch", "meilisearch", "typesense", "qdrant", "weaviate", "milvus", "influxdb", "victoria", "prometheus", "loki", "cassandra", "scylla",
	"couchdb", "couchbase", "neo4j", "arangodb", "surrealdb", "rethinkdb", "cockroach", "rabbitmq", "kafka", "redpanda", "nats", "etcd", "zookeeper", "consul", "mssql", "firebird", "oracle"}

// storesData recognises programs that write their files all the time. A copy of such files taken in between is often
// broken, and nobody would notice at once.
func storesData(image string) bool {
	name := strings.ToLower(imageName(image))
	return EngineOf(image) == "" && !strings.Contains(name, "backup") && !strings.Contains(name, "exporter") &&
		slices.ContainsFunc(stores, func(s string) bool { return strings.Contains(name, s) })
}

// Live finds the container of an item, or of one service of it, that runs right now. Every new version over there gives
// it another name.
func Live(kind, host, service string, neighbors []core.Neighbor) (core.Neighbor, bool) {
	i := Item{Kind: kind, Host: host}
	var best core.Neighbor
	var sure bool // the names of some projects end in something random, which can look like another service
	for _, n := range neighbors {
		mine, preview := i.owns(n)
		if !mine || preview || !n.Running || n.Name == host+"-proxy" {
			continue
		}
		exact := true
		if kind == KindCompose {
			name := serviceOf(n, host)
			if exact = name == service; !exact && !strings.HasPrefix(name, service+"-") || strings.EqualFold(n.Labels["com.docker.compose.oneoff"], "true") {
				continue
			}
		}
		if best.ID == "" || exact && !sure || exact == sure && n.Name > best.Name {
			best, sure = n, exact
		}
	}
	return best, best.ID != ""
}
