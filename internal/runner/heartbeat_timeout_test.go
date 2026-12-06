package runner

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"go.uber.org/zap"
)

func TestHeartbeatTimeoutDefaultsAndOverride(t *testing.T) {
	aDefault := &Agent{log: zap.NewNop()}
	if got := aDefault.heartbeatTimeout(); got != 20*time.Second {
		t.Fatalf("default heartbeatTimeout = %v, want 20s", got)
	}
	aCustom := &Agent{cfg: Config{HeartbeatTimeout: 35 * time.Second}, log: zap.NewNop()}
	if got := aCustom.heartbeatTimeout(); got != 35*time.Second {
		t.Fatalf("custom heartbeatTimeout = %v, want 35s", got)
	}
}

func TestSendHeartbeatRespectsConfiguredTimeout(t *testing.T) {
	var serverDelay time.Duration
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if serverDelay > 0 {
			select {
			case <-time.After(serverDelay):
			case <-r.Context().Done():
				return
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(heartbeatResponse{Env: map[string]string{"A": "1"}})
	}))
	defer srv.Close()

	a := &Agent{
		cfg:     Config{WorkRoot: t.TempDir(), Concurrency: 1, HeartbeatTimeout: 80 * time.Millisecond},
		c:       newClient(srv.URL, "tok"),
		sampler: hostSampler{},
		log:     zap.NewNop(),
	}

	serverDelay = 15 * time.Millisecond
	if resp, err := a.sendHeartbeat(context.Background()); err != nil || resp.Env["A"] != "1" {
		t.Fatalf("fast heartbeat failed: resp=%+v err=%v", resp, err)
	}

	serverDelay = 250 * time.Millisecond
	if _, err := a.sendHeartbeat(context.Background()); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("slow heartbeat error = %v, want context.DeadlineExceeded", err)
	}
}
