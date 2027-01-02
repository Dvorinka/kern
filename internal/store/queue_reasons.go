package store

import (
	"context"
	"fmt"
	"strconv"

	"github.com/google/uuid"
)

// QueueReasons explains why each queued job in an org is waiting, combining
// label starvation, claim gates, job/run concurrency groups, project caps,
// and queue depth ahead of the job. Advisory and best-effort by design.
func (s *Store) QueueReasons(ctx context.Context, orgID uuid.UUID) (map[uuid.UUID]string, error) {
	reasons := map[uuid.UUID]string{}
	// Jobs with no eligible open runner: either a label/trust mismatch or
	// matching runners whose claim gates are engaged.
	pausedRows, err := s.pool.Query(ctx, `
		SELECT j.id,
		       (SELECT count(*) FROM runners rn
		         WHERE rn.org_id = p.org_id
		           AND rn.status = 'online' AND NOT rn.draining
		           AND j.runs_on <@ (rn.labels || ARRAY['self-hosted', 'kern', rn.name])
		           AND (rn.executor <> 'host' OR r.trust_level NOT IN ('fork', 'pull_request'))
		           AND rn.claims_paused <> '') AS paused_matches,
		       COALESCE((SELECT string_agg(DISTINCT rn.claims_paused, ', ' ORDER BY rn.claims_paused)
		         FROM runners rn
		         WHERE rn.org_id = p.org_id
		           AND rn.status = 'online' AND NOT rn.draining
		           AND j.runs_on <@ (rn.labels || ARRAY['self-hosted', 'kern', rn.name])
		           AND (rn.executor <> 'host' OR r.trust_level NOT IN ('fork', 'pull_request'))
		           AND rn.claims_paused <> ''), '') AS paused_reasons,
		       (SELECT count(*) FROM runners rn
		         WHERE rn.org_id = p.org_id
		           AND rn.status = 'online' AND NOT rn.draining
		           AND j.runs_on <@ (rn.labels || ARRAY['self-hosted', 'kern', rn.name])
		           AND rn.executor = 'host'
		           AND r.trust_level IN ('fork', 'pull_request')) AS host_blocked_matches
		FROM jobs j
		JOIN workflow_runs r ON r.id = j.run_id
		JOIN projects p ON p.id = r.project_id
		WHERE p.org_id = $1
		  AND j.status = 'queued'
		  AND r.status IN ('queued', 'in_progress')
		  AND NOT EXISTS (
			SELECT 1 FROM runners rn
			WHERE rn.org_id = p.org_id
			  AND rn.status = 'online' AND NOT rn.draining
			  AND j.runs_on <@ (rn.labels || ARRAY['self-hosted', 'kern', rn.name])
			  AND (rn.executor <> 'host' OR r.trust_level NOT IN ('fork', 'pull_request'))
			  AND rn.claims_paused = ''
		  )`, orgID)
	if err != nil {
		return nil, fmt.Errorf("queue reasons unmatched: %w", err)
	}
	for pausedRows.Next() {
		var id uuid.UUID
		var pausedMatches, hostBlocked int
		var pausedReasons string
		if err := pausedRows.Scan(&id, &pausedMatches, &pausedReasons, &hostBlocked); err != nil {
			pausedRows.Close()
			return nil, err
		}
		if pausedMatches > 0 {
			if pausedReasons != "" {
				reasons[id] = "matching runner(s) paused: " + pausedReasons
			} else {
				reasons[id] = "matching runner(s) paused by claim gate (disk/memory/overload)"
			}
		} else if hostBlocked > 0 {
			reasons[id] = "matching runners use host executor which cannot run untrusted pull_request/fork jobs (enable pr_trust or add a docker runner)"
		} else {
			reasons[id] = "no online runner matches runs-on labels"
		}
	}
	if err := pausedRows.Err(); err != nil {
		pausedRows.Close()
		return nil, err
	}
	pausedRows.Close()

	rows, err := s.pool.Query(ctx, `
		SELECT j.id,
		       (SELECT count(*) FROM jobs q
		          JOIN workflow_runs qr ON qr.id = q.run_id
		          JOIN projects qp ON qp.id = qr.project_id
		         WHERE qp.org_id = p.org_id
		           AND q.status = 'queued'
		           AND qr.status IN ('queued', 'in_progress')
		           AND (q.priority > j.priority
		                OR (q.priority = j.priority
		                    AND (q.queued_at, q.id) < (j.queued_at, j.id)))) AS ahead,
		       j.concurrency_group,
		       EXISTS (
		           SELECT 1 FROM jobs q
		             JOIN workflow_runs qr ON qr.id = q.run_id
		            WHERE qr.project_id = p.id
		              AND q.concurrency_group = j.concurrency_group
		              AND q.id <> j.id
		              AND q.status = 'in_progress'
		       ) AS group_busy,
		       EXISTS (
		           SELECT 1 FROM jobs q
		             JOIN workflow_runs qr ON qr.id = q.run_id
		            WHERE qr.project_id = p.id
		              AND q.concurrency_group = j.concurrency_group
		              AND q.id <> j.id
		              AND q.status = 'queued'
		              AND (q.queued_at, q.id) < (j.queued_at, j.id)
		       ) AS group_ahead,
		       r.concurrency_group,
		       EXISTS (
		           SELECT 1 FROM workflow_runs o
		            WHERE o.project_id = r.project_id
		              AND o.id <> r.id
		              AND o.concurrency_group = r.concurrency_group
		              AND o.concurrency_group <> ''
		              AND o.status = 'in_progress'
		       ) AS run_busy,
		       EXISTS (
		           SELECT 1 FROM workflow_runs o
		            WHERE o.project_id = r.project_id
		              AND o.id <> r.id
		              AND o.concurrency_group = r.concurrency_group
		              AND o.concurrency_group <> ''
		              AND o.status = 'queued'
		              AND (o.created_at, o.id) < (r.created_at, r.id)
		       ) AS run_ahead,
		       COALESCE(p.settings->>'max_concurrent_jobs', ''),
		       (SELECT count(*) FROM jobs q
		          JOIN workflow_runs qr ON qr.id = q.run_id
		         WHERE qr.project_id = p.id AND q.status = 'in_progress') AS project_running
		FROM jobs j
		JOIN workflow_runs r ON r.id = j.run_id
		JOIN projects p ON p.id = r.project_id
		WHERE p.org_id = $1
		  AND j.status = 'queued'
		  AND r.status IN ('queued', 'in_progress')`, orgID)
	if err != nil {
		return nil, fmt.Errorf("queue reasons: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var (
			id                                       uuid.UUID
			ahead, projectRunning                    int
			jobGroup, runGroup, maxJobsRaw           string
			groupBusy, groupAhead, runBusy, runAhead bool
		)
		if err := rows.Scan(&id, &ahead, &jobGroup, &groupBusy, &groupAhead,
			&runGroup, &runBusy, &runAhead, &maxJobsRaw, &projectRunning); err != nil {
			return nil, err
		}
		if _, fixed := reasons[id]; fixed {
			continue
		}
		switch {
		case jobGroup != "" && groupBusy:
			reasons[id] = "concurrency group " + jobGroup + " is busy"
		case jobGroup != "" && groupAhead:
			reasons[id] = "queued behind an older job in concurrency group " + jobGroup
		case runGroup != "" && runBusy:
			reasons[id] = "workflow concurrency group " + runGroup + " is busy"
		case runGroup != "" && runAhead:
			reasons[id] = "queued behind an older run in concurrency group " + runGroup
		case maxJobsRaw != "" && isPositiveInt(maxJobsRaw) && projectRunning >= atoiPositive(maxJobsRaw):
			reasons[id] = "project concurrency cap reached (max_concurrent_jobs " + maxJobsRaw + ")"
		case ahead > 0:
			reasons[id] = "behind " + strconv.Itoa(ahead) + " queued job" + pluralS(ahead)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return reasons, nil
}

func isPositiveInt(s string) bool {
	n, err := strconv.Atoi(s)
	return err == nil && n > 0
}

func atoiPositive(s string) int {
	n, _ := strconv.Atoi(s)
	return n
}

func pluralS(n int) string {
	if n == 1 {
		return ""
	}
	return "s"
}
