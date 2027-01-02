package store

import (
	"context"
	"errors"
	"math"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

const (
	// FlakeWindowDays is the rolling window used for flake scores.
	FlakeWindowDays = 14
	// FlakeFlipRateThreshold is the pass<->fail transition rate above which a
	// test with at least three runs is considered flaky.
	FlakeFlipRateThreshold = 0.20
	// MaxTestResultsPerJob caps one job's ingested test report.
	MaxTestResultsPerJob = 2000
)

type TestResult struct {
	ID         uuid.UUID `json:"id"`
	ProjectID  uuid.UUID `json:"project_id"`
	WorkflowID uuid.UUID `json:"workflow_id"`
	RunID      uuid.UUID `json:"run_id"`
	JobID      uuid.UUID `json:"job_id"`
	SHA        string    `json:"sha"`
	JobKey     string    `json:"job_key"`
	TestName   string    `json:"test_name"`
	Status     string    `json:"status"`
	DurationMS int64     `json:"duration_ms"`
	Message    string    `json:"message"`
	CreatedAt  time.Time `json:"created_at"`
	Flaky      bool      `json:"flaky"`
}

type TestResultInput struct {
	Name       string
	Status     string
	DurationMS int64
	Message    string
}

type Flake struct {
	TestName     string    `json:"test_name"`
	JobKey       string    `json:"job_key"`
	Score        float64   `json:"score"`
	FlipRate     float64   `json:"flip_rate"`
	SameSHAFlips int       `json:"same_sha_flips"`
	Failures     int       `json:"failures"`
	Passes       int       `json:"passes"`
	Total        int       `json:"total"`
	LastStatus   string    `json:"last_status"`
	LastSeen     time.Time `json:"last_seen"`
}

// TestDurationMedians returns 30-day median duration in milliseconds per test
// name for one project, powering timing-balanced auto-split shards.
func (s *Store) TestDurationMedians(ctx context.Context, projectID uuid.UUID) (map[string]float64, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT test_name,
		       COALESCE(percentile_cont(0.5) WITHIN GROUP (ORDER BY duration_ms::double precision), 0)
		FROM test_results
		WHERE project_id = $1
		  AND duration_ms > 0
		  AND created_at > now() - interval '30 days'
		GROUP BY test_name`, projectID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]float64{}
	for rows.Next() {
		var name string
		var med float64
		if err := rows.Scan(&name, &med); err != nil {
			return nil, err
		}
		out[name] = med
	}
	return out, rows.Err()
}

// InsertTestResults replaces a job's stored test results with the supplied
// batch, deriving project/workflow/run/sha/job_key from the job row so callers
// cannot cross tenant boundaries by spoofing ids. Returns the inserted count.
func (s *Store) InsertTestResults(ctx context.Context, jobID uuid.UUID, results []TestResultInput) (int, error) {
	if len(results) == 0 {
		return 0, nil
	}
	if len(results) > MaxTestResultsPerJob {
		results = results[:MaxTestResultsPerJob]
	}
	var projectID, workflowID, runID uuid.UUID
	var sha, jobKey string
	err := s.pool.QueryRow(ctx, `
		SELECT r.project_id, r.workflow_id, j.run_id, r.sha, j.job_key
		FROM jobs j JOIN workflow_runs r ON r.id = j.run_id
		WHERE j.id = $1`, jobID).Scan(&projectID, &workflowID, &runID, &sha, &jobKey)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, ErrNotFound
	}
	if err != nil {
		return 0, err
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `DELETE FROM test_results WHERE job_id = $1`, jobID); err != nil {
		return 0, err
	}
	batch := &pgx.Batch{}
	for _, r := range results {
		name := strings.TrimSpace(r.Name)
		if name == "" {
			continue
		}
		if len(name) > 512 {
			name = name[:512]
		}
		msg := strings.TrimSpace(r.Message)
		if len(msg) > 4000 {
			msg = msg[:4000]
		}
		status := r.Status
		if status != "pass" && status != "fail" && status != "skip" {
			status = "fail"
		}
		dur := r.DurationMS
		if dur < 0 {
			dur = 0
		}
		batch.Queue(`
			INSERT INTO test_results
				(project_id, workflow_id, run_id, job_id, sha, job_key, test_name, status, duration_ms, message)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)`,
			projectID, workflowID, runID, jobID, sha, jobKey, name, status, dur, msg)
	}
	inserted := 0
	if batch.Len() > 0 {
		br := tx.SendBatch(ctx, batch)
		for i := 0; i < batch.Len(); i++ {
			if _, err := br.Exec(); err != nil {
				_ = br.Close()
				return 0, err
			}
			inserted++
		}
		if err := br.Close(); err != nil {
			return 0, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, err
	}
	return inserted, nil
}

// TestsForRun returns the run's test results, verifying the run belongs to
// orgID first so foreign tenant ids answer ErrNotFound.
func (s *Store) TestsForRun(ctx context.Context, orgID, runID uuid.UUID) ([]TestResult, error) {
	var ok int
	err := s.pool.QueryRow(ctx, `
		SELECT 1 FROM workflow_runs r
		JOIN projects p ON p.id = r.project_id
		WHERE r.id = $1 AND p.org_id = $2`, runID, orgID).Scan(&ok)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	rows, err := s.pool.Query(ctx, `
		SELECT id, project_id, workflow_id, run_id, job_id, sha, job_key, test_name,
		       status, duration_ms, message, created_at
		FROM test_results
		WHERE run_id = $1
		ORDER BY job_key, test_name, created_at, id
		LIMIT 10000`, runID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []TestResult{}
	for rows.Next() {
		var t TestResult
		if err := rows.Scan(&t.ID, &t.ProjectID, &t.WorkflowID, &t.RunID, &t.JobID,
			&t.SHA, &t.JobKey, &t.TestName, &t.Status, &t.DurationMS, &t.Message, &t.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// ProjectFlakes computes flake scores over the rolling window: same-SHA
// fail->pass flips are decisive, and a high pass<->fail transition rate over
// at least three executions also qualifies. Scoped to orgID.
func (s *Store) ProjectFlakes(ctx context.Context, orgID, projectID uuid.UUID, days int, threshold float64) ([]Flake, error) {
	if days <= 0 {
		days = FlakeWindowDays
	}
	if days > 90 {
		days = 90
	}
	if threshold <= 0 || math.IsNaN(threshold) {
		threshold = FlakeFlipRateThreshold
	}
	if threshold > 1 {
		threshold = 1
	}
	rows, err := s.pool.Query(ctx, `
		SELECT t.job_key, t.test_name, t.sha, t.status, t.created_at
		FROM test_results t
		JOIN projects p ON p.id = t.project_id
		WHERE t.project_id = $1 AND p.org_id = $2
		  AND t.created_at >= now() - make_interval(days => $3::int)
		ORDER BY t.created_at ASC, t.id ASC`, projectID, orgID, days)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	type acc struct {
		Flake
		bySHA map[string][]string
		seq   []string
	}
	groups := map[string]*acc{}
	for rows.Next() {
		var jobKey, name, sha, status string
		var created time.Time
		if err := rows.Scan(&jobKey, &name, &sha, &status, &created); err != nil {
			return nil, err
		}
		key := jobKey + "\x00" + name
		a := groups[key]
		if a == nil {
			a = &acc{
				Flake: Flake{TestName: name, JobKey: jobKey},
				bySHA: map[string][]string{},
			}
			groups[key] = a
		}
		a.Total++
		a.LastStatus = status
		a.LastSeen = created
		if status == "skip" {
			continue
		}
		if status == "fail" {
			a.Failures++
		} else if status == "pass" {
			a.Passes++
		}
		a.seq = append(a.seq, status)
		a.bySHA[sha] = append(a.bySHA[sha], status)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	out := []Flake{}
	for _, a := range groups {
		for _, seq := range a.bySHA {
			for i := 1; i < len(seq); i++ {
				if seq[i-1] == "fail" && seq[i] == "pass" {
					a.SameSHAFlips++
				}
			}
		}
		transitions := 0
		for i := 1; i < len(a.seq); i++ {
			if a.seq[i-1] != a.seq[i] {
				transitions++
			}
		}
		if len(a.seq) > 1 {
			a.FlipRate = float64(transitions) / float64(len(a.seq)-1)
		}
		flaky := a.SameSHAFlips > 0 ||
			(len(a.seq) >= 3 && a.Failures > 0 && a.Passes > 0 && a.FlipRate > threshold)
		if !flaky {
			continue
		}
		a.Score = a.FlipRate
		if a.SameSHAFlips > 0 && a.Score < 0.5 {
			a.Score = 0.5
		}
		if a.Score > 1 {
			a.Score = 1
		}
		out = append(out, a.Flake)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Score != out[j].Score {
			return out[i].Score > out[j].Score
		}
		if !out[i].LastSeen.Equal(out[j].LastSeen) {
			return out[i].LastSeen.After(out[j].LastSeen)
		}
		if out[i].JobKey != out[j].JobKey {
			return out[i].JobKey < out[j].JobKey
		}
		return out[i].TestName < out[j].TestName
	})
	return out, nil
}

// QuarantinedTestNames returns the de-duplicated flaky test names for a
// project, sorted, so KERN_QUARANTINED_TESTS is deterministic.
func (s *Store) QuarantinedTestNames(ctx context.Context, orgID, projectID uuid.UUID) ([]string, error) {
	flakes, err := s.ProjectFlakes(ctx, orgID, projectID, FlakeWindowDays, FlakeFlipRateThreshold)
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	out := []string{}
	for _, f := range flakes {
		if !seen[f.TestName] {
			seen[f.TestName] = true
			out = append(out, f.TestName)
		}
	}
	sort.Strings(out)
	if len(out) > 200 {
		out = out[:200]
	}
	return out, nil
}

// PruneTestResults deletes test_results rows older than maxAge in bounded
// batches, returning the number removed.
func (s *Store) PruneTestResults(ctx context.Context, maxAge time.Duration) (int64, error) {
	if maxAge <= 0 {
		return 0, nil
	}
	var total int64
	for {
		tag, err := s.pool.Exec(ctx, `
			DELETE FROM test_results
			WHERE id IN (
				SELECT id FROM test_results
				WHERE created_at < now() - make_interval(secs => $1)
				LIMIT 1000
			)`, int64(maxAge.Seconds()))
		if err != nil {
			return total, err
		}
		total += tag.RowsAffected()
		if tag.RowsAffected() < 1000 {
			return total, nil
		}
	}
}
