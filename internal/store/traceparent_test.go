package store

import (
	"context"
	"testing"
	"time"

	"go.opentelemetry.io/otel/trace"
)

// R7.4: runs persist the creating request's W3C traceparent and expose it on
// the claim payload so runners can continue the trace as child spans.
func TestTraceparentPersistedAndReturnedOnClaim(t *testing.T) {
	s, ctx := testStore(t)
	pid, wid, vid := fixture(t, ctx, s)
	runner := labeledRunner(t, ctx, s, "trace-runner", []string{"self-hosted", "linux"}, "docker")

	const traceIDHex = "4bf92f3577b34da6a3ce929d0e0e4736"
	const parentIDHex = "00f067aa0ba902b7"
	tid, err := trace.TraceIDFromHex(traceIDHex)
	if err != nil {
		t.Fatalf("trace id: %v", err)
	}
	sid, err := trace.SpanIDFromHex(parentIDHex)
	if err != nil {
		t.Fatalf("span id: %v", err)
	}
	sc := trace.NewSpanContext(trace.SpanContextConfig{
		TraceID:    tid,
		SpanID:     sid,
		TraceFlags: trace.FlagsSampled,
	})
	spanCtx := trace.ContextWithSpanContext(context.Background(), sc)

	run, err := s.CreateRun(spanCtx, CreateRunParams{
		ProjectID: pid, WorkflowID: wid, WorkflowVersionID: vid,
		Event: "push", Ref: "refs/heads/main", SHA: "abc123", TrustLevel: "trusted",
	}, []JobSeed{{
		Key: "build", JobKey: "build", Name: "Build", Needs: []string{},
		RunsOn: []string{"self-hosted", "linux"}, Image: "ubuntu:24.04", TimeoutSeconds: 3600,
	}})
	if err != nil {
		t.Fatalf("create run: %v", err)
	}
	var stored string
	if err := s.Pool().QueryRow(ctx, `SELECT traceparent FROM workflow_runs WHERE id = $1`, run.ID).Scan(&stored); err != nil {
		t.Fatalf("select traceparent: %v", err)
	}
	want := "00-" + traceIDHex + "-" + parentIDHex + "-01"
	if stored != want {
		t.Fatalf("stored traceparent = %q, want %q", stored, want)
	}
	jobs, err := s.JobsForRun(ctx, run.ID)
	if err != nil || len(jobs) != 1 {
		t.Fatalf("jobs: %v len=%d", err, len(jobs))
	}
	if err := s.SetJobQueued(ctx, jobs[0].ID); err != nil {
		t.Fatalf("queue job: %v", err)
	}
	if _, err := s.PromoteQueuedRuns(ctx); err != nil {
		t.Fatalf("promote runs: %v", err)
	}

	claimed, err := s.ClaimJob(ctx, runner.ID, 30*time.Second)
	if err != nil || claimed == nil {
		t.Fatalf("claim: claimed=%v err=%v", claimed, err)
	}
	if claimed.Traceparent != want {
		t.Fatalf("claimed traceparent = %q, want %q", claimed.Traceparent, want)
	}
}
