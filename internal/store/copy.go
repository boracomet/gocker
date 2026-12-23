package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"

	"modernc.org/sqlite"
)

// Copies of the whole database. The copy is always a SQLite file, whatever the panel uses, so a backup can be put
// back into either, and a panel can move from one to the other.

// Snapshot writes the database as it is at one moment into a file. The file must exist and be empty.
func (s *Store) Snapshot(ctx context.Context, name string) error {
	if !s.pg {
		_, err := s.DB.ExecContext(ctx, `VACUUM INTO ?`, name)
		return err
	}
	to, err := Open(name, nil)
	if err != nil {
		return err
	}
	from, err := s.DB.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err == nil {
		err = errors.Join(to.Tx(ctx, func(tx *sql.Tx) error { return copyRows(ctx, tx, from, tx, false) }), ignoreDone(from.Rollback()))
	}
	if err == nil { // one file, without the two that SQLite keeps beside it
		_, err = to.DB.ExecContext(ctx, `PRAGMA wal_checkpoint(TRUNCATE)`)
	}
	return errors.Join(err, to.Close())
}

// Size is about how much space a snapshot takes.
func (s *Store) Size(ctx context.Context) (bytes uint64, err error) {
	q := `SELECT page_count * page_size FROM pragma_page_count, pragma_page_size`
	if s.pg {
		q = `SELECT COALESCE(SUM(pg_total_relation_size(c.oid)), 0)::bigint FROM pg_class c WHERE c.relkind = 'r' AND c.relnamespace = current_schema()::regnamespace`
	}
	return bytes, s.DB.QueryRowContext(ctx, q).Scan(&bytes)
}

// Empty tells that nobody has an account yet, so there is nothing to lose.
func (s *Store) Empty(ctx context.Context) (yes bool, err error) {
	return yes, s.DB.QueryRowContext(ctx, `SELECT NOT EXISTS (SELECT 1 FROM users)`).Scan(&yes)
}

// Fill replaces everything in a PostgreSQL database by the content of a SQLite file. The file is brought up to date first.
func (s *Store) Fill(ctx context.Context, name string) error {
	if !s.pg {
		return errors.New("only a PostgreSQL database can be filled")
	}
	if _, err := os.Stat(name); err != nil {
		return err
	}
	from, err := Open(name, nil)
	if err != nil {
		return err
	}
	defer from.Close()
	read, err := from.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = read.Rollback() }()
	if err := s.Tx(ctx, func(tx *sql.Tx) error { return copyRows(ctx, read, read, tx, true) }); err != nil {
		return fmt.Errorf("copying the database: %w", err)
	}
	if s.Box != nil {
		return s.CheckKey(ctx, s.Box)
	}
	return nil
}

const rowsAtOnce = 100

// copyRows empties every table of to and fills it from the other side. lite is the side that is SQLite: it knows the
// tables, parents before their children.
func copyRows(ctx context.Context, lite, from, to *sql.Tx, toPostgres bool) error {
	if !toPostgres {
		if _, err := to.ExecContext(ctx, `PRAGMA defer_foreign_keys = ON`); err != nil {
			return err
		}
	}
	tables, err := list(ctx, lite, `SELECT name FROM sqlite_master WHERE type = 'table' AND name NOT LIKE 'sqlite_%' ORDER BY rowid`)
	if err != nil {
		return err
	}
	for _, t := range slices.Backward(tables) {
		if _, err := to.ExecContext(ctx, `DELETE FROM `+t); err != nil {
			return fmt.Errorf("%s: %w", t, err)
		}
	}
	for _, t := range tables {
		if err := copyTable(ctx, lite, from, to, t, toPostgres); err != nil {
			return fmt.Errorf("%s: %w", t, err)
		}
	}
	return nil
}

func copyTable(ctx context.Context, lite, from, to *sql.Tx, table string, toPostgres bool) error {
	cols, err := list(ctx, lite, `SELECT name FROM pragma_table_info(?) ORDER BY cid`, table)
	if err != nil {
		return err
	}
	counter := ""
	if slices.Contains(ordered, table) {
		cols, counter = append([]string{"rowid"}, cols...), "rowid"
	} else if n, err := list(ctx, lite, `SELECT name FROM pragma_table_info(?) WHERE pk = 1 AND type = 'INTEGER'`, table); err != nil {
		return err
	} else if len(n) == 1 {
		counter = n[0]
	}
	names := strings.Join(cols, ", ")
	order := ""
	if counter != "" {
		order = ` ORDER BY ` + counter
	}
	rows, err := from.QueryContext(ctx, `SELECT `+names+` FROM `+table+order)
	if err != nil {
		return err
	}
	defer rows.Close()
	one := "(" + strings.TrimSuffix(strings.Repeat("?,", len(cols)), ",") + ")"
	var args []any
	flush := func() error {
		if len(args) == 0 {
			return nil
		}
		n := len(args) / len(cols)
		_, err := to.ExecContext(ctx, `INSERT INTO `+table+` (`+names+`) VALUES `+strings.TrimSuffix(strings.Repeat(one+",", n), ","), args...)
		args = args[:0]
		return err
	}
	for rows.Next() {
		row, ptr := make([]any, len(cols)), make([]any, len(cols))
		for i := range row {
			ptr[i] = &row[i]
		}
		if err := rows.Scan(ptr...); err != nil {
			return err
		}
		if args = append(args, row...); len(args) >= rowsAtOnce*len(cols) {
			if err := flush(); err != nil {
				return err
			}
		}
	}
	if err := errors.Join(rows.Err(), flush()); err != nil || counter == "" || !toPostgres {
		return err
	}
	_, err = to.ExecContext(ctx, `SELECT setval(pg_get_serial_sequence('`+table+`', '`+counter+`'), (SELECT COALESCE(MAX(`+counter+`), 0) + 1 FROM `+table+`), false)`)
	return err
}

func list(ctx context.Context, tx *sql.Tx, q string, args ...any) ([]string, error) {
	rows, err := tx.QueryContext(ctx, q, args...)
	return collect(rows, err, func(r scanner) (v string, err error) { return v, r.Scan(&v) })
}

func liteCode(err error) int {
	var e *sqlite.Error
	if errors.As(err, &e) {
		return e.Code()
	}
	return 0
}

// Steps tells how far this version of Gocker brings a database. Another number means that the older of two versions
// cannot read what the newer one has opened.
func Steps() int { return len(migrations) }

// Drop removes everything that Gocker keeps in a PostgreSQL database. An older version, which cannot read what this
// one made of it, then begins with an empty database and fills it from a backup.
func (s *Store) Drop(ctx context.Context) error {
	if !s.pg {
		return errors.New("only a PostgreSQL database can be emptied")
	}
	return s.Tx(ctx, func(tx *sql.Tx) error {
		for _, m := range migrations {
			for _, t := range ddlTable.FindAllStringSubmatch(m, -1) {
				if _, err := tx.ExecContext(ctx, `DROP TABLE IF EXISTS `+t[1]+` CASCADE`); err != nil {
					return err
				}
			}
		}
		_, err := tx.ExecContext(ctx, `DROP TABLE IF EXISTS gocker_schema; DROP FUNCTION IF EXISTS json_extract(text, text)`)
		return err
	})
}
