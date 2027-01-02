package store

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// CASEntry is one content-addressable remote build cache record (R12.2).
type CASEntry struct {
	ID         uuid.UUID `json:"id"`
	OrgID      uuid.UUID `json:"org_id"`
	ProjectID  uuid.UUID `json:"project_id"`
	Namespace  string    `json:"namespace"`
	Digest     string    `json:"digest"`
	SizeBytes  int64     `json:"size_bytes"`
	BlobRef    string    `json:"-"`
	CreatedAt  time.Time `json:"created_at"`
	LastUsedAt time.Time `json:"last_used_at"`
	ExpiresAt  time.Time `json:"expires_at"`
}

const casCols = `id, org_id, project_id, namespace, digest, size_bytes, blob_ref, created_at, last_used_at, expires_at`

func scanCASEntry(row pgx.Row) (CASEntry, error) {
	var e CASEntry
	err := row.Scan(&e.ID, &e.OrgID, &e.ProjectID, &e.Namespace, &e.Digest,
		&e.SizeBytes, &e.BlobRef, &e.CreatedAt, &e.LastUsedAt, &e.ExpiresAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return CASEntry{}, ErrNotFound
	}
	return e, err
}

// UpsertCASEntry creates or refreshes a project-scoped CAS entry.
func (s *Store) UpsertCASEntry(ctx context.Context, orgID, projectID uuid.UUID, namespace, digest, blobRef string, sizeBytes int64, ttl time.Duration) (CASEntry, error) {
	if ttl <= 0 {
		ttl = 7 * 24 * time.Hour
	}
	return scanCASEntry(s.pool.QueryRow(ctx, `
		INSERT INTO cas_entries (org_id, project_id, namespace, digest, size_bytes, blob_ref, expires_at)
		VALUES ($1, $2, $3, $4, $5, $6, now() + make_interval(secs => $7))
		ON CONFLICT (project_id, namespace, digest) DO UPDATE SET
			size_bytes = EXCLUDED.size_bytes,
			blob_ref = EXCLUDED.blob_ref,
			last_used_at = now(),
			expires_at = EXCLUDED.expires_at
		RETURNING `+casCols,
		orgID, projectID, namespace, digest, sizeBytes, blobRef, int64(ttl.Seconds())))
}

// LookupCASEntry fetches a non-expired CAS entry within (orgID, projectID, namespace, digest).
func (s *Store) LookupCASEntry(ctx context.Context, orgID, projectID uuid.UUID, namespace, digest string) (CASEntry, error) {
	return scanCASEntry(s.pool.QueryRow(ctx, `
		SELECT `+casCols+` FROM cas_entries
		WHERE org_id = $1 AND project_id = $2 AND namespace = $3 AND digest = $4
		  AND expires_at > now()`,
		orgID, projectID, namespace, digest))
}

// TouchCASEntry bumps last_used_at for LRU eviction accounting.
func (s *Store) TouchCASEntry(ctx context.Context, id uuid.UUID) {
	_, _ = s.pool.Exec(ctx, `UPDATE cas_entries SET last_used_at = now() WHERE id = $1`, id)
}

// DeleteCASEntryByID deletes one dangling CAS row whose blob disappeared.
func (s *Store) DeleteCASEntryByID(ctx context.Context, id uuid.UUID) error {
	_, err := s.pool.Exec(ctx, `DELETE FROM cas_entries WHERE id = $1`, id)
	return err
}

// DeleteProjectCASOverflow evicts least-recently-used CAS entries until a
// project fits within maxBytes, returning their blob references for
// reference-checked deletion.
func (s *Store) DeleteProjectCASOverflow(ctx context.Context, projectID uuid.UUID, maxBytes int64) ([]string, error) {
	if maxBytes <= 0 {
		return nil, nil
	}
	return s.deleteCacheRefs(ctx, `
		WITH ranked AS (
			SELECT id,
			       sum(size_bytes) OVER (
			           ORDER BY last_used_at DESC, created_at DESC, id
			       ) AS running_bytes
			FROM cas_entries
			WHERE project_id = $1
		)
		DELETE FROM cas_entries c
		USING ranked r
		WHERE c.id = r.id AND r.running_bytes > $2
		RETURNING c.blob_ref`, projectID, maxBytes)
}

// PruneExpiredCAS deletes expired CAS entries in bounded batches and returns
// their blob references for reference-checked deletion.
func (s *Store) PruneExpiredCAS(ctx context.Context) ([]string, error) {
	return s.deleteCacheRefs(ctx, `
		WITH doomed AS (
			SELECT id FROM cas_entries
			WHERE expires_at <= now()
			ORDER BY expires_at
			LIMIT 2000
		)
		DELETE FROM cas_entries c USING doomed d
		WHERE c.id = d.id
		RETURNING c.blob_ref`)
}

// ProjectCASStats returns total CAS entry count and logical bytes for one project.
func (s *Store) ProjectCASStats(ctx context.Context, orgID, projectID uuid.UUID) (count int, bytes int64, err error) {
	err = s.pool.QueryRow(ctx, `
		SELECT count(*), COALESCE(sum(size_bytes), 0)
		FROM cas_entries
		WHERE org_id = $1 AND project_id = $2`, orgID, projectID).Scan(&count, &bytes)
	return count, bytes, err
}

// BlobRefInUse reports whether any live artifact, cache_entries, or cas_entries
// row still points at blobRef. Callers must check this before removing objects
// under cas/ so deduplicated content shared across rows stays intact.
func (s *Store) BlobRefInUse(ctx context.Context, blobRef string) (bool, error) {
	if blobRef == "" {
		return false, nil
	}
	var inUse bool
	err := s.pool.QueryRow(ctx, `
		SELECT EXISTS (SELECT 1 FROM artifacts WHERE blob_ref = $1)
		    OR EXISTS (SELECT 1 FROM cache_entries WHERE blob_ref = $1)
		    OR EXISTS (SELECT 1 FROM cas_entries WHERE blob_ref = $1)`, blobRef).Scan(&inUse)
	return inUse, err
}
