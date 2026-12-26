package store

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// PreviousGreenRun returns the newest completed successful run of the same
// workflow and ref created before the given run. Callers use it to compare
// duration and job changes against the last green baseline.
func (s *Store) PreviousGreenRun(ctx context.Context, orgID, projectID, workflowID uuid.UUID, ref string, before time.Time) (Run, error) {
	var id uuid.UUID
	err := s.pool.QueryRow(ctx, `
		SELECT r.id
		FROM workflow_runs r
		JOIN projects p ON p.id = r.project_id
		WHERE p.org_id = $1
		  AND r.project_id = $2
		  AND r.workflow_id = $3
		  AND r.ref = $4
		  AND r.status = 'completed'
		  AND r.conclusion = 'success'
		  AND r.created_at < $5
		ORDER BY r.created_at DESC
		LIMIT 1`, orgID, projectID, workflowID, ref, before).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return Run{}, ErrNotFound
	}
	if err != nil {
		return Run{}, err
	}
	return s.Run(ctx, id)
}

// SimilarFailure is a past failed job in the same project sharing the same
// failure classification and/or failed step name.
type SimilarFailure struct {
	JobID          uuid.UUID  `json:"job_id"`
	RunID          uuid.UUID  `json:"run_id"`
	RunNumber      int        `json:"run_number"`
	ProjectSlug    string     `json:"project_slug"`
	WorkflowName   string     `json:"workflow_name"`
	JobName        string     `json:"job_name"`
	Classification string     `json:"classification"`
	FailureStep    string     `json:"failure_step"`
	CompletedAt    *time.Time `json:"completed_at"`
}

func (s *Store) SimilarFailures(ctx context.Context, orgID, projectID, excludeRunID uuid.UUID, classification, stepName string, limit int) ([]SimilarFailure, error) {
	if classification == "" && stepName == "" {
		return []SimilarFailure{}, nil
	}
	if limit <= 0 || limit > 20 {
		limit = 5
	}
	rows, err := s.pool.Query(ctx, `
		SELECT j.id, r.id, r.run_number, p.slug, w.name, j.name, j.classification, st.name,
		       COALESCE(r.completed_at, r.created_at)
		FROM jobs j
		JOIN workflow_runs r ON r.id = j.run_id
		JOIN workflows w ON w.id = r.workflow_id
		JOIN projects p ON p.id = r.project_id
		JOIN steps st ON st.job_id = j.id AND st.conclusion = 'failure'
		WHERE p.org_id = $1
		  AND r.project_id = $2
		  AND r.id <> $3
		  AND j.conclusion = 'failure'
		  AND r.status = 'completed'
		  AND r.created_at > now() - interval '30 days'
		  AND ($4 = '' OR j.classification = $4)
		  AND ($5 = '' OR st.name = $5)
		ORDER BY r.created_at DESC, st.number
		LIMIT $6`, orgID, projectID, excludeRunID, classification, stepName, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []SimilarFailure{}
	seenRun := map[uuid.UUID]bool{}
	for rows.Next() {
		var f SimilarFailure
		if err := rows.Scan(&f.JobID, &f.RunID, &f.RunNumber, &f.ProjectSlug, &f.WorkflowName,
			&f.JobName, &f.Classification, &f.FailureStep, &f.CompletedAt); err != nil {
			return nil, err
		}
		if seenRun[f.RunID] {
			continue
		}
		seenRun[f.RunID] = true
		out = append(out, f)
		if len(out) >= limit {
			break
		}
	}
	return out, rows.Err()
}
