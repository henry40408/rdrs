package migrate

import (
	"context"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/henry40408/rdrs/internal/config"
	"github.com/henry40408/rdrs/internal/db"
)

// connectPostgres connects to TEST_DATABASE_URL with the given session settings,
// or skips without one. Run these tests with -p 1: packages share one database.
func connectPostgres(t *testing.T, settings map[string]string) *db.DB {
	t.Helper()
	target := os.Getenv("TEST_DATABASE_URL")
	if target == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	parsed, err := url.Parse(target)
	if err != nil {
		t.Fatal(err)
	}
	query := parsed.Query()
	for name, value := range settings {
		query.Set(name, value)
	}
	parsed.RawQuery = query.Encode()
	database, err := db.Open(context.Background(), parsed.String(), config.Postgres)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Shutdown(context.Background()) })
	return database
}

// openFreshPostgres returns a database with an empty public schema.
func openFreshPostgres(t *testing.T) *db.DB {
	t.Helper()
	database := connectPostgres(t, nil)
	mustExec(t, database, "DROP SCHEMA public CASCADE; CREATE SCHEMA public;")
	return database
}

// openOldPostgres makes a database look as a release up to 0.100 left it: the
// same tables, recorded in _sqlx_migrations only.
func openOldPostgres(t *testing.T) *db.DB {
	t.Helper()
	database := openFreshPostgres(t)
	mustRun(t, database)
	mustExec(t, database, "DROP TABLE rdrs_schema_version")
	mustExec(t, database, "DELETE FROM _sqlx_migrations")
	for i, description := range oldDescriptions {
		mustExec(t, database, `INSERT INTO _sqlx_migrations (version, description, success, checksum, execution_time)
			VALUES ($1, $2, TRUE, ''::bytea, 0)`, i+1, description)
	}
	insertRows(t, database)
	return database
}

const (
	pgVersion       = "SELECT version FROM rdrs_schema_version"
	pgVersionTables = "SELECT count(*) FROM pg_catalog.pg_tables WHERE schemaname = 'public' AND tablename = 'rdrs_schema_version'"
)

func TestPostgresMigratesAFreshDatabaseOnce(t *testing.T) {
	database := openFreshPostgres(t)
	mustRun(t, database)
	mustRun(t, database)
	expectStrings(t, database, pgVersion, "16")
	expectStrings(t, database, recordedVersions, sentinel)
}

func TestPostgresUpgradesAnOldDatabaseAndKeepsItsRows(t *testing.T) {
	database := openOldPostgres(t)
	mustRun(t, database)
	expectStrings(t, database, pgVersion, "16")
	expectStrings(t, database, "SELECT count(*) || ' ' || max(version) FROM _sqlx_migrations", "17 "+sentinel)
	expectStrings(t, database, "SELECT guid FROM entry", "first")
}

// A role that may create tables but owns none of them can still upgrade.
func TestPostgresUpgradeNeedsNoTableOwnership(t *testing.T) {
	owner := openOldPostgres(t)
	mustExec(t, owner, "DROP ROLE IF EXISTS rdrs_test_app; CREATE ROLE rdrs_test_app")
	t.Cleanup(func() { mustExec(t, owner, "DROP OWNED BY rdrs_test_app; DROP ROLE rdrs_test_app") })
	mustExec(t, owner, `GRANT USAGE, CREATE ON SCHEMA public TO rdrs_test_app;
		GRANT SELECT, INSERT, UPDATE, DELETE ON ALL TABLES IN SCHEMA public TO rdrs_test_app`)
	mustRun(t, connectPostgres(t, map[string]string{"role": "rdrs_test_app"}))
	expectStrings(t, owner, "SELECT max(version) FROM _sqlx_migrations", sentinel)
}

func TestPostgresRefusesTablesWithoutACompleteRecord(t *testing.T) {
	cases := map[string]struct {
		open   func(*testing.T) *db.DB
		damage string
	}{
		"records stop short": {openOldPostgres, "DELETE FROM _sqlx_migrations WHERE version = 16"},
		"no records at all":  {openFreshPostgres, `CREATE TABLE "user" (id BIGINT)`},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			database := tc.open(t)
			mustExec(t, database, tc.damage)
			err := Run(context.Background(), database)
			if err == nil || !strings.Contains(err.Error(), "no complete record of schema version 16") {
				t.Fatalf("got %v", err)
			}
			expectStrings(t, database, pgVersionTables, "0")
		})
	}
}

func TestPostgresSchemaMayHoldOtherPrograms(t *testing.T) {
	database := openFreshPostgres(t)
	mustExec(t, database, "CREATE TABLE other (x BIGINT)")
	mustRun(t, database)
}

// Other programs may keep a version table in the same schema, and another rdrs
// one further along the search_path.
func TestPostgresReadsOnlyItsOwnVersionTable(t *testing.T) {
	owner := openFreshPostgres(t)
	mustExec(t, owner, `DROP SCHEMA IF EXISTS rdrs_test CASCADE; CREATE SCHEMA rdrs_test;
		CREATE TABLE rdrs_test.schema_version (version TEXT);
		CREATE TABLE public.rdrs_schema_version (version BIGINT);
		INSERT INTO public.rdrs_schema_version VALUES (4000)`)
	t.Cleanup(func() { mustExec(t, owner, "DROP SCHEMA rdrs_test CASCADE") })
	mustRun(t, connectPostgres(t, map[string]string{"search_path": "rdrs_test,public"}))
	expectStrings(t, owner, "SELECT version FROM rdrs_test.rdrs_schema_version", "16")
}

func TestPostgresRefusesANewerSchema(t *testing.T) {
	database := openFreshPostgres(t)
	mustRun(t, database)
	mustExec(t, database, "UPDATE rdrs_schema_version SET version = 17")
	err := Run(context.Background(), database)
	if err == nil || !strings.Contains(err.Error(), "version 17 is newer than 16") {
		t.Fatalf("got %v", err)
	}
}

// Under a SERIALIZABLE default a snapshot taken before the lock would go stale.
func TestPostgresConcurrentRunsSerialiseOnTheAdvisoryLock(t *testing.T) {
	openFreshPostgres(t)
	database := connectPostgres(t, map[string]string{"default_transaction_isolation": "serializable"})
	// Neither step survives a second run.
	files := fstest.MapFS{
		"postgres/0001_a.sql": {Data: []byte("CREATE TABLE a (x BIGINT);")},
		"postgres/0002_b.sql": {Data: []byte("ALTER TABLE a ADD COLUMN y BIGINT;")},
	}
	const runners = 4
	errs := make([]error, runners)
	var wg sync.WaitGroup
	for i := range runners {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs[i] = runFrom(context.Background(), database, files)
		}()
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Errorf("runner %d: %v", i, err)
		}
	}
	expectStrings(t, database, pgVersion, "2")
}

// Releases up to 0.100 hold a session lock while they migrate.
func TestPostgresWaitsForTheLockOfAnOldRelease(t *testing.T) {
	database := openFreshPostgres(t)
	ctx := context.Background()
	old, err := database.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = old.Close() })
	var name string
	if err := old.QueryRowContext(ctx, "SELECT current_database()").Scan(&name); err != nil {
		t.Fatal(err)
	}
	if _, err := old.ExecContext(ctx, "SELECT pg_advisory_lock($1)", advisoryLockID(name)); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- Run(ctx, database) }()
	waitForBlockedLock(t, database)
	if _, err := old.ExecContext(ctx, "SELECT pg_advisory_unlock($1)", advisoryLockID(name)); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func waitForBlockedLock(t *testing.T, database *db.DB) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		got := scanStrings(t, database, `SELECT count(*) FROM pg_locks WHERE locktype = 'advisory' AND NOT granted
			AND database = (SELECT oid FROM pg_database WHERE datname = current_database())`)
		if got[0] != "0" {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("nothing waited for the advisory lock")
}
