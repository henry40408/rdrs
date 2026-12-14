package migrate

import (
	"context"
	"database/sql"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/fstest"

	"github.com/henry40408/rdrs/internal/config"
	"github.com/henry40408/rdrs/internal/db"
	"github.com/henry40408/rdrs/migrations"
)

func openFile(t *testing.T, path string) *db.DB {
	t.Helper()
	database, err := db.Open(context.Background(), path, config.SQLite)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Shutdown(context.Background()) })
	return database
}

func openEmpty(t *testing.T) *db.DB {
	t.Helper()
	return openFile(t, filepath.Join(t.TempDir(), "empty.sqlite3"))
}

func mustRun(t *testing.T, database *db.DB) {
	t.Helper()
	if err := Run(context.Background(), database); err != nil {
		t.Fatal(err)
	}
}

func mustExec(t *testing.T, database *db.DB, query string, args ...any) {
	t.Helper()
	if _, err := database.ExecContext(context.Background(), query, args...); err != nil {
		t.Fatal(err)
	}
}

func scanStrings(t *testing.T, database *db.DB, query string) []string {
	t.Helper()
	rows, err := database.QueryContext(context.Background(), query)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var values []string
	for rows.Next() {
		var value string
		if err := rows.Scan(&value); err != nil {
			t.Fatal(err)
		}
		values = append(values, value)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return values
}

func expectStrings(t *testing.T, database *db.DB, query string, want ...string) {
	t.Helper()
	if got := scanStrings(t, database, query); !slices.Equal(got, want) {
		t.Errorf("%s: got %q, want %q", query, got, want)
	}
}

const (
	userVersion      = "PRAGMA user_version"
	recordedVersions = "SELECT version FROM _sqlx_migrations ORDER BY version"
	objectCount      = "SELECT count(*) FROM sqlite_master"
	// storedSchema is every statement as SQLite keeps it, in creation order.
	storedSchema = "SELECT sql FROM sqlite_master WHERE name NOT LIKE 'sqlite_%' ORDER BY rowid"
	sentinel     = "99999999999999"
)

func TestRunOnAnEmptyDatabaseRecordsTheVersionAndTheSentinel(t *testing.T) {
	database := openEmpty(t)
	mustRun(t, database)
	expectStrings(t, database, userVersion, "16")
	expectStrings(t, database, recordedVersions, sentinel)
}

func TestRunTwiceIsIdempotent(t *testing.T) {
	database := openEmpty(t)
	mustRun(t, database)
	mustRun(t, database)
	expectStrings(t, database, recordedVersions, sentinel)
}

// The releases before sqlx counted in user_version, up to 10, and left the number
// behind.
func TestRunUpgradesAnOldDatabaseAndKeepsItsRows(t *testing.T) {
	for name, residue := range map[string]string{"no number": "0", "number left behind": "10"} {
		t.Run(name, func(t *testing.T) {
			database := openOld(t)
			mustExec(t, database, "PRAGMA user_version = "+residue)
			mustRun(t, database)
			expectStrings(t, database, userVersion, "16")
			expectStrings(t, database, "SELECT count(*) || ' ' || max(version) FROM _sqlx_migrations", "17 "+sentinel)
			expectStrings(t, database, "SELECT username FROM user", "admin")
			expectStrings(t, database, "SELECT guid FROM entry", "first")
		})
	}
}

// An old database skips the baseline script, so the runner writes the row itself.
func TestOldAndFreshDatabasesGetTheSameSentinel(t *testing.T) {
	const row = `SELECT description || '|' || success || '|' || typeof(checksum) || '|' ||
		length(checksum) || '|' || execution_time FROM _sqlx_migrations WHERE version = 99999999999999`
	old, fresh := openOld(t), openEmpty(t)
	mustRun(t, old)
	mustRun(t, fresh)
	want := "rdrs no longer records migrations here|1|blob|0|0"
	expectStrings(t, old, row, want)
	expectStrings(t, fresh, row, want)
}

// The baseline replaces the old steps, so it must store the same schema.
func TestAFreshDatabaseHasTheOldSchema(t *testing.T) {
	old, fresh := openOld(t), openEmpty(t)
	mustRun(t, fresh)
	got, want := scanStrings(t, fresh, storedSchema), scanStrings(t, old, storedSchema)
	if len(got) != len(want) {
		t.Fatalf("%d objects, want %d", len(got), len(want))
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("object %d differs:\n got %q\nwant %q", i, got[i], want[i])
		}
	}
}

func TestLitestreamTablesDoNotMakeANewFileLookUsed(t *testing.T) {
	database := openEmpty(t)
	mustExec(t, database, "CREATE TABLE _litestream_seq (id INTEGER PRIMARY KEY, seq INTEGER)")
	mustExec(t, database, "CREATE TABLE _litestream_lock (id INTEGER)")
	mustRun(t, database)
}

// Restoring a SQLite `.dump` loses user_version.
func TestADatabaseThatLostItsVersionMigratesAgain(t *testing.T) {
	for name, database := range map[string]*db.DB{"fresh": openEmpty(t), "upgraded": openOld(t)} {
		t.Run(name, func(t *testing.T) {
			mustRun(t, database)
			records := scanStrings(t, database, recordedVersions)
			mustExec(t, database, "PRAGMA user_version = 0")
			mustRun(t, database)
			expectStrings(t, database, userVersion, "16")
			expectStrings(t, database, recordedVersions, records...)
		})
	}
}

func TestDatabasesWithoutACompleteRecordAreRefusedUntouched(t *testing.T) {
	cases := map[string]struct {
		open    func(*testing.T) *db.DB
		damage  string
		message string
	}{
		"another program's file": {openEmpty, "CREATE TABLE other (x INTEGER)", "no complete record of schema version 16"},
		"records stop short":     {openOld, "DELETE FROM _sqlx_migrations WHERE version = 16", "start a release from 0.92.0"},
		"another program's record": {
			openOld, "UPDATE _sqlx_migrations SET description = 'x' WHERE version = 16", "no complete record",
		},
		"a failed step":     {openOld, "UPDATE _sqlx_migrations SET success = FALSE WHERE version = 3", "no complete record"},
		"no records at all": {openOld, "DROP TABLE _sqlx_migrations", "run 0.58.5 first"},
		"records of another shape": {
			openEmpty, "CREATE TABLE _sqlx_migrations (x INTEGER)", "read old migration records",
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			database := tc.open(t)
			mustExec(t, database, tc.damage)
			before := scanStrings(t, database, storedSchema)
			err := Run(context.Background(), database)
			if err == nil || !strings.Contains(err.Error(), tc.message) {
				t.Fatalf("got %v", err)
			}
			expectStrings(t, database, storedSchema, before...)
			expectStrings(t, database, userVersion, "0")
		})
	}
}

func sqliteFiles(files map[string]string) fstest.MapFS {
	fsys := fstest.MapFS{}
	for name, body := range files {
		fsys["sqlite/"+name] = &fstest.MapFile{Data: []byte(body)}
	}
	return fsys
}

func TestLaterMigrationsApplyInOrderAndOnce(t *testing.T) {
	database := openEmpty(t)
	ctx := context.Background()
	first := map[string]string{"0001_a.sql": "CREATE TABLE a (x INTEGER);"}
	if err := runFrom(ctx, database, sqliteFiles(first)); err != nil {
		t.Fatal(err)
	}
	all := sqliteFiles(map[string]string{
		"0001_a.sql": first["0001_a.sql"],
		"2_b.sql":    "INSERT INTO a VALUES (2);",
		"10_c.sql":   "INSERT INTO a SELECT 10 FROM a WHERE x = 2;",
	})
	for range 2 {
		if err := runFrom(ctx, database, all); err != nil {
			t.Fatal(err)
		}
	}
	expectStrings(t, database, "SELECT x FROM a ORDER BY rowid", "2", "10")
	expectStrings(t, database, userVersion, "10")
}

// Only a database below the baseline has to prove where it comes from.
func TestOldRecordsDoNotMatterFromTheBaselineOn(t *testing.T) {
	database := openEmpty(t)
	mustExec(t, database, "CREATE TABLE a (x INTEGER)")
	mustExec(t, database, "PRAGMA user_version = 1")
	files := sqliteFiles(map[string]string{
		"0001_a.sql": "CREATE TABLE a (x INTEGER);",
		"0002_b.sql": "CREATE TABLE b (x INTEGER);",
	})
	if err := runFrom(context.Background(), database, files); err != nil {
		t.Fatal(err)
	}
	expectStrings(t, database, userVersion, "2")
}

func TestANewerDatabaseIsRefused(t *testing.T) {
	database := openEmpty(t)
	mustExec(t, database, "PRAGMA user_version = 17")
	err := Run(context.Background(), database)
	if err == nil || !strings.Contains(err.Error(), "version 17 is newer than 16") {
		t.Fatalf("got %v", err)
	}
	expectStrings(t, database, objectCount, "0")
}

func TestAFailedMigrationLeavesNeitherSchemaNorVersion(t *testing.T) {
	database := openEmpty(t)
	files := sqliteFiles(map[string]string{
		"0001_a.sql":   "CREATE TABLE a (x INTEGER);",
		"0002_bad.sql": "CREATE TABLE b (x INTEGER); INSERT INTO nope VALUES (1);",
	})
	err := runFrom(context.Background(), database, files)
	if err == nil || !strings.HasPrefix(err.Error(), "migrate: version 2: ") {
		t.Fatalf("got %v", err)
	}
	expectStrings(t, database, userVersion, "1")
	expectStrings(t, database, "SELECT name FROM sqlite_master", "a")
}

// A deferred foreign key is only checked at the commit.
func TestAFailedCommitIsReported(t *testing.T) {
	database := openEmpty(t)
	files := sqliteFiles(map[string]string{
		"0001_a.sql": `CREATE TABLE parent (id INTEGER PRIMARY KEY);
			CREATE TABLE child (parent INTEGER REFERENCES parent DEFERRABLE INITIALLY DEFERRED);`,
		"0002_orphan.sql": "INSERT INTO child VALUES (1);",
	})
	err := runFrom(context.Background(), database, files)
	if err == nil || !strings.HasPrefix(err.Error(), "migrate: version 2: ") {
		t.Fatalf("got %v", err)
	}
	expectStrings(t, database, userVersion, "1")
	expectStrings(t, database, "SELECT count(*) FROM child", "0")
}

func pinnedMigrator(t *testing.T, database *db.DB, known versionRange) migrator {
	t.Helper()
	conn, err := database.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return migrator{conn: conn, dialect: database.Dialect(), known: known}
}

// Another process may migrate between the first read and the write lock.
func TestApplyOneReadsTheVersionAgain(t *testing.T) {
	database := openEmpty(t)
	ctx := context.Background()
	step := migration{version: 2, sql: "CREATE TABLE a (x INTEGER);"}
	m := pinnedMigrator(t, database, versionRange{baseline: 1, latest: 2})

	mustExec(t, database, "PRAGMA user_version = 2")
	if err := m.applyOne(ctx, step); err != nil {
		t.Fatal(err)
	}
	mustExec(t, database, "PRAGMA user_version = 3")
	if err := m.applyOne(ctx, step); err == nil || !strings.Contains(err.Error(), "newer than 2") {
		t.Fatalf("got %v", err)
	}
	expectStrings(t, database, objectCount, "0")
}

func TestAnUpToDateDatabaseStartsWhileAnotherProcessWrites(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "busy.sqlite3")
	database, writer := openFile(t, path), openFile(t, path)
	mustRun(t, database)
	tx, err := writer.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	mustRun(t, database)
}

func TestConcurrentSQLiteStartsMigrateOnce(t *testing.T) {
	// Neither step survives a second run.
	files := sqliteFiles(map[string]string{
		"0001_a.sql": "CREATE TABLE a (x INTEGER);",
		"0002_b.sql": "ALTER TABLE a ADD COLUMN y INTEGER;",
	})
	path := filepath.Join(t.TempDir(), "shared.sqlite3")
	const runners = 4
	errs := make([]error, runners)
	var wg sync.WaitGroup
	for i := range runners {
		database := openFile(t, path)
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
}

func TestRunFailsOnClosedDatabase(t *testing.T) {
	database := openEmpty(t)
	if err := database.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	err := Run(context.Background(), database)
	if err == nil || !strings.Contains(err.Error(), "acquire connection") {
		t.Fatalf("got %v", err)
	}
}

func TestApplyReportsAnUnreadableVersion(t *testing.T) {
	m := pinnedMigrator(t, openEmpty(t), versionRange{baseline: 16, latest: 16})
	if err := m.conn.Close(); err != nil {
		t.Fatal(err)
	}
	err := m.apply(context.Background(), nil)
	if err == nil || !strings.Contains(err.Error(), "read schema version") {
		t.Fatalf("got %v", err)
	}
}

func TestMigrationFilesAreOrderedByNumber(t *testing.T) {
	files := sqliteFiles(map[string]string{"10_c.sql": "c", "2_b.sql": "b", "2147483647_d.sql": "d", "README.md": ""})
	loaded, err := load(files, "sqlite")
	if err != nil {
		t.Fatal(err)
	}
	want := []migration{{2, "b"}, {10, "c"}, {2147483647, "d"}}
	if !slices.Equal(loaded, want) {
		t.Fatalf("got %v", loaded)
	}
}

func TestBadMigrationFilesAreRefused(t *testing.T) {
	cases := map[string]struct {
		files   map[string]string
		message string
	}{
		"none":             {nil, "no migration files"},
		"no version":       {map[string]string{"init.sql": ""}, "is not named"},
		"no description":   {map[string]string{"0001.sql": ""}, "is not named"},
		"version zero":     {map[string]string{"0000_a.sql": ""}, "must be from 1"},
		"version too big":  {map[string]string{"2147483648_a.sql": ""}, "must be from 1"},
		"duplicate number": {map[string]string{"0001_a.sql": "", "1_b.sql": ""}, "two files have version 1"},
		"a directory":      {map[string]string{"0001_a.sql/b": ""}, "read sqlite/0001_a.sql"},
	}
	for name, tc := range cases {
		err := runFrom(context.Background(), openEmpty(t), sqliteFiles(tc.files))
		if err == nil || !strings.Contains(err.Error(), tc.message) {
			t.Errorf("%s: got %v", name, err)
		}
	}
}

func TestBothBackendsHaveTheSameVersions(t *testing.T) {
	versions := func(dir string) []int64 {
		loaded, err := load(migrations.FS, dir)
		if err != nil {
			t.Fatal(err)
		}
		var out []int64
		for _, m := range loaded {
			out = append(out, m.version)
		}
		return out
	}
	sqlite, postgres := versions("sqlite"), versions("postgres")
	if !slices.Equal(sqlite, postgres) || sqlite[0] != 16 {
		t.Fatalf("sqlite %v, postgres %v", sqlite, postgres)
	}
}

// The PostgreSQL tests need a server; this holds without one.
func TestOnlyPostgresAsksForAnIsolationLevel(t *testing.T) {
	if got := (migrator{dialect: db.DialectSQLite}).txOptions(); got != nil {
		t.Errorf("SQLite: %+v", got)
	}
	got := (migrator{dialect: db.DialectPostgres}).txOptions()
	if got == nil || got.Isolation != sql.LevelReadCommitted {
		t.Errorf("PostgreSQL: %+v", got)
	}
}

// postgresOnSQLite returns a migrator that speaks PostgreSQL to a SQLite file,
// with a transaction on it, so that part of the PostgreSQL code runs without a
// server.
func postgresOnSQLite(t *testing.T, database *db.DB) (migrator, *sql.Tx) {
	t.Helper()
	m := pinnedMigrator(t, database, versionRange{})
	m.dialect = db.DialectPostgres
	tx, err := m.conn.BeginTx(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback() })
	return m, tx
}

// SQLite understands the SQL of the version table.
func TestPostgresVersionTableKeepsOneRow(t *testing.T) {
	database := openEmpty(t)
	m, tx := postgresOnSQLite(t, database)
	for _, version := range []int64{16, 17} {
		if err := m.recordSchemaVersion(context.Background(), tx, version); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	expectStrings(t, database, "SELECT version FROM rdrs_schema_version", "17")
}

// SQLite refuses the catalog queries.
func TestFailingPostgresQueriesAreReported(t *testing.T) {
	m, tx := postgresOnSQLite(t, openEmpty(t))
	ctx := context.Background()
	_, lockErr := m.lockedSchemaVersion(ctx, tx)
	_, versionErr := m.schemaVersion(ctx, tx)
	_, inventoryErr := m.baselineExists(ctx, tx, 16)
	for want, err := range map[string]error{
		"current_database":    lockErr,
		"find schema version": versionErr,
		"inspect database":    inventoryErr,
	} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("got %v, want %q", err, want)
		}
	}
}

// Releases up to 0.100 take the same lock only if the number stays the same.
func TestAdvisoryLockIDIsTheOneOldReleasesUse(t *testing.T) {
	if got := advisoryLockID("rdrs"); got != 2130194940207162902 {
		t.Errorf("got %d", got)
	}
}

func TestSkippedSQLiteMigrations(t *testing.T) {
	database := openOld(t)
	mustExec(t, database, "ALTER TABLE user_settings DROP COLUMN retention_read_days")
	mustExec(t, database, "ALTER TABLE entry DROP COLUMN content_text")
	mustExec(t, database, "PRAGMA user_version = 4")
	mustRun(t, database)
	expectStrings(t, database, "SELECT guid FROM entry WHERE content_text IS NULL", "first")
	mustExec(t, database, "INSERT OR IGNORE INTO user_settings (user_id) VALUES (1)")
	expectStrings(t, database, "SELECT retention_read_days FROM user_settings WHERE user_id = 1", "0")
	mustRun(t, database)
}
