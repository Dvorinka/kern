package store

import (
	"testing"
	"time"

	"github.com/google/uuid"
)

// A capped token keeps its quota for runs it already dispatched in this org
// even after the owner loses org membership while retaining the token through
// another org. Otherwise the token drops out of token_caps and queued work
// becomes silently uncapped.
func TestTokenConcurrencyCapSurvivesOwnerLeavingOrg(t *testing.T) {
	s, ctx := testStore(t)
	r := labeledRunner(t, ctx, s, "cap-removed-runner", []string{"ubuntu-latest"}, "docker")
	org, err := s.FirstOrg(ctx)
	if err != nil {
		t.Fatalf("first org: %v", err)
	}
	member, err := s.CreateMember(ctx, org.ID,
		"cap-member-"+uuid.NewString()[:8]+"@kern.local", "Cap Member", "x", "member")
	if err != nil {
		t.Fatalf("member: %v", err)
	}
	// A second membership keeps the owner's API tokens alive on removal from
	// this org, matching multi-org behavior.
	if _, err := s.CreateOrg(ctx, member.ID, "cap-other-"+uuid.NewString()[:8], "Other Org"); err != nil {
		t.Fatalf("second org: %v", err)
	}
	tok, err := s.CreateAPIToken(ctx, member.ID, "cap", "p", "hash-"+uuid.NewString()[:8],
		[]string{"read", "write"}, nil, nil, nil, 1)
	if err != nil {
		t.Fatalf("token: %v", err)
	}
	pid, wid, vid := fixture(t, ctx, s)
	params := CreateRunParams{
		ProjectID: pid, WorkflowID: wid, WorkflowVersionID: vid,
		Event: "push", Ref: "refs/heads/main", TrustLevel: "trusted",
		DispatchTokenID: tok.ID,
	}
	seedDockerRun(t, ctx, s, params, false, []string{"ubuntu-latest"})
	if c, err := s.ClaimJob(ctx, r.ID, 30*time.Second); err != nil || c == nil {
		t.Fatalf("first claim under cap: %v %v", c, err)
	}
	seedDockerRun(t, ctx, s, params, false, []string{"ubuntu-latest"})
	if c, err := s.ClaimJob(ctx, r.ID, 30*time.Second); err != nil || c != nil {
		t.Fatalf("second claim over cap before removal: %v %v", c, err)
	}
	if err := s.RemoveMember(ctx, org.ID, member.ID); err != nil {
		t.Fatalf("remove member from org: %v", err)
	}
	var tokenRows int
	if err := s.Pool().QueryRow(ctx, `SELECT count(*) FROM api_tokens WHERE id = $1`, tok.ID).Scan(&tokenRows); err != nil || tokenRows != 1 {
		t.Fatalf("token should survive multi-org removal: rows=%d err=%v", tokenRows, err)
	}
	if c, err := s.ClaimJob(ctx, r.ID, 30*time.Second); err != nil || c != nil {
		t.Fatalf("cap silently ignored after owner left org: claimed=%v err=%v", c, err)
	}
}

// A dispatch token carrying max_concurrent_jobs holds at most that many
// in-progress jobs at once; further queued work from the same token waits
// while other callers' jobs still claim normally (#356).
func TestTokenConcurrencyCap(t *testing.T) {
	s, ctx := testStore(t)
	r := labeledRunner(t, ctx, s, "cap-runner", []string{"ubuntu-latest"}, "docker")
	owner, err := s.UserByEmail(ctx, "it@kern.local")
	if err != nil {
		t.Fatalf("owner: %v", err)
	}
	tok, err := s.CreateAPIToken(ctx, owner.ID, "cap", "p", "hash-"+uuid.NewString()[:8],
		[]string{"read", "write"}, nil, nil, nil, 2)
	if err != nil {
		t.Fatalf("token: %v", err)
	}
	if tok.MaxConcurrentJobs != 2 {
		t.Fatalf("cap = %d", tok.MaxConcurrentJobs)
	}

	pid, wid, vid := fixture(t, ctx, s)
	params := func(tokenID uuid.UUID) CreateRunParams {
		return CreateRunParams{
			ProjectID: pid, WorkflowID: wid, WorkflowVersionID: vid,
			Event: "push", Ref: "refs/heads/main", TrustLevel: "trusted",
			DispatchTokenID: tokenID,
		}
	}

	// Two runs from the capped token claim their jobs.
	for i := 0; i < 2; i++ {
		seedDockerRun(t, ctx, s, params(tok.ID), false, []string{"ubuntu-latest"})
		if c, err := s.ClaimJob(ctx, r.ID, 30*time.Second); err != nil || c == nil {
			t.Fatalf("claim %d under cap: %v %v", i+1, c, err)
		}
	}
	// The third stays queued — the token is at its cap.
	seedDockerRun(t, ctx, s, params(tok.ID), false, []string{"ubuntu-latest"})
	if c, err := s.ClaimJob(ctx, r.ID, 30*time.Second); err != nil || c != nil {
		t.Fatalf("claim over cap: %v %v", c, err)
	}
	// A session-dispatched run (no token) is unaffected.
	seedDockerRun(t, ctx, s, params(uuid.Nil), false, []string{"ubuntu-latest"})
	if c, err := s.ClaimJob(ctx, r.ID, 30*time.Second); err != nil || c == nil {
		t.Fatalf("uncapped caller starved by token cap: %v %v", c, err)
	}
}
