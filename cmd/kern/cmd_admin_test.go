package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"
)

type recordedCall struct {
	Method string
	Path   string
	Query  url.Values
	Body   map[string]any
}

func TestParseAgeAndSizeHelpers(t *testing.T) {
	for _, tc := range []struct {
		raw  string
		def  time.Duration
		want int64
	}{
		{"", 30 * 24 * time.Hour, 30 * 24 * 3600},
		{"30d", 0, 30 * 24 * 3600},
		{"2w", 0, 14 * 24 * 3600},
		{"72h", 0, 72 * 3600},
		{"0", 10 * time.Second, 0},
	} {
		got, err := parseAgeSeconds(tc.raw, tc.def)
		if err != nil || got != tc.want {
			t.Errorf("parseAgeSeconds(%q) = %d,%v want %d", tc.raw, got, err, tc.want)
		}
	}
	if _, err := parseAgeSeconds("nonsense", 0); err == nil {
		t.Error("invalid age accepted")
	}
	for raw, want := range map[string]int64{
		"": 0, "512": 512, "1KB": 1024, "1.5MB": 1572864, "2GiB": 2 << 30,
	} {
		got, err := parseByteSize(raw)
		if raw == "" {
			if got != nil || err != nil {
				t.Errorf("parseByteSize('') = %v,%v", got, err)
			}
			continue
		}
		if err != nil || got == nil || *got != want {
			t.Errorf("parseByteSize(%q) = %v,%v want %d", raw, got, err, want)
		}
	}
	if _, err := parseByteSize("-5MB"); err == nil {
		t.Error("negative size accepted")
	}
}

func TestNewAdminCLICommandsAgainstMock(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("KERN_SERVER", "")
	t.Setenv("KERN_URL", "")
	t.Setenv("KERN_TOKEN", "")
	t.Setenv("KERN_PROJECT", "")
	t.Setenv("KERN_CONTEXT", "")

	var mu sync.Mutex
	var calls []recordedCall
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if r.Body != nil {
			raw, _ := io.ReadAll(r.Body)
			if len(raw) > 0 {
				_ = json.Unmarshal(raw, &body)
			}
		}
		mu.Lock()
		calls = append(calls, recordedCall{Method: r.Method, Path: r.URL.Path, Query: r.URL.Query(), Body: body})
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		q := r.URL.Query()
		switch {
		case r.URL.Path == "/api/v1/projects/demo/delete-impact" && r.Method == "GET":
			_, _ = w.Write([]byte(`{"project_id":"11111111-1111-1111-1111-111111111111","slug":"demo","name":"Demo","archived":false,"runs":3,"active_runs":1,"jobs":4,"workflows":2,"workflow_versions":5,"secrets":1,"vars":2,"environments":1,"deployments":1,"invites":0,"artifacts":2,"artifact_bytes":100,"cache_entries":1,"cache_bytes":50,"previews":0,"test_results":0,"releases":1,"notify_deliveries":0,"step_logs":2,"step_log_bytes":20,"source_bundles":1,"blob_refs":3}`))
		case r.URL.Path == "/api/v1/projects/demo" && r.Method == "DELETE":
			_, _ = w.Write([]byte(`{"project_id":"11111111-1111-1111-1111-111111111111","slug":"demo","name":"Demo","archived":false,"runs":3,"active_runs":1,"jobs":4,"workflows":2,"workflow_versions":5,"secrets":1,"vars":2,"environments":1,"deployments":1,"invites":0,"artifacts":2,"artifact_bytes":100,"cache_entries":1,"cache_bytes":50,"previews":0,"test_results":0,"releases":1,"notify_deliveries":0,"step_logs":2,"step_log_bytes":20,"source_bundles":1,"blob_refs":3,"runs_cancelled":1,"jobs_cancelled":2,"blobs_deleted":6,"blob_errors":0}`))
		case r.URL.Path == "/api/v1/projects/demo" && r.Method == "PATCH":
			_, _ = w.Write([]byte(`{"project":{"slug":"demo","archived":true}}`))
		case r.URL.Path == "/api/v1/projects/demo/clear" && r.Method == "POST":
			_, _ = w.Write([]byte(`{"dry_run":false,"project":"demo","runs":{"dry_run":false,"runs":2,"jobs":3,"artifacts":1,"artifact_bytes":10,"step_logs":1,"step_log_bytes":5,"source_bundles":1,"blobs":3,"blobs_deleted":3},"cache_entries":{"dry_run":false,"entries":1,"bytes":20,"blobs":1,"blobs_deleted":1},"blobs_deleted":4,"blob_errors":0}`))
		case r.URL.Path == "/api/v1/runs/prune" && r.Method == "POST":
			_, _ = w.Write([]byte(`{"dry_run":true,"runs":2,"jobs":3,"artifacts":1,"artifact_bytes":10,"step_logs":1,"step_log_bytes":5,"source_bundles":1,"blobs":3,"blobs_deleted":0}`))
		case r.URL.Path == "/api/v1/runs/clear" && r.Method == "POST":
			_, _ = w.Write([]byte(`{"dry_run":true,"cleared":4}`))
		case r.URL.Path == "/api/v1/runs/r1" && r.Method == "DELETE":
			_, _ = w.Write([]byte(`{"dry_run":false,"runs":1,"jobs":2,"artifacts":1,"artifact_bytes":10,"step_logs":1,"step_log_bytes":5,"source_bundles":0,"blobs":2,"blobs_deleted":2}`))
		case r.URL.Path == "/api/v1/runs/cancel-bulk" && r.Method == "POST":
			_, _ = w.Write([]byte(`{"dry_run":true,"runs":2,"jobs":3}`))
		case r.URL.Path == "/api/v1/artifacts/prune" && r.Method == "POST":
			_, _ = w.Write([]byte(`{"dry_run":true,"entries":3,"bytes":12345,"blobs":3,"blobs_deleted":0}`))
		case r.URL.Path == "/api/v1/artifacts" && r.Method == "GET":
			// Two pages: offset 0 returns two rows, offset 2 returns one.
			if q.Get("offset") == "2" {
				_, _ = w.Write([]byte(`{"artifacts":[{"id":"a3","name":"out-3.tar.gz","size_bytes":300,"created_at":"2026-12-20T00:00:00Z","project_slug":"demo","run_number":3}],"total":3,"limit":500,"offset":2}`))
			} else {
				_, _ = w.Write([]byte(`{"artifacts":[{"id":"a1","name":"out-1.tar.gz","size_bytes":100,"created_at":"2026-12-21T00:00:00Z","project_slug":"demo","run_number":1},{"id":"a2","name":"out-2.tar.gz","size_bytes":200,"created_at":"2026-12-20T00:00:00Z","project_slug":"demo","run_number":2}],"total":3,"limit":500,"offset":0}`))
			}
		case r.URL.Path == "/api/v1/cache/prune" && r.Method == "POST":
			_, _ = w.Write([]byte(`{"dry_run":true,"entries":2,"bytes":999,"blobs":2,"blobs_deleted":0}`))
		case r.URL.Path == "/api/v1/cache" && r.Method == "GET":
			if q.Get("offset") == "2" {
				_, _ = w.Write([]byte(`{"entries":[{"id":"c3","key":"key-3","scope":"trusted","size_bytes":300,"last_used_at":"2026-12-20T00:00:00Z"}],"total":3,"limit":500,"offset":2}`))
			} else {
				_, _ = w.Write([]byte(`{"entries":[{"id":"c1","key":"key-1","scope":"trusted","size_bytes":100,"last_used_at":"2026-12-21T00:00:00Z"},{"id":"c2","key":"key-2","scope":"trusted","size_bytes":200,"last_used_at":"2026-12-20T00:00:00Z"}],"total":3,"limit":500,"offset":0}`))
			}
		case r.URL.Path == "/api/v1/queue/summary" && r.Method == "GET":
			_, _ = w.Write([]byte(`{"generated_at":"2026-12-28T00:00:00Z","totals":{"queued_jobs":4,"waiting_jobs":1,"waiting_approval_jobs":1,"in_progress_jobs":2,"queued_runs":1,"in_progress_runs":2,"awaiting_approval_runs":1,"active_runs":4,"projects_with_queue":1},"by_project":[{"project_id":"11111111-1111-1111-1111-111111111111","project_slug":"demo","queued":4,"waiting":1,"waiting_approval":1,"in_progress":2,"active_runs":4,"oldest_age_seconds":1800}],"by_workflow":[{"project_slug":"demo","workflow_id":"22222222-2222-2222-2222-222222222222","workflow_name":"CI","workflow_path":".github/workflows/ci.yml","queued":4,"waiting":1,"waiting_approval":1,"in_progress":2,"active_runs":4,"oldest_age_seconds":1800}],"by_status":[{"kind":"job","status":"queued","count":4}],"oldest":[{"id":"j1","run_id":"r1","run_number":1,"run_status":"in_progress","project_slug":"demo","workflow_name":"CI","workflow_path":".github/workflows/ci.yml","job_key":"build","name":"build","status":"queued","runs_on":["linux"],"queued_at":"2026-12-27T23:30:00Z","age_seconds":1800,"queue_reason":"behind 1 queued job"}],"waiting":[],"stuck":[],"unmatched":[],"runners":{"total":2,"online":2,"offline":0,"draining":0,"claims_paused":1,"online_slots":3,"paused":[{"id":"rr1","name":"r1","status":"online","claims_paused":"overload","concurrency":2}]},"unmatched_queued_jobs":0}`))
		case r.URL.Path == "/api/v1/queue/cleanup" && r.Method == "POST":
			_, _ = w.Write([]byte(`{"dry_run":false,"cancelled_jobs":2}`))
		case r.URL.Path == "/api/v1/system/diagnostics" && r.Method == "GET":
			_, _ = w.Write([]byte(`{"generated_at":"2026-12-28T00:00:00Z","database_bytes":612000000,"tables":[{"table":"jobs","total_bytes":1000000,"table_bytes":700000,"index_bytes":300000,"live_tuples":100,"dead_tuples":5,"seq_scans":10,"seq_tup_read":1000}],"org_row_counts":{"projects":2,"jobs":100},"storage":{"artifact_count":3219,"artifact_bytes":41000000000,"cache_count":568,"cache_bytes":26000000000,"step_log_count":10,"step_log_bytes":1000,"run_count":100,"job_count":200,"workflow_version_count":31200,"webhook_delivery_count":10600},"blob_store":{"backend":"filesystem","free_bytes":1000000,"total_bytes":2000000,"used_bytes":1000000,"min_free_percent":15},"retention":{"log_retention":"720h0m0s","last_retention_sweep":"2026-12-28T00:00:00Z"},"queue_wait_p95_seconds":420}`))
		case r.URL.Path == "/api/v1/system/maintenance" && r.Method == "POST":
			if body["action"] == "vacuum" || body["action"] == "analyze" {
				_, _ = w.Write([]byte(`{"action":"vacuum","dry_run":true,"statements":[{"table":"jobs","statement":"VACUUM (ANALYZE) \"jobs\"","executed":false}]}`))
			} else {
				_, _ = w.Write([]byte(`{"action":"prune","target":"artifacts","dry_run":true,"result":{"dry_run":true,"entries":2,"bytes":100},"blobs_deleted":0,"blob_errors":0}`))
			}
		case r.URL.Path == "/api/v1/settings" && r.Method == "GET":
			_, _ = w.Write([]byte(`{"self_heal":"off","public_ci":"off","auto_update":"off","auto_concurrency":"on","runner_autostart":"on","notify_url":"","notify_secret_set":false,"notify_events":"","notify_format":"kern","disk_alert_pct":"10","max_transient_retries":"1","toolset":"","min_runner_version":"","quarantine_dev_runners":"off","agent_webhook_url":"","agent_webhook_secret_set":false,"agent_auto_token":"off","auto_connect_repos":"off","settings":{}}`))
		case r.URL.Path == "/api/v1/projects/demo/settings" && r.Method == "GET":
			_, _ = w.Write([]byte(`{"self_heal":"inherit","fork_gate":"off","pr_trust":"off","flaky_quarantine":"off","auto_concurrency":"inherit","icon_path":"","notify_url":"","artifact_quota_mb":"0","artifact_bytes":0,"max_concurrent_jobs":"0","max_transient_retries":"inherit","prime_workflow":"","prime_auto":"off","on_pr_close":"","agent_webhook_url":"","agent_webhook_secret_set":false,"settings":{}}`))
		case strings.HasSuffix(r.URL.Path, "/settings") && r.Method == "PUT":
			_, _ = w.Write([]byte(`{"ok":true}`))
		case r.URL.Path == "/api/v1/meta":
			_, _ = w.Write([]byte(`{"name":"KERN","version":"v1.1.1","env":"test"}`))
		case r.URL.Path == "/api/v1/overview":
			_, _ = w.Write([]byte(`{"overview":{"runs_total":10,"runs_success":7,"runs_failure":2,"runs_active":3,"jobs_queued":4,"jobs_running":2,"runners_online":2,"runners_total":2,"last_run_at":"2026-12-28T00:00:00Z"},"unmatched_queued":1}`))
		case r.URL.Path == "/api/v1/runners" && r.Method == "GET":
			_, _ = w.Write([]byte(`{"runners":[{"id":"rr1","name":"r1","status":"online","labels":["linux"]},{"id":"rr2","name":"r2","status":"online","labels":["linux"]}]}`))
		case r.URL.Path == "/api/v1/runs" && r.Method == "GET":
			_, _ = w.Write([]byte(`{"runs":[],"total":0}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	c := &cli{server: srv.URL, token: "kern_test", json: true, cfg: loadConfig()}
	ctx := context.Background()

	// project delete dry-run then --yes; missing --yes fails.
	if err := c.cmdProjects(ctx, []string{"delete", "demo"}); err == nil {
		t.Fatal("projects delete without --yes must fail")
	}
	if err := c.cmdProjects(ctx, []string{"delete", "demo", "--dry-run"}); err != nil {
		t.Fatalf("projects delete dry-run: %v", err)
	}
	if err := c.cmdProjects(ctx, []string{"delete", "demo", "--yes"}); err != nil {
		t.Fatalf("projects delete --yes: %v", err)
	}
	if err := c.cmdProjects(ctx, []string{"archive", "demo", "--yes"}); err != nil {
		t.Fatalf("projects archive: %v", err)
	}
	if err := c.cmdProjects(ctx, []string{"unarchive", "demo", "--dry-run"}); err != nil {
		t.Fatalf("projects unarchive dry-run: %v", err)
	}
	if err := c.cmdProjects(ctx, []string{"clear", "demo", "--older-than", "30d", "--yes"}); err != nil {
		t.Fatalf("projects clear: %v", err)
	}

	// runs admin commands: gating, dry-run, yes.
	if err := c.cmdRuns(ctx, []string{"prune", "--project", "demo", "--status", "failed,cancelled", "--older-than", "30d"}); err == nil {
		t.Fatal("runs prune without --yes must fail")
	}
	if err := c.cmdRuns(ctx, []string{"prune", "--project", "demo", "--status", "failed,cancelled", "--older-than", "30d", "--dry-run"}); err != nil {
		t.Fatalf("runs prune dry-run: %v", err)
	}
	if err := c.cmdRuns(ctx, []string{"clear", "--project", "demo", "--status", "cancelled", "--dry-run"}); err != nil {
		t.Fatalf("runs clear dry-run: %v", err)
	}
	if err := c.cmdRuns(ctx, []string{"delete", "r1"}); err == nil {
		t.Fatal("runs delete without --yes must fail")
	}
	if err := c.cmdRuns(ctx, []string{"delete", "r1", "--yes"}); err != nil {
		t.Fatalf("runs delete --yes: %v", err)
	}
	if err := c.cmdRuns(ctx, []string{"cancel-stale", "--yes"}); err == nil {
		t.Fatal("cancel-stale without filters must fail")
	}
	if err := c.cmdRuns(ctx, []string{"cancel-stale", "--project", "demo", "--pr", "7", "--dry-run"}); err != nil {
		t.Fatalf("runs cancel-stale dry-run: %v", err)
	}

	// artifacts/cache filtered pagination + prune previews.
	out, err := captureCLIStdout(t, func() error {
		return c.cmdArtifacts(ctx, []string{"list", "--all", "--project", "demo", "--name", "out", "--older-than", "30d", "--min-size", "1MB", "--max-size", "2GB"})
	})
	if err != nil {
		t.Fatalf("artifacts list --all: %v", err)
	}
	var artifacts []artifact
	if err := json.Unmarshal([]byte(out), &artifacts); err != nil || len(artifacts) != 3 {
		t.Fatalf("artifacts --all output = %q (%v)", out, err)
	}
	out, err = captureCLIStdout(t, func() error {
		return c.cmdCache(ctx, []string{"list", "--all", "--project", "demo", "--key", "key", "--min-size", "1", "--max-size", "1GB"})
	})
	if err != nil {
		t.Fatalf("cache list --all: %v", err)
	}
	var entries []cacheEntry
	if err := json.Unmarshal([]byte(out), &entries); err != nil || len(entries) != 3 {
		t.Fatalf("cache --all output = %q (%v)", out, err)
	}
	if err := c.cmdArtifacts(ctx, []string{"prune", "--project", "demo", "--older-than", "30d", "--dry-run"}); err != nil {
		t.Fatalf("artifacts prune dry-run: %v", err)
	}
	if err := c.cmdCache(ctx, []string{"prune", "--project", "demo", "--older-than", "30d", "--dry-run"}); err != nil {
		t.Fatalf("cache prune dry-run: %v", err)
	}

	// queue summary/oldest/stuck/runners/cleanup.
	if err := c.cmdQueue(ctx, []string{"summary"}); err != nil {
		t.Fatalf("queue summary: %v", err)
	}
	for _, sub := range []string{"oldest", "waiting", "stuck", "unmatched", "runners"} {
		if err := c.cmdQueue(ctx, []string{sub}); err != nil {
			t.Fatalf("queue %s: %v", sub, err)
		}
	}
	if err := c.cmdQueue(ctx, []string{"cleanup"}); err == nil {
		t.Fatal("queue cleanup without --yes must fail")
	}
	if err := c.cmdQueue(ctx, []string{"cleanup", "--yes"}); err != nil {
		t.Fatalf("queue cleanup --yes: %v", err)
	}

	// system diagnostics + maintenance.
	if err := c.cmdSystem(ctx, []string{"diagnostics"}); err != nil {
		t.Fatalf("system diagnostics: %v", err)
	}
	if err := c.cmdSystem(ctx, []string{"maintenance", "vacuum", "--tables", "jobs,artifacts", "--dry-run"}); err != nil {
		t.Fatalf("system vacuum dry-run: %v", err)
	}
	if err := c.cmdSystem(ctx, []string{"maintenance", "vacuum"}); err == nil {
		t.Fatal("system maintenance without --yes must fail")
	}
	if err := c.cmdSystem(ctx, []string{"prune", "--target", "artifacts", "--older-than", "30d", "--dry-run"}); err != nil {
		t.Fatalf("system prune dry-run: %v", err)
	}
	if err := c.cmdSystem(ctx, []string{"prune", "--dry-run"}); err == nil {
		t.Fatal("system prune without --target must fail")
	}

	// settings keys get/set/unset/keys (including artifact_quota_mb and org keys).
	if err := c.cmdSettings(ctx, []string{"get"}); err != nil {
		t.Fatalf("settings get: %v", err)
	}
	if err := c.cmdSettings(ctx, []string{"get", "--project", "demo"}); err != nil {
		t.Fatalf("settings get project: %v", err)
	}
	if err := c.cmdSettings(ctx, []string{"keys", "--project", "demo"}); err != nil {
		t.Fatalf("settings keys: %v", err)
	}
	if err := c.cmdSettings(ctx, []string{"set", "auto_connect_repos", "on"}); err != nil {
		t.Fatalf("settings set org: %v", err)
	}
	if err := c.cmdSettings(ctx, []string{"set", "notify_format", "slack"}); err != nil {
		t.Fatalf("settings set org notify_format: %v", err)
	}
	if err := c.cmdSettings(ctx, []string{"set", "artifact_quota_mb", "1024", "--project", "demo"}); err != nil {
		t.Fatalf("settings set project artifact_quota_mb: %v", err)
	}
	if err := c.cmdSettings(ctx, []string{"set", "max_transient_retries", "3", "--project", "demo"}); err != nil {
		t.Fatalf("settings set project retries: %v", err)
	}
	if err := c.cmdSettings(ctx, []string{"set", "artifact_quota_mb", "512"}); err == nil {
		t.Fatal("project key without --project should fail")
	}
	if err := c.cmdSettings(ctx, []string{"set", "notify_secret", "inline-leak"}); err == nil {
		t.Fatal("positional secret value must be rejected")
	}
	if err := c.cmdSettings(ctx, []string{"unset", "artifact_quota_mb", "--project", "demo"}); err != nil {
		t.Fatalf("settings unset: %v", err)
	}

	// status --json includes the queue summary; top --json is a one-shot snapshot.
	out, err = captureCLIStdout(t, func() error {
		return c.cmdStatus(ctx, nil)
	})
	if err != nil {
		t.Fatalf("status: %v", err)
	}
	if !strings.Contains(out, `"queue"`) || !strings.Contains(out, `"queued_jobs": 4`) {
		t.Fatalf("status --json missing queue breakdown: %s", out)
	}
	out, err = captureCLIStdout(t, func() error {
		return c.cmdTop(ctx, nil)
	})
	if err != nil {
		t.Fatalf("top --json: %v", err)
	}
	if !strings.Contains(out, `"queue"`) || !strings.Contains(out, `"overview"`) {
		t.Fatalf("top --json missing sections: %s", out)
	}

	mu.Lock()
	defer mu.Unlock()
	var joined []string
	for _, call := range calls {
		joined = append(joined, call.Method+" "+call.Path+"?"+call.Query.Encode())
	}
	all := strings.Join(joined, "\n")
	for _, want := range []string{
		"GET /api/v1/projects/demo/delete-impact", "DELETE /api/v1/projects/demo",
		"PATCH /api/v1/projects/demo", "POST /api/v1/projects/demo/clear",
		"POST /api/v1/runs/prune", "POST /api/v1/runs/clear", "DELETE /api/v1/runs/r1",
		"POST /api/v1/runs/cancel-bulk",
		"POST /api/v1/artifacts/prune", "POST /api/v1/cache/prune",
		"GET /api/v1/queue/summary", "POST /api/v1/queue/cleanup",
		"GET /api/v1/system/diagnostics", "POST /api/v1/system/maintenance",
		"PUT /api/v1/settings", "PUT /api/v1/projects/demo/settings",
	} {
		if !strings.Contains(all, want) {
			t.Errorf("expected call %q in:\n%s", want, all)
		}
	}
	// Verify request bodies for the new settings keys.
	foundQuota, foundRetries, foundUnset := false, false, false
	foundArchiveList := false
	foundPruneBody := false
	for _, call := range calls {
		if call.Method == "PUT" && call.Path == "/api/v1/projects/demo/settings" {
			if v, ok := call.Body["artifact_quota_mb"]; ok {
				if n, ok := v.(float64); ok && n == 1024 {
					foundQuota = true
				} else if n, ok := v.(float64); ok && n == 0 {
					foundUnset = true
				}
			}
			if v, ok := call.Body["max_transient_retries"]; ok && v == "3" {
				foundRetries = true
			}
		}
		if call.Method == "PUT" && call.Path == "/api/v1/settings" {
			if call.Body["auto_connect_repos"] == "on" || call.Body["notify_format"] == "slack" {
				foundArchiveList = true
			}
		}
		if call.Method == "POST" && call.Path == "/api/v1/runs/prune" && call.Body["status"] == "failed,cancelled" &&
			call.Body["project"] == "demo" && call.Body["dry_run"] == true {
			foundPruneBody = true
		}
	}
	if !foundQuota || !foundUnset || !foundRetries {
		t.Errorf("settings PUT bodies missing expected keys quota=%v unset=%v retries=%v", foundQuota, foundUnset, foundRetries)
	}
	if !foundArchiveList {
		t.Error("org settings PUT body missing auto_connect_repos/notify_format")
	}
	if !foundPruneBody {
		t.Error("runs prune body missing filter fields")
	}
	// Filtered artifacts query parameters.
	foundArtFilter := false
	for _, call := range calls {
		if call.Method == "GET" && call.Path == "/api/v1/artifacts" {
			q := call.Query
			if q.Get("project") == "demo" && q.Get("name") == "out" &&
				q.Get("older_than_seconds") == "2592000" &&
				q.Get("min_size") == "1048576" && q.Get("max_size") == "2147483648" {
				foundArtFilter = true
			}
		}
	}
	if !foundArtFilter {
		t.Error("artifacts list did not forward filters/older_than/size to server")
	}
}
