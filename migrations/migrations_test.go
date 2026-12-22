package migrations

// Migration integrity gate (#incident: goose "duplicate version 37" panic
// crash-looped the API in production when two parallel PRs claimed the same
// version). These checks run under `go test ./...` in both CI pipelines —
// KERN dogfood and GitHub Actions — so a bad migration can never merge.

import (
	"database/sql"
	"io/fs"
	"math"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"

	_ "github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"
)

var migNameRe = regexp.MustCompile(`^(\d{4})_[a-z0-9_]+\.sql$`)

func TestMigrationIntegrity(t *testing.T) {
	var names []string
	err := fs.WalkDir(FS, ".", func(path string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() && strings.HasSuffix(path, ".sql") {
			names = append(names, path)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(names)

	seen := map[int64]string{}
	var versions []int64
	for _, name := range names {
		base := name[strings.LastIndex(name, "/")+1:]
		m := migNameRe.FindStringSubmatch(base)
		if m == nil {
			t.Errorf("bad migration filename %q — want NNNN_snake_name.sql", base)
			continue
		}
		v, _ := strconv.ParseInt(m[1], 10, 64)
		if prev, dup := seen[v]; dup {
			t.Errorf("duplicate migration version %04d: %s and %s", v, prev, base)
		}
		seen[v] = base
		versions = append(versions, v)

		body, err := fs.ReadFile(FS, name)
		if err != nil {
			t.Fatal(err)
		}
		text := string(body)
		if !strings.Contains(text, "-- +goose Up") {
			t.Errorf("%s: missing '-- +goose Up' section", base)
		}
		if !strings.Contains(text, "-- +goose Down") {
			t.Errorf("%s: missing '-- +goose Down' section", base)
		}
	}

	// Strictly sequential, no gaps: keeps "which migration is next" obvious
	// during parallel work — the class of bug that produced the 0037 clash.
	for i, v := range versions {
		if want := int64(i + 1); v != want {
			t.Fatalf("migration sequence gap: position %d has version %04d, want %04d", i+1, v, want)
		}
	}

	// The real parser: goose panics on duplicate versions inside
	// sortAndConnectMigrations — exactly the production failure mode.
	goose.SetBaseFS(FS)
	if _, err := goose.CollectMigrations(".", 0, math.MaxInt64); err != nil {
		t.Fatalf("goose cannot parse migrations: %v", err)
	}
}

// goose splits a migration on semicolons unless the statement sits between
// "-- +goose StatementBegin" and "-- +goose StatementEnd". A plpgsql body
// outside such a block is cut mid-function: v0.25.0 shipped 0046 that way and
// crash-looped the production API with "unterminated dollar-quoted string".
func TestDollarQuotedBodiesUseStatementBlocks(t *testing.T) {
	names, err := fs.Glob(FS, "*.sql")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range names {
		b, err := fs.ReadFile(FS, name)
		if err != nil {
			t.Fatal(err)
		}
		inBlock := false
		for i, line := range strings.Split(string(b), "\n") {
			trimmed := strings.TrimSpace(line)
			switch trimmed {
			case "-- +goose StatementBegin":
				inBlock = true
				continue
			case "-- +goose StatementEnd":
				inBlock = false
				continue
			}
			if !inBlock && strings.Contains(line, "$$") && !strings.HasPrefix(trimmed, "--") {
				t.Errorf("%s:%d: dollar-quoted body outside a goose StatementBegin/StatementEnd block", name, i+1)
			}
		}
	}
}

// TestMigrationsApply runs every migration against a real, empty database when
// one is provided (name must contain kern_test). It is the only check that
// exercises goose's statement splitting end to end.
func TestMigrationsApply(t *testing.T) {
	dsn := os.Getenv("KERN_TEST_MIGRATIONS_URL")
	if dsn == "" {
		t.Skip("KERN_TEST_MIGRATIONS_URL not set")
	}
	if !strings.Contains(dsn, "kern_test") {
		t.Skip("refusing to migrate a database whose name lacks 'kern_test'")
	}
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	goose.SetBaseFS(FS)
	if err := goose.SetDialect("postgres"); err != nil {
		t.Fatal(err)
	}
	if err := goose.Up(db, "."); err != nil {
		t.Fatalf("goose up: %v", err)
	}
	if err := goose.Down(db, "."); err != nil {
		t.Fatalf("goose down (latest migration): %v", err)
	}
	if err := goose.Up(db, "."); err != nil {
		t.Fatalf("goose re-up (latest migration): %v", err)
	}
}
