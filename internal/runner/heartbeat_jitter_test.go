package runner

import (
	"testing"
	"time"
)

func TestHeartbeatIntervalJitterBounds(t *testing.T) {
	seen := map[time.Duration]bool{}
	for range 200 {
		d := heartbeatInterval()
		if d < 8500*time.Millisecond || d > 11500*time.Millisecond {
			t.Fatalf("heartbeatInterval = %v, want [8.5s, 11.5s]", d)
		}
		seen[d] = true
	}
	if len(seen) < 10 {
		t.Fatalf("expected jittered heartbeat intervals, got only %d distinct values", len(seen))
	}
}
