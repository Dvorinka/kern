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
		cfg:     Config{WorkRoot: t.TempDir(), Concurrency: 1, HeartbeatTimeout: 250 * time.Millisecond},
		c:       newClient(srv.URL, "tok"),
		sampler: hostSampler{},
		log:     zap.NewNop(),
	}

	serverDelay = 15 * time.Millisecond
	if resp, err := a.sendHeartbeat(context.Background()); err != nil || resp.Env["A"] != "1" {
		t.Fatalf("fast heartbeat failed: resp=%+v err=%v", resp, err)
	}

	serverDelay = 600 * time.Millisecond
	if _, err := a.sendHeartbeat(context.Background()); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("slow heartbeat error = %v, want context.DeadlineExceeded", err)
	}
}

func TestHeartbeatBudget(t *testing.T) {
	oldCurrent, oldDocker, oldAvailable := cgroupCurrentFn, dockerMemUsageFn, memAvailableFn
	defer func() { cgroupCurrentFn, dockerMemUsageFn, memAvailableFn = oldCurrent, oldDocker, oldAvailable }()
	cgroupCurrentFn = func() (int64, bool) { return 1 << 30, true }
	samples := make(chan heartbeatMetrics, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var m heartbeatMetrics
		if err := json.NewDecoder(r.Body).Decode(&m); err != nil {
			t.Error(err)
		}
		samples <- m
		_, _ = w.Write([]byte("{}"))
	}))
	defer srv.Close()
	a := New(Config{WorkRoot: t.TempDir(), MemLimitBytes: 12 << 30}, zap.NewNop())
	a.c = newClient(srv.URL, "tok")
	a.jobContainers.Store("job", "test")
	for _, tt := range []struct{ job, available, want int64 }{{8, 0, 9}, {14, 0, 12}, {-1, 40, 0}, {-1, -1, -1}} {
		dockerMemUsageFn = func(string) (int64, bool) { return tt.job << 30, tt.job >= 0 }
		memAvailableFn = func() (int64, bool) { return tt.available << 30, tt.available >= 0 }
		if _, err := a.sendHeartbeat(t.Context()); err != nil {
			t.Fatal(err)
		}
		m := <-samples
		if (tt.want >= 0 && m.MemoryBytes != 12<<30) || (tt.want < 0) != (m.MemUsedBytes == nil) || (m.MemUsedBytes != nil && *m.MemUsedBytes != tt.want<<30) {
			t.Fatalf("case %+v: %+v", tt, m)
		}
	}
}
