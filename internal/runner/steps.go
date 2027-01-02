package runner

// Step execution: conditions, scripts, log streaming, file commands, outputs.

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"go.uber.org/zap"

	"github.com/dvorinka/kern/internal/expressions"
	"github.com/dvorinka/kern/internal/secrets"
)

// runStep executes one step and returns its conclusion
// (success | failure | skipped | cancelled).
func (e *executor) runStep(ctx context.Context, step StepSpec) (string, error) {
	e.ann.reset()
	e.currentStep.Store(int32(step.Number))
	e.flushServiceLogs()
	if ok, err := e.stepCondition(step); err != nil {
		e.recordStep(step, "skipped", "skipped", nil)
		e.log.Warn("step condition error", zap.Int("step", step.Number), zap.Error(err))
		e.logStep(step, "KERN: step skipped — if: "+step.If+" — "+err.Error())
		_ = e.c.finishStep(context.Background(), e.jobID, step.Number, "skipped", 0, nil, nil)
		return "skipped", nil
	} else if !ok {
		e.recordStep(step, "skipped", "skipped", nil)
		e.logStep(step, "KERN: step skipped — if: "+step.If+" evaluated to false")
		_ = e.c.finishStep(context.Background(), e.jobID, step.Number, "skipped", 0, nil, nil)
		return "skipped", nil
	}

	if msg := e.preFailed[step.Number]; msg != "" {
		// Action resolution or its pre hook already failed at job setup — the
		// step fails without running main, like a failed GitHub prepare.
		e.logStep(step, "KERN: "+msg)
		e.recordStep(step, "failure", "failure", nil)
		_ = e.c.finishStep(context.Background(), e.jobID, step.Number, "failure", 1, nil, nil)
		return "failure", nil
	}

	// Operator-approved remediation for a requeued job runs before the step.
	if fix := e.claim.Remediations[strconv.Itoa(step.Number)]; len(fix) > 0 {
		e.logStep(step, "KERN: applying approved remediation")
		e.applyFix(ctx, step, fix)
	}

	if err := e.c.startStep(ctx, e.jobID, step.Number); err != nil {
		return "", fmt.Errorf("start step %d: %w", step.Number, err)
	}

	// Reset per-step watchdog latches so a prior continue-on-error step
	// cannot misclassify a later failure.
	e.hangDetected.Store(false)
	e.diskQuotaExceeded.Store(false)

	outcome, code, stepErr := e.runStepUnit(ctx, step)

	var diag *diagnosis
	if outcome == "failure" && !e.cancelled.Load() {
		errText := ""
		if stepErr != nil {
			errText = stepErr.Error()
		}
		diag = diagnose(step, code, e.lastTail, errText, e.jobMemoryLimit(), e.claim.Run.TrustLevel, hostDaemonAlive)
		// Authoritative kernel/Docker OOM state outranks log heuristics: a
		// tool can catch SIGKILL, print a benign error, and exit non-zero
		// while cgroup memory.events records oom_kill > 0.
		if !e.host && e.authoritativeOOM(ctx) {
			diag = applyAuthoritativeOOM(diag, true, e.jobMemoryLimit())
		}
		// Watchdog kills outrank the log-based rules: a hung or quota-breaching
		// step's tail is whatever noise preceded the kill.
		switch {
		case e.diskQuotaExceeded.Load():
			diag = &diagnosis{Kind: "disk_quota",
				Summary:     "Job exceeded its work-root disk budget (KERN_JOB_DISK)",
				Suggestion:  "raise KERN_JOB_DISK on the job or runner, or reduce workspace growth",
				AgentPrompt: "A CI job was aborted for exceeding its disk budget. Trim workspace growth (build outputs, caches, downloaded artifacts) or raise the KERN_JOB_DISK budget."}
		case e.hangDetected.Load():
			diag = &diagnosis{Kind: "hang",
				Summary:     "Step produced no output past the silence watchdog and was killed",
				Suggestion:  "inspect the process dump above; split the step, add progress output, or raise KERN_STEP_SILENCE_TIMEOUT",
				AgentPrompt: "A CI step hung (no output) and was killed by the watchdog. Diagnose from the process dump in the log."}
		}
		if diag != nil {
			diag.Runner = e.cfg.Name
		}
		// self_heal=auto: apply the allow-listed fix and retry the step once.
		if diag != nil && diag.Fixable && diag.Remediation != nil && e.claim.SelfHeal == "auto" {
			e.logStep(step, "KERN: self-heal auto — applying fix: "+strings.Join(diag.Remediation.Fix, "; "))
			if e.applyFix(ctx, step, diag.Remediation.Fix) {
				retry, retryCode, retryErr := e.runStepUnit(ctx, step)
				diag.Remediation.Applied = true
				if retry == "success" && retryErr == nil {
					diag.Remediation.Result = "step passed after fix"
					outcome, code = "success", retryCode
				} else {
					diag.Remediation.Result = "step still failing after fix"
				}
			} else {
				diag.Remediation.Result = "fix commands failed"
			}
		}
	}

	conclusion := outcome
	if e.cancelled.Load() {
		conclusion = "cancelled"
	} else if conclusion == "failure" && step.ContinueOnError {
		conclusion = "success" // outcome stays "failure" for downstream expressions
	}

	var outputs map[string]string
	if data, readErr := os.ReadFile(filepath.Join(e.cmdDir(), "GITHUB_OUTPUT")); readErr == nil {
		outputs, _ = parseKeyValue(string(data))
	}
	if data, readErr := os.ReadFile(filepath.Join(e.cmdDir(), "STEP_SUMMARY")); readErr == nil && len(data) > 0 {
		if err := e.c.uploadSummary(context.Background(), e.jobID, step.Number, data); err != nil {
			e.log.Warn("summary upload failed", zap.Int("step", step.Number), zap.Error(err))
		}
	}
	e.recordStep(step, conclusion, outcome, outputs)
	_ = e.c.finishStep(context.Background(), e.jobID, step.Number, conclusion, code, diag, e.ann.list())
	return conclusion, nil
}

// applyFix runs an allow-listed remediation plan as root inside the job
// container. Commands never contain secrets — they are fixed templates.
func (e *executor) applyFix(ctx context.Context, step StepSpec, fix []string) bool {
	for _, cmdline := range fix {
		var cmd *exec.Cmd
		if e.host {
			cmd = exec.CommandContext(ctx, "sh", "-c", cmdline)
			cmd.Dir = e.wsPath()
			cmd.Env = hostShEnv()
		} else {
			cmd = exec.CommandContext(ctx, "docker", "exec", "--user", "0:0",
				e.container, "sh", "-c", cmdline)
		}
		out, err := cmd.CombinedOutput()
		if len(out) > 0 {
			e.logStep(step, "KERN: fix: "+tailStr(string(out), 500))
		}
		if err != nil {
			return false
		}
	}
	return true
}

func (e *executor) recordStep(step StepSpec, conclusion, outcome string, outputs map[string]string) {
	e.stepResults[step.contextID()] = &stepOutcome{Conclusion: conclusion, Outcome: outcome, Outputs: outputs}
}

func (e *executor) cmdDir() string { return filepath.Join(e.workRoot(), "cmd") }

// resetCmdFiles clears the file-command targets for a new step directly on
// the host, then re-creates them writable for the container uid. PATH_LINES
// is repopulated with the accumulated additions rather than emptied, since
// it is the only channel the wrapper script has for prepending them.
func (e *executor) resetCmdFiles() {
	for _, f := range []string{"GITHUB_ENV", "GITHUB_OUTPUT", "STEP_SUMMARY", "GITHUB_STATE"} {
		p := filepath.Join(e.cmdDir(), f)
		_ = os.Remove(p)
		_ = os.WriteFile(p, nil, 0o666)
		_ = os.Chmod(p, 0o666)
	}
	_ = os.WriteFile(filepath.Join(e.cmdDir(), "PATH_LINES"), []byte(e.enc.pathLines()), 0o666)
	_ = os.Chmod(filepath.Join(e.cmdDir(), "PATH_LINES"), 0o666)
}

// runStepUnit runs a whole step unit: the script body (empty for uses steps,
// which also clears the file-command targets) then the action dispatch.
func (e *executor) runStepUnit(ctx context.Context, step StepSpec) (string, int, error) {
	// Step env values may carry expressions; resolve once here so the env
	// file, shell steps and action dispatches all see the same values.
	// Already-resolved values contain no ${{ and pass through untouched, so
	// the self-heal retry path is idempotent.
	if len(step.Env) > 0 {
		e.stepEnvCtx = step.Env // literal values, for env: self-reference
		step.Env = e.interpolateEnv(step.Env)
		e.stepEnvCtx = step.Env // resolved values for the run body
	} else {
		e.stepEnvCtx = nil
	}
	outcome, code, stepErr := e.runStepBody(ctx, step)
	if stepErr != nil {
		e.logStep(step, "KERN: "+stepErr.Error())
		return outcome, code, stepErr
	}
	if outcome == "cancelled" || e.cancelled.Load() {
		return "cancelled", code, nil
	}
	if step.Uses != "" {
		// File-command targets are reset from Go; a uses step has no script
		// body, so skip the otherwise-empty docker exec wrapper entirely.
		e.resetCmdFiles()
		e.logStep(step, usesStepHeader(step))
		outcome, code = e.runUsesStep(ctx, step)
	}
	return outcome, code, nil
}

// runStepBody renders the script, launches docker exec and streams output.
func (e *executor) runStepBody(ctx context.Context, step StepSpec) (string, int, error) {
	script, shell, err := e.renderScript(step)
	if err != nil {
		return "failure", 1, err
	}

	stepCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	e.mu.Lock()
	e.killFn = cancel
	e.mu.Unlock()
	if e.cancelled.Load() {
		return "cancelled", 1, nil
	}
	if step.TimeoutSeconds > 0 {
		var stepCancel context.CancelFunc
		stepCtx, stepCancel = context.WithTimeout(stepCtx, time.Duration(step.TimeoutSeconds)*time.Second)
		defer stepCancel()
	}

	// Clear the file-command targets; the step appends fresh content.
	e.resetCmdFiles()

	if stepEnv := e.writeStepEnv(step); stepEnv == "" {
		return "failure", 1, fmt.Errorf("write step env file")
	}

	pump := newLogPump(e.c, e.jobID, step.Number, maskStream(e.logMask), &e.ann)
	watchCtx, watchCancel := context.WithCancel(stepCtx)
	watchDone := make(chan struct{})
	go func() {
		defer close(watchDone)
		e.watchSilence(watchCtx, step, pump)
	}()
	defer func() {
		watchCancel()
		<-watchDone
		pump.close()
	}()
	if hdr := runStepHeader(step); hdr != "" {
		pump.write([]byte(hdr))
	}

	var cmd *exec.Cmd
	if e.host {
		cmd = e.hostStepCmd(stepCtx, step, shell, script)
	} else {
		execArgs := []string{"exec",
			"--user", fmt.Sprintf("%d:%d", e.execUID(), e.execUID()),
			"-w", e.wsPath(),
			"--env-file", e.stepEnvPath(step),
		}
		extraKeys := make([]string, 0, len(e.stepEnvExtra))
		for k := range e.stepEnvExtra {
			extraKeys = append(extraKeys, k)
		}
		sort.Strings(extraKeys)
		for _, k := range extraKeys {
			execArgs = append(execArgs, "-e", k+"="+e.stepEnvExtra[k])
		}
		execArgs = append(execArgs, e.container)
		execArgs = append(execArgs, stepShellArgs(shell, script)...)
		cmd = exec.CommandContext(stepCtx, "docker", execArgs...)
	}
	stdout, perr := cmd.StdoutPipe()
	if perr != nil {
		return "failure", 1, fmt.Errorf("stdout pipe: %w", perr)
	}
	stderr, perr := cmd.StderrPipe()
	if perr != nil {
		return "failure", 1, fmt.Errorf("stderr pipe: %w", perr)
	}
	if startErr := cmd.Start(); startErr != nil {
		if stepCtx.Err() != nil {
			return "cancelled", 1, nil
		}
		return "failure", 1, fmt.Errorf("launch step: %w", startErr)
	}

	doneCh := make(chan struct{})
	go func() {
		var wg sync.WaitGroup
		wg.Add(1)
		go func() { defer wg.Done(); streamIntoCap(stdout, pump, &e.testOutBuf) }()
		wg.Add(1)
		go func() { defer wg.Done(); streamIntoCap(stderr, pump, &e.testOutBuf) }()
		wg.Wait()
		close(doneCh)
	}()
	<-doneCh

	waitErr := cmd.Wait() // streams already drained; exit code comes from ProcessState
	if !e.host && waitErr != nil && stepCtx.Err() != nil {
		// Killing the `docker exec` CLI client does not stop processes inside
		// the container; kill anything matching this step's unique script path
		// so timed-out steps do not keep running during post/always steps.
		kctx, kcancel := context.WithTimeout(context.Background(), 5*time.Second)
		_ = exec.CommandContext(kctx, "docker", "exec", e.container, "sh", "-c",
			`pkill -KILL -f "$1" 2>/dev/null || true`, "_", script).Run()
		kcancel()
	}
	if waitErr != nil {
		pump.flush()
	}
	if e.cancelled.Load() {
		return "cancelled", exitValue(cmd), nil
	}
	if ctx.Err() == context.Canceled {
		return "cancelled", exitValue(cmd), nil
	}
	if stepCtx.Err() == context.DeadlineExceeded {
		return "failure", exitValue(cmd), fmt.Errorf("step timed out after %d seconds", step.TimeoutSeconds)
	}

	e.harvestEnv()
	e.lastTail = pump.tailCopy()
	code := exitValue(cmd)
	if code == 0 {
		return "success", 0, nil
	}
	return "failure", code, nil
}

// hostStepCmd runs a rendered step script as a local process on the runner
// host. Environment layering mirrors docker exec: the env file carries job
// env/secrets/persisted state, jobEnv carries the GITHUB_* contract and wins
// on conflicts (docker -e beats --env-file), stepEnvExtra wins last.
func (e *executor) hostStepCmd(ctx context.Context, step StepSpec, shell, script string) *exec.Cmd {
	// Start from the runner's own environment so steps inherit locale,
	// USER, SSH_AUTH_SOCK, toolchain PATH additions and friends — host
	// execution is a bare process, not a container.
	env := map[string]string{}
	for _, kv := range os.Environ() {
		if k, v, ok := strings.Cut(kv, "="); ok {
			env[k] = v
		}
	}
	if data, err := os.ReadFile(e.stepEnvPath(step)); err == nil {
		if pairs, perr := parseKeyValue(string(data)); perr == nil {
			for k, v := range pairs {
				env[k] = v
			}
		}
	}
	for k, v := range e.jobEnv() {
		env[k] = v
	}
	for k, v := range e.stepEnvExtra {
		env[k] = v
	}
	keys := make([]string, 0, len(env))
	for k := range env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	cmdEnv := make([]string, 0, len(keys))
	for _, k := range keys {
		cmdEnv = append(cmdEnv, k+"="+env[k])
	}
	args := stepShellArgs(shell, script)
	cmd := exec.CommandContext(ctx, args[0], args[1:]...)
	cmd.Dir = e.wsPath()
	cmd.Env = cmdEnv
	configureHostProcessGroup(cmd)
	return cmd
}

// stepShellArgs builds the interpreter arguments for a rendered step script.
// Script suffixes carry the interpreter kind so renderScript keeps its
// path/shell return contract for POSIX shells.
func stepShellArgs(shell, script string) []string {
	switch strings.ToLower(filepath.Ext(script)) {
	case ".ps1":
		return []string{shell, "-NoLogo", "-NoProfile", "-NonInteractive", "-File", script}
	case ".py":
		return []string{shell, script}
	case ".cmd", ".bat":
		return []string{shell, "/D", "/E:ON", "/V:OFF", "/S", "/C", script}
	default:
		return []string{shell, script}
	}
}

// runUsesStep dispatches a `uses` step to its runtime: native actions,
// local/remote composites, or a loud failure. Composite sub-step summaries
// accumulate in sumBuf and land back on the step's summary file for upload.
func (e *executor) runUsesStep(ctx context.Context, step StepSpec) (string, int) {
	e.sumBuf.Reset()
	outcome, code := e.runAction(ctx, step, e.runnerContext(), 0)
	if e.sumBuf.Len() > 0 {
		p := filepath.Join(e.cmdDir(), "STEP_SUMMARY")
		_ = os.WriteFile(p, e.sumBuf.Bytes(), 0o644)
	}
	return outcome, code
}

// harvestEnv folds GITHUB_ENV / GITHUB_PATH content into the env builder so later
// steps see values exported by earlier ones.
func (e *executor) harvestEnv() {
	if data, err := os.ReadFile(filepath.Join(e.cmdDir(), "GITHUB_ENV")); err == nil {
		if env, parseErr := parseKeyValue(string(data)); parseErr == nil {
			for k, v := range env {
				e.enc.persistKV(k, v)
			}
		}
	}
	if data, err := os.ReadFile(filepath.Join(e.cmdDir(), "PATH_LINES")); err == nil {
		e.enc.persistPaths(parsePathLines(string(data)))
	}
}

func exitValue(cmd *exec.Cmd) int {
	if cmd.ProcessState == nil {
		return 1
	}
	return cmd.ProcessState.ExitCode()
}

// stepCondition evaluates the step `if:` against runner progress.
func (e *executor) stepCondition(step StepSpec) (bool, error) {
	return expressions.EvaluateCondition(step.If, e.runnerContext())
}

// renderScript writes the step script and returns the path inside the
// interpreter's filesystem (/kern/scripts is mounted read-only) plus the
// resolved interpreter. Names carry a sequence so composite sub-steps sharing
// a step number never clobber each other.
func (e *executor) renderScript(step StepSpec) (string, string, error) {
	e.scriptSeq++
	tag := fmt.Sprintf("step-%d-%d", step.Number, e.scriptSeq)
	dir := filepath.Join(e.workRoot(), "scripts")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", "", err
	}
	shell := e.shell
	if shell == "" {
		shell = "/bin/bash"
	}
	kind := "posix"
	switch strings.ToLower(step.Shell) {
	case "":
	case "bash":
		// Keep the job shell fallback (bash when present, sh otherwise).
	case "sh":
		shell = "/bin/sh"
	case "pwsh":
		resolved, err := e.findShellInterpreter("pwsh")
		if err != nil {
			return "", "", err
		}
		shell, kind = resolved, "pwsh"
	case "python", "python3":
		name := strings.ToLower(step.Shell)
		resolved, err := e.findShellInterpreter(name)
		if err != nil {
			return "", "", err
		}
		shell, kind = resolved, "python"
	case "cmd":
		if !e.host || runtime.GOOS != "windows" {
			return "", "", fmt.Errorf("shell: cmd is only supported on Windows host executors")
		}
		resolved, err := e.findShellInterpreter("cmd.exe")
		if err != nil {
			return "", "", err
		}
		shell, kind = resolved, "cmd"
	default:
		if strings.HasPrefix(step.Shell, "/") {
			shell = step.Shell // composite steps carry resolved interpreter paths
		} else {
			return "", "", fmt.Errorf("shell: %s is not supported by KERN", step.Shell)
		}
	}
	ctx := e.exprCtx
	if ctx == nil {
		ctx = e.runnerContext()
	}
	cmdEnv, scriptBase := e.cmdEnvPath(), e.scriptDirPath()
	if e.host && runtime.GOOS == "windows" {
		// Windows paths carry backslashes that POSIX shells collapse inside
		// the wrapper (export GITHUB_PATH=C:\kern\... arrives as C:kern...).
		// Forward slashes are valid for every consumer on Windows.
		cmdEnv = filepath.ToSlash(cmdEnv)
		scriptBase = filepath.ToSlash(scriptBase)
	}
	bodyText, err := expressions.Interpolate(step.Run, ctx)
	if err != nil {
		return "", "", fmt.Errorf("interpolate run script: %w", err)
	}
	if e.claim != nil && e.claim.Job.Env["KERN_AUTO_SPLIT"] == "1" {
		shard, _ := strconv.Atoi(e.claim.Job.Env["KERN_SHARD"])
		total, _ := strconv.Atoi(e.claim.Job.Env["KERN_SHARDS"])
		if shard >= 1 && total >= 2 {
			listPkgs := func() ([]string, error) {
				lctx, lcancel := context.WithTimeout(context.Background(), 20*time.Second)
				defer lcancel()
				ws := e.wsPath()
				if !e.host {
					ws = filepath.Join(e.workRoot(), "workspace")
				}
				cmd := exec.CommandContext(lctx, "go", "list", "./...")
				cmd.Dir = ws
				out, err := cmd.Output()
				if err != nil {
					return nil, err
				}
				var pkgs []string
				for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
					if p := strings.TrimSpace(line); p != "" {
						pkgs = append(pkgs, p)
					}
				}
				return pkgs, nil
			}
			if rewritten, note, changed := rewriteAutoSplitCommand(bodyText, shard, total, listPkgs, nil); changed {
				bodyText = rewritten
				e.logStep(step, note)
			}
		}
	}
	wd := ""
	if raw := strings.TrimSpace(step.WorkingDirectory); raw != "" {
		resolved, err := expressions.Interpolate(raw, ctx)
		if err != nil {
			return "", "", fmt.Errorf("interpolate working directory: %w", err)
		}
		wd = resolved
	}
	switch kind {
	case "pwsh":
		name := tag + ".ps1"
		script := renderPwshScript(cmdEnv, e.wsPath(), wd, bodyText)
		if err := os.WriteFile(filepath.Join(dir, name), []byte(script), 0o644); err != nil {
			return "", "", err
		}
		return filepath.Join(scriptBase, name), shell, nil
	case "python":
		name := tag + ".py"
		script := renderPythonScript(cmdEnv, e.wsPath(), wd, bodyText)
		if err := os.WriteFile(filepath.Join(dir, name), []byte(script), 0o644); err != nil {
			return "", "", err
		}
		return filepath.Join(scriptBase, name), shell, nil
	case "cmd":
		name := tag + ".cmd"
		script := renderCmdScript(cmdEnv, e.wsPath(), wd, bodyText)
		if err := os.WriteFile(filepath.Join(dir, name), []byte(script), 0o644); err != nil {
			return "", "", err
		}
		return filepath.Join(scriptBase, name), shell, nil
	}
	name := tag + ".sh"
	body := tag + ".body.sh"
	pipefail := "set -eo pipefail\n"
	if filepath.Base(shell) != "bash" {
		pipefail = "set -e\n" // pipefail is a bashism
	}
	wrapper := "#!" + shell + "\n" +
		pipefail +
		"if [ -f " + shellQuote(cmdEnv+"/PATH_LINES") + " ]; then\n" +
		"  while IFS= read -r p; do export PATH=\"$p:$PATH\"; done < " + shellQuote(cmdEnv+"/PATH_LINES") + "\n" +
		"fi\n" +
		"export GITHUB_ENV=" + shellQuote(cmdEnv+"/GITHUB_ENV") + "\n" +
		"export GITHUB_PATH=" + shellQuote(cmdEnv+"/PATH_LINES") + "\n" +
		"export GITHUB_OUTPUT=" + shellQuote(cmdEnv+"/GITHUB_OUTPUT") + "\n" +
		"export GITHUB_STEP_SUMMARY=" + shellQuote(cmdEnv+"/STEP_SUMMARY") + "\n" +
		"export GITHUB_STATE=" + shellQuote(cmdEnv+"/GITHUB_STATE") + "\n" +
		"cd " + shellQuote(e.wsPath()) + "\n"
	if wd != "" {
		wrapper += "cd " + shellQuote(wd) + "\n"
	}
	// The body is a new shell, so the wrapper's pipefail does not cover it.
	// Without it, `gofmt | test` stays green when gofmt is missing.
	bodyFlags := " -e "
	if filepath.Base(shell) == "bash" {
		bodyFlags = " -eo pipefail "
	}
	wrapper += shell + bodyFlags + shellQuote(filepath.Join(scriptBase, body)) + "\n"
	if err := os.WriteFile(filepath.Join(dir, name), []byte(wrapper), 0o755); err != nil {
		return "", "", err
	}
	if err := os.WriteFile(filepath.Join(dir, body), []byte(bodyText), 0o644); err != nil {
		return "", "", err
	}
	return filepath.Join(scriptBase, name), shell, nil
}

// findShellInterpreter resolves a named shell in the job container or on the
// host executor, returning a clear diagnostic when it is absent.
func (e *executor) findShellInterpreter(name string) (string, error) {
	if e.host {
		p, err := exec.LookPath(name)
		if err != nil {
			return "", fmt.Errorf("shell: %s requested but %s was not found on PATH on the runner host", name, name)
		}
		return p, nil
	}
	out, err := exec.Command("docker", "exec", e.container, "sh", "-c",
		"command -v "+name+" 2>/dev/null").Output()
	if p := strings.TrimSpace(string(out)); err == nil && p != "" {
		return p, nil
	}
	return "", fmt.Errorf("shell: %s requested but %s was not found on PATH in the job container", name, name)
}

func pwshQuote(v string) string {
	return "'" + strings.ReplaceAll(v, "'", "''") + "'"
}

func renderPwshScript(cmdEnv, ws, wd, body string) string {
	var b strings.Builder
	b.WriteString("$ErrorActionPreference = 'Stop'\n")
	b.WriteString("$env:GITHUB_ENV = " + pwshQuote(cmdEnv+"/GITHUB_ENV") + "\n")
	b.WriteString("$env:GITHUB_PATH = " + pwshQuote(cmdEnv+"/PATH_LINES") + "\n")
	b.WriteString("$env:GITHUB_OUTPUT = " + pwshQuote(cmdEnv+"/GITHUB_OUTPUT") + "\n")
	b.WriteString("$env:GITHUB_STEP_SUMMARY = " + pwshQuote(cmdEnv+"/STEP_SUMMARY") + "\n")
	b.WriteString("$env:GITHUB_STATE = " + pwshQuote(cmdEnv+"/GITHUB_STATE") + "\n")
	pathLines := pwshQuote(cmdEnv + "/PATH_LINES")
	b.WriteString("if (Test-Path -LiteralPath " + pathLines + ") {\n")
	b.WriteString("  Get-Content -LiteralPath " + pathLines + " | ForEach-Object {\n")
	b.WriteString("    if ($_ -ne '') { $env:PATH = $_ + [IO.Path]::PathSeparator + $env:PATH }\n")
	b.WriteString("  }\n}\n")
	b.WriteString("Set-Location -LiteralPath " + pwshQuote(ws) + "\n")
	if wd != "" {
		b.WriteString("Set-Location -LiteralPath " + pwshQuote(wd) + "\n")
	}
	b.WriteString(body)
	if !strings.HasSuffix(body, "\n") {
		b.WriteString("\n")
	}
	b.WriteString("if (Test-Path -LiteralPath variable:\\LASTEXITCODE) { exit $LASTEXITCODE }\n")
	return b.String()
}

func renderPythonScript(cmdEnv, ws, wd, body string) string {
	pyQuote := func(v string) string { return strconv.Quote(v) }
	var b strings.Builder
	b.WriteString("import os\n")
	b.WriteString("os.environ[\"GITHUB_ENV\"] = " + pyQuote(cmdEnv+"/GITHUB_ENV") + "\n")
	b.WriteString("os.environ[\"GITHUB_PATH\"] = " + pyQuote(cmdEnv+"/PATH_LINES") + "\n")
	b.WriteString("os.environ[\"GITHUB_OUTPUT\"] = " + pyQuote(cmdEnv+"/GITHUB_OUTPUT") + "\n")
	b.WriteString("os.environ[\"GITHUB_STEP_SUMMARY\"] = " + pyQuote(cmdEnv+"/STEP_SUMMARY") + "\n")
	b.WriteString("os.environ[\"GITHUB_STATE\"] = " + pyQuote(cmdEnv+"/GITHUB_STATE") + "\n")
	b.WriteString("_kern_path_lines = " + pyQuote(cmdEnv+"/PATH_LINES") + "\n")
	b.WriteString("if os.path.exists(_kern_path_lines):\n")
	b.WriteString("    with open(_kern_path_lines, encoding=\"utf-8\") as _kern_f:\n")
	b.WriteString("        _kern_lines = [line.strip() for line in _kern_f if line.strip()]\n")
	b.WriteString("    if _kern_lines:\n")
	b.WriteString("        os.environ[\"PATH\"] = os.pathsep.join(reversed(_kern_lines)) + os.pathsep + os.environ.get(\"PATH\", \"\")\n")
	b.WriteString("os.chdir(" + pyQuote(ws) + ")\n")
	if wd != "" {
		b.WriteString("os.chdir(" + pyQuote(wd) + ")\n")
	}
	b.WriteString(body)
	if !strings.HasSuffix(body, "\n") {
		b.WriteString("\n")
	}
	return b.String()
}

func renderCmdScript(cmdEnv, ws, wd, body string) string {
	batch := func(v string) string { return strings.ReplaceAll(v, "%", "%%") }
	setEnv := func(key, path string) string {
		return `set "` + key + `=` + batch(path) + `"`
	}
	lines := []string{
		"@echo off",
		setEnv("GITHUB_ENV", cmdEnv+"/GITHUB_ENV"),
		setEnv("GITHUB_PATH", cmdEnv+"/PATH_LINES"),
		setEnv("GITHUB_OUTPUT", cmdEnv+"/GITHUB_OUTPUT"),
		setEnv("GITHUB_STEP_SUMMARY", cmdEnv+"/STEP_SUMMARY"),
		setEnv("GITHUB_STATE", cmdEnv+"/GITHUB_STATE"),
	}
	pathLines := batch(cmdEnv + "/PATH_LINES")
	lines = append(lines,
		`if exist "`+pathLines+`" (`,
		`  for /f "usebackq delims=" %%p in ("`+pathLines+`") do set "PATH=%%p;%PATH%"`,
		`)`,
		`cd /d "`+batch(ws)+`"`,
	)
	if wd != "" {
		lines = append(lines, `cd /d "`+batch(wd)+`"`)
	}
	body = strings.ReplaceAll(body, "\r\n", "\n")
	body = strings.ReplaceAll(body, "\n", "\r\n")
	out := strings.Join(lines, "\r\n") + "\r\n" + body
	if !strings.HasSuffix(out, "\r\n") {
		out += "\r\n"
	}
	out += "exit /b %ERRORLEVEL%\r\n"
	return out
}

// writeStepEnv builds the per-step --env-file with job env, secrets, step env and
// persisted state. It returns the host path used by docker exec.
func (e *executor) writeStepEnv(step StepSpec) string {
	// Job env reaches the process env through the env file; hand the builder
	// the expression-resolved values, not the raw ${{ }} templates.
	e.enc.jobEnv = e.resolvedJobEnv(e.baseContext())
	path := e.stepEnvPath(step)
	content, extra := e.enc.render(step)
	if e.warmWorkRoot != "" {
		// Warm-pool containers are created before the job exists, so the
		// runner contract that fresh containers get via `docker run -e`
		// must enter through the env file. Later layers still win.
		prefix, warmExtra := warmContractEnv(e.jobEnv())
		content = prefix + content
		for k, v := range warmExtra {
			extra[k] = v
		}
	}
	e.stepEnvExtra = extra
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		return ""
	}
	return path
}

// warmContractEnv renders the runner-owned job environment as env-file lines
// for warm-pool steps, plus any multiline values that must ride `-e` instead.
func warmContractEnv(env map[string]string) (string, map[string]string) {
	keys := make([]string, 0, len(env))
	for k := range env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	extra := map[string]string{}
	for _, k := range keys {
		if k == "" || strings.ContainsAny(k, " =\n") {
			continue
		}
		v := strings.TrimRight(env[k], "\n")
		if strings.Contains(v, "\n") {
			extra[k] = v
			continue
		}
		fmt.Fprintf(&b, "%s=%s\n", k, v)
	}
	return b.String(), extra
}

func (e *executor) stepEnvPath(step StepSpec) string {
	return filepath.Join(e.workRoot(), "scripts", fmt.Sprintf("step-%d.env", step.Number))
}

// evaluateOutputs resolves the job outputs spec using the expression context.
func (e *executor) evaluateOutputs(string) map[string]string {
	if len(e.claim.Job.OutputsSpec) == 0 {
		return nil
	}
	out := map[string]string{}
	for k, tmpl := range e.claim.Job.OutputsSpec {
		v, err := expressions.Interpolate(tmpl, e.runnerContext())
		if err != nil {
			e.log.Warn("job output expression failed", zap.String("output", k), zap.Error(err))
			continue
		}
		out[k] = v
	}
	return out
}

// runnerContext builds the expression context available to step conditions and outputs.
// needs.* is not resolvable on the runner; the control plane evaluates job conditions.
func (e *executor) runnerContext() map[string]any {
	ctx := e.baseContext()
	// Job env values may carry expressions (env: FOO: ${{ secrets.X }});
	// resolve them once against the non-env contexts and expose the result
	// both as process env (envBuilder) and as the env expression context.
	env := map[string]any{}
	for k, v := range e.resolvedJobEnv(ctx) {
		env[k] = v
	}
	// $GITHUB_ENV writes join the env context for later steps — on GitHub a
	// var exported in step N resolves in step N+1's ${{ env.X }}.
	for k, v := range e.enc.persisted() {
		env[k] = v
	}
	// The step's own env: belongs to the env context on GitHub; populated
	// by runStepUnit for the step in flight.
	for k, v := range e.stepEnvCtx {
		env[k] = v
	}
	ctx["env"] = env
	return ctx
}

// baseContext is runnerContext minus the env key: the context job-level env
// values are allowed to see (no env self-reference, no step outputs yet).
func (e *executor) baseContext() map[string]any {
	steps := map[string]any{}
	for id, r := range e.stepResults {
		outs := map[string]any{}
		for k, v := range r.Outputs {
			outs[k] = v
		}
		steps[id] = map[string]any{
			"outcome": r.Outcome, "conclusion": r.Conclusion, "outputs": outs,
		}
	}
	matrix := map[string]any{}
	for k, v := range e.claim.Job.Matrix {
		matrix[k] = v
	}
	github := map[string]any{
		"event_name": e.claim.Run.Event, "ref": e.claim.Run.Ref, "sha": e.claim.Run.SHA,
		"actor": e.claim.Run.Actor, "run_id": e.claim.Run.ID,
		"run_number": float64(e.claim.Run.Number), "workspace": e.wsPath(),
		"repository": e.claim.Run.RepoFullName, "job": e.claim.Job.Key,
		"workflow": e.claim.Run.Workflow, "head_ref": e.claim.Run.HeadRef,
		"head_sha": e.claim.Run.HeadSHA, "event": e.eventPayload,
		// github.token mirrors GITHUB_TOKEN on github.com; actions like
		// dorny/paths-filter default their token input to it.
		"token":    e.claim.Run.GitHubToken,
		"ref_name": refName(e.claim.Run.Ref), "ref_type": refType(e.claim.Run.Ref),
	}
	needs := e.claim.Job.Needs
	if needs == nil {
		needs = map[string]any{}
	}
	inputs := map[string]any{}
	for k, v := range e.claim.Job.Inputs {
		inputs[k] = v
	}
	secretCtx := map[string]any{}
	for k, v := range e.secrets {
		secretCtx[k] = v
	}
	varCtx := map[string]any{}
	for k, v := range e.vars {
		varCtx[k] = v
	}
	ctx := map[string]any{
		"github": github, "matrix": matrix, "steps": steps, "needs": needs,
		"inputs": inputs, "secrets": secretCtx, "vars": varCtx,
		"runner": e.runnerCtxMap(), "job": map[string]any{},
		"__job_status": e.jobStatusSoFar(),
		"__workspace":  filepath.Join(e.workRoot(), "workspace"),
	}
	return ctx
}

// interpolateEnv resolves ${{ }} expressions in a step env map. Values that
// fail to interpolate keep their literal text — a bad expression should not
// silently drop the variable.
func (e *executor) interpolateEnv(env map[string]string) map[string]string {
	ctx := e.runnerContext()
	out := make(map[string]string, len(env))
	for k, v := range env {
		if strings.Contains(v, "${{") {
			if r, err := expressions.Interpolate(v, ctx); err == nil {
				v = r
			}
		}
		out[k] = v
	}
	return out
}

// resolvedJobEnv interpolates claim.Job.Env values once per job. Job-level
// env is defined before any step runs, so the context deliberately excludes
// env/steps — matching GitHub, where job env cannot see step outputs.
func (e *executor) resolvedJobEnv(ctx map[string]any) map[string]string {
	if e.jobEnvResolved != nil {
		return e.jobEnvResolved
	}
	out := map[string]string{}
	for k, v := range e.claim.Job.Env {
		if strings.Contains(v, "${{") {
			if r, err := expressions.Interpolate(v, ctx); err == nil {
				v = r
			}
		}
		out[k] = v
	}
	e.jobEnvResolved = out
	return out
}

// runnerContext fills GitHub's `runner` context with the values job
// containers actually see. Steps like dtolnay/rust-toolchain branch on
// runner.os inside bash; an empty map interpolates to nothing and breaks
// the script's syntax.
// runnerCtxMap is runnerContext plus mode-aware filesystem paths: on the
// host executor steps see host paths, inside containers the /kern mounts.
func (e *executor) runnerCtxMap() map[string]any {
	rc := runnerContext(e.cfg.Name)
	if e.host {
		rc["tool_cache"] = e.cachePath() + "/_toolcache"
		rc["temp"] = e.tmpPath()
		rc["workspace"] = e.wsPath()
	}
	return rc
}

// refName mirrors github.ref_name — the short branch or tag that triggered
// the run. refs/pull/N/head maps to N/head; GitHub uses N/merge but KERN
// checks out the head.
func refName(ref string) string {
	for _, p := range []string{"refs/heads/", "refs/tags/", "refs/pull/"} {
		if strings.HasPrefix(ref, p) {
			return strings.TrimPrefix(ref, p)
		}
	}
	return ref
}

// refType mirrors github.ref_type.
func refType(ref string) string {
	if strings.HasPrefix(ref, "refs/tags/") {
		return "tag"
	}
	return "branch"
}

func runnerContext(name string) map[string]any {
	if name == "" {
		name, _ = os.Hostname()
	}
	return map[string]any{
		"os":          runnerGOOS(),
		"arch":        runnerArch(),
		"name":        name,
		"environment": "self-hosted",
		"tool_cache":  containerCacheDir + "/_toolcache",
		"temp":        containerTmpDir,
		"workspace":   containerWorkspace,
		"debug":       "false",
	}
}

func runnerGOOS() string {
	switch runtime.GOOS {
	case "linux":
		return "Linux"
	case "windows":
		return "Windows"
	case "darwin":
		return "macOS"
	}
	return runtime.GOOS
}

func runnerArch() string {
	switch runtime.GOARCH {
	case "amd64":
		return "X64"
	case "arm64":
		return "ARM64"
	case "386":
		return "X86"
	case "arm":
		return "ARM"
	}
	return runtime.GOARCH
}

// jobStatusSoFar reflects the first failure/cancel so failure() and cancelled()
// behave like GitHub for subsequent step `if:` expressions.
func (e *executor) jobStatusSoFar() string {
	status := ""
	for _, r := range e.stepResults {
		switch r.Conclusion {
		case "failure", "cancelled":
			return r.Conclusion
		}
	}
	return status
}

// logPump streams captured output to the control plane in batches. A flush
// goes out on whichever comes first — 256 KiB buffered or the flush interval
// elapsing — so a quiet step costs one POST and a loud one stays live without
// hammering appendLog. Masking happens server-side (secrets.Masker).
//
// stdout and stderr stream on separate goroutines; mu guards buf and tail.
type logPump struct {
	c     *client
	jobID string
	step  int
	// mask covers credentials the server-side masker cannot know (the
	// per-run clone, GITHUB_TOKEN and cache tokens). Nil means passthrough.
	// It is a Stream so a secret split across flushes stays masked (#368).
	mask *secrets.Stream
	// anns collects ::error::/::warning:: workflow commands seen on this
	// step's streams; nil disables parsing.
	anns *annotationSink

	mu      sync.Mutex
	flushMu sync.Mutex
	buf     []byte
	tail    []byte // last bytes seen, for failure diagnosis
	stop    chan struct{}
	closed  sync.WaitGroup
	// lastWrite is the unix-nano timestamp of the most recent chunk; the
	// silence watchdog reads it to tell a live-but-quiet step from a hang.
	lastWrite atomic.Int64
}

const (
	logFlushBytes     = 256 << 10
	logMaxChunkBytes  = 512 << 10
	logMaxRetainBytes = 2 << 20
	logFlushInterval  = time.Second
)

// maskStream wraps the executor's shared masker in a per-pump stream.
func maskStream(m *secrets.Masker) *secrets.Stream {
	if m == nil {
		return nil
	}
	return m.NewStream()
}

func newLogPump(c *client, jobID string, step int, mask *secrets.Stream, anns *annotationSink) *logPump {
	p := &logPump{c: c, jobID: jobID, step: step, mask: mask, anns: anns, stop: make(chan struct{})}
	p.closed.Add(1)
	go func() {
		defer p.closed.Done()
		t := time.NewTicker(logFlushInterval)
		defer t.Stop()
		for {
			select {
			case <-p.stop:
				return
			case <-t.C:
				p.flush()
			}
		}
	}()
	return p
}

// write buffers a chunk (a full line); stored secrets are masked server-side,
// per-run tokens are masked here before they can reach the wire.
func (p *logPump) write(line []byte) {
	p.lastWrite.Store(time.Now().UnixNano())
	p.append(line)
}

// writeQuiet buffers runner-generated lines without touching lastWrite —
// the silence watchdog's own messages must not reset the hang timer they
// measure, or the kill point slides out by a whole interval per dump.
func (p *logPump) writeQuiet(line []byte) {
	p.append(line)
}

func (p *logPump) append(line []byte) {
	if p.mask != nil {
		// ::add-mask:: registers a job-emitted value before this line is
		// masked, so the command's own payload and later echoes are hidden
		// (GitHub workflow-command parity, #368).
		if v, ok := addMaskValue(line); ok {
			p.mask.Add(v)
		}
		line = p.mask.Write(line)
	}
	p.push(line)
}

// addMaskValue extracts the payload of a ::add-mask:: workflow command.
func addMaskValue(line []byte) (string, bool) {
	s := strings.TrimSuffix(string(line), "\n")
	s = strings.TrimSuffix(s, "\r")
	if !strings.HasPrefix(s, "::add-mask::") {
		return "", false
	}
	v := strings.TrimPrefix(s, "::add-mask::")
	return v, v != ""
}

func (p *logPump) push(line []byte) {
	if p.anns != nil {
		if a := parseAnnotation(line); a != nil {
			p.anns.add(*a)
		}
	}
	p.mu.Lock()
	p.buf = append(p.buf, line...)
	p.tail = append(p.tail, line...)
	// 64 KiB tail: 8 KiB truncated away multi-line tracebacks and the
	// error-line context diagnosis needs (#373).
	if len(p.tail) > 64<<10 {
		p.tail = p.tail[len(p.tail)-64<<10:]
	}
	full := len(p.buf) >= logFlushBytes
	p.mu.Unlock()
	if full {
		p.flush() // applies backpressure on very loud steps
	}
}

func (p *logPump) flush() {
	p.flushMu.Lock()
	defer p.flushMu.Unlock()
	for {
		p.mu.Lock()
		if len(p.buf) == 0 {
			p.mu.Unlock()
			return
		}
		n := min(len(p.buf), logMaxChunkBytes)
		chunk := make([]byte, n)
		copy(chunk, p.buf[:n])
		p.buf = p.buf[n:]
		p.mu.Unlock()

		var err error
		for attempt := 0; attempt < 3; attempt++ {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			err = p.c.appendLog(ctx, p.jobID, p.step, chunk)
			cancel()
			if err == nil {
				break
			}
			time.Sleep(time.Duration(attempt+1) * 200 * time.Millisecond)
		}
		if err != nil {
			// Re-prepend failed chunk up to cap so the next flush retries
			// in order without growing memory unboundedly.
			p.mu.Lock()
			if len(chunk)+len(p.buf) <= logMaxRetainBytes {
				p.buf = append(chunk, p.buf...)
			}
			p.mu.Unlock()
			return
		}
	}
}

// tailCopy returns the trailing log bytes collected so far.
func (p *logPump) tailCopy() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return string(p.tail)
}

func (p *logPump) close() {
	close(p.stop)
	p.closed.Wait()
	// Release any secret-prefix tail the stream held back, then flush.
	if p.mask != nil {
		if tail := p.mask.Flush(); len(tail) > 0 {
			p.push(tail)
		}
	}
	p.flush()
}

// streamInto copies a reader into the pump using bounded 64 KiB slices so a
// single giant line without '\n' cannot allocate unbounded memory.
func streamInto(r io.Reader, p *logPump) {
	streamIntoCap(r, p, nil)
}

func streamIntoCap(r io.Reader, p *logPump, capBuf *cappedBuffer) {
	br := bufio.NewReaderSize(r, 64<<10)
	for {
		chunk, err := br.ReadSlice('\n')
		if len(chunk) > 0 {
			cp := make([]byte, len(chunk))
			copy(cp, chunk)
			p.write(cp)
			if capBuf != nil {
				_, _ = capBuf.Write(cp)
			}
		}
		if err == bufio.ErrBufferFull {
			continue
		}
		if err != nil {
			if err != io.EOF && len(chunk) > 0 {
				p.write([]byte("\n")) // terminate a partial trailing line
			}
			return
		}
	}
}

// envBuilder assembles the per-step env file content.
type envBuilder struct {
	mu     sync.Mutex
	jobEnv map[string]string
	// secrets never enter the log stream; they are env-file only.
	secrets map[string]string
	persist map[string]string
	paths   []string
	pathSet map[string]bool
}

func newEnvBuilder(claim *Claim, secrets map[string]string) *envBuilder {
	b := &envBuilder{jobEnv: map[string]string{}, secrets: secrets, persist: map[string]string{}}
	for k, v := range claim.Job.Env {
		b.jobEnv[k] = v
	}
	return b
}

func (b *envBuilder) persistKV(k, v string) {
	b.mu.Lock()
	b.persist[k] = v
	b.mu.Unlock()
}

// persisted returns a copy of env values harvested from GITHUB_ENV writes.
func (b *envBuilder) persisted() map[string]string {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := make(map[string]string, len(b.persist))
	for k, v := range b.persist {
		out[k] = v
	}
	return out
}

func (b *envBuilder) persistPaths(paths []string) {
	b.mu.Lock()
	if b.pathSet == nil {
		b.pathSet = map[string]bool{}
		for _, p := range b.paths {
			b.pathSet[p] = true
		}
	}
	for _, p := range paths {
		if strings.TrimSpace(p) != "" && !b.pathSet[p] {
			b.pathSet[p] = true
			b.paths = append(b.paths, p)
		}
	}
	b.mu.Unlock()
}

// pathLines renders the accumulated PATH additions oldest-first; the step
// wrapper prepends each line, so the newest entry ends up first. A trailing
// newline is required: actions append to this file, and a missing newline
// glues the next directory onto the previous one.
func (b *envBuilder) pathLines() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.paths) == 0 {
		return ""
	}
	return strings.Join(b.paths, "\n") + "\n"
}

// render returns the env-file content for a step plus the vars that must ride
// `-e` args instead: docker's --env-file parser treats every line as
// KEY=value, so multi-line values (pretty-printed service-account JSON, PEM
// keys, heredoc exports) would corrupt the file. Values with spaces but no
// newline are safe — docker keeps everything after the first `=` verbatim.
// Extra vars are visible in the container's inspect output, matching GitHub's
// own visibility for env.
func (b *envBuilder) render(step StepSpec) (string, map[string]string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	var out strings.Builder
	extra := map[string]string{}
	writeKV := func(k, v string) {
		if k == "" || strings.ContainsAny(k, " =\n") || isReservedCapabilityKey(k) {
			return
		}
		v = strings.TrimRight(v, "\n")
		if strings.Contains(v, "\n") {
			extra[k] = v
			return
		}
		// A later layer resolved this key to a file-safe value: drop any
		// earlier extra entry or the stale `-e` arg would override it.
		delete(extra, k)
		fmt.Fprintf(&out, "%s=%s\n", k, v)
	}
	for k, v := range b.jobEnv {
		writeKV(k, v)
	}
	for k, v := range b.persist {
		writeKV(k, v)
	}
	for k, v := range b.secrets {
		writeKV(k, v)
	}
	for k, v := range step.Env {
		writeKV(k, v)
	}
	return out.String(), extra
}

// parseKeyValue reads GitHub file-command content: `KEY=value` lines plus
// heredoc blocks (`KEY<<DELIM` … `DELIM`). @actions/core ≥1.11 emits the
// heredoc form for every export, so both shapes must parse or env written by
// modern node actions (ANDROID_HOME, JAVA_HOME, step outputs, STATE_*) drops
// silently. Heredoc values keep inner newlines verbatim.
func parseKeyValue(s string) (map[string]string, error) {
	out := map[string]string{}
	lines := strings.Split(s, "\n")
	for i := 0; i < len(lines); i++ {
		line := strings.TrimSpace(lines[i])
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if key, delim, ok := cutHeredoc(line); ok {
			var val strings.Builder
			for i++; i < len(lines); i++ {
				if strings.TrimRight(lines[i], "\r") == delim {
					break
				}
				val.WriteString(lines[i])
				val.WriteByte('\n')
			}
			out[key] = strings.TrimSuffix(val.String(), "\n")
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		out[strings.TrimSpace(k)] = v
	}
	return out, nil
}

// cutHeredoc recognises a `KEY<<DELIM` file-command opener. The key must not
// contain `=` or whitespace so `A=B<<C` still parses as a plain assignment.
func cutHeredoc(line string) (key, delim string, ok bool) {
	k, d, found := strings.Cut(line, "<<")
	if !found {
		return "", "", false
	}
	k, d = strings.TrimSpace(k), strings.TrimSpace(d)
	if k == "" || d == "" || strings.ContainsAny(k, "= \t") {
		return "", "", false
	}
	return k, d, true
}

// parsePathLines extracts directories from GITHUB_PATH content: bare lines
// (`echo "dir" >> $GITHUB_PATH`, and KERN's own persisted entries) plus
// heredoc blocks emitted by @actions/core addPath.
func parsePathLines(s string) []string {
	var out []string
	lines := strings.Split(s, "\n")
	for i := 0; i < len(lines); i++ {
		line := strings.TrimSpace(lines[i])
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if _, delim, ok := cutHeredoc(line); ok {
			for i++; i < len(lines); i++ {
				if strings.TrimRight(lines[i], "\r") == delim {
					break
				}
				if v := strings.TrimSpace(lines[i]); v != "" {
					out = append(out, v)
				}
			}
			continue
		}
		out = append(out, line)
	}
	return out
}

// shellQuote applies minimal POSIX shell quoting to a parameter.
func shellQuote(v string) string {
	return "'" + strings.ReplaceAll(v, "'", `'"'"'`) + "'"
}

// runStepHeader renders the GitHub-style group block shown above a `run:`
// step's output. Without it a silent successful step (go build, mkdir)
// produces zero log bytes and the UI shows "No log output yet" — which reads
// as broken rather than as a quiet success. step.Run is the raw YAML script;
// expressions stay literal, matching what GitHub echoes, and secret values
// are masked server-side at ingestion.
func runStepHeader(step StepSpec) string {
	script := strings.TrimSpace(step.Run)
	if script == "" {
		return ""
	}
	return fmt.Sprintf("##[group]Run %s\n%s\n##[endgroup]\n", firstLine(script), script)
}

func firstLine(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return s[:i]
	}
	return s
}

// usesStepHeader renders the same group block for native `uses:` steps so
// checkout/cache/artifact steps show what ran, matching `run:` steps.
func usesStepHeader(step StepSpec) string {
	var b strings.Builder
	fmt.Fprintf(&b, "##[group]Run %s\n", step.Uses)
	if len(step.With) > 0 {
		b.WriteString("with:\n")
		keys := make([]string, 0, len(step.With))
		for k := range step.With {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			fmt.Fprintf(&b, "  %s: %v\n", k, step.With[k])
		}
	}
	b.WriteString("##[endgroup]\n")
	return b.String()
}
