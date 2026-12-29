package backup

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/lazyre"
)

// A database can write its data out while it works, consistent in itself. That is better than copying its files:
// nobody has to wait, and the result also fits a newer version of the database. The commands run inside the
// container of the app, with the tools and the password that are there.

const dumpAll = "*" // everything of the database server in one file

var dumpFile = lazyre.New(`^dumps/\d{1,5}$`)

// recipe is how one kind of database is written out and read again.
type recipe struct {
	names  string // prints the databases, one in a line; "" when dump writes all of them into one file
	extra  string // printed before them: a name for each other thing to dump
	dump   func(name string) string
	load   func(name string) string
	finish string // runs after everything is loaded
	ready  string // ends well when the database takes commands from everybody, and not only from its own set-up
	clean  string // runs the commands of a person on the database of the app, and ends at the first that fails; "" = it takes none
	own    string // prints the name of the database that the variables of the app name, the one clean works on
	count  string // prints how many tables a dump brought, "" when that takes too much memory to find out
}

const (
	pgSetup = `set -eu; export PGUSER="${POSTGRES_USER:-postgres}" PGPASSWORD="${POSTGRES_PASSWORD:-}" PGCONNECT_TIMEOUT=15 PGDATABASE=template1
q() { psql -XAtq -v ON_ERROR_STOP=1 -v db="${GOCKER_DB:-}" -v old="${GOCKER_OLD:-}" "$@"; }
`
	pgRoles = "roles\x00" // cannot be the name of a database

	mySetup = `set -eu; root="${MYSQL_ROOT_PASSWORD:-${MARIADB_ROOT_PASSWORD:-}}"; export MYSQL_PWD="$root"
if command -v mariadb >/dev/null 2>&1; then sql=mariadb dump=mariadb-dump more=; else sql=mysql dump=mysqldump more=--set-gtid-purged=OFF; fi
`
	// Base64 keeps each name on one line. The suffix keeps command substitution from trimming name bytes.
	myNames = `names=$("$sql" -uroot -N -B -r -e "SELECT REPLACE(TO_BASE64(CONVERT(schema_name USING utf8mb4)), CHAR(10), '') FROM information_schema.schemata WHERE schema_name NOT IN ('mysql','information_schema','performance_schema','sys') ORDER BY schema_name")
decodeName() {
name=$(printf %s "$1" | base64 -d && printf .) || return 1
name=${name%.}
[ -n "$name" ]
}
`
	mongoSetup = `set -eu; umask 077; conf=$(mktemp); trap 'rm -f "$conf"' EXIT
printf "password: '%s'\n" "$(printf %s "${MONGO_INITDB_ROOT_PASSWORD:-}" | sed "s/'/''/g")" > "$conf"
login() { tool=$1; shift; if [ -n "${MONGO_INITDB_ROOT_USERNAME:-}" ]; then "$tool" --config "$conf" -u "$MONGO_INITDB_ROOT_USERNAME" --authenticationDatabase admin "$@"; else "$tool" "$@"; fi; }
`
)

// head passes on exactly the bytes that were announced: some systems cannot tell a command where its input ends.
const feed = `head -c "$GOCKER_SIZE" | `

var mysql = recipe{
	dump: func(string) string {
		return mySetup + myNames + `
[ -n "$names" ] || exit ` + strconv.Itoa(exitEmpty) + `
set --
while IFS= read -r row; do
decodeName "$row"
set -- "$@" "$name"
done <<EOF
$names
EOF
exec "$dump" -uroot --default-character-set=utf8mb4 --single-transaction --quick --routines --events --triggers --hex-blob $more --add-drop-database --databases -- "$@"`
	},
	load: func(string) string { return mySetup + feed + `"$sql" -uroot --binary-mode` },
	// The user of the app may be another one than where the backup comes from.
	finish: mySetup + `user="${MYSQL_USER:-${MARIADB_USER:-}}"; [ -n "$user" ] || exit 0
quote() { printf %s "$1" | sed "s/[\\\\']/\\\\&/g"; }
` + myNames + `grants=$(
[ -n "$names" ] || exit 0
while IFS= read -r row; do
decodeName "$row" || exit 1
lower=$(printf '%s.' "$name" | LC_ALL=C tr '[:upper:]' '[:lower:]') || exit 1
case "$lower" in mysql.|information_schema.|performance_schema.|sys.) continue;; esac
target=$(printf '%s.' "$name" | sed 's/` + "`/``" + `/g; s/[\\_%]/\\&/g') || exit 1
printf 'GRANT ALL ON ` + "`%s`" + `.* TO '"'%s'@'%%'"';\n' "${target%.}" "$(quote "$user")"
done <<EOF
$names
EOF
)
[ -n "$grants" ] || exit 0
printf '%s\n' "$grants" | "$sql" -uroot --default-character-set=utf8mb4 --binary-mode`,
	own:   `printf %s "${MYSQL_DATABASE:-${MARIADB_DATABASE:-}}"`,
	clean: mySetup + feed + `"$sql" -uroot "${MYSQL_DATABASE:-${MARIADB_DATABASE:-}}"`,
	ready: mySetup + `"$sql" -h127.0.0.1 -uroot -N -B -e "SELECT 1"`,
	count: mySetup + `"$sql" -uroot -N -B -e "SELECT COUNT(*) FROM information_schema.tables WHERE table_type='BASE TABLE' AND table_schema NOT IN ('mysql','information_schema','performance_schema','sys')"`,
}

var engines = map[string]recipe{ // by the template of the catalogue
	"postgresql": {
		names: pgSetup + `q <<'S'
SELECT datname FROM pg_database WHERE datallowconn AND NOT datistemplate AND datname NOT LIKE 'gocker\_old\_%' ORDER BY 1;
S`,
		extra: pgRoles,
		dump: func(name string) string {
			if name == pgRoles {
				return pgSetup + `exec pg_dumpall --globals-only --no-tablespaces`
			}
			return pgSetup + `PGDATABASE="$GOCKER_DB" exec pg_dump -Fc`
		},
		load: func(name string) string {
			if name == pgRoles { // most of them exist already, which is fine; without a password in the variables theirs stays. Others on the machine can read the arguments of psql
				return pgSetup + feed + `psql -Xq >/dev/null 2>&1 || true
[ -z "$PGPASSWORD" ] || q -v name="$PGUSER" <<'S'
\set pass ` + "`printf %s \"$PGPASSWORD\"`" + `
ALTER ROLE :"name" WITH LOGIN SUPERUSER PASSWORD :'pass';
S`
			}
			// The old database is put aside and only deleted when the new one is complete.
			return pgSetup + `has=$(q <<'S'
SELECT 1 FROM pg_database WHERE datname = :'db';
S
)
back() { code=$?; trap '' HUP TERM; trap - EXIT; [ $code = 0 ] && return; q <<'S' >&2 || true
DROP DATABASE IF EXISTS :"db" WITH (FORCE);
S
[ -z "$has" ] || { q <<'S' >&2 || true
ALTER DATABASE :"old" RENAME TO :"db";
S
q <<'S' >&2 || true
ALTER DATABASE :"db" WITH ALLOW_CONNECTIONS true;
S
}; exit $code; }
if [ -n "$has" ]; then
q <<'S' >/dev/null
ALTER DATABASE :"db" WITH ALLOW_CONNECTIONS false;
SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE datname = :'db';
S
n=0; until q <<'S'
ALTER DATABASE :"db" RENAME TO :"old";
S
do n=$((n + 1)); if [ $n = 20 ]; then q <<'S'
ALTER DATABASE :"db" WITH ALLOW_CONNECTIONS true;
S
exit 1; fi; sleep 0.5; done; fi
trap back EXIT; trap 'exit 1' HUP TERM
` + feed + `pg_restore -C --exit-on-error -d template1
trap - EXIT HUP TERM
[ -z "$has" ] || q <<'S'
DROP DATABASE :"old" WITH (FORCE);
S`
		},
		own:   `printf %s "${POSTGRES_DB:-${POSTGRES_USER:-postgres}}"`,
		clean: pgSetup + `export PGDATABASE="${POSTGRES_DB:-$PGUSER}"; ` + feed + `q -v VERBOSITY=sqlstate -1 -f - >/dev/null`,
		ready: `pg_isready -q -h 127.0.0.1 -U "${POSTGRES_USER:-postgres}"`,
		count: pgSetup + `export PGDATABASE="$GOCKER_DB"; q <<'S'
SELECT count(*) FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace WHERE c.relkind IN ('r','p') AND n.nspname <> 'information_schema' AND n.nspname NOT LIKE 'pg\_%';
S`,
	},
	"mysql": mysql, "mariadb": mysql,
	"mongodb": {
		dump: func(string) string { return mongoSetup + `login mongodump --quiet --archive --gzip` },
		load: func(string) string {
			return mongoSetup + feed + `login mongorestore --quiet --archive --gzip --drop --nsExclude 'admin.*' --nsExclude 'config.*'`
		},
		ready: mongoSetup + `login mongodump --quiet --archive --db admin --collection system.version >/dev/null`,
	},
}

// official are the images of the databases themselves, dataIn is where they keep their data.
var (
	official = map[string]string{"postgres": "postgresql", "mysql": "mysql", "mariadb": "mariadb", "mongo": "mongodb"}
	dataIn   = map[string]string{"postgresql": "/var/lib/postgresql", "mysql": "/var/lib/mysql", "mariadb": "/var/lib/mysql", "mongodb": "/data/db"}
)

// engineOf tells which database an app is, "" when it is none that can write its data out.
func engineOf(app core.App) string {
	if engines[app.TemplateID].dump != nil {
		return app.TemplateID
	}
	image, _, _ := strings.Cut(app.Image, "@")
	image = strings.TrimPrefix(strings.TrimPrefix(image, "docker.io/"), "library/")
	name, _, _ := strings.Cut(image, ":")
	if app.Source != core.SourceImage || app.Driver != core.DriverDocker {
		return ""
	}
	return official[name]
}

// holdsAll tells whether a dump leaves out no folder of the app. Somebody who started a database from its image may
// have added others.
func (s *Service) holdsAll(ctx context.Context, app core.App) bool {
	if app.TemplateID == engineOf(app) {
		return true
	}
	vols, err := s.st.Volumes(ctx, app.ID)
	return err == nil && len(vols) == 1 && strings.HasPrefix(vols[0].Path+"/", dataIn[engineOf(app)]+"/")
}

const exitEmpty = 44 // a script found nothing to dump

var (
	errNoDump   = errors.New("this app does not write its data out") // so its files are copied
	errStartApp = core.Conflict("start_first", core.T(
		"Start this app first: its database has to run while the data goes back in.",
		"Önce bu uygulamayı başlatın: veriler geri yüklenirken veritabanının çalışıyor olması gerekir."))
	errOtherEngine = core.Conflict("other_database", core.T(
		"This backup comes from another kind of database, so it cannot go into this app.",
		"Bu yedek başka türde bir veritabanından geliyor, bu yüzden bu uygulamaya yüklenemez."))
	textDumpNote = core.T(
		"The database wrote its data out by itself, without stopping. The settings and variables of the app are not in here: they are part of the panel backup.",
		"Veritabanı verilerini durmadan kendisi yazdı. Uygulamanın ayarları ve değişkenleri burada değil, panel yedeğindedir.")
	errNotLoaded = &core.Error{Status: 500, Code: "not_loaded", Message: core.T(
		"The database did not take the data. The details are in Gocker's log.",
		"Veritabanı verileri kabul etmedi. Ayrıntılar Gocker günlüğünde.")}
)

// server is a running database whose data can be written out.
type server struct {
	recipe
	engine string
	app    core.App
	drv    core.Execer
	id     string // of the container
	user   string // who runs the commands, "" = that of the image
}

// serverOf returns errNoDump for everything that is not a running database.
func (s *Service) serverOf(ctx context.Context, app core.App) (*server, error) {
	engine := engineOf(app)
	if engine == "" || app.CurrentID == "" || app.Desired != core.StateRunning {
		return nil, errNoDump
	}
	drv, err := s.driver(app)
	if err != nil {
		return nil, err
	}
	x, ok := drv.(core.Execer)
	if !ok {
		return nil, errNoDump
	}
	all, err := drv.List(ctx)
	if err != nil {
		return nil, err
	}
	for _, in := range all {
		if in.AppID == app.ID && in.DeploymentID == app.CurrentID && in.Running {
			return &server{recipe: engines[engine], engine: engine, app: app, drv: x, id: in.ID}, nil
		}
	}
	return nil, errNoDump
}

// scriptError is a script that ended with an exit code. What it said is for the log only: it can hold data.
type scriptError struct {
	code int
	said string
}

func (e *scriptError) Error() string { return fmt.Sprintf("exit code %d: %s", e.code, e.said) }

func (d *server) run(ctx context.Context, script string, env []string, in io.Reader, out io.Writer) error {
	said := &tail{max: 2000}
	code, err := d.drv.Exec(ctx, d.id, core.ExecSpec{Cmd: []string{"sh", "-c", script}, Env: env, User: d.user, Stdin: in, Stdout: out, Stderr: said})
	if err == nil && code != 0 {
		err = &scriptError{code, strings.TrimSpace(string(said.b))}
	}
	return err
}

// tail keeps the end of what is written to it.
type tail struct {
	b   []byte
	max int
}

func (t *tail) Write(p []byte) (int, error) {
	t.b = append(t.b, p...)
	if len(t.b) > t.max {
		t.b = bytes.Clone(t.b[len(t.b)-t.max:])
	}
	return len(p), nil
}

// parts lists what is dumped, each into a file of its own.
func (d *server) parts(ctx context.Context) ([]string, error) {
	if d.names == "" {
		return []string{dumpAll}, nil
	}
	var out bytes.Buffer
	if err := d.run(ctx, d.names, nil, nil, &atMost{&out, 1 << 20, errors.New("too many databases")}); err != nil {
		return nil, err
	}
	parts := []string{d.extra}
	for name := range strings.Lines(out.String()) {
		if name = strings.TrimSuffix(name, "\n"); name != "" {
			parts = append(parts, name)
		}
	}
	return parts, nil
}

func (s *Service) backupByDump(ctx context.Context, r *record, app core.App) error {
	d, err := s.serverOf(ctx, app)
	if err == nil && !s.holdsAll(ctx, app) {
		err = errNoDump
	}
	if err != nil {
		return err
	}
	return s.saveDump(ctx, r, d)
}

func (s *Service) saveDump(ctx context.Context, r *record, d *server) error {
	return s.save(r, func(w io.Writer, work string) error {
		parts, err := d.parts(ctx)
		if err != nil {
			return err
		}
		m := newManifest(kindApp, s.now())
		m.Version, m.Note = dumpVersion, textDumpNote
		m.App = &manifestApp{ID: d.app.ID, Slug: d.app.Slug, Name: d.app.Name, Driver: d.app.Driver, Engine: d.engine}
		room := s.room()
		for i, name := range parts {
			f, err := s.dumpOne(ctx, d, name, copyName(work, i), room)
			if err != nil {
				return fmt.Errorf("database %q: %w", name, err)
			}
			room -= uint64(f.Size)
			f.Name = "dumps/" + strconv.Itoa(i)
			m.Files = append(m.Files, f)
		}
		return pack(ctx, w, m,
			func(i int) (io.ReadCloser, error) { return os.Open(copyName(work, i)) },
			func(i int) { logIf("temporary file not removed", os.Remove(copyName(work, i))) })
	})
}

func (s *Service) dumpOne(ctx context.Context, d *server, name, to string, room uint64) (manifestFile, error) {
	ctx, alive, stop := s.stalling(ctx)
	defer stop()
	sum := sha256.New()
	out := &roomWriter{s: s}
	err := createFile(to, func(w io.Writer) error {
		out.w = &atMost{io.MultiWriter(w, sum), room, errTooBig(d.app.Name)}
		return d.run(ctx, d.dump(name), []string{"GOCKER_DB=" + printable(name)}, nil, &watchedWriter{out, alive})
	})
	var ended *scriptError
	if errors.As(err, &ended) && ended.code == exitEmpty {
		return manifestFile{}, errNoDump
	}
	if err != nil {
		return manifestFile{}, stalled(ctx, err)
	}
	return manifestFile{Size: out.n, SHA256: hex.EncodeToString(sum.Sum(nil)), Dump: name}, nil
}

// printable keeps the zero byte of pgRoles out of a variable.
func printable(name string) string { return strings.ReplaceAll(name, "\x00", "") }

type watchedWriter struct {
	w io.Writer
	m moving
}

func (w *watchedWriter) Write(p []byte) (int, error) {
	n, err := w.w.Write(p)
	if n > 0 {
		w.m.t.Reset(w.m.limit)
	}
	return n, err
}

// fits checks that a dump goes back into the same kind of database.
func fits(m *manifest, app core.App) error {
	if m.App.Engine != engineOf(app) {
		return errOtherEngine
	}
	return nil
}

// loadPlan is for a restore that is not the plain one.
type loadPlan struct {
	only  func(name string) bool // the databases to load, nil = all
	blind bool                   // what the database holds now must not be kept, so there is no way back

	safety  *record // the copy of the data from before, nil = there is none
	changed bool    // the data may be another one now
}

// restoreDump lets the running database read a verified dump. Its current data is dumped first, and read again when
// something goes wrong. Databases that the backup does not know stay as they are.
func (s *Service) restoreDump(ctx context.Context, f *os.File, m *manifest, app core.App, from, userID string, how *loadPlan) error {
	d, err := s.serverOf(ctx, app)
	if errors.Is(err, errNoDump) {
		return errStartApp
	}
	if err != nil {
		return explain(err, textUnchanged)
	}
	if err := s.need(s.folder, m.size()); err != nil {
		return explain(err, textUnchanged)
	}
	if h, ok := s.o.Deployer.(holder); ok { // no new version in the middle of it
		defer h.Hold(app.ID)()
	}
	if how == nil {
		how = &loadPlan{}
	}
	if !how.blind {
		safety, end, err := s.begin(ctx, kindApp, app, userID, markSafety)
		if err != nil {
			return explain(err, textNotSaved)
		}
		defer end()
		err = s.saveDump(ctx, safety, d)
		if errors.Is(err, errNoDump) {
			err = s.forget(ctx, safety.ID)
		} else {
			err = s.finish(ctx, safety, err)
			how.safety = safety
		}
		if err != nil {
			return explain(err, textNotSaved)
		}
	}
	safety := how.safety
	ctx = context.WithoutCancel(ctx) // from here on it is finished or undone
	note := loading{Backup: from}
	if safety != nil {
		note.Safety = safety.CreatedAt
	}
	if err := s.keep(ctx, settingDump+app.ID, note); err != nil {
		return explain(err, textUnchanged)
	}
	defer func() { logIf("note not removed", s.drop(ctx, settingDump+app.ID), "app", app.ID) }()
	how.changed = true
	err = s.load(ctx, d, f, how.only)
	if err == nil {
		return nil
	}
	slog.Error("restore: the database did not take the data", "app", app.ID, "err", err)
	err = errNotLoaded.With(err)
	if safety == nil {
		return err
	}
	old, undo := s.openBackup(*safety)
	if undo == nil {
		undo = s.load(ctx, d, old, nil)
		old.Close()
	}
	if undo != nil {
		return explain(errors.Join(err, undo), partMissing(safety.CreatedAt))
	}
	how.changed = false
	return explain(err, textUndone)
}

func partMissing(safety int64) core.Text {
	return core.Tf(
		"Part of the data may be missing now. The earlier data is in the backup of %s, which was made just before: restore that one.",
		"Verilerin bir kısmı şu an eksik olabilir. Önceki veriler hemen öncesinde alınan %s tarihli yedekte: onu geri yükleyin.", time.UnixMilli(safety).Format("2006-01-02 15:04"))
}

// tellLoading speaks up about databases that were reading a backup when Gocker ended.
func (s *Service) tellLoading(ctx context.Context) error {
	rows, err := s.st.DB.QueryContext(ctx, `SELECT key, value FROM settings WHERE key LIKE ? || '%'`, settingDump)
	if err != nil {
		return err
	}
	defer rows.Close()
	notes := map[string]loading{}
	for rows.Next() {
		var key, raw string
		if err := rows.Scan(&key, &raw); err != nil {
			return err
		}
		var l loading
		if err := json.Unmarshal([]byte(raw), &l); err != nil {
			return err
		}
		notes[strings.TrimPrefix(key, settingDump)] = l
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return err
	}
	for id, l := range notes {
		app, err := s.st.App(ctx, id)
		if err != nil {
			return err
		}
		what := errNotLoaded.Message
		if l.Safety != 0 {
			what = partMissing(l.Safety)
		}
		if err := errors.Join(s.setNote(ctx, l.Backup, what), s.drop(ctx, settingDump+id)); err != nil {
			return err
		}
		s.tellRestore(ctx, app, core.SeverityCritical, what)
	}
	return nil
}

// load reads the dumps in f into the database, all of them or only those that only wants.
func (s *Service) load(ctx context.Context, d *server, f io.ReadSeeker, only func(string) bool) error {
	var failed error
	_, err := unpackAgain(ctx, f, kindApp, nil, func(part manifestFile, in io.Reader) error {
		if only != nil && !only(part.Dump) {
			return nil
		}
		ctx, alive, stop := s.stalling(ctx)
		defer stop()
		env := []string{"GOCKER_DB=" + printable(part.Dump), "GOCKER_OLD=gocker_old_" + strings.ToLower(core.NewID("db")[3:]), "GOCKER_SIZE=" + strconv.FormatInt(part.Size, 10)}
		failed = stalled(ctx, d.run(ctx, d.recipe.load(part.Dump), env, &watched{in, alive}, nil))
		return failed
	})
	if failed == nil && err == nil && d.finish != "" {
		logIf("the app's user got no rights on the restored databases", d.run(ctx, d.finish, nil, nil, nil), "app", d.app.ID)
	}
	if failed != nil {
		return failed
	}
	return err
}
