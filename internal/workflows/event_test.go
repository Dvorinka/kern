package workflows

import "testing"

func TestEventPayloadWorkflowRun(t *testing.T) {
	source := map[string]any{
		"action":         "completed",
		"wr_id":          float64(42),
		"wr_name":        "CI",
		"wr_path":        ".github/workflows/ci.yml",
		"wr_event":       "push",
		"wr_status":      "completed",
		"wr_conclusion":  "success",
		"wr_head_branch": "main",
		"wr_head_sha":    "abc123",
		"wr_number":      float64(7),
		"wr_attempt":     float64(1),
		"wr_url":         "https://github.com/o/r/actions/runs/42",
	}
	p := EventPayload("workflow_run", "refs/heads/main", "deadbeef", "octo", "", "o/r", "", "main", source)
	if p["action"] != "completed" {
		t.Fatalf("action = %v", p["action"])
	}
	wr, ok := p["workflow_run"].(map[string]any)
	if !ok {
		t.Fatalf("workflow_run missing: %#v", p)
	}
	if wr["conclusion"] != "success" || wr["name"] != "CI" || wr["head_sha"] != "abc123" {
		t.Fatalf("workflow_run = %#v", wr)
	}
}

func TestEventPayloadPullRequestHeadRepoFork(t *testing.T) {
	source := map[string]any{
		"action":         "opened",
		"pr_number":      float64(120),
		"head_ref":       "feature/mx",
		"head_sha":       "abc123",
		"head_repo":      "contributor/herald",
		"head_repo_fork": true,
		"base_ref":       "main",
		"base_sha":       "def456",
	}
	p := EventPayload("pull_request", "refs/pull/120/head", "abc123", "contributor", "Add MX", "Dvorinka/herald", "https://github.com/contributor/herald.git", "main", source)
	pr, ok := p["pull_request"].(map[string]any)
	if !ok {
		t.Fatalf("pull_request missing: %#v", p)
	}
	head, ok := pr["head"].(map[string]any)
	if !ok {
		t.Fatalf("head missing: %#v", pr)
	}
	repo, ok := head["repo"].(map[string]any)
	if !ok {
		t.Fatalf("head.repo missing: %#v", head)
	}
	if repo["full_name"] != "contributor/herald" || repo["fork"] != true {
		t.Fatalf("head.repo = %#v", repo)
	}
}
