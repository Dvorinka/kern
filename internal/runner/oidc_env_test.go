package runner

import (
	"strings"
	"testing"

	"go.uber.org/zap"
)

func TestJobEnvOIDCExportGating(t *testing.T) {
	makeExec := func(trust, token string, perms map[string]string) *executor {
		claim := &Claim{}
		claim.Job.ID = "job-1"
		claim.Job.OIDCToken = token
		claim.Job.Permissions = perms
		claim.Run.TrustLevel = trust
		return &executor{
			cfg:   Config{WorkRoot: t.TempDir(), Name: "test"},
			c:     &client{base: "https://ci.example.com/"},
			jobID: "job-1",
			claim: claim,
		}
	}
	write := map[string]string{"id-token": "write"}
	for _, tc := range []struct {
		name  string
		trust string
		token string
		perms map[string]string
		want  bool
	}{
		{"trusted", "trusted", "req-token", write, true},
		{"protected", "protected", "req-token", write, true},
		{"deployment", "deployment", "req-token", write, true},
		{"fork", "fork", "req-token", write, false},
		{"pull_request", "pull_request", "req-token", write, false},
		{"missing permission", "trusted", "req-token", map[string]string{"contents": "read"}, false},
		{"read permission", "trusted", "req-token", map[string]string{"id-token": "read"}, false},
		{"nil permissions", "trusted", "req-token", nil, false},
		{"no request token", "trusted", "", write, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := makeExec(tc.trust, tc.token, tc.perms).jobEnv()
			url, haveURL := env["ACTIONS_ID_TOKEN_REQUEST_URL"]
			tok, haveTok := env["ACTIONS_ID_TOKEN_REQUEST_TOKEN"]
			if !tc.want {
				if haveURL || haveTok {
					t.Fatalf("unexpected OIDC env: url=%q tok=%q", url, tok)
				}
				return
			}
			wantURL := "https://ci.example.com/api/v1/runners/jobs/job-1/oidc-token?api-version=2.0"
			if url != wantURL || !haveURL {
				t.Fatalf("ACTIONS_ID_TOKEN_REQUEST_URL = %q, want %q", url, wantURL)
			}
			if tok != tc.token || !haveTok {
				t.Fatalf("ACTIONS_ID_TOKEN_REQUEST_TOKEN = %q, want %q", tok, tc.token)
			}
		})
	}
}

func TestEnvAuditSurfacesClaimWarnings(t *testing.T) {
	claim := &Claim{}
	claim.Job.ID = "job-warn"
	claim.ConfigWarnings = []string{"id-token: write requested but the job OIDC issuer is disabled"}
	e := &executor{
		cfg:   Config{WorkRoot: t.TempDir(), Name: "test"},
		c:     &client{base: "https://ci.example.com/"},
		jobID: "job-warn",
		claim: claim,
	}
	line := e.envAuditLine()
	if !strings.Contains(line, " | warnings: ") || !strings.Contains(line, "job OIDC issuer is disabled") {
		t.Fatalf("env audit = %q, want OIDC warning", line)
	}
}

func TestNewJobExecutorMasksOIDCRequestToken(t *testing.T) {
	claim := &Claim{}
	claim.Job.Image = "ubuntu:24.04"
	claim.Job.ID = "oidc-mask"
	const token = "oidc1.job.secret-token"
	claim.Job.OIDCToken = token
	claim.Run.TrustLevel = "trusted"
	claim.Job.Permissions = map[string]string{"id-token": "write"}
	e, err := newJobExecutor(Config{WorkRoot: t.TempDir()}, &client{}, claim, nil, nil, zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	if e.logMask == nil || e.logMask.Mask(token) != "***" {
		t.Fatal("OIDC request token is not masked in runner logs")
	}
}
