package orchestrator

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"go.uber.org/zap"

	"github.com/dvorinka/kern/internal/blobs"
	"github.com/dvorinka/kern/internal/workflows"
)

// fakeDisk reports a chosen usage and records deletes.
type fakeDisk struct {
	blobs.Store
	free, total uint64
	deleted     []string
}

func (f *fakeDisk) Usage() (uint64, uint64, error) { return f.free, f.total, nil }
func (f *fakeDisk) Delete(key string) error        { f.deleted = append(f.deleted, key); return nil }

func TestRelieveDiskPressureEvictsGlobalLRU(t *testing.T) {
	s, ctx := testStore(t)
	p1, _, _ := fixture(t, ctx, s)
	org, err := s.FirstOrg(ctx)
	if err != nil {
		t.Fatal(err)
	}
	p2, err := s.CreateProject(ctx, org.ID, "it-disk-"+uuid.NewString()[:8], "it", "", "it/disk", "", "main")
	if err != nil {
		t.Fatal(err)
	}
	// Least recently used first: oldest (p1), middle (p2), newest (p1).
	for _, e := range []struct {
		project uuid.UUID
		key     string
		size    int64
		hours   int
	}{{p1, "oldest", 4, 3}, {p2.ID, "middle", 6, 2}, {p1, "newest", 5, 1}} {
		ce, err := s.SaveCacheEntry(ctx, e.project, e.key, "v1", "trusted", "blob-"+e.key, e.size)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.Pool().Exec(ctx, `UPDATE cache_entries SET last_used_at = now() - make_interval(hours => $2) WHERE id = $1`, ce.ID, e.hours); err != nil {
			t.Fatal(err)
		}
	}

	disk := &fakeDisk{free: 20, total: 100}
	o := New(s, zap.NewNop(), workflows.Compiler{})
	o.Blobs = disk
	o.BlobMinFreePercent = 15

	o.relieveDiskPressure(ctx)
	if len(disk.deleted) != 0 {
		t.Fatalf("evicted %v above the floor", disk.deleted)
	}

	// 8 free against a floor of 15: 7 bytes needed. oldest (4) is not
	// enough, oldest+middle (10) is, so newest stays — across projects.
	disk.free = 8
	o.relieveDiskPressure(ctx)
	got := map[string]bool{}
	for _, k := range disk.deleted {
		got[k] = true
	}
	if len(got) != 2 || !got["blob-oldest"] || !got["blob-middle"] {
		t.Fatalf("evicted %v, want blob-oldest and blob-middle", disk.deleted)
	}
	var left []string
	rows, err := s.Pool().Query(ctx, `SELECT key FROM cache_entries`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var k string
		_ = rows.Scan(&k)
		left = append(left, k)
	}
	rows.Close()
	if len(left) != 1 || left[0] != "newest" {
		t.Fatalf("cache left %v, want [newest]", left)
	}

	// Nearly full: the last entry goes, then with nothing left to evict the
	// next pass raises the (hourly) alarm instead.
	disk.free, disk.deleted = 1, nil
	o.relieveDiskPressure(ctx)
	if len(disk.deleted) != 1 || disk.deleted[0] != "blob-newest" || !o.lastDiskAlarm.IsZero() {
		t.Fatalf("deleted %v alarm %v", disk.deleted, o.lastDiskAlarm)
	}
	o.relieveDiskPressure(ctx)
	if len(disk.deleted) != 1 || time.Since(o.lastDiskAlarm) > time.Minute {
		t.Fatalf("deleted %v alarm %v", disk.deleted, o.lastDiskAlarm)
	}
}
