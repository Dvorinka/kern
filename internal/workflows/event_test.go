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

func TestEventPayloadMergeGroup(t *testing.T) {
	source := map[string]any{
		"action":   "checks_requested",
		"head_ref": "refs/heads/gh-readonly-queue/main/pr-7-abc",
		"head_sha": "mgsha123",
		"base_ref": "refs/heads/main",
		"base_sha": "basesha456",
	}
	p := EventPayload("merge_group", "refs/heads/gh-readonly-queue/main/pr-7-abc", "mgsha123",
		"octo", "Merge pull request #7", "o/r", "https://github.com/o/r.git", "main", source)
	if p["action"] != "checks_requested" {
		t.Fatalf("action = %v", p["action"])
	}
	mg, ok := p["merge_group"].(map[string]any)
	if !ok {
		t.Fatalf("merge_group missing: %#v", p)
	}
	if mg["head_ref"] != "refs/heads/gh-readonly-queue/main/pr-7-abc" || mg["head_sha"] != "mgsha123" ||
		mg["base_ref"] != "refs/heads/main" || mg["base_sha"] != "basesha456" {
		t.Fatalf("merge_group = %#v", mg)
	}
	hc, ok := mg["head_commit"].(map[string]any)
	if !ok || hc["id"] != "mgsha123" || hc["message"] != "Merge pull request #7" {
		t.Fatalf("merge_group.head_commit = %#v", mg["head_commit"])
	}
}

func TestCompileMergeGroupTrigger(t *testing.T) {
	content := `name: Merge Queue
on:
  merge_group:
    types: [checks_requested]
    branches: [main]
jobs:
  test:
    runs-on: ubuntu-latest
    steps:
      - run: echo queued
`
	res, err := Compile(content, Compiler{})
	if err != nil || !res.Valid {
		t.Fatalf("compile: %v %+v", err, res.Diagnostics)
	}
	if len(res.Events) != 1 || res.Events[0] != "merge_group" {
		t.Fatalf("events = %v", res.Events)
	}
}
