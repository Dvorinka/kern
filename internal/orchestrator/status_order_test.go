package orchestrator

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/dvorinka/kern/internal/store"
)

// A run created and immediately skipped/cancelled enqueues pending and terminal
// status back-to-back. Those reports must never race: a late pending write can
// reset the GitHub check to pending forever.
func TestStatusReportsPerRunAreSerialized(t *testing.T) {
	o := &Orchestrator{}
	run := store.Run{ID: uuid.New()}
	other := store.Run{ID: uuid.New()}
	firstEntered := make(chan struct{})
	release := make(chan struct{})
	otherDone := make(chan struct{})

	var mu sync.Mutex
	var got []string
	o.PostStatus = func(ctx context.Context, r store.Run, state string) {
		if r.ID == other.ID {
			close(otherDone)
			return
		}
		mu.Lock()
		got = append(got, state)
		mu.Unlock()
		if state == "pending" {
			close(firstEntered)
			select {
			case <-release:
			case <-ctx.Done():
			}
		}
	}

	ctx := context.Background()
	o.reportStatus(ctx, run, "pending")
	<-firstEntered
	o.reportStatus(ctx, run, "success")
	o.reportStatus(ctx, other, "pending")

	select {
	case <-otherDone:
	case <-time.After(time.Second):
		t.Fatal("another run's status was blocked by a slow run")
	}
	mu.Lock()
	n := len(got)
	mu.Unlock()
	if n != 1 {
		t.Fatalf("terminal status ran concurrently with pending, got %v", got)
	}

	close(release)
	waitCtx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	if !o.waitStatuses(waitCtx) {
		t.Fatal("status workers did not drain")
	}
	mu.Lock()
	defer mu.Unlock()
	if len(got) != 2 || got[0] != "pending" || got[1] != "success" {
		t.Fatalf("status order = %v, want [pending success]", got)
	}
}
