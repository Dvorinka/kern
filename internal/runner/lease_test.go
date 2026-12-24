package runner

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"sync/atomic"
	"testing"
	"time"

	"go.uber.org/zap"
)

func TestLeaseRenewAbort(t *testing.T) {
	if abort, n := leaseRenewAbort(nil, false, 4); abort || n != 0 {
		t.Fatalf("success should clear the streak, got abort=%v n=%d", abort, n)
	}
	if abort, n := leaseRenewAbort(nil, true, 0); !abort || n != 0 {
		t.Fatalf("server cancel should abort, got abort=%v n=%d", abort, n)
	}
	lost := &APIError{Status: http.StatusNotFound, Body: "job is not leased to this runner"}
	if abort, _ := leaseRenewAbort(lost, false, 0); !abort {
		t.Fatal("404 means the lease was reaped; the local job must stop")
	}
	gone := &APIError{Status: http.StatusConflict, Body: "conflict"}
	if abort, _ := leaseRenewAbort(gone, false, 0); !abort {
		t.Fatal("409 should abort")
	}
	blip := &APIError{Status: http.StatusInternalServerError, Body: "db"}
	abort, n := leaseRenewAbort(blip, false, 0)
	if abort || n != 1 {
		t.Fatalf("one 500 is a blip, got abort=%v n=%d", abort, n)
	}
	if abort, n = leaseRenewAbort(blip, false, leaseRenewGiveUp-1); !abort || n != leaseRenewGiveUp {
		t.Fatalf("streak past the lease window should abort, got abort=%v n=%d", abort, n)
	}
	if abort, n = leaseRenewAbort(errors.New("dial timeout"), false, leaseRenewGiveUp-2); abort || n != leaseRenewGiveUp-1 {
		t.Fatalf("transport error should only count, got abort=%v n=%d", abort, n)
	}
}

func TestLeaseRenewTimeoutAndRetry(t *testing.T) {
	oldTimeout, oldDelay := leaseRenewTimeout, leaseRenewRetryDelay
	t.Cleanup(func() {
		leaseRenewTimeout, leaseRenewRetryDelay = oldTimeout, oldDelay
	})
	if oldTimeout != 20*time.Second {
		t.Fatalf("default leaseRenewTimeout = %v, want 20s", oldTimeout)
	}
	if oldDelay != time.Second {
		t.Fatalf("default leaseRenewRetryDelay = %v, want 1s", oldDelay)
	}
	leaseRenewTimeout = 40 * time.Millisecond
	leaseRenewRetryDelay = 5 * time.Millisecond

	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if requests.Add(1) == 1 {
			time.Sleep(120 * time.Millisecond)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"cancelled":false}`))
	}))
	defer srv.Close()
	e := &executor{c: newClient(srv.URL, "tok"), jobID: "job-retry", log: zap.NewNop(), stop: make(chan struct{})}
	cancelled, err := e.renewLease(context.Background())
	if err != nil || cancelled {
		t.Fatalf("renew after timeout retry = cancelled:%v err:%v, want false/nil", cancelled, err)
	}
	if requests.Load() != 2 {
		t.Fatalf("requests = %d, want 2 (timeout then retry)", requests.Load())
	}

	var timeouts atomic.Int32
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		timeouts.Add(1)
		time.Sleep(120 * time.Millisecond)
	}))
	defer slow.Close()
	e2 := &executor{c: newClient(slow.URL, "tok"), jobID: "job-timeout", log: zap.NewNop(), stop: make(chan struct{})}
	cancelled, err = e2.renewLease(context.Background())
	if !errors.Is(err, context.DeadlineExceeded) || cancelled {
		t.Fatalf("persistent timeout = cancelled:%v err:%v, want deadline exceeded", cancelled, err)
	}
	if timeouts.Load() != 2 {
		t.Fatalf("timeout requests = %d, want 2 (one retry)", timeouts.Load())
	}
	if abort, n := leaseRenewAbort(err, cancelled, 0); abort || n != 1 {
		t.Fatalf("double timeout should count one failure: abort=%v n=%d", abort, n)
	}

	var notFound atomic.Int32
	gone := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		notFound.Add(1)
		http.Error(w, "job is no longer leased to this runner", http.StatusNotFound)
	}))
	defer gone.Close()
	e3 := &executor{c: newClient(gone.URL, "tok"), jobID: "job-404", log: zap.NewNop(), stop: make(chan struct{})}
	_, err = e3.renewLease(context.Background())
	if err == nil || notFound.Load() != 1 {
		t.Fatalf("404 must not retry: requests=%d err=%v", notFound.Load(), err)
	}
}

func TestDuFallbackWalk(t *testing.T) {
	if duFallbackWalk(nil) || duFallbackWalk(context.DeadlineExceeded) || duFallbackWalk(context.Canceled) {
		t.Fatal("timeout must not fall through to a full tree walk")
	}
	if !duFallbackWalk(exec.ErrNotFound) {
		t.Fatal("missing du should walk")
	}
	cmd := exec.Command("false")
	err := cmd.Run()
	if !duFallbackWalk(err) {
		t.Fatal("du rejecting -sb should walk")
	}
}
