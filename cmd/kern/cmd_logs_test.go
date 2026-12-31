package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
)

func captureStdout(t *testing.T, fn func() error) (string, error) {
	t.Helper()
	f, err := os.CreateTemp(t.TempDir(), "stdout-*")
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stdout
	os.Stdout = f
	ferr := fn()
	os.Stdout = old
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(f.Name())
	if err != nil {
		t.Fatal(err)
	}
	return string(data), ferr
}

func TestSelectLogTargets(t *testing.T) {
	out := runDetail{Jobs: []job{
		{JobKey: "build", Key: "build", Name: "Build", Conclusion: "success", Steps: []step{
			{ID: "s1", Number: 1, Name: "compile", Conclusion: "success"},
		}},
		{JobKey: "test", Key: "test", Name: "Test", Conclusion: "failure", Steps: []step{
			{ID: "s2", Number: 1, Name: "setup", Conclusion: "success"},
			{ID: "s3", Number: 2, Name: "runtime-verify", Conclusion: "failure"},
			{ID: "s4", Number: 3, Name: "timeout", Conclusion: "timed_out"},
		}},
		{JobKey: "preflight", Key: "preflight", Name: "Preflight", Conclusion: "failure",
			Error: "privilege_required: job requested privileged capabilities", Steps: []step{
				{ID: "s5", Number: 1, Name: "never ran", Conclusion: "skipped"},
			}},
	}}
	all := selectLogTargets(out, "", "", false)
	if len(all) != 5 {
		t.Fatalf("all targets = %d, want 5: %+v", len(all), all)
	}
	failed := selectLogTargets(out, "", "", true)
	if len(failed) != 3 {
		t.Fatalf("failed targets = %d, want 3 (failure, timed_out, job error): %+v", len(failed), failed)
	}
	if failed[0].st.ID != "s3" || failed[1].st.ID != "s4" || failed[2].jobErr == "" || failed[2].job != "preflight" {
		t.Fatalf("failed targets = %+v", failed)
	}
	if got := selectLogTargets(out, "test", "", true); len(got) != 2 || got[0].job != "test" {
		t.Fatalf("job filter failed targets = %+v", got)
	}
	if got := selectLogTargets(out, "test", "2", true); len(got) != 1 || got[0].st.ID != "s3" {
		t.Fatalf("step filter failed targets = %+v", got)
	}
	if got := selectLogTargets(out, "test", "1", true); len(got) != 0 {
		t.Fatalf("success step with --failed should match nothing: %+v", got)
	}
	if got := selectLogTargets(out, "", "1", false); len(got) != 3 {
		t.Fatalf("step 1 across jobs = %+v, want 3", got)
	}
}

func TestRunLogsFailedOnlyMock(t *testing.T) {
	var mu sync.Mutex
	var fetched []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/runs/r1":
			_ = json.NewEncoder(w).Encode(runDetail{
				Run: run{ID: "r1", Status: "completed", Conclusion: "failure"},
				Jobs: []job{
					{JobKey: "build", Key: "build", Name: "Build", Conclusion: "success", Steps: []step{
						{ID: "s-ok", Number: 1, Name: "compile", Status: "completed", Conclusion: "success"},
					}},
					{JobKey: "test", Key: "test", Name: "Test", Conclusion: "failure", Steps: []step{
						{ID: "s-ok2", Number: 1, Name: "setup", Status: "completed", Conclusion: "success"},
						{ID: "s-fail", Number: 2, Name: "runtime-verify", Status: "completed", Conclusion: "failure"},
					}},
					{JobKey: "preflight", Key: "preflight", Name: "Preflight", Conclusion: "failure",
						Error: "privilege_required: job requested privileged runtime capabilities"},
				},
			})
		case "/api/v1/steps/s-fail/logs":
			mu.Lock()
			fetched = append(fetched, "s-fail")
			mu.Unlock()
			_, _ = w.Write([]byte(`{"text":"boom log line\n","next_offset":14,"size":14,"status":"completed","conclusion":"failure"}`))
		default:
			mu.Lock()
			fetched = append(fetched, r.URL.Path)
			mu.Unlock()
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	c := &cli{server: srv.URL, token: "kern_test"}
	out, err := captureStdout(t, func() error {
		return c.runLogs(context.Background(), "r1", "", "", "", "", true)
	})
	if err != nil {
		t.Fatalf("runLogs --failed: %v", err)
	}
	for _, want := range []string{"== test / runtime-verify", "boom log line", "== preflight / job error", "privilege_required"} {
		if !strings.Contains(out, want) {
			t.Fatalf("output missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "compile") || strings.Contains(out, "setup") {
		t.Fatalf("successful steps leaked into --failed output:\n%s", out)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(fetched) != 1 || fetched[0] != "s-fail" {
		t.Fatalf("fetched paths = %v, want only s-fail", fetched)
	}
}

func TestWaitRunFailedLogsAndSummary(t *testing.T) {
	exit := 1
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/runs/r1":
			_ = json.NewEncoder(w).Encode(runDetail{
				Run: run{ID: "r1", RunNumber: 7, Status: "completed", Conclusion: "failure", Event: "pull_request"},
				Jobs: []job{{
					JobKey: "test", Key: "test", Name: "Test", Conclusion: "failure",
					Steps: []step{{ID: "s-fail", Number: 2, Name: "runtime-verify", Status: "completed", Conclusion: "failure", ExitCode: &exit}},
				}},
			})
		case "/api/v1/steps/s-fail/logs":
			_, _ = w.Write([]byte(`{"text":"KERN: sudo is unavailable in this sandboxed job\n","next_offset":48,"size":48,"status":"completed","conclusion":"failure"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	c := &cli{server: srv.URL, token: "kern_test"}
	out, err := captureStdout(t, func() error {
		return c.waitRun(context.Background(), "r1", "1ms", "5s", true)
	})
	if err == nil || !strings.Contains(err.Error(), "concluded failure") {
		t.Fatalf("waitRun err = %v, want concluded failure", err)
	}
	for _, want := range []string{"run r1 #7", "step 2 runtime-verify (exit 1)", "logs: kern runs logs r1 --failed",
		"== test / runtime-verify", "sudo is unavailable"} {
		if !strings.Contains(out, want) {
			t.Fatalf("waitRun output missing %q:\n%s", want, out)
		}
	}
}

func TestWaitRunRetriesTransient502(t *testing.T) {
	var mu sync.Mutex
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		calls++
		n := calls
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if n <= 2 {
			http.Error(w, "error code: 502", http.StatusBadGateway)
			return
		}
		status := "in_progress"
		if n >= 4 {
			status = "completed"
		}
		_ = json.NewEncoder(w).Encode(runDetail{Run: run{ID: "r1", RunNumber: 7, Status: status, Conclusion: ""}})
	}))
	defer srv.Close()
	c := &cli{server: srv.URL, token: "kern_test"}
	out, err := captureStdout(t, func() error {
		return c.waitRun(context.Background(), "r1", "1ms", "5s", false)
	})
	if err != nil {
		t.Fatalf("waitRun should retry a 502: %v", err)
	}
	if !strings.Contains(out, "run r1 #7") {
		t.Fatalf("waitRun output missing terminal run summary:\n%s", out)
	}
	mu.Lock()
	got := calls
	mu.Unlock()
	if got != 4 {
		t.Fatalf("server calls = %d, want 4 (2 failures, 1 in_progress, 1 completed)", got)
	}
}

func TestWaitRunStopsOnNonTransientError(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		http.NotFound(w, r)
	}))
	defer srv.Close()
	c := &cli{server: srv.URL, token: "kern_test"}
	err := c.waitRun(context.Background(), "r1", "1ms", "5s", false)
	if err == nil || !strings.Contains(err.Error(), "404") {
		t.Fatalf("waitRun 404 err = %v, want immediate 404", err)
	}
	if calls != 1 {
		t.Fatalf("server calls = %d, want 1 (no retry on 404)", calls)
	}
}

func TestWaitRunReportsPersistentTransientErrorAtTimeout(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "error code: 502", http.StatusBadGateway)
	}))
	defer srv.Close()
	c := &cli{server: srv.URL, token: "kern_test"}
	err := c.waitRun(context.Background(), "r1", "1ms", "60ms", false)
	if err == nil || !strings.Contains(err.Error(), "timed out") || !strings.Contains(err.Error(), "502") {
		t.Fatalf("waitRun persistent 502 err = %v, want clear timeout with transient error", err)
	}
}

func TestTriggerTrustLevelAndShowRunFailureHints(t *testing.T) {
	var mu sync.Mutex
	var triggerBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/api/v1/projects/demo/workflows" && r.Method == http.MethodGet:
			_, _ = w.Write([]byte(`{"workflows":[{"id":"w1","path":".github/workflows/ci.yml","name":"CI"}]}`))
		case r.URL.Path == "/api/v1/projects/demo/workflows/w1/runs" && r.Method == http.MethodPost:
			_ = json.NewDecoder(r.Body).Decode(&triggerBody)
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"run":{"id":"r1","run_number":3,"status":"queued"}}`))
		case r.URL.Path == "/api/v1/runs/r1" && r.Method == http.MethodGet:
			exit := 1
			_ = json.NewEncoder(w).Encode(runDetail{
				Run: run{ID: "r1", RunNumber: 3, Status: "completed", Conclusion: "failure", Event: "pull_request"},
				Jobs: []job{{
					JobKey: "build", Key: "build", Name: "Build", Conclusion: "failure",
					Error: "privilege_required: job requested privileged runtime capabilities",
					Steps: []step{{Number: 1, Name: "runtime-verify", Status: "completed", Conclusion: "failure", ExitCode: &exit}},
				}},
			})
		default:
			mu.Lock()
			_ = r
			mu.Unlock()
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	c := &cli{server: srv.URL, token: "kern_test"}
	if _, err := captureStdout(t, func() error {
		return c.cmdRuns(context.Background(), []string{"trigger", "demo", "CI", "--trust-level", "pull_request"})
	}); err != nil {
		t.Fatalf("trigger: %v", err)
	}
	mu.Lock()
	tl := triggerBody["trust_level"]
	mu.Unlock()
	if tl != "pull_request" {
		t.Fatalf("trigger trust_level = %v, want pull_request", tl)
	}
	out, err := captureStdout(t, func() error { return c.showRun(context.Background(), "r1") })
	if err != nil {
		t.Fatalf("showRun: %v", err)
	}
	for _, want := range []string{"error: privilege_required", "exit 1", "logs: kern runs logs r1 --failed", "diagnose: kern diagnose r1"} {
		if !strings.Contains(out, want) {
			t.Fatalf("showRun output missing %q:\n%s", want, out)
		}
	}
}

func TestMissingCapabilityLabels(t *testing.T) {
	if got := missingCapabilityLabels(runnerRow{Executor: "host", Labels: []string{"linux"}}); got != nil {
		t.Fatalf("host executor should not require container labels: %v", got)
	}
	got := missingCapabilityLabels(runnerRow{Executor: "docker", Labels: []string{"linux"}})
	if len(got) != 2 || got[0] != "kern-privileged" || got[1] != "kern-sandboxed" {
		t.Fatalf("missing labels = %v", got)
	}
	got = missingCapabilityLabels(runnerRow{Labels: []string{"kern-privileged"}})
	if len(got) != 1 || got[0] != "kern-sandboxed" {
		t.Fatalf("partial labels = %v", got)
	}
	if got := missingCapabilityLabels(runnerRow{Executor: "docker", Labels: []string{"kern-privileged", "kern-sandboxed"}}); len(got) != 0 {
		t.Fatalf("complete labels = %v", got)
	}
}
