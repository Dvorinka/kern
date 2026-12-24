package store

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// Release is one row in the org-scoped releases ledger, populated from
// GitHub release webhooks. RunID/RunNumber link the delivery to the run it
// started when a workflow subscribed to release.
type Release struct {
	ID          uuid.UUID  `json:"id"`
	OrgID       uuid.UUID  `json:"org_id"`
	ProjectID   uuid.UUID  `json:"project_id"`
	Tag         string     `json:"tag"`
	Name        string     `json:"name"`
	SHA         string     `json:"sha"`
	RunID       *uuid.UUID `json:"run_id"`
	Prerelease  bool       `json:"prerelease"`
	Draft       bool       `json:"draft"`
	Notes       string     `json:"notes"`
	PublishedAt *time.Time `json:"published_at"`
	CreatedAt   time.Time  `json:"created_at"`
	UpdatedAt   time.Time  `json:"updated_at"`
	// Joined fields for ledger listings.
	ProjectSlug string `json:"project_slug"`
	RunNumber   int    `json:"run_number"`
}

// ReleaseParams is the webhook-sourced ledger upsert. RunID is optional: a
// release edit or a delivery with no subscribed workflow keeps the linked run
// recorded by an earlier delivery.
type ReleaseParams struct {
	OrgID       uuid.UUID
	ProjectID   uuid.UUID
	Tag         string
	Name        string
	SHA         string
	RunID       *uuid.UUID
	Prerelease  bool
	Draft       bool
	Notes       string
	PublishedAt *time.Time
}

const releaseCols = `r.id, r.org_id, r.project_id, r.tag, r.name, r.sha, r.run_id,
	r.prerelease, r.draft, r.notes, r.published_at, r.created_at, r.updated_at,
	p.slug, COALESCE(wr.run_number, 0)`

// UpsertRelease records or updates a project's release row keyed by
// (project_id, tag). The project is joined by org so a caller can never write
// a release into another tenant's project.
func (s *Store) UpsertRelease(ctx context.Context, in ReleaseParams) (Release, error) {
	var out Release
	err := s.pool.QueryRow(ctx, `
		WITH upserted AS (
			INSERT INTO releases
				(org_id, project_id, tag, name, sha, run_id, prerelease, draft, notes, published_at, updated_at)
			SELECT p.org_id, p.id, $3, $4, $5, $6, $7, $8, $9, $10, now()
			FROM projects p
			WHERE p.id = $2 AND p.org_id = $1
			ON CONFLICT (project_id, tag) DO UPDATE SET
				org_id = EXCLUDED.org_id,
				name = EXCLUDED.name,
				sha = COALESCE(NULLIF(EXCLUDED.sha, ''), releases.sha),
				run_id = COALESCE(EXCLUDED.run_id, releases.run_id),
				prerelease = EXCLUDED.prerelease,
				draft = EXCLUDED.draft,
				notes = EXCLUDED.notes,
				published_at = COALESCE(EXCLUDED.published_at, releases.published_at),
				updated_at = now()
			RETURNING id, org_id, project_id, tag, name, sha, run_id,
				prerelease, draft, notes, published_at, created_at, updated_at
		)
		SELECT r.id, r.org_id, r.project_id, r.tag, r.name, r.sha, r.run_id,
		       r.prerelease, r.draft, r.notes, r.published_at, r.created_at, r.updated_at,
		       p.slug, COALESCE(wr.run_number, 0)
		FROM upserted r
		JOIN projects p ON p.id = r.project_id
		LEFT JOIN workflow_runs wr ON wr.id = r.run_id`,
		in.OrgID, in.ProjectID, in.Tag, in.Name, in.SHA, in.RunID,
		in.Prerelease, in.Draft, in.Notes, in.PublishedAt).
		Scan(&out.ID, &out.OrgID, &out.ProjectID, &out.Tag, &out.Name, &out.SHA, &out.RunID,
			&out.Prerelease, &out.Draft, &out.Notes, &out.PublishedAt, &out.CreatedAt,
			&out.UpdatedAt, &out.ProjectSlug, &out.RunNumber)
	if errors.Is(err, pgx.ErrNoRows) {
		return Release{}, ErrNotFound
	}
	return out, err
}

// Releases lists the org's releases newest-first, optionally scoped to one
// project. Ordering uses publication time when present, else creation time.
func (s *Store) Releases(ctx context.Context, orgID uuid.UUID, projectID *uuid.UUID, limit int) ([]Release, error) {
	limit, _ = page(limit, 0)
	rows, err := s.pool.Query(ctx, `
		SELECT `+releaseCols+`
		FROM releases r
		JOIN projects p ON p.id = r.project_id
		LEFT JOIN workflow_runs wr ON wr.id = r.run_id
		WHERE r.org_id = $1 AND ($2::uuid IS NULL OR r.project_id = $2)
		ORDER BY COALESCE(r.published_at, r.created_at) DESC, r.created_at DESC, r.tag
		LIMIT $3`, orgID, projectID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Release{}
	for rows.Next() {
		var r Release
		if err := rows.Scan(&r.ID, &r.OrgID, &r.ProjectID, &r.Tag, &r.Name, &r.SHA, &r.RunID,
			&r.Prerelease, &r.Draft, &r.Notes, &r.PublishedAt, &r.CreatedAt, &r.UpdatedAt,
			&r.ProjectSlug, &r.RunNumber); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}
