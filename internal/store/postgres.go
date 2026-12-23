package store

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"net"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/stdlib"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/secret"
)

// PostgreSQL instead of the file. Every module writes its SQL once, for SQLite; this file makes PostgreSQL
// understand it. The differences are few: placeholders, the types of the schema, texts that ignore upper and lower
// case, and that only one change at a time is made. The last one is what the modules rely on when they look first and
// change afterwards, so here every change takes the same lock.

// IsPostgres tells whether source is the address of a PostgreSQL database and not a file.
func IsPostgres(source string) bool {
	return strings.HasPrefix(source, "postgres://") || strings.HasPrefix(source, "postgresql://")
}

// Postgres reports whether the data lives in PostgreSQL.
func (s *Store) Postgres() bool { return s.pg }

var (
	errNoPostgres = &core.Error{Status: 503, Code: "postgres_unreachable", Message: core.T(
		"Gocker cannot reach the PostgreSQL database. Check that it runs, and that the address, name and password are right.",
		"Gocker PostgreSQL veritabanına ulaşamıyor. Çalıştığını ve adresin, adın, parolanın doğru olduğunu kontrol edin.")}
	errPostgresTaken = &core.Error{Status: 409, Code: "postgres_taken", Message: core.T(
		"Another Gocker already uses this PostgreSQL database. Every panel needs a database of its own.",
		"Bu PostgreSQL veritabanını başka bir Gocker kullanıyor. Her panelin kendine ait bir veritabanı olmalı.")}
	errNoCollation = &core.Error{Status: 500, Code: "postgres_no_icu", Message: core.T(
		"This PostgreSQL was built without ICU, which Gocker needs to compare names. The official packages and images have it.",
		"Bu PostgreSQL, Gocker'ın adları karşılaştırmak için ihtiyaç duyduğu ICU olmadan derlenmiş. Resmî paketlerde ve imajlarda ICU vardır.")}
)

const (
	bootWait   = 40 * time.Second // after a power cut both start at the same time
	pgLock     = `SELECT pg_advisory_xact_lock(hashtext('gocker change ' || current_schema()))`
	pgAlone    = `SELECT pg_try_advisory_lock(hashtext('gocker panel ' || current_schema()))`
	pgNotAlone = `SELECT pg_advisory_unlock(hashtext('gocker panel ' || current_schema()))`
)

func openPostgres(source string, box *secret.Box) (*Store, error) {
	cfg, err := pgx.ParseConfig(source)
	if err != nil {
		return nil, errNoPostgres.With(errors.New("the address cannot be read")) // the error of pgx may repeat the password
	}
	cfg.DefaultQueryExecMode = pgx.QueryExecModeExec // the types come from Go; works behind a connection pooler too
	if cfg.ConnectTimeout == 0 {
		cfg.ConnectTimeout = 10 * time.Second
	}
	if cfg.RuntimeParams["application_name"] == "" {
		cfg.RuntimeParams["application_name"] = "gocker"
	}
	db := sql.OpenDB(pgConnector{stdlib.GetConnector(*cfg)})
	db.SetMaxOpenConns(6) // one of them is kept by Alone
	db.SetMaxIdleConns(2)
	db.SetConnMaxIdleTime(5 * time.Minute)
	s := &Store{DB: db, Box: box, pg: true}
	ctx := context.Background()
	for end := time.Now().Add(bootWait); ; time.Sleep(time.Second) {
		if err = db.PingContext(ctx); err == nil || !notYet(err) || time.Now().After(end) {
			break
		}
	}
	if err != nil {
		err = errNoPostgres.With(err)
	} else {
		err = s.prepare(ctx)
	}
	if err != nil {
		_ = db.Close()
		return nil, err
	}
	return s, nil
}

// notYet tells that the server may still be starting: nobody listens, or it says so itself.
func notYet(err error) bool {
	var pg *pgconn.PgError
	if errors.As(err, &pg) {
		return pg.Code == "57P03"
	}
	var op *net.OpError
	var dns *net.DNSError
	return errors.As(err, &op) && !errors.As(err, &dns)
}

// Alone makes sure that no other panel works with the same database. A file is guarded by the lock of its folder.
func (s *Store) Alone(ctx context.Context) (release func(), err error) {
	if !s.pg {
		return func() {}, nil
	}
	c, err := s.DB.Conn(ctx)
	if err != nil {
		return nil, err
	}
	var got bool
	if err = c.QueryRowContext(ctx, pgAlone).Scan(&got); err == nil && !got {
		err = errPostgresTaken
	}
	if err != nil {
		return nil, errors.Join(err, c.Close())
	}
	return func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, _ = c.ExecContext(ctx, pgNotAlone)                   // at once: the server may take a moment to notice that we hung up
		_ = c.Raw(func(any) error { return driver.ErrBadConn }) // closes the connection, and the lock ends with it in any case
		_ = c.Close()
	}, nil
}

// migratePostgres brings the schema up to date in one step.
func (s *Store) migratePostgres(ctx context.Context) error {
	return s.Tx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS gocker_schema (version BIGINT NOT NULL)`); err != nil {
			return err
		}
		var v int
		if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(version), 0) FROM gocker_schema`).Scan(&v); err != nil {
			return err
		}
		if v > len(migrations) {
			return errNewer(v)
		}
		if v == len(migrations) {
			return nil
		}
		if v == 0 {
			if _, err := tx.ExecContext(ctx, pgHelpers); err != nil {
				return errNoCollation.With(err)
			}
		}
		for ; v < len(migrations); v++ {
			if _, err := tx.ExecContext(ctx, pgSchema(migrations[v])); err != nil {
				return fmt.Errorf("migration %d: %w", v+1, err)
			}
			if v == 0 {
				if err := seedRoles(ctx, tx); err != nil {
					return err
				}
			}
		}
		_, err := tx.ExecContext(ctx, `DELETE FROM gocker_schema; INSERT INTO gocker_schema (version) VALUES (`+strconv.Itoa(v)+`)`)
		return err
	})
}

// pgHelpers are the two things of SQLite that our queries use and PostgreSQL does not have. json_extract always
// answers text here; whoever needs a number writes CAST(… AS BIGINT), which both understand.
const pgHelpers = `
CREATE COLLATION IF NOT EXISTS nocase (provider = icu, locale = 'und-u-ks-level2', deterministic = false);
CREATE FUNCTION json_extract(doc text, path text) RETURNS text LANGUAGE sql IMMUTABLE AS
$$ SELECT CASE WHEN doc = '' THEN NULL ELSE doc::jsonb #>> string_to_array(substr(path, 3), '.') END $$;`

// ordered are the tables whose rows are read in the order they were written, which SQLite numbers by itself.
var ordered = []string{"roles", "backups"}

var (
	ddlComment = regexp.MustCompile(`--[^\n]*`)
	ddlStrict  = regexp.MustCompile(`\)\s*STRICT(, WITHOUT ROWID)?`)
	ddlNumber  = regexp.MustCompile(`\bINTEGER PRIMARY KEY\b`)
	ddlText    = regexp.MustCompile(`\bTEXT\b([^,\n;]*)`)
	ddlTable   = regexp.MustCompile(`CREATE TABLE (\w+) \(`)
)

// pgSchema turns a migration into what PostgreSQL calls the same things.
func pgSchema(ddl string) string {
	ddl = ddlComment.ReplaceAllString(ddl, "")
	ddl = ddlStrict.ReplaceAllString(ddl, ")")
	ddl = ddlNumber.ReplaceAllString(ddl, "BIGINT GENERATED BY DEFAULT AS IDENTITY PRIMARY KEY")
	ddl = strings.NewReplacer("INTEGER", "BIGINT", "REAL", "DOUBLE PRECISION", "BLOB", "BYTEA").Replace(ddl)
	// SQLite compares the bytes. The language of the server must not change the order of a list.
	ddl = ddlText.ReplaceAllStringFunc(ddl, func(m string) string {
		if strings.Contains(m, "COLLATE") {
			return m
		}
		return `TEXT COLLATE "C"` + strings.TrimPrefix(m, "TEXT")
	})
	return ddlTable.ReplaceAllStringFunc(ddl, func(m string) string {
		for _, name := range ordered {
			if m == "CREATE TABLE "+name+" (" {
				return m + "rowid BIGINT GENERATED BY DEFAULT AS IDENTITY, "
			}
		}
		return m
	})
}

var pgQueries sync.Map // our SQL → theirs; there are a few hundred at most

func pgQuery(q string) string {
	if v, ok := pgQueries.Load(q); ok {
		return v.(string)
	}
	v := numbered(q)
	if len(q) < 4096 { // lists of rows are built on the way and never come twice
		pgQueries.Store(q, v)
	}
	return v
}

// numbered writes $1 for ?, and $1 for ?1.
func numbered(q string) string {
	if !strings.Contains(q, "?") {
		return q
	}
	var b strings.Builder
	n, quoted := 0, false
	for i := 0; i < len(q); i++ {
		c := q[i]
		if c == '\'' {
			quoted = !quoted
		}
		if c != '?' || quoted {
			b.WriteByte(c)
			continue
		}
		b.WriteByte('$')
		if i+1 < len(q) && q[i+1] >= '1' && q[i+1] <= '9' {
			continue // the number follows
		}
		n++
		b.WriteString(strconv.Itoa(n))
	}
	return b.String()
}

type pgConnector struct{ driver.Connector }

func (c pgConnector) Connect(ctx context.Context) (driver.Conn, error) {
	conn, err := c.Connector.Connect(ctx)
	if err != nil {
		return nil, err
	}
	return &pgConn{Conn: conn.(*stdlib.Conn)}, nil
}

// pgConn is a connection that speaks our SQL. It has no Prepare of its own, because nothing here uses one.
type pgConn struct {
	*stdlib.Conn
	inTx bool
}

type pgTx struct {
	driver.Tx
	c *pgConn
}

func (t pgTx) Commit() error   { t.c.inTx = false; return t.Tx.Commit() }
func (t pgTx) Rollback() error { t.c.inTx = false; return t.Tx.Rollback() }

// BeginTx takes the lock of all changes, unless the transaction only reads.
func (c *pgConn) BeginTx(ctx context.Context, o driver.TxOptions) (driver.Tx, error) {
	tx, err := c.Conn.BeginTx(ctx, o)
	if err != nil {
		return nil, err
	}
	if !o.ReadOnly {
		if _, err := c.Conn.ExecContext(ctx, pgLock, nil); err != nil {
			return nil, errors.Join(err, tx.Rollback())
		}
	}
	c.inTx = true
	return pgTx{tx, c}, nil
}

// ExecContext makes a single change wait for the same lock. Otherwise it could slip in between the look and the
// change of somebody else's transaction, which cannot happen with SQLite.
func (c *pgConn) ExecContext(ctx context.Context, q string, args []driver.NamedValue) (driver.Result, error) {
	if c.inTx {
		return c.Conn.ExecContext(ctx, pgQuery(q), args)
	}
	tx, err := c.BeginTx(ctx, driver.TxOptions{})
	if err != nil {
		return nil, err
	}
	r, err := c.Conn.ExecContext(ctx, pgQuery(q), args)
	if err != nil {
		return nil, errors.Join(err, tx.Rollback())
	}
	return r, tx.Commit()
}

func (c *pgConn) QueryContext(ctx context.Context, q string, args []driver.NamedValue) (driver.Rows, error) {
	return c.Conn.QueryContext(ctx, pgQuery(q), args)
}

func (c *pgConn) PrepareContext(ctx context.Context, q string) (driver.Stmt, error) {
	return c.Conn.PrepareContext(ctx, pgQuery(q))
}

func (c *pgConn) ResetSession(ctx context.Context) error {
	c.inTx = false
	return c.Conn.ResetSession(ctx)
}

// CheckNamedValue sends true as 1, as SQLite keeps it, and only text that PostgreSQL accepts: a browser may call
// itself anything, and somebody's name in a commit may be written in an old encoding.
func (c *pgConn) CheckNamedValue(v *driver.NamedValue) error {
	x, err := driver.DefaultParameterConverter.ConvertValue(v.Value)
	if err != nil {
		return err
	}
	switch y := x.(type) {
	case bool:
		x = int64(0)
		if y {
			x = int64(1)
		}
	case string:
		x = strings.ToValidUTF8(strings.ReplaceAll(y, "\x00", ""), "\uFFFD")
	}
	v.Value = x
	return nil
}

func pgCode(err error) string {
	var e *pgconn.PgError
	if errors.As(err, &e) {
		return e.Code
	}
	return ""
}
