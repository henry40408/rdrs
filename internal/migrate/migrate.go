// Package migrate brings a database to the latest schema this build has. The
// scripts are migrations/<backend>/<version>_<description>.sql, and a database
// remembers the version it has reached: in PRAGMA user_version on SQLite, in the
// one row of rdrs_schema_version on PostgreSQL. Nothing checksums the scripts.
package migrate

import (
	"cmp"
	"context"
	"database/sql"
	"fmt"
	"hash/crc32"
	"io/fs"
	"log/slog"
	"path"
	"regexp"
	"slices"
	"strconv"

	"github.com/henry40408/rdrs/internal/db"
	"github.com/henry40408/rdrs/migrations"
)

// advisoryLockSalt is sqlx's constant. Releases up to 0.100 lock
// salt * crc32(database) while they migrate, so taking the same lock makes one
// of them that starts at the same time wait as well.
const advisoryLockSalt = 0x3d32ad9e

// migrationFileName is `<version>_<description>.sql`.
var migrationFileName = regexp.MustCompile(`^(\d+)_.+\.sql$`)

// migration brings the schema to version.
type migration struct {
	version int64
	sql     string
}

// versionRange holds the first and the latest schema version this build has.
type versionRange struct {
	baseline, latest int64
}

func (r versionRange) refuseNewer(current int64) error {
	if current > r.latest {
		return fmt.Errorf("database schema version %d is newer than %d, the latest this rdrs knows; run a newer rdrs",
			current, r.latest)
	}
	return nil
}

// migrator is what every step of one run needs.
type migrator struct {
	conn    *sql.Conn
	dialect db.Dialect
	known   versionRange
}

// Run applies every pending migration for the database's backend. It takes no
// write-priority admission, so call it before the server starts.
func Run(ctx context.Context, database *db.DB) error {
	return runFrom(ctx, database, migrations.FS)
}

func runFrom(ctx context.Context, database *db.DB, files fs.FS) error {
	dir := "sqlite"
	if database.IsPostgres() {
		dir = "postgres"
	}
	all, err := load(files, dir)
	if err != nil {
		return err
	}
	conn, err := database.Conn(ctx)
	if err != nil {
		return fmt.Errorf("migrate: acquire connection: %w", err)
	}
	defer func() { _ = conn.Close() }()
	known := versionRange{baseline: all[0].version, latest: all[len(all)-1].version}
	return migrator{conn: conn, dialect: database.Dialect(), known: known}.apply(ctx, all)
}

func (m migrator) apply(ctx context.Context, all []migration) error {
	current, err := m.schemaVersion(ctx, m.conn)
	if err != nil {
		return fmt.Errorf("migrate: %w", err)
	}
	if err := m.known.refuseNewer(current); err != nil {
		return fmt.Errorf("migrate: %w", err)
	}
	for _, next := range all {
		if next.version <= current {
			continue
		}
		if err := m.applyOne(ctx, next); err != nil {
			return fmt.Errorf("migrate: version %d: %w", next.version, err)
		}
	}
	return nil
}

// applyOne runs the script and records its version in one transaction, so a
// failure leaves neither half behind.
func (m migrator) applyOne(ctx context.Context, next migration) error {
	// On SQLite the DSN's _txlock=immediate takes the write lock here.
	tx, err := m.conn.BeginTx(ctx, m.txOptions())
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	current, err := m.lockedSchemaVersion(ctx, tx)
	if err != nil {
		return err
	}
	if err := m.known.refuseNewer(current); err != nil {
		return err
	}
	if current >= next.version {
		return nil
	}
	if next.version == m.known.baseline {
		err = m.applyBaseline(ctx, tx, next)
	} else {
		_, err = tx.ExecContext(ctx, next.sql)
	}
	if err != nil {
		return err
	}
	if err := m.recordSchemaVersion(ctx, tx, next.version); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	slog.Info("applied migration", "event", "db.migration_applied", "version", next.version)
	return nil
}

// txOptions: under a stricter default isolation, PostgreSQL takes the snapshot
// before the advisory lock, and the version read under the lock would miss what
// the previous holder committed.
func (m migrator) txOptions() *sql.TxOptions {
	if m.dialect != db.DialectPostgres {
		return nil
	}
	return &sql.TxOptions{Isolation: sql.LevelReadCommitted}
}

// lockedSchemaVersion reads the version again once no other process can change
// it: another one, maybe a newer rdrs, may have got here first.
func (m migrator) lockedSchemaVersion(ctx context.Context, tx *sql.Tx) (int64, error) {
	if m.dialect == db.DialectPostgres {
		if err := lockPostgres(ctx, tx); err != nil {
			return 0, err
		}
	}
	return m.schemaVersion(ctx, tx)
}

// lockPostgres serialises concurrent starts until tx ends.
func lockPostgres(ctx context.Context, tx *sql.Tx) error {
	var database string
	if err := tx.QueryRowContext(ctx, "SELECT current_database()").Scan(&database); err != nil {
		return fmt.Errorf("current_database: %w", err)
	}
	if _, err := tx.ExecContext(ctx, "SELECT pg_advisory_xact_lock($1)", advisoryLockID(database)); err != nil {
		return fmt.Errorf("advisory lock: %w", err)
	}
	return nil
}

func advisoryLockID(database string) int64 {
	return int64(advisoryLockSalt) * int64(crc32.ChecksumIEEE([]byte(database)))
}

// rowQuerier is what *sql.Conn and *sql.Tx share to read one row.
type rowQuerier interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// schemaVersion is 0 for a database no migration has been recorded in. The
// PostgreSQL table carries rdrs's name because the schema may be shared.
func (m migrator) schemaVersion(ctx context.Context, q rowQuerier) (int64, error) {
	query := "PRAGMA user_version"
	if m.dialect == db.DialectPostgres {
		// pg_tables, not to_regclass: a lookup cached before another process
		// created the table could still answer that it is missing.
		var recorded bool
		err := q.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM pg_catalog.pg_tables
			WHERE tablename = 'rdrs_schema_version' AND schemaname = current_schema())`).Scan(&recorded)
		if err != nil {
			return 0, fmt.Errorf("find schema version: %w", err)
		}
		if !recorded {
			return 0, nil
		}
		query = "SELECT coalesce(max(version), 0) FROM rdrs_schema_version"
	}
	var version int64
	if err := q.QueryRowContext(ctx, query).Scan(&version); err != nil {
		return 0, fmt.Errorf("read schema version: %w", err)
	}
	return version, nil
}

func (m migrator) recordSchemaVersion(ctx context.Context, tx *sql.Tx, version int64) error {
	if m.dialect == db.DialectSQLite {
		// A PRAGMA takes no bound parameters.
		_, err := tx.ExecContext(ctx, fmt.Sprintf("PRAGMA user_version = %d", version))
		return err
	}
	// The primary key and the check allow one row only.
	_, err := tx.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS rdrs_schema_version (
		singleton BOOLEAN PRIMARY KEY DEFAULT TRUE CHECK (singleton),
		version BIGINT NOT NULL
	)`)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO rdrs_schema_version (version) VALUES ($1)
		ON CONFLICT (singleton) DO UPDATE SET version = EXCLUDED.version`, version)
	return err
}

// load reads the scripts in dir, ordered by version. The first one is the
// baseline: it creates the whole schema of its version.
func load(files fs.FS, dir string) ([]migration, error) {
	names, err := fs.Glob(files, dir+"/*.sql")
	if err != nil {
		return nil, fmt.Errorf("migrate: list %s: %w", dir, err)
	}
	if len(names) == 0 {
		return nil, fmt.Errorf("migrate: no migration files in %s", dir)
	}
	all := make([]migration, 0, len(names))
	for _, name := range names {
		next, err := readMigration(files, name)
		if err != nil {
			return nil, err
		}
		all = append(all, next)
	}
	slices.SortFunc(all, func(a, b migration) int { return cmp.Compare(a.version, b.version) })
	for i := 1; i < len(all); i++ {
		if all[i].version == all[i-1].version {
			return nil, fmt.Errorf("migrate: two files have version %d", all[i].version)
		}
	}
	return all, nil
}

func readMigration(files fs.FS, name string) (migration, error) {
	parts := migrationFileName.FindStringSubmatch(path.Base(name))
	if parts == nil {
		return migration{}, fmt.Errorf("migrate: %s is not named <version>_<description>.sql", name)
	}
	// user_version is a signed 32-bit integer, and 0 means no migration yet.
	version, err := strconv.ParseInt(parts[1], 10, 32)
	if err != nil || version == 0 {
		return migration{}, fmt.Errorf("migrate: %s: the version must be from 1 to 2147483647", name)
	}
	content, err := fs.ReadFile(files, name)
	if err != nil {
		return migration{}, fmt.Errorf("migrate: read %s: %w", name, err)
	}
	return migration{version: version, sql: string(content)}, nil
}
