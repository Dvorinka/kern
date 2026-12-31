package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/google/uuid"
)

func (c *cli) cmdProjects(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: kern projects list|show|create|sync|workflows|readiness")
	}
	if err := c.requireAuth(); err != nil {
		return err
	}
	sub, rest := args[0], args[1:]
	switch sub {
	case "list":
		var out struct {
			Projects []project `json:"projects"`
		}
		if err := c.api().get(ctx, "/projects", nil, &out); err != nil {
			return err
		}
		c.orJSON(out.Projects, func() {
			rows := make([][]string, 0, len(out.Projects))
			for _, p := range out.Projects {
				src := p.RepoURL
				if src == "" {
					src = p.LocalPath
				}
				rows = append(rows, []string{p.Slug, p.Name, src, p.DefaultBranch})
			}
			table([]string{"SLUG", "NAME", "SOURCE", "BRANCH"}, rows)
		})
	case "show", "get":
		slug, err := strarg(rest, 0, "project slug")
		if err != nil {
			return err
		}
		var out struct {
			Project   project    `json:"project"`
			Workflows []workflow `json:"workflows"`
		}
		if err := c.api().get(ctx, "/projects/"+slug, nil, &out); err != nil {
			return err
		}
		if c.json {
			printJSON(out)
			return nil
		}
		p := out.Project
		archived := ""
		if p.Archived {
			archived = " [archived]"
		}
		fmt.Printf("%s (%s)%s\n  source: %s%s  branch: %s\n", p.Name, p.Slug, archived,
			p.RepoURL, p.LocalPath, p.DefaultBranch)
		rows := make([][]string, 0, len(out.Workflows))
		for _, w := range out.Workflows {
			rows = append(rows, []string{w.ID, w.Name, w.Path})
		}
		table([]string{"ID", "NAME", "PATH"}, rows)
	case "create":
		opts, _ := parseFlags(rest, "slug", "name", "repo-url", "repo-full-name", "local-path", "branch")
		if opts["slug"] == "" {
			return fmt.Errorf("--slug is required")
		}
		if opts["repo-url"] == "" && opts["local-path"] == "" {
			return fmt.Errorf("--repo-url or --local-path is required")
		}
		var out struct {
			Project project `json:"project"`
		}
		err := c.api().post(ctx, "/projects", map[string]any{
			"slug": opts["slug"], "name": opts["name"], "repo_url": opts["repo-url"],
			"repo_full_name": opts["repo-full-name"], "local_path": opts["local-path"],
			"default_branch": opts["branch"],
		}, &out)
		if err != nil {
			return err
		}
		if c.json {
			printJSON(out.Project)
		} else {
			fmt.Printf("project %s created\n", out.Project.Slug)
		}
	case "delete", "rm":
		return c.projectDelete(ctx, rest)
	case "archive", "unarchive":
		return c.projectArchive(ctx, sub, rest)
	case "clear":
		return c.projectClear(ctx, rest)
	case "sync":
		slug, err := strarg(rest, 0, "project slug")
		if err != nil {
			return err
		}
		var out struct {
			SHA       string `json:"sha"`
			Workflows []struct {
				Path        string `json:"path"`
				Name        string `json:"name"`
				Valid       bool   `json:"valid"`
				Diagnostics []struct {
					Level   string `json:"level"`
					Code    string `json:"code"`
					Message string `json:"message"`
				} `json:"diagnostics"`
			} `json:"workflows"`
		}
		if err := c.api().post(ctx, "/projects/"+slug+"/sync", map[string]any{}, &out); err != nil {
			return err
		}
		if c.json {
			printJSON(out)
			return nil
		}
		fmt.Printf("synced at %s\n", out.SHA)
		rows := make([][]string, 0, len(out.Workflows))
		for _, w := range out.Workflows {
			status := "ok"
			if !w.Valid {
				status = "invalid"
			}
			rows = append(rows, []string{w.Path, w.Name, status, fmt.Sprintf("%d", len(w.Diagnostics))})
			for _, d := range w.Diagnostics {
				rows = append(rows, []string{"", "", d.Level + ": " + d.Code, d.Message})
			}
		}
		table([]string{"PATH", "NAME", "STATUS", "DIAGS"}, rows)
	case "workflows":
		slug, err := strarg(rest, 0, "project slug")
		if err != nil {
			return err
		}
		var out struct {
			Workflows []workflow `json:"workflows"`
		}
		if err := c.api().get(ctx, "/projects/"+slug+"/workflows", nil, &out); err != nil {
			return err
		}
		c.orJSON(out.Workflows, func() {
			rows := make([][]string, 0, len(out.Workflows))
			for _, w := range out.Workflows {
				rows = append(rows, []string{w.ID, w.Name, w.Path})
			}
			table([]string{"ID", "NAME", "PATH"}, rows)
		})
	case "readiness":
		var slug, wf string
		switch len(rest) {
		case 1:
			slug, wf = c.project, rest[0]
		case 2:
			slug, wf = rest[0], rest[1]
		default:
			return fmt.Errorf("usage: kern projects readiness [<project>] <workflow>")
		}
		if slug == "" {
			return fmt.Errorf("project required — positional arg, -p/--project, or `kern config set project <slug>`")
		}
		workflowID, err := c.resolveWorkflow(ctx, slug, wf)
		if err != nil {
			return err
		}
		var out struct {
			Ready        bool `json:"ready"`
			TagTriggered bool `json:"tag_triggered"`
			Workflow     struct {
				Name     string `json:"name"`
				Path     string `json:"path"`
				Disabled bool   `json:"disabled"`
			} `json:"workflow"`
			Blockers []struct {
				Code    string `json:"code"`
				Message string `json:"message"`
			} `json:"blockers"`
			Warnings []struct {
				Code    string `json:"code"`
				Message string `json:"message"`
			} `json:"warnings"`
			Jobs []struct {
				Key             string   `json:"key"`
				RunsOn          []string `json:"runs_on"`
				MatchingRunners int      `json:"matching_runners"`
				RunnerNames     []string `json:"runner_names"`
			} `json:"jobs"`
		}
		if err := c.api().get(ctx, "/projects/"+slug+"/workflows/"+workflowID+"/readiness", nil, &out); err != nil {
			return err
		}
		if c.json {
			printJSON(out)
			if !out.Ready {
				return fmt.Errorf("workflow is not release-ready")
			}
			return nil
		}
		state := styleStatus("success")
		if !out.Ready {
			state = styleStatus("failure")
		}
		fmt.Printf("%s %s (%s) — tag pushes: %v\n", state, out.Workflow.Name, out.Workflow.Path, out.TagTriggered)
		for _, b := range out.Blockers {
			fmt.Printf("BLOCKER %-18s %s\n", b.Code, b.Message)
		}
		for _, w := range out.Warnings {
			fmt.Printf("warning %-18s %s\n", w.Code, w.Message)
		}
		rows := make([][]string, 0, len(out.Jobs))
		for _, j := range out.Jobs {
			names := strings.Join(j.RunnerNames, ",")
			if names == "" {
				names = "-"
			}
			rows = append(rows, []string{j.Key, strings.Join(j.RunsOn, ","), fmt.Sprintf("%d", j.MatchingRunners), names})
		}
		table([]string{"JOB", "RUNS-ON", "MATCHING", "RUNNERS"}, rows)
		if !out.Ready {
			return fmt.Errorf("workflow is not release-ready")
		}
	case "disable":
		opts, pos := parseFlagsEx(rest, []string{"yes", "dry-run", "enable"}, "project")
		slug := first(opts["project"], c.project)
		if slug == "" && len(pos) >= 1 {
			slug = pos[0]
			pos = pos[1:]
		}
		if slug == "" || len(pos) < 1 {
			return fmt.Errorf("usage: kern projects disable <project> <workflow> [--enable] [--dry-run] [--yes]")
		}
		wfID, err := c.resolveWorkflow(ctx, slug, pos[0])
		if err != nil {
			return err
		}
		disabled := opts["enable"] != "true"
		preview := map[string]any{"action": "workflow.disable", "project": slug, "workflow": pos[0], "workflow_id": wfID, "disabled": disabled}
		if opts["dry-run"] == "true" {
			c.orJSON(preview, func() {
				fmt.Printf("dry-run: would set disabled=%v on %s/%s\n", disabled, slug, pos[0])
			})
			return nil
		}
		if opts["yes"] != "true" {
			return fmt.Errorf("disabling or enabling a workflow changes dispatch behavior - preview with --dry-run, then re-run with --yes")
		}
		var out struct {
			Workflow workflow `json:"workflow"`
		}
		if err := c.api().patch(ctx, "/projects/"+url.PathEscape(slug)+"/workflows/"+wfID, map[string]any{"disabled": disabled}, &out); err != nil {
			return err
		}
		c.orJSON(out.Workflow, func() {
			fmt.Printf("workflow %s disabled=%v\n", out.Workflow.Path, out.Workflow.Disabled)
		})
	case "source":
		if len(rest) == 0 {
			return fmt.Errorf("usage: kern projects source upload <project> <tar.gz> [--sha256 D] | resolve <project> --sha256 D")
		}
		op := rest[0]
		switch op {
		case "upload":
			opts, pos := parseFlags(rest[1:], "sha256", "project")
			slug := first(opts["project"], c.project)
			if slug == "" && len(pos) > 0 {
				slug = pos[0]
				pos = pos[1:]
			}
			if slug == "" || len(pos) < 1 {
				return fmt.Errorf("usage: kern projects source upload <project> <tar.gz> [--sha256 D]")
			}
			fh, err := os.Open(pos[0])
			if err != nil {
				return fmt.Errorf("open source bundle: %w", err)
			}
			defer fh.Close()
			q := url.Values{}
			if opts["sha256"] != "" {
				q.Set("sha256", opts["sha256"])
			}
			path := "/projects/" + url.PathEscape(slug) + "/source"
			if enc := q.Encode(); enc != "" {
				path += "?" + enc
			}
			var out map[string]any
			if err := c.api().putFile(ctx, path, fh, &out); err != nil {
				return err
			}
			c.orJSON(out, func() {
				fmt.Printf("uploaded source bundle %v (%v bytes)\n", out["bundle_ref"], out["size_bytes"])
			})
		case "resolve":
			opts, pos := parseFlags(rest[1:], "sha256", "project")
			slug := first(opts["project"], c.project)
			if slug == "" && len(pos) > 0 {
				slug = pos[0]
			}
			if slug == "" || opts["sha256"] == "" {
				return fmt.Errorf("usage: kern projects source resolve <project> --sha256 D")
			}
			q := url.Values{"sha256": {opts["sha256"]}}
			var out map[string]any
			if err := c.api().get(ctx, "/projects/"+url.PathEscape(slug)+"/source/resolve", q, &out); err != nil {
				return err
			}
			c.orJSON(out, func() {
				fmt.Printf("resolved bundle %v (%v bytes, deduped=%v)\n", out["bundle_ref"], out["size_bytes"], out["deduped"])
			})
		default:
			return fmt.Errorf("unknown projects source action %q - try upload or resolve", op)
		}
	default:
		return fmt.Errorf("unknown projects subcommand %q", sub)
	}
	return nil
}

func (c *cli) cmdRuns(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: kern runs list|show|trigger|cancel|approve|rerun|logs|wait|watch")
	}
	if err := c.requireAuth(); err != nil {
		return err
	}
	sub, rest := args[0], args[1:]
	switch sub {
	case "list":
		norm := make([]string, 0, len(rest))
		for _, a := range rest {
			if a == "-b" {
				a = "--branch"
			}
			norm = append(norm, a)
		}
		opts, pos := parseFlags(norm, "status", "limit", "offset", "project", "ref", "branch", "pr", "workflow", "classification", "cause")
		project := first(opts["project"], c.project)
		q := url.Values{}
		if v := first(opts["ref"], opts["branch"]); v != "" {
			q.Set("ref", v)
		}
		if v := first(opts["classification"], opts["cause"]); v != "" {
			q.Set("classification", v)
		}
		for _, k := range []string{"status", "limit", "offset", "pr", "workflow"} {
			if v := opts[k]; v != "" {
				q.Set(k, v)
			}
		}
		if len(pos) > 0 {
			project = pos[0]
		}
		if project != "" {
			q.Set("project", project)
		}
		var out struct {
			Runs  []run `json:"runs"`
			Total int   `json:"total"`
		}
		if err := c.api().get(ctx, "/runs", q, &out); err != nil {
			return err
		}
		c.orJSON(out.Runs, func() {
			rows := make([][]string, 0, len(out.Runs))
			for _, r := range out.Runs {
				branch := strings.TrimPrefix(strings.TrimPrefix(r.Ref, "refs/heads/"), "refs/tags/")
				if strings.HasPrefix(r.Ref, "refs/pull/") && len(r.Source) > 0 {
					var src struct {
						HeadRef string `json:"head_ref"`
					}
					if json.Unmarshal(r.Source, &src) == nil && src.HeadRef != "" {
						branch = src.HeadRef
					}
				}
				if branch == "" {
					branch = "-"
				}
				d := "-"
				if r.StartedAt != nil {
					d = dur(*r.StartedAt, r.CompletedAt)
				}
				state := r.Conclusion
				if state == "" {
					state = r.Status
				}
				rows = append(rows, []string{shortID(r.ID), fmt.Sprintf("#%d", r.RunNumber),
					r.ProjectSlug, r.WorkflowName, branch, styleStatus(state), d, relT(r.CreatedAt)})
			}
			table([]string{"ID", "RUN", "PROJECT", "WORKFLOW", "BRANCH", "STATUS", "DUR", "AGE"}, rows)
		})
	case "show":
		id, err := strarg(rest, 0, "run id")
		if err != nil {
			return err
		}
		return c.showRun(ctx, id)
	case "watch":
		return c.runsWatch(ctx, rest)
	case "wait":
		opts, pos := parseFlagsEx(rest, []string{"failed-logs"}, "interval", "timeout")
		id, err := strarg(pos, 0, "run id")
		if err != nil {
			return err
		}
		return c.waitRun(ctx, id, opts["interval"], opts["timeout"], opts["failed-logs"] == "true")
	case "trigger":
		// Extract repeatable -f/--field key=value inputs and short -w/--watch before standard parsing.
		kvInputs := map[string]any{}
		var norm []string
		for i := 0; i < len(rest); i++ {
			a := rest[i]
			if a == "--" {
				norm = append(norm, rest[i:]...)
				break
			}
			if a == "-w" {
				norm = append(norm, "--watch")
				continue
			}
			if a == "-f" || a == "--field" {
				if i+1 >= len(rest) {
					return fmt.Errorf("%s requires key=value", a)
				}
				i++
				k, v, ok := strings.Cut(rest[i], "=")
				if !ok || strings.TrimSpace(k) == "" {
					return fmt.Errorf("%s expects key=value, got %q", a, rest[i])
				}
				kvInputs[strings.TrimSpace(k)] = v
				continue
			}
			if strings.HasPrefix(a, "--field=") {
				raw := strings.TrimPrefix(a, "--field=")
				k, v, ok := strings.Cut(raw, "=")
				if !ok || strings.TrimSpace(k) == "" {
					return fmt.Errorf("--field expects key=value, got %q", raw)
				}
				kvInputs[strings.TrimSpace(k)] = v
				continue
			}
			norm = append(norm, a)
		}
		opts, pos := parseFlagsEx(norm,
			[]string{"each-runner", "split-auto", "watch", "open", "failed-logs"},
			"event", "ref", "sha", "inputs", "workflow-path", "runners", "split", "interval", "timeout", "trust-level")
		var slug, wf string
		switch len(pos) {
		case 0:
			slug = c.project
		case 1:
			slug, wf = c.project, pos[0]
		case 2:
			slug, wf = pos[0], pos[1]
		default:
			return fmt.Errorf("usage: kern runs trigger [<project>] <workflow> [--ref R] [-f k=v] [--each-runner] [--runners a,b] [--split N|--split-auto] [--watch] [--open]")
		}
		if slug == "" {
			return fmt.Errorf("project required — positional arg, -p/--project, or `kern config set project <slug>`")
		}
		body := map[string]any{
			"event": opts["event"], "ref": opts["ref"], "sha": opts["sha"],
		}
		if tl := opts["trust-level"]; tl != "" {
			body["trust_level"] = tl
		}
		if opts["each-runner"] == "true" {
			body["each_runner"] = true
		}
		if rs := splitCSV(opts["runners"]); len(rs) > 0 {
			body["runners"] = rs
		}
		if opts["split-auto"] == "true" {
			body["split_auto"] = true
		} else if s := atoi(opts["split"]); s > 1 {
			body["split"] = s
		}
		inputs := map[string]any{}
		if raw := opts["inputs"]; raw != "" {
			if err := json.Unmarshal([]byte(raw), &inputs); err != nil {
				return fmt.Errorf("--inputs must be a JSON object: %w", err)
			}
		}
		for k, v := range kvInputs {
			inputs[k] = v
		}
		if len(inputs) > 0 {
			body["inputs"] = inputs
		}
		var out struct {
			Run run `json:"run"`
		}
		var err error
		if wp := opts["workflow-path"]; wp != "" {
			// By-path trigger: the file lives at --ref/--sha in the repo and
			// need not be a synced workflow — unmerged workflow testing.
			body["workflow_path"] = wp
			err = c.api().post(ctx, "/projects/"+slug+"/runs", body, &out)
		} else {
			if wf == "" {
				return fmt.Errorf("usage: kern runs trigger [<project>] <workflow> [--ref R] [-f k=v] [--each-runner] [--runners a,b] [--split N|--split-auto] [--watch] [--open]")
			}
			workflowID, werr := c.resolveWorkflow(ctx, slug, wf)
			if werr != nil {
				return werr
			}
			err = c.api().post(ctx, "/projects/"+slug+"/workflows/"+workflowID+"/runs", body, &out)
		}
		if err != nil {
			return err
		}
		if opts["open"] == "true" {
			_ = openBrowser(strings.TrimRight(c.server, "/") + "/runs/" + out.Run.ID)
		}
		if opts["watch"] == "true" {
			if !c.json {
				fmt.Fprintf(os.Stderr, "run %s (#%d) triggered — waiting…\n", shortID(out.Run.ID), out.Run.RunNumber)
			}
			return c.waitRun(ctx, out.Run.ID, opts["interval"], opts["timeout"], opts["failed-logs"] == "true")
		}
		if c.json {
			printJSON(out.Run)
		} else {
			fmt.Printf("run %s (#%d) triggered  %s\n", styleBold(shortID(out.Run.ID)), out.Run.RunNumber,
				styleDim(strings.TrimRight(c.server, "/")+"/runs/"+out.Run.ID))
		}
	case "rerun":
		id, err := strarg(rest, 0, "run id")
		if err != nil {
			return err
		}
		opts, _ := parseFlagsEx(rest[1:], []string{"failed", "watch", "failed-logs"}, "job", "interval", "timeout")
		body := map[string]any{}
		if opts["failed"] == "true" {
			body["failed"] = true
		}
		if j := opts["job"]; j != "" {
			body["jobs"] = []string{j}
		}
		var out struct {
			Run  run `json:"run"`
			Jobs int `json:"jobs"`
		}
		if err := c.api().post(ctx, "/runs/"+id+"/rerun", body, &out); err != nil {
			return err
		}
		if opts["watch"] == "true" {
			if !c.json {
				fmt.Fprintf(os.Stderr, "run %s rerun - waiting...\n", shortID(out.Run.ID))
			}
			return c.waitRun(ctx, out.Run.ID, opts["interval"], opts["timeout"], opts["failed-logs"] == "true")
		}
		if c.json {
			printJSON(out.Run)
		} else if out.Jobs > 0 {
			fmt.Printf("run %s → %s (%d jobs requeued)\n", shortID(out.Run.ID), out.Run.Status, out.Jobs)
		} else {
			fmt.Printf("run %s → %s\n", shortID(out.Run.ID), out.Run.Status)
		}
	case "cancel", "approve":
		id, err := strarg(rest, 0, "run id")
		if err != nil {
			return err
		}
		opts, _ := parseFlagsEx(rest[1:], []string{"yes", "dry-run"})
		preview := map[string]any{"action": "run." + sub, "run_id": id}
		proceed, gerr := c.destructiveGate(opts, sub+" run "+id, preview)
		if gerr != nil || !proceed {
			return gerr
		}
		var out struct {
			Run run `json:"run"`
		}
		if err := c.api().post(ctx, "/runs/"+id+"/"+sub, map[string]any{}, &out); err != nil {
			return err
		}
		if c.json {
			printJSON(out.Run)
		} else {
			fmt.Printf("run %s → %s\n", shortID(out.Run.ID), out.Run.Status)
		}
	case "logs":
		// -f is the depot/gh spelling of --follow.
		norm := make([]string, 0, len(rest))
		for _, a := range rest {
			if a == "-f" {
				a = "--follow"
			}
			norm = append(norm, a)
		}
		opts, pos := parseFlagsEx(norm, []string{"follow", "failed"}, "job", "step", "follow", "out", "search", "project", "limit")
		if opts["search"] != "" {
			return c.searchLogs(ctx, opts["search"], first(pos...), first(opts["project"], c.project), opts["limit"])
		}
		id, err := strarg(pos, 0, "run id")
		if err != nil {
			return err
		}
		follow := opts["follow"]
		if follow == "false" {
			follow = ""
		}
		return c.runLogs(ctx, id, opts["job"], opts["step"], follow, opts["out"], opts["failed"] == "true")
	case "jobs":
		if len(rest) == 0 {
			return fmt.Errorf("usage: kern runs jobs <run-id...>")
		}
		ids := splitCSV(strings.Join(rest, ","))
		q := url.Values{"ids": {strings.Join(ids, ",")}}
		var out map[string]any
		if err := c.api().get(ctx, "/runs/jobs", q, &out); err != nil {
			return err
		}
		c.orJSON(out, func() {
			rows := [][]string{}
			if grouped, ok := out["jobs"].(map[string]any); ok {
				for rid, raw := range grouped {
					if list, ok := raw.([]any); ok {
						for _, j := range list {
							if m, ok := j.(map[string]any); ok {
								rows = append(rows, []string{shortID(rid), fmt.Sprint(m["name"]), fmt.Sprint(m["status"]), fmt.Sprint(m["conclusion"])})
							}
						}
					}
				}
			}
			table([]string{"RUN", "JOB", "STATUS", "CONCLUSION"}, rows)
		})
	case "counts":
		opts, _ := parseFlags(rest, "project", "days")
		q := url.Values{}
		if v := first(opts["project"], c.project); v != "" {
			q.Set("project", v)
		}
		if opts["days"] != "" {
			q.Set("days", opts["days"])
		}
		var out map[string]any
		if err := c.api().get(ctx, "/runs/day-counts", q, &out); err != nil {
			return err
		}
		c.orJSON(out, func() {
			rows := [][]string{}
			if days, ok := out["days"].([]any); ok {
				for _, raw := range days {
					if m, ok := raw.(map[string]any); ok {
						rows = append(rows, []string{fmt.Sprint(m["day"]), fmt.Sprint(m["project"]), fmt.Sprint(m["total"]), fmt.Sprint(m["failed"])})
					}
				}
			}
			table([]string{"DAY", "PROJECT", "TOTAL", "FAILED"}, rows)
		})
	case "queued":
		opts, _ := parseFlags(rest, "limit")
		q := url.Values{}
		if opts["limit"] != "" {
			q.Set("limit", opts["limit"])
		}
		var out map[string]any
		if err := c.api().get(ctx, "/jobs", q, &out); err != nil {
			return err
		}
		c.orJSON(out, func() {
			rows := [][]string{}
			if jobs, ok := out["jobs"].([]any); ok {
				for _, raw := range jobs {
					if m, ok := raw.(map[string]any); ok {
						rows = append(rows, []string{shortID(fmt.Sprint(m["id"])), fmt.Sprint(m["name"]), fmt.Sprint(m["status"]), fmt.Sprint(m["queue_reason"])})
					}
				}
			}
			table([]string{"ID", "JOB", "STATUS", "REASON"}, rows)
		})
	case "tests":
		id, err := strarg(rest, 0, "run id")
		if err != nil {
			return err
		}
		var out map[string]any
		if err := c.api().get(ctx, "/runs/"+url.PathEscape(id)+"/tests", nil, &out); err != nil {
			return err
		}
		c.orJSON(out, func() {
			rows := [][]string{}
			if tests, ok := out["tests"].([]any); ok {
				for _, raw := range tests {
					if m, ok := raw.(map[string]any); ok {
						rows = append(rows, []string{fmt.Sprint(m["name"]), fmt.Sprint(m["status"]), fmt.Sprint(m["job_key"]), fmt.Sprint(m["flaky"])})
					}
				}
			}
			table([]string{"TEST", "STATUS", "JOB", "FLAKY"}, rows)
		})
	case "clear-cancelled":
		opts, _ := parseFlagsEx(rest, []string{"yes", "dry-run"}, "project")
		slug := first(opts["project"], c.project)
		preview := map[string]any{"action": "runs.clear_cancelled", "project": slug}
		proceed, gerr := c.destructiveGate(opts, "clear cancelled runs", preview)
		if gerr != nil || !proceed {
			return gerr
		}
		q := url.Values{}
		if slug != "" {
			q.Set("project", slug)
		}
		var out struct {
			Cleared int `json:"cleared"`
		}
		if err := c.api().do(ctx, "POST", "/runs/clear-cancelled", q, nil, &out); err != nil {
			return err
		}
		c.orJSON(out, func() { fmt.Printf("%d cancelled run(s) cleared from default lists\n", out.Cleared) })
	case "prune":
		return c.runsPrune(ctx, rest)
	case "clear":
		return c.runsClear(ctx, rest)
	case "delete", "rm":
		return c.runsDelete(ctx, rest)
	case "cancel-stale", "cancel-bulk":
		return c.runsCancelStale(ctx, rest)
	case "remediate":
		opts, pos := parseFlagsEx(rest, []string{"dismiss"}, "step")
		jobID, err := strarg(pos, 0, "job id")
		if err != nil {
			return err
		}
		n := atoi(opts["step"])
		if n <= 0 {
			return fmt.Errorf("--step N is required")
		}
		if opts["dismiss"] == "true" {
			if err := c.api().post(ctx, "/jobs/"+jobID+"/remediate-dismiss",
				map[string]any{"step": n}, nil); err != nil {
				return err
			}
			c.orJSON(map[string]any{"dismissed": true, "job_id": jobID, "step": n}, func() {
				fmt.Println("remediation dismissed")
			})
			return nil
		}
		var out struct {
			Requeued bool `json:"requeued"`
		}
		if err := c.api().post(ctx, "/jobs/"+jobID+"/remediate",
			map[string]any{"step": n}, &out); err != nil {
			return err
		}
		c.orJSON(out, func() {
			fmt.Println("remediation approved; job requeued")
		})
	default:
		return fmt.Errorf("unknown runs subcommand %q", sub)
	}
	return nil
}

func (c *cli) resolveWorkflow(ctx context.Context, slug, want string) (string, error) {
	if _, err := uuid.Parse(want); err == nil {
		return want, nil
	}
	var out struct {
		Workflows []workflow `json:"workflows"`
	}
	if err := c.api().get(ctx, "/projects/"+slug+"/workflows", nil, &out); err != nil {
		return "", err
	}
	var matches []workflow
	for _, w := range out.Workflows {
		if w.Path == want || w.Name == want || filepath.Base(w.Path) == want {
			matches = append(matches, w)
		}
	}
	switch len(matches) {
	case 0:
		return "", fmt.Errorf("no workflow matching %q in project %s", want, slug)
	case 1:
		return matches[0].ID, nil
	}
	names := make([]string, 0, len(matches))
	for _, w := range matches {
		names = append(names, w.Path)
	}
	return "", fmt.Errorf("workflow %q is ambiguous: %s", want, strings.Join(names, ", "))
}

// waitRun polls a run until it reaches a terminal state and prints the
// outcome plus any failed jobs — the monitoring primitive scripts and
// agents use to gate on CI completion. --interval (default 5s) and
// --timeout (default 30m, 0 = forever) tune the poll.
func (c *cli) waitRun(ctx context.Context, id, intervalStr, timeoutStr string, failedLogs bool) error {
	interval := 5 * time.Second
	if intervalStr != "" {
		d, err := time.ParseDuration(intervalStr)
		if err != nil {
			return fmt.Errorf("--interval: %w", err)
		}
		interval = d
	}
	var deadline time.Time
	if timeoutStr != "" && timeoutStr != "0" {
		d, err := time.ParseDuration(timeoutStr)
		if err != nil {
			return fmt.Errorf("--timeout: %w", err)
		}
		deadline = time.Now().Add(d)
	}
	for {
		var out runDetail
		if err := c.api().get(ctx, "/runs/"+id, nil, &out); err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if !isTransientAPIError(err) {
				return err
			}
			if !deadline.IsZero() && time.Now().After(deadline) {
				return fmt.Errorf("timed out waiting for run %s after transient error: %w", shortID(id), err)
			}
			if !c.json {
				fmt.Fprintf(os.Stderr, "run %s: transient error (%v); retrying in %s\n", shortID(id), err, interval)
			}
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(interval):
			}
			continue
		}
		r := out.Run
		if r.Status == "completed" || r.Status == "failed" || r.Status == "cancelled" {
			failedRun := r.Conclusion == "failure" || r.Conclusion == "timed_out"
			if c.json {
				printJSON(out)
			} else {
				fmt.Printf("run %s #%d — %s %s (%s)\n", shortID(r.ID), r.RunNumber, r.Status, r.Conclusion, r.Event)
				for _, j := range out.Jobs {
					if j.Conclusion != "failure" && j.Conclusion != "timed_out" && j.Conclusion != "cancelled" {
						continue
					}
					fmt.Printf("  %s: %s\n", j.Name, j.Conclusion)
					if j.Error != "" {
						fmt.Printf("    error: %s\n", j.Error)
					}
					for _, st := range j.Steps {
						if st.Conclusion != "failure" && st.Conclusion != "timed_out" {
							continue
						}
						extra := ""
						if st.ExitCode != nil {
							extra = fmt.Sprintf(" (exit %d)", *st.ExitCode)
						}
						fmt.Printf("    step %d %s%s\n", st.Number, st.Name, extra)
					}
				}
				if failedRun {
					fmt.Printf("  logs: kern runs logs %s --failed\n", shortID(r.ID))
				}
			}
			if failedLogs && !c.json && failedRun {
				if lerr := c.runLogs(ctx, id, "", "", "", "", true); lerr != nil {
					fmt.Fprintln(os.Stderr, "logs:", lerr)
				}
			}
			// CI gating depends on the exit code: a concluded-but-failed run
			// must not look like success to scripts and agents.
			switch r.Conclusion {
			case "failure", "cancelled", "timed_out", "action_required", "startup_failure":
				return fmt.Errorf("run %s concluded %s", shortID(r.ID), r.Conclusion)
			}
			if r.Status != "completed" {
				return fmt.Errorf("run %s %s", shortID(r.ID), r.Status)
			}
			return nil
		}
		if !deadline.IsZero() && time.Now().After(deadline) {
			return fmt.Errorf("timed out waiting for run %s (still %s)", shortID(r.ID), r.Status)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(interval):
		}
	}
}

func (c *cli) showRun(ctx context.Context, id string) error {
	var out runDetail
	if err := c.api().get(ctx, "/runs/"+id, nil, &out); err != nil {
		return err
	}
	if c.json {
		printJSON(out)
		return nil
	}
	r := out.Run
	fmt.Printf("run %s #%d — %s %s (%s %s)\n  project %s, workflow %s, sha %s\n",
		shortID(r.ID), r.RunNumber, r.Status, r.Conclusion, r.Event, r.Ref,
		r.ProjectSlug, r.WorkflowName, short(r.SHA, 8))
	for _, j := range out.Jobs {
		concl := j.Conclusion
		if concl == "" {
			concl = "-"
		}
		line := fmt.Sprintf("  %-28s %-11s %s", j.Name, j.Status, concl)
		if j.RunnerName != "" {
			line += "  @" + j.RunnerName
		}
		if j.Attempt > 1 {
			line += fmt.Sprintf("  attempt %d", j.Attempt)
		}
		if j.StartedAt != nil {
			line += "  " + dur(*j.StartedAt, j.CompletedAt)
			if j.QueuedAt != nil {
				line += " (+" + dur(*j.QueuedAt, j.StartedAt) + " queue)"
			}
		}
		if len(j.Metrics) > 0 {
			var m struct {
				CPUPct   float64 `json:"cpu_pct_peak"`
				MemBytes int64   `json:"mem_bytes_peak"`
				DiskPeak int64   `json:"disk_bytes_peak"`
			}
			if json.Unmarshal(j.Metrics, &m) == nil {
				line += fmt.Sprintf("  cpu %.0f%% · mem %s", m.CPUPct, humanBytes(m.MemBytes))
				if m.DiskPeak > 0 {
					line += " · disk " + humanBytes(m.DiskPeak)
				}
			}
		}
		fmt.Println(line)
		if j.QueueReason != "" {
			fmt.Printf("      → queued: %s (runs-on: %s)\n", j.QueueReason, strings.Join(j.RunsOn, ", "))
		}
		if j.Error != "" {
			fmt.Printf("      → error: %s\n", j.Error)
		}
		for _, st := range j.Steps {
			mark := " "
			switch st.Conclusion {
			case "success":
				mark = "✓"
			case "failure":
				mark = "✗"
			case "skipped":
				mark = "-"
			case "cancelled":
				mark = "!"
			}
			stepLine := fmt.Sprintf("    %s %-36s %s", mark, st.Name, st.Status)
			if st.ExitCode != nil && *st.ExitCode != 0 {
				stepLine += fmt.Sprintf("  exit %d", *st.ExitCode)
			}
			if st.StartedAt != nil {
				stepLine += "  " + dur(*st.StartedAt, st.FinishedAt)
			}
			fmt.Println(stepLine)
			if len(st.Diagnosis) > 0 {
				var d struct {
					Kind        string `json:"kind"`
					Summary     string `json:"summary"`
					Suggestion  string `json:"suggestion"`
					Fixable     bool   `json:"fixable"`
					Remediation *struct {
						Applied  bool     `json:"applied"`
						Approved bool     `json:"approved"`
						Result   string   `json:"result"`
						Fix      []string `json:"fix"`
					} `json:"remediation"`
				}
				if json.Unmarshal(st.Diagnosis, &d) == nil && d.Kind != "" {
					fmt.Printf("      → %s: %s\n        fix: %s\n", d.Kind, d.Summary, d.Suggestion)
					if d.Remediation != nil {
						fmt.Printf("        remediation: %s (applied=%v approved=%v)\n",
							d.Remediation.Result, d.Remediation.Applied, d.Remediation.Approved)
					}
				}
			}
		}
	}
	if r.Conclusion == "failure" || r.Conclusion == "timed_out" || r.Conclusion == "cancelled" {
		fmt.Printf("\nlogs: kern runs logs %s --failed\ndiagnose: kern diagnose %s\n", shortID(r.ID), shortID(r.ID))
	}
	return nil
}

// logTarget pairs a step (or a prepare/preflight job error) with its job
// directory name for --out exports.
type logTarget struct {
	job    string
	st     step
	jobErr string
}

// selectLogTargets picks the steps (or job-level error) a logs invocation
// should fetch. failedOnly keeps failure/timed_out steps; a failed job that
// never produced a failed step still surfaces its masked job error so
// prepare/preflight failures are inspectable without a separate diagnose call.
func selectLogTargets(out runDetail, jobFilter, stepFilter string, failedOnly bool) []logTarget {
	var targets []logTarget
	for _, j := range out.Jobs {
		if jobFilter != "" && j.Key != jobFilter && j.JobKey != jobFilter && j.Name != jobFilter {
			continue
		}
		label := first(j.JobKey, j.Key, j.Name)
		selected := 0
		for _, st := range j.Steps {
			if stepFilter != "" && fmt.Sprintf("%d", st.Number) != stepFilter {
				continue
			}
			if failedOnly && st.Conclusion != "failure" && st.Conclusion != "timed_out" {
				continue
			}
			targets = append(targets, logTarget{job: label, st: st})
			selected++
		}
		if selected == 0 && stepFilter == "" && strings.TrimSpace(j.Error) != "" &&
			(j.Conclusion == "failure" || j.Conclusion == "timed_out") {
			targets = append(targets, logTarget{job: label, jobErr: strings.TrimSpace(j.Error)})
		}
	}
	return targets
}

func logTargetHeader(t logTarget) string {
	name := t.st.Name
	if name == "" {
		name = "job error"
	}
	if t.job == "" {
		return name
	}
	return t.job + " / " + name
}

// runLogs pages through step logs; --follow polls until every selected step is
// terminal. Sequential per-step streaming keeps ordering readable. With --out
// each step lands in <dir>/run-<id>/<job>/<step>.log plus a run.json summary.
func (c *cli) runLogs(ctx context.Context, runID, jobFilter, stepFilter, follow, outDir string, failedOnly bool) error {
	collect := func() (runDetail, []logTarget, error) {
		var out runDetail
		if err := c.api().get(ctx, "/runs/"+runID, nil, &out); err != nil {
			return out, nil, err
		}
		return out, selectLogTargets(out, jobFilter, stepFilter, failedOnly), nil
	}
	var out runDetail
	var targets []logTarget
	for {
		var err error
		out, targets, err = collect()
		if err != nil {
			return err
		}
		// A freshly dispatched run may not have materialized steps yet;
		// --follow waits for them instead of failing with "no steps matched".
		if len(targets) > 0 || follow == "" ||
			(out.Run.Status != "queued" && out.Run.Status != "running" && out.Run.Status != "pending") {
			break
		}
		timer := time.NewTimer(800 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
	if len(targets) == 0 {
		if failedOnly {
			if out.Run.Status == "completed" && (out.Run.Conclusion == "success" || out.Run.Conclusion == "") {
				return nil
			}
			return fmt.Errorf("no failed steps matched")
		}
		return fmt.Errorf("no steps matched")
	}

	var dir string
	if outDir != "" {
		dir = filepath.Join(outDir, "run-"+runID)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
		if data, err := json.MarshalIndent(out, "", "  "); err == nil {
			_ = os.WriteFile(filepath.Join(dir, "run.json"), data, 0o644)
		}
	}
	for _, t := range targets {
		var f *os.File
		if t.st.ID == "" {
			// Job-level prepare/preflight error, not a runner step log.
			if dir != "" {
				jd := filepath.Join(dir, fileSafe(t.job))
				if err := os.MkdirAll(jd, 0o755); err != nil {
					return err
				}
				if err := os.WriteFile(filepath.Join(jd, "job-error.log"), []byte(t.jobErr+"\n"), 0o644); err != nil {
					return err
				}
			} else {
				fmt.Printf("== %s\n%s\n", logTargetHeader(t), t.jobErr)
			}
			continue
		}
		if dir != "" {
			jd := filepath.Join(dir, fileSafe(t.job))
			if err := os.MkdirAll(jd, 0o755); err != nil {
				return err
			}
			name := fmt.Sprintf("%d-%s.log", t.st.Number, fileSafe(t.st.Name))
			var err error
			if f, err = os.Create(filepath.Join(jd, name)); err != nil {
				return err
			}
		} else {
			fmt.Printf("== %s\n", logTargetHeader(t))
		}
		offset := int64(0)
		for {
			var chunk stepLog
			q := url.Values{"offset": {fmt.Sprintf("%d", offset)}}
			if err := c.api().get(ctx, "/steps/"+t.st.ID+"/logs", q, &chunk); err != nil {
				if f != nil {
					f.Close()
				}
				return err
			}
			if f != nil {
				_, _ = f.WriteString(chunk.Text)
			} else {
				fmt.Print(chunk.Text)
			}
			prev := offset
			offset = chunk.NextOffset
			terminal := chunk.Status != "running" && chunk.Status != "queued"
			// Drain every buffered chunk — the API caps each response, so a
			// single fetch silently truncates logs past the cap.
			if offset <= prev || (offset >= chunk.Size && (follow == "" || terminal)) {
				break
			}
			if follow == "" || (terminal && offset < chunk.Size) {
				continue // still draining the snapshot — no need to wait
			}
			timer := time.NewTimer(800 * time.Millisecond)
			select {
			case <-ctx.Done():
				timer.Stop()
				if f != nil {
					f.Close()
				}
				return ctx.Err()
			case <-timer.C:
			}
		}
		if f != nil {
			f.Close()
		}
	}
	if dir != "" {
		fmt.Printf("wrote %d step logs to %s\n", len(targets), dir)
	}
	return nil
}

// searchLogs backs `kern logs --search` — the global step-log grep. runID
// scopes to one run (short prefix or uuid), project to a project slug.
func (c *cli) searchLogs(ctx context.Context, query, runID, project, limit string) error {
	q := url.Values{"q": {query}}
	if runID != "" {
		q.Set("run", runID)
	}
	if project != "" {
		q.Set("project", project)
	}
	if limit != "" {
		q.Set("limit", limit)
	}
	var out struct {
		Hits []struct {
			RunID      string `json:"run_id"`
			RunNumber  int    `json:"run_number"`
			Project    string `json:"project"`
			Workflow   string `json:"workflow"`
			JobKey     string `json:"job_key"`
			JobName    string `json:"job_name"`
			StepNumber int    `json:"step_number"`
			StepName   string `json:"step_name"`
			Line       int    `json:"line"`
			Text       string `json:"text"`
		} `json:"hits"`
		StepsScanned int  `json:"steps_scanned"`
		Truncated    bool `json:"truncated"`
	}
	if err := c.api().get(ctx, "/logs/search", q, &out); err != nil {
		return err
	}
	if c.json {
		printJSON(out)
		return nil
	}
	for _, h := range out.Hits {
		fmt.Printf("%s #%d %s %s step %d:%d  %s\n",
			shortID(h.RunID), h.RunNumber, first(h.JobKey, h.JobName),
			h.StepName, h.StepNumber, h.Line, h.Text)
	}
	if len(out.Hits) == 0 {
		fmt.Println("no matches")
	}
	if out.Truncated {
		fmt.Printf("(truncated after %d step logs — narrow with --project or a run id)\n", out.StepsScanned)
	}
	return nil
}

// fileSafe maps a job/step name to a single safe path component.
func fileSafe(s string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9',
			r == '.', r == '-', r == '_':
			return r
		}
		return '_'
	}, s)
}

func short(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}

func shortID(id string) string { return short(id, 8) }

func first(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}
