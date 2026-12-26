package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"github.com/dvorinka/kern/internal/store"
)

func (s *Server) listRuns(c *gin.Context) {
	user, _ := currentUser(c)
	filter := store.RunFilter{
		OrgID:          user.OrgID,
		Status:         c.Query("status"),
		Conclusion:     c.Query("conclusion"),
		IncludeCleared: c.Query("include_cleared") == "1" || c.Query("include_cleared") == "true",
		Ref:            c.Query("ref"),
		PR:             c.Query("pr"),
		Workflow:       c.Query("workflow"),
		Classification: c.Query("classification"),
		Limit:          parseInt(c.DefaultQuery("limit", "50"), 50),
		Offset:         parseInt(c.DefaultQuery("offset", "0"), 0),
	}
	// ?day=<RFC3339> scopes to the 24h window starting at that instant —
	// the overview chart's bar drill-down. The client sends local midnight.
	if day := c.Query("day"); day != "" {
		if t, err := time.Parse(time.RFC3339, day); err == nil {
			filter.Since = t
			filter.Until = t.Add(24 * time.Hour)
		}
	}
	if slug := c.Query("project"); slug != "" {
		p, err := s.Store.Project(c.Request.Context(), user.OrgID, slug)
		if err != nil {
			s.internalError(c, err)
			return
		}
		filter.ProjectID = &p.ID
	}
	runs, total, err := s.Store.Runs(c.Request.Context(), filter)
	if err != nil {
		s.internalError(c, err)
		return
	}
	if tokenPR(c) > 0 {
		// Project-wide counts would describe other PRs' runs.
		writeCachedJSON(c, http.StatusOK, gin.H{"runs": guestRuns(c, runs), "total": total, "counts": gin.H{}})
		return
	}
	counts, err := s.Store.RunCounts(c.Request.Context(), user.OrgID, filter.ProjectID, filter.IncludeCleared)
	if err != nil {
		s.internalError(c, err)
		return
	}
	writeCachedJSON(c, http.StatusOK, gin.H{"runs": guestRuns(c, runs), "total": total, "counts": counts})
}

// runsJobs returns jobs grouped by run id for up to 200 runs — the list
// views need per-row job state and previously issued one /runs/:id request
// per visible row (a 150-request fan-out on page load).
func (s *Server) runsJobs(c *gin.Context) {
	raw := strings.Split(c.Query("ids"), ",")
	if len(raw) == 0 || raw[0] == "" {
		fail(c, http.StatusBadRequest, "invalid_ids", "ids is required")
		return
	}
	if len(raw) > 200 {
		fail(c, http.StatusBadRequest, "too_many", "at most 200 ids")
		return
	}
	ids := make([]uuid.UUID, 0, len(raw))
	for _, v := range raw {
		id, err := uuid.Parse(strings.TrimSpace(v))
		if err != nil {
			fail(c, http.StatusBadRequest, "invalid_ids", "ids must be uuids")
			return
		}
		ids = append(ids, id)
	}
	user, _ := currentUser(c)
	jobs, err := s.Store.JobsForRunsInOrg(c.Request.Context(), user.OrgID, ids)
	if err != nil {
		s.internalError(c, err)
		return
	}
	grouped := make(map[string][]store.Job, len(ids))
	for _, j := range jobs {
		grouped[j.RunID.String()] = append(grouped[j.RunID.String()], j)
	}
	writeCachedJSON(c, http.StatusOK, gin.H{"jobs": grouped})
}

// dayCounts serves the overview charts — per-day per-project totals from
// the table itself, so a 14-day or 10-week view does not depend on how
// many runs the paged list happened to return.
func (s *Server) dayCounts(c *gin.Context) {
	user, _ := currentUser(c)
	var projectID *uuid.UUID
	if slug := c.Query("project"); slug != "" {
		p, err := s.Store.Project(c.Request.Context(), user.OrgID, slug)
		if err != nil {
			s.internalError(c, err)
			return
		}
		projectID = &p.ID
	}
	days, err := s.Store.RunDayCounts(c.Request.Context(), user.OrgID, projectID,
		parseInt(c.DefaultQuery("days", "30"), 30))
	if err != nil {
		s.internalError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"days": days})
}

// queuedJobs lists the real queue — jobs parked waiting for a runner,
// in claim order (priority then age). The overview and runs pages used
// to fan out a run-detail read per live run to reconstruct this.
func (s *Server) queuedJobs(c *gin.Context) {
	user, _ := currentUser(c)
	jobs, err := s.Store.QueuedJobs(c.Request.Context(), user.OrgID,
		parseInt(c.DefaultQuery("limit", "100"), 100))
	if err != nil {
		s.internalError(c, err)
		return
	}
	if reasons, rerr := s.Store.QueueReasons(c.Request.Context(), user.OrgID); rerr == nil {
		for i := range jobs {
			if reason, ok := reasons[jobs[i].ID]; ok {
				jobs[i].QueueReason = reason
			} else if jobs[i].Status == "waiting" {
				jobs[i].QueueReason = "waiting for upstream job(s)"
			}
		}
	}
	writeCachedJSON(c, http.StatusOK, gin.H{"jobs": jobs})
}

// clearCancelledRuns hides every cleared-eligible cancelled run from the
// default lists. Rows and history are kept; pass ?project=<slug> to scope.
func (s *Server) clearCancelledRuns(c *gin.Context) {
	user, _ := currentUser(c)
	var projectID *uuid.UUID
	if slug := c.Query("project"); slug != "" {
		p, err := s.Store.Project(c.Request.Context(), user.OrgID, slug)
		if err != nil {
			s.internalError(c, err)
			return
		}
		projectID = &p.ID
	}
	n, err := s.Store.ClearCancelledRuns(c.Request.Context(), user.OrgID, projectID)
	if err != nil {
		s.internalError(c, err)
		return
	}
	s.Store.Audit(c.Request.Context(), user.OrgID, &user.ID, "runs.clear_cancelled", "")
	c.JSON(http.StatusOK, gin.H{"cleared": n})
}

// runIDParam resolves the :id route param — a full UUID or an unambiguous
// hex prefix (the short ids `kern runs list` prints). Writes the error
// response and returns false when the id is invalid, unknown, or ambiguous.
// orgID scopes prefix resolution to one tenant; uuid.Nil resolves across
// orgs — only the unauthenticated public-run route passes that.
func (s *Server) runIDParam(c *gin.Context, orgID uuid.UUID) (uuid.UUID, bool) {
	return s.resolveRunID(c, c.Param("id"), orgID)
}

func (s *Server) resolveRunID(c *gin.Context, raw string, orgID uuid.UUID) (uuid.UUID, bool) {
	return s.resolveIDPrefix(c, raw, "run", func(prefix string) ([]uuid.UUID, error) {
		cands, err := s.Store.RunPrefix(c.Request.Context(), orgID, prefix)
		if err != nil {
			return nil, err
		}
		// A project grant must not learn that some other project's run shares
		// the prefix, so ambiguity is decided only on runs this token can see.
		if projects := tokenProjects(c); len(projects) > 0 {
			cands, err = s.runsInGrant(c, cands, projects)
			if err != nil {
				return nil, err
			}
		}
		ids := make([]uuid.UUID, len(cands))
		for i, r := range cands {
			ids[i] = r.ID
		}
		return ids, nil
	})
}

func (s *Server) jobIDParam(c *gin.Context) (uuid.UUID, bool) {
	user, _ := currentUser(c)
	return s.resolveIDPrefix(c, c.Param("id"), "job", func(prefix string) ([]uuid.UUID, error) {
		return s.Store.JobPrefix(c.Request.Context(), user.OrgID, prefix)
	})
}

func (s *Server) artifactIDParam(c *gin.Context) (uuid.UUID, bool) {
	user, _ := currentUser(c)
	return s.resolveIDPrefix(c, c.Param("id"), "artifact", func(prefix string) ([]uuid.UUID, error) {
		return s.Store.ArtifactPrefix(c.Request.Context(), user.OrgID, prefix)
	})
}

func (s *Server) cacheIDParam(c *gin.Context) (uuid.UUID, bool) {
	user, _ := currentUser(c)
	return s.resolveIDPrefix(c, c.Param("id"), "cache", func(prefix string) ([]uuid.UUID, error) {
		return s.Store.CachePrefix(c.Request.Context(), user.OrgID, prefix)
	})
}

func (s *Server) resolveIDPrefix(c *gin.Context, raw, kind string, lookup func(prefix string) ([]uuid.UUID, error)) (uuid.UUID, bool) {
	exact, prefix, ok := store.ParseIDPrefix(raw)
	if !ok {
		fail(c, http.StatusBadRequest, "invalid_id", kind+" id must be a uuid or a 4+ char hex prefix")
		return uuid.Nil, false
	}
	if prefix == "" {
		return exact, true
	}
	cands, err := lookup(prefix)
	if err != nil {
		s.internalError(c, err)
		return uuid.Nil, false
	}
	switch len(cands) {
	case 0:
		fail(c, http.StatusNotFound, "not_found", kind+" not found")
	case 1:
		return cands[0], true
	default:
		ids := make([]string, 0, len(cands))
		for _, id := range cands {
			ids = append(ids, id.String()[:8])
		}
		fail(c, http.StatusBadRequest, "ambiguous_id",
			"prefix matches multiple "+kind+"s: "+strings.Join(ids, ", ")+" — use a longer prefix")
	}
	return uuid.Nil, false
}

// runsInGrant keeps prefix candidates whose project is in the token grant
// and in the caller's org. A slug match in another org does not count.
func (s *Server) runsInGrant(c *gin.Context, cands []store.Run, projects []string) ([]store.Run, error) {
	user, _ := currentUser(c)
	kept := make([]store.Run, 0, len(cands))
	for _, r := range cands {
		if !grantHas(projects, r.ProjectSlug) {
			continue
		}
		p, err := s.Store.ProjectByID(c.Request.Context(), r.ProjectID)
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				continue
			}
			return nil, err
		}
		if p.OrgID == user.OrgID {
			kept = append(kept, r)
		}
	}
	return kept, nil
}

// runForOrg loads a run and verifies it belongs to the caller's org. A
// foreign run id answers 404, identical to a missing one — the API must
// not confirm that another tenant's run exists (#368).
func (s *Server) runForOrg(c *gin.Context, id uuid.UUID) (store.Run, bool) {
	user, _ := currentUser(c)
	run, err := s.Store.Run(c.Request.Context(), id)
	if err != nil {
		s.internalError(c, err)
		return store.Run{}, false
	}
	if run.OrgID != user.OrgID {
		fail(c, http.StatusNotFound, "not_found", "resource not found")
		return store.Run{}, false
	}
	return run, true
}

func (s *Server) getRun(c *gin.Context) {
	user, _ := currentUser(c)
	id, ok := s.runIDParam(c, user.OrgID)
	if !ok {
		return
	}
	run, ok := s.runForOrg(c, id)
	if !ok {
		return
	}
	jobs, err := s.Store.JobsForRun(c.Request.Context(), run.ID)
	if err != nil {
		s.internalError(c, err)
		return
	}
	// Queue diagnostics are fleet-wide scans; only worth running when this run
	// actually has queued/waiting jobs (#374). Advisory only: a diagnostic
	// failure must not take the run page down.
	hasQueued := false
	for i := range jobs {
		if jobs[i].Status == "queued" || jobs[i].Status == "waiting" {
			hasQueued = true
			break
		}
	}
	if hasQueued {
		if reasons, err := s.Store.QueueReasons(c.Request.Context(), user.OrgID); err == nil {
			for i := range jobs {
				if jobs[i].Status != "queued" && jobs[i].Status != "waiting" {
					continue
				}
				if reason, ok := reasons[jobs[i].ID]; ok {
					jobs[i].QueueReason = reason
				} else if jobs[i].Status == "waiting" {
					jobs[i].QueueReason = "waiting for upstream job(s)"
				}
			}
		}
	}
	version, err := s.Store.WorkflowVersion(c.Request.Context(), run.WorkflowVersionID)
	if err != nil {
		s.internalError(c, err)
		return
	}
	var plan json.RawMessage
	if len(version.Parsed) > 0 && string(version.Parsed) != "null" {
		plan = version.Parsed
	}
	deployments, err := s.Store.DeploymentsForRun(c.Request.Context(), run.ID)
	if err != nil {
		s.internalError(c, err)
		return
	}
	// Baseline and similar-failure lookups are advisory: a lookup failure
	// must never take the run page down.
	var baseline any
	if run.Status == "completed" && !run.CreatedAt.IsZero() {
		if prev, perr := s.Store.PreviousGreenRun(c.Request.Context(), user.OrgID, run.ProjectID,
			run.WorkflowID, run.Ref, run.CreatedAt); perr == nil {
			if prevJobs, jerr := s.Store.JobsForRun(c.Request.Context(), prev.ID); jerr == nil {
				baseline = gin.H{
					"run":  guestRuns(c, []store.Run{prev})[0],
					"jobs": prevJobs,
				}
			}
		}
	}
	similar := []store.SimilarFailure{}
	for i := range jobs {
		if jobs[i].Conclusion != "failure" {
			continue
		}
		stepName := ""
		for _, st := range jobs[i].Steps {
			if st.Conclusion == "failure" {
				stepName = st.Name
				break
			}
		}
		if found, ferr := s.Store.SimilarFailures(c.Request.Context(), user.OrgID, run.ProjectID,
			run.ID, jobs[i].Classification, stepName, 5); ferr == nil {
			similar = found
		}
		break
	}
	c.JSON(http.StatusOK, gin.H{
		"run":              guestRuns(c, []store.Run{run})[0],
		"jobs":             jobs,
		"plan":             plan,
		"deployments":      deployments,
		"baseline":         baseline,
		"similar_failures": similar,
		"workflow": gin.H{
			"id":         run.WorkflowID,
			"path":       run.WorkflowPath,
			"name":       run.WorkflowName,
			"commit_sha": version.CommitSHA,
		},
	})
}

func (s *Server) cancelRun(c *gin.Context) {
	user, _ := currentUser(c)
	id, ok := s.runIDParam(c, user.OrgID)
	if !ok {
		return
	}
	if _, ok := s.runForOrg(c, id); !ok {
		return
	}
	run, err := s.Store.CancelRun(c.Request.Context(), id)
	if err != nil {
		s.internalError(c, err)
		return
	}
	s.reportRunDeployments(c.Request.Context(), id)
	s.auditAs(c.Request.Context(), c, user, "run.cancel", run.ID.String())
	c.JSON(http.StatusOK, gin.H{"run": run})
}

// approveRun releases a run parked in awaiting_approval (fork-PR gate).
// Rejecting is the existing cancel endpoint.
func (s *Server) approveRun(c *gin.Context) {
	user, _ := currentUser(c)
	id, ok := s.runIDParam(c, user.OrgID)
	if !ok {
		return
	}
	if _, ok := s.runForOrg(c, id); !ok {
		return
	}
	if err := s.Store.ApproveRunHold(c.Request.Context(), id); err != nil {
		fail(c, http.StatusConflict, "not_awaiting", err.Error())
		return
	}
	if s.Orch != nil {
		s.Orch.TriggerTick()
	}
	s.Store.Audit(c.Request.Context(), user.OrgID, &user.ID, "run.approve", id.String())
	run, err := s.Store.Run(c.Request.Context(), id)
	if err != nil {
		s.internalError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"run": run})
}

func (s *Server) rerunRun(c *gin.Context) {
	user, _ := currentUser(c)
	id, ok := s.runIDParam(c, user.OrgID)
	if !ok {
		return
	}
	orig, ok := s.runForOrg(c, id)
	if !ok {
		return
	}
	if len(tokenLabels(c)) > 0 {
		ver, err := s.Store.WorkflowVersion(c.Request.Context(), orig.WorkflowVersionID)
		if err != nil {
			s.internalError(c, err)
			return
		}
		if !s.enforceDispatchLabels(c, ver.Parsed) {
			return
		}
	}
	// Optional body switches to an in-place rerun of the finished run's jobs
	// (gh rerun --failed / --job) instead of seeding a fresh run.
	var req struct {
		Failed bool     `json:"failed"`
		Jobs   []string `json:"jobs"`
	}
	if err := json.NewDecoder(c.Request.Body).Decode(&req); err != nil && !errors.Is(err, io.EOF) {
		fail(c, http.StatusBadRequest, "bad_body", "invalid JSON body")
		return
	}
	if req.Failed || len(req.Jobs) > 0 {
		n, err := s.Store.RerunJobs(c.Request.Context(), orig.ID, req.Jobs, dispatchTokenID(c))
		if err != nil {
			fail(c, http.StatusConflict, "rerun_failed", err.Error())
			return
		}
		if s.Orch != nil {
			s.Orch.TriggerTick()
		}
		s.auditAs(c.Request.Context(), c, user, "run.rerun_jobs", orig.ID.String())
		run, err := s.Store.Run(c.Request.Context(), orig.ID)
		if err != nil {
			s.internalError(c, err)
			return
		}
		c.JSON(http.StatusOK, gin.H{"run": run, "jobs": n})
		return
	}
	var source map[string]any
	_ = json.Unmarshal(orig.Source, &source)
	run, err := s.Orch.StartRun(c.Request.Context(), store.CreateRunParams{
		ProjectID:         orig.ProjectID,
		WorkflowID:        orig.WorkflowID,
		WorkflowVersionID: orig.WorkflowVersionID,
		Event:             orig.Event,
		Ref:               orig.Ref,
		SHA:               orig.SHA,
		CommitMessage:     orig.CommitMessage,
		Actor:             actorFor(c, user),
		TrustLevel:        orig.TrustLevel,
		Source:            source,
		ConcurrencyGroup:  orig.ConcurrencyGroup,
		DispatchTokenID:   dispatchTokenID(c),
	})
	if err != nil {
		s.internalError(c, err)
		return
	}
	// Re-triggering a cancelled run retires the cancelled entry from the
	// default lists; the row and its history stay reachable by id.
	if orig.Status == "cancelled" || orig.Conclusion == "cancelled" {
		_, _ = s.Store.ClearRun(c.Request.Context(), orig.ID)
	}
	s.auditAs(c.Request.Context(), c, user, "run.rerun", orig.ID.String())
	c.JSON(http.StatusCreated, gin.H{"run": run})
}

func (s *Server) stepLogs(c *gin.Context) {
	step, _, jobID, err := s.StepByIDParam(c)
	if err != nil {
		return
	}
	offset := int64(parseInt(c.DefaultQuery("offset", "0"), 0))
	max := parseInt(c.DefaultQuery("limit", "262144"), 262144)
	if step.LogRef == "" {
		// Steps skipped server-side never ran a runner, so nothing was
		// posted. Surface the recorded reason instead of an empty log.
		text := ""
		if step.Conclusion == "skipped" || step.Conclusion == "cancelled" {
			text = "KERN: step " + step.Conclusion
			if job, jerr := s.Store.Job(c.Request.Context(), jobID); jerr == nil && job.Error != "" {
				text += " - " + job.Error
			}
			text += "\n"
		}
		c.JSON(http.StatusOK, gin.H{"text": text, "next_offset": int64(len(text)), "size": int64(len(text)),
			"status": step.Status, "conclusion": step.Conclusion})
		return
	}
	data, size, err := s.blobStore(c.Request.Context()).ReadFrom(step.LogRef, offset, max)
	if err != nil {
		s.internalError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"text":        string(data),
		"next_offset": offset + int64(len(data)),
		"size":        size,
		"status":      step.Status,
		"conclusion":  step.Conclusion,
	})
}

// stepSummary serves a step's stored GITHUB_STEP_SUMMARY markdown.
func (s *Server) stepSummary(c *gin.Context) {
	step, _, _, err := s.StepByIDParam(c)
	if err != nil {
		return
	}
	if step.SummaryRef == "" {
		c.JSON(http.StatusOK, gin.H{"text": ""})
		return
	}
	data, _, err := s.blobStore(c.Request.Context()).ReadFrom(step.SummaryRef, 0, 1<<20)
	if err != nil {
		s.internalError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"text": string(data)})
}

// stepLogStream streams a running step's log over Server-Sent Events.
func (s *Server) stepLogStream(c *gin.Context) {
	step, _, _, err := s.StepByIDParam(c)
	if err != nil {
		return
	}
	follow := c.Query("follow") != "0"

	c.Header("Content-Type", "text/event-stream")
	c.Header("Cache-Control", "no-cache")
	c.Header("Connection", "keep-alive")
	c.Header("X-Accel-Buffering", "no")

	offset := int64(parseInt(c.DefaultQuery("offset", "0"), 0))
	flusher, _ := c.Writer.(http.Flusher)
	send := func(event string, payload any) bool {
		b, err := json.Marshal(payload)
		if err != nil {
			return false
		}
		c.Writer.WriteString("event: " + event + "\ndata: ")
		c.Writer.Write(b)
		c.Writer.WriteString("\n\n")
		if flusher != nil {
			flusher.Flush()
		}
		return true
	}

	// LISTEN/NOTIFY wakes the loop on each appended chunk; the 30s fallback
	// covers notification loss and step status changes (#374).
	wake, unsubscribe := s.stepLogBus.subscribe(fmt.Sprintf("%s:%d", step.JobID, step.Number))
	defer unsubscribe()
	deadline := time.Now().Add(2 * time.Hour)
	for {
		if step.LogRef != "" {
			data, size, err := s.blobStore(c.Request.Context()).ReadFrom(step.LogRef, offset, 64<<10)
			if err != nil {
				send("error", gin.H{"message": "log read failed"})
				return
			}
			if len(data) > 0 {
				if !send("log", gin.H{"offset": offset, "text": string(data)}) {
					return
				}
				offset += int64(len(data))
				if offset < size {
					continue
				}
			}
		}
		// Refresh status; the step may have finished while tailing.
		if refreshed, _, _, err := s.Store.StepByID(c.Request.Context(), step.ID); err == nil {
			step = refreshed
		}
		if step.Status != "running" && step.Status != "queued" {
			send("end", gin.H{"offset": offset, "status": step.Status, "conclusion": step.Conclusion})
			return
		}
		if !follow || time.Now().After(deadline) {
			send("end", gin.H{"offset": offset, "status": step.Status, "conclusion": step.Conclusion})
			return
		}
		select {
		case <-c.Request.Context().Done():
			return
		case <-wake:
		case <-time.After(30 * time.Second):
		}
	}
}

// runDiagnose bundles everything `kern diagnose` needs in one request (#376)
// instead of 2+2N fan-out: run, jobs with steps, per-failed-step log tails
// from blob storage, and a runner identity map for jobs that claimed one.
func (s *Server) runDiagnose(c *gin.Context) {
	user, _ := currentUser(c)
	id, ok := s.runIDParam(c, user.OrgID)
	if !ok {
		return
	}
	run, ok := s.runForOrg(c, id)
	if !ok {
		return
	}
	tail := int64(parseInt(c.DefaultQuery("tail", "65536"), 65536))
	if tail <= 0 || tail > 1<<20 {
		tail = 64 << 10
	}
	jobs, err := s.Store.JobsForRun(c.Request.Context(), run.ID)
	if err != nil {
		s.internalError(c, err)
		return
	}
	type diagStep struct {
		store.Step
		LogTail string `json:"log_tail,omitempty"`
		LogSize int64  `json:"log_size,omitempty"`
	}
	type diagJob struct {
		Job   store.Job  `json:"job"`
		Steps []diagStep `json:"steps"`
	}
	failed := func(st store.Step) bool {
		// Successful steps never tail — a continue-on-error step records
		// conclusion=success with a diagnosis payload, and tailing it dumps
		// 8KB of noise that buries the real failure (#413). The diagnosis
		// JSON itself still ships; only the log tail is skipped.
		if st.Conclusion == "success" || st.Conclusion == "skipped" {
			return false
		}
		if st.Conclusion != "" {
			return true
		}
		return len(st.Diagnosis) > 0 && string(st.Diagnosis) != "null"
	}
	out := make([]diagJob, 0, len(jobs))
	for _, j := range jobs {
		dj := diagJob{Job: j}
		steps, err := s.Store.StepsForJob(c.Request.Context(), j.ID)
		if err != nil {
			continue
		}
		for _, st := range steps {
			ds := diagStep{Step: st}
			if failed(st) && st.LogRef != "" {
				size, err := s.blobStore(c.Request.Context()).Size(st.LogRef)
				if err == nil {
					ds.LogSize = size
					off := size - tail
					if off < 0 {
						off = 0
					}
					data, _, err := s.blobStore(c.Request.Context()).ReadFrom(st.LogRef, off, int(tail))
					if err == nil {
						ds.LogTail = string(data)
					}
				}
			}
			dj.Steps = append(dj.Steps, ds)
		}
		out = append(out, dj)
	}
	// Runner identity is nice-to-have context: which host ran which job.
	runners, err := s.Store.Runners(c.Request.Context(), user.OrgID)
	byID := map[uuid.UUID]gin.H{}
	if err == nil {
		for _, r := range runners {
			byID[r.ID] = gin.H{"id": r.ID, "name": r.Name, "hostname": r.Hostname,
				"os": r.OS, "arch": r.Arch, "version": r.Version, "labels": r.Labels}
		}
	}
	c.JSON(http.StatusOK, gin.H{"run": run, "jobs": out, "runners": byID})
}

// runStream multiplexes a whole run over one SSE channel (#376): a state
// snapshot, job/step transition events, and interleaved log chunks tagged
// with job_id+step. `kern runs watch` and live multi-job tails consume this
// instead of polling each step's stream.
func (s *Server) runStream(c *gin.Context) {
	user, _ := currentUser(c)
	id, ok := s.runIDParam(c, user.OrgID)
	if !ok {
		return
	}
	if _, ok := s.runForOrg(c, id); !ok {
		return
	}
	follow := c.Query("follow") != "0"
	c.Header("Content-Type", "text/event-stream")
	c.Header("Cache-Control", "no-cache")
	c.Header("Connection", "keep-alive")
	c.Header("X-Accel-Buffering", "no")
	flusher, _ := c.Writer.(http.Flusher)
	send := func(event string, payload any) bool {
		b, err := json.Marshal(payload)
		if err != nil {
			return false
		}
		c.Writer.WriteString("event: " + event + "\ndata: ")
		c.Writer.Write(b)
		c.Writer.WriteString("\n\n")
		if flusher != nil {
			flusher.Flush()
		}
		return true
	}

	ctx := c.Request.Context()
	jobState := map[uuid.UUID]string{}
	stepState := map[uuid.UUID]string{}
	offsets := map[uuid.UUID]int64{}
	deadline := time.Now().Add(2 * time.Hour)
	for {
		run, err := s.Store.Run(ctx, id)
		if err != nil {
			send("error", gin.H{"message": "run load failed"})
			return
		}
		jobs, err := s.Store.JobsForRun(ctx, run.ID)
		if err != nil {
			send("error", gin.H{"message": "jobs load failed"})
			return
		}
		for _, j := range jobs {
			js := j.Status + "|" + j.Conclusion
			if jobState[j.ID] != js {
				jobState[j.ID] = js
				if !send("job", gin.H{"job_id": j.ID, "name": j.Name,
					"status": j.Status, "conclusion": j.Conclusion}) {
					return
				}
			}
			steps, err := s.Store.StepsForJob(ctx, j.ID)
			if err != nil {
				continue
			}
			for _, st := range steps {
				ss := st.Status + "|" + st.Conclusion
				if stepState[st.ID] != ss {
					stepState[st.ID] = ss
					if !send("step", gin.H{"job_id": j.ID, "step_id": st.ID,
						"number": st.Number, "name": st.Name,
						"status": st.Status, "conclusion": st.Conclusion}) {
						return
					}
				}
				if st.LogRef == "" {
					continue
				}
				data, _, err := s.blobStore(c.Request.Context()).ReadFrom(st.LogRef, offsets[st.ID], 64<<10)
				if err == nil && len(data) > 0 {
					if !send("log", gin.H{"job_id": j.ID, "step": st.Number,
						"step_id": st.ID, "offset": offsets[st.ID],
						"text": string(data)}) {
						return
					}
					offsets[st.ID] += int64(len(data))
				}
			}
		}
		if run.Status == "completed" || run.Status == "cancelled" ||
			run.Status == "failed" || !follow || time.Now().After(deadline) {
			send("end", gin.H{"status": run.Status, "conclusion": run.Conclusion})
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(800 * time.Millisecond):
		}
	}
}

// StepByIDParam resolves the step id path parameter, writing an error response when invalid.
// The step's run must belong to the caller's org — step ids are unguessable
// but not authorization (#368).
func (s *Server) StepByIDParam(c *gin.Context) (store.Step, uuid.UUID, uuid.UUID, error) {
	id, err := uuid.Parse(c.Param("stepID"))
	if err != nil {
		fail(c, http.StatusBadRequest, "invalid_id", "step id must be a uuid")
		return store.Step{}, uuid.Nil, uuid.Nil, err
	}
	step, runID, jobID, err := s.Store.StepByID(c.Request.Context(), id)
	if err != nil {
		s.internalError(c, err)
		return store.Step{}, uuid.Nil, uuid.Nil, err
	}
	user, _ := currentUser(c)
	run, rerr := s.Store.Run(c.Request.Context(), runID)
	if rerr != nil {
		s.internalError(c, rerr)
		return store.Step{}, uuid.Nil, uuid.Nil, rerr
	}
	if run.OrgID != user.OrgID {
		fail(c, http.StatusNotFound, "not_found", "resource not found")
		return store.Step{}, uuid.Nil, uuid.Nil, store.ErrNotFound
	}
	return step, runID, jobID, nil
}

func parseInt(s string, def int) int {
	if n, err := strconv.Atoi(s); err == nil {
		return n
	}
	return def
}
