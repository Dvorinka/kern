// Package orchestrator advances workflow runs: dependency gating, job conditions,
// fail-fast cancellation and run finalisation. It never executes user code.
package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"go.uber.org/zap"

	"github.com/dvorinka/kern/internal/blobs"
	"github.com/dvorinka/kern/internal/expressions"
	"github.com/dvorinka/kern/internal/store"
	"github.com/dvorinka/kern/internal/telemetry"
	"github.com/dvorinka/kern/internal/workflows"
)

type Orchestrator struct {
	Store    *store.Store
	Blobs    blobs.Store
	Log      *zap.Logger
	Compiler workflows.Compiler
	// MaxAttempts bounds how often an expired-lease job is retried (KERN_MAX_JOB_ATTEMPTS).
	MaxAttempts int
	// StaleRunnerTimeout flips heartbeats-missed runners offline.
	StaleRunnerTimeout time.Duration
	// CacheMaxAge evicts cache entries untouched for this long (GitHub: 7 days).
	// Zero disables the sweep.
	CacheMaxAge time.Duration
	// CacheProjectMaxBytes caps total actions/cache bytes per project
	// (KERN_CACHE_PROJECT_MAX_BYTES). Zero disables the sweep.
	CacheProjectMaxBytes int64
	// LogRetention drops step log and summary blobs of runs completed longer
	// ago than this (KERN_LOG_RETENTION). Zero disables pruning.
	LogRetention time.Duration
	// WebhookRetention drops webhook_deliveries rows older than this
	// (KERN_WEBHOOK_RETENTION). Zero disables pruning.
	WebhookRetention time.Duration
	// WebhookIgnoredRetention drops ignored webhook_deliveries rows older
	// than this (KERN_WEBHOOK_IGNORED_RETENTION). Zero disables it.
	WebhookIgnoredRetention time.Duration
	// WebhookProcessedPayloadTTL trims full JSON payloads on processed
	// webhook_deliveries rows after this age (KERN_WEBHOOK_PROCESSED_PAYLOAD_TTL).
	WebhookProcessedPayloadTTL time.Duration
	// AuditRetention drops audit_events rows older than this
	// (KERN_AUDIT_RETENTION). Zero disables pruning.
	AuditRetention time.Duration
	// SourceRetention drops source-bundle blobs no run created within the
	// window still references. Bundles are re-uploadable cache, so reclamation
	// is safe — the worst case is one re-upload.
	SourceRetention time.Duration
	// NotifyRetention drops notify_deliveries rows (sent or dead) older than
	// this (KERN_NOTIFY_RETENTION). Zero disables pruning.
	NotifyRetention time.Duration
	// WorkflowVersionRetention drops unreferenced workflow_versions rows older
	// than this (KERN_WORKFLOW_VERSION_RETENTION). Zero disables pruning.
	WorkflowVersionRetention time.Duration
	// TestResultsRetention drops test_results rows older than this
	// (KERN_TEST_RESULTS_RETENTION). Zero disables pruning.
	TestResultsRetention time.Duration
	// StepSpecRetention clears steps.spec on terminal runs older than this
	// (KERN_STEP_SPEC_RETENTION). Zero disables trimming.
	StepSpecRetention time.Duration
	// CASRetention and CASProjectMaxBytes govern built-in remote build cache
	// expiry and per-project budgets (R12.2).
	CASRetention       time.Duration
	CASProjectMaxBytes int64
	// UnmatchedJobTTL optionally fails queued jobs that match zero eligible
	// online runners after this duration (0 disables).
	UnmatchedJobTTL time.Duration
	// OrgMaxRunsPerHour caps new runs per organization per rolling hour
	// (KERN_ORG_MAX_RUNS_PER_HOUR). Zero disables the cap.
	OrgMaxRunsPerHour  int
	lastRetentionSweep time.Time
	lastLoginSweep     time.Time
	// Atomic mirrors of the last sweep timestamps for read-only diagnostics
	// while the scheduler goroutine writes the plain time fields above.
	lastRetentionSweepUnix atomic.Int64
	lastLoginSweepUnix     atomic.Int64
	// BlobMinFreePercent keeps this share of the blob filesystem free by
	// evicting least-recently-used cache entries fleet-wide
	// (KERN_BLOB_MIN_FREE_PERCENT). Zero disables it.
	BlobMinFreePercent int
	lastDiskCheck      time.Time
	lastDiskAlarm      time.Time
	// PostStatus, when set, reports a run's GitHub commit status. It is called
	// with "pending" at run creation and a terminal state on completion.
	PostStatus func(ctx context.Context, run store.Run, state string)
	// PostJobStatus, when set, reports one job's check-run state. Called when
	// a job becomes claimable ("queued"), waits on approvals, or is skipped
	// before a runner ever sees it — states the claim/finish path cannot
	// report because no runner request carries them.
	PostJobStatus func(ctx context.Context, run store.Run, job store.Job, state string)
	// PostDeployment, when set, syncs one environment-scoped job's deployment
	// row to the GitHub Deployments API. It rides the same bounded async
	// worker pool as status hooks so scheduler ticks never block on GitHub.
	PostDeployment func(ctx context.Context, jobID uuid.UUID)
	// NotifySweep, when set, delivers due outbound notifications. It runs
	// inside the leader-gated tick so exactly one replica sends at a time.
	NotifySweep func(ctx context.Context)
	// RunnerOffline, when set, is called with the runners each stale sweep
	// just transitioned offline — alerting on the edge, not the state.
	RunnerOffline func(ctx context.Context, runners []store.OfflineRunner)
	// JobsReady, when set, wakes local runner claim long-polls for the org
	// after a backed-off queued job becomes due.
	JobsReady         func(orgID uuid.UUID)
	lastScheduleCheck time.Time
	lastCronPoll      time.Time
	lastDueNotify     time.Time
	lastLowFreqCheck  time.Time
	lastStallWarn     time.Time

	leaderMu sync.Mutex
	leader   *store.LeaderSession // held while this replica leads ticks
	runLocks sync.Map             // map[uuid.UUID]*sync.Mutex serializing AdvanceRun per run

	// statusMu guards the bounded async status/check dispatcher. Hooks run
	// outside Tick and AdvanceRun so slow DNS or GitHub calls never consume a
	// scheduler phase deadline. Tasks for one entity (run/job) chain in FIFO
	// order so a late pending report cannot overwrite a terminal one.
	statusMu      sync.Mutex
	statusReady   []string
	statusQueued  map[string][]func()
	statusBusy    map[string]bool
	statusWorkers int

	maintenanceRunning atomic.Bool
	notifyRunning      atomic.Bool
	wakeTick           chan struct{}
}

const (
	schedulerCriticalTimeout    = 15 * time.Second
	schedulerCronTimeout        = 15 * time.Second
	schedulerMaintenanceTimeout = 60 * time.Second
	schedulerNotifyTimeout      = 20 * time.Second
	schedulerCronInterval       = 15 * time.Second
	schedulerLowFreqInterval    = 10 * time.Second
	maxStatusWorkers            = 8
	statusHookTimeout           = 60 * time.Second
)

// LeaderLockKey is the Postgres advisory-lock key serializing scheduler
// ticks across api replicas. Distinct from the store test-suite key 8424242.
const LeaderLockKey int64 = 0x4B45524E01 // "KERN" + version byte

// reportStatus dispatches PostStatus to the bounded status worker pool. The
// hook gets a detached per-call context so a stalled GitHub request cannot
// hold Tick or AdvanceRun open or lose the report when the caller's context
// ends. Reporting failures are logged by the callback's owner.
func (o *Orchestrator) reportStatus(ctx context.Context, run store.Run, state string) {
	hook := o.PostStatus
	if hook == nil {
		return
	}
	base := context.WithoutCancel(ctx)
	o.enqueueStatus("run:"+run.ID.String(), func() {
		callCtx, cancel := context.WithTimeout(base, statusHookTimeout)
		defer cancel()
		hook(callCtx, run, state)
	})
}

// reportJobStatus dispatches PostJobStatus to the same bounded worker pool.
func (o *Orchestrator) reportJobStatus(ctx context.Context, run store.Run, job store.Job, state string) {
	hook := o.PostJobStatus
	if hook == nil {
		return
	}
	base := context.WithoutCancel(ctx)
	o.enqueueStatus("run:"+run.ID.String(), func() {
		callCtx, cancel := context.WithTimeout(base, statusHookTimeout)
		defer cancel()
		hook(callCtx, run, job, state)
	})
}

// reportDeployment dispatches PostDeployment to the same bounded worker pool.
func (o *Orchestrator) reportDeployment(ctx context.Context, jobID uuid.UUID) {
	hook := o.PostDeployment
	if hook == nil {
		return
	}
	base := context.WithoutCancel(ctx)
	o.enqueueStatus("job:"+jobID.String(), func() {
		callCtx, cancel := context.WithTimeout(base, statusHookTimeout)
		defer cancel()
		hook(callCtx, jobID)
	})
}

// ReportDeployment schedules an async GitHub deployment sync for a job whose
// deployment state just changed outside the scheduler (claim, finish, gate).
func (o *Orchestrator) ReportDeployment(ctx context.Context, jobID uuid.UUID) {
	o.reportDeployment(ctx, jobID)
}

// enqueueStatus schedules task under key. One worker runs a key's tasks in
// enqueue order; different keys still run concurrently on other workers.
func (o *Orchestrator) enqueueStatus(key string, task func()) {
	o.statusMu.Lock()
	if o.statusQueued == nil {
		o.statusQueued = map[string][]func(){}
		o.statusBusy = map[string]bool{}
	}
	if o.statusBusy[key] || len(o.statusQueued[key]) > 0 {
		o.statusQueued[key] = append(o.statusQueued[key], task)
		o.statusMu.Unlock()
		return
	}
	o.statusQueued[key] = []func(){task}
	o.statusReady = append(o.statusReady, key)
	if o.statusWorkers < maxStatusWorkers {
		o.statusWorkers++
		go o.statusWorker()
	}
	o.statusMu.Unlock()
}

func (o *Orchestrator) statusWorker() {
	for {
		o.statusMu.Lock()
		if len(o.statusReady) == 0 {
			o.statusWorkers--
			o.statusMu.Unlock()
			return
		}
		key := o.statusReady[0]
		o.statusReady = o.statusReady[1:]
		q := o.statusQueued[key]
		task := q[0]
		if len(q) == 1 {
			delete(o.statusQueued, key)
		} else {
			o.statusQueued[key] = q[1:]
		}
		o.statusBusy[key] = true
		o.statusMu.Unlock()
		task()
		o.statusMu.Lock()
		delete(o.statusBusy, key)
		if len(o.statusQueued[key]) > 0 {
			o.statusReady = append(o.statusReady, key)
		}
		o.statusMu.Unlock()
	}
}

// waitStatuses waits until all queued status hook calls finished. Tests use
// it to synchronize with the async dispatcher.
func (o *Orchestrator) waitStatuses(ctx context.Context) bool {
	for {
		o.statusMu.Lock()
		idle := len(o.statusReady) == 0 && o.statusWorkers == 0
		o.statusMu.Unlock()
		if idle {
			return true
		}
		select {
		case <-ctx.Done():
			return false
		case <-time.After(5 * time.Millisecond):
		}
	}
}

// conclusionState maps a run conclusion to a GitHub commit status state.
func conclusionState(conclusion string) string {
	switch conclusion {
	case "success", "skipped":
		return "success"
	case "failure":
		return "failure"
	default:
		return "error"
	}
}

func New(st *store.Store, log *zap.Logger, compiler workflows.Compiler) *Orchestrator {
	return &Orchestrator{
		Store: st, Log: log, Compiler: compiler,
		MaxAttempts: 3, StaleRunnerTimeout: 60 * time.Second,
		wakeTick: make(chan struct{}, 1),
	}
}

// WakeTick returns a channel signaled when a run becomes promotable or frees a
// concurrency slot so the scheduler loop runs without waiting for the full tick.
func (o *Orchestrator) WakeTick() <-chan struct{} {
	if o == nil {
		return nil
	}
	return o.wakeTick
}

// TriggerTick coalesces a non-blocking wake signal to the scheduler loop.
func (o *Orchestrator) TriggerTick() {
	if o == nil || o.wakeTick == nil {
		return
	}
	select {
	case o.wakeTick <- struct{}{}:
	default:
	}
}

// ErrWorkflowDisabled marks StartRun refusals for disabled workflows so
// handlers can answer a client error instead of a bare 500 (#289 — every
// manual trigger of a disabled workflow surfaced as "internal server
// error", which read as a seed-path crash).
var ErrWorkflowDisabled = errors.New("workflow is disabled")

// ErrProjectArchived marks StartRun refusals for archived projects: history
// stays readable, but no new automatic, webhook, cron, dispatch or rerun work
// starts until the project is unarchived.
var ErrProjectArchived = errors.New("project is archived")

// jobSeedFromPlan turns one compiled job plan into the persisted seed shape,
// resolving runs-on against matrix, workflow_call/dispatch inputs and project
// vars. baseInputs override plan inputs (dispatch inputs / inherited caller
// inputs) so runtime-expanded matrix children keep the placeholder's inputs.
func jobSeedFromPlan(jp workflows.JobPlan, baseInputs map[string]string, varsCtx map[string]any) (store.JobSeed, error) {
	inputs := make(map[string]string, len(jp.Inputs)+len(baseInputs))
	for k, v := range jp.Inputs {
		inputs[k] = v
	}
	for k, v := range baseInputs {
		inputs[k] = v
	}
	if len(inputs) == 0 {
		inputs = nil
	}
	inputsCtx := make(map[string]any, len(inputs))
	for k, v := range inputs {
		inputsCtx[k] = v
	}
	runsOn := workflows.ResolveRunsOn(jp.RunsOn, map[string]any{"matrix": jp.Matrix, "inputs": inputsCtx, "vars": varsCtx})
	// A job with zero labels can never be claimed — it would sit in the
	// queue forever. Fail the seed so the trigger reports an error.
	if len(runsOn) == 0 {
		return store.JobSeed{}, fmt.Errorf("job %q resolved to zero runs-on labels", jp.Key)
	}
	seed := store.JobSeed{
		Key:                  jp.Key,
		JobKey:               jp.JobID,
		Name:                 jp.Name,
		Needs:                jp.Needs,
		RunsOn:               runsOn,
		Image:                jp.Image,
		Matrix:               jp.Matrix,
		Env:                  jp.Env,
		IfCondition:          jp.If,
		TimeoutSeconds:       jp.TimeoutSeconds,
		ContinueOnError:      jp.ContinueOnError,
		FailFast:             jp.FailFast,
		Priority:             jp.Priority,
		OutputsSpec:          jp.Outputs,
		Environment:          jp.Environment,
		EnvironmentURL:       jp.EnvironmentURL,
		SplitN:               jp.SplitN,
		SplitAuto:            jp.SplitAuto,
		Inputs:               inputs,
		Services:             serviceSeeds(jp.Services),
		Permissions:          jp.Permissions,
		SecretsMap:           jp.SecretsMap,
		NeedsDocker:          jobNeedsDocker(jp.Steps),
		MaxParallel:          jp.MaxParallel,
		MatrixGroup:          jp.JobID,
		ConcurrencyGroupExpr: jp.ConcurrencyGroupExpr,
		CancelInProgress:     jp.CancelInProgress,
		CancelInProgressExpr: jp.CancelInProgressExpr,
		Boundary:             jp.Boundary,
	}
	if jp.DynamicMatrix != nil {
		raw, err := json.Marshal(jp.DynamicMatrix)
		if err != nil {
			return store.JobSeed{}, fmt.Errorf("dynamic matrix %q: %w", jp.Key, err)
		}
		seed.DynamicMatrixSpec = raw
		seed.DynamicMatrixExpr = jp.DynamicMatrix.Expression()
	}
	for _, sp := range jp.Steps {
		seed.Steps = append(seed.Steps, store.StepSeed{Key: sp.ID, Name: sp.Name, Spec: sp})
	}
	return seed, nil
}

// StartRun compiles the stored workflow version and persists a run plus its jobs.
func (o *Orchestrator) StartRun(ctx context.Context, p store.CreateRunParams) (store.Run, error) {
	wf, err := o.Store.WorkflowByID(ctx, p.WorkflowID)
	if err != nil {
		return store.Run{}, err
	}
	if wf.Disabled {
		return store.Run{}, fmt.Errorf("%w: %s", ErrWorkflowDisabled, wf.Name)
	}
	project, err := o.Store.ProjectByID(ctx, wf.ProjectID)
	if err != nil {
		return store.Run{}, err
	}
	if project.Archived {
		return store.Run{}, fmt.Errorf("%w: %s", ErrProjectArchived, project.Slug)
	}
	version, err := o.Store.WorkflowVersion(ctx, p.WorkflowVersionID)
	if err != nil {
		return store.Run{}, err
	}
	// Resolved reusable-workflow contents are pinned on the version at trigger
	// time; recompile against them so the plan is deterministic.
	depContents := map[string]string{}
	if len(version.Deps) > 0 {
		_ = json.Unmarshal(version.Deps, &depContents)
	}
	cc := o.Compiler
	cc.Resolve = func(uses string) (string, error) {
		if c, ok := depContents[uses]; ok {
			return c, nil
		}
		return "", fmt.Errorf("reusable workflow %q was not resolved at trigger time", uses)
	}
	res, err := workflows.Compile(version.Content, cc)
	if err != nil {
		return store.Run{}, err
	}
	if !res.Valid || res.Plan == nil {
		return store.Run{}, fmt.Errorf("workflow version is invalid")
	}

	// workflow_dispatch inputs fall back to their declared defaults and
	// required inputs without a value fail the trigger loudly.
	if p.Event == "workflow_dispatch" {
		resolved, derr := workflows.ResolveDispatchInputs(res.Plan.Triggers, p.Inputs)
		if derr != nil {
			return store.Run{}, derr
		}
		p.Inputs = resolved
	}
	// Project vars join both triggerContext (concurrency groups) and the
	// runs-on resolution context so `${{ vars.* }}` resolves at seed time.
	varRows, err := o.Store.VarsForProject(ctx, p.ProjectID)
	if err != nil {
		return store.Run{}, err
	}
	varsCtx := make(map[string]any, len(varRows))
	for _, v := range varRows {
		varsCtx[v.Name] = v.Value
	}

	triggerCtx := triggerContext(&p, res.Name, varsCtx)
	if p.ConcurrencyGroup == "" && res.Plan.Concurrency != "" {
		group, err := expressions.Interpolate(res.Plan.Concurrency, triggerCtx)
		if err != nil {
			return store.Run{}, fmt.Errorf("concurrency group: %w", err)
		}
		p.ConcurrencyGroup = group
	}

	p.CancelInProgress = res.Plan.CancelInProgress
	if p.ConcurrencyGroup == "" {
		// Workflows that declare no `concurrency:` still get an automatic
		// group per (workflow, PR|branch) for CI events — a new commit
		// supersedes the stale run instead of piling up beside it (#platform).
		// Explicit workflow concurrency always wins; project/org setting
		// "auto_concurrency": "off" disables the default entirely.
		if group, cancel := o.autoConcurrency(ctx, p); group != "" {
			p.ConcurrencyGroup = group
			p.CancelInProgress = cancel
		}
	}
	dispatchInputs := make(map[string]string, len(p.Inputs))
	for k, v := range p.Inputs {
		dispatchInputs[k] = fmt.Sprint(v)
	}
	seeds := make([]store.JobSeed, 0, len(res.Plan.Jobs))
	for _, jp := range res.Plan.Jobs {
		seed, err := jobSeedFromPlan(jp, dispatchInputs, varsCtx)
		if err != nil {
			return store.Run{}, err
		}
		seeds = append(seeds, seed)
	}
	o.applyRunSmartProfiles(ctx, p.ProjectID, p.WorkflowID, p.TrustLevel, seeds)
	seeds, err = o.expandRunSplits(ctx, p.ProjectID, seeds, p.SplitN, p.SplitAuto)
	if err != nil {
		return store.Run{}, err
	}
	if p.EachRunner || len(p.RunnerNames) > 0 {
		seeds, err = o.expandEachRunner(ctx, p.ProjectID, seeds, p.RunnerNames)
		if err != nil {
			return store.Run{}, err
		}
	}
	if p.MaxRunsPerHour == 0 && o.OrgMaxRunsPerHour > 0 {
		p.MaxRunsPerHour = o.OrgMaxRunsPerHour
	}
	run, err := o.Store.CreateRun(ctx, p, seeds)
	if err != nil {
		return store.Run{}, err
	}
	o.reportStatus(ctx, run, "pending")
	if !p.HoldForApproval {
		o.TriggerTick()
	}
	return run, nil
}

// Tick advances every active run on the replica holding scheduler leadership.
// With several api replicas running, a Postgres advisory lock elects exactly
// one leader: the lock is a session-level hold on a dedicated connection, so
// a dead leader's lock dies with its connection and the next contender takes
// over on its next tick. Each tick pings the lock connection — a silently
// dead connection would otherwise let two replicas tick at once.
//
// Phases get independent deadlines instead of sharing one tick context:
// critical DB work, cron minting, async maintenance, and async outbound
// notifications. A slow GitHub or DNS path cannot starve the other phases.
func (o *Orchestrator) Tick(ctx context.Context) {
	critCtx, critCancel := context.WithTimeout(ctx, schedulerCriticalTimeout)
	if o.currentLeader(critCtx) == nil {
		critCancel()
		return
	}
	tickStart := time.Now()
	defer func() { telemetry.ObserveSchedulerTick(time.Since(tickStart).Seconds()) }()
	o.tickCritical(critCtx)
	critCancel()
	o.tickCron(ctx)
	o.scheduleMaintenance(ctx)
	o.scheduleNotify(ctx)
}

// tickCritical runs the leader-gated DB scheduler step with its own cap:
// run promotion, deployment release, lease/runner/exec reaping, and run
// advancement.
func (o *Orchestrator) tickCritical(ctx context.Context) {
	if _, cancelledIDs, err := o.Store.PromoteQueuedRunsDetail(ctx); err != nil {
		o.Log.Error("promote queued runs", zap.Error(err))
	} else {
		for _, id := range cancelledIDs {
			if run, rerr := o.Store.Run(ctx, id); rerr == nil {
				o.reportStatus(ctx, run, "cancelled")
			}
		}
	}
	if o.JobsReady != nil {
		if orgs, derr := o.Store.DueRetryOrgs(ctx, o.lastDueNotify); derr != nil {
			o.Log.Error("list due retry orgs", zap.Error(derr))
		} else {
			o.lastDueNotify = time.Now()
			for _, orgID := range orgs {
				o.JobsReady(orgID)
			}
		}
	}
	runLowFreq := o.lastLowFreqCheck.IsZero() || time.Since(o.lastLowFreqCheck) >= schedulerLowFreqInterval
	if runLowFreq {
		o.lastLowFreqCheck = time.Now()
		if jobs, err := o.Store.ReleaseDueDeploymentJobs(ctx); err != nil {
			o.Log.Error("release due deployments", zap.Error(err))
		} else if len(jobs) > 0 {
			o.Log.Info("released deployments whose wait elapsed", zap.Int("jobs", len(jobs)))
			for _, jobID := range jobs {
				o.reportDeployment(ctx, jobID)
			}
		}
	}
	// Reclaim jobs whose runner lost its lease before advancing anything downstream.
	reaped, err := o.Store.ReapExpiredLeases(ctx, o.MaxAttempts)
	if err != nil {
		o.Log.Error("reap expired leases", zap.Error(err))
	} else if len(reaped) > 0 {
		o.Log.Warn("reaped jobs", zap.Int("jobs", len(reaped)))
	}
	// Cancel queued jobs orphaned under finished runs — they can never be
	// claimed and only inflate the queue count.
	if runLowFreq {
		if n, err := o.Store.CancelOrphanedJobs(ctx); err != nil {
			o.Log.Error("cancel orphaned jobs", zap.Error(err))
		} else if n > 0 {
			o.Log.Info("cancelled jobs orphaned by finished runs", zap.Int64("jobs", n))
		}
		if o.lastStallWarn.IsZero() || time.Since(o.lastStallWarn) >= time.Minute {
			o.lastStallWarn = time.Now()
			if stalls, err := o.Store.QueueStallDiagnostics(ctx); err != nil {
				o.Log.Warn("queue stall diagnostics failed", zap.Error(err))
			} else {
				for _, st := range stalls {
					o.Log.Warn("queued jobs have no eligible runner",
						zap.String("org_id", st.OrgID.String()),
						zap.Int("queued", st.Queued),
						zap.Int("draining", st.Draining),
						zap.String("draining_runners", st.DrainingNames),
						zap.Int("claims_paused", st.Paused),
						zap.Int("offline", st.Offline))
				}
			}
		}
	}
	// Belt-and-braces job timeout: the runner enforces the same ceiling, so a
	// hit here means a runner renewed its lease without enforcing it.
	if n, err := o.Store.TimeoutOverdueJobs(ctx); err != nil {
		o.Log.Error("timeout overdue jobs", zap.Error(err))
	} else if n > 0 {
		o.Log.Warn("jobs failed by timeout watchdog", zap.Int64("jobs", n))
	}
	if o.StaleRunnerTimeout > 0 {
		if offline, err := o.Store.MarkStaleRunnersOffline(ctx, o.StaleRunnerTimeout); err != nil {
			o.Log.Error("mark stale runners", zap.Error(err))
		} else if len(offline) > 0 && o.RunnerOffline != nil {
			o.RunnerOffline(ctx, offline)
		}
	}
	if expired, err := o.Store.ExpireRunnerUpdateTimeouts(ctx, store.RunnerUpdateTimeout); err != nil {
		o.Log.Error("expire runner updates", zap.Error(err))
	} else {
		for _, ev := range expired {
			o.Store.AuditMeta(ctx, ev.OrgID, nil, "runner.update_rollback", ev.Name, map[string]any{
				"runner_id": ev.ID.String(), "version": ev.TargetVersion, "error": ev.Error,
			})
			o.Log.Warn("runner update timed out; flagged rollback",
				zap.String("runner", ev.Name), zap.String("version", ev.TargetVersion))
		}
	}
	if runLowFreq {
		if err := o.Store.ExpireStaleExecs(ctx); err != nil {
			o.Log.Error("expire stale execs", zap.Error(err))
		}
	}
	ids, err := o.Store.ActiveRunIDs(ctx, 1000)
	if err != nil {
		o.Log.Error("list active runs", zap.Error(err))
		return
	}
	for _, id := range ids {
		if err := o.AdvanceRun(ctx, id); err != nil {
			o.Log.Error("advance run", zap.String("run_id", id.String()), zap.Error(err))
		}
	}
}

// tickCron mints due scheduled runs at most every 15s under its own timeout.
func (o *Orchestrator) tickCron(ctx context.Context) {
	if !o.lastCronPoll.IsZero() && time.Since(o.lastCronPoll) < schedulerCronInterval {
		return
	}
	now := time.Now()
	o.lastCronPoll = now
	cronCtx, cancel := context.WithTimeout(ctx, schedulerCronTimeout)
	defer cancel()
	if o.currentLeader(cronCtx) == nil {
		return
	}
	o.MintScheduledRuns(cronCtx, now)
}

func (o *Orchestrator) hasMaintenanceWork() bool {
	if o.Blobs != nil {
		return true
	}
	return o.WebhookRetention > 0 || o.WebhookIgnoredRetention > 0 || o.WebhookProcessedPayloadTTL > 0 || o.AuditRetention > 0 || o.NotifyRetention > 0 || o.WorkflowVersionRetention > 0 || o.StepSpecRetention > 0
}

// scheduleMaintenance launches the artifact/cache/retention sweeps in a
// single-flight goroutine with a 60s cap, re-checking leadership before any
// store work so a lost leader stops maintaining.
func (o *Orchestrator) scheduleMaintenance(ctx context.Context) {
	if !o.hasMaintenanceWork() {
		return
	}
	if !o.maintenanceRunning.CompareAndSwap(false, true) {
		return
	}
	go func() {
		defer o.maintenanceRunning.Store(false)
		mctx, cancel := context.WithTimeout(ctx, schedulerMaintenanceTimeout)
		defer cancel()
		if o.currentLeader(mctx) == nil {
			return
		}
		o.runMaintenance(mctx)
	}()
}

// deleteBlobIfUnused drops legacy blob keys directly and checks database
// references before removing deduplicated cas/ keys.
func (o *Orchestrator) deleteBlobIfUnused(ctx context.Context, ref string) {
	if o.Blobs == nil || ref == "" {
		return
	}
	if blobs.IsCASKey(ref) {
		inUse, err := o.Store.BlobRefInUse(ctx, ref)
		if err != nil || inUse {
			return
		}
	}
	_ = blobs.WithContext(ctx, o.Blobs).Delete(ref)
}

// runMaintenance executes artifact/cache expiry sweeps, blob disk pressure
// relief, and the hourly retention prunes.
func (o *Orchestrator) runMaintenance(ctx context.Context) {
	if o.Blobs != nil {
		if refs, err := o.Store.DeleteExpiredArtifacts(ctx); err != nil {
			o.Log.Error("sweep expired artifacts", zap.Error(err))
		} else {
			for _, ref := range refs {
				o.deleteBlobIfUnused(ctx, ref)
			}
		}
		if o.CacheMaxAge > 0 {
			if refs, err := o.Store.DeleteStaleCacheEntries(ctx, o.CacheMaxAge); err != nil {
				o.Log.Error("sweep stale cache", zap.Error(err))
			} else {
				for _, ref := range refs {
					o.deleteBlobIfUnused(ctx, ref)
				}
			}
		}
		if o.CASRetention > 0 {
			if refs, err := o.Store.PruneExpiredCAS(ctx); err != nil {
				o.Log.Error("sweep expired cas", zap.Error(err))
			} else {
				for _, ref := range refs {
					o.deleteBlobIfUnused(ctx, ref)
				}
			}
		}
		if o.BlobMinFreePercent > 0 && time.Since(o.lastDiskCheck) > time.Minute {
			o.lastDiskCheck = time.Now()
			o.relieveDiskPressure(ctx)
		}
	}
	if o.UnmatchedJobTTL > 0 {
		if runIDs, err := o.Store.ExpireUnmatchedJobs(ctx, o.UnmatchedJobTTL); err != nil {
			o.Log.Error("expire unmatched jobs", zap.Error(err))
		} else {
			for _, runID := range runIDs {
				o.AdvanceRun(ctx, runID)
			}
			if len(runIDs) > 0 {
				o.Log.Info("expired unmatched queued jobs", zap.Int("runs", len(runIDs)))
			}
		}
	}
	// Login failure buckets are short-lived; prune old rows hourly regardless
	// of the operator retention toggles.
	if time.Since(o.lastLoginSweep) > time.Hour {
		o.lastLoginSweep = time.Now()
		o.lastLoginSweepUnix.Store(o.lastLoginSweep.Unix())
		if n, err := o.Store.PruneLoginAttempts(ctx, 24*time.Hour); err != nil {
			o.Log.Error("prune login attempts", zap.Error(err))
		} else if n > 0 {
			o.Log.Info("login rate-limit buckets pruned", zap.Int64("rows", n))
		}
	}
	// One clock for every hourly prune. Log pruning used to stamp the clock
	// and the webhook prune, checked second, never ran while log retention
	// was enabled (the default).
	if time.Since(o.lastRetentionSweep) > time.Hour &&
		(o.LogRetention > 0 || o.WebhookRetention > 0 || o.WebhookIgnoredRetention > 0 || o.WebhookProcessedPayloadTTL > 0 || o.AuditRetention > 0 || o.NotifyRetention > 0 || o.SourceRetention > 0 || o.CacheProjectMaxBytes > 0 || o.WorkflowVersionRetention > 0 || o.TestResultsRetention > 0 || o.StepSpecRetention > 0) {
		o.lastRetentionSweep = time.Now()
		o.lastRetentionSweepUnix.Store(o.lastRetentionSweep.Unix())
		if n, err := o.Store.BackfillWorkflowVersionBodies(ctx, 100); err != nil {
			o.Log.Error("backfill workflow version bodies", zap.Error(err))
		} else if n > 0 {
			o.Log.Info("backfilled legacy workflow version bodies", zap.Int64("rows", n))
		}
		if o.Blobs != nil && o.CacheProjectMaxBytes > 0 {
			if refs, err := o.Store.DeleteAllProjectCacheOverflow(ctx, o.CacheProjectMaxBytes); err != nil {
				o.Log.Error("prune project cache overflow", zap.Error(err))
			} else {
				for _, ref := range refs {
					o.deleteBlobIfUnused(ctx, ref)
				}
				if len(refs) > 0 {
					o.Log.Info("cache overflow sweep evicted entries", zap.Int("entries", len(refs)))
				}
			}
		}
		if o.Blobs != nil && o.LogRetention > 0 {
			if refs, err := o.Store.PruneStepBlobs(ctx, o.LogRetention); err != nil {
				o.Log.Error("prune step blobs", zap.Error(err))
			} else {
				for _, ref := range refs {
					_ = blobs.WithContext(ctx, o.Blobs).Delete(ref)
				}
				if len(refs) > 0 {
					o.Log.Info("log retention pruned step blobs", zap.Int("blobs", len(refs)))
				}
			}
		}
		if o.WebhookProcessedPayloadTTL > 0 {
			if n, err := o.Store.TrimProcessedWebhookPayloads(ctx, o.WebhookProcessedPayloadTTL, 500); err != nil {
				o.Log.Error("trim processed webhook payloads", zap.Error(err))
			} else if n > 0 {
				o.Log.Info("trimmed processed webhook delivery payloads", zap.Int64("rows", n))
			}
		}
		if o.WebhookIgnoredRetention > 0 {
			if n, err := o.Store.PruneIgnoredWebhookDeliveries(ctx, o.WebhookIgnoredRetention); err != nil {
				o.Log.Error("prune ignored webhook deliveries", zap.Error(err))
			} else if n > 0 {
				o.Log.Info("ignored webhook retention pruned deliveries", zap.Int64("rows", n))
			}
		}
		if o.WebhookRetention > 0 {
			if n, err := o.Store.PruneWebhookDeliveries(ctx, o.WebhookRetention); err != nil {
				o.Log.Error("prune webhook deliveries", zap.Error(err))
			} else if n > 0 {
				o.Log.Info("webhook retention pruned deliveries", zap.Int64("rows", n))
			}
		}
		if o.AuditRetention > 0 {
			if n, err := o.Store.PruneAuditEvents(ctx, o.AuditRetention); err != nil {
				o.Log.Error("prune audit events", zap.Error(err))
			} else if n > 0 {
				o.Log.Info("audit retention pruned events", zap.Int64("rows", n))
			}
		}
		if o.Blobs != nil && o.SourceRetention > 0 {
			o.sweepSourceBundles(ctx)
		}
		if o.NotifyRetention > 0 {
			if n, err := o.Store.PruneNotifyDeliveries(ctx, o.NotifyRetention); err != nil {
				o.Log.Error("prune notify deliveries", zap.Error(err))
			} else if n > 0 {
				o.Log.Info("notify retention pruned deliveries", zap.Int64("rows", n))
			}
		}
		if o.WorkflowVersionRetention > 0 {
			if n, err := o.Store.PruneWorkflowVersions(ctx, o.WorkflowVersionRetention); err != nil {
				o.Log.Error("prune workflow versions", zap.Error(err))
			} else if n > 0 {
				o.Log.Info("workflow version retention pruned versions", zap.Int64("rows", n))
			}
		}
		if o.StepSpecRetention > 0 {
			if n, err := o.Store.TrimOldStepSpecs(ctx, o.StepSpecRetention, 500); err != nil {
				o.Log.Error("trim old step specs", zap.Error(err))
			} else if n > 0 {
				o.Log.Info("trimmed old step specs", zap.Int64("rows", n))
			}
		}
		if o.TestResultsRetention > 0 {
			if n, err := o.Store.PruneTestResults(ctx, o.TestResultsRetention); err != nil {
				o.Log.Error("prune test results", zap.Error(err))
			} else if n > 0 {
				o.Log.Info("test result retention pruned rows", zap.Int64("rows", n))
			}
		}
	}
}

// scheduleNotify runs the leader-gated outbound notification sweep off the
// tick goroutine with a 20s cap and single-flight guard.
func (o *Orchestrator) scheduleNotify(ctx context.Context) {
	sweep := o.NotifySweep
	if sweep == nil {
		return
	}
	if !o.notifyRunning.CompareAndSwap(false, true) {
		return
	}
	go func() {
		defer o.notifyRunning.Store(false)
		nctx, cancel := context.WithTimeout(ctx, schedulerNotifyTimeout)
		defer cancel()
		if o.currentLeader(nctx) == nil {
			return
		}
		sweep(nctx)
	}()
}

// currentLeader returns the held leader session, contending for the lock on
// first use and re-verifying the lock connection's liveness every tick.
func (o *Orchestrator) currentLeader(ctx context.Context) *store.LeaderSession {
	o.leaderMu.Lock()
	defer o.leaderMu.Unlock()
	if o.leader != nil {
		if o.leader.Alive(ctx) {
			return o.leader
		}
		o.leader.Release()
		o.leader = nil
		telemetry.SetSchedulerLeader(false)
		o.Log.Warn("scheduler leadership lost: lock connection died")
	}
	ls, ok, err := o.Store.TryLeader(ctx, LeaderLockKey)
	if err != nil {
		o.Log.Error("leader lock", zap.Error(err))
		return nil
	}
	if !ok {
		telemetry.SetSchedulerLeader(false)
		return nil
	}
	o.leader = ls
	telemetry.SetSchedulerLeader(true)
	o.Log.Info("scheduler leadership acquired")
	return ls
}

// AdvanceRun gates queued jobs on their dependencies and evaluates conditions.
func (o *Orchestrator) AdvanceRun(ctx context.Context, runID uuid.UUID) error {
	muAny, _ := o.runLocks.LoadOrStore(runID, &sync.Mutex{})
	mu := muAny.(*sync.Mutex)
	mu.Lock()
	defer mu.Unlock()

	run, err := o.Store.Run(ctx, runID)
	if err != nil {
		return err
	}
	if run.Status != "in_progress" {
		return nil
	}
	jobs, err := o.Store.JobsForRunNoSteps(ctx, runID)
	if err != nil {
		return err
	}
	project, err := o.Store.ProjectByID(ctx, run.ProjectID)
	if err != nil {
		return err
	}

	// Project vars feed the `vars` expression context for if-conditions;
	// they are configuration, not secrets, so they load unconditionally.
	varRows, err := o.Store.VarsForProject(ctx, project.ID)
	if err != nil {
		return err
	}
	vars := make(map[string]any, len(varRows))
	for _, v := range varRows {
		vars[v.Name] = v.Value
	}
	deployMeta := parseDeploymentRunMeta(run.Source)

	// Advance to fixpoint (#372): a skipped or failed job can terminal-gate
	// its dependents in this same call, and evaluating a stale snapshot
	// would leave each DAG hop parked until the next finish event or
	// 2s tick. Re-read the job list after every transition pass. The
	// len+1 bound guarantees termination — each pass either settles at
	// least one waiting job or exits.
	for pass := 0; pass <= len(jobs); pass++ {
		jobs, err = o.Store.JobsForRunNoSteps(ctx, runID)
		if err != nil {
			return err
		}
		byJobKey := map[string][]store.Job{}
		for _, j := range jobs {
			byJobKey[j.JobKey] = append(byJobKey[j.JobKey], j)
		}
		changed := false
		for _, job := range jobs {
			if job.Status != "waiting" {
				continue
			}
			status, terminal := dependencyStatus(job.Needs, byJobKey)
			if !terminal {
				continue
			}
			// A reusable-workflow boundary reports the called jobs' worst
			// outcome: a failed or cancelled callee marks the caller terminal
			// with that conclusion instead of letting implicit success() skip it.
			if job.Boundary && (status == "failure" || status == "cancelled") {
				if status == "failure" {
					if err := o.failWaitingJob(ctx, run, job, "reusable workflow call failed"); err != nil {
						return err
					}
				} else {
					if err := o.cancelWaitingJob(ctx, run, job, "reusable workflow call cancelled"); err != nil {
						return err
					}
				}
				changed = true
				continue
			}
			ctxMap := JobContext(job, run, project, byJobKey)
			ctxMap["vars"] = vars
			ctxMap["__job_status"] = status
			ok, evalErr := expressions.EvaluateCondition(job.IfCondition, ctxMap)
			if evalErr != nil {
				_ = o.Store.SetJobSkipped(ctx, job.ID, "if expression error: "+evalErr.Error())
				o.reportJobStatus(ctx, run, job, "skipped")
				changed = true
				continue
			}
			if !ok {
				reason := "condition evaluated to false"
				if job.IfCondition != "" {
					reason = "if: " + job.IfCondition + " evaluated to false"
				}
				_ = o.Store.SetJobSkipped(ctx, job.ID, reason)
				o.reportJobStatus(ctx, run, job, "skipped")
				changed = true
				continue
			}
			if job.HasDynamicMatrix() {
				plans, expandErr := workflows.ExpandDynamicMatrix(job.DynamicMatrixSpec, ctxMap)
				if expandErr != nil {
					if err := o.failDynamicMatrix(ctx, run, job, "dynamic matrix: "+expandErr.Error()); err != nil {
						return err
					}
					changed = true
					continue
				}
				placeholderInputs, mapErr := job.InputsMap()
				if mapErr != nil {
					if err := o.failDynamicMatrix(ctx, run, job, "dynamic matrix: "+mapErr.Error()); err != nil {
						return err
					}
					changed = true
					continue
				}
				secretsMap, err := o.Store.JobSecretsMap(ctx, job.ID)
				if err != nil {
					return err
				}
				children := make([]store.JobSeed, 0, len(plans))
				seenKeys := make(map[string]bool, len(plans))
				var buildErr error
				for _, jp := range plans {
					seed, err := jobSeedFromPlan(jp, placeholderInputs, vars)
					if err != nil {
						buildErr = err
						break
					}
					// The placeholder's if: was evaluated before matrix
					// expansion (GitHub semantics); keep children from being
					// re-skipped by implicit success() when a need failed and
					// the condition passed via failure()/always().
					seed.IfCondition = "always()"
					seed.SecretsMap = secretsMap
					if seed.Priority == 0 {
						seed.Priority = job.Priority
					}
					if seed.TimeoutSeconds <= 0 {
						seed.TimeoutSeconds = job.TimeoutSeconds
					}
					if seenKeys[seed.Key] {
						buildErr = fmt.Errorf("duplicate expanded job key %q", seed.Key)
						break
					}
					seenKeys[seed.Key] = true
					children = append(children, seed)
				}
				if buildErr != nil {
					if err := o.failDynamicMatrix(ctx, run, job, "dynamic matrix: "+buildErr.Error()); err != nil {
						return err
					}
					changed = true
					continue
				}
				replaced, err := o.Store.ReplaceDynamicMatrixJob(ctx, job.ID, children)
				if err != nil {
					return err
				}
				if replaced {
					o.Log.Info("expanded dynamic matrix",
						zap.String("run_id", runID.String()), zap.String("job", job.Key),
						zap.Int("jobs", len(children)))
					changed = true
				}
				continue
			}
			// Environment gate: every environment-named job leaves a deployment
			// record. A protected environment can refuse the ref, then park the
			// job until its approvals are in and its wait has elapsed.
			if job.Environment != "" {
				env, err := o.Store.EnsureEnvironment(ctx, run.ProjectID, job.Environment)
				if err != nil {
					return err
				}
				var waitUntil *time.Time
				if env.Protected && env.WaitMinutes > 0 {
					t := time.Now().Add(time.Duration(env.WaitMinutes) * time.Minute)
					waitUntil = &t
				}
				if _, derr := o.Store.DeploymentForJob(ctx, job.ID); errors.Is(derr, store.ErrNotFound) {
					depOpts, ok := deployMeta.forEnvironment(job.Environment)
					var cerr error
					if ok {
						_, cerr = o.Store.CreateDeploymentWithMeta(ctx, run.ProjectID, env.ID, run.ID, job.ID,
							run.Ref, run.SHA, job.EnvironmentURL, waitUntil, depOpts)
					} else {
						_, cerr = o.Store.CreateDeployment(ctx, run.ProjectID, env.ID, run.ID, job.ID,
							run.Ref, run.SHA, job.EnvironmentURL, waitUntil)
					}
					if cerr != nil {
						return cerr
					}
				} else if derr != nil {
					return derr
				}
				if env.Protected && !store.BranchAllowed(env.BranchPolicy, env.BranchPatterns, run.Ref) {
					reason := fmt.Sprintf("branch %s is not allowed to deploy to %s", store.RefBranch(run.Ref), env.Name)
					if err := o.Store.FailDeployment(ctx, job.ID, reason); err != nil {
						return err
					}
					o.reportDeployment(ctx, job.ID)
					continue
				}
				if env.Holds() {
					if err := o.Store.SetJobWaitingApproval(ctx, job.ID); err != nil {
						return err
					}
					o.reportDeployment(ctx, job.ID)
					o.reportJobStatus(ctx, run, job, "queued")
					changed = true
					continue
				}
			}
			// Resolve job-level concurrency at enqueue time with the full
			// github/inputs/vars/matrix/needs context (needs are terminal now).
			concurrencyGroup := job.ConcurrencyGroup
			if job.ConcurrencyGroupExpr != "" {
				resolved, cerr := expressions.Interpolate(job.ConcurrencyGroupExpr, ctxMap)
				if cerr != nil {
					if err := o.failWaitingJob(ctx, run, job, "concurrency group: "+cerr.Error()); err != nil {
						return err
					}
					changed = true
					continue
				}
				concurrencyGroup = resolved
			}
			cancelInProgress := job.CancelInProgress
			if job.ConcurrencyCancelExpr != "" {
				resolved, cerr := expressions.EvaluateCondition(job.ConcurrencyCancelExpr, ctxMap)
				if cerr != nil {
					if err := o.failWaitingJob(ctx, run, job, "concurrency cancel-in-progress: "+cerr.Error()); err != nil {
						return err
					}
					changed = true
					continue
				}
				cancelInProgress = resolved
			}
			if err := o.Store.SetJobQueuedWithConcurrency(ctx, job.ID, concurrencyGroup, cancelInProgress); err != nil {
				return err
			}
			if job.Environment != "" {
				o.reportDeployment(ctx, job.ID)
			}
			o.reportJobStatus(ctx, run, job, "queued")
			changed = true
		}
		if !changed {
			break
		}
	}

	// Fail-fast: a failed matrix member cancels its still-pending siblings.
	for _, job := range jobs {
		if job.Status != "completed" || job.Conclusion != "failure" || !job.FailFast {
			continue
		}
		cancelled, err := o.Store.CancelSiblings(ctx, job.RunID, job.JobKey, job.ID)
		if err != nil {
			return err
		}
		if cancelled > 0 {
			o.Log.Info("fail-fast cancelled sibling jobs",
				zap.String("run_id", runID.String()), zap.String("job", job.Key), zap.Int64("cancelled", cancelled))
		}
	}

	finished, err := o.Store.FinishRunIfDone(ctx, runID)
	if err != nil {
		return err
	}
	// Report the terminal commit status strictly on the single call that
	// flipped workflow_runs.status from in_progress -> completed.
	if finished {
		if updated, err := o.Store.Run(ctx, runID); err == nil && updated.Status == "completed" {
			o.reportStatus(ctx, updated, conclusionState(updated.Conclusion))
			if updated.ConcurrencyGroup != "" {
				o.TriggerTick()
			}
		}
		o.runLocks.Delete(runID)
	}
	return nil
}

// failDynamicMatrix records a terminal dynamic-matrix expansion diagnostic on
// the placeholder job and posts its failed check state.
func (o *Orchestrator) failDynamicMatrix(ctx context.Context, run store.Run, job store.Job, reason string) error {
	return o.failWaitingJob(ctx, run, job, reason)
}

// failWaitingJob marks a waiting job completed/failure with the diagnostic and
// posts its failed check state.
func (o *Orchestrator) failWaitingJob(ctx context.Context, run store.Run, job store.Job, reason string) error {
	if err := o.Store.SetJobFailed(ctx, job.ID, reason); err != nil {
		return err
	}
	failed := job
	failed.Status = "completed"
	failed.Conclusion = "failure"
	failed.Error = reason
	now := time.Now()
	failed.CompletedAt = &now
	o.reportJobStatus(ctx, run, failed, "completed")
	return nil
}

// cancelWaitingJob marks a waiting job cancelled with the diagnostic and
// posts its cancelled check state.
func (o *Orchestrator) cancelWaitingJob(ctx context.Context, run store.Run, job store.Job, reason string) error {
	if err := o.Store.SetJobCancelled(ctx, job.ID, reason); err != nil {
		return err
	}
	cancelled := job
	cancelled.Status = "cancelled"
	cancelled.Conclusion = "cancelled"
	cancelled.Error = reason
	now := time.Now()
	cancelled.CompletedAt = &now
	o.reportJobStatus(ctx, run, cancelled, "cancelled")
	return nil
}

// NeedsMap builds the needs.* expression context (result + outputs) from run
// jobs grouped by job_key. Matrix members aggregate by worst-case severity
// (failure > cancelled > skipped > success) so [failure, success] reports
// "failure", matching GitHub Actions.
func NeedsMap(byJobKey map[string][]store.Job) map[string]any {
	needs := map[string]any{}
	for key, jobs := range byJobKey {
		if len(jobs) == 0 {
			continue
		}
		var hasFail, hasCancel, hasSuccess, hasSkip bool
		outputs := map[string]any{}
		for _, j := range jobs {
			c := j.Conclusion
			if c == "failure" && j.ContinueOnError {
				c = "success"
			}
			switch c {
			case "failure":
				hasFail = true
			case "cancelled":
				hasCancel = true
			case "success":
				hasSuccess = true
			case "skipped":
				hasSkip = true
			}
			var out map[string]any
			if len(j.Outputs) > 0 && string(j.Outputs) != "{}" {
				_ = json.Unmarshal(j.Outputs, &out)
				for k, v := range out {
					outputs[k] = v
				}
			}
		}
		result := "success"
		switch {
		case hasFail:
			result = "failure"
		case hasCancel:
			result = "cancelled"
		case !hasSuccess && hasSkip:
			result = "skipped"
		}
		needs[key] = map[string]any{"result": result, "outputs": outputs}
	}
	return needs
}

// dependencyStatus returns the aggregate status for a job's needs and whether all of
// them have reached a terminal state.
func dependencyStatus(needs []string, byJobKey map[string][]store.Job) (string, bool) {
	status := "success"
	for _, need := range needs {
		jobs, ok := byJobKey[need]
		if !ok || len(jobs) == 0 {
			return "failure", true
		}
		for _, j := range jobs {
			switch j.Status {
			case "completed", "skipped", "cancelled":
			default:
				return "", false
			}
			switch j.Conclusion {
			case "failure":
				if !j.ContinueOnError {
					status = "failure"
				}
			case "cancelled":
				if status != "failure" {
					status = "cancelled"
				}
			case "skipped":
				if status == "success" {
					status = "skipped"
				}
			}
		}
	}
	return status, true
}

// JobContext builds the GitHub-compatible expression context for a job.
func JobContext(job store.Job, run store.Run, project store.Project, byJobKey map[string][]store.Job) map[string]any {
	github := githubContext(run, project, job)
	matrix := map[string]any{}
	if len(job.Matrix) > 0 {
		_ = json.Unmarshal(job.Matrix, &matrix)
	}
	needs := needsWithAliases(job.Key, NeedsMap(byJobKey))
	env := map[string]any{}
	if raw, err := job.EnvMap(); err == nil {
		for k, v := range raw {
			env[k] = v
		}
	}
	inputs := map[string]any{}
	if raw, err := job.InputsMap(); err == nil {
		for k, v := range raw {
			inputs[k] = v
		}
	}
	ctx := map[string]any{
		"github":  github,
		"matrix":  matrix,
		"needs":   needs,
		"env":     env,
		"inputs":  inputs,
		"vars":    map[string]any{},
		"job":     map[string]any{"status": jobStatus(job)},
		"runner":  map[string]any{},
		"secrets": map[string]any{},
		"steps":   map[string]any{},
	}
	return ctx
}

func serviceSeeds(plans []workflows.ServicePlan) []store.ServiceSeed {
	if len(plans) == 0 {
		return nil
	}
	out := make([]store.ServiceSeed, 0, len(plans))
	for _, p := range plans {
		seed := store.ServiceSeed{
			Name: p.Name, Image: p.Image, Env: p.Env, Options: p.Options, Ports: p.Ports,
		}
		if p.Credentials != nil {
			seed.Credentials = &store.ServiceCredentials{
				Username: p.Credentials.Username,
				Password: p.Credentials.Password,
			}
		}
		out = append(out, seed)
	}
	return out
}

// dockerCmdRe spots a docker invocation in a run script — word-bounded so
// `docker`, `docker-compose` and `docker compose` all hit while prose like
// "dockers" does not. A false positive only prefers a host runner; harmless.
var dockerCmdRe = regexp.MustCompile(`\bdocker\b`)

// jobNeedsDocker reports whether any step shells out to the docker CLI or
// uses an official docker/* action. Such jobs need a reachable daemon —
// the claim query prefers kern-docker-capable (host-executor) runners.
func jobNeedsDocker(steps []workflows.StepPlan) bool {
	for _, st := range steps {
		if strings.HasPrefix(st.Uses, "docker/") {
			return true
		}
		if dockerCmdRe.MatchString(st.Run) {
			return true
		}
	}
	return false
}

// NeedsWithAliases exposes the alias expansion to the claim endpoint.
func NeedsWithAliases(jobKey string, needs map[string]any) map[string]any {
	return needsWithAliases(jobKey, needs)
}

// needsWithAliases exposes needs entries under the local ids a called
// workflow's expressions use. Expanded jobs carry caller/called key paths and
// prefixed job ids (caller_build); inside the call, `needs.build` must resolve.
func needsWithAliases(jobKey string, needs map[string]any) map[string]any {
	parts := strings.Split(jobKey, "/")
	if len(parts) < 2 {
		return needs
	}
	out := make(map[string]any, len(needs)*2)
	for k, v := range needs {
		out[k] = v
	}
	for k, v := range needs {
		alias := k
		for _, seg := range parts[:len(parts)-1] {
			if !strings.HasPrefix(alias, seg+"_") {
				break
			}
			alias = alias[len(seg)+1:]
			// Local callee job id shadows any colliding caller-scope job id.
			out[alias] = v
		}
	}
	return out
}

func jobStatus(j store.Job) string {
	switch j.Status {
	case "in_progress":
		return "running"
	case "queued":
		return "queued"
	case "waiting", "waiting_approval":
		return "waiting"
	case "skipped":
		return "skipped"
	case "cancelled":
		return "cancelled"
	default:
		if j.Conclusion != "" {
			return j.Conclusion
		}
		return "success"
	}
}

// Env builds a resolved environment for the job.
func Env(ctx map[string]any, raw map[string]string) (map[string]string, error) {
	out := make(map[string]string, len(raw))
	for k, v := range raw {
		expanded, err := expressions.Interpolate(v, ctx)
		if err != nil {
			return nil, fmt.Errorf("env %s: %w", k, err)
		}
		out[k] = expanded
	}
	return out, nil
}

func githubContext(run store.Run, project store.Project, job store.Job) map[string]any {
	owner, repo := "", project.Slug
	if i := strings.IndexByte(project.RepoFullName, '/'); i > 0 {
		owner, repo = project.RepoFullName[:i], project.RepoFullName[i+1:]
	}
	if owner == "" {
		owner = project.Slug
	}
	refName := strings.TrimPrefix(run.Ref, "refs/heads/")
	refType := "branch"
	if strings.HasPrefix(run.Ref, "refs/tags/") {
		refName = strings.TrimPrefix(run.Ref, "refs/tags/")
		refType = "tag"
	}
	ctx := map[string]any{
		"event_name":       run.Event,
		"ref":              run.Ref,
		"ref_name":         refName,
		"ref_type":         refType,
		"sha":              run.SHA,
		"run_id":           run.ID.String(),
		"run_number":       float64(run.RunNumber),
		"run_attempt":      float64(1),
		"workflow":         run.WorkflowName,
		"job":              job.Key,
		"actor":            run.Actor,
		"repository":       owner + "/" + repo,
		"repository_owner": owner,
		"server_url":       "https://github.com",
		"api_url":          "https://api.github.com",
		"workspace":        "/github/workspace",
		"token":            "",
	}
	// github.head_ref is the PR head branch for pull_request deliveries —
	// the documented way pull_request_target jobs filter on the PR branch.
	var src map[string]any
	if json.Unmarshal(run.Source, &src) == nil {
		if ref, ok := src["head_ref"].(string); ok && ref != "" {
			ctx["head_ref"] = ref
		}
		if sha, ok := src["head_sha"].(string); ok && sha != "" {
			ctx["head_sha"] = sha
		}
		ctx["event"] = workflows.EventPayload(run.Event, run.Ref, run.SHA, run.Actor,
			run.CommitMessage, project.RepoFullName, project.RepoURL, project.DefaultBranch, src)
	}
	if run.Ref == "" {
		ctx["ref"] = "refs/heads/" + project.DefaultBranch
		ctx["ref_name"] = project.DefaultBranch
	}
	return ctx
}

func triggerContext(p *store.CreateRunParams, workflowName string, vars map[string]any) map[string]any {
	refName := strings.TrimPrefix(p.Ref, "refs/heads/")
	refName = strings.TrimPrefix(refName, "refs/tags/")
	gh := map[string]any{
		"workflow":   workflowName,
		"event_name": p.Event,
		"ref":        p.Ref,
		"ref_name":   refName,
		"sha":        p.SHA,
		"actor":      p.Actor,
	}
	if p.Source != nil {
		if hr, ok := p.Source["head_ref"].(string); ok && hr != "" {
			gh["head_ref"] = hr
		}
		if hs, ok := p.Source["head_sha"].(string); ok && hs != "" {
			gh["head_sha"] = hs
		}
		repoFull, _ := p.Source["repo_full_name"].(string)
		repoURL, _ := p.Source["repo_url"].(string)
		defBranch, _ := p.Source["default_branch"].(string)
		gh["event"] = workflows.EventPayload(p.Event, p.Ref, p.SHA, p.Actor,
			p.CommitMessage, repoFull, repoURL, defBranch, p.Source)
	}
	inputs := map[string]any{}
	for k, v := range p.Inputs {
		inputs[k] = v
	}
	if vars == nil {
		vars = map[string]any{}
	}
	return map[string]any{
		"github": gh,
		"inputs": inputs,
		"vars":   vars,
	}
}

// autoConcurrency assigns the platform default concurrency group for CI
// events when the workflow declares none (#platform). Semantics mirror the
// documented GitHub recommendation `group: ${{ github.workflow }}-${{ github.ref }}`
// with cancel-in-progress tuned per event:
//
//   - pull_request / pull_request_target: one group per (workflow, PR) with
//     cancel-in-progress — the PR head moved, the old run is dead weight.
//   - push: one group per (workflow, ref). Non-default branches cancel
//     in-progress runs; the default branch serializes instead (deploys and
//     main-branch builds must not be killed mid-flight) — the queue depth
//     cap of one still applies either way.
//   - everything else (schedule, workflow_dispatch, api): no group — manual
//     and scheduled runs are deliberate and must not cancel each other.
//
// "auto_concurrency": "off" in project settings (falling back to org
// settings) disables the default; any other value keeps it on.
func (o *Orchestrator) autoConcurrency(ctx context.Context, p store.CreateRunParams) (string, bool) {
	prNumber, _ := p.Source["pr_number"].(float64)
	var defaultBranch string
	if p.Event == "push" {
		if proj, err := o.Store.ProjectByID(ctx, p.ProjectID); err == nil {
			defaultBranch = proj.DefaultBranch
		}
	}
	scope, cancel := autoConcurrencyScope(p.Event, p.Ref, int64(prNumber), defaultBranch)
	if scope == "" || !o.autoConcurrencyEnabled(ctx, p.ProjectID) {
		return "", false
	}
	return fmt.Sprintf("auto:%s:%s", p.WorkflowID, scope), cancel
}

// autoConcurrencyScope is the pure decision half of autoConcurrency: which
// runs get a group and whether it cancels in-progress. defaultBranch is
// empty when the project lookup failed — push then serializes (safe side).
func autoConcurrencyScope(event, ref string, prNumber int64, defaultBranch string) (scope string, cancel bool) {
	switch event {
	case "pull_request", "pull_request_target":
		if prNumber == 0 {
			return "", false // malformed source — don't guess a scope
		}
		return fmt.Sprintf("pr:%d", prNumber), true
	case "push":
		if ref == "" {
			return "", false
		}
		// p.Ref arrives as refs/heads/<branch>; DefaultBranch is bare.
		// An empty defaultBranch means the project lookup failed — serialize
		// rather than risk cancelling a deploy mid-flight.
		branch := strings.TrimPrefix(ref, "refs/heads/")
		return "ref:" + ref, defaultBranch != "" && branch != defaultBranch
	default:
		return "", false
	}
}

// autoConcurrencyEnabled resolves the project-then-org "auto_concurrency"
// setting. Only the literal "off" disables — absent or any other value is on.
func (o *Orchestrator) autoConcurrencyEnabled(ctx context.Context, projectID uuid.UUID) bool {
	projSettings, _ := o.Store.ProjectSettings(ctx, projectID)
	if autoConcurrencyOff(projSettings) {
		return false
	}
	proj, err := o.Store.ProjectByID(ctx, projectID)
	if err != nil {
		return true // can't resolve org — default stays on
	}
	orgSettings, _ := o.Store.OrgSettings(ctx, proj.OrgID)
	return !autoConcurrencyOff(orgSettings)
}

func autoConcurrencyOff(raw json.RawMessage) bool {
	var m map[string]any
	if json.Unmarshal(raw, &m) != nil {
		return false
	}
	v, _ := m["auto_concurrency"].(string)
	return v == "off"
}

// MaintenanceStatus exposes the configured retention policy and the last
// hourly sweep timestamps for operator diagnostics (system diagnostics API).
func (o *Orchestrator) MaintenanceStatus() map[string]any {
	if o == nil {
		return map[string]any{}
	}
	last := func(ns ...int64) any {
		for _, n := range ns {
			if n > 0 {
				return time.Unix(n, 0).UTC()
			}
		}
		return nil
	}
	return map[string]any{
		"log_retention":              o.LogRetention.String(),
		"webhook_retention":          o.WebhookRetention.String(),
		"webhook_ignored_retention":  o.WebhookIgnoredRetention.String(),
		"audit_retention":            o.AuditRetention.String(),
		"notify_retention":           o.NotifyRetention.String(),
		"source_retention":           o.SourceRetention.String(),
		"workflow_version_retention": o.WorkflowVersionRetention.String(),
		"test_results_retention":     o.TestResultsRetention.String(),
		"cache_max_age":              o.CacheMaxAge.String(),
		"cache_project_max_bytes":    o.CacheProjectMaxBytes,
		"blob_min_free_percent":      o.BlobMinFreePercent,
		"last_retention_sweep":       last(o.lastRetentionSweepUnix.Load()),
		"last_login_sweep":           last(o.lastLoginSweepUnix.Load()),
	}
}

// sweepSourceBundles reclaims uploaded workspace bundles no recent run
// references. The keep-set comes from run rows; everything else under
// sources/ is cold cache — a fresh upload is one `kern exec` away.
// relieveDiskPressure holds the blob filesystem above BlobMinFreePercent free.
// The per-project cache caps and retention windows bound each store, but not
// their sum against the disk: a full disk fails uploads and the control
// plane's own self-update build. Cache is the one store any job can rebuild,
// so it is evicted, least recently used first across all projects. Artifacts
// and logs keep their retention.
func (o *Orchestrator) relieveDiskPressure(ctx context.Context) {
	u, ok := o.Blobs.(blobs.UsageReporter)
	if !ok {
		return
	}
	free, total, err := u.Usage()
	if err != nil || total == 0 {
		return
	}
	floor := total / 100 * uint64(o.BlobMinFreePercent)
	if free >= floor {
		return
	}
	refs, freed, err := o.Store.EvictCacheLRU(ctx, int64(floor-free))
	if err != nil {
		o.Log.Error("evict cache for disk pressure", zap.Error(err))
		return
	}
	for _, ref := range refs {
		o.deleteBlobIfUnused(ctx, ref)
	}
	if len(refs) > 0 {
		o.Log.Warn("blob disk below free-space floor; evicted least-recently-used cache",
			zap.Uint64("free_bytes", free), zap.Uint64("floor_bytes", floor),
			zap.Int("entries", len(refs)), zap.Int64("freed_bytes", freed))
		return
	}
	if time.Since(o.lastDiskAlarm) > time.Hour {
		o.lastDiskAlarm = time.Now()
		o.Log.Error("blob disk below free-space floor and no cache is left to evict; grow the disk or shorten artifact and log retention",
			zap.Uint64("free_bytes", free), zap.Uint64("floor_bytes", floor))
	}
}

func (o *Orchestrator) sweepSourceBundles(ctx context.Context) {
	keep, err := o.Store.RecentSourceBundleRefs(ctx, o.SourceRetention)
	if err != nil {
		o.Log.Error("sweep source bundles: keep-set", zap.Error(err))
		return
	}
	keys, err := blobs.WithContext(ctx, o.Blobs).List("sources/")
	if err != nil {
		o.Log.Error("sweep source bundles: list", zap.Error(err))
		return
	}
	var dropped int
	for _, key := range keys {
		if keep[key] {
			continue
		}
		if err := blobs.WithContext(ctx, o.Blobs).Delete(key); err == nil {
			dropped++
		}
	}
	if dropped > 0 {
		o.Log.Info("source retention reclaimed bundles", zap.Int("blobs", dropped))
	}
}

// deploymentRunMeta carries promotion/rollback/health-check metadata encoded
// inside workflow_runs.source by the deployment API endpoints. It is only
// applied to the matching target environment job so a multi-environment
// workflow does not tag unrelated deployments.
type deploymentRunMeta struct {
	has       bool
	targetEnv string
	opts      store.DeploymentOptions
}

func parseDeploymentRunMeta(raw json.RawMessage) deploymentRunMeta {
	var m deploymentRunMeta
	if len(raw) == 0 {
		return m
	}
	var src map[string]any
	if json.Unmarshal(raw, &src) != nil {
		return m
	}
	str := func(k string) string {
		if v, ok := src[k].(string); ok {
			return strings.TrimSpace(v)
		}
		return ""
	}
	m.targetEnv = str("deployment_target_env")
	m.opts.PromotedFromEnv = str("promoted_from_env")
	m.opts.HealthURL = str("health_url")
	if id := str("rollback_of"); id != "" {
		if u, err := uuid.Parse(id); err == nil {
			m.opts.RollbackOf = &u
			m.has = true
		}
	}
	if v, ok := src["health_timeout_seconds"]; ok {
		m.opts.HealthTimeoutSeconds = metaInt(v)
	}
	if v, ok := src["health_expected_status"]; ok {
		m.opts.HealthExpectedStatus = metaInt(v)
	}
	if m.targetEnv != "" || m.opts.PromotedFromEnv != "" || m.opts.HealthURL != "" || m.opts.RollbackOf != nil {
		m.has = true
	}
	return m
}

func metaInt(v any) int {
	switch n := v.(type) {
	case float64:
		return int(n)
	case json.Number:
		i, _ := n.Int64()
		return int(i)
	case int:
		return n
	case string:
		i, _ := strconv.Atoi(strings.TrimSpace(n))
		return i
	}
	return 0
}

func (m deploymentRunMeta) forEnvironment(env string) (store.DeploymentOptions, bool) {
	if !m.has {
		return store.DeploymentOptions{}, false
	}
	if m.targetEnv != "" && m.targetEnv != env {
		return store.DeploymentOptions{}, false
	}
	return m.opts, true
}
