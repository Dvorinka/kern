package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/dvorinka/kern/internal/store"
)

func TestStaticJoinReplacementAllowed(t *testing.T) {
	if staticJoinReplacementAllowed(store.Runner{}) {
		t.Fatal("normal online runner must reject static-join replacement")
	}
	if !staticJoinReplacementAllowed(store.Runner{Draining: true}) {
		t.Fatal("draining runner should allow replacement registration")
	}
	for _, st := range []string{"pending", "draining", "swapping", "verifying", "rollback", "failed"} {
		if !staticJoinReplacementAllowed(store.Runner{UpdateState: st}) {
			t.Errorf("update state %q should allow replacement registration", st)
		}
	}
}

func TestIsClientCanceledHeartbeat(t *testing.T) {
	gin.SetMode(gin.TestMode)

	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	c.Request = httptest.NewRequest(http.MethodPost, "/api/v1/runners/heartbeat", nil).WithContext(ctx)

	if !isClientCanceled(c, context.Canceled) {
		t.Fatal("expected isClientCanceled=true when request context and store error are both canceled")
	}

	c2, _ := gin.CreateTestContext(httptest.NewRecorder())
	c2.Request = httptest.NewRequest(http.MethodPost, "/api/v1/runners/heartbeat", nil)
	if isClientCanceled(c2, context.Canceled) {
		t.Fatal("expected isClientCanceled=false when request context is still active")
	}
}

func TestMissingConfigRefsSkipsBuiltinGitHubToken(t *testing.T) {
	got := missingConfigRefs(`
env:
  TOKEN: ${{ secrets.GITHUB_TOKEN }}
  MISSING_SECRET: ${{ secrets.MISSING_SECRET }}
  MISSING_VAR: ${{ vars.MISSING_VAR }}
`, map[string]bool{}, map[string]bool{}, true)
	want := []string{"secrets.MISSING_SECRET", "vars.MISSING_VAR"}
	if !slices.Equal(got, want) {
		t.Fatalf("missing refs = %v, want %v", got, want)
	}
}

func TestRetryMemBoostFactorClamping(t *testing.T) {
	job := store.Job{Env: json.RawMessage(`{"KERN_JOB_MEMORY":"1g"}`)}
	runner := store.Runner{MemoryBytes: 8 << 30}
	if got := retryMemBoostFactor(job, runner, "trusted"); got != 1.5 {
		t.Fatalf("trusted boost = %v, want 1.5", got)
	}
	if got := retryMemBoostFactor(job, runner, "fork"); got != 1 {
		t.Fatalf("fork boost = %v, want 1", got)
	}
	if got := retryMemBoostFactor(job, runner, "pull_request"); got != 1 {
		t.Fatalf("pull_request boost = %v, want 1", got)
	}
	// Runner memory_bytes ceiling caps the factor against the requested base.
	runner.MemoryBytes = 1 << 30
	if got := retryMemBoostFactor(job, runner, "trusted"); got != 1 {
		t.Fatalf("ceiling equal base boost = %v, want 1", got)
	}
	runner.MemoryBytes = int64(1.25 * float64(1<<30))
	if got := retryMemBoostFactor(job, runner, "trusted"); got != 1.25 {
		t.Fatalf("runner-capped boost = %v, want 1.25", got)
	}
	// A stored factor is clamped to the 2x policy ceiling.
	job.MemBoostFactor = 5
	runner.MemoryBytes = 16 << 30
	if got := retryMemBoostFactor(job, runner, "trusted"); got != 2 {
		t.Fatalf("clamped boost = %v, want 2", got)
	}
}

func TestClaimMemBoostFactorSkipsUntrusted(t *testing.T) {
	claimed := &store.ClaimedJob{}
	claimed.Run.TrustLevel = "trusted"
	claimed.Job.MemBoostFactor = 1.5
	if got := claimMemBoostFactor(claimed); got != 1.5 {
		t.Fatalf("trusted claim boost = %v, want 1.5", got)
	}
	claimed.Run.TrustLevel = "fork"
	if got := claimMemBoostFactor(claimed); got != 1 {
		t.Fatalf("fork claim boost = %v, want 1", got)
	}
}

func TestLabelsCoverReleaseSelfHostedShape(t *testing.T) {
	have := []string{"kern", "self-hosted", "linux", "linux-amd64", "x64", "ubuntu-latest", "docker"}
	if !labelsCover(have, []string{"self-hosted", "linux", "x64"}) {
		t.Fatal("fleet linux/x64 labels must cover legacy GitHub self-hosted release shape")
	}
	if labelsCover(have, []string{"self-hosted", "windows", "x64"}) {
		t.Fatal("linux runner must not cover windows release jobs")
	}
}
