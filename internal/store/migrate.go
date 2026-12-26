package store

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"

	"github.com/pressly/goose/v3"

	"github.com/dvorinka/kern/migrations"
)

// migrationLockKey serializes schema migrations across API replicas. It is
// distinct from the scheduler leader key and the test-suite lock key so a
// migration never waits on (or blocks) the scheduler or test harnesses.
const migrationLockKey int64 = 0x4B45524E02

// expectedIndex describes a partial index created by migration 0069. Health
// checks validate only these specific objects and never touch unrelated ones.
type expectedIndex struct {
	name            string
	table           string
	columns         []string
	predicateTokens []string
}

var migration0069Indexes = []expectedIndex{
	{
		name: "jobs_queued_concurrency_group_idx", table: "jobs",
		columns:         []string{"concurrency_group"},
		predicateTokens: []string{"status = 'queued'", "concurrency_group", "<> ''"},
	},
	{
		name: "workflow_runs_queued_idx", table: "workflow_runs",
		columns:         []string{"created_at", "id"},
		predicateTokens: []string{"status = 'queued'"},
	},
}

type indexState struct {
	exists    bool
	schema    string
	table     string
	valid     bool
	ready     bool
	live      bool
	def       string
	predicate string
}

func (st indexState) healthy() bool {
	return st.exists && st.valid && st.ready && st.live
}

func quoteIdent(s string) string {
	return `"` + strings.ReplaceAll(s, `"`, `""`) + `"`
}

func inspectIndex(ctx context.Context, conn *sql.Conn, name string) (indexState, error) {
	var st indexState
	err := conn.QueryRowContext(ctx, `
		SELECT n.nspname, tc.relname, i.indisvalid, i.indisready, i.indislive,
		       pg_get_indexdef(i.indexrelid),
		       COALESCE(pg_get_expr(i.indpred, i.indrelid), '')
		FROM pg_class ic
		JOIN pg_index i ON i.indexrelid = ic.oid
		JOIN pg_class tc ON tc.oid = i.indrelid
		JOIN pg_namespace n ON n.oid = ic.relnamespace
		WHERE ic.relname = $1 AND n.nspname = current_schema()`, name).
		Scan(&st.schema, &st.table, &st.valid, &st.ready, &st.live, &st.def, &st.predicate)
	if err == sql.ErrNoRows {
		return indexState{}, nil
	}
	if err != nil {
		return indexState{}, fmt.Errorf("inspect index %s: %w", name, err)
	}
	st.exists = true
	return st, nil
}

func indexMatchesExpected(st indexState, spec expectedIndex) bool {
	if !st.exists || st.table != spec.table {
		return false
	}
	if strings.Contains(st.def, "CREATE UNIQUE INDEX") {
		return false
	}
	if !strings.Contains(st.def, "USING btree ("+strings.Join(spec.columns, ", ")+")") {
		return false
	}
	if !strings.Contains(st.def, "WHERE") {
		return false
	}
	for _, tok := range spec.predicateTokens {
		if !strings.Contains(st.predicate, tok) {
			return false
		}
	}
	return true
}

func migrationApplied(ctx context.Context, conn *sql.Conn, version int64) (bool, error) {
	var exists bool
	if err := conn.QueryRowContext(ctx,
		`SELECT to_regclass('goose_db_version') IS NOT NULL`).Scan(&exists); err != nil {
		return false, fmt.Errorf("check goose version table: %w", err)
	}
	if !exists {
		return false, nil
	}
	var applied bool
	if err := conn.QueryRowContext(ctx,
		`SELECT EXISTS (SELECT 1 FROM goose_db_version WHERE version_id = $1 AND is_applied)`, version).
		Scan(&applied); err != nil {
		return false, fmt.Errorf("check goose version %d: %w", version, err)
	}
	return applied, nil
}

func indexRebuildHint(version int64, spec expectedIndex) string {
	return fmt.Sprintf("rebuild it manually with DROP INDEX CONCURRENTLY IF EXISTS %s; then run the CREATE INDEX CONCURRENTLY statements in migrations/%04d_claim_and_concurrency_indexes.sql (or roll migration %d back and re-apply it), then restart",
		quoteIdent(spec.name), version, version)
}

// prepareInterruptedIndexes validates the migration 0069 indexes before goose
// runs. An invalid matching index left by an interrupted CREATE INDEX
// CONCURRENTLY is safely dropped so 0069 rebuilds it; a conflicting object,
// or an invalid index whose migration is already recorded, fails with
// operator guidance instead of being dropped or accepted as healthy.
func prepareInterruptedIndexes(ctx context.Context, conn *sql.Conn) error {
	applied, err := migrationApplied(ctx, conn, 69)
	if err != nil {
		return err
	}
	states := make([]indexState, len(migration0069Indexes))
	for i, spec := range migration0069Indexes {
		st, err := inspectIndex(ctx, conn, spec.name)
		if err != nil {
			return err
		}
		states[i] = st
		if !st.exists {
			if applied {
				return fmt.Errorf("migration 69 is recorded as applied but expected index %q is missing; %s",
					spec.name, indexRebuildHint(69, spec))
			}
			continue
		}
		if !indexMatchesExpected(st, spec) {
			return fmt.Errorf("index %q on table %q does not match the expected migration 0069 index on %q (columns %v); KERN will not drop or reuse unrelated objects. Rename or drop the conflicting index manually, then restart",
				spec.name, st.table, spec.table, spec.columns)
		}
		if st.healthy() {
			continue
		}
		if applied {
			return fmt.Errorf("migration 69 is recorded as applied but index %q is not healthy (valid=%t ready=%t live=%t); an earlier CREATE INDEX CONCURRENTLY was interrupted; %s",
				spec.name, st.valid, st.ready, st.live, indexRebuildHint(69, spec))
		}
	}
	var drop []expectedIndex
	for i, spec := range migration0069Indexes {
		st := states[i]
		if st.exists && indexMatchesExpected(st, spec) && !st.healthy() {
			drop = append(drop, spec)
		}
	}
	for _, spec := range drop {
		st, err := inspectIndex(ctx, conn, spec.name)
		if err != nil {
			return err
		}
		if !st.exists || st.healthy() {
			continue
		}
		if _, err := conn.ExecContext(ctx,
			fmt.Sprintf(`DROP INDEX CONCURRENTLY IF EXISTS %s.%s`, quoteIdent(st.schema), quoteIdent(spec.name))); err != nil {
			return fmt.Errorf("recover interrupted index %q: drop it manually with DROP INDEX CONCURRENTLY %s.%s (%w)",
				spec.name, quoteIdent(st.schema), quoteIdent(spec.name), err)
		}
	}
	return nil
}

func validateMigration0069Indexes(ctx context.Context, conn *sql.Conn) error {
	for _, spec := range migration0069Indexes {
		st, err := inspectIndex(ctx, conn, spec.name)
		if err != nil {
			return err
		}
		if !st.exists {
			return fmt.Errorf("migration 0069 finished without expected index %q on %s; %s",
				spec.name, spec.table, indexRebuildHint(69, spec))
		}
		if !indexMatchesExpected(st, spec) {
			return fmt.Errorf("index %q on table %q does not match the expected migration 0069 index on %q; %s",
				spec.name, st.table, spec.table, indexRebuildHint(69, spec))
		}
		if !st.healthy() {
			return fmt.Errorf("index %q is not healthy after migration (valid=%t ready=%t live=%t); %s",
				spec.name, st.valid, st.ready, st.live, indexRebuildHint(69, spec))
		}
	}
	return nil
}

// runMigrations applies pending migrations under a session-level advisory
// lock. The lock connection is pinned so the lock survives the whole
// migration; goose runs on its own non-global provider, leaving a connection
// free in the pool (db max open is 4) and never touching the global goose
// configuration used by other callers.
func runMigrations(ctx context.Context, dsn string) error {
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		return fmt.Errorf("open migration connection: %w", err)
	}
	defer db.Close()
	// One pinned connection holds the advisory lock; goose needs a connection
	// of its own for SQL migrations and version bookkeeping.
	db.SetMaxOpenConns(4)
	db.SetMaxIdleConns(2)

	lockConn, err := db.Conn(ctx)
	if err != nil {
		return fmt.Errorf("open migration lock connection: %w", err)
	}
	defer lockConn.Close()
	acquired := false
	for {
		var ok bool
		if err := lockConn.QueryRowContext(ctx,
			`SELECT pg_try_advisory_lock($1)`, migrationLockKey).Scan(&ok); err != nil {
			return fmt.Errorf("acquire migration lock: %w", err)
		}
		if ok {
			acquired = true
			break
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("waiting for migration lock: %w", ctx.Err())
		case <-time.After(100 * time.Millisecond):
		}
	}
	if acquired {
		defer func() {
			unlockCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_, _ = lockConn.ExecContext(unlockCtx, `SELECT pg_advisory_unlock($1)`, migrationLockKey)
		}()
	}

	if err := prepareInterruptedIndexes(ctx, lockConn); err != nil {
		return fmt.Errorf("prepare migrations: %w", err)
	}
	provider, err := goose.NewProvider(goose.DialectPostgres, db, migrations.FS)
	if err != nil {
		return fmt.Errorf("create migration provider: %w", err)
	}
	if _, err := provider.Up(ctx); err != nil {
		return fmt.Errorf("run migrations: %w", err)
	}
	if err := validateMigration0069Indexes(ctx, lockConn); err != nil {
		return fmt.Errorf("validate migration indexes: %w", err)
	}
	return nil
}
