package store

import (
	"context"
	"database/sql"
	"io/fs"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/pressly/goose/v3"

	"github.com/dvorinka/kern/migrations"
)

func scratchMigrationDSN(t *testing.T, ctx context.Context, tag string) (string, *sql.DB) {
	t.Helper()
	base := os.Getenv("KERN_TEST_DATABASE_URL")
	if base == "" {
		t.Skip("KERN_TEST_DATABASE_URL not set")
	}
	if !strings.Contains(base, "kern_test") {
		t.Skip("refusing to migrate a database whose name lacks kern_test")
	}
	u, err := url.Parse(base)
	if err != nil || u.Host == "" {
		t.Fatalf("KERN_TEST_DATABASE_URL must be a postgres URL: %v", err)
	}
	admin, err := sql.Open("pgx", base)
	if err != nil {
		t.Fatalf("open admin connection: %v", err)
	}
	dbName := "kern_test_mig_" + tag + "_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:8]
	if _, err := admin.ExecContext(ctx, `CREATE DATABASE `+quoteIdent(dbName)); err != nil {
		admin.Close()
		t.Fatalf("create scratch database %s: %v", dbName, err)
	}
	t.Cleanup(func() {
		dropCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_, _ = admin.ExecContext(dropCtx, `DROP DATABASE IF EXISTS `+quoteIdent(dbName)+` WITH (FORCE)`)
		admin.Close()
	})
	u.Path = "/" + dbName
	return u.String(), admin
}

func latestMigrationVersion(t *testing.T) int64 {
	t.Helper()
	files, err := fs.Glob(migrations.FS, "*.sql")
	if err != nil {
		t.Fatalf("glob migrations: %v", err)
	}
	var maxV int64
	for _, f := range files {
		prefix, _, ok := strings.Cut(f, "_")
		if !ok {
			continue
		}
		if v, err := strconv.ParseInt(prefix, 10, 64); err == nil && v > maxV {
			maxV = v
		}
	}
	if maxV == 0 {
		t.Fatal("no migrations found")
	}
	return maxV
}

func applyMigrationsUpTo(t *testing.T, ctx context.Context, dsn string, version int64) {
	t.Helper()
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatalf("open migrations db: %v", err)
	}
	provider, err := goose.NewProvider(goose.DialectPostgres, db, migrations.FS)
	if err != nil {
		db.Close()
		t.Fatalf("new migration provider: %v", err)
	}
	if _, err := provider.UpTo(ctx, version); err != nil {
		provider.Close()
		t.Fatalf("up to %d: %v", version, err)
	}
	if err := provider.Close(); err != nil {
		t.Fatalf("close provider: %v", err)
	}
}

func rollbackLatestMigration(t *testing.T, ctx context.Context, dsn string) {
	t.Helper()
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatalf("open migrations db: %v", err)
	}
	provider, err := goose.NewProvider(goose.DialectPostgres, db, migrations.FS)
	if err != nil {
		db.Close()
		t.Fatalf("new migration provider: %v", err)
	}
	if _, err := provider.Down(ctx); err != nil {
		provider.Close()
		t.Fatalf("down latest migration: %v", err)
	}
	if err := provider.Close(); err != nil {
		t.Fatalf("close provider: %v", err)
	}
}

func migrationVersion(t *testing.T, ctx context.Context, dsn string) int64 {
	t.Helper()
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatalf("open version db: %v", err)
	}
	defer db.Close()
	var version int64
	if err := db.QueryRowContext(ctx,
		`SELECT COALESCE(max(version_id), 0) FROM goose_db_version WHERE is_applied`).Scan(&version); err != nil {
		t.Fatalf("read goose version: %v", err)
	}
	return version
}

func checkMigration0069Indexes(t *testing.T, ctx context.Context, dsn string, wantHealthy bool) {
	t.Helper()
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatalf("open index db: %v", err)
	}
	defer db.Close()
	conn, err := db.Conn(ctx)
	if err != nil {
		t.Fatalf("index conn: %v", err)
	}
	defer conn.Close()
	for _, spec := range migration0069Indexes {
		st, err := inspectIndex(ctx, conn, spec.name)
		if err != nil {
			t.Fatalf("inspect %s: %v", spec.name, err)
		}
		if wantHealthy {
			if !st.exists || !indexMatchesExpected(st, spec) || !st.healthy() {
				t.Fatalf("index %s not healthy: %+v", spec.name, st)
			}
		} else if st.exists && st.healthy() {
			t.Fatalf("index %s unexpectedly healthy/invalid was not cleaned: %+v", spec.name, st)
		}
	}
}

func TestMigrateConcurrentFresh(t *testing.T) {
	ctx := context.Background()
	dsn, _ := scratchMigrationDSN(t, ctx, "fresh")
	const replicas = 4
	var wg sync.WaitGroup
	errs := make(chan error, replicas)
	for i := 0; i < replicas; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			var st Store
			errs <- st.Migrate(ctx, dsn)
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent fresh migration failed: %v", err)
		}
	}
	wantVersion := latestMigrationVersion(t)
	if got := migrationVersion(t, ctx, dsn); got != wantVersion {
		t.Fatalf("version after concurrent fresh migrate = %d, want %d", got, wantVersion)
	}
	checkMigration0069Indexes(t, ctx, dsn, true)
}

func TestMigrateUpgradeFrom0068DownUp(t *testing.T) {
	ctx := context.Background()
	dsn, _ := scratchMigrationDSN(t, ctx, "upgrade")
	applyMigrationsUpTo(t, ctx, dsn, 68)
	if got := migrationVersion(t, ctx, dsn); got != 68 {
		t.Fatalf("version after up-to-68 = %d, want 68", got)
	}
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	conn, err := db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, spec := range migration0069Indexes {
		st, err := inspectIndex(ctx, conn, spec.name)
		if err != nil {
			t.Fatal(err)
		}
		if st.exists {
			t.Fatalf("index %s exists before migration 69", spec.name)
		}
	}
	conn.Close()
	db.Close()

	var st Store
	if err := st.Migrate(ctx, dsn); err != nil {
		t.Fatalf("upgrade 68->69: %v", err)
	}
	wantVersion := latestMigrationVersion(t)
	if got := migrationVersion(t, ctx, dsn); got != wantVersion {
		t.Fatalf("version after upgrade = %d, want %d", got, wantVersion)
	}
	checkMigration0069Indexes(t, ctx, dsn, true)

	// Roll back any migrations newer than 0069 before exercising 0069 down/up.
	for migrationVersion(t, ctx, dsn) > 69 {
		rollbackLatestMigration(t, ctx, dsn)
	}
	checkMigration0069Indexes(t, ctx, dsn, true)
	rollbackLatestMigration(t, ctx, dsn)
	if got := migrationVersion(t, ctx, dsn); got != 68 {
		t.Fatalf("version after 0069 down = %d, want 68", got)
	}
	if err := st.Migrate(ctx, dsn); err != nil {
		t.Fatalf("re-upgrade 68->69: %v", err)
	}
	if got := migrationVersion(t, ctx, dsn); got != wantVersion {
		t.Fatalf("version after re-upgrade = %d, want %d", got, wantVersion)
	}
	checkMigration0069Indexes(t, ctx, dsn, true)
}

func TestMigrateRecoversInterruptedIndex(t *testing.T) {
	ctx := context.Background()
	dsn, _ := scratchMigrationDSN(t, ctx, "recover")
	applyMigrationsUpTo(t, ctx, dsn, 68)
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `CREATE INDEX CONCURRENTLY jobs_queued_concurrency_group_idx
		ON jobs (concurrency_group) WHERE status = 'queued' AND concurrency_group <> ''`); err != nil {
		t.Fatalf("seed expected-shape index: %v", err)
	}
	if _, err := db.ExecContext(ctx, `UPDATE pg_index SET indisvalid = false, indisready = false
		WHERE indexrelid = to_regclass('jobs_queued_concurrency_group_idx')`); err != nil {
		db.Close()
		t.Fatalf("simulate interrupted index: %v", err)
	}
	if _, err := db.ExecContext(ctx, `CREATE TABLE unrelated_keep (id int primary key); INSERT INTO unrelated_keep VALUES (7);
		CREATE INDEX unrelated_keep_idx ON unrelated_keep (id)`); err != nil {
		db.Close()
		t.Fatalf("create unrelated object: %v", err)
	}
	db.Close()

	var st Store
	if err := st.Migrate(ctx, dsn); err != nil {
		t.Fatalf("recover interrupted index: %v", err)
	}
	wantVersion := latestMigrationVersion(t)
	if got := migrationVersion(t, ctx, dsn); got != wantVersion {
		t.Fatalf("version after recovery = %d, want %d", got, wantVersion)
	}
	checkMigration0069Indexes(t, ctx, dsn, true)
	db, err = sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var kept int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM unrelated_keep`).Scan(&kept); err != nil || kept != 1 {
		t.Fatalf("unrelated table/row changed: count=%d err=%v", kept, err)
	}
	var unrelatedIdx bool
	if err := db.QueryRowContext(ctx, `SELECT to_regclass('unrelated_keep_idx') IS NOT NULL`).Scan(&unrelatedIdx); err != nil || !unrelatedIdx {
		t.Fatalf("unrelated index dropped: exists=%v err=%v", unrelatedIdx, err)
	}
}

func TestMigrateRefusesUnrelatedOrAppliedBrokenIndex(t *testing.T) {
	ctx := context.Background()
	// A waiting caller honors context cancellation while another holder owns
	// the migration lock, and leaves the database untouched.
	t.Run("waits with cancellation", func(t *testing.T) {
		dsn, _ := scratchMigrationDSN(t, ctx, "cancel")
		lockDB, err := sql.Open("pgx", dsn)
		if err != nil {
			t.Fatal(err)
		}
		defer lockDB.Close()
		holder, err := lockDB.Conn(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := holder.ExecContext(ctx, `SELECT pg_advisory_lock($1)`, migrationLockKey); err != nil {
			holder.Close()
			t.Fatal(err)
		}
		defer func() {
			_, _ = holder.ExecContext(context.Background(), `SELECT pg_advisory_unlock($1)`, migrationLockKey)
			holder.Close()
		}()
		waitCtx, cancel := context.WithTimeout(ctx, 250*time.Millisecond)
		defer cancel()
		var st Store
		started := time.Now()
		err = st.Migrate(waitCtx, dsn)
		if err == nil || !strings.Contains(err.Error(), "waiting for migration lock") {
			t.Fatalf("canceled migration lock wait error = %v", err)
		}
		if elapsed := time.Since(started); elapsed > 3*time.Second {
			t.Fatalf("canceled migration lock wait took %v", elapsed)
		}
		var table *string
		if err := holder.QueryRowContext(ctx,
			`SELECT to_regclass('goose_db_version')::text`).Scan(&table); err != nil {
			t.Fatal(err)
		}
		if table != nil {
			t.Fatalf("canceled waiter created %v", *table)
		}
	})
	t.Run("conflicting unrelated index", func(t *testing.T) {
		dsn, _ := scratchMigrationDSN(t, ctx, "conflict")
		applyMigrationsUpTo(t, ctx, dsn, 68)
		db, err := sql.Open("pgx", dsn)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.ExecContext(ctx, `CREATE TABLE unrelated_keep (id int primary key);
			CREATE INDEX workflow_runs_queued_idx ON unrelated_keep (id)`); err != nil {
			db.Close()
			t.Fatalf("seed conflicting index: %v", err)
		}
		db.Close()
		var st Store
		err = st.Migrate(ctx, dsn)
		if err == nil || !strings.Contains(err.Error(), "does not match the expected migration 0069 index") {
			t.Fatalf("conflicting index error = %v", err)
		}
		db, err = sql.Open("pgx", dsn)
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		var exists bool
		if err := db.QueryRowContext(ctx,
			`SELECT to_regclass('workflow_runs_queued_idx') IS NOT NULL`).Scan(&exists); err != nil || !exists {
			t.Fatalf("conflicting index was dropped: exists=%v err=%v", exists, err)
		}
		if got := migrationVersion(t, ctx, dsn); got != 68 {
			t.Fatalf("version after refusal = %d, want 68", got)
		}
	})
	t.Run("invalid index with migration applied fails clearly", func(t *testing.T) {
		dsn, _ := scratchMigrationDSN(t, ctx, "applied")
		var st Store
		if err := st.Migrate(ctx, dsn); err != nil {
			t.Fatalf("migrate fresh: %v", err)
		}
		db, err := sql.Open("pgx", dsn)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.ExecContext(ctx, `UPDATE pg_index SET indisvalid = false
			WHERE indexrelid = to_regclass('workflow_runs_queued_idx')`); err != nil {
			db.Close()
			t.Fatalf("simulate broken applied index: %v", err)
		}
		db.Close()
		err = st.Migrate(ctx, dsn)
		if err == nil || !strings.Contains(err.Error(), "recorded as applied") || !strings.Contains(err.Error(), "rebuild it manually") {
			t.Fatalf("applied broken index error = %v", err)
		}
		db, err = sql.Open("pgx", dsn)
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		var valid bool
		if err := db.QueryRowContext(ctx, `SELECT indisvalid FROM pg_index
			WHERE indexrelid = to_regclass('workflow_runs_queued_idx')`).Scan(&valid); err != nil {
			t.Fatalf("read index validity: %v", err)
		}
		if valid {
			t.Fatal("broken index was silently marked valid")
		}
	})
}
