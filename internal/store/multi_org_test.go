package store

import (
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
)

// Multi-org memberships and active-org session selection (R7.2).
func TestMultiOrgMembershipsAndSessionSwitch(t *testing.T) {
	s, ctx := testStore(t)
	user, err := s.UserByEmail(ctx, "it@kern.local")
	if err != nil {
		t.Fatalf("bootstrap user: %v", err)
	}
	orgA := user.OrgID

	orgB, err := s.CreateOrg(ctx, user.ID, "org-b-"+uuid.NewString()[:8], "Org B")
	if err != nil {
		t.Fatalf("create org B: %v", err)
	}
	if orgB.Role != "owner" || orgB.Active {
		t.Fatalf("created org = %+v", orgB)
	}
	if _, err := s.CreateOrg(ctx, user.ID, orgB.Slug, "Duplicate"); !errors.Is(err, ErrExists) {
		t.Fatalf("duplicate slug err = %v, want ErrExists", err)
	}
	orgs, err := s.OrgsForUser(ctx, user.ID)
	if err != nil || len(orgs) != 2 {
		t.Fatalf("orgs = %+v err=%v", orgs, err)
	}
	roles := map[uuid.UUID]string{}
	for _, o := range orgs {
		roles[o.ID] = o.Role
	}
	if roles[orgA] != "owner" || roles[orgB.ID] != "owner" {
		t.Fatalf("roles = %v", roles)
	}

	tokenHash := "sess-" + uuid.NewString()
	if err := s.CreateSession(ctx, user.ID, tokenHash, time.Now().Add(time.Hour)); err != nil {
		t.Fatalf("session: %v", err)
	}
	got, err := s.UserBySession(ctx, tokenHash)
	if err != nil || got.OrgID != orgA {
		t.Fatalf("initial session org = %s (err=%v), want %s", got.OrgID, err, orgA)
	}
	got, err = s.SwitchSessionOrg(ctx, tokenHash, orgB.ID)
	if err != nil {
		t.Fatalf("switch org: %v", err)
	}
	if got.OrgID != orgB.ID || got.Role != "owner" {
		t.Fatalf("switched user = org %s role %s", got.OrgID, got.Role)
	}
	got, err = s.UserBySession(ctx, tokenHash)
	if err != nil || got.OrgID != orgB.ID {
		t.Fatalf("persisted active org = %s (err=%v)", got.OrgID, err)
	}
	// Non-membership (including a non-existent org) is ErrNotFound.
	if _, err := s.SwitchSessionOrg(ctx, tokenHash, uuid.New()); !errors.Is(err, ErrNotFound) {
		t.Fatalf("switch unknown org err = %v, want ErrNotFound", err)
	}
	// Switching back works.
	got, err = s.SwitchSessionOrg(ctx, tokenHash, orgA)
	if err != nil || got.OrgID != orgA {
		t.Fatalf("switch back = %s (err=%v)", got.OrgID, err)
	}
	// Unknown session hash is ErrNotFound.
	if _, err := s.SwitchSessionOrg(ctx, "missing-"+uuid.NewString(), orgA); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown session err = %v, want ErrNotFound", err)
	}
}

// Removing a multi-org member keeps their sessions/tokens while another
// membership remains, clearing only the removed active org; removing the final
// membership revokes everything (preserving single-org behavior).
func TestRemoveMemberMultiOrgSessionRetention(t *testing.T) {
	s, ctx := testStore(t)
	orgA, err := s.FirstOrg(ctx)
	if err != nil {
		t.Fatal(err)
	}
	owner, err := s.UserByEmail(ctx, "it@kern.local")
	if err != nil {
		t.Fatal(err)
	}
	member, err := s.CreateMember(ctx, orgA.ID, "multi-"+uuid.NewString()[:8]+"@kern.local", "Multi", "x", "member")
	if err != nil {
		t.Fatalf("member: %v", err)
	}
	orgB, err := s.CreateOrg(ctx, owner.ID, "org-c-"+uuid.NewString()[:8], "Org C")
	if err != nil {
		t.Fatalf("org C: %v", err)
	}
	if _, err := s.Pool().Exec(ctx, `
		INSERT INTO org_members (org_id, user_id, role) VALUES ($1, $2, 'member')`,
		orgB.ID, member.ID); err != nil {
		t.Fatalf("add member to org C: %v", err)
	}
	hash := "sess-" + uuid.NewString()
	if err := s.CreateSession(ctx, member.ID, hash, time.Now().Add(time.Hour)); err != nil {
		t.Fatalf("session: %v", err)
	}
	if _, err := s.SwitchSessionOrg(ctx, hash, orgB.ID); err != nil {
		t.Fatalf("switch: %v", err)
	}
	if _, err := s.CreateAPIToken(ctx, member.ID, "tok", "prefix", "tokhash-"+uuid.NewString(), []string{"read"}, nil, nil, nil, 0); err != nil {
		t.Fatalf("token: %v", err)
	}
	// Removing org A membership (active org is B) keeps the session and token.
	if err := s.RemoveMember(ctx, orgA.ID, member.ID); err != nil {
		t.Fatalf("remove A: %v", err)
	}
	if _, err := s.UserBySession(ctx, hash); err != nil {
		t.Fatalf("session revoked while still in org C: %v", err)
	}
	// Removing the final membership revokes sessions and tokens.
	if err := s.RemoveMember(ctx, orgB.ID, member.ID); err != nil {
		t.Fatalf("remove B: %v", err)
	}
	if _, err := s.UserBySession(ctx, hash); !errors.Is(err, ErrNotFound) {
		t.Fatalf("session after last removal err = %v, want ErrNotFound", err)
	}
}
