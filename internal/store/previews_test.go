package store

import (
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestTerminalJobEndsPreviews(t *testing.T) {
	s, ctx := testStore(t)
	pid, wid, vid := fixture(t, ctx, s)
	_, jobs := seedRun(t, ctx, s, CreateRunParams{
		ProjectID: pid, WorkflowID: wid, WorkflowVersionID: vid,
		Event: "push", Ref: "refs/heads/main", TrustLevel: "trusted",
	}, 1)
	org, err := s.FirstOrg(ctx)
	if err != nil {
		t.Fatalf("org: %v", err)
	}
	var userID uuid.UUID
	if err := s.pool.QueryRow(ctx, `SELECT id FROM users ORDER BY created_at LIMIT 1`).Scan(&userID); err != nil {
		t.Fatalf("user: %v", err)
	}
	pv, err := s.CreatePreview(ctx, org.ID, pid, jobs[0].RunID, jobs[0].ID, userID, 4173, "hash", time.Hour)
	if err != nil {
		t.Fatalf("create preview: %v", err)
	}
	if _, err := s.pool.Exec(ctx, `UPDATE jobs SET status = 'cancelled', conclusion = 'cancelled' WHERE id = $1`, jobs[0].ID); err != nil {
		t.Fatalf("cancel job: %v", err)
	}
	got, err := s.Preview(ctx, pv.ID)
	if err != nil {
		t.Fatalf("preview: %v", err)
	}
	if got.State != "ended" {
		t.Fatalf("preview state = %q, want ended", got.State)
	}
}

func TestRequeuedJobKeepsPreviewOffer(t *testing.T) {
	s, ctx := testStore(t)
	pid, wid, vid := fixture(t, ctx, s)
	_, jobs := seedRun(t, ctx, s, CreateRunParams{
		ProjectID: pid, WorkflowID: wid, WorkflowVersionID: vid,
		Event: "push", Ref: "refs/heads/main", TrustLevel: "trusted",
	}, 1)
	org, err := s.FirstOrg(ctx)
	if err != nil {
		t.Fatalf("org: %v", err)
	}
	var userID uuid.UUID
	if err := s.pool.QueryRow(ctx, `SELECT id FROM users ORDER BY created_at LIMIT 1`).Scan(&userID); err != nil {
		t.Fatalf("user: %v", err)
	}
	pv, err := s.CreatePreview(ctx, org.ID, pid, jobs[0].RunID, jobs[0].ID, userID, 4173, "hash", time.Hour)
	if err != nil {
		t.Fatalf("create preview: %v", err)
	}
	if _, err := s.pool.Exec(ctx, `UPDATE jobs SET status = 'in_progress' WHERE id = $1`, jobs[0].ID); err != nil {
		t.Fatalf("start job: %v", err)
	}
	if _, err := s.pool.Exec(ctx, `UPDATE jobs SET status = 'queued' WHERE id = $1`, jobs[0].ID); err != nil {
		t.Fatalf("requeue job: %v", err)
	}
	got, err := s.Preview(ctx, pv.ID)
	if err != nil {
		t.Fatalf("preview: %v", err)
	}
	if got.State != "pending" {
		t.Fatalf("preview state = %q, want pending", got.State)
	}
}
