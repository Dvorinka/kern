package api

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/dvorinka/kern/internal/github"
	"github.com/dvorinka/kern/internal/store"
)

func TestReleaseWebhookRecordsLedgerAndListIsolation(t *testing.T) {
	api := newDeploymentTestAPI(t)
	ctx := api.ctx
	suffix := uuid.NewString()[:8]
	repo := "acme/rel-" + suffix
	p, err := api.st.CreateProject(ctx, api.owner.OrgID, "rel-"+suffix, "Releases", "", repo, "", "main")
	if err != nil {
		t.Fatalf("project: %v", err)
	}
	ghSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/repos/"+repo+"/commits/v1.2.0" {
			_, _ = w.Write([]byte(`{"sha":"tagsha123"}`))
			return
		}
		http.NotFound(w, r)
	}))
	defer ghSrv.Close()
	api.srv.GH = &github.Resolver{PAT: github.New(ghSrv.URL, "tok")}

	body := []byte(fmt.Sprintf(`{
		"action": "published",
		"release": {
			"tag_name": "v1.2.0", "name": "Kern 1.2", "body": "release notes",
			"draft": false, "prerelease": false,
			"published_at": "2026-12-20T10:00:00Z", "target_commitish": "main"
		},
		"sender": {"login": "octo"},
		"repository": {"full_name": %q, "clone_url": "https://github.com/%s.git", "default_branch": "main"}
	}`, repo, repo))
	status, detail := api.srv.processGithubDelivery(ctx, "wh-rel-pub-"+suffix, "release", body)
	if status != "processed" || !strings.Contains(detail, "recorded release v1.2.0") {
		t.Fatalf("published delivery status=%s detail=%s", status, detail)
	}
	rows, err := api.st.Releases(ctx, api.owner.OrgID, &p.ID, 10)
	if err != nil || len(rows) != 1 {
		t.Fatalf("releases = %+v err=%v", rows, err)
	}
	rel := rows[0]
	wantPublished := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	if rel.Tag != "v1.2.0" || rel.Name != "Kern 1.2" || rel.SHA != "tagsha123" ||
		rel.Notes != "release notes" || rel.Draft || rel.Prerelease ||
		rel.PublishedAt == nil || !rel.PublishedAt.Equal(wantPublished) ||
		rel.ProjectSlug != p.Slug {
		t.Fatalf("published release = %+v", rel)
	}

	editedBody := []byte(fmt.Sprintf(`{
		"action": "edited",
		"release": {
			"tag_name": "v1.2.0", "name": "Kern 1.2 edited", "body": "edited notes",
			"draft": false, "prerelease": true,
			"published_at": "2026-12-20T10:00:00Z", "target_commitish": "main"
		},
		"sender": {"login": "octo"},
		"repository": {"full_name": %q, "clone_url": "https://github.com/%s.git", "default_branch": "main"}
	}`, repo, repo))
	status, detail = api.srv.processGithubDelivery(ctx, "wh-rel-edit-"+suffix, "release", editedBody)
	if status != "processed" || !strings.Contains(detail, "recorded release v1.2.0") {
		t.Fatalf("edited delivery status=%s detail=%s", status, detail)
	}
	rows, err = api.st.Releases(ctx, api.owner.OrgID, &p.ID, 10)
	if err != nil || len(rows) != 1 {
		t.Fatalf("releases after edit = %+v err=%v", rows, err)
	}
	if rows[0].ID != rel.ID || rows[0].Name != "Kern 1.2 edited" ||
		rows[0].Notes != "edited notes" || !rows[0].Prerelease || rows[0].SHA != "tagsha123" {
		t.Fatalf("edited release = %+v", rows[0])
	}

	readTok := issueDeploymentToken(t, ctx, api.st, api.owner.ID, []string{"read"})
	w := doDeploymentJSON(t, api.router, http.MethodGet, "/api/v1/projects/"+p.Slug+"/releases", readTok, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("project releases = %d %s", w.Code, w.Body.String())
	}
	var listed struct {
		Releases []store.Release `json:"releases"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &listed); err != nil ||
		len(listed.Releases) != 1 || listed.Releases[0].Tag != "v1.2.0" {
		t.Fatalf("project releases body = %s err=%v", w.Body.String(), err)
	}
	w = doDeploymentJSON(t, api.router, http.MethodGet, "/api/v1/releases?project="+p.Slug, readTok, nil)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"tag":"v1.2.0"`) {
		t.Fatalf("org releases = %d %s", w.Code, w.Body.String())
	}

	foreign, err := api.st.Bootstrap(ctx, "rel-other-"+suffix, "Other",
		"rel-other-"+suffix+"@kern.local", "Other", "x")
	if err != nil {
		t.Fatalf("foreign bootstrap: %v", err)
	}
	foreignTok := issueDeploymentToken(t, ctx, api.st, foreign.ID, []string{"read"})
	if w := doDeploymentJSON(t, api.router, http.MethodGet, "/api/v1/projects/"+p.Slug+"/releases", foreignTok, nil); w.Code != http.StatusNotFound {
		t.Fatalf("foreign project releases = %d %s, want 404", w.Code, w.Body.String())
	}
	w = doDeploymentJSON(t, api.router, http.MethodGet, "/api/v1/releases", foreignTok, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("foreign org releases = %d %s", w.Code, w.Body.String())
	}
	if strings.Contains(w.Body.String(), "v1.2.0") {
		t.Fatalf("foreign org releases leaked tenant ledger: %s", w.Body.String())
	}
}

func TestArtifactProvenanceEndpointAccuracyAndIsolation(t *testing.T) {
	api := newDeploymentTestAPI(t)
	ctx := api.ctx
	suffix := uuid.NewString()[:8]
	repo := "acme/prov-" + suffix
	p, err := api.st.CreateProject(ctx, api.owner.OrgID, "prov-"+suffix, "Provenance", "", repo, "", "main")
	if err != nil {
		t.Fatalf("project: %v", err)
	}
	wf, err := api.st.UpsertWorkflow(ctx, p.ID, ".github/workflows/prov.yml", "Provenance CI")
	if err != nil {
		t.Fatalf("workflow: %v", err)
	}
	ver, err := api.st.PutWorkflowVersion(ctx, wf.ID, "deadbeef", "name: Provenance CI", map[string]any{}, true, nil, nil, true)
	if err != nil {
		t.Fatalf("version: %v", err)
	}
	run, err := api.st.CreateRun(ctx, store.CreateRunParams{
		ProjectID: p.ID, WorkflowID: wf.ID, WorkflowVersionID: ver.ID,
		Event: "push", Ref: "refs/heads/main", SHA: "runsha456", Actor: "octocat",
		TrustLevel: "trusted",
		Source: map[string]any{
			"repo_full_name": repo,
			"secret_token":   "sentinel-secret",
		},
	}, []store.JobSeed{{
		Key: "build", JobKey: "build", Name: "build", RunsOn: []string{"ubuntu-latest"},
		Needs: []string{}, Image: "ubuntu:24.04", TimeoutSeconds: 3600,
	}})
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	jobs, err := api.st.JobsForRun(ctx, run.ID)
	if err != nil || len(jobs) != 1 {
		t.Fatalf("jobs: %v len=%d", err, len(jobs))
	}
	if err := api.st.SetJobQueued(ctx, jobs[0].ID); err != nil {
		t.Fatalf("queue: %v", err)
	}
	if _, err := api.st.PromoteQueuedRuns(ctx); err != nil {
		t.Fatalf("promote: %v", err)
	}
	r, err := api.st.RegisterRunner(ctx, store.RegisterRunnerParams{
		OrgID: api.owner.OrgID, Name: "prov-api-" + suffix, Hostname: "host",
		OS: "linux", Arch: "amd64", Labels: []string{"ubuntu-latest"},
		Version: "v9.9.9", TokenHash: "h-" + uuid.NewString(),
	})
	if err != nil {
		t.Fatalf("runner: %v", err)
	}
	claimed, err := api.st.ClaimJob(ctx, r.ID, 30*time.Second)
	if err != nil || claimed == nil {
		t.Fatalf("claim: %v %v", claimed, err)
	}
	payload := []byte("provenance test artifact payload")
	sum := sha256.Sum256(payload)
	wantSHA := hex.EncodeToString(sum[:])
	art, err := api.st.CreateArtifactIfQuota(ctx, run.ID, claimed.Job.ID, "dist.tar.gz",
		"artifacts/api/dist.tar.gz", int64(len(payload)), wantSHA, 0, 0)
	if err != nil {
		t.Fatalf("artifact: %v", err)
	}

	readTok := issueDeploymentToken(t, ctx, api.st, api.owner.ID, []string{"read"})
	w := doDeploymentJSON(t, api.router, http.MethodGet, "/api/v1/artifacts/"+art.ID.String()+"/provenance", readTok, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("provenance = %d %s", w.Code, w.Body.String())
	}
	if strings.Contains(w.Body.String(), "sentinel-secret") {
		t.Fatalf("provenance leaked run source secret: %s", w.Body.String())
	}
	var prov store.ArtifactProvenance
	if err := json.Unmarshal(w.Body.Bytes(), &prov); err != nil {
		t.Fatalf("decode provenance: %v", err)
	}
	if prov.Attestation != "metadata" || prov.Signed {
		t.Fatalf("attestation envelope = %s signed=%v, want metadata/unsigned", prov.Attestation, prov.Signed)
	}
	if len(prov.Subject) != 1 || prov.Subject[0].Name != "dist.tar.gz" ||
		prov.Subject[0].Digest.SHA256 != wantSHA {
		t.Fatalf("subject = %+v, want sha %s", prov.Subject, wantSHA)
	}
	ext := prov.Predicate.BuildDefinition.ExternalParameters
	if ext.Repo != repo || ext.Ref != "refs/heads/main" || ext.SHA != "runsha456" ||
		ext.WorkflowName != "Provenance CI" || ext.WorkflowPath != ".github/workflows/prov.yml" ||
		ext.RunID != run.ID.String() || ext.Actor != "octocat" || ext.Event != "push" {
		t.Fatalf("invocation = %+v", ext)
	}
	builder := prov.Predicate.RunDetails.Builder
	if builder.RunnerID != r.ID.String() || builder.Version != "v9.9.9" {
		t.Fatalf("builder = %+v", builder)
	}

	// A foreground/running artifact missing runner details still renders an
	// explicit builder id rather than claiming a signed attestation.
	if _, err := api.st.Pool().Exec(ctx, `UPDATE jobs SET runner_id = NULL WHERE id = $1`, jobs[0].ID); err != nil {
		t.Fatalf("clear runner id: %v", err)
	}
	w = doDeploymentJSON(t, api.router, http.MethodGet, "/api/v1/artifacts/"+art.ID.String()+"/provenance", readTok, nil)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"id":"kern-runner:`) {
		t.Fatalf("no-runner provenance = %d %s", w.Code, w.Body.String())
	}

	foreign, err := api.st.Bootstrap(ctx, "prov-other-"+suffix, "Other",
		"prov-other-"+suffix+"@kern.local", "Other", "x")
	if err != nil {
		t.Fatalf("foreign bootstrap: %v", err)
	}
	foreignTok := issueDeploymentToken(t, ctx, api.st, foreign.ID, []string{"read"})
	if w := doDeploymentJSON(t, api.router, http.MethodGet, "/api/v1/artifacts/"+art.ID.String()+"/provenance", foreignTok, nil); w.Code != http.StatusNotFound {
		t.Fatalf("foreign org provenance = %d %s, want 404", w.Code, w.Body.String())
	}
}
