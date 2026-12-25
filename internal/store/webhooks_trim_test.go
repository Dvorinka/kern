package store

import (
	"bytes"
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/google/uuid"
)

func webhookDeliveryRowID(t *testing.T, ctx context.Context, s *Store, deliveryID string) uuid.UUID {
	t.Helper()
	var id uuid.UUID
	if err := s.Pool().QueryRow(ctx, `SELECT id FROM webhook_deliveries WHERE delivery_id = $1`, deliveryID).Scan(&id); err != nil {
		t.Fatalf("lookup delivery %s: %v", deliveryID, err)
	}
	return id
}

func TestIgnoredWebhookPayloadTrimmedOnProcessed(t *testing.T) {
	s, ctx := testStore(t)
	org, err := s.FirstOrg(ctx)
	if err != nil {
		t.Fatalf("org: %v", err)
	}
	payload := []byte(`{"action":"completed","repository":{"full_name":"acme/repo"},"check_suite":{"id":42}}`)

	deliveries := []struct {
		key    string
		event  string
		status string
		detail string
	}{
		{"ignored-" + uuid.NewString(), "check_suite", "ignored", "no workflows subscribed to check_suite"},
		{"processed-" + uuid.NewString(), "push", "processed", "started: CI #1"},
		{"failed-" + uuid.NewString(), "push", "failed", "github compare failed"},
	}
	for _, d := range deliveries {
		fresh, err := s.SaveWebhookDelivery(ctx, "github", d.key, d.event, payload, &org.ID)
		if err != nil || !fresh {
			t.Fatalf("save %s fresh=%v err=%v", d.status, fresh, err)
		}
		if err := s.MarkWebhookProcessed(ctx, d.key, d.status, d.detail); err != nil {
			t.Fatalf("mark %s: %v", d.status, err)
		}
	}

	ignoredID := webhookDeliveryRowID(t, ctx, s, deliveries[0].key)
	ignored, err := s.WebhookDelivery(ctx, org.ID, ignoredID)
	if err != nil {
		t.Fatalf("load ignored: %v", err)
	}
	var stub map[string]any
	if err := json.Unmarshal(ignored.Payload, &stub); err != nil {
		t.Fatalf("trimmed payload not valid JSON: %v (%s)", err, ignored.Payload)
	}
	if stub["trimmed"] != true || stub["event"] != "check_suite" || stub["repo"] != "acme/repo" {
		t.Fatalf("ignored payload stub = %v, want trimmed/event/repo metadata", stub)
	}
	if bytes.Contains(ignored.Payload, []byte("check_suite\":{\"id\"")) || bytes.Contains(ignored.Payload, []byte(`"action"`)) {
		t.Fatalf("ignored payload still carries full body: %s", ignored.Payload)
	}
	if ignored.Status != "ignored" || ignored.Error != deliveries[0].detail || ignored.Event != "check_suite" {
		t.Fatalf("ignored metadata changed: status=%q error=%q event=%q",
			ignored.Status, ignored.Error, ignored.Event)
	}
	if ignored.ProcessedAt == nil || ignored.ReceivedAt.IsZero() {
		t.Fatalf("ignored timestamps lost: received=%v processed=%v", ignored.ReceivedAt, ignored.ProcessedAt)
	}
	var orgID uuid.UUID
	if err := s.Pool().QueryRow(ctx, `SELECT org_id FROM webhook_deliveries WHERE id = $1`, ignoredID).Scan(&orgID); err != nil {
		t.Fatalf("org lookup: %v", err)
	}
	if orgID != org.ID {
		t.Fatalf("ignored org_id = %s, want %s", orgID, org.ID)
	}

	for _, d := range deliveries[1:] {
		id := webhookDeliveryRowID(t, ctx, s, d.key)
		got, err := s.WebhookDelivery(ctx, org.ID, id)
		if err != nil {
			t.Fatalf("load %s: %v", d.status, err)
		}
		if !bytes.Contains(got.Payload, []byte("acme/repo")) || !bytes.Contains(got.Payload, []byte(`"check_suite"`)) {
			t.Fatalf("%s payload was trimmed: %s", d.status, got.Payload)
		}
		if got.Status != d.status || got.Error != d.detail || got.ProcessedAt == nil {
			t.Fatalf("%s metadata changed: status=%q error=%q processed=%v",
				d.status, got.Status, got.Error, got.ProcessedAt)
		}
	}
}

func TestPruneIgnoredWebhookDeliveries(t *testing.T) {
	s, ctx := testStore(t)
	org, err := s.FirstOrg(ctx)
	if err != nil {
		t.Fatalf("org: %v", err)
	}
	payload := []byte(`{"repository":{"full_name":"acme/repo"}}`)
	saveMarked := func(key, status string, age time.Duration) uuid.UUID {
		t.Helper()
		if fresh, err := s.SaveWebhookDelivery(ctx, "github", key, "check_suite", payload, &org.ID); err != nil || !fresh {
			t.Fatalf("save %s fresh=%v err=%v", key, fresh, err)
		}
		if err := s.MarkWebhookProcessed(ctx, key, status, "detail"); err != nil {
			t.Fatalf("mark %s: %v", key, err)
		}
		id := webhookDeliveryRowID(t, ctx, s, key)
		if age > 0 {
			if _, err := s.Pool().Exec(ctx, `
				UPDATE webhook_deliveries SET received_at = now() - make_interval(secs => $2)
				WHERE id = $1`, id, int64(age.Seconds())); err != nil {
				t.Fatalf("age delivery: %v", err)
			}
		}
		return id
	}
	oldIgnored := saveMarked("old-ignored-"+uuid.NewString(), "ignored", 100*time.Hour)
	recentIgnored := saveMarked("recent-ignored-"+uuid.NewString(), "ignored", 0)
	oldProcessed := saveMarked("old-processed-"+uuid.NewString(), "processed", 40*24*time.Hour)
	oldFailed := saveMarked("old-failed-"+uuid.NewString(), "failed", 40*24*time.Hour)

	if n, err := s.PruneIgnoredWebhookDeliveries(ctx, 0); err != nil || n != 0 {
		t.Fatalf("disabled prune = %d err=%v, want 0 nil", n, err)
	}
	n, err := s.PruneIgnoredWebhookDeliveries(ctx, 72*time.Hour)
	if err != nil {
		t.Fatalf("prune ignored: %v", err)
	}
	if n != 1 {
		t.Fatalf("ignored pruned rows = %d, want 1", n)
	}
	exists := func(id uuid.UUID) bool {
		var c int
		if err := s.Pool().QueryRow(ctx, `SELECT count(*) FROM webhook_deliveries WHERE id = $1`, id).Scan(&c); err != nil {
			t.Fatalf("count row: %v", err)
		}
		return c == 1
	}
	if exists(oldIgnored) {
		t.Fatal("old ignored delivery was not pruned")
	}
	for _, keep := range []uuid.UUID{recentIgnored, oldProcessed, oldFailed} {
		if !exists(keep) {
			t.Fatalf("row %s should remain after ignored prune", keep)
		}
	}
	if n, err := s.PruneWebhookDeliveries(ctx, 30*24*time.Hour); err != nil || n != 2 {
		t.Fatalf("general prune = %d err=%v, want 2", n, err)
	}
	if !exists(recentIgnored) {
		t.Fatal("recent ignored delivery must remain under general 30d retention")
	}
	if exists(oldProcessed) || exists(oldFailed) {
		t.Fatal("processed/failed rows past 30d should be pruned by general retention")
	}
}

func TestPruneIgnoredWebhookDeliveriesBatches(t *testing.T) {
	s, ctx := testStore(t)
	if _, err := s.Pool().Exec(ctx, `
		INSERT INTO webhook_deliveries
			(provider, delivery_id, event, payload, status, received_at, processed_at)
		SELECT 'github', 'bulk-' || g, 'push', '{"trimmed":true}'::jsonb, 'ignored',
		       now() - interval '100 hours', now() - interval '100 hours'
		FROM generate_series(1, 1005) g`); err != nil {
		t.Fatalf("seed bulk ignored deliveries: %v", err)
	}
	n, err := s.PruneIgnoredWebhookDeliveries(ctx, 72*time.Hour)
	if err != nil {
		t.Fatalf("prune bulk: %v", err)
	}
	if n != 1005 {
		t.Fatalf("pruned bulk rows = %d, want 1005", n)
	}
	var left int
	if err := s.Pool().QueryRow(ctx, `SELECT count(*) FROM webhook_deliveries`).Scan(&left); err != nil {
		t.Fatalf("count leftover: %v", err)
	}
	if left != 0 {
		t.Fatalf("leftover rows = %d, want 0", left)
	}
}
