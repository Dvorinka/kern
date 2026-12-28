package store

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// ErrExists is returned when a uniqueness guard prevents an insert.
var ErrExists = errors.New("already exists")

// CacheEntry is one saved cache archive. GitHub scopes caches per repository and
// branch; KERN approximates that with (project_id, scope) where scope is derived
// from the run's trust level.
type CacheEntry struct {
	ID         uuid.UUID  `json:"id"`
	ProjectID  uuid.UUID  `json:"project_id"`
	Key        string     `json:"key"`
	Version    string     `json:"version"`
	Scope      string     `json:"scope"`
	SizeBytes  int64      `json:"size_bytes"`
	BlobRef    string     `json:"-"`
	CreatedAt  time.Time  `json:"created_at"`
	LastUsedAt time.Time  `json:"last_used_at"`
	ExpiresAt  *time.Time `json:"expires_at"`
}

const cacheCols = `id, project_id, key, version, scope, size_bytes, blob_ref,
	created_at, last_used_at, expires_at`

func scanCacheEntry(row pgx.Row) (CacheEntry, error) {
	var e CacheEntry
	err := row.Scan(&e.ID, &e.ProjectID, &e.Key, &e.Version, &e.Scope,
		&e.SizeBytes, &e.BlobRef, &e.CreatedAt, &e.LastUsedAt, &e.ExpiresAt)
	return e, err
}

// CacheLookup resolves a cache key the way GitHub does: an exact match wins;
// otherwise each restore prefix is tried in order against the newest entry.
// Version encodes paths+compression in @actions/cache — a version-mismatched
// restore would hand a zstd caller a gzip archive (#369). "" matches all.
func (s *Store) CacheLookup(ctx context.Context, projectID uuid.UUID, key, version string, prefixes, scopes []string) (CacheEntry, error) {
	e, err := scanCacheEntry(s.pool.QueryRow(ctx,
		`SELECT `+cacheCols+` FROM cache_entries
		 WHERE project_id = $1 AND key = $2 AND scope = ANY($3)
		   AND ($4 = '' OR version = $4)
		 ORDER BY created_at DESC LIMIT 1`, projectID, key, scopes, version))
	if err == nil {
		return e, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return CacheEntry{}, err
	}
	// One query for all restore prefixes: the lowest ordinal prefix with a hit
	// wins, newest entry within it — identical to the prior per-prefix loop
	// but without the per-prefix round trip (#374). The version filter matches
	// the exact lookup above so a gzip archive never serves a zstd caller.
	e, err = scanCacheEntry(s.pool.QueryRow(ctx,
		`SELECT `+cacheCols+` FROM (
			SELECT ce.*, p.ord FROM cache_entries ce
			JOIN unnest($2::text[]) WITH ORDINALITY p(prefix, ord)
			  ON starts_with(ce.key, p.prefix) AND btrim(p.prefix) <> ''
			WHERE ce.project_id = $1 AND ce.scope = ANY($3)
			  AND ($4 = '' OR ce.version = $4)
		) t ORDER BY ord, created_at DESC LIMIT 1`, projectID, prefixes, scopes, version))
	if errors.Is(err, pgx.ErrNoRows) {
		return CacheEntry{}, ErrNotFound
	}
	return e, err
}

// SaveCacheEntry records a saved archive. Caches are immutable: an existing
// (project, key, version, scope) row yields ErrExists, matching GitHub's
// "another job may be creating this cache" behaviour.
func (s *Store) SaveCacheEntry(ctx context.Context, projectID uuid.UUID, key, version, scope, blobRef string, size int64) (CacheEntry, error) {
	e, err := scanCacheEntry(s.pool.QueryRow(ctx, `
		INSERT INTO cache_entries (project_id, key, version, scope, blob_ref, size_bytes)
		VALUES ($1, $2, $3, $4, $5, $6)
		ON CONFLICT (project_id, key, version, scope) DO NOTHING
		RETURNING `+cacheCols, projectID, key, version, scope, blobRef, size))
	if errors.Is(err, pgx.ErrNoRows) {
		return CacheEntry{}, ErrExists
	}
	return e, err
}

// DeleteStaleCacheEntries evicts entries GitHub would consider dead: untouched
// for maxAge (GitHub evicts after 7 days without a hit) or past an explicit
// expires_at. Returns blob references so the caller can drop the archives.
func (s *Store) DeleteStaleCacheEntries(ctx context.Context, maxAge time.Duration) ([]string, error) {
	return s.deleteCacheRefs(ctx, `
		DELETE FROM cache_entries
		WHERE last_used_at < now() - make_interval(secs => $1)
		   OR (expires_at IS NOT NULL AND expires_at < now())
		RETURNING blob_ref`, int64(maxAge.Seconds()))
}

// DeleteProjectCacheOverflow evicts least-recently-used entries until one
// project's total cache size fits maxBytes. Returns blob references so the
// caller can drop the archives. The cumulative window makes the boundary
// exact: entries are kept newest-first while their running total is <= maxBytes.
func (s *Store) DeleteProjectCacheOverflow(ctx context.Context, projectID uuid.UUID, maxBytes int64) ([]string, error) {
	return s.deleteCacheRefs(ctx, `
		WITH ranked AS (
			SELECT id, blob_ref,
			       sum(size_bytes) OVER (
			           ORDER BY last_used_at DESC, created_at DESC, id
			       ) AS running_bytes
			FROM cache_entries
			WHERE project_id = $1
		)
		DELETE FROM cache_entries c
		USING ranked r
		WHERE c.id = r.id AND r.running_bytes > $2
		RETURNING c.blob_ref`, projectID, maxBytes)
}

// DeleteAllProjectCacheOverflow evicts least-recently-used entries across every
// project whose total cache size exceeds maxBytes. Runs in the retention sweep
// to bound pre-existing overflow and enforce configured budget reductions.
func (s *Store) DeleteAllProjectCacheOverflow(ctx context.Context, maxBytes int64) ([]string, error) {
	return s.deleteCacheRefs(ctx, `
		WITH ranked AS (
			SELECT id, blob_ref,
			       sum(size_bytes) OVER (
			           PARTITION BY project_id
			           ORDER BY last_used_at DESC, created_at DESC, id
			       ) AS running_bytes
			FROM cache_entries
		)
		DELETE FROM cache_entries c
		USING ranked r
		WHERE c.id = r.id AND r.running_bytes > $1
		RETURNING c.blob_ref`, maxBytes)
}

// EvictCacheLRU deletes the least-recently-used cache entries across every
// project until their recorded sizes add up to at least need bytes, or the
// cache is empty. It returns the blob references and the bytes released.
func (s *Store) EvictCacheLRU(ctx context.Context, need int64) ([]string, int64, error) {
	rows, err := s.pool.Query(ctx, `
		WITH ranked AS (
			SELECT id,
			       sum(size_bytes) OVER (
			           ORDER BY last_used_at, created_at, id
			       ) - size_bytes AS before_bytes
			FROM cache_entries
		)
		DELETE FROM cache_entries c
		USING ranked r
		WHERE c.id = r.id AND r.before_bytes < $1
		RETURNING c.blob_ref, c.size_bytes`, need)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	var refs []string
	var freed int64
	for rows.Next() {
		var ref string
		var size int64
		if err := rows.Scan(&ref, &size); err != nil {
			return nil, 0, err
		}
		refs = append(refs, ref)
		freed += size
	}
	return refs, freed, rows.Err()
}

func (s *Store) deleteCacheRefs(ctx context.Context, query string, args ...any) ([]string, error) {
	rows, err := s.pool.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var refs []string
	for rows.Next() {
		var ref string
		if err := rows.Scan(&ref); err != nil {
			return nil, err
		}
		refs = append(refs, ref)
	}
	return refs, rows.Err()
}

// TouchCache refreshes last_used_at for eviction bookkeeping.
func (s *Store) TouchCache(ctx context.Context, id uuid.UUID) {
	_, _ = s.pool.Exec(ctx, `UPDATE cache_entries SET last_used_at = now() WHERE id = $1`, id)
}

// DeleteCacheEntryByID removes a cache_entries row unconditionally by primary
// key. Used when lookup/reserve detects the backing blob is already missing.
func (s *Store) DeleteCacheEntryByID(ctx context.Context, id uuid.UUID) error {
	_, err := s.pool.Exec(ctx, `DELETE FROM cache_entries WHERE id = $1`, id)
	return err
}

// DeleteCacheEntry removes an entry owned by the org and returns its blob
// reference so the caller can drop the archive as well.
func (s *Store) DeleteCacheEntry(ctx context.Context, orgID, id uuid.UUID) (string, error) {
	var blobRef string
	err := s.pool.QueryRow(ctx, `
		DELETE FROM cache_entries c USING projects p
		WHERE c.id = $1 AND p.id = c.project_id AND p.org_id = $2
		RETURNING c.blob_ref`, id, orgID).Scan(&blobRef)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrNotFound
	}
	return blobRef, err
}

// CacheEntries lists entries for the org overview/metrics surfaces.
func (s *Store) CacheEntries(ctx context.Context, orgID uuid.UUID, limit int) ([]CacheEntry, error) {
	limit, _ = page(limit, 0)
	rows, err := s.pool.Query(ctx, `
		SELECT c.id, c.project_id, c.key, c.version, c.scope, c.size_bytes, c.blob_ref,
		       c.created_at, c.last_used_at, c.expires_at
		FROM cache_entries c
		JOIN projects p ON p.id = c.project_id
		WHERE p.org_id = $1
		ORDER BY c.last_used_at DESC LIMIT $2`, orgID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []CacheEntry{}
	for rows.Next() {
		e, err := scanCacheEntry(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// CacheEntryByID resolves one cache entry scoped to the caller's org.
func (s *Store) CacheEntryByID(ctx context.Context, orgID, id uuid.UUID) (CacheEntry, error) {
	e, err := scanCacheEntry(s.pool.QueryRow(ctx, `
		SELECT c.id, c.project_id, c.key, c.version, c.scope, c.size_bytes, c.blob_ref,
		       c.created_at, c.last_used_at, c.expires_at
		FROM cache_entries c
		JOIN projects p ON p.id = c.project_id
		WHERE c.id = $1 AND p.org_id = $2`, id, orgID))
	if errors.Is(err, pgx.ErrNoRows) {
		return CacheEntry{}, ErrNotFound
	}
	return e, err
}

// CacheEntryFilter selects a paginated cache window with operator filters.
type CacheEntryFilter struct {
	OrgID            uuid.UUID
	ProjectID        *uuid.UUID
	Key              string
	OlderThanSeconds int64
	MinBytes         *int64
	MaxBytes         *int64
	Limit            int
	Offset           int
}

func cacheFilterArgs(f CacheEntryFilter, withPage bool) []any {
	var minSize, maxSize any
	if f.MinBytes != nil {
		minSize = *f.MinBytes
	}
	if f.MaxBytes != nil {
		maxSize = *f.MaxBytes
	}
	older := f.OlderThanSeconds
	if older < 0 {
		older = 0
	}
	args := []any{f.OrgID, f.ProjectID, f.Key, older, minSize, maxSize}
	if withPage {
		args = append(args, f.Limit, f.Offset)
	}
	return args
}

const cacheFilterWhere = `
	FROM cache_entries c
	JOIN projects p ON p.id = c.project_id
	WHERE p.org_id = $1
	  AND ($2::uuid IS NULL OR c.project_id = $2)
	  AND ($3 = '' OR c.key ILIKE '%' || $3 || '%')
	  AND ($4::bigint = 0 OR c.last_used_at < now() - make_interval(secs => $4))
	  AND ($5::bigint IS NULL OR c.size_bytes >= $5)
	  AND ($6::bigint IS NULL OR c.size_bytes <= $6)`

// CacheEntriesFiltered returns one bounded page plus the total matching rows.
func (s *Store) CacheEntriesFiltered(ctx context.Context, f CacheEntryFilter) ([]CacheEntry, int, error) {
	limit := f.Limit
	if limit <= 0 {
		limit = 200
	}
	if limit > 1000 {
		limit = 1000
	}
	offset := f.Offset
	if offset < 0 {
		offset = 0
	}
	f.Limit, f.Offset = limit, offset
	var total int
	if err := s.pool.QueryRow(ctx, `SELECT count(*) `+cacheFilterWhere,
		cacheFilterArgs(f, false)...).Scan(&total); err != nil {
		return nil, 0, err
	}
	rows, err := s.pool.Query(ctx, `
		SELECT c.id, c.project_id, c.key, c.version, c.scope, c.size_bytes, c.blob_ref,
		       c.created_at, c.last_used_at, c.expires_at `+cacheFilterWhere+`
		ORDER BY c.last_used_at DESC, c.id DESC LIMIT $7 OFFSET $8`,
		cacheFilterArgs(f, true)...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	out := []CacheEntry{}
	for rows.Next() {
		e, err := scanCacheEntry(rows)
		if err != nil {
			return nil, 0, err
		}
		out = append(out, e)
	}
	return out, total, rows.Err()
}

// CacheEntryStats reports org-wide totals for the cache page — the entry
// list is a bounded window, the KPIs must not be.
func (s *Store) CacheEntryStats(ctx context.Context, orgID uuid.UUID) (count int, bytes int64, largest int64, projects int, err error) {
	err = s.pool.QueryRow(ctx, `
		SELECT count(*), COALESCE(sum(c.size_bytes), 0), COALESCE(max(c.size_bytes), 0),
		       count(DISTINCT c.project_id)
		FROM cache_entries c
		JOIN projects p ON p.id = c.project_id
		WHERE p.org_id = $1`, orgID).Scan(&count, &bytes, &largest, &projects)
	return count, bytes, largest, projects, err
}
