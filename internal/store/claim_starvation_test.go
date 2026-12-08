package store

import (
	"testing"
	"time"

	"github.com/google/uuid"
)

// Longest-pole first holds among fresh jobs, but a short job that has
// waited past claimStarveAfterSeconds claims ahead of a fresher long one.
func TestClaimStarvationGuard(t *testing.T) {
	s, ctx := testStore(t)
	r := labeledRunner(t, ctx, s, "ci", []string{"ubuntu-latest"}, "docker")
	pid, wid, vid := fixture(t, ctx, s)
	params := CreateRunParams{
		ProjectID: pid, WorkflowID: wid, WorkflowVersionID: vid,
		Event: "push", Ref: "refs/heads/main", TrustLevel: "trusted",
	}
	seed := func(estSeconds float64, age time.Duration) uuid.UUID {
		t.Helper()
		j := seedDockerRun(t, ctx, s, params, false, []string{"ubuntu-latest"})[0]
		if _, err := s.pool.Exec(ctx,
			`UPDATE jobs SET est_seconds = $2, queued_at = now() - make_interval(secs => $3) WHERE id = $1`,
			j.ID, estSeconds, age.Seconds()); err != nil {
			t.Fatalf("age job: %v", err)
		}
		return j.ID
	}
	claim := func() uuid.UUID {
		t.Helper()
		c, err := s.ClaimJob(ctx, r.ID, 30*time.Second)
		if err != nil || c == nil {
			t.Fatalf("claim: %v %v", c, err)
		}
		if _, err := s.pool.Exec(ctx, `UPDATE jobs SET status = 'completed' WHERE id = $1`, c.Job.ID); err != nil {
			t.Fatalf("complete: %v", err)
		}
		return c.Job.ID
	}

	// Both fresh: the longer estimate claims first (#372 unchanged).
	shortFresh := seed(40, time.Minute)
	longFresh := seed(900, 30*time.Second)
	if got := claim(); got != longFresh {
		t.Fatalf("fresh jobs: claimed %v, want long-pole %v (short %v)", got, longFresh, shortFresh)
	}
	if got := claim(); got != shortFresh {
		t.Fatalf("claimed %v, want remaining short job %v", got, shortFresh)
	}

	// Short job starved past the guard beats a fresh long one.
	starved := seed(40, 20*time.Minute)
	longFresh2 := seed(900, 10*time.Second)
	if got := claim(); got != starved {
		t.Fatalf("claimed %v, want starved short job %v (long %v)", got, starved, longFresh2)
	}
}
