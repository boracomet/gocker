package movein

import (
	"strconv"
	"strings"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/lazyre"
)

// database is what both panels tell about one.
type database struct {
	engine                   string // postgresql, mysql, mariadb, mongodb, redis or another
	image                    string
	name, user, pass, master string // master is the password of root
	env                      []core.EnvVar
}

// ours names the ready-made app for an engine. KeyDB and Dragonfly speak the language of Redis, as Valkey does.
var ours = map[string]string{
	"postgresql": "postgresql", "mysql": "mysql", "mariadb": "mariadb", "mongodb": "mongodb",
	"redis": "valkey", "keydb": "valkey", "dragonfly": "valkey",
}

// setDatabase makes the item a database here: a ready-made one, or the image itself when it is PostgreSQL with extensions.
func (i *Item) setDatabase(d database) {
	i.Kind = KindDatabase
	id := ours[d.engine]
	if id == "" {
		i.Blocked = blockedEngine(d.engine)
		return
	}
	i.Source, i.Template = core.SourceTemplate, id
	pass := func(key, value string) {
		if value == "" || (id == "valkey" && strings.ContainsAny(value, "\"\\\n")) {
			i.note(notePassword)
			return
		}
		i.Env = append(i.Env, core.EnvVar{Key: key, Value: value, Secret: true})
	}
	plain := func(key, value string) {
		if value != "" {
			i.Env = append(i.Env, core.EnvVar{Key: key, Value: value})
		}
	}
	switch id {
	case "postgresql":
		plain("POSTGRES_DB", d.name)
		plain("POSTGRES_USER", d.user)
		pass("POSTGRES_PASSWORD", d.pass)
		if extended(d.image) {
			i.Source, i.Template, i.Image = core.SourceImage, "", d.image
			i.App.Port = 5432
			i.Volumes = []core.Volume{{Name: "data", Path: "/var/lib/postgresql/data"}}
			if major(d.image) >= 18 {
				i.Volumes[0].Path = "/var/lib/postgresql"
			}
		}
	case "mysql", "mariadb":
		prefix := strings.ToUpper(id) + "_"
		plain(prefix+"DATABASE", d.name)
		if d.user != "root" { // the image makes that one itself
			plain(prefix+"USER", d.user)
			pass(prefix+"PASSWORD", d.pass)
		} else if d.master == "" {
			d.master = d.pass
		}
		pass(prefix+"ROOT_PASSWORD", d.master)
	case "mongodb":
		plain("MONGO_INITDB_ROOT_USERNAME", d.user)
		pass("MONGO_INITDB_ROOT_PASSWORD", d.pass)
	case "valkey":
		pass("VALKEY_PASSWORD", d.pass)
	}
	i.setEnv(d.env)
	if id == "valkey" {
		i.note(noteCache)
	} else {
		i.note(noteData)
	}
}

var plainPostgres = lazyre.New(`^(?:(?:docker\.io/)?(?:library/)?postgres)(?:[:@]|$)`)

// extended tells whether an image brings more than PostgreSQL itself, such as PostGIS or pgvector.
func extended(image string) bool { return image != "" && !plainPostgres.MatchString(image) }

var firstNumber = lazyre.New(`\d+`)

func major(image string) int {
	tag := image[strings.LastIndexByte(image, ':')+1:]
	n, _ := strconv.Atoi(firstNumber.FindString(tag))
	return n
}
