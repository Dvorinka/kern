package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// JobsReadyChannel carries an org ID whenever a job becomes claimable, waking
// parked runner claim long-polls. Notifications fire on commit.
const JobsReadyChannel = "kern_jobs_ready"

type execer interface {
	Exec(ctx context.Context, sql string, arguments ...any) (pgconn.CommandTag, error)
}

// notifyJobsReady is best-effort: a failed NOTIFY degrades to the claim
// long-poll fallback timer rather than failing the job state change.
func notifyJobsReady(ctx context.Context, q execer, orgID uuid.UUID) {
	if orgID == uuid.Nil {
		return
	}
	_, _ = q.Exec(ctx, `SELECT pg_notify($1, $2)`, JobsReadyChannel, orgID.String())
}

// claimCPUMarginPct is the cpu_percent gap required before an equally
// job-loaded peer wins the claim tiebreak. Heartbeat CPU is a noisy
// point sample; without a margin two saturated runners would trade claims.
const claimCPUMarginPct = 15.0

// claimStarveAfterSeconds is the maximum wait before FIFO precedence: past
// this queue age a job stops yielding to longer-estimate and DAG-unblocking
// work at equal priority. Longest-pole-first ordering (#372) minimises a run's
// makespan, but under a steady stream of long builds a 40s lint job never
// reaches the head. Past this age jobs claim FIFO ahead of fresher work
// (higher priority and all eligibility gates still order ahead of it).
const claimStarveAfterSeconds = 180

// OOM retry memory boost (R5.3): an automatic oom requeue records a one-step
// memory multiplier on the job row. The multiplier is capped at 2x and the
// runner still bounds the resulting limit to its host memory ceiling.
const (
	OOMRetryMemBoostFactor = 1.5
	MaxMemBoostFactor      = 2.0
)

// ClampMemBoostFactor bounds a memory boost factor to [1, MaxMemBoostFactor].
// Non-finite or sub-1 values disable the boost.
func ClampMemBoostFactor(f float64) float64 {
	if math.IsNaN(f) || f <= 1 {
		return 1
	}
	if f > MaxMemBoostFactor {
		return MaxMemBoostFactor
	}
	return f
}

// ClaimedJob is everything a runner needs to execute a job. It deliberately excludes
// anything the runner must not know (secrets are delivered separately, per job).
type ClaimedJob struct {
	Job             Job            `json:"job"`
	Run             Run            `json:"run"`
	Project         Project        `json:"-"`
	StepSpecs       []StepSeed     `json:"-"`
	LeaseExpiresAt  time.Time      `json:"lease_expires_at"`
	Attempt         int            `json:"attempt"`
	Source          map[string]any `json:"-"`
	TimeoutSeconds  int            `json:"timeout_seconds"`
	WorkflowContent string         `json:"-"`
	// Traceparent carries the persisted W3C trace context of the run so the
	// runner can continue the trace as child spans (R7.4).
	Traceparent string `json:"traceparent,omitempty"`
}

// ClaimJobOptions controls optional lane filters during claim.
type ClaimJobOptions struct {
	// LightOnly restricts claims to resource_class='light' jobs for fast-lane
	// worker slots without suppressing against busy heavy peers.
	LightOnly bool
}

// ClaimJob atomically takes one queued job that the runner is compatible with.
// Returns (nil, nil) when the queue is empty.
func (s *Store) ClaimJob(ctx context.Context, runnerID uuid.UUID, lease time.Duration) (*ClaimedJob, error) {
	return s.ClaimJobWithOptions(ctx, runnerID, lease, ClaimJobOptions{})
}

// ClaimJobWithOptions atomically claims one queued job honoring tenant,
// trust, quota, host-group shared budget, fair-share, DAG critical-path,
// warm affinity, and starvation-guard invariants.
func (s *Store) ClaimJobWithOptions(ctx context.Context, runnerID uuid.UUID, lease time.Duration, opts ClaimJobOptions) (*ClaimedJob, error) {
	leaseSeconds := int(lease.Seconds())
	var jobID uuid.UUID
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("begin claim: %w", err)
	}
	defer tx.Rollback(ctx)
	// Serialize claims per org: max-parallel and job-level concurrency compare
	// against in-progress counts, and concurrent claim statements would
	// otherwise share a stale snapshot and overshoot the cap. The lock lives
	// only for the claim statement (released at commit below).
	tag, err := tx.Exec(ctx, `
		SELECT pg_advisory_xact_lock(hashtextextended(org_id::text, 0))
		FROM runners WHERE id = $1`, runnerID)
	if err != nil {
		return nil, fmt.Errorf("lock claim runner org: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return nil, nil
	}
	err = tx.QueryRow(ctx, `
		WITH me AS (
			SELECT r.*,
				btrim(COALESCE(s.settings->>'min_runner_version', '')) AS min_runner_version,
				COALESCE(s.settings->>'quarantine_dev_runners', 'off') = 'on' AS quarantine_dev
			FROM runners r
			LEFT JOIN orgs s ON s.id = r.org_id
			WHERE r.id = $1
		), active_loads AS MATERIALIZED (
			-- Aggregate in-progress counts once per claim instead of a
			-- correlated subquery per online runner.
			SELECT runner_id, count(*) AS load
			FROM jobs
			WHERE status = 'in_progress' AND runner_id IS NOT NULL
			GROUP BY runner_id
		), fleet AS MATERIALIZED (
			-- claims_paused/cpu_percent feed the yield rule: paused peers
			-- cannot take work, and among equally busy peers the cooler host
			-- wins (#310).
			SELECT r.id, r.labels,
				(r.labels || ARRAY['self-hosted', 'kern', r.name]) AS eff_labels,
				r.executor, r.claims_paused, r.cpu_percent,
				r.concurrency,
				CASE WHEN r.memory_bytes > 0 AND r.mem_used_bytes IS NOT NULL
				     THEN GREATEST(0, LEAST(100, (r.mem_used_bytes::float8 / r.memory_bytes::float8) * 100.0))
				     ELSE NULL END AS mem_pct,
				CASE WHEN r.memory_bytes > 0
				     THEN GREATEST(0, r.memory_bytes - COALESCE(r.mem_used_bytes, 0))
				     ELSE NULL END AS free_mem_bytes,
				COALESCE(al.load, 0) AS load,
				-- Version policy (R5.1): compliant means at least
				-- min_runner_version when configured and not a
				-- quarantined dev stamp.
				(CASE
					WHEN me.min_runner_version !~ '^v?[0-9]+\.[0-9]+\.[0-9]+' THEN true
					WHEN r.version !~ '^v?[0-9]+\.[0-9]+\.[0-9]+' THEN false
					ELSE (
						(regexp_match(r.version, '^v?([0-9]+)\.([0-9]+)\.([0-9]+)'))[1]::bigint * 1000000
					  + (regexp_match(r.version, '^v?([0-9]+)\.([0-9]+)\.([0-9]+)'))[2]::bigint * 1000
					  + (regexp_match(r.version, '^v?([0-9]+)\.([0-9]+)\.([0-9]+)'))[3]::bigint
					) >= (
						(regexp_match(me.min_runner_version, '^v?([0-9]+)\.([0-9]+)\.([0-9]+)'))[1]::bigint * 1000000
					  + (regexp_match(me.min_runner_version, '^v?([0-9]+)\.([0-9]+)\.([0-9]+)'))[2]::bigint * 1000
					  + (regexp_match(me.min_runner_version, '^v?([0-9]+)\.([0-9]+)\.([0-9]+)'))[3]::bigint
					)
				END
				AND (NOT me.quarantine_dev OR lower(btrim(r.version)) <> 'dev')) AS compliant
			FROM runners r
			CROSS JOIN me
			LEFT JOIN active_loads al ON al.runner_id = r.id
			WHERE r.org_id = me.org_id
			  AND r.status = 'online'
			  AND NOT r.draining
		), proj_caps AS MATERIALIZED (
			-- Per-project concurrency quota: only projects in this org carrying
			-- a positive numeric max_concurrent_jobs appear here, so a
			-- LEFT JOIN miss means uncapped. The in-progress count is
			-- computed once per claim, not once per candidate row.
			SELECT p.id AS project_id,
				(p.settings->>'max_concurrent_jobs')::int AS max_jobs,
				(SELECT count(*) FROM jobs q
				 JOIN workflow_runs qr ON qr.id = q.run_id
				 WHERE qr.project_id = p.id
				   AND q.status = 'in_progress') AS running
			FROM projects p
			CROSS JOIN me
			WHERE p.org_id = me.org_id
			  AND p.settings->>'max_concurrent_jobs' ~ '^[1-9]\d*$'
			-- Row lock serializes concurrent claims per capped project —
			-- without it two claims read the same pre-UPDATE running count
			-- and overshoot the quota (#372).
			FOR UPDATE OF p
		), token_caps AS MATERIALIZED (
			-- Per-token concurrency quota (#356): a dispatch token carrying
			-- max_concurrent_jobs may hold only that many in-progress jobs
			-- at once, so one tenant cannot flood the pool. A LEFT JOIN
			-- miss (session/webhook runs, uncapped tokens) is uncapped.
			-- Scope by tokens with queued or running work in this org rather
			-- than by current org membership: runs dispatched before the
			-- owner was removed from the org must keep their cap.
			SELECT t.id AS token_id, t.max_concurrent_jobs AS max_jobs,
				(SELECT count(*) FROM jobs q
				 JOIN workflow_runs qr ON qr.id = q.run_id
				 WHERE qr.dispatch_token_id = t.id
				   AND q.status = 'in_progress') AS running
			FROM api_tokens t
			CROSS JOIN me
			WHERE t.max_concurrent_jobs > 0
			  AND EXISTS (
				SELECT 1
				FROM workflow_runs qr
				JOIN jobs q ON q.run_id = qr.id
				JOIN projects p ON p.id = qr.project_id
				WHERE qr.dispatch_token_id = t.id
				  AND p.org_id = me.org_id
				  AND q.status IN ('queued', 'in_progress')
			  )
			FOR UPDATE OF t
		), proj_active AS MATERIALIZED (
			-- Work-conserving fair-share: count in-progress jobs per project so
			-- idle projects claim ahead of repos already holding multiple slots.
			SELECT r.project_id, count(*) AS running
			FROM jobs j
			JOIN workflow_runs r ON r.id = j.run_id
			JOIN projects p ON p.id = r.project_id
			CROSS JOIN me
			WHERE p.org_id = me.org_id
			  AND j.status = 'in_progress'
			GROUP BY r.project_id
		), host_usage AS MATERIALIZED (
			-- Shared host-group budget for co-located runners (e.g. multiple
			-- LXC runners on one physical host). Zero budget disables gating.
			SELECT
				COALESCE(SUM(CASE
					WHEN j.resource_class = 'light' THEN 1
					WHEN j.est_cpu_milli > 0 THEN GREATEST(1, CEIL(j.est_cpu_milli / 1000.0))::int
					ELSE 4
				END), 0)::int AS used_cpus,
				COALESCE(SUM(CASE
					WHEN j.est_mem_bytes > 0 THEN j.est_mem_bytes
					WHEN j.resource_class = 'light' THEN 1073741824::bigint
					ELSE 2147483648::bigint
				END), 0)::bigint AS used_mem
			FROM jobs j
			JOIN runners hr ON hr.id = j.runner_id
			CROSS JOIN me
			WHERE me.host_group <> ''
			  AND hr.org_id = me.org_id
			  AND hr.host_group = me.host_group
			  AND j.status = 'in_progress'
		), unblocking AS MATERIALIZED (
			-- Precompute once per claim which (run_id, job_key) pairs have a
			-- waiting dependent instead of scanning jobs per candidate in
			-- ORDER BY on a deep queue.
			SELECT DISTINCT dep.run_id, need.job_key
			FROM jobs dep
			CROSS JOIN LATERAL unnest(dep.needs) AS need(job_key)
			JOIN workflow_runs wr ON wr.id = dep.run_id
			JOIN projects wp ON wp.id = wr.project_id
			CROSS JOIN me
			WHERE dep.status = 'waiting'
			  AND wp.org_id = me.org_id
		), cancelled AS (
			-- Job-level concurrency: keep queue depth at 1 per
			-- (project_id, concurrency_group) and cancel the older in-progress
			-- job when a newer queued job sets cancel-in-progress: true.
			-- Data-modifying CTEs share this statement's snapshot, so the
			-- candidate query excludes RETURNING ids explicitly.
			UPDATE jobs o SET
				status = 'cancelled',
				conclusion = 'cancelled',
				completed_at = now(),
				runner_id = NULL,
				lease_expires_at = NULL,
				error = CASE WHEN o.status = 'in_progress'
					THEN 'cancelled by newer job in concurrency group (cancel-in-progress)'
					ELSE 'superseded by newer queued job in concurrency group' END
			FROM workflow_runs o_runs
			CROSS JOIN me
			JOIN projects p ON p.id = o_runs.project_id AND p.org_id = me.org_id
			JOIN workflow_runs n_runs ON n_runs.project_id = o_runs.project_id
			JOIN jobs n ON n.run_id = n_runs.id
			WHERE EXISTS (SELECT 1 FROM jobs jg WHERE jg.status = 'queued' AND jg.concurrency_group <> '')
			  AND o_runs.id = o.run_id
			  AND o.concurrency_group <> ''
			  AND o.status IN ('queued', 'in_progress')
			  AND n.id <> o.id
			  AND n.concurrency_group = o.concurrency_group
			  AND n.status = 'queued'
			  AND (n.queued_at, n.id) > (o.queued_at, o.id)
			  AND (o.status = 'queued' OR n.cancel_in_progress)
			RETURNING o.id
		), cancelled_steps AS (
			UPDATE steps SET status = 'cancelled', conclusion = 'cancelled', completed_at = now()
			WHERE job_id IN (SELECT id FROM cancelled) AND status IN ('queued', 'running')
			RETURNING 1
		), cancelled_leases AS (
			UPDATE job_leases SET released_at = now()
			WHERE released_at IS NULL AND job_id IN (SELECT id FROM cancelled)
			RETURNING 1
		), cancelled_deploys AS (
			UPDATE deployments SET status = 'failure', completed_at = now()
			WHERE job_id IN (SELECT id FROM cancelled) AND status IN ('queued', 'in_progress')
			RETURNING 1
		), candidate AS (
			SELECT j.id
			FROM jobs j
			JOIN workflow_runs r ON r.id = j.run_id
			CROSS JOIN me
			-- Tenant boundary: a runner may only ever claim jobs whose
			-- project belongs to the runner's own org (#368). Without this
			-- join a foreign runner could claim — and receive secrets for —
			-- another tenant's jobs.
			JOIN projects p ON p.id = r.project_id AND p.org_id = me.org_id
			JOIN fleet me_f ON me_f.id = me.id
			LEFT JOIN proj_caps cap ON cap.project_id = r.project_id
			LEFT JOIN token_caps tcap ON tcap.token_id = r.dispatch_token_id
			LEFT JOIN proj_active pa ON pa.project_id = r.project_id
			CROSS JOIN host_usage hu
			WHERE j.status = 'queued'
			  AND (NOT $5::boolean OR j.resource_class = 'light')
			  AND (
				$5::boolean
				OR me.host_group = ''
				OR (
					(me.host_cpu_budget <= 0 OR hu.used_cpus = 0 OR hu.used_cpus + CASE
						WHEN j.resource_class = 'light' THEN 1
						WHEN j.est_cpu_milli > 0 THEN GREATEST(1, CEIL(j.est_cpu_milli / 1000.0))::int
						ELSE 4
					END <= me.host_cpu_budget)
					AND (me.host_mem_budget_bytes <= 0 OR hu.used_mem = 0 OR hu.used_mem + CASE
						WHEN j.est_mem_bytes > 0 THEN j.est_mem_bytes
						WHEN j.resource_class = 'light' THEN 1073741824::bigint
						ELSE 2147483648::bigint
					END <= me.host_mem_budget_bytes)
				)
			  )
			  AND NOT EXISTS (SELECT 1 FROM cancelled c WHERE c.id = j.id)
			  -- strategy.max-parallel: sibling matrix jobs share
			  -- (run_id, matrix_group); only max_parallel may be in progress.
			  AND (
				j.max_parallel <= 0
				OR (SELECT count(*) FROM jobs q
					WHERE q.run_id = j.run_id
					  AND q.matrix_group = j.matrix_group
					  AND q.status = 'in_progress'
					  AND NOT EXISTS (SELECT 1 FROM cancelled c WHERE c.id = q.id)
				   ) < j.max_parallel
			  )
			  -- jobs.<id>.concurrency: at most one in-progress job per
			  -- (project_id, concurrency_group).
			  AND (
				j.concurrency_group = ''
				OR NOT EXISTS (
					SELECT 1 FROM jobs q
					JOIN workflow_runs qr ON qr.id = q.run_id
					WHERE qr.project_id = r.project_id
					  AND q.concurrency_group = j.concurrency_group
					  AND q.status = 'in_progress'
					  AND q.id <> j.id
					  AND NOT EXISTS (SELECT 1 FROM cancelled c WHERE c.id = q.id)
				)
			  )
			  -- Requeue backoff (#373): a transient retry waits out its
			  -- jittered delay before re-entering the claim pool.
			  AND (j.not_before IS NULL OR j.not_before <= now())
			  -- A runner reporting engaged claim gates (disk, memory,
			  -- overload, updating, retire) must not take work — its own
			  -- heartbeat may not have landed yet when a queued job races it.
			  AND (SELECT claims_paused FROM me) = ''
			  -- Token concurrency quota: same shape as the project cap.
			  AND (tcap.max_jobs IS NULL OR tcap.running < tcap.max_jobs)
			  -- Project concurrency quota: a project holding its
			  -- max_concurrent_jobs in-progress limit claims no further
			  -- slots, so one repo's burst cannot starve the fleet.
			  AND (cap.max_jobs IS NULL OR cap.running < cap.max_jobs)
			  AND r.status = 'in_progress'
			  AND j.runs_on <@ me_f.eff_labels
			  -- Host-exec runners have no isolation: fork/pull_request trust
			  -- tiers (untrusted code) may never land on them. Same boundary
			  -- as secrets eligibility.
			  AND (me_f.executor <> 'host' OR r.trust_level NOT IN ('fork', 'pull_request'))
			  -- Docker-in-job work prefers runners advertising kern-docker
			  -- (host executors with a working daemon). It is a preference,
			  -- not a gate: untrusted runs can't use host executors anyway,
			  -- and with no capable runner online anyone may try — the job
			  -- fails on the missing daemon exactly as it would today.
			  AND (
				NOT j.needs_docker
				OR 'kern-docker' = ANY(me_f.labels)
				OR r.trust_level IN ('fork', 'pull_request')
				OR NOT EXISTS (
					SELECT 1 FROM fleet h
					WHERE h.claims_paused = ''
					  AND 'kern-docker' = ANY(h.labels)
					  AND j.runs_on <@ h.eff_labels
				)
			  )
			  -- Version quarantine (R5.1): a non-compliant or dev runner may
			  -- claim only when no compliant peer covers the job's labels.
			  -- If every eligible runner is non-compliant the job still runs
			  -- (fallback only when zero compliant peers exist).
			  AND (
				me_f.compliant
				OR NOT EXISTS (
					SELECT 1 FROM fleet o
					WHERE o.id <> me_f.id
					  AND o.compliant
					  AND o.claims_paused = ''
					  AND j.runs_on <@ o.eff_labels
					  AND (o.executor <> 'host' OR r.trust_level NOT IN ('fork', 'pull_request'))
				)
			  )
			  -- Retry anti-affinity (#332): a job whose last attempt ran on
			  -- this runner (disk_full requeues and friends are usually
			  -- host-local) prefers a fresh host. Only the LAST lease counts
			  -- — penalizing every prior runner would starve a two-runner
			  -- fleet once both have tried. The failed runner retakes it
			  -- when no eligible peer is online — same eligibility
			  -- predicate as the yield check below.
			  AND (
				(SELECT pl.runner_id FROM job_leases pl
				 WHERE pl.job_id = j.id
				 ORDER BY pl.created_at DESC LIMIT 1) IS DISTINCT FROM me.id
				OR NOT EXISTS (
					SELECT 1 FROM fleet o
					WHERE o.id <> me_f.id
					  AND o.claims_paused = ''
					  AND j.runs_on <@ o.eff_labels
					  AND (o.executor <> 'host' OR r.trust_level NOT IN ('fork', 'pull_request'))
					  AND (
						NOT j.needs_docker
						OR 'kern-docker' = ANY(o.labels)
						OR r.trust_level IN ('fork', 'pull_request')
						OR NOT EXISTS (
							SELECT 1 FROM fleet h
							WHERE h.claims_paused = ''
							  AND 'kern-docker' = ANY(h.labels)
							  AND j.runs_on <@ h.eff_labels
						)
					  )
				)
			  )
			  -- Least-loaded placement: yield to any eligible runner carrying
			  -- fewer in-progress jobs than this one, or — at equal job
			  -- count — to a peer whose host CPU is meaningfully cooler
			  -- (#310). Peers that cannot take this job must not suppress
			  -- the claim: paused runners, host executors on fork/pr
			  -- trust, and non-docker runners while a capable peer exists.
			  -- Fast-lane light claims bypass heavy-slot load suppression so
			  -- short checks keep flowing even while peers run long builds.
			  AND ($5::boolean OR NOT EXISTS (
				SELECT 1 FROM fleet o
				WHERE o.id <> me_f.id
				  AND o.claims_paused = ''
				  AND j.runs_on <@ o.eff_labels
				  AND (o.executor <> 'host' OR r.trust_level NOT IN ('fork', 'pull_request'))
				  AND (
					NOT j.needs_docker
					OR 'kern-docker' = ANY(o.labels)
					OR r.trust_level IN ('fork', 'pull_request')
					OR NOT EXISTS (
						SELECT 1 FROM fleet h
						WHERE h.claims_paused = ''
						  AND 'kern-docker' = ANY(h.labels)
						  AND j.runs_on <@ h.eff_labels
					)
				  )
				  AND o.load < o.concurrency
				  -- The last failed host yields to fresh peers above. It must
				  -- not also suppress them by winning a placement comparison.
				  AND o.id IS DISTINCT FROM (
					SELECT pl.runner_id FROM job_leases pl WHERE pl.job_id = j.id
					ORDER BY pl.created_at DESC LIMIT 1
				  )
				  -- Decide at the first meaningful difference. Independent ORs
				  -- let peers yield to one another on conflicting signals.
				  AND CASE
					WHEN j.mem_boost_factor > 1 AND r.trust_level NOT IN ('fork', 'pull_request')
						AND o.free_mem_bytes <> me_f.free_mem_bytes
						THEN o.free_mem_bytes > me_f.free_mem_bytes
					WHEN o.load * me_f.concurrency <> me_f.load * o.concurrency
						THEN o.load * me_f.concurrency < me_f.load * o.concurrency
					WHEN ABS(COALESCE(o.cpu_percent, 100) - COALESCE(me_f.cpu_percent, 100)) > $3
						THEN COALESCE(o.cpu_percent, 100) < COALESCE(me_f.cpu_percent, 100)
					WHEN ABS(o.mem_pct - me_f.mem_pct) > $3
						THEN o.mem_pct < me_f.mem_pct
					ELSE EXISTS (
						SELECT 1 FROM runner_project_affinity wa
						WHERE wa.runner_id = o.id
						  AND wa.project_id = r.project_id
						  AND wa.last_job_at > COALESCE((
							SELECT ma.last_job_at FROM runner_project_affinity ma
							WHERE ma.runner_id = me_f.id AND ma.project_id = r.project_id
						  ), '-infinity'::timestamptz)
					)
				  END
			  ))
			-- Starvation guard: past $4 seconds a job stops yielding to
			-- fair-share/DAG/longest-first/affinity ordering and claims FIFO.
			-- Among fresh jobs of equal priority:
			--   1) work-conserving per-project fair-share (fewest running jobs first)
			--   2) jobs unblocking waiting downstream dependents
			--   3) longest DAG critical path (or est_seconds)
			--   4) warm local cache affinity (last 24h)
			--   5) FIFO queued_at
			ORDER BY j.priority DESC,
				(j.queued_at < now() - make_interval(secs => $4)) DESC,
				CASE WHEN j.queued_at < now() - make_interval(secs => $4) THEN 0 ELSE COALESCE(pa.running, 0) END ASC,
				CASE WHEN j.queued_at < now() - make_interval(secs => $4) THEN false
				     ELSE EXISTS (
					SELECT 1 FROM unblocking u
					WHERE u.run_id = j.run_id
					  AND u.job_key = j.job_key
				     )
				END DESC,
				CASE WHEN j.queued_at < now() - make_interval(secs => $4) THEN 0 ELSE GREATEST(j.critical_path_seconds, j.est_seconds) END DESC,
				CASE WHEN j.queued_at < now() - make_interval(secs => $4) THEN 0
				     WHEN EXISTS (
					SELECT 1 FROM runner_project_affinity ma
					WHERE ma.runner_id = me.id
					  AND ma.project_id = r.project_id
					  AND ma.last_job_at > now() - interval '24 hours'
				     ) THEN 1 ELSE 0
				END DESC,
				j.queued_at
			-- Lock the job row (existing claim race guard); the transaction
			-- advisory lock taken before this statement serializes claims per
			-- org so max-parallel and concurrency-group counts never race.
			FOR UPDATE OF j SKIP LOCKED
			LIMIT 1
		), claimed AS (
			UPDATE jobs j SET
				status = 'in_progress',
				runner_id = $1,
				-- Stamp the runner's identity at claim time so historical
				-- jobs keep name/version after fleet churn (#413).
				runner_name = (SELECT name FROM runners WHERE id = $1),
				runner_version = (SELECT version FROM runners WHERE id = $1),
				started_at = now(),
				attempt = j.attempt + 1,
				not_before = NULL,
				lease_expires_at = now() + make_interval(secs => $2),
				error = ''
			WHERE j.id IN (SELECT id FROM candidate)
			RETURNING j.id
		)
		INSERT INTO job_leases (job_id, runner_id, expires_at)
		SELECT id, $1, now() + make_interval(secs => $2) FROM claimed
		RETURNING job_id`, runnerID, leaseSeconds, claimCPUMarginPct, claimStarveAfterSeconds, opts.LightOnly).Scan(&jobID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("claim job: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("commit claim: %w", err)
	}
	// A claimed deployment job is now actually deploying.
	if _, err := s.pool.Exec(ctx, `
		UPDATE deployments SET status = 'in_progress'
		WHERE job_id = $1 AND status = 'queued'`, jobID); err != nil {
		return nil, fmt.Errorf("claim deployment: %w", err)
	}

	var out ClaimedJob
	var runID, versionID uuid.UUID
	err = s.pool.QueryRow(ctx, `
		SELECT j.id, j.run_id, j.job_key, j.key, j.name, j.status, j.conclusion, j.needs, j.runs_on,
		       j.image, j.matrix, j.env, j.if_condition, j.timeout_seconds, j.continue_on_error,
		       j.fail_fast, j.priority, j.attempt, j.runner_id, j.queued_at, j.started_at, j.completed_at,
		       j.lease_expires_at, j.error, j.outputs, j.outputs_spec, j.environment, j.environment_url,
		       j.inputs, j.services, j.permissions, j.classification,
		       j.runner_name, j.runner_version, j.config_warnings,
		       j.max_parallel, j.matrix_group, j.concurrency_group, j.cancel_in_progress,
		       j.concurrency_group_expr, j.concurrency_cancel_expr, j.boundary, j.mem_boost_factor,
		       j.est_cpu_milli, j.est_mem_bytes, j.resource_class, j.critical_path_seconds,
		       r.id, r.project_id, r.workflow_id, r.workflow_version_id, r.run_number, r.event,
		       r.ref, r.sha, r.commit_message, r.actor, r.status, r.conclusion, r.trust_level,
		       r.source, r.concurrency_group, r.started_at, r.completed_at, r.created_at,
		       w.name, w.path, p.slug, p.name, p.org_id, r.traceparent,
		       CASE WHEN v.content_sha256 <> '' THEN vb.content ELSE v.content END
		FROM jobs j
		JOIN workflow_runs r ON r.id = j.run_id
		JOIN workflows w ON w.id = r.workflow_id
		JOIN projects p ON p.id = r.project_id
		JOIN workflow_versions v ON v.id = r.workflow_version_id
		LEFT JOIN workflow_version_bodies vb ON vb.content_sha256 = v.content_sha256 AND v.content_sha256 <> ''
		WHERE j.id = $1`, jobID).
		Scan(&out.Job.ID, &out.Job.RunID, &out.Job.JobKey, &out.Job.Key, &out.Job.Name, &out.Job.Status,
			&out.Job.Conclusion, &out.Job.Needs, &out.Job.RunsOn, &out.Job.Image, &out.Job.Matrix,
			&out.Job.Env, &out.Job.IfCondition, &out.Job.TimeoutSeconds, &out.Job.ContinueOnError,
			&out.Job.FailFast, &out.Job.Priority, &out.Job.Attempt, &out.Job.RunnerID, &out.Job.QueuedAt,
			&out.Job.StartedAt, &out.Job.CompletedAt, &out.Job.LeaseExpiresAt, &out.Job.Error,
			&out.Job.Outputs, &out.Job.OutputsSpec, &out.Job.Environment, &out.Job.EnvironmentURL,
			&out.Job.Inputs, &out.Job.Services, &out.Job.Permissions, &out.Job.Classification,
			&out.Job.RunnerName, &out.Job.RunnerVersion, &out.Job.ConfigWarnings,
			&out.Job.MaxParallel, &out.Job.MatrixGroup, &out.Job.ConcurrencyGroup,
			&out.Job.CancelInProgress, &out.Job.ConcurrencyGroupExpr, &out.Job.ConcurrencyCancelExpr,
			&out.Job.Boundary, &out.Job.MemBoostFactor,
			&out.Job.EstCPUMilli, &out.Job.EstMemBytes, &out.Job.ResourceClass, &out.Job.CriticalPathSeconds,
			&out.Run.ID, &out.Run.ProjectID, &runID, &versionID, &out.Run.RunNumber, &out.Run.Event,
			&out.Run.Ref, &out.Run.SHA, &out.Run.CommitMessage, &out.Run.Actor, &out.Run.Status,
			&out.Run.Conclusion, &out.Run.TrustLevel, &out.Run.Source, &out.Run.ConcurrencyGroup,
			&out.Run.StartedAt, &out.Run.CompletedAt, &out.Run.CreatedAt,
			&out.Run.WorkflowName, &out.Run.WorkflowPath, &out.Run.ProjectSlug, &out.Run.ProjectName,
			&out.Run.OrgID, &out.Traceparent, &out.WorkflowContent)
	if err != nil {
		return nil, fmt.Errorf("load claimed job: %w", err)
	}
	out.Run.WorkflowID = runID
	out.Run.WorkflowVersionID = versionID
	out.Attempt = out.Job.Attempt
	out.TimeoutSeconds = out.Job.TimeoutSeconds
	if out.Job.LeaseExpiresAt != nil {
		out.LeaseExpiresAt = *out.Job.LeaseExpiresAt
	}
	if err := json.Unmarshal(out.Run.Source, &out.Source); err != nil {
		out.Source = map[string]any{}
	}
	// Step specs are reconstructed from the persisted steps so the runner executes
	// exactly the steps the planner created.
	steps, err := s.StepsForJob(ctx, jobID)
	if err != nil {
		return nil, err
	}
	for i, st := range steps {
		out.Job.Steps = append(out.Job.Steps, st)
		out.StepSpecs = append(out.StepSpecs, StepSeed{Key: fmt.Sprintf("%d", i+1), Name: st.Name})
	}
	out.Project, _ = s.projectByID(ctx, out.Run.ProjectID)
	return &out, nil
}

func (s *Store) projectByID(ctx context.Context, id uuid.UUID) (Project, error) {
	return scanProject(s.pool.QueryRow(ctx, `SELECT `+projectColumns+` FROM projects WHERE id = $1`, id))
}

// JobForRunner loads a job row without steps and verifies runner lease and org
// ownership in a single round trip.
func (s *Store) JobForRunner(ctx context.Context, jobID, runnerID, orgID uuid.UUID) (Job, bool, error) {
	j, err := scanJob(s.pool.QueryRow(ctx, `
		SELECT j.id, j.run_id, j.job_key, j.key, j.name, j.status, j.conclusion, j.needs, j.runs_on,
		       j.image, j.matrix, j.env, j.if_condition, j.timeout_seconds, j.continue_on_error,
		       j.fail_fast, j.priority, j.attempt, j.runner_id, j.queued_at, j.started_at, j.completed_at,
		       j.lease_expires_at, j.error, j.outputs, j.outputs_spec, j.environment, j.environment_url,
		       j.inputs, j.services, j.permissions, j.metrics, j.classification,
		       j.runner_name, j.runner_version, j.config_warnings,
		       j.dynamic_matrix_expr, j.dynamic_matrix_spec,
		       j.max_parallel, j.matrix_group, j.concurrency_group, j.cancel_in_progress,
		       j.concurrency_group_expr, j.concurrency_cancel_expr, j.boundary, j.mem_boost_factor
		FROM jobs j
		JOIN workflow_runs r ON r.id = j.run_id
		JOIN projects p ON p.id = r.project_id
		WHERE j.id = $1 AND j.runner_id = $2 AND p.org_id = $3`, jobID, runnerID, orgID))
	if errors.Is(err, ErrNotFound) {
		return Job{}, false, nil
	}
	if err != nil {
		return Job{}, false, err
	}
	return j, true, nil
}

// RenewLease extends the job lease and records a runner heartbeat in one query.
func (s *Store) RenewLease(ctx context.Context, runnerID, jobID uuid.UUID, lease time.Duration) (bool, error) {
	var ok int
	err := s.pool.QueryRow(ctx, `
		WITH upd AS (
			UPDATE jobs SET lease_expires_at = now() + make_interval(secs => $3)
			WHERE id = $1 AND runner_id = $2 AND status = 'in_progress'
			RETURNING id, lease_expires_at
		), lease_upd AS (
			UPDATE job_leases SET expires_at = upd.lease_expires_at
			FROM upd
			WHERE job_leases.job_id = upd.id AND job_leases.released_at IS NULL
		), runner_upd AS (
			UPDATE runners SET last_heartbeat_at = now()
			FROM upd
			WHERE runners.id = $2
		)
		SELECT 1 FROM upd`, jobID, runnerID, int(lease.Seconds())).Scan(&ok)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

// Heartbeat records liveness and the latest utilization snapshot for a runner.
// Version and disk capacity refresh here too — a token-mode runner never
// re-registers, so register-time values would go stale forever; a stale
// version made the auto-update offer loop on the same binary.
func (s *Store) Heartbeat(ctx context.Context, runnerID uuid.UUID, m HostMetrics) error {
	// MissingTools is pointer-gated: a nil report (docker executor, or no
	// declared toolset) leaves the column untouched, while an empty slice
	// actively clears recorded drift.
	var missingTools any
	if m.MissingTools != nil {
		missingTools = *m.MissingTools
	}
	// A runner that finished a rolling update releases its pool lock and
	// resumes claiming as soon as its healthy heartbeat reports the target
	// version (R5.1).
	var clearedUpdate bool
	var orgID uuid.UUID
	var oldPaused, newPaused string
	err := s.pool.QueryRow(ctx, `
		WITH prev AS (
			SELECT id, org_id, claims_paused, version AS old_version,
			       update_state AS old_update_state, update_target_version,
			       drain_reason AS old_drain_reason
			FROM runners WHERE id = $1
		), incoming AS (
			SELECT prev.*,
			       COALESCE(NULLIF($5, ''), prev.old_version) AS new_version,
			       (prev.old_update_state <> ''
			        AND COALESCE(NULLIF($5, ''), prev.old_version) <> ''
			        AND regexp_replace(COALESCE(NULLIF($5, ''), prev.old_version), '^v', '')
			            = regexp_replace(prev.update_target_version, '^v', '')) AS matched
			FROM prev
		), updated AS (
			UPDATE runners r SET last_heartbeat_at = now(),
				version = incoming.new_version,
				draining = CASE WHEN incoming.matched THEN incoming.old_drain_reason = 'manual'
				                ELSE r.draining END,
				status = CASE WHEN incoming.matched THEN
				                  CASE WHEN incoming.old_drain_reason = 'manual' THEN 'draining' ELSE 'online' END
				              WHEN r.draining THEN 'draining' ELSE 'online' END,
				drain_reason = CASE WHEN incoming.matched THEN
				                        CASE WHEN incoming.old_drain_reason = 'manual' THEN 'manual' ELSE '' END
				                    ELSE r.drain_reason END,
				update_state = CASE WHEN incoming.matched THEN '' ELSE r.update_state END,
				update_target_version = CASE WHEN incoming.matched THEN '' ELSE r.update_target_version END,
				update_started_at = CASE WHEN incoming.matched THEN NULL ELSE r.update_started_at END,
				update_error = CASE WHEN incoming.matched THEN '' ELSE r.update_error END,
				cpu_percent = COALESCE($2, cpu_percent),
				memory_bytes = CASE WHEN $11::bigint > 0 THEN $11 ELSE memory_bytes END,
				mem_used_bytes = COALESCE($3, mem_used_bytes),
				disk_free_bytes = COALESCE($4, disk_free_bytes),
				metrics_at = CASE WHEN $2 IS NOT NULL OR $3 IS NOT NULL OR $4 IS NOT NULL
					THEN now() ELSE metrics_at END,
				disk_bytes = COALESCE($6, disk_bytes),
				claims_paused = $7,
				labels = COALESCE(NULLIF($8, '{}'::text[]), labels),
				missing_tools = COALESCE($9, missing_tools),
				concurrency = GREATEST(COALESCE($10, concurrency), 1),
				host_group = COALESCE($12, host_group),
				host_cpu_budget = CASE WHEN $13::int IS NULL THEN host_cpu_budget ELSE GREATEST($13, 0) END,
				host_mem_budget_bytes = CASE WHEN $14::bigint IS NULL THEN host_mem_budget_bytes ELSE GREATEST($14::bigint, 0::bigint) END,
				capabilities = COALESCE($15::jsonb, capabilities)
			FROM incoming
			WHERE r.id = incoming.id
			RETURNING r.id, r.org_id, r.claims_paused, incoming.old_update_state, r.update_state
		)
		SELECT u.org_id, incoming.claims_paused, u.claims_paused,
		       incoming.old_update_state <> '' AND u.update_state = ''
		FROM updated u
		JOIN incoming ON true`, runnerID, m.CPUPercent, m.MemUsedBytes, m.DiskFreeBytes,
		m.Version, m.DiskBytes, m.ClaimsPaused, m.Labels, missingTools, m.Concurrency, m.MemoryBytes,
		m.HostGroup, m.HostCPUBudget, m.HostMemBudgetBytes, nullableJSON(m.Capabilities)).
		Scan(&orgID, &oldPaused, &newPaused, &clearedUpdate)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	// Claims resumed after a gate (disk, memory, overload, retire) cleared,
	// or after a rolling self-update reached the target version.
	if (oldPaused != "" && newPaused == "") || clearedUpdate {
		notifyJobsReady(ctx, s.pool, orgID)
	}
	return nil
}

func (s *Store) StartStep(ctx context.Context, jobID uuid.UUID, number int) (Step, error) {
	var st Step
	err := s.pool.QueryRow(ctx, `
		UPDATE steps SET status = 'running', started_at = now()
		WHERE job_id = $1 AND number = $2
		RETURNING id, job_id, number, key, name, status, conclusion, exit_code, started_at,
		          completed_at, spec, log_ref, log_bytes, diagnosis, summary_ref`, jobID, number).
		Scan(&st.ID, &st.JobID, &st.Number, &st.Key, &st.Name, &st.Status, &st.Conclusion,
			&st.ExitCode, &st.StartedAt, &st.CompletedAt, &st.Spec, &st.LogRef, &st.LogBytes,
			&st.Diagnosis, &st.SummaryRef)
	st.HasSummary = st.SummaryRef != ""
	return st, err
}

func (s *Store) FinishStep(ctx context.Context, jobID uuid.UUID, number int, conclusion string, exitCode *int, diagnosis, annotations json.RawMessage) error {
	_, err := s.pool.Exec(ctx, `
		UPDATE steps SET status = CASE WHEN $3 = 'skipped' THEN 'skipped' ELSE 'completed' END,
			conclusion = $3, exit_code = $4, completed_at = now(), diagnosis = $5, annotations = $6
		WHERE job_id = $1 AND number = $2`, jobID, number, conclusion, exitCode, diagnosis, annotations)
	return err
}

// nullableJSON turns empty/invalid JSON into SQL NULL so COALESCE leaves the
// existing column untouched when older runners omit capabilities.
func nullableJSON(raw json.RawMessage) any {
	if len(raw) == 0 || !json.Valid(raw) {
		return nil
	}
	return []byte(raw)
}

// ExpireUnmatchedJobs fails queued jobs older than ttl that match zero online
// non-draining eligible runners (honoring both labels and host-executor trust
// boundaries). Returns affected run IDs so the orchestrator advances them.
func (s *Store) ExpireUnmatchedJobs(ctx context.Context, ttl time.Duration) ([]uuid.UUID, error) {
	if ttl <= 0 {
		return nil, nil
	}
	secs := int64(ttl.Seconds())
	if secs < 1 {
		secs = 1
	}
	rows, err := s.pool.Query(ctx, `
		WITH expired AS (
			UPDATE jobs j SET
				status = 'completed',
				conclusion = 'failure',
				completed_at = now(),
				classification = 'unmatched_runner',
				error = CASE
					WHEN EXISTS (
						SELECT 1 FROM runners rn
						WHERE rn.org_id = p.org_id
						  AND rn.status = 'online' AND NOT rn.draining
						  AND j.runs_on <@ (rn.labels || ARRAY['self-hosted', 'kern', rn.name])
						  AND rn.executor = 'host'
						  AND r.trust_level IN ('fork', 'pull_request')
					) THEN 'expired unmatched after ' || $1::bigint || 's: matching runners use host executor which cannot run untrusted pull_request/fork jobs'
					ELSE 'expired unmatched after ' || $1::bigint || 's: no online eligible runner matches runs-on labels'
				END
			FROM workflow_runs r
			JOIN projects p ON p.id = r.project_id
			WHERE j.run_id = r.id
			  AND j.status = 'queued'
			  AND r.status IN ('queued', 'in_progress')
			  AND j.queued_at < now() - make_interval(secs => $1)
			  AND NOT EXISTS (
				SELECT 1 FROM runners rn
				WHERE rn.org_id = p.org_id
				  AND rn.status = 'online' AND NOT rn.draining
				  AND j.runs_on <@ (rn.labels || ARRAY['self-hosted', 'kern', rn.name])
				  AND (rn.executor <> 'host' OR r.trust_level NOT IN ('fork', 'pull_request'))
			  )
			RETURNING j.run_id
		)
		SELECT DISTINCT run_id FROM expired`, secs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []uuid.UUID
	for rows.Next() {
		var id uuid.UUID
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// SetStepSummary records the blob reference of a step's markdown summary.
func (s *Store) SetStepSummary(ctx context.Context, jobID uuid.UUID, number int, ref string) error {
	_, err := s.pool.Exec(ctx, `
		UPDATE steps SET summary_ref = $3
		WHERE job_id = $1 AND number = $2`, jobID, number, ref)
	return err
}

// AppendStepLog records a log chunk size and reference. Chunks themselves live in blob storage.
// A pg_notify wakes live log followers so they do not have to poll (#374).
func (s *Store) AppendStepLog(ctx context.Context, jobID uuid.UUID, number int, ref string, size int) error {
	_, err := s.pool.Exec(ctx, `
		WITH upd AS (
			UPDATE steps SET log_ref = $3, log_bytes = log_bytes + $4
			WHERE job_id = $1 AND number = $2
			RETURNING 1
		)
		SELECT pg_notify('kern_step_log', $5) FROM upd`,
		jobID, number, ref, size, fmt.Sprintf("%s:%d", jobID, number))
	return err
}

func (s *Store) StepLogRef(ctx context.Context, jobID uuid.UUID, number int) (string, int64, error) {
	var ref string
	var size int64
	err := s.pool.QueryRow(ctx, `
		SELECT log_ref, log_bytes FROM steps WHERE job_id = $1 AND number = $2`, jobID, number).Scan(&ref, &size)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", 0, ErrNotFound
	}
	return ref, size, err
}

// FinishJob records the terminal state of a job and releases its lease.
// classification is the rolled-up failure class (” for non-failures).
func (s *Store) FinishJob(ctx context.Context, runnerID, jobID uuid.UUID, conclusion, errMsg string, outputs map[string]string, metrics json.RawMessage, classification string) (bool, error) {
	outputsJSON, err := json.Marshal(outputs)
	if err != nil {
		return false, err
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)

	var orgID, projectID uuid.UUID
	err = tx.QueryRow(ctx, `
		WITH done AS (
			UPDATE jobs SET
				status = 'completed',
				conclusion = $3,
				completed_at = now(),
				lease_expires_at = NULL,
				error = $4,
				outputs = $5,
				metrics = COALESCE($6, metrics),
				classification = $7
			WHERE id = $1 AND runner_id = $2 AND status = 'in_progress'
			RETURNING id, run_id
		)
		SELECT done.id, p.org_id, p.id
		FROM done
		JOIN workflow_runs r ON r.id = done.run_id
		JOIN projects p ON p.id = r.project_id`,
		jobID, runnerID, conclusion, errMsg, outputsJSON, metrics, classification).Scan(&jobID, &orgID, &projectID)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if _, err := tx.Exec(ctx, `
		UPDATE job_leases SET released_at = now() WHERE job_id = $1 AND released_at IS NULL`, jobID); err != nil {
		return false, err
	}
	// Remember which project this runner just warmed so ClaimJob's
	// cache-aware tiebreak prefers it for the project's next job.
	if _, err := tx.Exec(ctx, `
		INSERT INTO runner_project_affinity (runner_id, project_id, last_job_at)
		VALUES ($1, $2, now())
		ON CONFLICT (runner_id, project_id)
		DO UPDATE SET last_job_at = EXCLUDED.last_job_at`, runnerID, projectID); err != nil {
		return false, err
	}
	depStatus := "failure"
	if conclusion == "success" || conclusion == "skipped" {
		depStatus = "success"
	}
	if _, err := tx.Exec(ctx, `
		UPDATE deployments SET status = $2, completed_at = now()
		WHERE job_id = $1 AND status IN ('queued', 'in_progress')`, jobID, depStatus); err != nil {
		return false, err
	}
	// A finished job frees a runner slot and may free a project/token cap.
	notifyJobsReady(ctx, tx, orgID)
	if err := tx.Commit(ctx); err != nil {
		return false, err
	}
	return true, nil
}

// JobFailureKinds returns the distinct diagnosis kinds of the job's failed
// steps, ordered by the step that produced each kind — kinds[0] is the first
// failed step's class, used both for transient-retry decisions and for the
// job's rolled-up classification. Empty when no step has a recorded failure
// diagnosis (e.g. prepare-phase failures, #209).
func (s *Store) JobFailureKinds(ctx context.Context, jobID uuid.UUID) ([]string, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT diagnosis->>'kind' FROM steps
		WHERE job_id = $1 AND status = 'completed' AND conclusion = 'failure'
		  AND diagnosis IS NOT NULL
		GROUP BY 1 ORDER BY min(number)`, jobID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var kinds []string
	for rows.Next() {
		var k string
		if err := rows.Scan(&k); err != nil {
			return nil, err
		}
		kinds = append(kinds, k)
	}
	return kinds, rows.Err()
}

// RequeueJob puts an in-progress job back on the queue for another claim.
// The caller decides eligibility (transient diagnosis, attempt budget);
// attempt increments on the next claim, matching the lease-reaper.
func (s *Store) RequeueJob(ctx context.Context, runnerID, jobID uuid.UUID, reason string) (bool, error) {
	return s.requeueJob(ctx, runnerID, jobID, reason, 1)
}

// RequeueJobWithMemBoost is RequeueJob for an automatic oom retry: the
// bounded memory multiplier is recorded on jobs.mem_boost_factor. Untrusted
// fork/pull_request runs and out-of-range factors are ignored.
func (s *Store) RequeueJobWithMemBoost(ctx context.Context, runnerID, jobID uuid.UUID, reason string, memBoost float64) (bool, error) {
	return s.requeueJob(ctx, runnerID, jobID, reason, ClampMemBoostFactor(memBoost))
}

func (s *Store) requeueJob(ctx context.Context, runnerID, jobID uuid.UUID, reason string, memBoost float64) (bool, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)
	// Jittered exponential backoff on the attempt count: 5s*2^attempt capped
	// at 2m, scaled by 0.75-1.25 random — transient flaps stop hot-looping
	// into the same failure instead of pinning a claim slot each retry (#373).
	var orgID uuid.UUID
	var claimable bool
	err = tx.QueryRow(ctx, `
		WITH requeued AS (
			UPDATE jobs SET status = 'queued', queued_at = now(), runner_id = NULL,
				lease_expires_at = NULL, started_at = NULL, completed_at = NULL,
				conclusion = '', error = $3,
				mem_boost_factor = CASE
					WHEN $4::float8 > 1
					  AND (SELECT wr.trust_level FROM workflow_runs wr WHERE wr.id = jobs.run_id)
					      NOT IN ('fork', 'pull_request')
					THEN GREATEST(mem_boost_factor, LEAST($4::float8, 2))
					ELSE mem_boost_factor END,
				not_before = now() + (interval '1 second' *
					LEAST(5 * pow(2, attempt), 120) * (0.75 + random() * 0.5))
			WHERE id = $1 AND runner_id = $2 AND status = 'in_progress'
			RETURNING id, run_id, not_before
		)
		SELECT p.org_id, (requeued.not_before IS NULL OR requeued.not_before <= now())
		FROM requeued
		JOIN workflow_runs r ON r.id = requeued.run_id
		JOIN projects p ON p.id = r.project_id`,
		jobID, runnerID, reason, memBoost).Scan(&orgID, &claimable)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if _, err := tx.Exec(ctx, `
		UPDATE job_leases SET released_at = now() WHERE job_id = $1 AND released_at IS NULL`, jobID); err != nil {
		return false, err
	}
	if _, err := tx.Exec(ctx, `
		UPDATE steps SET status = 'queued', conclusion = '', started_at = NULL,
			completed_at = NULL, exit_code = NULL, log_ref = '', log_bytes = 0,
			diagnosis = NULL, annotations = '[]'::jsonb, summary_ref = ''
		WHERE job_id = $1`, jobID); err != nil {
		return false, err
	}
	// A requeued job returns its deployment to queued, matching lease reaping.
	if _, err := tx.Exec(ctx, `
		UPDATE deployments SET status = 'queued', completed_at = NULL
		WHERE job_id = $1 AND status IN ('queued', 'in_progress')`, jobID); err != nil {
		return false, err
	}
	// Future backoff retries are woken by Orchestrator.Tick when due.
	if claimable {
		notifyJobsReady(ctx, tx, orgID)
	}
	return true, tx.Commit(ctx)
}

// ReapExpiredLeases requeues jobs whose runner stopped reporting. Returns affected run IDs.
func (s *Store) ReapExpiredLeases(ctx context.Context, maxAttempts int) ([]uuid.UUID, error) {
	rows, err := s.pool.Query(ctx, `
		WITH expired AS (
			SELECT j.id, j.attempt, j.run_id
			FROM jobs j
			WHERE j.status = 'in_progress' AND j.lease_expires_at < now()
			FOR UPDATE SKIP LOCKED
		), updated AS (
			UPDATE jobs j SET
				status = CASE WHEN e.attempt >= $1 THEN 'completed' ELSE 'queued' END,
				conclusion = CASE WHEN e.attempt >= $1 THEN 'failure' ELSE '' END,
				classification = CASE WHEN e.attempt >= $1 THEN 'infra' ELSE '' END,
				error = CASE WHEN e.attempt >= $1
					THEN 'lease expired: runner stopped reporting'
					ELSE 'lease expired: requeued' END,
				runner_id = NULL,
				lease_expires_at = NULL,
				started_at = CASE WHEN e.attempt >= $1 THEN j.started_at ELSE NULL END,
				completed_at = CASE WHEN e.attempt >= $1 THEN now() ELSE NULL END
			FROM expired e
			WHERE j.id = e.id
			RETURNING j.id, j.run_id, j.status
		)
		SELECT updated.id, updated.run_id, updated.status, p.org_id
		FROM updated
		JOIN workflow_runs r ON r.id = updated.run_id
		JOIN projects p ON p.id = r.project_id`, maxAttempts)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	runSet := map[uuid.UUID]struct{}{}
	readyOrgs := map[uuid.UUID]struct{}{}
	var jobIDs []uuid.UUID
	for rows.Next() {
		var jobID, runID, orgID uuid.UUID
		var status string
		if err := rows.Scan(&jobID, &runID, &status, &orgID); err != nil {
			return nil, err
		}
		jobIDs = append(jobIDs, jobID)
		runSet[runID] = struct{}{}
		if status == "queued" {
			readyOrgs[orgID] = struct{}{}
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for _, jobID := range jobIDs {
		_, _ = s.pool.Exec(ctx, `
			UPDATE job_leases SET released_at = now() WHERE job_id = $1 AND released_at IS NULL`, jobID)
		// Reset all steps cleanly for requeued jobs (clearing attempt-1 logs
		// and diagnoses); jobs that exhausted maxAttempts keep their terminal step data.
		_, _ = s.pool.Exec(ctx, `
			UPDATE steps s SET status = 'queued', conclusion = '', started_at = NULL,
				completed_at = NULL, exit_code = NULL, log_ref = '', log_bytes = 0,
				diagnosis = NULL, annotations = '[]'::jsonb, summary_ref = ''
			FROM jobs j
			WHERE s.job_id = $1 AND j.id = s.job_id AND j.status = 'queued'`, jobID)
		_, _ = s.pool.Exec(ctx, `
			UPDATE steps s SET status = 'cancelled', conclusion = 'cancelled', completed_at = now()
			FROM jobs j
			WHERE s.job_id = $1 AND j.id = s.job_id AND j.status = 'completed'
			  AND s.status IN ('queued', 'running')`, jobID)
		// Requeued jobs return their deployment to queued; jobs that exhausted
		// attempts fail it.
		_, _ = s.pool.Exec(ctx, `
			UPDATE deployments d SET
				status = CASE WHEN j.status = 'completed' THEN 'failure' ELSE 'queued' END,
				completed_at = CASE WHEN j.status = 'completed' THEN now() ELSE NULL END
			FROM jobs j
			WHERE j.id = $1 AND d.job_id = j.id AND d.status IN ('queued', 'in_progress')`, jobID)
	}
	out := make([]uuid.UUID, 0, len(runSet))
	for id := range runSet {
		out = append(out, id)
	}
	for orgID := range readyOrgs {
		notifyJobsReady(ctx, s.pool, orgID)
	}
	return out, nil
}

// TimeoutOverdueJobs fails in-progress jobs that exceeded their
// timeout_seconds ceiling. This is a belt-and-braces watchdog: the runner
// enforces the same timeout via context, so this only fires when a runner
// keeps renewing the lease without enforcing it.
func (s *Store) TimeoutOverdueJobs(ctx context.Context) (int64, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)
	rows, err := tx.Query(ctx, `
		UPDATE jobs SET status = 'completed', conclusion = 'failure',
			classification = 'timeout',
			error = 'job exceeded timeout-minutes', completed_at = now(),
			runner_id = NULL, lease_expires_at = NULL
		WHERE status = 'in_progress'
		  AND started_at IS NOT NULL
		  AND started_at + make_interval(secs => timeout_seconds) < now()
		RETURNING id`)
	if err != nil {
		return 0, err
	}
	var ids []uuid.UUID
	for rows.Next() {
		var id uuid.UUID
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return 0, err
		}
		ids = append(ids, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	if len(ids) > 0 {
		if _, err := tx.Exec(ctx, `
			UPDATE job_leases SET released_at = now()
			WHERE released_at IS NULL AND job_id = ANY($1)`, ids); err != nil {
			return 0, err
		}
		if _, err := tx.Exec(ctx, `
			UPDATE steps SET status = 'cancelled', conclusion = 'cancelled', completed_at = now()
			WHERE job_id = ANY($1) AND status IN ('queued', 'running')`, ids); err != nil {
			return 0, err
		}
		if _, err := tx.Exec(ctx, `
			UPDATE deployments SET status = 'failure', completed_at = now()
			WHERE job_id = ANY($1) AND status IN ('queued', 'in_progress')`, ids); err != nil {
			return 0, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, err
	}
	return int64(len(ids)), nil
}

// PruneStepBlobs clears log and summary references on steps of runs completed
// before the cutoff, returning the blob keys the caller should delete.
func (s *Store) PruneStepBlobs(ctx context.Context, olderThan time.Duration) ([]string, error) {
	secs := int(olderThan.Seconds())
	var refs []string
	for _, q := range []struct{ col, set string }{
		{"log_ref", "log_ref = '', log_bytes = 0"},
		{"summary_ref", "summary_ref = ''"},
	} {
		rows, err := s.pool.Query(ctx, fmt.Sprintf(`
			UPDATE steps s SET %s
			FROM jobs j JOIN workflow_runs r ON r.id = j.run_id
			WHERE s.job_id = j.id AND s.%s <> ''
			  AND r.completed_at IS NOT NULL
			  AND r.completed_at < now() - make_interval(secs => $1)
			RETURNING s.%s`, q.set, q.col, q.col), secs)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var ref string
			if err := rows.Scan(&ref); err != nil {
				rows.Close()
				return nil, err
			}
			refs = append(refs, ref)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}
	return refs, nil
}

// OfflineRunner is a runner that just flipped offline in a sweep — enough
// identity to alert on the transition.
type OfflineRunner struct {
	ID    uuid.UUID `json:"id"`
	OrgID uuid.UUID `json:"org_id"`
	Name  string    `json:"name"`
}

// MarkStaleRunnersOffline flips runners that missed heartbeats and returns
// which ones transitioned, so the caller can alert on the edge rather than
// the state. Ephemeral runners that stay offline past the grace window are
// deleted outright — their credentials are already dead and the row is
// only fleet clutter.
func (s *Store) MarkStaleRunnersOffline(ctx context.Context, timeout time.Duration) ([]OfflineRunner, error) {
	rows, err := s.pool.Query(ctx, `
		UPDATE runners SET status = 'offline'
		WHERE status IN ('online', 'draining')
		  AND (last_heartbeat_at IS NULL OR last_heartbeat_at < now() - make_interval(secs => $1))
		RETURNING id, org_id, name`,
		int(timeout.Seconds()))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []OfflineRunner
	for rows.Next() {
		var r OfflineRunner
		if err := rows.Scan(&r.ID, &r.OrgID, &r.Name); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	_, _ = s.pool.Exec(ctx, `
		DELETE FROM runners
		WHERE ephemeral AND status = 'offline'
		  AND (last_heartbeat_at IS NULL OR last_heartbeat_at < now() - interval '24 hours')`)
	return out, nil
}

// CancelOrphanedJobs cancels queued/waiting jobs whose run already reached a
// terminal state. ClaimJob requires an in_progress run, so these rows can
// never be claimed — left alone they inflate the queue count forever.
func (s *Store) CancelOrphanedJobs(ctx context.Context) (int64, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)
	rows, err := tx.Query(ctx, `
		UPDATE jobs j SET status = 'cancelled', conclusion = 'cancelled',
			completed_at = now(), error = 'run already finished'
		FROM workflow_runs r
		WHERE j.run_id = r.id
		  AND j.status IN ('queued', 'waiting', 'waiting_approval')
		  AND r.status IN ('completed', 'cancelled')
		RETURNING j.id`)
	if err != nil {
		return 0, err
	}
	var jobIDs []uuid.UUID
	for rows.Next() {
		var id uuid.UUID
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return 0, err
		}
		jobIDs = append(jobIDs, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	for _, id := range jobIDs {
		if _, err := tx.Exec(ctx, `
			UPDATE steps SET status = 'cancelled', conclusion = 'cancelled', completed_at = now()
			WHERE job_id = $1 AND status <> 'completed'`, id); err != nil {
			return 0, err
		}
		if _, err := tx.Exec(ctx, `
			UPDATE deployments SET status = 'failure', completed_at = now()
			WHERE job_id = $1 AND status IN ('queued', 'in_progress')`, id); err != nil {
			return 0, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, err
	}
	return int64(len(jobIDs)), nil
}

func (s *Store) SetJobQueued(ctx context.Context, jobID uuid.UUID) error {
	_, err := s.pool.Exec(ctx, `
		WITH updated AS (
			UPDATE jobs j SET status = 'queued', queued_at = now()
			WHERE j.id = $1 AND j.status = 'waiting'
			RETURNING j.run_id
		)
		SELECT pg_notify($2, p.org_id::text)
		FROM updated
		JOIN workflow_runs r ON r.id = updated.run_id
		JOIN projects p ON p.id = r.project_id`, jobID, JobsReadyChannel)
	return err
}

// SetJobQueuedWithConcurrency queues a waiting job with its resolved
// job-level concurrency group and cancel-in-progress flag.
func (s *Store) SetJobQueuedWithConcurrency(ctx context.Context, jobID uuid.UUID, group string, cancel bool) error {
	_, err := s.pool.Exec(ctx, `
		WITH updated AS (
			UPDATE jobs j SET status = 'queued', queued_at = now(),
				concurrency_group = $3, cancel_in_progress = $4
			WHERE j.id = $1 AND j.status = 'waiting'
			RETURNING j.run_id
		)
		SELECT pg_notify($2, p.org_id::text)
		FROM updated
		JOIN workflow_runs r ON r.id = updated.run_id
		JOIN projects p ON p.id = r.project_id`, jobID, JobsReadyChannel, group, cancel)
	return err
}

// SetJobConfigWarnings records claim-time findings (secrets.*/vars.*
// references that resolved to nothing) so `kern diagnose` can surface them
// on historical runs (#413).
func (s *Store) SetJobConfigWarnings(ctx context.Context, jobID uuid.UUID, warnings []string) error {
	_, err := s.pool.Exec(ctx, `UPDATE jobs SET config_warnings = $2 WHERE id = $1`, jobID, warnings)
	return err
}

func (s *Store) SetJobSkipped(ctx context.Context, jobID uuid.UUID, reason string) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `
		UPDATE jobs SET status = 'skipped', conclusion = 'skipped', completed_at = now(),
			error = $2
		WHERE id = $1 AND status = 'waiting'`, jobID, reason); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `
		UPDATE steps SET status = 'skipped', conclusion = 'skipped', completed_at = now()
		WHERE job_id = $1 AND status = 'queued'`, jobID); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// SetJobFailed marks a waiting job failed before it could queue (for example a
// dynamic matrix expression that cannot be evaluated) and cancels its pending
// steps so the diagnostic surfaces on the job row.
func (s *Store) SetJobFailed(ctx context.Context, jobID uuid.UUID, reason string) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	tag, err := tx.Exec(ctx, `
		UPDATE jobs SET status = 'completed', conclusion = 'failure', completed_at = now(),
			error = $2
		WHERE id = $1 AND status = 'waiting'`, jobID, reason)
	if err != nil {
		return err
	}
	if tag.RowsAffected() > 0 {
		if _, err := tx.Exec(ctx, `
			UPDATE steps SET status = 'cancelled', conclusion = 'cancelled', completed_at = now()
			WHERE job_id = $1 AND status IN ('queued', 'running')`, jobID); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

// SetJobCancelled marks a waiting job cancelled before it could queue (for
// example a reusable-workflow boundary whose called jobs were cancelled).
func (s *Store) SetJobCancelled(ctx context.Context, jobID uuid.UUID, reason string) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	tag, err := tx.Exec(ctx, `
		UPDATE jobs SET status = 'cancelled', conclusion = 'cancelled', completed_at = now(),
			error = $2
		WHERE id = $1 AND status = 'waiting'`, jobID, reason)
	if err != nil {
		return err
	}
	if tag.RowsAffected() > 0 {
		if _, err := tx.Exec(ctx, `
			UPDATE steps SET status = 'cancelled', conclusion = 'cancelled', completed_at = now()
			WHERE job_id = $1 AND status IN ('queued', 'running')`, jobID); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

// ReplaceDynamicMatrixJob atomically removes a waiting dynamic-matrix
// placeholder and inserts its expanded child jobs (status waiting, queued by
// the same AdvanceRun fixpoint) sharing the placeholder's logical job_key.
// Returns false when the placeholder is gone or no longer waiting so callers
// stay idempotent.
func (s *Store) ReplaceDynamicMatrixJob(ctx context.Context, placeholderID uuid.UUID, children []JobSeed) (bool, error) {
	if len(children) == 0 {
		return false, fmt.Errorf("dynamic matrix expanded to zero jobs")
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)
	var runID uuid.UUID
	var status string
	err = tx.QueryRow(ctx, `
		SELECT run_id, status FROM jobs WHERE id = $1 FOR UPDATE`, placeholderID).
		Scan(&runID, &status)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if status != "waiting" {
		return false, nil
	}
	if _, err := tx.Exec(ctx, `DELETE FROM jobs WHERE id = $1`, placeholderID); err != nil {
		return false, err
	}
	for _, child := range children {
		if _, err := insertJobSeedTx(ctx, tx, runID, child, 0, nil); err != nil {
			return false, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return false, err
	}
	return true, nil
}

// DueRetryOrgs returns orgs with a backed-off queued job whose not_before has
// elapsed after since. Tick calls it to wake claim long-polls for retries that
// become claimable without a write-path notification.
func (s *Store) DueRetryOrgs(ctx context.Context, since time.Time) ([]uuid.UUID, error) {
	var sinceArg any
	if !since.IsZero() {
		sinceArg = since
	}
	rows, err := s.pool.Query(ctx, `
		SELECT DISTINCT p.org_id
		FROM jobs j
		JOIN workflow_runs r ON r.id = j.run_id
		JOIN projects p ON p.id = r.project_id
		WHERE j.status = 'queued'
		  AND j.not_before IS NOT NULL
		  AND j.not_before <= now()
		  AND ($1::timestamptz IS NULL OR j.not_before > $1)`, sinceArg)
	if err != nil {
		return nil, fmt.Errorf("due queued job orgs: %w", err)
	}
	defer rows.Close()
	var out []uuid.UUID
	for rows.Next() {
		var orgID uuid.UUID
		if err := rows.Scan(&orgID); err != nil {
			return nil, err
		}
		out = append(out, orgID)
	}
	return out, rows.Err()
}

// UnmatchedJob is a queued job that no online runner can ever claim.
type UnmatchedJob struct {
	JobID  uuid.UUID `json:"job_id"`
	RunID  uuid.UUID `json:"run_id"`
	RunsOn []string  `json:"runs_on"`
	// PausedMatches counts runners matching the job's labels and trust tier
	// whose claim gate is engaged — the job waits on pressure, not absence.
	PausedMatches int `json:"paused_matches"`
}

// UnmatchedQueuedJobs lists queued jobs that would starve silently: the
// label subset check from ClaimJob finds no online, non-draining runner in
// the job's org whose labels cover runs_on (plus the implicit
// self-hosted/kern pair) and whose claim gates are open, or the only
// matches are host executors the run's trust tier forbids. Capacity is
// deliberately not part of the predicate — a job matching a busy runner is
// queueing, not starvation. PausedMatches counts runners that DO match on
// labels but sit behind an engaged claim gate, so callers can phrase the
// reason honestly ("paused" vs "no runner").
func (s *Store) UnmatchedQueuedJobs(ctx context.Context, orgID uuid.UUID) ([]UnmatchedJob, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT j.id, j.run_id, j.runs_on,
			(SELECT count(*) FROM runners rn
			 WHERE rn.org_id = p.org_id
			   AND rn.status = 'online'
			   AND NOT rn.draining
			   AND j.runs_on <@ (rn.labels || ARRAY['self-hosted', 'kern', rn.name])
			   AND (rn.executor <> 'host' OR r.trust_level NOT IN ('fork', 'pull_request'))
			   AND rn.claims_paused <> '') AS paused_matches
		FROM jobs j
		JOIN workflow_runs r ON r.id = j.run_id
		JOIN projects p ON p.id = r.project_id
		WHERE p.org_id = $1
		  AND j.status = 'queued'
		  AND r.status IN ('queued', 'in_progress')
		  AND NOT EXISTS (
			SELECT 1 FROM runners rn
			WHERE rn.org_id = p.org_id
			  AND rn.status = 'online'
			  AND NOT rn.draining
			  AND j.runs_on <@ (rn.labels || ARRAY['self-hosted', 'kern', rn.name])
			  AND (rn.executor <> 'host' OR r.trust_level NOT IN ('fork', 'pull_request'))
			  AND rn.claims_paused = ''
		  )
		ORDER BY j.queued_at`, orgID)
	if err != nil {
		return nil, fmt.Errorf("unmatched queued jobs: %w", err)
	}
	defer rows.Close()
	var out []UnmatchedJob
	for rows.Next() {
		var u UnmatchedJob
		if err := rows.Scan(&u.JobID, &u.RunID, &u.RunsOn, &u.PausedMatches); err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

// ConcurrencyCappedJobs lists queued jobs whose project holds its
// max_concurrent_jobs in-progress limit — they wait on their own
// project's quota, not on runner availability or labels.
func (s *Store) ConcurrencyCappedJobs(ctx context.Context, orgID uuid.UUID) ([]uuid.UUID, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT j.id FROM jobs j
		JOIN workflow_runs r ON r.id = j.run_id
		JOIN projects p ON p.id = r.project_id
		WHERE p.org_id = $1
		  AND j.status = 'queued'
		  AND r.status IN ('queued', 'in_progress')
		  AND p.settings->>'max_concurrent_jobs' ~ '^[1-9]\d*$'
		  AND (SELECT count(*) FROM jobs q
		       JOIN workflow_runs qr ON qr.id = q.run_id
		       WHERE qr.project_id = p.id AND q.status = 'in_progress')
		      >= (p.settings->>'max_concurrent_jobs')::int`, orgID)
	if err != nil {
		return nil, fmt.Errorf("concurrency capped jobs: %w", err)
	}
	defer rows.Close()
	var out []uuid.UUID
	for rows.Next() {
		var id uuid.UUID
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// JobRunID resolves the run for a job (used by log streaming and cancellation checks).
func (s *Store) JobRunID(ctx context.Context, jobID uuid.UUID) (uuid.UUID, string, error) {
	var runID uuid.UUID
	var status string
	err := s.pool.QueryRow(ctx, `SELECT run_id, status FROM jobs WHERE id = $1`, jobID).Scan(&runID, &status)
	if errors.Is(err, pgx.ErrNoRows) {
		return uuid.Nil, "", ErrNotFound
	}
	return runID, status, err
}

// JobSecretsMap returns the job's reusable-caller secrets spec: nil means
// deliver the full eligible set (normal jobs, 'secrets: inherit', and rows
// predating the column), an empty non-nil map means none, otherwise
// called-name -> caller expression resolved by the API at fetch time.
func (s *Store) JobSecretsMap(ctx context.Context, jobID uuid.UUID) (map[string]string, error) {
	var raw []byte
	err := s.pool.QueryRow(ctx, `SELECT secrets_map FROM jobs WHERE id = $1`, jobID).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("job secrets map: %w", err)
	}
	if len(raw) == 0 {
		return nil, nil
	}
	var m map[string]string
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, fmt.Errorf("job secrets map: %w", err)
	}
	// jsonb 'null' unmarshals to a nil map — same "all secrets" verdict as a
	// missing column; '{}' yields an empty non-nil map = none.
	return m, nil
}

// RunStatus is a lightweight status read.
func (s *Store) RunStatus(ctx context.Context, runID uuid.UUID) (string, string, error) {
	var status, conclusion string
	err := s.pool.QueryRow(ctx, `SELECT status, conclusion FROM workflow_runs WHERE id = $1`, runID).Scan(&status, &conclusion)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", "", ErrNotFound
	}
	return status, conclusion, err
}

// LogSearchStep is one step whose log blob is a search candidate — enough
// context to render a hit without a second round trip.
type LogSearchStep struct {
	StepID    uuid.UUID
	Number    int
	Name      string
	LogRef    string
	JobKey    string
	JobName   string
	RunID     uuid.UUID
	RunNumber int
	Workflow  string
	Project   string
}

// SearchLogSteps lists steps that hold a log blob, newest runs first — the
// candidate set for the log-search endpoint. project and run scope the
// scan; limit caps candidates so a full retention corpus cannot pin the
// search loop (#135).
func (s *Store) SearchLogSteps(ctx context.Context, orgID uuid.UUID, project string, runID uuid.UUID, limit int) ([]LogSearchStep, error) {
	q := `SELECT s.id, s.number, s.name, s.log_ref, j.key, j.name,
		       r.id, r.run_number, w.name, p.slug
		FROM steps s
		JOIN jobs j ON j.id = s.job_id
		JOIN workflow_runs r ON r.id = j.run_id
		JOIN workflows w ON w.id = r.workflow_id
		JOIN projects p ON p.id = r.project_id
		WHERE p.org_id = $1 AND s.log_ref <> ''`
	args := []any{orgID}
	n := 2
	if project != "" {
		q += fmt.Sprintf(" AND p.slug = $%d", n)
		args = append(args, project)
		n++
	}
	if runID != uuid.Nil {
		q += fmt.Sprintf(" AND r.id = $%d", n)
		args = append(args, runID)
		n++
	}
	q += fmt.Sprintf(" ORDER BY r.created_at DESC, j.key, s.number LIMIT $%d", n)
	args = append(args, limit)
	rows, err := s.pool.Query(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []LogSearchStep
	for rows.Next() {
		var st LogSearchStep
		if err := rows.Scan(&st.StepID, &st.Number, &st.Name, &st.LogRef,
			&st.JobKey, &st.JobName, &st.RunID, &st.RunNumber,
			&st.Workflow, &st.Project); err != nil {
			return nil, err
		}
		out = append(out, st)
	}
	return out, rows.Err()
}
