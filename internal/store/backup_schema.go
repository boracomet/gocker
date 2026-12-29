package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

// CheckBackupSchema compares a staged backup with the schema produced by the migrations
// for its claimed version. A name check would let an archive redefine a table or index.
func CheckBackupSchema(ctx context.Context, db *sql.DB) (int, error) {
	var version int
	if err := db.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version); err != nil {
		return 0, err
	}
	if version < 1 {
		return 0, errors.New("not a database of Gocker")
	}
	if version > len(migrations) {
		return 0, errNewer(version)
	}

	want, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		return 0, err
	}
	defer want.Close()
	want.SetMaxOpenConns(1)
	for _, q := range migrations[:version] {
		if _, err := want.ExecContext(ctx, q); err != nil {
			return 0, err
		}
	}

	type object struct {
		kind, name, table string
		ddl               sql.NullString // automatic indexes have no SQL text
	}
	const schema = "SELECT type, name, tbl_name, sql FROM main.sqlite_schema"
	known, err := want.QueryContext(ctx, schema)
	expected, err := collect(known, err, func(r scanner) (o object, err error) {
		err = r.Scan(&o.kind, &o.name, &o.table, &o.ddl)
		return o, err
	})
	if err != nil {
		return 0, err
	}
	remaining := make(map[object]bool, len(expected))
	for _, o := range expected {
		remaining[o] = true
	}
	rows, err := db.QueryContext(ctx, schema)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	for rows.Next() {
		var o object
		if err := rows.Scan(&o.kind, &o.name, &o.table, &o.ddl); err != nil {
			return 0, err
		}
		if !remaining[o] {
			return 0, fmt.Errorf("unexpected database schema object %q", o.name)
		}
		delete(remaining, o)
	}
	if err := rows.Err(); err != nil {
		return 0, err
	}
	if len(remaining) != 0 {
		return 0, errors.New("the database schema is incomplete")
	}
	return version, nil
}

// MigrateBackup applies the remaining migrations to a staged copy whose schema was checked.
func MigrateBackup(ctx context.Context, tx *sql.Tx, version int) error {
	for v := version; v < len(migrations); v++ {
		if err := migrateSQLiteStep(ctx, tx, v); err != nil {
			return fmt.Errorf("migration %d: %w", v+1, err)
		}
	}
	return nil
}
