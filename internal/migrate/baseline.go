package migrate

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/henry40408/rdrs/internal/db"
)

// Either of two rows in _sqlx_migrations shows that a database reached the
// baseline: the one releases up to 0.100 wrote for that version, or the one the
// baseline itself writes. The descriptions count, because the numbers alone would
// also match another program that uses sqlx. They prove version 16 only: a later
// baseline needs a proof of its own.
const (
	oldBaselineRecord       = "add user timezone"
	sentinelVersion   int64 = 99999999999999
	sentinelRecord          = "rdrs no longer records migrations here"
)

// Each query counts the objects that rule out running the baseline blindly, and
// how many of them are _sqlx_migrations. A SQLite file belongs to rdrs, so
// anything in it counts, except what SQLite and Litestream (which replicates the
// file) add themselves. A PostgreSQL schema may be shared, so only the tables
// rdrs uses count.
const (
	sqliteInventory = `SELECT count(*), count(*) FILTER (WHERE name = '_sqlx_migrations')
		FROM sqlite_master
		WHERE name NOT LIKE 'sqlite\_%' ESCAPE '\' AND name NOT LIKE '\_litestream\_%' ESCAPE '\'`
	postgresInventory = `SELECT count(*), count(*) FILTER (WHERE c.relname = '_sqlx_migrations')
		FROM pg_catalog.pg_class c JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
		WHERE n.nspname = current_schema() AND c.relname IN (
			'_sqlx_migrations', 'api_token', 'category', 'entry', 'entry_open', 'entry_summary',
			'entry_tombstone', 'feed', 'image', 'passkey', 'session', 'user', 'user_invite',
			'user_settings', 'webauthn_challenge')`
)

// applyBaseline creates the schema, unless an older release or an earlier run
// already did: then only the sentinel may be missing. The script must not run on
// such a database, because PostgreSQL demands ownership of a table even for
// CREATE INDEX IF NOT EXISTS.
func (m migrator) applyBaseline(ctx context.Context, tx *sql.Tx, baseline migration) error {
	exists, err := m.baselineExists(ctx, tx, baseline.version)
	if err != nil {
		return err
	}
	if exists {
		if m.dialect == db.DialectSQLite {
			if err := repairLegacyColumns(ctx, tx); err != nil {
				return err
			}
		}
		return writeSentinel(ctx, tx)
	}
	_, err = tx.ExecContext(ctx, baseline.sql)
	return err
}

// Releases from 0.59 used CREATE TABLE IF NOT EXISTS for their first
// migration. A database that skipped the last pre-0.59 SQLite migrations
// can therefore have all sixteen records but still lack these columns.
func repairLegacyColumns(ctx context.Context, tx *sql.Tx) error {
	for _, step := range []struct{ table, column, statement string }{
		{"user_settings", "retention_read_days", "ALTER TABLE user_settings ADD COLUMN retention_read_days INTEGER NOT NULL DEFAULT 0"},
		{"entry", "content_text", "ALTER TABLE entry ADD COLUMN content_text TEXT"},
	} {
		var present bool
		if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM pragma_table_info(?) WHERE name = ?)", step.table, step.column).Scan(&present); err != nil {
			return fmt.Errorf("inspect %s: %w", step.table, err)
		}
		if !present {
			if _, err := tx.ExecContext(ctx, step.statement); err != nil {
				return fmt.Errorf("restore %s: %w", step.column, err)
			}
		}
	}
	return nil
}

// writeSentinel does what the end of the baseline script does.
func writeSentinel(ctx context.Context, tx *sql.Tx) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO _sqlx_migrations
		(version, description, success, checksum, execution_time) VALUES ($1, $2, TRUE, $3, 0)
		ON CONFLICT (version) DO NOTHING`, sentinelVersion, sentinelRecord, []byte{})
	return err
}

// baselineExists is false for a database with nothing of its own in it, and true
// for one that reached the baseline before: through the migrations of an older
// release, or through the baseline itself if the version was lost since (a
// restored SQLite dump). Anything else is refused: the baseline only creates what
// is missing, so on an older schema it would leave old tables as they are.
func (m migrator) baselineExists(ctx context.Context, tx *sql.Tx, version int64) (bool, error) {
	inventory := sqliteInventory
	if m.dialect == db.DialectPostgres {
		inventory = postgresInventory
	}
	var objects, records int
	if err := tx.QueryRowContext(ctx, inventory).Scan(&objects, &records); err != nil {
		return false, fmt.Errorf("inspect database: %w", err)
	}
	if objects == 0 {
		return false, nil
	}
	if records > 0 {
		reached, err := recordsReach(ctx, tx, version)
		if err != nil || reached {
			return reached, err
		}
	}
	hint := "start a release from 0.92.0 to 0.100.2 once, then upgrade"
	if m.dialect == db.DialectSQLite && records == 0 {
		hint = "for SQLite databases from before 0.59.0, run 0.58.5 first, then " + hint
	}
	return false, fmt.Errorf("the database is not empty and has no complete record of schema version %d; %s", version, hint)
}

func recordsReach(ctx context.Context, tx *sql.Tx, version int64) (bool, error) {
	var reached bool
	err := tx.QueryRowContext(ctx, `SELECT
		EXISTS (SELECT 1 FROM _sqlx_migrations
			WHERE (version = $1 AND description = $2) OR (version = $3 AND description = $4))
		AND NOT EXISTS (SELECT 1 FROM _sqlx_migrations WHERE success = FALSE)`,
		version, oldBaselineRecord, sentinelVersion, sentinelRecord).Scan(&reached)
	if err != nil {
		return false, fmt.Errorf("read old migration records: %w", err)
	}
	return reached, nil
}
