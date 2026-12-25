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

// Load tells how a dump or a folder from anywhere gets into an app that is here already. engine is its ready-made
// database, here a filter of the docker command as in Steps. The commands run where the app runs.
func Load(engine, here string, volumes []core.Volume) []Step {
	here = `$(docker ps -q --filter ` + here + ` | head -n 1)`
	if d, ok := dumps[engine]; ok {
		into := func(program, file string) string {
			return `docker exec -i ` + here + ` sh -c '` + program + `' < ` + file
		}
		switch engine {
		case "postgresql":
			return []Step{
				{core.T("A file with SQL, made with pg_dump. Messages about a role that does not exist do no harm:", "pg_dump ile oluşturulmuş, SQL içeren bir dosya. Var olmayan bir rolden (role) söz eden iletiler zararsızdır:"), into(`exec psql -q -U "$POSTGRES_USER" -d "$POSTGRES_DB"`, "dump.sql")},
				{core.T("A file made with pg_dump -Fc. Tables with the same names are replaced:", "pg_dump -Fc ile oluşturulmuş bir dosya. Aynı addaki tabloların yerine geçer:"), into(d[1], "backup.dump")},
			}
		case "mongodb":
			return []Step{{core.T("A file made with mongodump --archive --gzip. Collections with the same names are replaced:", "mongodump --archive --gzip ile oluşturulmuş bir dosya. Aynı addaki koleksiyonların yerine geçer:"), into(d[1], "dump.archive.gz")}}
		}
		return []Step{{core.T("A file with SQL, made with mysqldump, mariadb-dump or phpMyAdmin. Tables with the same names are usually replaced:", "mysqldump, mariadb-dump ya da phpMyAdmin ile oluşturulmuş, SQL içeren bir dosya. Aynı addaki tabloların yerine genellikle dosyadakiler geçer:"), into(d[1], "dump.sql")}}
	}
	var out []Step
	for _, v := range volumes {
		if strings.ContainsFunc(v.Path, func(r rune) bool { return r == '\'' || r < ' ' }) {
			continue
		}
		// What docker cp writes belongs to root, and the app could not change it.
		to := `'` + v.Path + `'`
		out = append(out, Step{core.Tf("Everything in the folder %[1]s goes into %[2]s. Files with the same names are replaced:", "%[1]s klasöründeki her şey %[2]s içine gider. Aynı addaki dosyaların yerine geçer:", v.Name, v.Path),
			`app=` + here + ` && owner=$(docker exec "$app" stat -c %u:%g ` + to + `) && docker cp ./` + v.Name + `/. "$app":` + to + ` && docker exec -u 0 "$app" chown -R "$owner" ` + to})
	}
	return out
}

func plainName(s string) bool {
	return s != "" && s[0] != '-' && !strings.ContainsFunc(s, func(r rune) bool {
		return (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9') && r != '-' && r != '_' && r != '.'
	})
}
