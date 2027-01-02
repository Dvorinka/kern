package main

import (
	"context"
	"fmt"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
)

// parseAgeSeconds parses a human duration with d/w support into seconds.
// An empty value returns the supplied default duration in seconds.
func parseAgeSeconds(raw string, def time.Duration) (int64, error) {
	raw = strings.TrimSpace(strings.ToLower(raw))
	if raw == "" {
		return int64(def / time.Second), nil
	}
	var d time.Duration
	switch {
	case strings.HasSuffix(raw, "d"):
		n, err := strconv.ParseFloat(strings.TrimSuffix(raw, "d"), 64)
		if err != nil || n < 0 {
			return 0, fmt.Errorf("invalid duration %q - use e.g. 30d, 72h or 0", raw)
		}
		d = time.Duration(n * float64(24*time.Hour))
	case strings.HasSuffix(raw, "w"):
		n, err := strconv.ParseFloat(strings.TrimSuffix(raw, "w"), 64)
		if err != nil || n < 0 {
			return 0, fmt.Errorf("invalid duration %q - use e.g. 2w, 30d or 72h", raw)
		}
		d = time.Duration(n * float64(7*24*time.Hour))
	default:
		if n, err := strconv.ParseInt(raw, 10, 64); err == nil {
			if n < 0 {
				return 0, fmt.Errorf("duration must not be negative")
			}
			return n, nil
		}
		var err error
		d, err = time.ParseDuration(raw)
		if err != nil || d < 0 {
			return 0, fmt.Errorf("invalid duration %q - use e.g. 30d, 72h or 0", raw)
		}
	}
	return int64(d / time.Second), nil
}

// parseByteSize parses a byte count with optional binary suffix (K/M/G/T,
// with optional iB/B), e.g. 512, 10MB, 2GiB.
func parseByteSize(raw string) (*int64, error) {
	s := strings.ToLower(strings.TrimSpace(raw))
	if s == "" {
		return nil, nil
	}
	mult := int64(1)
	for _, suf := range []struct {
		suffix string
		mult   int64
	}{
		{"tib", 1 << 40}, {"tb", 1 << 40}, {"t", 1 << 40},
		{"gib", 1 << 30}, {"gb", 1 << 30}, {"g", 1 << 30},
		{"mib", 1 << 20}, {"mb", 1 << 20}, {"m", 1 << 20},
		{"kib", 1 << 10}, {"kb", 1 << 10}, {"k", 1 << 10},
		{"b", 1},
	} {
		if strings.HasSuffix(s, suf.suffix) {
			s = strings.TrimSpace(strings.TrimSuffix(s, suf.suffix))
			mult = suf.mult
			break
		}
	}
	n, err := strconv.ParseFloat(s, 64)
	if err != nil || n < 0 {
		return nil, fmt.Errorf("invalid size %q - use bytes or a suffix like 512MB or 2GB", raw)
	}
	v := int64(n * float64(mult))
	return &v, nil
}

func requireDestructiveYes(opts map[string]string, action string) error {
	if opts["yes"] == "true" {
		return nil
	}
	return fmt.Errorf("%s is destructive - preview with --dry-run, then re-run with --yes", action)
}

func projectSlugArg(opts map[string]string, pos []string, c *cli, what string) (string, error) {
	if slug := first(opts["project"], c.project); slug != "" {
		if len(pos) > 0 && pos[0] != slug {
			return pos[0], nil
		}
		return slug, nil
	}
	if len(pos) > 0 && pos[0] != "" {
		return pos[0], nil
	}
	return "", fmt.Errorf("%s required - positional arg, -p/--project, or `kern config set project <slug>`", what)
}

type ProjectDeleteImpactView struct {
	ProjectID        string `json:"project_id"`
	Slug             string `json:"slug"`
	Name             string `json:"name"`
	Archived         bool   `json:"archived"`
	Runs             int    `json:"runs"`
	ActiveRuns       int    `json:"active_runs"`
	Jobs             int    `json:"jobs"`
	Workflows        int    `json:"workflows"`
	WorkflowVersions int    `json:"workflow_versions"`
	Secrets          int    `json:"secrets"`
	Vars             int    `json:"vars"`
	Environments     int    `json:"environments"`
	Deployments      int    `json:"deployments"`
	Invites          int    `json:"invites"`
	Artifacts        int    `json:"artifacts"`
	ArtifactBytes    int64  `json:"artifact_bytes"`
	CacheEntries     int    `json:"cache_entries"`
	CacheBytes       int64  `json:"cache_bytes"`
	Previews         int    `json:"previews"`
	TestResults      int    `json:"test_results"`
	Releases         int    `json:"releases"`
	NotifyDeliveries int    `json:"notify_deliveries"`
	StepLogs         int    `json:"step_logs"`
	StepLogBytes     int64  `json:"step_log_bytes"`
	SourceBundles    int    `json:"source_bundles"`
	BlobRefs         int    `json:"blob_refs"`
}

type projectDeleteResultView struct {
	ProjectDeleteImpactView
	RunsCancelled int `json:"runs_cancelled"`
	JobsCancelled int `json:"jobs_cancelled"`
	BlobsDeleted  int `json:"blobs_deleted"`
	BlobErrors    int `json:"blob_errors"`
}

func printProjectDeleteImpact(v ProjectDeleteImpactView, dryRun bool) {
	prefix := ""
	if dryRun {
		prefix = "dry-run: "
	}
	fmt.Printf("%sproject %s (%s) archived=%v\n", prefix, v.Slug, v.Name, v.Archived)
	fmt.Printf("  runs=%d (active=%d) jobs=%d workflows=%d versions=%d\n", v.Runs, v.ActiveRuns, v.Jobs, v.Workflows, v.WorkflowVersions)
	fmt.Printf("  secrets=%d vars=%d environments=%d deployments=%d invites=%d\n", v.Secrets, v.Vars, v.Environments, v.Deployments, v.Invites)
	fmt.Printf("  artifacts=%d (%s) cache=%d (%s) previews=%d test_results=%d releases=%d notify=%d\n",
		v.Artifacts, humanBytes(v.ArtifactBytes), v.CacheEntries, humanBytes(v.CacheBytes),
		v.Previews, v.TestResults, v.Releases, v.NotifyDeliveries)
	fmt.Printf("  step_logs=%d (%s) source_bundles=%d blob_refs=%d\n",
		v.StepLogs, humanBytes(v.StepLogBytes), v.SourceBundles, v.BlobRefs)
}

func (c *cli) projectDelete(ctx context.Context, rest []string) error {
	opts, pos := parseFlagsEx(rest, []string{"yes", "dry-run"}, "project")
	slug, err := projectSlugArg(opts, pos, c, "project slug")
	if err != nil {
		return err
	}
	escaped := url.PathEscape(slug)
	if opts["dry-run"] == "true" {
		var impact ProjectDeleteImpactView
		if err := c.api().get(ctx, "/projects/"+escaped+"/delete-impact", nil, &impact); err != nil {
			return err
		}
		c.orJSON(map[string]any{
			"action": "project.delete", "project": slug, "dry_run": true, "impact": impact,
		}, func() { printProjectDeleteImpact(impact, true) })
		return nil
	}
	if err := requireDestructiveYes(opts, "deleting project "+slug+" removes its runs, workflows, secrets, vars, environments, artifacts, cache and blobs"); err != nil {
		return err
	}
	var out projectDeleteResultView
	if err := c.api().do(ctx, "DELETE", "/projects/"+escaped, nil, nil, &out); err != nil {
		return err
	}
	c.orJSON(out, func() {
		printProjectDeleteImpact(out.ProjectDeleteImpactView, false)
		fmt.Printf("deleted: runs_cancelled=%d jobs_cancelled=%d blobs_deleted=%d blob_errors=%d\n",
			out.RunsCancelled, out.JobsCancelled, out.BlobsDeleted, out.BlobErrors)
	})
	return nil
}

func (c *cli) projectArchive(ctx context.Context, action string, rest []string) error {
	opts, pos := parseFlagsEx(rest, []string{"yes", "dry-run"}, "project")
	slug, err := projectSlugArg(opts, pos, c, "project slug")
	if err != nil {
		return err
	}
	archived := action == "archive"
	want := "unarchive project " + slug
	if archived {
		want = "archive project " + slug + " (new runs are refused until unarchived)"
	}
	if opts["dry-run"] == "true" {
		preview := map[string]any{"action": "project." + action, "project": slug, "archived": archived}
		c.orJSON(preview, func() { fmt.Printf("dry-run: would %s\n", want) })
		return nil
	}
	if opts["yes"] != "true" {
		return fmt.Errorf("%s changes dispatch availability - preview with --dry-run, then re-run with --yes", want)
	}
	var out map[string]any
	if err := c.api().patch(ctx, "/projects/"+url.PathEscape(slug), map[string]any{"archived": archived}, &out); err != nil {
		return err
	}
	c.orJSON(out, func() { fmt.Printf("project %s archived=%v\n", slug, archived) })
	return nil
}

type projectClearView struct {
	DryRun       bool         `json:"dry_run"`
	Project      string       `json:"project"`
	Runs         runPruneView `json:"runs"`
	CacheEntries cleanupView  `json:"cache_entries"`
	BlobsDeleted int          `json:"blobs_deleted"`
	BlobErrors   int          `json:"blob_errors"`
}

func (c *cli) projectClear(ctx context.Context, rest []string) error {
	opts, pos := parseFlagsEx(rest, []string{"yes", "dry-run"}, "project", "older-than")
	slug, err := projectSlugArg(opts, pos, c, "project slug")
	if err != nil {
		return err
	}
	older, err := parseAgeSeconds(opts["older-than"], 0)
	if err != nil {
		return err
	}
	body := map[string]any{"older_than_seconds": older, "dry_run": opts["dry-run"] == "true"}
	if opts["dry-run"] != "true" {
		if err := requireDestructiveYes(opts, "clearing project "+slug+" deletes terminal runs, artifacts, logs and cache"); err != nil {
			return err
		}
	}
	var out projectClearView
	if err := c.api().post(ctx, "/projects/"+url.PathEscape(slug)+"/clear", body, &out); err != nil {
		return err
	}
	c.orJSON(out, func() {
		prefix := ""
		if out.DryRun {
			prefix = "dry-run: "
		}
		fmt.Printf("%sproject clear %s: runs=%d jobs=%d artifacts=%d cache_entries=%d blobs_deleted=%d\n",
			prefix, slug, out.Runs.Runs, out.Runs.Jobs, out.Runs.Artifacts,
			out.CacheEntries.Entries, out.BlobsDeleted)
	})
	return nil
}

// Runs admin operations ----------------------------------------------------

type runPruneView struct {
	DryRun        bool  `json:"dry_run"`
	Runs          int   `json:"runs"`
	Jobs          int   `json:"jobs"`
	Artifacts     int   `json:"artifacts"`
	ArtifactBytes int64 `json:"artifact_bytes"`
	StepLogs      int   `json:"step_logs"`
	StepLogBytes  int64 `json:"step_log_bytes"`
	SourceBundles int   `json:"source_bundles"`
	Blobs         int   `json:"blobs"`
	BlobsDeleted  int   `json:"blobs_deleted"`
}

func (c *cli) runsPrune(ctx context.Context, rest []string) error {
	opts, pos := parseFlagsEx(rest, []string{"yes", "dry-run"}, "project", "status", "older-than")
	older, err := parseAgeSeconds(opts["older-than"], 30*24*time.Hour)
	if err != nil {
		return err
	}
	project := first(opts["project"], c.project)
	if project == "" && len(pos) > 0 {
		project = pos[0]
	}
	body := map[string]any{
		"project":            project,
		"status":             opts["status"],
		"older_than_seconds": older,
		"dry_run":            opts["dry-run"] == "true",
	}
	if opts["dry-run"] != "true" {
		if err := requireDestructiveYes(opts, "pruning runs deletes terminal runs, artifacts, logs and source blobs"); err != nil {
			return err
		}
	}
	var out runPruneView
	if err := c.api().post(ctx, "/runs/prune", body, &out); err != nil {
		return err
	}
	c.orJSON(out, func() {
		prefix := ""
		if out.DryRun {
			prefix = "dry-run: "
		}
		fmt.Printf("%sruns prune: runs=%d jobs=%d artifacts=%d (%s) step_logs=%d (%s) source_bundles=%d blobs_deleted=%d\n",
			prefix, out.Runs, out.Jobs, out.Artifacts, humanBytes(out.ArtifactBytes),
			out.StepLogs, humanBytes(out.StepLogBytes), out.SourceBundles, out.BlobsDeleted)
	})
	return nil
}

func (c *cli) runsClear(ctx context.Context, rest []string) error {
	opts, pos := parseFlagsEx(rest, []string{"yes", "dry-run"}, "project", "status", "older-than")
	older, err := parseAgeSeconds(opts["older-than"], 0)
	if err != nil {
		return err
	}
	project := first(opts["project"], c.project)
	if project == "" && len(pos) > 0 {
		project = pos[0]
	}
	body := map[string]any{
		"project":            project,
		"status":             opts["status"],
		"older_than_seconds": older,
		"dry_run":            opts["dry-run"] == "true",
	}
	if opts["dry-run"] != "true" {
		if err := requireDestructiveYes(opts, "clearing runs hides matching runs from default lists"); err != nil {
			return err
		}
	}
	var out struct {
		DryRun  bool `json:"dry_run"`
		Cleared int  `json:"cleared"`
	}
	if err := c.api().post(ctx, "/runs/clear", body, &out); err != nil {
		return err
	}
	c.orJSON(out, func() {
		prefix := ""
		if out.DryRun {
			prefix = "dry-run: "
		}
		fmt.Printf("%s%d run(s) would be/are cleared from default lists\n", prefix, out.Cleared)
	})
	return nil
}

func (c *cli) runsDelete(ctx context.Context, rest []string) error {
	opts, pos := parseFlagsEx(rest, []string{"yes", "dry-run"})
	id, err := strarg(pos, 0, "run id")
	if err != nil {
		return err
	}
	if opts["dry-run"] == "true" {
		preview := map[string]any{"action": "run.delete", "run_id": id}
		c.orJSON(preview, func() { fmt.Printf("dry-run: would delete run %s and its jobs, artifacts, logs and blobs\n", id) })
		return nil
	}
	if err := requireDestructiveYes(opts, "deleting run "+id); err != nil {
		return err
	}
	var out runPruneView
	if err := c.api().do(ctx, "DELETE", "/runs/"+url.PathEscape(id), nil, nil, &out); err != nil {
		return err
	}
	c.orJSON(out, func() {
		fmt.Printf("run %s deleted: jobs=%d artifacts=%d blobs_deleted=%d\n", id, out.Jobs, out.Artifacts, out.BlobsDeleted)
	})
	return nil
}

func (c *cli) runsCancelStale(ctx context.Context, rest []string) error {
	opts, pos := parseFlagsEx(rest, []string{"yes", "dry-run"}, "project", "pr", "ref", "status", "older-than")
	project := first(opts["project"], c.project)
	if project == "" && len(pos) > 0 {
		project = pos[0]
	}
	pr := 0
	if raw := opts["pr"]; raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n <= 0 {
			return fmt.Errorf("--pr must be a positive pull request number")
		}
		pr = n
	}
	ref := opts["ref"]
	if project == "" && pr == 0 && ref == "" {
		return fmt.Errorf("pass at least one filter: --project, --pr or --ref (with --yes or --dry-run)")
	}
	older, err := parseAgeSeconds(opts["older-than"], 0)
	if err != nil {
		return err
	}
	body := map[string]any{
		"project": project, "pr": pr, "ref": ref, "status": opts["status"],
		"older_than_seconds": older, "dry_run": opts["dry-run"] == "true",
	}
	if opts["dry-run"] != "true" {
		if err := requireDestructiveYes(opts, "cancelling matching active runs"); err != nil {
			return err
		}
	}
	var out struct {
		DryRun bool `json:"dry_run"`
		Runs   int  `json:"runs"`
		Jobs   int  `json:"jobs"`
	}
	if err := c.api().post(ctx, "/runs/cancel-bulk", body, &out); err != nil {
		return err
	}
	c.orJSON(out, func() {
		prefix := ""
		if out.DryRun {
			prefix = "dry-run: "
		}
		fmt.Printf("%smatching active runs=%d jobs=%d\n", prefix, out.Runs, out.Jobs)
	})
	return nil
}

// Artifact/cache prune -----------------------------------------------------

type cleanupView struct {
	DryRun       bool  `json:"dry_run"`
	Entries      int   `json:"entries"`
	Bytes        int64 `json:"bytes"`
	Blobs        int   `json:"blobs"`
	BlobsDeleted int   `json:"blobs_deleted"`
}

func (c *cli) pruneData(ctx context.Context, label, path string, rest []string) error {
	opts, pos := parseFlagsEx(rest, []string{"yes", "dry-run"}, "project", "older-than")
	older, err := parseAgeSeconds(opts["older-than"], 30*24*time.Hour)
	if err != nil {
		return err
	}
	project := first(opts["project"], c.project)
	if project == "" && len(pos) > 0 {
		project = pos[0]
	}
	body := map[string]any{
		"project":            project,
		"older_than_seconds": older,
		"dry_run":            opts["dry-run"] == "true",
	}
	if opts["dry-run"] != "true" {
		if err := requireDestructiveYes(opts, "pruning "+label+" deletes rows and their blobs"); err != nil {
			return err
		}
	}
	var out cleanupView
	if err := c.api().post(ctx, path, body, &out); err != nil {
		return err
	}
	c.orJSON(out, func() {
		prefix := ""
		if out.DryRun {
			prefix = "dry-run: "
		}
		fmt.Printf("%s%s prune: entries=%d bytes=%s blobs_deleted=%d\n",
			prefix, label, out.Entries, humanBytes(out.Bytes), out.BlobsDeleted)
	})
	return nil
}

// Queue diagnostics --------------------------------------------------------

type queueTotalsView struct {
	QueuedJobs          int `json:"queued_jobs"`
	WaitingJobs         int `json:"waiting_jobs"`
	WaitingApprovalJobs int `json:"waiting_approval_jobs"`
	InProgressJobs      int `json:"in_progress_jobs"`
	QueuedRuns          int `json:"queued_runs"`
	InProgressRuns      int `json:"in_progress_runs"`
	AwaitingApproval    int `json:"awaiting_approval_runs"`
	ActiveRuns          int `json:"active_runs"`
	ProjectsWithQueue   int `json:"projects_with_queue"`
}

type queueProjectView struct {
	ProjectID        string     `json:"project_id"`
	ProjectSlug      string     `json:"project_slug"`
	Queued           int        `json:"queued"`
	Waiting          int        `json:"waiting"`
	WaitingApproval  int        `json:"waiting_approval"`
	InProgress       int        `json:"in_progress"`
	ActiveRuns       int        `json:"active_runs"`
	OldestQueuedAt   *time.Time `json:"oldest_queued_at"`
	OldestAgeSeconds int64      `json:"oldest_age_seconds"`
}

type queueWorkflowView struct {
	ProjectSlug      string     `json:"project_slug"`
	WorkflowID       string     `json:"workflow_id"`
	WorkflowName     string     `json:"workflow_name"`
	WorkflowPath     string     `json:"workflow_path"`
	Queued           int        `json:"queued"`
	Waiting          int        `json:"waiting"`
	WaitingApproval  int        `json:"waiting_approval"`
	InProgress       int        `json:"in_progress"`
	ActiveRuns       int        `json:"active_runs"`
	OldestQueuedAt   *time.Time `json:"oldest_queued_at"`
	OldestAgeSeconds int64      `json:"oldest_age_seconds"`
}

type queueStatusView struct {
	Kind   string `json:"kind"`
	Status string `json:"status"`
	Count  int    `json:"count"`
}

type queueJobView struct {
	ID             string     `json:"id"`
	RunID          string     `json:"run_id"`
	RunNumber      int        `json:"run_number"`
	RunStatus      string     `json:"run_status"`
	ProjectSlug    string     `json:"project_slug"`
	WorkflowName   string     `json:"workflow_name"`
	WorkflowPath   string     `json:"workflow_path"`
	JobKey         string     `json:"job_key"`
	Name           string     `json:"name"`
	Status         string     `json:"status"`
	Needs          []string   `json:"needs"`
	RunsOn         []string   `json:"runs_on"`
	Priority       int        `json:"priority"`
	QueuedAt       time.Time  `json:"queued_at"`
	AgeSeconds     int64      `json:"age_seconds"`
	LeaseExpiresAt *time.Time `json:"lease_expires_at"`
	QueueReason    string     `json:"queue_reason"`
	StuckReason    string     `json:"stuck_reason"`
	PausedMatches  int        `json:"paused_matches"`
}

type queueRunnerStateView struct {
	ID           string `json:"id"`
	Name         string `json:"name"`
	Status       string `json:"status"`
	Draining     bool   `json:"draining"`
	DrainReason  string `json:"drain_reason"`
	ClaimsPaused string `json:"claims_paused"`
	Concurrency  int    `json:"concurrency"`
}

type queueRunnersView struct {
	Total        int                    `json:"total"`
	Online       int                    `json:"online"`
	Offline      int                    `json:"offline"`
	Draining     int                    `json:"draining"`
	ClaimsPaused int                    `json:"claims_paused"`
	OnlineSlots  int                    `json:"online_slots"`
	Paused       []queueRunnerStateView `json:"paused"`
}

type queueSummaryView struct {
	GeneratedAt     time.Time           `json:"generated_at"`
	Totals          queueTotalsView     `json:"totals"`
	ByProject       []queueProjectView  `json:"by_project"`
	ByWorkflow      []queueWorkflowView `json:"by_workflow"`
	ByStatus        []queueStatusView   `json:"by_status"`
	Oldest          []queueJobView      `json:"oldest"`
	Waiting         []queueJobView      `json:"waiting"`
	Stuck           []queueJobView      `json:"stuck"`
	Unmatched       []queueJobView      `json:"unmatched"`
	Runners         queueRunnersView    `json:"runners"`
	UnmatchedQueued int                 `json:"unmatched_queued_jobs"`
}

func queueJobRows(list []queueJobView) [][]string {
	rows := make([][]string, 0, len(list))
	for _, q := range list {
		age := q.AgeSeconds
		ageStr := fmt.Sprintf("%ds", age)
		if age >= 60 {
			ageStr = fmt.Sprintf("%dm", age/60)
		}
		reason := q.QueueReason
		if reason == "" {
			reason = q.StuckReason
		}
		if reason == "-" {
			reason = ""
		}
		rows = append(rows, []string{
			shortID(q.ID), q.ProjectSlug, q.WorkflowName, q.Name, q.Status, ageStr, reason,
		})
	}
	return rows
}

func printQueueSummary(v queueSummaryView) {
	t := v.Totals
	fmt.Printf("queue: %d queued · %d waiting · %d waiting-approval · %d running · %d active runs across %d project(s)\n",
		t.QueuedJobs, t.WaitingJobs, t.WaitingApprovalJobs, t.InProgressJobs, t.ActiveRuns, t.ProjectsWithQueue)
	fmt.Printf("runs:  queued=%d in_progress=%d awaiting_approval=%d · unmatched_queued=%d\n",
		t.QueuedRuns, t.InProgressRuns, t.AwaitingApproval, v.UnmatchedQueued)
	fmt.Printf("runners: %d total · %d online (%d slots) · %d draining · %d offline · %d claims paused\n",
		v.Runners.Total, v.Runners.Online, v.Runners.OnlineSlots, v.Runners.Draining,
		v.Runners.Offline, v.Runners.ClaimsPaused)
	if len(v.ByProject) > 0 {
		rows := make([][]string, 0, len(v.ByProject))
		for _, p := range v.ByProject {
			rows = append(rows, []string{
				p.ProjectSlug, fmt.Sprintf("%d", p.Queued), fmt.Sprintf("%d", p.Waiting),
				fmt.Sprintf("%d", p.WaitingApproval), fmt.Sprintf("%d", p.InProgress),
				fmt.Sprintf("%d", p.ActiveRuns), fmt.Sprintf("%dm", p.OldestAgeSeconds/60),
			})
		}
		table([]string{"PROJECT", "QUEUED", "WAITING", "APPROVAL", "RUNNING", "ACTIVE RUNS", "OLDEST"}, rows)
	}
	if len(v.ByWorkflow) > 0 {
		rows := make([][]string, 0, len(v.ByWorkflow))
		for _, w := range v.ByWorkflow {
			rows = append(rows, []string{
				w.ProjectSlug, w.WorkflowName, fmt.Sprintf("%d", w.Queued),
				fmt.Sprintf("%d", w.Waiting), fmt.Sprintf("%d", w.WaitingApproval),
				fmt.Sprintf("%d", w.InProgress), fmt.Sprintf("%dm", w.OldestAgeSeconds/60),
			})
		}
		table([]string{"PROJECT", "WORKFLOW", "QUEUED", "WAITING", "APPROVAL", "RUNNING", "OLDEST"}, rows)
	}
	if len(v.ByStatus) > 0 {
		rows := make([][]string, 0, len(v.ByStatus))
		for _, s := range v.ByStatus {
			rows = append(rows, []string{s.Kind, s.Status, fmt.Sprintf("%d", s.Count)})
		}
		table([]string{"KIND", "STATUS", "COUNT"}, rows)
	}
	if len(v.Oldest) > 0 {
		fmt.Println("\noldest queued:")
		table([]string{"JOB", "PROJECT", "WORKFLOW", "NAME", "STATUS", "AGE", "REASON"}, queueJobRows(v.Oldest))
	}
	if len(v.Waiting) > 0 {
		fmt.Println("\nwaiting / waiting-approval:")
		table([]string{"JOB", "PROJECT", "WORKFLOW", "NAME", "STATUS", "AGE", "REASON"}, queueJobRows(v.Waiting))
	}
	if len(v.Stuck) > 0 {
		fmt.Println("\nstuck:")
		table([]string{"JOB", "PROJECT", "WORKFLOW", "NAME", "STATUS", "AGE", "REASON"}, queueJobRows(v.Stuck))
	}
	if len(v.Unmatched) > 0 {
		fmt.Println("\nunmatched (no open runner match):")
		table([]string{"JOB", "PROJECT", "WORKFLOW", "NAME", "STATUS", "AGE", "REASON"}, queueJobRows(v.Unmatched))
	}
	if len(v.Runners.Paused) > 0 {
		fmt.Println("\nunavailable/paused runners:")
		rows := make([][]string, 0, len(v.Runners.Paused))
		for _, r := range v.Runners.Paused {
			state := r.Status
			if r.Draining {
				state = "draining"
				if r.DrainReason != "" {
					state += "(" + r.DrainReason + ")"
				}
			}
			rows = append(rows, []string{r.Name, state, r.ClaimsPaused, fmt.Sprintf("%d", r.Concurrency)})
		}
		table([]string{"RUNNER", "STATE", "CLAIMS PAUSED", "CONCURRENCY"}, rows)
	}
}

func (c *cli) fetchQueueSummary(ctx context.Context, project string) (queueSummaryView, error) {
	q := url.Values{}
	if project != "" {
		q.Set("project", project)
	}
	var out queueSummaryView
	err := c.api().get(ctx, "/queue/summary", q, &out)
	return out, err
}

func (c *cli) cmdQueue(ctx context.Context, args []string) error {
	if err := c.requireAuth(); err != nil {
		return err
	}
	if len(args) == 0 {
		args = []string{"summary"}
	}
	sub := args[0]
	opts, pos := parseFlagsEx(args[1:], []string{"yes", "dry-run"}, "project")
	project := first(opts["project"], c.project)
	if project == "" && len(pos) > 0 {
		project = pos[0]
	}
	switch sub {
	case "summary", "status", "ls", "list":
		sum, err := c.fetchQueueSummary(ctx, project)
		if err != nil {
			return err
		}
		c.orJSON(sum, func() { printQueueSummary(sum) })
	case "oldest", "waiting", "stuck", "unmatched":
		sum, err := c.fetchQueueSummary(ctx, project)
		if err != nil {
			return err
		}
		var list []queueJobView
		switch sub {
		case "oldest":
			list = sum.Oldest
		case "waiting":
			list = sum.Waiting
		case "stuck":
			list = sum.Stuck
		case "unmatched":
			list = sum.Unmatched
		}
		c.orJSON(list, func() {
			if len(list) == 0 {
				fmt.Println("no", sub, "jobs")
				return
			}
			table([]string{"JOB", "PROJECT", "WORKFLOW", "NAME", "STATUS", "AGE", "REASON"}, queueJobRows(list))
		})
	case "runners":
		sum, err := c.fetchQueueSummary(ctx, project)
		if err != nil {
			return err
		}
		c.orJSON(sum.Runners, func() {
			fmt.Printf("runners: %d total · %d online (%d slots) · %d draining · %d offline · %d claims paused\n",
				sum.Runners.Total, sum.Runners.Online, sum.Runners.OnlineSlots,
				sum.Runners.Draining, sum.Runners.Offline, sum.Runners.ClaimsPaused)
			rows := [][]string{}
			for _, r := range sum.Runners.Paused {
				state := r.Status
				if r.Draining {
					state = "draining"
					if r.DrainReason != "" {
						state += "(" + r.DrainReason + ")"
					}
				}
				rows = append(rows, []string{r.Name, state, r.ClaimsPaused, fmt.Sprintf("%d", r.Concurrency)})
			}
			table([]string{"RUNNER", "STATE", "CLAIMS PAUSED", "CONCURRENCY"}, rows)
		})
	case "cleanup":
		body := map[string]any{"dry_run": opts["dry-run"] == "true"}
		if opts["dry-run"] != "true" {
			if err := requireDestructiveYes(opts, "cancelling orphaned queued jobs"); err != nil {
				return err
			}
		}
		var out struct {
			DryRun        bool  `json:"dry_run"`
			CancelledJobs int64 `json:"cancelled_jobs"`
		}
		if err := c.api().post(ctx, "/queue/cleanup", body, &out); err != nil {
			return err
		}
		c.orJSON(out, func() {
			prefix := ""
			if out.DryRun {
				prefix = "dry-run: "
			}
			fmt.Printf("%s%o orphaned queued job(s) would be/are cancelled\n", prefix, out.CancelledJobs)
		})
	default:
		return fmt.Errorf("unknown queue subcommand %q - try summary|oldest|waiting|stuck|unmatched|runners|cleanup", sub)
	}
	return nil
}

// System diagnostics and maintenance ---------------------------------------

type tableStatView struct {
	Table           string     `json:"table"`
	TotalBytes      int64      `json:"total_bytes"`
	TableBytes      int64      `json:"table_bytes"`
	IndexBytes      int64      `json:"index_bytes"`
	LiveTuples      int64      `json:"live_tuples"`
	DeadTuples      int64      `json:"dead_tuples"`
	SeqScans        int64      `json:"seq_scans"`
	SeqTupRead      int64      `json:"seq_tup_read"`
	LastVacuum      *time.Time `json:"last_vacuum"`
	LastAutovacuum  *time.Time `json:"last_autovacuum"`
	LastAnalyze     *time.Time `json:"last_analyze"`
	LastAutoanalyze *time.Time `json:"last_autoanalyze"`
}

type systemDiagnosticsView struct {
	GeneratedAt         time.Time         `json:"generated_at"`
	DatabaseBytes       int64             `json:"database_bytes"`
	Tables              []tableStatView   `json:"tables"`
	OrgRowCounts        map[string]int64  `json:"org_row_counts"`
	Storage             map[string]any    `json:"storage"`
	BlobStore           map[string]any    `json:"blob_store"`
	Retention           map[string]any    `json:"retention"`
	QueueWaitP95Seconds float64           `json:"queue_wait_p95_seconds"`
	Queue               *queueSummaryView `json:"queue"`
}

func anyInt64(m map[string]any, key string) int64 {
	return toInt64(m[key])
}

func printSystemDiagnostics(v systemDiagnosticsView) {
	fmt.Printf("database: %s · generated %s\n", humanBytes(v.DatabaseBytes), v.GeneratedAt.Format(time.RFC3339))
	if len(v.Tables) > 0 {
		rows := make([][]string, 0, len(v.Tables))
		for _, t := range v.Tables {
			rows = append(rows, []string{
				t.Table, humanBytes(t.TotalBytes), humanBytes(t.IndexBytes),
				fmt.Sprintf("%d", t.LiveTuples), fmt.Sprintf("%d", t.DeadTuples),
				fmt.Sprintf("%d", t.SeqScans), fmt.Sprintf("%d", t.SeqTupRead),
			})
		}
		table([]string{"TABLE", "SIZE", "INDEXES", "LIVE", "DEAD", "SEQ SCANS", "SEQ TUP READ"}, rows)
	}
	if len(v.OrgRowCounts) > 0 {
		keys := make([]string, 0, len(v.OrgRowCounts))
		for k := range v.OrgRowCounts {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		rows := make([][]string, 0, len(keys))
		for _, k := range keys {
			rows = append(rows, []string{k, fmt.Sprintf("%d", v.OrgRowCounts[k])})
		}
		fmt.Println("\norg row counts:")
		table([]string{"TABLE", "ROWS"}, rows)
	}
	if len(v.Storage) > 0 {
		fmt.Printf("\nstorage: artifacts=%d (%s) cache=%d (%s) step_logs=%d (%s) runs=%d jobs=%d versions=%d webhooks=%d\n",
			anyInt64(v.Storage, "artifact_count"), humanBytes(anyInt64(v.Storage, "artifact_bytes")),
			anyInt64(v.Storage, "cache_count"), humanBytes(anyInt64(v.Storage, "cache_bytes")),
			anyInt64(v.Storage, "step_log_count"), humanBytes(anyInt64(v.Storage, "step_log_bytes")),
			anyInt64(v.Storage, "run_count"), anyInt64(v.Storage, "job_count"),
			anyInt64(v.Storage, "workflow_version_count"), anyInt64(v.Storage, "webhook_delivery_count"))
	}
	if len(v.BlobStore) > 0 {
		if free, ok := v.BlobStore["free_bytes"]; ok {
			fmt.Printf("blob disk: %v free of %v (%v used) floor=%v%%\n",
				humanBytes(toInt64(free)), humanBytes(toInt64(v.BlobStore["total_bytes"])),
				humanBytes(toInt64(v.BlobStore["used_bytes"])), v.BlobStore["min_free_percent"])
		} else if backend, ok := v.BlobStore["backend"]; ok {
			fmt.Printf("blob store: %v\n", backend)
		}
	}
	if len(v.Retention) > 0 {
		fmt.Printf("retention: log=%v webhook=%v workflow_versions=%v audit=%v notify=%v source=%v test_results=%v last_sweep=%v\n",
			v.Retention["log_retention"], v.Retention["webhook_retention"],
			v.Retention["workflow_version_retention"], v.Retention["audit_retention"],
			v.Retention["notify_retention"], v.Retention["source_retention"],
			v.Retention["test_results_retention"], v.Retention["last_retention_sweep"])
	}
	fmt.Printf("queue wait p95 (24h): %.0fs\n", v.QueueWaitP95Seconds)
	if v.Queue != nil {
		printQueueSummary(*v.Queue)
	}
}

func toInt64(v any) int64 {
	switch n := v.(type) {
	case float64:
		return int64(n)
	case int64:
		return n
	case int:
		return int64(n)
	}
	return 0
}

func (c *cli) cmdSystem(ctx context.Context, args []string) error {
	if err := c.requireAuth(); err != nil {
		return err
	}
	if len(args) == 0 {
		args = []string{"diagnostics"}
	}
	sub := args[0]
	switch sub {
	case "diagnostics", "storage", "status":
		var out systemDiagnosticsView
		if err := c.api().get(ctx, "/system/diagnostics", nil, &out); err != nil {
			return err
		}
		c.orJSON(out, func() { printSystemDiagnostics(out) })
	case "maintenance", "vacuum", "analyze", "prune":
		action := sub
		rest := args[1:]
		if sub == "maintenance" {
			if len(rest) == 0 {
				return fmt.Errorf("usage: kern system maintenance <vacuum|analyze|prune> [flags]")
			}
			action, rest = rest[0], rest[1:]
		}
		switch action {
		case "vacuum", "analyze", "prune":
		default:
			return fmt.Errorf("unknown maintenance action %q - use vacuum|analyze|prune", action)
		}
		opts, _ := parseFlagsEx(rest, []string{"yes", "dry-run"}, "tables", "target", "project", "status", "older-than")
		body := map[string]any{"action": action, "dry_run": opts["dry-run"] == "true"}
		if opts["tables"] != "" {
			body["tables"] = splitCSV(opts["tables"])
		}
		if opts["target"] != "" {
			body["target"] = opts["target"]
		}
		if p := first(opts["project"], c.project); p != "" {
			body["project"] = p
		}
		if opts["status"] != "" {
			body["status"] = opts["status"]
		}
		if action == "prune" {
			older, err := parseAgeSeconds(opts["older-than"], 30*24*time.Hour)
			if err != nil {
				return err
			}
			body["older_than_seconds"] = older
			if opts["target"] == "" {
				return fmt.Errorf("--target is required for prune (runs|artifacts|cache|step_logs|workflow_versions|webhook_deliveries|notify_deliveries|audit_events|test_results)")
			}
		}
		if opts["dry-run"] != "true" {
			if err := requireDestructiveYes(opts, "running system maintenance "+action); err != nil {
				return err
			}
		}
		var out map[string]any
		if err := c.api().post(ctx, "/system/maintenance", body, &out); err != nil {
			return err
		}
		c.orJSON(out, func() {
			prefix := ""
			if opts["dry-run"] == "true" {
				prefix = "dry-run: "
			}
			if action == "vacuum" || action == "analyze" {
				n := 0
				if list, ok := out["statements"].([]any); ok {
					n = len(list)
				}
				fmt.Printf("%s%s: %d table(s) planned/executed\n", prefix, action, n)
				return
			}
			res := map[string]any{}
			if m, ok := out["result"].(map[string]any); ok {
				res = m
			}
			fmt.Printf("%sprune %v: result=%v blobs_deleted=%v\n", prefix, out["target"], res, out["blobs_deleted"])
		})
	case "rekey":
		opts, _ := parseFlagsEx(args[1:], []string{"yes", "dry-run"})
		dryRun := opts["dry-run"] == "true"
		if !dryRun {
			if err := requireDestructiveYes(opts, "re-encrypting org secrets and credentials under the primary master key"); err != nil {
				return err
			}
		}
		var out map[string]any
		if err := c.api().post(ctx, "/system/rekey", map[string]any{"dry_run": dryRun}, &out); err != nil {
			return err
		}
		c.orJSON(out, func() {
			prefix := ""
			if dryRun {
				prefix = "dry-run: "
			}
			fmt.Printf("%srekey: total=%d secrets=%d/%d org_settings=%d/%d project_settings=%d/%d github_apps=%d/%d\n",
				prefix,
				toInt64(out["total_rekeyed"]),
				toInt64(out["secrets_rekeyed"]), toInt64(out["secrets_checked"]),
				toInt64(out["org_settings_rekeyed"]), toInt64(out["org_settings_checked"]),
				toInt64(out["project_settings_rekeyed"]), toInt64(out["project_settings_checked"]),
				toInt64(out["github_apps_rekeyed"]), toInt64(out["github_apps_checked"]),
			)
		})
	default:
		return fmt.Errorf("unknown system subcommand %q - try diagnostics|storage|maintenance|rekey", sub)
	}
	return nil
}
