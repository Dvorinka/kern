package api

import (
	"testing"

	"github.com/dvorinka/kern/internal/config"
)

func TestWebhookQueueScaleAndWakeCoalescing(t *testing.T) {
	if webhookWorkerCount != 16 {
		t.Fatalf("webhookWorkerCount = %d, want 16", webhookWorkerCount)
	}
	s := &Server{Cfg: &config.Config{}, webhookSweepWake: make(chan struct{}, 1)}
	s.wakeWebhookSweep()
	s.wakeWebhookSweep()
	select {
	case <-s.webhookSweepWake:
	default:
		t.Fatal("wakeWebhookSweep did not signal channel")
	}
	select {
	case <-s.webhookSweepWake:
		t.Fatal("wakeWebhookSweep did not coalesce")
	default:
	}
}
