package telemetry

import (
	"errors"
	"strings"
	"testing"
	"time"
)

func TestRateLimitedErrorHandler(t *testing.T) {
	now := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	var msgs []string
	h := newRateLimitedErrorHandler(5*time.Minute, func(msg string) {
		msgs = append(msgs, msg)
	})
	h.now = func() time.Time { return now }

	for range 5 {
		h.Handle(errors.New("404 Not Found"))
		now = now.Add(5 * time.Second)
	}
	if len(msgs) != 1 {
		t.Fatalf("expected 1 emitted message inside interval, got %d: %v", len(msgs), msgs)
	}
	now = now.Add(5 * time.Minute)
	h.Handle(errors.New("404 Not Found"))
	if len(msgs) != 2 {
		t.Fatalf("expected 2 emitted messages after interval, got %d", len(msgs))
	}
	if !strings.Contains(msgs[1], "suppressed 4 similar errors") {
		t.Fatalf("expected suppression count in message, got %q", msgs[1])
	}
}
