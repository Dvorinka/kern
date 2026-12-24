package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"
	"go.uber.org/zap"

	"github.com/dvorinka/kern/internal/store"
)

const maxTestIngestBodyBytes = 4 << 20

type testIngestRequest struct {
	Tests []struct {
		Name       string `json:"name"`
		Status     string `json:"status"`
		DurationMS int64  `json:"duration_ms"`
		Message    string `json:"message"`
	} `json:"tests"`
}

// ingestJobTests accepts parsed test results from the runner for its leased
// job. The runner binding (token, lease, org tenant) is enforced by runnerJob.
func (s *Server) ingestJobTests(c *gin.Context) {
	job, _, ok := s.runnerJob(c)
	if !ok {
		return
	}
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, maxTestIngestBodyBytes)
	var req testIngestRequest
	if err := json.NewDecoder(c.Request.Body).Decode(&req); err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			fail(c, http.StatusRequestEntityTooLarge, "too_large", "test result payload exceeds 4 MiB")
			return
		}
		fail(c, http.StatusBadRequest, "invalid_body", "invalid test results body")
		return
	}
	if len(req.Tests) == 0 {
		fail(c, http.StatusBadRequest, "invalid_body", "tests is required")
		return
	}
	if len(req.Tests) > store.MaxTestResultsPerJob {
		fail(c, http.StatusBadRequest, "too_many_tests", "at most 2000 test results per job")
		return
	}
	inputs := make([]store.TestResultInput, 0, len(req.Tests))
	for _, t := range req.Tests {
		name := strings.TrimSpace(t.Name)
		if name == "" || len(name) > 512 {
			fail(c, http.StatusBadRequest, "invalid_test", "test name is required and must be at most 512 chars")
			return
		}
		switch t.Status {
		case "pass", "fail", "skip":
		default:
			fail(c, http.StatusBadRequest, "invalid_test", "test status must be pass, fail or skip")
			return
		}
		if t.DurationMS < 0 {
			fail(c, http.StatusBadRequest, "invalid_test", "duration_ms must be >= 0")
			return
		}
		inputs = append(inputs, store.TestResultInput{
			Name: name, Status: t.Status, DurationMS: t.DurationMS, Message: t.Message,
		})
	}
	n, err := s.Store.InsertTestResults(c.Request.Context(), job.ID, inputs)
	if err != nil {
		s.internalError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true, "inserted": n})
}

// listRunTests serves the Tests tab and API consumers: every ingested test
// result for the run with flaky markers and summary counts.
func (s *Server) listRunTests(c *gin.Context) {
	user, _ := currentUser(c)
	id, ok := s.runIDParam(c, user.OrgID)
	if !ok {
		return
	}
	run, ok := s.runForOrg(c, id)
	if !ok {
		return
	}
	rows, err := s.Store.TestsForRun(c.Request.Context(), user.OrgID, run.ID)
	if err != nil {
		s.internalError(c, err)
		return
	}
	flakes, ferr := s.Store.ProjectFlakes(c.Request.Context(), user.OrgID, run.ProjectID,
		store.FlakeWindowDays, store.FlakeFlipRateThreshold)
	if ferr != nil && s.Log != nil {
		s.Log.Warn("list run tests: flake lookup failed", zap.Error(ferr))
	}
	flakyKeys := map[string]bool{}
	for _, f := range flakes {
		flakyKeys[f.JobKey+"\x00"+f.TestName] = true
	}
	summary := gin.H{"total": len(rows), "passed": 0, "failed": 0, "skipped": 0, "flaky": 0}
	passed, failed, skipped, flaky := 0, 0, 0, 0
	for i := range rows {
		rows[i].Flaky = flakyKeys[rows[i].JobKey+"\x00"+rows[i].TestName]
		switch rows[i].Status {
		case "pass":
			passed++
		case "fail":
			failed++
		case "skip":
			skipped++
		}
		if rows[i].Flaky {
			flaky++
		}
	}
	summary["passed"] = passed
	summary["failed"] = failed
	summary["skipped"] = skipped
	summary["flaky"] = flaky
	c.JSON(http.StatusOK, gin.H{"tests": rows, "summary": summary})
}

// listProjectFlakes ranks flaky tests for a project over the rolling window.
func (s *Server) listProjectFlakes(c *gin.Context) {
	user, _ := currentUser(c)
	p, err := s.Store.Project(c.Request.Context(), user.OrgID, c.Param("project"))
	if err != nil {
		s.internalError(c, err)
		return
	}
	days := parseInt(c.DefaultQuery("days", strconv.Itoa(store.FlakeWindowDays)), store.FlakeWindowDays)
	if days < 1 {
		days = 1
	}
	if days > 90 {
		days = 90
	}
	threshold := store.FlakeFlipRateThreshold
	if raw := c.Query("threshold"); raw != "" {
		if v, perr := strconv.ParseFloat(raw, 64); perr == nil && v > 0 && v <= 1 {
			threshold = v
		}
	}
	flakes, err := s.Store.ProjectFlakes(c.Request.Context(), user.OrgID, p.ID, days, threshold)
	if err != nil {
		s.internalError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"flakes": flakes, "window_days": days, "threshold": threshold,
	})
}
