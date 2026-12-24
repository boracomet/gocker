package movein

import (
	"path"
	"strings"

	"github.com/boracomet/gocker/internal/core"
)

// Step is something a person runs to bring data along.
type Step struct {
	Title   core.Text `json:"title"`
	Command string    `json:"command"`
}

var (
	stepOut = core.T("On the old server. It writes everything into a file:", "Eski sunucuda. Her şeyi bir dosyaya yazar:")
	stepIn  = core.T("Then on this server, in the folder you copied that file to:", "Sonra bu sunucuda, o dosyayı kopyaladığınız klasörde:")
	stepInF = core.T("Then on this server, once the app has been published here. Restart it afterwards:", "Sonra bu sunucuda, uygulama burada yayınlandıktan sonra. Ardından yeniden başlatın:")
)

// dumps are the programs of the images, out and in. They find their passwords in the container, on both sides, so none
// is in a command that somebody copies.
var dumps = map[string][2]string{
	"postgresql": {
		`exec pg_dump -Fc -U "${POSTGRES_USER:-postgres}" "${POSTGRES_DB:-${POSTGRES_USER:-postgres}}"`,
		`exec pg_restore --clean --if-exists --no-owner -U "$POSTGRES_USER" -d "$POSTGRES_DB"`},
	"mysql": {
		`exec mysqldump --single-transaction --routines --triggers --set-gtid-purged=OFF -uroot -p"$MYSQL_ROOT_PASSWORD" "$MYSQL_DATABASE"`,
		`exec mysql -uroot -p"$MYSQL_ROOT_PASSWORD" "$MYSQL_DATABASE"`},
	"mariadb": {
		`exec mariadb-dump --single-transaction --routines --triggers -uroot -p"${MARIADB_ROOT_PASSWORD:-$MYSQL_ROOT_PASSWORD}" "${MARIADB_DATABASE:-$MYSQL_DATABASE}"`,
		`exec mariadb -uroot -p"$MARIADB_ROOT_PASSWORD" "$MARIADB_DATABASE"`},
	"mongodb": {
		`exec mongodump --quiet --archive --gzip -u "$MONGO_INITDB_ROOT_USERNAME" -p "$MONGO_INITDB_ROOT_PASSWORD" --authenticationDatabase admin`,
		`exec mongorestore --quiet --archive --gzip --drop --nsExclude "admin.*" -u "$MONGO_INITDB_ROOT_USERNAME" -p "$MONGO_INITDB_ROOT_PASSWORD" --authenticationDatabase admin`},
}

// Steps tells how the data of an item comes to the app it became. here is a filter of the docker command that finds its
// container on this machine.
func (i Item) Steps(slug, here string) []Step {
	if !plainName(i.Host) || i.Kind == KindCompose { // each of its containers would need its own
		return nil
	}
	// The old panels put a number or a date behind the name. A preview of the app has a word there.
	there := `$(docker ps -q --filter 'name=^/?` + i.Host + `([.-][0-9]|$)' | head -n 1)`
	here = `$(docker ps -q --filter ` + here + ` | head -n 1)`
	engine := i.Template
	if i.Kind == KindDatabase && engine == "" { // PostgreSQL with extensions keeps its own image
		engine = "postgresql"
	}
	if d, ok := dumps[engine]; ok {
		file := slug + ".dump"
		return []Step{
			{stepOut, `docker exec ` + there + ` sh -c '` + d[0] + `' > ` + file},
			{stepIn, `docker exec -i ` + here + ` sh -c '` + d[1] + `' < ` + file},
		}
	}
	var out []Step
	if i.Kind == KindApp {
		for _, v := range i.Volumes {
			if strings.ContainsFunc(v.Path, func(r rune) bool { return r == '\'' || r < ' ' }) {
				continue
			}
			file := slug + "-" + v.Name + ".tar"
			out = append(out,
				Step{core.Tf("On the old server, while the app is still running there. It packs the folder %s:", "Eski sunucuda, uygulama orada hâlâ çalışırken. %s klasörünü paketler:", v.Path), `docker cp ` + there + `:'` + v.Path + `' - > ` + file},
				Step{stepInF, `docker cp -a - ` + here + `:'` + path.Dir(v.Path) + `' < ` + file})
		}
	}
	return out
}

func plainName(s string) bool {
	return s != "" && s[0] != '-' && !strings.ContainsFunc(s, func(r rune) bool {
		return (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9') && r != '-' && r != '_' && r != '.'
	})
}
