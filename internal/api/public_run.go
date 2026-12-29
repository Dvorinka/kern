package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"go.uber.org/zap"

	"github.com/dvorinka/kern/internal/github"
	"github.com/dvorinka/kern/internal/store"
)

// getPublicRun serves a reduced run view with no session. The org setting
// public_ci must be "on"; otherwise the response is the same 404 as a missing
// run. Logs, env, scripts, and step specs stay on the authenticated route.
func (s *Server) getPublicRun(c *gin.Context) {
	// Strict UUID only: prefix resolution would leak run-id existence and
	// ambiguity for orgs with public_ci disabled, and public links always
	// carry the full id anyway (#368).
	id, err := uuid.Parse(c.Param("id"))
	if err != nil {
		fail(c, http.StatusNotFound, "not_found", "resource not found")
		return
	}
	run, err := s.Store.Run(c.Request.Context(), id)
	if err != nil {
		s.internalError(c, err)
		return
	}
	if !s.publicCIEnabled(c.Request.Context(), run.ProjectID) {
		fail(c, http.StatusNotFound, "not_found", "resource not found")
		return
	}
	jobs, err := s.Store.JobsForRun(c.Request.Context(), run.ID)
	if err != nil {
		s.internalError(c, err)
		return
	}
	med, _ := s.Store.StepMedians(c.Request.Context(), run.WorkflowID)
	view, pjobs := publicView(run, jobs, med)
	c.JSON(http.StatusOK, gin.H{"run": view, "jobs": pjobs})
}

func (s *Server) publicCIEnabled(ctx context.Context, projectID uuid.UUID) bool {
	if s.Store == nil {
		return false
	}
	orgID, err := s.Store.ProjectOrg(ctx, projectID)
	if err != nil {
		return false
	}
	raw, err := s.Store.OrgSettings(ctx, orgID)
	if err != nil {
		return false
	}
	return settingsValue(raw, "public_ci", "off") == "on"
}

// runPageURL is the page GitHub should open for this run. Public links are
// used only while the org toggle is on.
func (s *Server) runPageURL(ctx context.Context, run store.Run) string {
	return s.Cfg.PublicBaseURL + runPagePath(s.publicCIEnabled(ctx, run.ProjectID), run.ID.String())
}

func runPagePath(public bool, id string) string {
	if public {
		return "/ci/" + id
	}
	return "/runs/" + id
}

// runLogURL is the direct, access-controlled KERN log link: the run page with
// the failing job/step preselected. It always uses /runs/:id (session auth)
// even when public_ci is on, because logs never move to the public surface.
func (s *Server) runLogURL(run store.Run, jobKey string, step int) string {
	if s == nil || s.Cfg == nil || run.ID == uuid.Nil {
		return ""
	}
	u := strings.TrimRight(s.Cfg.PublicBaseURL, "/") + "/runs/" + run.ID.String()
	q := url.Values{}
	if jobKey != "" {
		q.Set("job", jobKey)
	}
	if step > 0 {
		q.Set("step", strconv.Itoa(step))
	}
	if enc := q.Encode(); enc != "" {
		u += "?" + enc
	}
	return u
}

// failureLogURL is the direct authenticated log link for the last failed
// step, or the run page when the failure happened before any step ran.
func (s *Server) failureLogURL(run store.Run, jobs []store.Job) string {
	if job, st, ok := lastFailedStep(jobs); ok {
		return s.runLogURL(run, jobLabelOf(job), st.Number)
	}
	return s.runLogURL(run, "", 0)
}

// jobLabelOf picks the identifier the dashboard and runs-on use for a job.
func jobLabelOf(j store.Job) string {
	if k := strings.TrimSpace(j.JobKey); k != "" {
		return k
	}
	if k := strings.TrimSpace(j.Key); k != "" {
		return k
	}
	return strings.TrimSpace(j.Name)
}

// jobDisplayName is the human-facing job name for check output.
func jobDisplayName(j store.Job) string {
	if n := strings.TrimSpace(j.Name); n != "" {
		return n
	}
	return jobLabelOf(j)
}

// lastFailedStep returns the final failed/timed-out step in job order, used
// for check summaries, status descriptions and direct log links.
func lastFailedStep(jobs []store.Job) (store.Job, store.Step, bool) {
	var gotJob store.Job
	var gotStep store.Step
	found := false
	for _, j := range jobs {
		for _, st := range j.Steps {
			if st.Conclusion != "failure" && st.Conclusion != "timed_out" {
				continue
			}
			gotJob, gotStep, found = j, st, true
		}
	}
	return gotJob, gotStep, found
}

// truncateRunes bounds a string for GitHub's 140-character commit-status
// description without splitting a UTF-8 rune.
func truncateRunes(s string, max int) string {
	if max <= 0 || len([]rune(s)) <= max {
		return s
	}
	r := []rune(s)
	if max <= 3 {
		return string(r[:max])
	}
	return string(r[:max-3]) + "..."
}

type publicRun struct {
	ID          string     `json:"id"`
	Number      int        `json:"run_number"`
	Workflow    string     `json:"workflow_name"`
	Event       string     `json:"event"`
	Ref         string     `json:"ref"`
	SHA         string     `json:"sha"`
	Commit      string     `json:"commit_message"`
	Actor       string     `json:"actor,omitempty"`
	Status      string     `json:"status"`
	Conclusion  string     `json:"conclusion"`
	Project     string     `json:"project_slug"`
	StartedAt   *time.Time `json:"started_at"`
	CompletedAt *time.Time `json:"completed_at"`
}

type publicJob struct {
	Name        string       `json:"name"`
	Status      string       `json:"status"`
	Conclusion  string       `json:"conclusion"`
	StartedAt   *time.Time   `json:"started_at"`
	CompletedAt *time.Time   `json:"completed_at"`
	Steps       []publicStep `json:"steps"`
	// Live progress for agents watching the public run endpoint (#331):
	// which step is running, how long the job sat in queue, and a median-
	// history ETA for the rest of the lane (#335).
	CurrentStep      string `json:"current_step,omitempty"`
	StepNumber       int    `json:"step_number,omitempty"`
	StepCount        int    `json:"step_count,omitempty"`
	QueueWaitSeconds int64  `json:"queue_wait_seconds,omitempty"`
	ETASeconds       int64  `json:"eta_seconds,omitempty"`
}

type publicStep struct {
	Number      int        `json:"number"`
	Name        string     `json:"name"`
	Status      string     `json:"status"`
	Conclusion  string     `json:"conclusion"`
	StartedAt   *time.Time `json:"started_at"`
	CompletedAt *time.Time `json:"completed_at"`
	// Diagnosis exposes the KERN-authored parts of the step's failure
	// diagnosis — kind, summary and suggestion. The detail field carries log
	// content and stays private.
	Diagnosis *publicDiagnosis `json:"diagnosis,omitempty"`
}

type publicDiagnosis struct {
	Kind       string `json:"kind"`
	Summary    string `json:"summary"`
	Suggestion string `json:"suggestion"`
}

func publicView(run store.Run, jobs []store.Job, med map[string]map[string]float64) (publicRun, []publicJob) {
	msg := run.CommitMessage
	if i := strings.IndexByte(msg, '\n'); i >= 0 {
		msg = msg[:i]
	}
	actor := run.Actor
	if strings.Contains(actor, "@") {
		actor = ""
	}
	view := publicRun{
		ID: run.ID.String(), Number: run.RunNumber, Workflow: run.WorkflowName,
		Event: run.Event, Ref: run.Ref, SHA: run.SHA, Commit: msg, Actor: actor,
		Status: run.Status, Conclusion: run.Conclusion, Project: run.ProjectSlug,
		StartedAt: run.StartedAt, CompletedAt: run.CompletedAt,
	}
	out := make([]publicJob, 0, len(jobs))
	for _, j := range jobs {
		pj := publicJob{
			Name: j.Name, Status: j.Status, Conclusion: j.Conclusion,
			StartedAt: j.StartedAt, CompletedAt: j.CompletedAt,
			Steps: make([]publicStep, 0, len(j.Steps)),
		}
		for _, st := range j.Steps {
			pj.Steps = append(pj.Steps, publicStep{
				Number: st.Number, Name: st.Name, Status: st.Status, Conclusion: st.Conclusion,
				StartedAt: st.StartedAt, CompletedAt: st.CompletedAt,
				Diagnosis: publicDiagnosisOf(st.Diagnosis),
			})
		}
		p := jobProgress(j, med[j.JobKey], time.Now())
		pj.CurrentStep = p.current
		pj.StepNumber = p.num
		pj.StepCount = len(j.Steps)
		pj.QueueWaitSeconds = p.queueWait
		if p.eta >= 0 {
			pj.ETASeconds = p.eta
		}
		out = append(out, pj)
	}
	return view, out
}

// progress is one job's live position, shared by the check-run narrative
// and the public run JSON (#331).
type progress struct {
	current   string // name of the running step ("" when none)
	num       int    // 1-based index of the current step
	done      int    // steps already finished
	queueWait int64  // seconds from queue to claim (or to now, still queued)
	eta       int64  // seconds remaining from median history; -1 = unknown
}

// jobProgress derives a job's live position from its stored steps. The ETA
// sums each unfinished step's median duration — the running step's median
// minus its elapsed time — from the workflow's recent history (#335). A
// step with no history falls back to the median of the job's known
// medians; a job with no history at all reports eta -1.
func jobProgress(j store.Job, med map[string]float64, now time.Time) progress {
	var p progress
	p.eta = -1
	if j.StartedAt != nil {
		p.queueWait = int64(j.StartedAt.Sub(j.QueuedAt).Seconds())
	} else if j.Status == "queued" || j.Status == "waiting" {
		p.queueWait = int64(now.Sub(j.QueuedAt).Seconds())
	}
	if len(j.Steps) == 0 {
		return p
	}
	// Fallback per-step median = median of this job's known medians, so a
	// newly added step still prices into the estimate.
	var vals []float64
	for _, st := range j.Steps {
		if m, ok := med[st.Name]; ok {
			vals = append(vals, m)
		}
	}
	fallback := float64(-1)
	if len(vals) > 0 {
		sort.Float64s(vals)
		fallback = vals[len(vals)/2]
	}
	for i, st := range j.Steps {
		switch st.Status {
		case "completed", "skipped", "cancelled":
			p.done++
			continue
		}
		m, ok := med[st.Name]
		if !ok {
			m = fallback
		}
		if st.Status == "running" {
			if p.current == "" {
				p.current = st.Name
				p.num = i + 1
			}
			if st.StartedAt != nil && m >= 0 {
				rem := m - now.Sub(*st.StartedAt).Seconds()
				if rem < 0 {
					rem = 0
				}
				if p.eta < 0 {
					p.eta = 0
				}
				p.eta += int64(rem)
			}
			continue
		}
		// queued/pending step — full median ahead of it.
		if m >= 0 {
			if p.eta < 0 {
				p.eta = 0
			}
			p.eta += int64(m)
		}
	}
	if p.current == "" {
		for i, st := range j.Steps {
			if st.Status == "queued" {
				p.current = st.Name + " (pending)"
				p.num = i + 1
				break
			}
		}
	}
	return p
}

// fmtSeconds renders a duration for check text: "45s", "3m", "1h12m".
func fmtSeconds(n int64) string {
	d := time.Duration(n) * time.Second
	if d < time.Minute {
		return fmt.Sprintf("%ds", n)
	}
	if d < time.Hour {
		return fmt.Sprintf("%dm%ds", int64(d.Minutes()), n%60)
	}
	return fmt.Sprintf("%dh%dm", int64(d.Hours()), int64(d.Minutes())%60)
}

// publicDiagnosisOf trims a stored step diagnosis to the fields safe for an
// unauthenticated page.
func publicDiagnosisOf(raw json.RawMessage) *publicDiagnosis {
	if len(raw) == 0 {
		return nil
	}
	var d struct {
		Kind       string `json:"kind"`
		Summary    string `json:"summary"`
		Suggestion string `json:"suggestion"`
	}
	if json.Unmarshal(raw, &d) != nil || d.Kind == "" {
		return nil
	}
	return &publicDiagnosis{Kind: d.Kind, Summary: d.Summary, Suggestion: d.Suggestion}
}

// postJobCheck upserts one check run for a single workflow job — the per-job
// granularity GitHub renders on a pull request (#180). The check name mirrors
// GitHub's "workflow / job" shape; ExternalID scopes it to run+job so a rerun
// never rewrites a sibling run's job check. Failures are logged, never
// propagated — a status post must not undo the state transition that
// triggered it.
func (s *Server) postJobCheck(ctx context.Context, run store.Run, job store.Job, state string) {
	var src map[string]any
	_ = json.Unmarshal(run.Source, &src)
	repo, _ := src["repo_full_name"].(string)
	if repo == "" || run.SHA == "" || shouldSkipGitHubRun(run, src) {
		return
	}
	unlock := s.lockJobCheck(job.ID)
	defer unlock()
	if s.isGHSkipped("check", repo, run.SHA) {
		return
	}
	cl, err := s.githubClientForOrg(ctx, run.OrgID, repo)
	if err != nil {
		if s.noteGHFailure("github-client", repo, err) {
			s.Log.Warn("github client", zap.String("repo", repo), zap.Error(err))
		}
		return
	}
	status, conclusion := jobCheck(state, job)
	name := job.Name
	if name == "" {
		name = job.Key
	}
	failed := status == "completed" && (conclusion == "failure" || conclusion == "timed_out")
	if failed && len(job.Steps) == 0 && s.Store != nil {
		if steps, serr := s.Store.StepsForJob(ctx, job.ID); serr == nil {
			job.Steps = steps
		}
	}
	detailsURL := s.runPageURL(ctx, run)
	logURL := s.runLogURL(run, jobLabelOf(job), 0)
	var text string
	if failed {
		text = s.checkLogExcerpt(ctx, run, []store.Job{job})
	}
	summary, title := jobCheckNarrative(ctx, s, run, job, name, status, conclusion)
	if failed {
		if fj, st, ok := lastFailedStep([]store.Job{job}); ok {
			title = truncateRunes(name+": "+conclusion+" - "+st.Name, 120)
			logURL = s.runLogURL(run, jobLabelOf(fj), st.Number)
			summary += failureSummaryBlock(fj, st, logURL)
		} else if msg := strings.TrimSpace(job.Error); msg != "" {
			summary += jobErrorSummaryBlock(msg, logURL)
		}
	}
	check := github.CheckRun{
		Name: "kern/" + run.WorkflowName + " / " + name, HeadSHA: run.SHA,
		Status: status, Conclusion: conclusion,
		DetailsURL: detailsURL,
		ExternalID: run.ID.String() + "/" + job.Key,
		Title:      title, Summary: summary, Text: text,
		StartedAt: job.StartedAt, CompletedAt: job.CompletedAt,
	}
	err = s.githubCall(ctx, func(callCtx context.Context) error {
		return cl.UpsertCheckRun(callCtx, repo, check)
	})
	if err != nil {
		if s.noteGHError("check", repo, run.SHA, err) {
			s.Log.Info("job check run suppressed for 15m after GitHub 422",
				zap.String("repo", repo), zap.String("sha", run.SHA), zap.String("job", job.Key), zap.Error(err))
			return
		}
		if s.noteGHFailure("job-check", repo, err) {
			s.Log.Warn("job check run failed",
				zap.String("repo", repo), zap.String("job", job.Key), zap.Error(err))
		}
	}
}

// jobCheckNarrative renders the live summary/title a job check carries
// between claim and completion (#331): queue wait while queued, then the
// running step plus a median-history ETA. Terminal states keep the old
// one-line summary — the log excerpt in text does the talking there.
func jobCheckNarrative(ctx context.Context, s *Server, run store.Run,
	job store.Job, name, status, conclusion string) (summary, title string) {
	title = name + ": " + jobCheckTitle(status, conclusion)
	summary = "KERN job " + name + "."
	if status == "completed" || s.Store == nil {
		return summary, title
	}
	if len(job.Steps) == 0 {
		if steps, err := s.Store.StepsForJob(ctx, job.ID); err == nil {
			job.Steps = steps
		}
	}
	var med map[string]float64
	if m, err := s.Store.StepMedians(ctx, run.WorkflowID); err == nil {
		med = m[job.JobKey]
	}
	p := jobProgress(job, med, time.Now())
	switch status {
	case "queued":
		summary = fmt.Sprintf("KERN job %s — queued %s.", name, fmtSeconds(p.queueWait))
	case "in_progress":
		if p.current != "" {
			title = fmt.Sprintf("%s: step %d/%d", name, p.num, len(job.Steps))
			summary = fmt.Sprintf("KERN job %s — step %d/%d: %s (%d done).",
				name, p.num, len(job.Steps), p.current, p.done)
		} else {
			summary = fmt.Sprintf("KERN job %s — preparing.", name)
		}
		if p.queueWait > 0 {
			summary += fmt.Sprintf(" Waited %s in queue.", fmtSeconds(p.queueWait))
		}
		if p.eta >= 0 {
			summary += fmt.Sprintf(" ~%s left.", fmtSeconds(p.eta))
		}
	}
	return summary, title
}

// checkTextCap keeps output.text well under GitHub's 64 KiB output limit.
const checkTextCap = 8000

// checkLogExcerpt builds the check-run output.text for a failed check: each
// failed step's name, exit code and diagnosis, plus the tail of its stored
// log (masked at upload time) and a direct authenticated KERN log link, so
// Checks API consumers can diagnose a lane without opening the dashboard
// (#324). At most three entries are quoted. Prepare/preflight failures with
// no failed step carry the masked job error instead.
func (s *Server) checkLogExcerpt(ctx context.Context, run store.Run, jobs []store.Job) string {
	var b strings.Builder
	shown := 0
	for _, j := range jobs {
		steps := j.Steps
		if len(steps) == 0 && s.Store != nil {
			if st, err := s.Store.StepsForJob(ctx, j.ID); err == nil {
				steps = st
			}
		}
		name := jobDisplayName(j)
		label := jobLabelOf(j)
		hadFailedStep := false
		for _, st := range steps {
			if st.Conclusion != "failure" && st.Conclusion != "timed_out" {
				continue
			}
			hadFailedStep = true
			if shown >= 3 || b.Len() > checkTextCap {
				return b.String()
			}
			shown++
			fmt.Fprintf(&b, "### %s — %s\n\n", name, st.Name)
			if link := s.runLogURL(run, label, st.Number); link != "" {
				fmt.Fprintf(&b, "Logs: %s\n\n", link)
			}
			if st.ExitCode != nil {
				fmt.Fprintf(&b, "exit code %d\n\n", *st.ExitCode)
			}
			if line := stepDiagnosisLine(st); line != "" {
				b.WriteString(line + "\n\n")
			}
			if tail := s.logTail(ctx, st.LogRef, 4096); tail != "" {
				fmt.Fprintf(&b, "```\n%s\n```\n\n", tail)
			}
		}
		if hadFailedStep || (j.Conclusion != "failure" && j.Conclusion != "timed_out") {
			continue
		}
		if msg := strings.TrimSpace(j.Error); msg != "" {
			if shown >= 3 || b.Len() > checkTextCap {
				return b.String()
			}
			shown++
			fmt.Fprintf(&b, "### %s\n\n", name)
			if link := s.runLogURL(run, label, 0); link != "" {
				fmt.Fprintf(&b, "Logs: %s\n\n", link)
			}
			fmt.Fprintf(&b, "```\n%s\n```\n\n", msg)
		}
	}
	return b.String()
}

// stepDiagnosisLine renders a stored step diagnosis as a one-line finding.
func stepDiagnosisLine(st store.Step) string {
	if len(st.Diagnosis) == 0 {
		return ""
	}
	var d struct {
		Kind       string `json:"kind"`
		Summary    string `json:"summary"`
		Suggestion string `json:"suggestion"`
	}
	if json.Unmarshal(st.Diagnosis, &d) != nil || d.Kind == "" {
		return ""
	}
	line := "**" + d.Kind + "** — " + d.Summary
	if d.Suggestion != "" {
		line += "\n" + d.Suggestion
	}
	return line
}

// logTail returns the last max bytes of a stored log, starting on a line
// boundary so the excerpt does not open mid-line.
func (s *Server) logTail(ctx context.Context, ref string, max int64) string {
	if ref == "" || s.Blobs == nil {
		return ""
	}
	size, err := s.blobStore(ctx).Size(ref)
	if err != nil || size == 0 {
		return ""
	}
	off := int64(0)
	if size > max {
		off = size - max
	}
	data, _, err := s.blobStore(ctx).ReadFrom(ref, off, int(max))
	if err != nil {
		return ""
	}
	text := string(data)
	if off > 0 {
		if i := strings.IndexByte(text, '\n'); i >= 0 {
			text = text[i+1:]
		}
	}
	return text
}

// jobCheck maps a stored job state onto Checks API status/conclusion.
// Terminal states carry the stored conclusion; a completed job with no
// conclusion is a store anomaly and reports neutral rather than failure.
func jobCheck(state string, job store.Job) (status, conclusion string) {
	switch state {
	case "queued", "waiting", "waiting_approval":
		return "queued", ""
	case "in_progress":
		return "in_progress", ""
	case "skipped":
		return "completed", "skipped"
	case "cancelled":
		return "completed", "cancelled"
	default: // completed
		switch job.Conclusion {
		case "success", "failure", "cancelled", "skipped", "timed_out", "neutral", "action_required":
			return "completed", job.Conclusion
		case "":
			return "completed", "neutral"
		default:
			return "completed", "failure"
		}
	}
}

// jobCheckTitle is the one-word outcome GitHub shows in the check row.
func jobCheckTitle(state, conclusion string) string {
	if conclusion != "" {
		return conclusion
	}
	return state
}

// githubCheck maps a commit-status state onto the Checks API.
func githubCheck(state string, run store.Run) (status, conclusion string) {
	if state == "pending" {
		return "in_progress", ""
	}
	switch run.Conclusion {
	case "success", "failure", "cancelled", "skipped", "timed_out", "neutral", "action_required":
		return "completed", run.Conclusion
	case "":
		if state == "success" {
			return "completed", "success"
		}
		return "completed", "failure"
	default:
		return "completed", "failure"
	}
}

func statusDescription(run store.Run, state string, jobs []store.Job) string {
	if len(jobs) == 0 {
		return truncateRunes("KERN "+run.WorkflowName+": "+state, 140)
	}
	failed := 0
	for _, j := range jobs {
		if j.Conclusion == "failure" || j.Conclusion == "timed_out" {
			failed++
		}
	}
	counts := fmt.Sprintf("(%d jobs)", len(jobs))
	if failed > 0 {
		counts = fmt.Sprintf("(%d/%d jobs failed)", failed, len(jobs))
	}
	desc := fmt.Sprintf("KERN %s: %s %s", run.WorkflowName, state, counts)
	if (state == "failure" || state == "error") && failed > 0 {
		if job, st, ok := lastFailedStep(jobs); ok {
			desc = fmt.Sprintf("KERN %s: %s - %s/%s failed %s",
				run.WorkflowName, state, jobLabelOf(job), st.Name, counts)
		} else {
			for _, j := range jobs {
				if (j.Conclusion == "failure" || j.Conclusion == "timed_out") && strings.TrimSpace(j.Error) != "" {
					desc = fmt.Sprintf("KERN %s: %s - %s: %s %s",
						run.WorkflowName, state, jobLabelOf(j), mdCell(j.Error), counts)
					break
				}
			}
		}
	}
	return truncateRunes(desc, 140)
}

func checkTitle(run store.Run, state string) string {
	label := state
	if run.Conclusion != "" {
		label = run.Conclusion
	}
	return fmt.Sprintf("%s #%d %s", run.WorkflowName, run.RunNumber, label)
}

// failureSummaryBlock renders the last failed step (or job-level error) for
// check summaries - kind, summary, suggestion and the direct authenticated
// log link. The diagnosis detail field carries log content and stays private.
func failureSummaryBlock(job store.Job, st store.Step, logURL string) string {
	var b strings.Builder
	label := jobLabelOf(job)
	fmt.Fprintf(&b, "\n**Failed step:** `%s` / `%s`", mdCell(label), mdCell(st.Name))
	if st.ExitCode != nil {
		fmt.Fprintf(&b, " (exit code %d)", *st.ExitCode)
	}
	b.WriteString("\n")
	if line := stepDiagnosisLine(st); line != "" {
		b.WriteString("\n" + line + "\n")
	}
	if logURL != "" {
		b.WriteString("\n**Logs:** " + logURL + "\n")
	}
	return b.String()
}

func jobErrorSummaryBlock(msg, logURL string) string {
	var b strings.Builder
	b.WriteString("\n**Job error:** " + mdCell(strings.TrimSpace(msg)) + "\n")
	if logURL != "" {
		b.WriteString("\n**Logs:** " + logURL + "\n")
	}
	return b.String()
}

// failureDigest picks the failure block for a set of jobs, preferring a
// failed step and falling back to a failed job's prepare/preflight error.
func failureDigest(jobs []store.Job, logURL string) string {
	if job, st, ok := lastFailedStep(jobs); ok {
		return failureSummaryBlock(job, st, logURL)
	}
	for _, j := range jobs {
		if (j.Conclusion == "failure" || j.Conclusion == "timed_out") && strings.TrimSpace(j.Error) != "" {
			return jobErrorSummaryBlock(j.Error, logURL)
		}
	}
	return ""
}

func checkSummary(run store.Run, jobs []store.Job) string {
	return checkSummaryWithLog(run, jobs, "")
}

func checkSummaryWithLog(run store.Run, jobs []store.Job, logURL string) string {
	var b strings.Builder
	sha := run.SHA
	if len(sha) > 7 {
		sha = sha[:7]
	}
	fmt.Fprintf(&b, "%s #%d · %s · `%s`\n\n", run.WorkflowName, run.RunNumber, run.Event, sha)
	if len(jobs) == 0 {
		b.WriteString("No jobs yet.\n")
		return b.String()
	}
	b.WriteString("| Job | Status |\n| --- | --- |\n")
	for _, j := range jobs {
		st := j.Conclusion
		if st == "" {
			st = j.Status
		}
		fmt.Fprintf(&b, "| %s | %s |\n", mdCell(j.Name), mdCell(st))
		for _, step := range j.Steps {
			sst := step.Conclusion
			if sst == "" {
				sst = step.Status
			}
			fmt.Fprintf(&b, "| %s | %s |\n", mdCell("↳ "+step.Name), mdCell(sst))
		}
	}
	s := b.String()
	block := failureDigest(jobs, logURL)
	if block != "" {
		// Reserve room for the failure block: truncate the table, never the
		// finding or its log link.
		if len(s)+len(block) > 6000 {
			cut := 6000 - len(block)
			if cut < 0 {
				cut = 0
			}
			if cut > len(s) {
				cut = len(s)
			}
			s = s[:cut]
		}
		s += block
	}
	if len(s) > 6000 {
		return s[:6000]
	}
	return s
}

func mdCell(s string) string {
	s = strings.ReplaceAll(s, "|", "/")
	s = strings.ReplaceAll(s, "\n", " ")
	if len(s) > 80 {
		s = s[:80]
	}
	return s
}
