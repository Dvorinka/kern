package workflows

import "testing"

// TestEffectivePermissions verifies the GitHub semantics: a job-level
// permissions map replaces the workflow-level one outright; absent both,
// no ceiling is recorded.
func TestEffectivePermissions(t *testing.T) {
	wf := Workflow{Permissions: map[string]string{"contents": "read"}}
	job := &Job{Permissions: map[string]string{"contents": "write", "issues": "none"}}
	got := effectivePermissions(wf, job)
	if got["contents"] != "write" || got["issues"] != "none" || len(got) != 2 {
		t.Fatalf("job permissions should win outright, got %v", got)
	}
	job.Permissions = nil
	got = effectivePermissions(wf, job)
	if len(got) != 1 || got["contents"] != "read" {
		t.Fatalf("workflow permissions should apply, got %v", got)
	}
	wf.Permissions = nil
	if got := effectivePermissions(wf, job); got != nil {
		t.Fatalf("no permissions anywhere should yield nil, got %v", got)
	}
}

func TestWriteAllExpandsWorkflowOnlyScopes(t *testing.T) {
	src := `
name: permissions
on: push
permissions: write-all
jobs:
  build:
    runs-on: ubuntu-latest
    steps:
      - run: echo hi
`
	res, err := Compile(src, Compiler{DefaultImage: "ubuntu:24.04"})
	if err != nil || !res.Valid || len(res.Plan.Jobs) != 1 {
		t.Fatalf("compile err=%v valid=%v jobs=%d", err, res.Valid, len(res.Plan.Jobs))
	}
	perms := res.Plan.Jobs[0].Permissions
	for _, scope := range []string{"id-token", "attestations", "artifact-metadata", "contents"} {
		if perms[scope] != "write" {
			t.Errorf("write-all permissions[%q] = %q, want write (all: %v)", scope, perms[scope], perms)
		}
	}
}
