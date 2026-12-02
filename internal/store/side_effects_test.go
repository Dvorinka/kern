package store

import (
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestTimeoutOverdueJobs(t *testing.T) {
	s, ctx := testStore(t)
	pid, wid, vid := fixture(t, ctx, s)
	_, jobs := seedRun(t, ctx, s, CreateRunParams{
		ProjectID: pid, WorkflowID: wid, WorkflowVersionID: vid,
		Event: "push", Ref: "refs/heads/main", TrustLevel: "trusted",
	}, 3)
	r := runner(t, ctx, s, "watch")
	first, err := s.ClaimJob(ctx, r.ID, time.Minute)
	if err != nil || first == nil {
		t.Fatalf("claim overdue: %v", err)
	}
	second, err := s.ClaimJob(ctx, r.ID, time.Minute)
	if err != nil || second == nil {
		t.Fatalf("claim fresh: %v", err)
	}
	if _, err := s.pool.Exec(ctx, `
		UPDATE jobs SET started_at = now() - interval '2 minutes', timeout_seconds = 30
		WHERE id = $1`, first.Job.ID); err != nil {
		t.Fatal(err)
	}
	env, err := s.EnsureEnvironment(ctx, pid, "prod")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateDeployment(ctx, pid, env.ID, first.Run.ID, first.Job.ID, "refs/heads/main", "abc", "", nil); err != nil {
		t.Fatal(err)
	}

	n, err := s.TimeoutOverdueJobs(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("timed out %d jobs, want 1", n)
	}
	over, _ := s.Job(ctx, first.Job.ID)
	if over.Status != "completed" || over.Conclusion != "failure" || over.Error != "job exceeded timeout-minutes" {
		t.Fatalf("overdue = %s/%s %q", over.Status, over.Conclusion, over.Error)
	}
	if over.LeaseExpiresAt != nil {
		t.Fatal("timeout should drop the lease")
	}
	fresh, _ := s.Job(ctx, second.Job.ID)
	if fresh.Status != "in_progress" {
		t.Fatalf("in-window job = %s, want in_progress", fresh.Status)
	}
	var queued int
	for _, j := range jobs {
		if j.ID == first.Job.ID || j.ID == second.Job.ID {
			continue
		}
		got, _ := s.Job(ctx, j.ID)
		if got.Status == "queued" {
			queued++
		}
	}
	if queued != 1 {
		t.Fatalf("queued jobs left = %d, want 1", queued)
	}
	dep, err := s.DeploymentForJob(ctx, first.Job.ID)
	if err != nil || dep.Status != "failure" {
		t.Fatalf("deployment = %+v err=%v", dep, err)
	}
}

func TestCacheLookupAndEviction(t *testing.T) {
	s, ctx := testStore(t)
	pid, _, _ := fixture(t, ctx, s)
	exact, err := s.SaveCacheEntry(ctx, pid, "sum-key", "v1", "trusted", "blob-exact", 10)
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(20 * time.Millisecond)
	other, err := s.SaveCacheEntry(ctx, pid, "sum-key-other", "v1", "trusted", "blob-other", 11)
	if err != nil {
		t.Fatal(err)
	}
	got, err := s.CacheLookup(ctx, pid, "sum-key", "", []string{"", "sum-"}, []string{"trusted"})
	if err != nil || got.BlobRef != "blob-exact" {
		t.Fatalf("exact lookup = %q err=%v, want blob-exact", got.BlobRef, err)
	}
	got, err = s.CacheLookup(ctx, pid, "missing", "", []string{"", "sum-"}, []string{"trusted"})
	if err != nil || got.ID != other.ID {
		t.Fatalf("prefix lookup = %s err=%v, want newer prefix %s", got.ID, err, other.ID)
	}
	if _, err := s.CacheLookup(ctx, pid, "missing", "", []string{""}, []string{"trusted"}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("empty prefix = %v, want not found", err)
	}
	if _, err := s.CacheLookup(ctx, pid, "sum-key", "", nil, []string{"fork"}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("wrong scope = %v, want not found", err)
	}
	if _, err := s.SaveCacheEntry(ctx, pid, "sum-key", "v1", "trusted", "blob-again", 1); !errors.Is(err, ErrExists) {
		t.Fatalf("duplicate save = %v, want ErrExists", err)
	}
	if _, err := s.SaveCacheEntry(ctx, pid, "sum-key", "v2", "trusted", "blob-v2", 1); err != nil {
		t.Fatalf("new version: %v", err)
	}

	kept, err := s.SaveCacheEntry(ctx, pid, "kept", "v1", "trusted", "blob-kept", 1)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.pool.Exec(ctx, `
		UPDATE cache_entries SET last_used_at = now() - interval '2 hours' WHERE id = $1`, exact.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.pool.Exec(ctx, `
		UPDATE cache_entries SET expires_at = now() - interval '1 minute' WHERE id = $1`, other.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.pool.Exec(ctx, `
		UPDATE cache_entries SET last_used_at = now() - interval '2 hours' WHERE id = $1`, kept.ID); err != nil {
		t.Fatal(err)
	}
	s.TouchCache(ctx, kept.ID)

	refs, err := s.DeleteStaleCacheEntries(ctx, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	gotRefs := map[string]bool{}
	for _, ref := range refs {
		gotRefs[ref] = true
	}
	if !gotRefs["blob-exact"] || !gotRefs["blob-other"] || gotRefs["blob-kept"] || gotRefs["blob-v2"] {
		t.Fatalf("evicted %v", refs)
	}
}

func TestCacheOverflowEviction(t *testing.T) {
	s, ctx := testStore(t)
	pid, _, _ := fixture(t, ctx, s)
	oldest, err := s.SaveCacheEntry(ctx, pid, "oldest", "v1", "trusted", "blob-oldest", 1)
	if err != nil {
		t.Fatal(err)
	}
	middle, err := s.SaveCacheEntry(ctx, pid, "middle", "v1", "trusted", "blob-middle", 6)
	if err != nil {
		t.Fatal(err)
	}
	newest, err := s.SaveCacheEntry(ctx, pid, "newest", "v1", "trusted", "blob-newest", 4)
	if err != nil {
		t.Fatal(err)
	}
	for id, hours := range map[uuid.UUID]int{oldest.ID: 3, middle.ID: 2, newest.ID: 1} {
		if _, err := s.pool.Exec(ctx, `
			UPDATE cache_entries SET last_used_at = now() - make_interval(hours => $2)
			WHERE id = $1`, id, hours); err != nil {
			t.Fatal(err)
		}
	}

	// A second project over the same limit is not part of this eviction scan.
	org, err := s.FirstOrg(ctx)
	if err != nil {
		t.Fatal(err)
	}
	p2, err := s.CreateProject(ctx, org.ID, "it-overflow-"+uuid.NewString()[:8], "it", "", "it/other", "", "main")
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"other-a", "other-b"} {
		if _, err := s.SaveCacheEntry(ctx, p2.ID, key, "v1", "trusted", "blob-"+key, 6); err != nil {
			t.Fatal(err)
		}
	}

	refs, err := s.DeleteProjectCacheOverflow(ctx, pid, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(refs) != 1 || refs[0] != "blob-oldest" {
		t.Fatalf("evicted refs = %v, want only blob-oldest", refs)
	}
	if _, err := s.CacheLookup(ctx, pid, "oldest", "", nil, []string{"trusted"}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("oldest lookup = %v, want not found", err)
	}
	for _, key := range []string{"middle", "newest"} {
		if _, err := s.CacheLookup(ctx, pid, key, "", nil, []string{"trusted"}); err != nil {
			t.Fatalf("%s should fit exactly under the cap: %v", key, err)
		}
	}
	for _, key := range []string{"other-a", "other-b"} {
		if _, err := s.CacheLookup(ctx, p2.ID, key, "", nil, []string{"trusted"}); err != nil {
			t.Fatalf("other project entry %s evicted by wrong project scan: %v", key, err)
		}
	}

	// Fleet-wide sweep enforces the per-project cap independently across all projects.
	if _, err := s.pool.Exec(ctx, `
		UPDATE cache_entries SET last_used_at = now() - interval '2 hours'
		WHERE project_id = $1 AND key = 'other-a'`, p2.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.pool.Exec(ctx, `
		UPDATE cache_entries SET last_used_at = now() - interval '1 hour'
		WHERE project_id = $1 AND key = 'other-b'`, p2.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SaveCacheEntry(ctx, pid, "extra", "v1", "trusted", "blob-extra", 5); err != nil {
		t.Fatal(err)
	}
	p3, err := s.CreateProject(ctx, org.ID, "it-undercap-"+uuid.NewString()[:8], "it", "", "it/under", "", "main")
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"under-a", "under-b"} {
		if _, err := s.SaveCacheEntry(ctx, p3.ID, key, "v1", "trusted", "blob-"+key, 4); err != nil {
			t.Fatal(err)
		}
	}

	allRefs, err := s.DeleteAllProjectCacheOverflow(ctx, 10)
	if err != nil {
		t.Fatal(err)
	}
	evicted := map[string]bool{}
	for _, ref := range allRefs {
		evicted[ref] = true
	}
	if len(allRefs) != 2 || !evicted["blob-middle"] || !evicted["blob-other-a"] {
		t.Fatalf("DeleteAllProjectCacheOverflow refs = %v, want [blob-middle blob-other-a]", allRefs)
	}
	for _, gone := range []struct {
		pid uuid.UUID
		key string
	}{
		{pid, "middle"},
		{p2.ID, "other-a"},
	} {
		if _, err := s.CacheLookup(ctx, gone.pid, gone.key, "", nil, []string{"trusted"}); !errors.Is(err, ErrNotFound) {
			t.Fatalf("%s lookup = %v, want not found", gone.key, err)
		}
	}
	for _, kept := range []struct {
		pid uuid.UUID
		key string
	}{
		{pid, "newest"},
		{pid, "extra"},
		{p2.ID, "other-b"},
		{p3.ID, "under-a"},
		{p3.ID, "under-b"},
	} {
		if _, err := s.CacheLookup(ctx, kept.pid, kept.key, "", nil, []string{"trusted"}); err != nil {
			t.Fatalf("%s should remain under cap: %v", kept.key, err)
		}
	}
}

func TestWebhookDeliveryIsIdempotent(t *testing.T) {
	s, ctx := testStore(t)
	id := "delivery-" + uuid.NewString()
	fresh, err := s.SaveWebhookDelivery(ctx, "github", id, "push", []byte(`{"ok":true}`), nil)
	if err != nil || !fresh {
		t.Fatalf("first save fresh=%v err=%v", fresh, err)
	}
	again, err := s.SaveWebhookDelivery(ctx, "github", id, "push", []byte(`{"ok":true}`), nil)
	if err != nil || again {
		t.Fatalf("duplicate fresh=%v err=%v, want false", again, err)
	}
	if _, err := s.SaveWebhookDelivery(ctx, "github", id+"-bad", "push", []byte(`not-json`), nil); !errors.Is(err, errInvalidJSON) {
		t.Fatalf("invalid payload err = %v", err)
	}
}

func TestClaimStaleGithubDeliveries(t *testing.T) {
	s, ctx := testStore(t)
	suffix := uuid.NewString()
	freshID := "fresh-" + suffix
	staleID := "stale-" + suffix
	oldID := "expired-" + suffix

	for _, id := range []string{freshID, staleID, oldID} {
		if _, err := s.SaveWebhookDelivery(ctx, "github", id, "push", []byte(`{"ok":true}`), nil); err != nil {
			t.Fatalf("save %s: %v", id, err)
		}
	}
	if _, err := s.pool.Exec(ctx, `UPDATE webhook_deliveries SET received_at = now() - interval '10 minutes' WHERE delivery_id = $1`, staleID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.pool.Exec(ctx, `UPDATE webhook_deliveries SET received_at = now() - interval '25 hours' WHERE delivery_id = $1`, oldID); err != nil {
		t.Fatal(err)
	}

	// Only staleID (>30s and <24h) should be claimed.
	tasks, err := s.ClaimStaleGithubDeliveries(ctx, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(tasks) != 1 || tasks[0].DeliveryID != staleID {
		t.Fatalf("first claim = %+v, want only %s", tasks, staleID)
	}
	var status string
	var claimedAt *time.Time
	if err := s.pool.QueryRow(ctx, `SELECT status, claimed_at FROM webhook_deliveries WHERE delivery_id = $1`, staleID).Scan(&status, &claimedAt); err != nil {
		t.Fatal(err)
	}
	if status != "processing" || claimedAt == nil {
		t.Fatalf("claimed row status=%q claimed_at=%v, want processing + non-nil", status, claimedAt)
	}

	// Immediate second claim must NOT double-claim staleID even though received_at is >5m old.
	again, err := s.ClaimStaleGithubDeliveries(ctx, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(again) != 0 {
		t.Fatalf("immediate second claim = %+v, want empty", again)
	}

	// Expiring claimed_at (>5m) allows reclaiming the stuck processing delivery.
	if _, err := s.pool.Exec(ctx, `UPDATE webhook_deliveries SET claimed_at = now() - interval '6 minutes' WHERE delivery_id = $1`, staleID); err != nil {
		t.Fatal(err)
	}
	reclaimed, err := s.ClaimStaleGithubDeliveries(ctx, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(reclaimed) != 1 || reclaimed[0].DeliveryID != staleID {
		t.Fatalf("reclaim after expired lease = %+v, want %s", reclaimed, staleID)
	}

	// AbandonExpiredGithubDeliveries closes >24h unprocessed rows so they never replay.
	n, err := s.AbandonExpiredGithubDeliveries(ctx, 24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("abandoned rows = %d, want 1", n)
	}
	var oldErr string
	var oldProcessed *time.Time
	if err := s.pool.QueryRow(ctx, `SELECT status, error, processed_at FROM webhook_deliveries WHERE delivery_id = $1`, oldID).Scan(&status, &oldErr, &oldProcessed); err != nil {
		t.Fatal(err)
	}
	if status != "failed" || oldProcessed == nil || oldErr == "" {
		t.Fatalf("abandoned row = status:%q err:%q processed:%v", status, oldErr, oldProcessed)
	}
}

// Token-mode runners never re-register, so version and disk capacity must
// ride the heartbeat or they report enroll-time values forever — a stale
// version made the auto-update offer loop on the same binary.
func TestHeartbeatRefreshesVersionAndDisk(t *testing.T) {
	s, ctx := testStore(t)
	r := runner(t, ctx, s, "hb-refresh")
	if _, err := s.pool.Exec(ctx, `UPDATE runners SET version = 'v0.0.1', disk_bytes = 1 WHERE id = $1`, r.ID); err != nil {
		t.Fatal(err)
	}
	free := int64(5)
	total := int64(50)
	if err := s.Heartbeat(ctx, r.ID, HostMetrics{DiskFreeBytes: &free, DiskBytes: &total, Version: "v0.9.9"}); err != nil {
		t.Fatal(err)
	}
	got, err := s.Runner(ctx, r.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Version != "v0.9.9" || got.DiskBytes != 50 {
		t.Fatalf("version=%q disk=%d, want v0.9.9/50", got.Version, got.DiskBytes)
	}
	// An empty version or nil total must not clobber the stored values.
	if err := s.Heartbeat(ctx, r.ID, HostMetrics{}); err != nil {
		t.Fatal(err)
	}
	got, err = s.Runner(ctx, r.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Version != "v0.9.9" || got.DiskBytes != 50 {
		t.Fatalf("after empty heartbeat version=%q disk=%d, want v0.9.9/50", got.Version, got.DiskBytes)
	}
}

// The label set rides the heartbeat too — a runner enrolled before the
// name-label release keeps its stale registration-time labels until it
// re-registers, which token-mode runners never do.
func TestHeartbeatRefreshesLabels(t *testing.T) {
	s, ctx := testStore(t)
	r := runner(t, ctx, s, "hb-labels")
	if _, err := s.pool.Exec(ctx, `UPDATE runners SET labels = '{self-hosted,kern}' WHERE id = $1`, r.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.Heartbeat(ctx, r.ID, HostMetrics{Labels: []string{"self-hosted", "kern", "hb-labels", "linux-x64"}}); err != nil {
		t.Fatal(err)
	}
	got, err := s.Runner(ctx, r.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Labels) != 4 || got.Labels[2] != "hb-labels" {
		t.Fatalf("labels=%v, want name label synced", got.Labels)
	}
	// nil (old runner, no labels field) must not clobber the stored set.
	if err := s.Heartbeat(ctx, r.ID, HostMetrics{}); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Runner(ctx, r.ID); len(got.Labels) != 4 {
		t.Fatalf("after empty heartbeat labels=%v, want preserved", got.Labels)
	}
}

func TestMarkStaleRunnersOffline(t *testing.T) {
	s, ctx := testStore(t)
	fresh := runner(t, ctx, s, "fresh-hb")
	stale := runner(t, ctx, s, "stale-hb")
	if _, err := s.pool.Exec(ctx, `
		UPDATE runners SET last_heartbeat_at = now() - interval '5 minutes' WHERE id = $1`, stale.ID); err != nil {
		t.Fatal(err)
	}
	offline, err := s.MarkStaleRunnersOffline(ctx, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if len(offline) != 1 || offline[0].ID != stale.ID {
		t.Fatalf("offline = %+v, want [%s]", offline, stale.ID)
	}
	org, _ := s.FirstOrg(ctx)
	list, err := s.Runners(ctx, org.ID)
	if err != nil {
		t.Fatal(err)
	}
	status := map[uuid.UUID]string{}
	for _, r := range list {
		status[r.ID] = r.Status
	}
	if status[fresh.ID] != "online" || status[stale.ID] != "offline" {
		t.Fatalf("statuses = %v", status)
	}
}
