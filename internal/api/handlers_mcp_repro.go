package api

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"path"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"github.com/dvorinka/kern/internal/store"
)

// mcpExecRepro validates a candidate patch in a fork-trust reproduction run
// (R8.1). The workflow is generated inline and stored digest-scoped under the
// hidden .kern/exec/ namespace (never as a visible project workflow), and the
// run is forced to trust_level = fork: read-only rootfs, dropped capabilities,
// no docker socket, no repository secrets and egress-filtered networking.
// Secrets are never injected into the run because fork trust is ineligible.
func (s *Server) mcpExecRepro(c *gin.Context, user store.User, args map[string]json.RawMessage, grantLabels []string, dispatchID uuid.UUID) (map[string]any, error) {
	ctx := c.Request.Context()
	slug := strings.TrimSpace(mcpArgStringOr(args, "project"))
	command := strings.TrimSpace(mcpArgStringOr(args, "command"))
	patch := mcpArgStringOr(args, "patch_diff")
	if slug == "" || command == "" || strings.TrimSpace(patch) == "" {
		return nil, fmt.Errorf("project, command and patch_diff are required")
	}
	if len(command) > 16<<10 {
		return nil, fmt.Errorf("command is too large (max 16 KiB)")
	}
	if err := validateReproPatch(patch); err != nil {
		return nil, err
	}
	p, err := s.Store.Project(ctx, user.OrgID, slug)
	if err != nil {
		return nil, err
	}
	runsOn := mcpArgStringSlice(args, "runs_on")
	if len(runsOn) == 0 {
		runsOn = []string{"self-hosted", "linux", "x64"}
	}
	if len(runsOn) > 8 {
		return nil, fmt.Errorf("runs_on accepts at most 8 labels")
	}
	for _, label := range runsOn {
		if strings.TrimSpace(label) == "" || strings.ContainsAny(label, "\r\n\x00") {
			return nil, fmt.Errorf("runs_on labels must be non-empty single-line strings")
		}
	}
	timeoutSeconds := mcpArgInt(args, "timeout_seconds", 600)
	if timeoutSeconds <= 0 || timeoutSeconds > 3600 {
		timeoutSeconds = 600
	}
	ref := strings.TrimSpace(mcpArgStringOr(args, "ref"))
	if ref == "" {
		ref = "refs/heads/" + p.DefaultBranch
	}
	sha := strings.TrimSpace(mcpArgStringOr(args, "sha"))

	workflowYAML := reproWorkflowYAML(patch, command, runsOn, timeoutSeconds)
	treq := triggerRequest{
		Event:        "workflow_dispatch",
		Ref:          ref,
		SHA:          sha,
		TrustLevel:   "fork", // forced: never honor a caller-supplied trust tier
		Actor:        user.Email,
		WorkflowPath: ".kern/exec/repro.yml",
		WorkflowYAML: workflowYAML,
	}
	run, err := s.startRunByPath(ctx, user, p, treq, grantLabels, dispatchID)
	if err != nil {
		return nil, err
	}
	s.auditAsMeta(ctx, c, user, "run.repro", run.ID.String(),
		map[string]any{"project": p.Slug, "trust_level": "fork"})
	jobs, _ := s.Store.JobsForRun(ctx, run.ID)
	jobIDs := make([]uuid.UUID, 0, len(jobs))
	for _, j := range jobs {
		jobIDs = append(jobIDs, j.ID)
	}
	return map[string]any{
		"run_id":      run.ID,
		"job_ids":     jobIDs,
		"trust_level": "fork",
		"status":      run.Status,
		"run":         run,
	}, nil
}

// reproWorkflowYAML emits the single-job reproduction workflow. The patch is
// base64-embedded so no diff content can break YAML, and the generated file is
// stored digest-scoped under .kern/exec/ by startRunByPath.
func reproWorkflowYAML(patch, command string, runsOn []string, timeoutSeconds int) string {
	quoted := make([]string, 0, len(runsOn))
	for _, label := range runsOn {
		quoted = append(quoted, "'"+strings.ReplaceAll(label, "'", "''")+"'")
	}
	minutes := (timeoutSeconds + 59) / 60
	if minutes < 1 {
		minutes = 1
	}
	encoded := base64.StdEncoding.EncodeToString([]byte(patch))
	cmd := strings.ReplaceAll(command, "\r\n", "\n")
	var b strings.Builder
	b.WriteString("name: kern exec repro\n")
	b.WriteString("on: workflow_dispatch\n")
	b.WriteString("jobs:\n")
	b.WriteString("  repro:\n")
	b.WriteString("    name: kern exec repro\n")
	b.WriteString("    runs-on: [" + strings.Join(quoted, ", ") + "]\n")
	b.WriteString("    timeout-minutes: " + strconv.Itoa(minutes) + "\n")
	b.WriteString("    steps:\n")
	b.WriteString("      - name: Apply candidate patch\n")
	b.WriteString("        run: |\n")
	b.WriteString("          printf '%s' '" + encoded + "' | base64 -d > \"${RUNNER_TEMP:-/tmp}/kern-repro.patch\"\n")
	b.WriteString("          git apply --whitespace=nowarn \"${RUNNER_TEMP:-/tmp}/kern-repro.patch\"\n")
	b.WriteString("      - name: Run repro command\n")
	b.WriteString("        run: |\n")
	for _, line := range strings.Split(cmd, "\n") {
		b.WriteString("          " + line + "\n")
	}
	return b.String()
}

// validateReproPatch rejects a candidate diff unless every touched path stays
// inside the repository checkout: absolute paths, drive prefixes, backslashes,
// quoted/escaped names, .git/ metadata and .. traversal are all refused, as is
// any non-unified input. git apply in the sandbox is the second line of defense.
func validateReproPatch(patch string) error {
	if strings.TrimSpace(patch) == "" {
		return fmt.Errorf("patch_diff is required")
	}
	if len(patch) > 512<<10 {
		return fmt.Errorf("patch_diff is too large (max 512 KiB)")
	}
	if strings.ContainsRune(patch, '\x00') {
		return fmt.Errorf("patch_diff contains a NUL byte")
	}
	if !strings.Contains(patch, "diff --git ") && !strings.Contains(patch, "\n--- ") && !strings.HasPrefix(patch, "--- ") {
		return fmt.Errorf("patch_diff must be a unified diff")
	}
	for _, raw := range strings.Split(patch, "\n") {
		line := strings.TrimRight(raw, "\r")
		switch {
		case strings.HasPrefix(line, "diff --git "):
			parts := strings.Fields(strings.TrimPrefix(line, "diff --git "))
			if len(parts) != 2 {
				return fmt.Errorf("patch_diff has an unparseable diff header")
			}
			for _, p := range parts {
				if err := validateReproPath(p); err != nil {
					return err
				}
			}
		case strings.HasPrefix(line, "--- "), strings.HasPrefix(line, "+++ "):
			p := line[4:]
			if i := strings.IndexByte(p, '\t'); i >= 0 {
				p = p[:i]
			}
			if err := validateReproPath(p); err != nil {
				return err
			}
		case strings.HasPrefix(line, "rename from "), strings.HasPrefix(line, "rename to "),
			strings.HasPrefix(line, "copy from "), strings.HasPrefix(line, "copy to "):
			fields := strings.SplitN(line, " ", 3)
			if len(fields) < 3 {
				return fmt.Errorf("patch_diff has an unparseable rename header")
			}
			if err := validateReproPath(fields[2]); err != nil {
				return err
			}
		}
	}
	return nil
}

func validateReproPath(raw string) error {
	p := strings.TrimSpace(raw)
	if p == "/dev/null" {
		return nil
	}
	if p == "" || p == "." || p == ".." {
		return fmt.Errorf("patch path %q is not a workspace-relative file", raw)
	}
	if strings.HasPrefix(p, "\"") || strings.ContainsRune(p, '"') {
		return fmt.Errorf("patch path %q uses unsupported quoting", raw)
	}
	if strings.HasPrefix(p, "a/") || strings.HasPrefix(p, "b/") {
		p = p[2:]
	}
	if strings.ContainsAny(p, "\\\x00\r") || strings.HasPrefix(p, "/") {
		return fmt.Errorf("patch path %q must be repository-relative", raw)
	}
	clean := path.Clean(p)
	if clean == "." || clean == ".." || strings.HasPrefix(clean, "../") || strings.HasPrefix(clean, "/") {
		return fmt.Errorf("patch path %q escapes the workspace", raw)
	}
	if clean == ".git" || strings.HasPrefix(clean, ".git/") {
		return fmt.Errorf("patch path %q touches git metadata", raw)
	}
	if len(clean) >= 2 && clean[1] == ':' {
		return fmt.Errorf("patch path %q must not carry a drive prefix", raw)
	}
	return nil
}
