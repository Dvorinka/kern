package store

import (
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestOIDCFlowSingleUseAndExpiry(t *testing.T) {
	s, ctx := testStore(t)
	state := "state-" + uuid.NewString()
	flow := OIDCFlow{
		State:        state,
		Nonce:        "nonce-1",
		CodeVerifier: "verifier-1",
		NextPath:     "/runs?tab=1",
		ExpiresAt:    time.Now().Add(10 * time.Minute),
	}
	if err := s.CreateOIDCFlow(ctx, flow); err != nil {
		t.Fatalf("create flow: %v", err)
	}
	got, err := s.ConsumeOIDCFlow(ctx, state)
	if err != nil {
		t.Fatalf("consume flow: %v", err)
	}
	if got.Nonce != flow.Nonce || got.CodeVerifier != flow.CodeVerifier || got.NextPath != flow.NextPath {
		t.Fatalf("consumed flow = %+v", got)
	}
	if _, err := s.ConsumeOIDCFlow(ctx, state); !errors.Is(err, ErrNotFound) {
		t.Fatalf("replay consume = %v, want ErrNotFound", err)
	}

	expiredState := "expired-" + uuid.NewString()
	if err := s.CreateOIDCFlow(ctx, OIDCFlow{
		State: expiredState, Nonce: "n", CodeVerifier: "v", NextPath: "/",
		ExpiresAt: time.Now().Add(-time.Minute),
	}); err != nil {
		t.Fatalf("create expired flow: %v", err)
	}
	if _, err := s.ConsumeOIDCFlow(ctx, expiredState); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expired consume = %v, want ErrNotFound", err)
	}
}

func TestOIDCIdentityLinkJITAndLastOwnerGuard(t *testing.T) {
	s, ctx := testStore(t)
	org, err := s.FirstOrg(ctx)
	if err != nil {
		t.Fatal(err)
	}
	owner, err := s.UserByEmail(ctx, "it@kern.local")
	if err != nil {
		t.Fatal(err)
	}
	suffix := uuid.NewString()[:8]
	email := "sso-link-" + suffix + "@it.local"
	member, err := s.CreateMember(ctx, org.ID, email, "Link Me", "x", "member")
	if err != nil {
		t.Fatalf("create member: %v", err)
	}

	// Linking an existing local account updates the mapped org role only.
	subject := "sub-link-" + suffix
	linked, err := s.LinkOIDCIdentityAndRole(ctx, org.ID, member.ID, subject, email, "admin")
	if err != nil {
		t.Fatalf("link identity: %v", err)
	}
	if linked.Role != "admin" || linked.OrgID != org.ID {
		t.Fatalf("linked user = %+v", linked)
	}
	identity, err := s.AuthIdentityBySubject(ctx, "oidc", subject)
	if err != nil {
		t.Fatalf("identity lookup: %v", err)
	}
	if identity.UserID != member.ID || identity.OrgID != org.ID || identity.Email != email {
		t.Fatalf("identity = %+v", identity)
	}
	// A subject cannot be re-linked to another user.
	if _, err := s.LinkOIDCIdentityAndRole(ctx, org.ID, owner.ID, subject, email, "owner"); !errors.Is(err, ErrConflict) {
		t.Fatalf("duplicate subject link = %v, want ErrConflict", err)
	}

	// Case-insensitive lookup resolves the linked user.
	fold, err := s.UserByEmailFold(ctx, "SSO-LINK-"+suffix+"@IT.LOCAL")
	if err != nil || fold.ID != member.ID {
		t.Fatalf("UserByEmailFold = %+v err=%v", fold, err)
	}

	// The sole owner cannot be demoted through IdP role sync; the failed
	// transaction must not leave a linked identity behind.
	ownerSubject := "sub-owner-" + suffix
	if _, err := s.LinkOIDCIdentityAndRole(ctx, org.ID, owner.ID, ownerSubject, owner.Email, "member"); !errors.Is(err, ErrConflict) {
		t.Fatalf("demote last owner via link = %v, want ErrConflict", err)
	}
	if _, err := s.AuthIdentityBySubject(ctx, "oidc", ownerSubject); !errors.Is(err, ErrNotFound) {
		t.Fatalf("failed link left an identity row: %v", err)
	}

	// JIT provisioning creates an oidc-sourced account with no password hash.
	jitEmail := "sso-jit-" + suffix + "@it.local"
	jitSubject := "sub-jit-" + suffix
	jit, err := s.ProvisionOIDCUser(ctx, org.ID, jitEmail, "JIT User", jitSubject, "admin")
	if err != nil {
		t.Fatalf("provision: %v", err)
	}
	if jit.OrgID != org.ID || jit.Role != "admin" || jit.Email != jitEmail {
		t.Fatalf("provisioned user = %+v", jit)
	}
	var authSource, passwordHash string
	if err := s.Pool().QueryRow(ctx, `SELECT auth_source, password_hash FROM users WHERE id = $1`, jit.ID).
		Scan(&authSource, &passwordHash); err != nil {
		t.Fatal(err)
	}
	if authSource != "oidc" || passwordHash != "" {
		t.Fatalf("jit auth_source=%q password_hash=%q", authSource, passwordHash)
	}
	if _, err := s.AuthIdentityBySubject(ctx, "oidc", jitSubject); err != nil {
		t.Fatalf("jit identity: %v", err)
	}
	if _, err := s.ProvisionOIDCUser(ctx, org.ID, jitEmail, "Dup", "sub-dup-"+suffix, "member"); !errors.Is(err, ErrExists) {
		t.Fatalf("duplicate JIT email = %v, want ErrExists", err)
	}
}

func TestOIDCIdentityOrgIsolation(t *testing.T) {
	s, ctx := testStore(t)
	orgA, err := s.FirstOrg(ctx)
	if err != nil {
		t.Fatal(err)
	}
	suffix := uuid.NewString()[:8]
	userA, err := s.CreateMember(ctx, orgA.ID, "iso-a-"+suffix+"@it.local", "A", "x", "member")
	if err != nil {
		t.Fatal(err)
	}
	orgBUser, err := s.Bootstrap(ctx, "org-b-"+suffix, "Org B",
		"iso-b-"+suffix+"@it.local", "B", "x")
	if err != nil {
		t.Fatalf("bootstrap org B: %v", err)
	}
	orgB, err := s.UserInOrg(ctx, orgBUser.ID, orgBUser.OrgID)
	if err != nil || orgB.OrgID == orgA.ID {
		t.Fatalf("org B user = %+v err=%v", orgB, err)
	}
	// A user from org A is not a member of org B and cannot be linked there.
	if _, err := s.UserInOrg(ctx, userA.ID, orgBUser.OrgID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("cross-org UserInOrg = %v, want ErrNotFound", err)
	}
	sub := "sub-iso-" + suffix
	if _, err := s.LinkOIDCIdentityAndRole(ctx, orgBUser.OrgID, userA.ID, sub, userA.Email, "owner"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("cross-org link = %v, want ErrNotFound", err)
	}
	if _, err := s.AuthIdentityBySubject(ctx, "oidc", sub); !errors.Is(err, ErrNotFound) {
		t.Fatalf("failed cross-org link left identity: %v", err)
	}
	// Linking inside org A binds the identity to org A only.
	linked, err := s.LinkOIDCIdentityAndRole(ctx, orgA.ID, userA.ID, sub, userA.Email, "admin")
	if err != nil {
		t.Fatalf("link org A: %v", err)
	}
	if linked.Role != "admin" || linked.OrgID != orgA.ID {
		t.Fatalf("linked = %+v", linked)
	}
	id, err := s.AuthIdentityBySubject(ctx, "oidc", sub)
	if err != nil || id.OrgID != orgA.ID || id.UserID != userA.ID {
		t.Fatalf("identity = %+v err=%v", id, err)
	}
	// Org B membership was never touched by org-A role sync.
	userInB, err := s.UserInOrg(ctx, userA.ID, orgBUser.OrgID)
	if !errors.Is(err, ErrNotFound) || userInB.ID != uuid.Nil {
		t.Fatalf("org A sync created org B membership: %+v err=%v", userInB, err)
	}
}
