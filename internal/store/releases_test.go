package store

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestReleaseLedgerUpsertUpdateAndOrgScope(t *testing.T) {
	s, ctx := testStore(t)
	org, err := s.FirstOrg(ctx)
	if err != nil {
		t.Fatalf("org: %v", err)
	}
	pid, wid, vid := fixture(t, ctx, s)
	run, _ := seedRun(t, ctx, s, CreateRunParams{
		ProjectID: pid, WorkflowID: wid, WorkflowVersionID: vid,
		Event: "release", Ref: "refs/tags/v1.0.0", SHA: "tagsha100",
	}, 1)
	p, err := s.ProjectByID(ctx, pid)
	if err != nil {
		t.Fatalf("project: %v", err)
	}

	published := time.Now().UTC().Truncate(time.Second)
	rel, err := s.UpsertRelease(ctx, ReleaseParams{
		OrgID: org.ID, ProjectID: pid, Tag: "v1.0.0", Name: "Release 1.0.0",
		SHA: "tagsha100", RunID: &run.ID, Notes: "initial notes",
		PublishedAt: &published,
	})
	if err != nil {
		t.Fatalf("upsert release: %v", err)
	}
	if rel.OrgID != org.ID || rel.ProjectID != pid || rel.ProjectSlug != p.Slug ||
		rel.SHA != "tagsha100" || rel.RunID == nil || *rel.RunID != run.ID ||
		rel.RunNumber != run.RunNumber || rel.Notes != "initial notes" ||
		rel.PublishedAt == nil || !rel.PublishedAt.Equal(published) {
		t.Fatalf("release = %+v", rel)
	}

	// An edited delivery updates fields but preserves the SHA, run link and
	// publication time when omitted.
	edited, err := s.UpsertRelease(ctx, ReleaseParams{
		OrgID: org.ID, ProjectID: pid, Tag: "v1.0.0", Name: "Release 1.0.0 edited",
		Prerelease: true, Draft: false, Notes: "edited notes",
	})
	if err != nil {
		t.Fatalf("edit release: %v", err)
	}
	if edited.ID != rel.ID || edited.Name != "Release 1.0.0 edited" ||
		edited.Notes != "edited notes" || !edited.Prerelease ||
		edited.SHA != "tagsha100" || edited.RunID == nil || *edited.RunID != run.ID ||
		edited.PublishedAt == nil || !edited.PublishedAt.Equal(published) {
		t.Fatalf("edited release = %+v", edited)
	}

	rows, err := s.Releases(ctx, org.ID, &pid, 10)
	if err != nil || len(rows) != 1 || rows[0].ID != rel.ID {
		t.Fatalf("org releases = %+v err=%v", rows, err)
	}

	// Another org cannot write into this project or read its ledger.
	orgB, pidB, _, _ := secondOrg(t, ctx, s)
	if _, err := s.UpsertRelease(ctx, ReleaseParams{
		OrgID: orgB, ProjectID: pid, Tag: "v9.0.0", Name: "Cross tenant",
	}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("foreign org upsert = %v, want ErrNotFound", err)
	}
	if rowsB, err := s.Releases(ctx, orgB, nil, 10); err != nil || len(rowsB) != 0 {
		t.Fatalf("org B ledger = %+v err=%v", rowsB, err)
	}
	if rowsB, err := s.Releases(ctx, orgB, &pid, 10); err != nil || len(rowsB) != 0 {
		t.Fatalf("org B foreign-project ledger = %+v err=%v", rowsB, err)
	}
	if _, err := s.UpsertRelease(ctx, ReleaseParams{
		OrgID: orgB, ProjectID: pidB, Tag: "v1.0.0", Name: "B release",
		SHA: "bsha",
	}); err != nil {
		t.Fatalf("org B own upsert: %v", err)
	}
	if rowsB, err := s.Releases(ctx, orgB, &pidB, 10); err != nil || len(rowsB) != 1 {
		t.Fatalf("org B own ledger = %+v err=%v", rowsB, err)
	}
}

func TestArtifactProvenanceAccuracyAndOrgScope(t *testing.T) {
	s, ctx := testStore(t)
	org, err := s.FirstOrg(ctx)
	if err != nil {
		t.Fatalf("org: %v", err)
	}
	pid, wid, vid := fixture(t, ctx, s)
	r, err := s.RegisterRunner(ctx, RegisterRunnerParams{
		OrgID: org.ID, Name: "prov-runner-" + uuid.NewString()[:6],
		Hostname: "build-host", OS: "linux", Arch: "amd64",
		Labels: []string{"ubuntu-latest"}, Version: "v1.2.3",
		TokenHash: "h-" + uuid.NewString(),
	})
	if err != nil {
		t.Fatalf("runner: %v", err)
	}
	run, _ := seedRun(t, ctx, s, CreateRunParams{
		ProjectID: pid, WorkflowID: wid, WorkflowVersionID: vid,
		Event: "push", Ref: "refs/heads/main", SHA: "abc123def456", Actor: "octocat",
		Source: map[string]any{
			"repo_full_name": "acme/kern-demo",
			"secret_token":   "super-secret-should-not-leak",
		},
	}, 1)
	claimed, err := s.ClaimJob(ctx, r.ID, 30*time.Second)
	if err != nil || claimed == nil {
		t.Fatalf("claim: %v %v", claimed, err)
	}
	payload := []byte("artifact tarball bytes for provenance")
	sum := sha256.Sum256(payload)
	wantSHA := hex.EncodeToString(sum[:])
	art, err := s.CreateArtifactIfQuota(ctx, run.ID, claimed.Job.ID, "dist.tar.gz",
		"artifacts/test/dist.tar.gz", int64(len(payload)), wantSHA, 0, 0)
	if err != nil {
		t.Fatalf("artifact: %v", err)
	}

	prov, err := s.ArtifactProvenance(ctx, org.ID, art.ID)
	if err != nil {
		t.Fatalf("provenance: %v", err)
	}
	if prov.Type != "https://in-toto.io/Statement/v1" ||
		prov.PredicateType != "https://slsa.dev/provenance/v1" ||
		prov.Attestation != "metadata" || prov.Signed {
		t.Fatalf("provenance envelope = %+v", prov)
	}
	if len(prov.Subject) != 1 || prov.Subject[0].Name != "dist.tar.gz" ||
		prov.Subject[0].Digest.SHA256 != wantSHA {
		t.Fatalf("subject = %+v, want sha %s", prov.Subject, wantSHA)
	}
	ext := prov.Predicate.BuildDefinition.ExternalParameters
	if ext.Repo != "acme/kern-demo" || ext.Ref != "refs/heads/main" ||
		ext.SHA != "abc123def456" || ext.WorkflowName != "IT" ||
		ext.WorkflowPath != ".github/workflows/it.yml" ||
		ext.RunID != run.ID.String() || ext.RunNumber != run.RunNumber ||
		ext.Actor != "octocat" || ext.Event != "push" ||
		ext.Artifact != "dist.tar.gz" || ext.ArtifactSizeBytes != int64(len(payload)) {
		t.Fatalf("invocation = %+v", ext)
	}
	builder := prov.Predicate.RunDetails.Builder
	if builder.RunnerID != r.ID.String() || builder.Version != "v1.2.3" ||
		builder.Name != r.Name || builder.ID != "kern-runner:"+r.ID.String() {
		t.Fatalf("builder = %+v", builder)
	}
	meta := prov.Predicate.RunDetails.Metadata
	if meta.InvocationID != run.ID.String() || meta.ArtifactCreatedAt.IsZero() ||
		meta.RunCreatedAt.IsZero() {
		t.Fatalf("metadata = %+v", meta)
	}
	raw, err := json.Marshal(prov)
	if err != nil {
		t.Fatalf("marshal provenance: %v", err)
	}
	if strings.Contains(string(raw), "super-secret-should-not-leak") ||
		strings.Contains(string(raw), "secret_token") {
		t.Fatalf("provenance leaked run source secrets: %s", raw)
	}

	orgB, _, _, _ := secondOrg(t, ctx, s)
	if _, err := s.ArtifactProvenance(ctx, orgB, art.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("foreign org provenance = %v, want ErrNotFound", err)
	}
}
