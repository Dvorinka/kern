package store

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestTrimProcessedWebhookPayloads(t *testing.T) {
	s, ctx := testStore(t)
	org, err := s.FirstOrg(ctx)
	if err != nil {
		t.Fatalf("org: %v", err)
	}
	payload := []byte(`{"action":"push","repository":{"full_name":"acme/bloat"},"commits":[{"id":"1"}]}`)
	saveAt := func(key, status string, age time.Duration) uuid.UUID {
		t.Helper()
		if fresh, err := s.SaveWebhookDelivery(ctx, "github", key, "push", payload, &org.ID); err != nil || !fresh {
			t.Fatalf("save %s fresh=%v err=%v", key, fresh, err)
		}
		if status != "" {
			if err := s.MarkWebhookProcessed(ctx, key, status, "ok"); err != nil {
				t.Fatalf("mark %s: %v", key, err)
			}
		}
		id := webhookDeliveryRowID(t, ctx, s, key)
		if age > 0 {
			if _, err := s.Pool().Exec(ctx, `
				UPDATE webhook_deliveries
				SET received_at = now() - make_interval(secs => $2),
				    processed_at = CASE WHEN processed_at IS NOT NULL THEN now() - make_interval(secs => $2) ELSE NULL END
				WHERE id = $1`, id, int64(age.Seconds())); err != nil {
				t.Fatalf("age %s: %v", key, err)
			}
		}
		return id
	}

	oldProc := saveAt("old-proc-"+uuid.NewString(), "processed", 30*time.Hour)
	newProc := saveAt("new-proc-"+uuid.NewString(), "processed", time.Hour)
	oldFailed := saveAt("old-fail-"+uuid.NewString(), "failed", 48*time.Hour)

	if n, err := s.TrimProcessedWebhookPayloads(ctx, 0, 10); err != nil || n != 0 {
		t.Fatalf("disabled trim = %d err=%v, want 0 nil", n, err)
	}
	n, err := s.TrimProcessedWebhookPayloads(ctx, 24*time.Hour, 10)
	if err != nil {
		t.Fatalf("trim processed: %v", err)
	}
	if n != 1 {
		t.Fatalf("trimmed rows = %d, want 1", n)
	}
	// Running again must skip already-trimmed rows.
	if n2, err := s.TrimProcessedWebhookPayloads(ctx, 24*time.Hour, 10); err != nil || n2 != 0 {
		t.Fatalf("second trim = %d err=%v, want 0 nil", n2, err)
	}

	gotOld, err := s.WebhookDelivery(ctx, org.ID, oldProc)
	if err != nil {
		t.Fatalf("load old processed: %v", err)
	}
	var stub map[string]any
	if err := json.Unmarshal(gotOld.Payload, &stub); err != nil {
		t.Fatalf("stub json: %v", err)
	}
	if stub["trimmed"] != true || stub["event"] != "push" || stub["repo"] != "acme/bloat" {
		t.Fatalf("trimmed stub = %v", stub)
	}
	gotNew, _ := s.WebhookDelivery(ctx, org.ID, newProc)
	var newMap map[string]any
	_ = json.Unmarshal(gotNew.Payload, &newMap)
	if newMap["trimmed"] == true {
		t.Fatalf("recent processed payload trimmed prematurely: %s", gotNew.Payload)
	}
	gotFail, _ := s.WebhookDelivery(ctx, org.ID, oldFailed)
	var failMap map[string]any
	_ = json.Unmarshal(gotFail.Payload, &failMap)
	if failMap["trimmed"] == true {
		t.Fatalf("failed payload must not be trimmed: %s", gotFail.Payload)
	}
}

func TestBackfillWorkflowVersionBodies(t *testing.T) {
	s, ctx := testStore(t)
	_, wid, _ := fixture(t, ctx, s)
	content := "name: Legacy\non: push\njobs:\n  test:\n    runs-on: ubuntu-latest\n    steps:\n      - run: echo ok\n"
	parsed := `{"name":"Legacy"}`
	var id1, id2 uuid.UUID
	for i, dst := range []*uuid.UUID{&id1, &id2} {
		sha := "legacy-sha-" + string(rune('1'+i))
		if err := s.Pool().QueryRow(ctx, `
			INSERT INTO workflow_versions (workflow_id, commit_sha, content, parsed, valid, diagnostics, deps, trusted, content_sha256)
			VALUES ($1, $2, $3, $4::jsonb, true, '[]'::jsonb, '{}'::jsonb, true, '')
			RETURNING id`, wid, sha, content, parsed).Scan(dst); err != nil {
			t.Fatalf("seed legacy version %d: %v", i, err)
		}
	}

	n, err := s.BackfillWorkflowVersionBodies(ctx, 10)
	if err != nil {
		t.Fatalf("backfill: %v", err)
	}
	if n != 2 {
		t.Fatalf("backfilled rows = %d, want 2", n)
	}
	if n2, err := s.BackfillWorkflowVersionBodies(ctx, 10); err != nil || n2 != 0 {
		t.Fatalf("second backfill = %d err=%v, want 0 nil", n2, err)
	}

	v1, err := s.WorkflowVersion(ctx, id1)
	if err != nil || v1.Content != content {
		t.Fatalf("loaded backfilled v1 mismatch: err=%v content=%q", err, v1.Content)
	}
	var inlineLeft int
	var sha1, sha2 string
	if err := s.Pool().QueryRow(ctx, `SELECT count(*) FROM workflow_versions WHERE id IN ($1, $2) AND (content <> '' OR parsed IS NOT NULL OR content_sha256 = '')`, id1, id2).Scan(&inlineLeft); err != nil {
		t.Fatal(err)
	}
	if inlineLeft != 0 {
		t.Fatalf("inline legacy columns still populated on %d rows", inlineLeft)
	}
	if err := s.Pool().QueryRow(ctx, `SELECT content_sha256 FROM workflow_versions WHERE id = $1`, id1).Scan(&sha1); err != nil {
		t.Fatal(err)
	}
	if err := s.Pool().QueryRow(ctx, `SELECT content_sha256 FROM workflow_versions WHERE id = $1`, id2).Scan(&sha2); err != nil {
		t.Fatal(err)
	}
	if sha1 == "" || sha1 != sha2 {
		t.Fatalf("expected deduplicated shared content_sha256, got %q vs %q", sha1, sha2)
	}
}

func TestTrimOldStepSpecs(t *testing.T) {
	s, ctx := testStore(t)
	pid, wid, vid := fixture(t, ctx, s)

	seedStep := func(status string, age time.Duration) uuid.UUID {
		t.Helper()
		run, err := s.CreateRun(ctx, CreateRunParams{
			ProjectID: pid, WorkflowID: wid, WorkflowVersionID: vid,
			Event: "push", Ref: "refs/heads/main", TrustLevel: "trusted",
		}, []JobSeed{{
			Key: "build", JobKey: "build", Name: "Build", Needs: []string{},
			RunsOn: []string{"ubuntu-latest"}, Image: "ubuntu:24.04", TimeoutSeconds: 600,
		}})
		if err != nil {
			t.Fatalf("create run: %v", err)
		}
		jobs, err := s.JobsForRun(ctx, run.ID)
		if err != nil || len(jobs) != 1 {
			t.Fatalf("jobs: %v len=%d", err, len(jobs))
		}
		var stepID uuid.UUID
		if err := s.Pool().QueryRow(ctx, `
			INSERT INTO steps (job_id, number, key, name, spec, status, conclusion, log_ref)
			VALUES ($1, 1, '1', 'Run', '{"run":"echo hello"}'::jsonb, 'completed', 'success', 'logs/keep')
			RETURNING id`, jobs[0].ID).Scan(&stepID); err != nil {
			t.Fatalf("insert step: %v", err)
		}
		if status == "completed" || status == "cancelled" {
			if _, err := s.Pool().Exec(ctx, `
				UPDATE workflow_runs SET status = $2, conclusion = 'success',
				       completed_at = now() - make_interval(secs => $3)
				WHERE id = $1`, run.ID, status, int64(age.Seconds())); err != nil {
				t.Fatalf("finish run: %v", err)
			}
		} else {
			if _, err := s.Pool().Exec(ctx, `UPDATE workflow_runs SET status = $2 WHERE id = $1`, run.ID, status); err != nil {
				t.Fatalf("set active run: %v", err)
			}
		}
		return stepID
	}

	oldDone := seedStep("completed", 200*time.Hour)
	oldCancel := seedStep("cancelled", 200*time.Hour)
	recentDone := seedStep("completed", time.Hour)
	activeRun := seedStep("in_progress", 200*time.Hour)

	if n, err := s.TrimOldStepSpecs(ctx, 0, 10); err != nil || n != 0 {
		t.Fatalf("disabled trim = %d err=%v, want 0 nil", n, err)
	}
	n, err := s.TrimOldStepSpecs(ctx, 168*time.Hour, 10)
	if err != nil {
		t.Fatalf("trim step specs: %v", err)
	}
	if n != 2 {
		t.Fatalf("trimmed step specs = %d, want 2", n)
	}
	check := func(id uuid.UUID, wantEmpty bool) {
		t.Helper()
		var spec, logRef string
		if err := s.Pool().QueryRow(ctx, `SELECT spec::text, log_ref FROM steps WHERE id = $1`, id).Scan(&spec, &logRef); err != nil {
			t.Fatal(err)
		}
		if logRef != "logs/keep" {
			t.Fatalf("step %s log_ref corrupted: %q", id, logRef)
		}
		if wantEmpty && spec != "{}" {
			t.Fatalf("step %s spec = %s, want {}", id, spec)
		}
		if !wantEmpty && spec == "{}" {
			t.Fatalf("step %s spec was trimmed unexpectedly", id)
		}
	}
	check(oldDone, true)
	check(oldCancel, true)
	check(recentDone, false)
	check(activeRun, false)
}
