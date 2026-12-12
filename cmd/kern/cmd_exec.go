package main

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/dvorinka/kern/internal/offload"
)

// cmdExec ships the working tree to the fleet, runs a workflow on it and
// streams the result back so it looks local: bundle → upload → trigger →
// live logs → optional artifact pull. Exit code follows the run conclusion.
func (c *cli) cmdExec(ctx context.Context, args []string) error {
	if err := c.requireAuth(); err != nil {
		return err
	}
	flagArgs, commandArgs := splitDoubleDash(args)
	excludes, rest, err := parseCLIExcludes(flagArgs)
	if err != nil {
		return err
	}
	artifactPatterns, rest, err := parseRepeatedFlag(rest, "artifact")
	if err != nil {
		return err
	}
	inputValues, rest, err := parseRepeatedFlag(rest, "input")
	if err != nil {
		return err
	}
	opts, pos := parseFlagsEx(rest, []string{"detach", "wait"},
		"workflow", "workflow-file", "dir", "pull", "event", "ref", "sha",
		"run", "runs-on", "inputs", "serve", "port", "expose", "ttl")
	wf := opts["workflow"]
	if wf == "" && len(pos) > 0 {
		wf = pos[0]
	}
	if len(pos) > 1 {
		return fmt.Errorf("too many positional arguments; use --run CMD or -- before an ad-hoc command")
	}
	runCmd := strings.TrimSpace(opts["run"])
	if len(commandArgs) > 0 {
		if runCmd != "" {
			return fmt.Errorf("use either --run or a command after --, not both")
		}
		runCmd = shellJoin(commandArgs)
	}
	if runCmd != "" && (wf != "" || opts["workflow-file"] != "") {
		return fmt.Errorf("--run cannot be combined with a registered workflow or --workflow-file")
	}
	serveDir, err := cleanServeDir(opts["serve"])
	if err != nil {
		return err
	}
	servePort := offload.DefaultServePort()
	if opts["port"] != "" {
		servePort, err = parseTCPPort(opts["port"], "--port")
		if err != nil {
			return err
		}
		if serveDir == "" {
			return fmt.Errorf("--port only makes sense with --serve")
		}
	}
	exposePort := 0
	if opts["expose"] != "" {
		exposePort, err = parseTCPPort(opts["expose"], "--expose")
		if err != nil {
			return err
		}
	}
	if serveDir != "" {
		if runCmd == "" {
			return fmt.Errorf("--serve requires --run or a command after --")
		}
		if exposePort == 0 {
			exposePort = servePort
		}
	}
	if opts["runs-on"] != "" && runCmd == "" {
		return fmt.Errorf("--runs-on only applies to --run; registered workflows carry their own labels")
	}
	inputs, err := parseExecInputs(inputValues, opts["inputs"])
	if err != nil {
		return err
	}
	previewTTL := time.Duration(0)
	if exposePort != 0 {
		previewTTL, err = parsePreviewTTL(opts["ttl"])
		if err != nil {
			return err
		}
	} else if opts["ttl"] != "" {
		return fmt.Errorf("--ttl only applies to --serve/--expose")
	}
	if exposePort != 0 && runCmd == "" {
		return fmt.Errorf("--expose currently requires --run or a command after -- so the target job is unambiguous")
	}
	if opts["pull"] != "" && opts["detach"] == "true" {
		return fmt.Errorf("--pull cannot be combined with --detach; the artifacts only exist after the run finishes")
	}
	if opts["pull"] != "" && exposePort != 0 {
		return fmt.Errorf("--pull cannot be combined with --serve/--expose yet; preview jobs stay running after artifact upload")
	}
	slug := c.project
	if slug == "" {
		// Zero-config path: match the directory's git remote against the
		// project's repo_url so `kern exec` works inside any clone.
		inferred, ierr := c.inferProject(ctx, first(opts["dir"], "."))
		if ierr != nil {
			return ierr
		}
		slug = inferred
	}
	if slug == "" {
		return fmt.Errorf("project required — --project or `kern config set project <slug>`")
	}
	// Without KERN_PREVIEW_URL on the control plane, expose through a
	// zero-setup Cloudflare quick tunnel started inside the job.
	tunnelPort := 0
	if exposePort != 0 && !c.serverHasPreviews(ctx) {
		tunnelPort = exposePort
	}
	var wfYAML, wfPath string
	if file := opts["workflow-file"]; file != "" {
		b, err := os.ReadFile(file)
		if err != nil {
			return fmt.Errorf("--workflow-file: %w", err)
		}
		wfYAML = string(b)
		abs, _ := filepath.Abs(file)
		base, _ := filepath.Abs(first(opts["dir"], "."))
		wfPath = filepath.Base(file)
		if rel, rerr := filepath.Rel(base, abs); rerr == nil && !strings.HasPrefix(rel, "..") {
			wfPath = filepath.ToSlash(rel)
		}
	}
	if runCmd != "" {
		runsOn := splitCSV(opts["runs-on"])
		if len(runsOn) == 0 {
			runsOn = []string{"self-hosted", "linux", "x64"}
		}
		wfYAML = generatedExecWorkflow(runCmd, runsOn, artifactPatterns, serveDir, servePort, tunnelPort, previewTTL)
		wfPath = offload.GeneratedWorkflowLabel
	}
	if wf == "" && wfYAML == "" {
		return fmt.Errorf("usage: kern exec <workflow|--run CMD| -- CMD> [--workflow-file F] [--dir DIR] [--pull DIR] [--ref R] [--sha S] [--exclude GLOB repeated]")
	}
	dir, err := filepath.Abs(first(opts["dir"], "."))
	if err != nil {
		return err
	}
	info, err := os.Stat(dir)
	if err != nil || !info.IsDir() {
		return fmt.Errorf("--dir %s is not a readable directory", dir)
	}

	// Bundle runs execute the working tree, not the project default branch.
	// Carry local HEAD metadata when the caller did not override either half;
	// it keeps run history honest for dirty checkouts without pretending the
	// bundle is a clean commit.
	if opts["ref"] == "" && opts["sha"] == "" {
		if localRef, localSHA := localGitState(dir); localSHA != "" {
			opts["ref"], opts["sha"] = localRef, localSHA
		}
	}

	w := os.Stdout
	if c.json {
		w = os.Stderr // keep stdout for the final JSON result
	}

	bundled, err := bundleTree(dir, excludes)
	if err != nil {
		return fmt.Errorf("bundle: %w", err)
	}
	bundle, digest := bundled.Path, bundled.Digest
	defer os.Remove(bundle)
	excludedNote := ""
	if bundled.Excluded > 0 {
		excludedNote = fmt.Sprintf(", %d excluded", bundled.Excluded)
	}
	fmt.Fprintf(w, "bundled %d files from %s (%s%s)\n", bundled.Files, dir, humanBytes(bundled.Size), excludedNote)

	// Content-addressed dedupe: an identical tree already uploaded is reused
	// without re-sending the archive.
	var up struct {
		BundleRef string `json:"bundle_ref"`
		SizeBytes int64  `json:"size_bytes"`
		Deduped   bool   `json:"deduped"`
	}
	resolveErr := c.api().get(ctx, "/projects/"+slug+"/source/resolve",
		url.Values{"sha256": {digest}}, &up)
	switch {
	case resolveErr == nil:
		fmt.Fprintf(w, "reusing %s (content already uploaded)\n", up.BundleRef)
	case isStatus(resolveErr, 404):
		if err := c.checkSourceBundleSize(ctx, bundled); err != nil {
			return err
		}
		fh, err := os.Open(bundle)
		if err != nil {
			return err
		}
		err = c.api().putFile(ctx, "/projects/"+slug+"/source?sha256="+digest, fh, &up)
		fh.Close()
		if err != nil {
			if isStatus(err, 413) {
				return fmt.Errorf("source upload rejected as too large before reaching KERN (often the Cloudflare edge). Reduce the bundle with .kernignore or repeated --exclude patterns; largest included paths:\n%s", formatLargestBundleFiles(bundled.Largest))
			}
			return err
		}
		fmt.Fprintf(w, "uploaded %s\n", up.BundleRef)
	default:
		return resolveErr
	}

	var trig struct {
		Run run `json:"run"`
	}
	body := map[string]any{
		"event": first(opts["event"], "workflow_dispatch"),
		"ref":   opts["ref"], "sha": opts["sha"],
		"bundle_ref": up.BundleRef,
	}
	if len(inputs) > 0 {
		body["inputs"] = inputs
	}
	if wfYAML != "" {
		// Inline workflow: the file need not exist in the repo or be a
		// synced workflow — unmerged and ad-hoc workflow testing.
		body["workflow_path"] = wfPath
		body["workflow_yaml"] = wfYAML
		err = c.api().post(ctx, "/projects/"+slug+"/runs", body, &trig)
	} else {
		workflowID, werr := c.resolveWorkflow(ctx, slug, wf)
		if werr != nil {
			return werr
		}
		err = c.api().post(ctx, "/projects/"+slug+"/workflows/"+workflowID+"/runs", body, &trig)
	}
	if err != nil {
		return err
	}
	fmt.Fprintf(w, "run %s (#%d) started\n", trig.Run.ID, trig.Run.RunNumber)

	previewURL := ""
	if exposePort != 0 && tunnelPort == 0 {
		u, perr := c.createPreviewForRun(ctx, trig.Run.ID, exposePort)
		if perr != nil {
			fmt.Fprintf(w, "preview unavailable: %v\n", perr)
		} else {
			previewURL = u
			fmt.Fprintf(w, "preview %s\n", previewURL)
			fmt.Fprintf(w, "preview becomes live when the job starts and the declared port accepts connections; it closes %s after serving starts (--ttl)\n", offload.FormatTTL(previewTTL))
		}
	}
	detached := opts["detach"] == "true" || (exposePort != 0 && opts["wait"] != "true")
	if tunnelPort != 0 && opts["detach"] != "true" {
		fmt.Fprintln(w, "preview: public quick-tunnel URL follows once the job serves the port")
	}
	if detached && tunnelPort != 0 && opts["detach"] != "true" {
		// The URL is only known once cloudflared starts inside the job, so
		// follow the logs until it appears, then leave the job serving.
		final, line, err := c.streamRunUntil(ctx, w, trig.Run.ID, isQuickTunnelLine)
		if errors.Is(err, context.Canceled) {
			return c.cancelInterrupted(w, trig.Run.ID)
		}
		if err != nil {
			return err
		}
		if line == "" {
			return fmt.Errorf("run %s ended (%s) before the preview started", shortID(final.ID), first(final.Conclusion, final.Status))
		}
		u, ok := strings.CutPrefix(line, offload.QuickTunnelPrefix)
		if !ok {
			// The job keeps running (the build may still be useful);
			// say how to stop it rather than guessing.
			return fmt.Errorf("%s; the job is still running — `kern runs cancel %s` stops it", line, trig.Run.ID)
		}
		previewURL = u
		fmt.Fprintf(w, "preview %s\n", previewURL)
		fmt.Fprintf(w, "expires about %s (in %s, --ttl); the first open can take ~30s while its DNS name propagates\n",
			time.Now().Add(previewTTL).Format("15:04"), offload.FormatTTL(previewTTL))
	}
	if detached {
		if c.json {
			printJSON(map[string]any{
				"run": trig.Run, "detached": true, "preview_url": previewURL,
			})
		} else {
			fmt.Fprintf(w, "detached; attach with `kern runs logs %s`; `kern runs cancel %s` stops the job (and closes any preview) now\n", trig.Run.ID, trig.Run.ID)
		}
		return nil
	}

	final, err := c.streamRun(ctx, w, trig.Run.ID)
	if errors.Is(err, context.Canceled) {
		return c.cancelInterrupted(w, trig.Run.ID)
	}
	if err != nil {
		return err
	}
	if c.json {
		printJSON(final)
	} else {
		fmt.Fprintf(w, "run %s: %s\n", shortID(final.ID), final.Conclusion)
	}

	if pull := opts["pull"]; pull != "" {
		if err := c.pullArtifacts(ctx, w, final.ID, pull); err != nil {
			return err
		}
	}
	if final.Conclusion != "success" {
		return fmt.Errorf("run concluded %s", first(final.Conclusion, final.Status))
	}
	return nil
}

// parsePreviewTTL reads --ttl: how long a preview stays up once serving starts.
func parsePreviewTTL(raw string) (time.Duration, error) {
	if raw == "" {
		return offload.DefaultPreviewTTL, nil
	}
	d, err := time.ParseDuration(raw)
	if err != nil || d < offload.MinPreviewTTL || d > offload.MaxPreviewTTL {
		return 0, fmt.Errorf("--ttl must be a duration between %s and %s, e.g. 30m or 2h", offload.FormatTTL(offload.MinPreviewTTL), offload.FormatTTL(offload.MaxPreviewTTL))
	}
	return d, nil
}

// cancelInterrupted handles Ctrl-C: it means "stop this operation" — leaking
// a 30-minute gradle build on the fleet is the expensive outcome, so cancel
// remotely. `kern runs trigger` + detach is the path for fire-and-forget.
func (c *cli) cancelInterrupted(w io.Writer, runID string) error {
	fmt.Fprintf(w, "\ninterrupted — cancelling remote run %s\n", shortID(runID))
	bctx, stop := context.WithTimeout(context.Background(), 10*time.Second)
	_ = c.api().post(bctx, "/runs/"+runID+"/cancel", map[string]any{}, nil)
	stop()
	return exitCodeError{code: 130}
}

// serverHasPreviews reports whether the control plane mints its own preview
// URLs (KERN_PREVIEW_URL). Older servers do not say; quick tunnels work
// against any server, so unknown means no.
func (c *cli) serverHasPreviews(ctx context.Context) bool {
	var meta struct {
		Previews *bool `json:"previews"`
	}
	if err := c.api().get(ctx, "/meta", nil, &meta); err != nil || meta.Previews == nil {
		return false
	}
	return *meta.Previews
}

// streamRun tails every step log in a run until the run reaches a terminal
// status. Polling multiplexes across parallel jobs without an SSE client.
func (c *cli) streamRun(ctx context.Context, w io.Writer, runID string) (run, error) {
	final, _, err := c.streamRunUntil(ctx, w, runID, nil)
	return final, err
}

// streamRunUntil is streamRun that also stops early at the first complete
// log line (whitespace-trimmed) for which match reports true.
func (c *cli) streamRunUntil(ctx context.Context, w io.Writer, runID string, match func(string) bool) (run, string, error) {
	partial := map[string]string{}
	offsets := map[string]int64{}
	announced := map[string]bool{}
	drained := map[string]bool{}
	var lastQueueNote time.Time
	for {
		var out runDetail
		if err := c.api().get(ctx, "/runs/"+runID, nil, &out); err != nil {
			return run{}, "", err
		}
		// A queued run is otherwise silent; callers (agents especially) read
		// minutes of silence as a hang and fall back to building locally.
		if note := queueNote(out.Jobs, time.Now()); note != "" && time.Since(lastQueueNote) >= time.Minute {
			fmt.Fprintln(w, note)
			lastQueueNote = time.Now()
		}
		for _, j := range out.Jobs {
			for _, st := range j.Steps {
				terminal := st.Status != "running" && st.Status != "queued"
				if !announced[st.ID] && (st.Status == "running" || terminal) {
					fmt.Fprintf(w, "== %s › %s\n", j.Name, st.Name)
					announced[st.ID] = true
				}
				if drained[st.ID] || st.Status == "queued" {
					continue
				}
				var chunk stepLog
				q := url.Values{"offset": {strconv.FormatInt(offsets[st.ID], 10)}}
				if err := c.api().get(ctx, "/steps/"+st.ID+"/logs", q, &chunk); err != nil {
					continue
				}
				if chunk.Text != "" {
					fmt.Fprint(w, chunk.Text)
					if match != nil {
						found, rest := matchLogLine(partial[st.ID]+chunk.Text, match)
						if found != "" {
							return out.Run, found, nil
						}
						partial[st.ID] = rest
					}
				}
				offsets[st.ID] = chunk.NextOffset
				if terminal && offsets[st.ID] >= chunk.Size {
					drained[st.ID] = true
					fmt.Fprintf(w, "-- %s: %s\n", st.Name, first(chunk.Conclusion, st.Conclusion, "done"))
				}
			}
		}
		if out.Run.Status == "completed" || out.Run.Status == "cancelled" {
			return out.Run, "", nil
		}
		select {
		case <-ctx.Done():
			return out.Run, "", ctx.Err()
		case <-time.After(700 * time.Millisecond):
		}
	}
}

// matchLogLine returns the first complete, trimmed line of text that match
// accepts, plus the trailing incomplete line to carry into the next chunk.
func matchLogLine(text string, match func(string) bool) (string, string) {
	lines := strings.Split(text, "\n")
	for _, line := range lines[:len(lines)-1] {
		if line = strings.TrimSpace(line); match(line) {
			return line, ""
		}
	}
	return "", lines[len(lines)-1]
}

// isQuickTunnelLine matches the URL or failure line the quick-tunnel script
// prints. Whole-line matching skips the echoed script source in the log.
func isQuickTunnelLine(line string) bool {
	if u, ok := strings.CutPrefix(line, offload.QuickTunnelPrefix); ok {
		return strings.HasPrefix(u, "https://") && !strings.ContainsAny(u, " \"$")
	}
	return strings.HasPrefix(line, "KERN preview unavailable: ")
}

// queueNote describes why a run is still waiting, or "" once any job runs.
func queueNote(jobs []job, now time.Time) string {
	var waiting *job
	for i := range jobs {
		switch jobs[i].Status {
		case "queued", "waiting", "pending":
			if waiting == nil {
				waiting = &jobs[i]
			}
		case "running", "in_progress":
			return ""
		}
	}
	if waiting == nil {
		return ""
	}
	msg := "waiting for a runner"
	if len(waiting.RunsOn) > 0 {
		msg += " (runs-on: " + strings.Join(waiting.RunsOn, ",") + ")"
	}
	if waiting.QueuedAt != nil {
		msg += fmt.Sprintf(", queued %s", now.Sub(*waiting.QueuedAt).Round(time.Second))
	}
	if waiting.QueueReason != "" {
		msg += " — " + waiting.QueueReason
	}
	return msg + "; the run is alive, keep waiting (Ctrl-C cancels it)"
}

// pullArtifacts downloads this run's artifact archives into dir.
func (c *cli) pullArtifacts(ctx context.Context, w io.Writer, runID, dir string) error {
	var out struct {
		Artifacts []artifact `json:"artifacts"`
	}
	if err := c.api().get(ctx, "/artifacts", url.Values{"limit": {"500"}, "run_id": {runID}}, &out); err != nil {
		return err
	}
	mine := []artifact{}
	for _, a := range out.Artifacts {
		if a.RunID == runID {
			mine = append(mine, a)
		}
	}
	if len(mine) == 0 {
		fmt.Fprintln(w, "no artifacts produced")
		return nil
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	var empty []string
	for _, a := range mine {
		// Artifact names are server-controlled; keep the download inside dir.
		name := filepath.Base(a.Name)
		if name == "." || name == string(filepath.Separator) {
			name = "artifact"
		}
		tmp, err := os.CreateTemp(dir, ".artifact-*.tar.gz")
		if err != nil {
			return err
		}
		tmpPath := tmp.Name()
		err = c.api().download(ctx, "/artifacts/"+a.ID+"/download", tmp)
		closeErr := tmp.Close()
		if err == nil {
			err = closeErr
		}
		if err != nil {
			os.Remove(tmpPath)
			return err
		}
		artifactDir := filepath.Join(dir, name)
		if len(mine) == 1 {
			// The common kern exec shape produces exactly one result archive;
			// extracting it directly makes --pull app/build/outputs usable as-is.
			artifactDir = dir
		}
		count, err := extractTarGz(tmpPath, artifactDir)
		os.Remove(tmpPath)
		if err != nil {
			return fmt.Errorf("extract artifact %s: %w", a.Name, err)
		}
		fmt.Fprintf(w, "pulled %s → %s (%d entries)\n", a.Name, artifactDir, count)
		if count == 0 {
			empty = append(empty, a.Name)
		}
	}
	if len(empty) > 0 {
		// A silent empty pull reads as success to scripts and agents that then
		// look for outputs that never arrived.
		return fmt.Errorf("artifact %s was empty: the --artifact paths matched no files on the runner (check the build output path; runners before v0.25.0 also skip bare directories)", strings.Join(empty, ", "))
	}
	return nil
}

type bundleResult struct {
	Path     string
	Files    int
	Excluded int
	Digest   string
	Size     int64
	Largest  []bundleLargeFile
}

type bundleLargeFile struct {
	Path string
	Size int64
}

// bundleDir preserves the original unfiltered packing contract for testbox.
func bundleDir(dir string) (bundlePath string, fileCount int, digestHex string, err error) {
	b, err := bundleTree(dir, nil)
	return b.Path, b.Files, b.Digest, err
}

// bundleTree packs dir into a gzipped tar after applying .kernignore and the
// CLI excludes. Inside a git worktree it starts from tracked + untracked-
// nonignored files (git ls-files --exclude-standard); elsewhere it walks the
// tree, always excluding .git.
//
// Entries are sorted and tar metadata normalized before compression, making
// the archive bytes themselves content-addressable. The digest is therefore the
// sha256 the server can independently verify after upload, and it stays stable
// when only filesystem mtimes change.
func bundleTree(dir string, cliExcludes []string) (bundleResult, error) {
	var result bundleResult
	entries, err := listBundleFiles(dir)
	if err != nil {
		return result, err
	}
	patterns, err := excludePatterns(dir, cliExcludes, !insideWorkTree(dir))
	if err != nil {
		return result, err
	}
	if len(patterns) > 0 {
		filtered := entries[:0]
		for _, rel := range entries {
			if ignoredByPatterns(patterns, rel) {
				result.Excluded++
				continue
			}
			filtered = append(filtered, rel)
		}
		entries = filtered
	}
	sort.Strings(entries)
	tmp, err := os.CreateTemp(bundleTempDir(), "kern-exec-*.tar.gz")
	if err != nil {
		return result, err
	}
	// Error returns never hand the path to the caller — don't leak the
	// temp archive on pack failures.
	ok := false
	defer func() {
		if !ok {
			os.Remove(tmp.Name())
		}
	}()
	digest := sha256.New()
	gz := gzip.NewWriter(io.MultiWriter(tmp, digest))
	tw := tar.NewWriter(gz)
	for _, rel := range entries {
		full := filepath.Join(dir, rel)
		fi, err := os.Lstat(full)
		if err != nil {
			continue // vanished between listing and packing
		}
		link := ""
		if fi.Mode()&os.ModeSymlink != 0 {
			if link, err = os.Readlink(full); err != nil {
				continue
			}
		}
		hdr, err := tar.FileInfoHeader(fi, link)
		if err != nil {
			continue
		}
		hdr.Name = filepath.ToSlash(rel)
		// Ownership and timestamps are checkout accidents, not source identity;
		// normalizing them is what lets the compressed blob digest act as a
		// stable content address without weakening server-side verification.
		hdr.ModTime, hdr.AccessTime, hdr.ChangeTime = time.Time{}, time.Time{}, time.Time{}
		hdr.Uid, hdr.Gid, hdr.Uname, hdr.Gname = 0, 0, "", ""
		if err := tw.WriteHeader(hdr); err != nil {
			tmp.Close()
			return result, err
		}
		if fi.Mode()&os.ModeSymlink != 0 {
			continue
		}
		if fi.Mode().IsRegular() {
			src, err := os.Open(full)
			if err != nil {
				tmp.Close()
				return result, err
			}
			_, copyErr := io.Copy(tw, src)
			src.Close()
			if copyErr != nil {
				tmp.Close()
				return result, copyErr
			}
			result.Largest = addLargestBundleFile(result.Largest, bundleLargeFile{Path: hdr.Name, Size: fi.Size()})
			continue
		}
	}
	if err := tw.Close(); err != nil {
		tmp.Close()
		return result, err
	}
	if err := gz.Close(); err != nil {
		tmp.Close()
		return result, err
	}
	if err := tmp.Close(); err != nil {
		return result, err
	}
	st, err := os.Stat(tmp.Name())
	if err != nil {
		return result, err
	}
	result.Path = tmp.Name()
	result.Files = len(entries)
	result.Digest = hex.EncodeToString(digest.Sum(nil))
	result.Size = st.Size()
	ok = true
	return result, nil
}

// bundleTempDir keeps multi-hundred-megabyte workspace archives off the
// workstation's small RAM-backed /tmp. The file is still deleted after upload.
func bundleTempDir() string {
	cache, err := os.UserCacheDir()
	if err != nil {
		return ""
	}
	dir := filepath.Join(cache, "kern")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return ""
	}
	return dir
}

func addLargestBundleFile(list []bundleLargeFile, f bundleLargeFile) []bundleLargeFile {
	if !strings.HasSuffix(f.Path, "/") {
		list = append(list, f)
	}
	sort.Slice(list, func(i, j int) bool { return list[i].Size > list[j].Size })
	if len(list) > 5 {
		list = list[:5]
	}
	return list
}

func formatLargestBundleFiles(files []bundleLargeFile) string {
	if len(files) == 0 {
		return "  (no regular files in bundle)"
	}
	var b strings.Builder
	for _, f := range files {
		fmt.Fprintf(&b, "  %8s  %s\n", humanBytes(f.Size), f.Path)
	}
	return strings.TrimSuffix(b.String(), "\n")
}

// checkSourceBundleSize refuses an upload before bytes hit the edge. The
// server advertises its practical limit in /meta; older servers get the same
// conservative default because most public KERN installs sit behind a 100 MB
// Cloudflare upload ceiling.
func (c *cli) checkSourceBundleSize(ctx context.Context, bundled bundleResult) error {
	limit := int64(100_000_000)
	var meta struct {
		SourceMaxBytes *int64 `json:"source_max_bytes"`
	}
	if err := c.api().get(ctx, "/meta", nil, &meta); err == nil && meta.SourceMaxBytes != nil {
		limit = *meta.SourceMaxBytes
	}
	if limit <= 0 || bundled.Size <= limit {
		return nil
	}
	return fmt.Errorf("source bundle is %s, exceeding the server upload limit of %s (KERN_SOURCE_MAX_BYTES). Largest included paths:\n%s\nReduce the bundle with .kernignore or repeated --exclude patterns, or raise KERN_SOURCE_MAX_BYTES when your edge allows larger uploads", humanBytes(bundled.Size), humanBytes(limit), formatLargestBundleFiles(bundled.Largest))
}

// isStatus reports whether err is an apiError with the given HTTP status.
func isStatus(err error, status int) bool {
	var ae *apiError
	return errors.As(err, &ae) && ae.Status == status
}

func listBundleFiles(dir string) ([]string, error) {
	if insideWorkTree(dir) {
		cmd := exec.Command("git", "-C", dir, "ls-files", "-z", "-c", "-o", "--exclude-standard", "--", ".")
		out, err := cmd.Output()
		if err != nil {
			return nil, fmt.Errorf("git ls-files: %w", err)
		}
		var files []string
		for _, p := range strings.Split(string(out), "\x00") {
			if p != "" {
				files = append(files, p)
			}
		}
		return files, nil
	}
	var files []string
	err := filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if d.Name() == ".git" {
				return filepath.SkipDir
			}
			return nil
		}
		rel, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		files = append(files, rel)
		return nil
	})
	return files, err
}

func insideWorkTree(dir string) bool {
	out, err := exec.Command("git", "-C", dir, "rev-parse", "--is-inside-work-tree").Output()
	return err == nil && strings.TrimSpace(string(out)) == "true"
}

func localGitState(dir string) (ref, sha string) {
	shaOut, err := exec.Command("git", "-C", dir, "rev-parse", "HEAD").Output()
	if err != nil {
		return "", ""
	}
	sha = strings.TrimSpace(string(shaOut))
	if branch, err := exec.Command("git", "-C", dir, "symbolic-ref", "--short", "-q", "HEAD").Output(); err == nil {
		if name := strings.TrimSpace(string(branch)); name != "" {
			ref = "refs/heads/" + name
		}
	}
	return ref, sha
}

// inferProject matches the git remote of dir against the org's projects so
// `kern exec` needs no --project inside a clone. Returns "" when there is no
// remote or no match; errors only on ambiguous matches.
func (c *cli) inferProject(ctx context.Context, dir string) (string, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return "", nil
	}
	if !insideWorkTree(abs) {
		return "", nil
	}
	remote, err := exec.Command("git", "-C", abs, "remote", "get-url", "origin").Output()
	if err != nil || strings.TrimSpace(string(remote)) == "" {
		return "", nil
	}
	want := normalizeRepoURL(strings.TrimSpace(string(remote)))
	if want == "" {
		return "", nil
	}
	var out struct {
		Projects []project `json:"projects"`
	}
	if err := c.api().get(ctx, "/projects", url.Values{"limit": {"500"}}, &out); err != nil {
		return "", nil // inference is best-effort — never block on it
	}
	var matches []string
	for _, p := range out.Projects {
		if normalizeRepoURL(p.RepoURL) == want && want != "" {
			matches = append(matches, p.Slug)
		}
	}
	switch len(matches) {
	case 0:
		return "", nil
	case 1:
		fmt.Fprintf(os.Stderr, "project %s inferred from git remote\n", matches[0])
		return matches[0], nil
	default:
		return "", fmt.Errorf("git remote matches multiple projects (%s) — pass --project", strings.Join(matches, ", "))
	}
}

// normalizeRepoURL reduces git remote syntaxes — ssh, https, .git suffix,
// trailing slash — to host/path lowercase for comparison.
func normalizeRepoURL(u string) string {
	u = strings.TrimSpace(u)
	u = strings.TrimSuffix(u, ".git")
	u = strings.TrimSuffix(u, "/")
	if i := strings.Index(u, "://"); i >= 0 {
		u = u[i+3:]
	}
	// scp-style git@host:org/repo
	if i := strings.Index(u, "@"); i >= 0 && !strings.Contains(u[:i], "/") {
		u = u[i+1:]
		u = strings.Replace(u, ":", "/", 1)
	}
	return strings.ToLower(strings.Trim(u, "/"))
}

// createPreviewForRun exposes the single generated job's declared port and
// returns the capability URL. Matrix/multi-job custom workflows are rejected
// rather than silently exposing whichever job happened to sort first.
func (c *cli) createPreviewForRun(ctx context.Context, runID string, port int) (string, error) {
	deadline := time.Now().Add(10 * time.Second)
	for {
		var detail runDetail
		if err := c.api().get(ctx, "/runs/"+runID, nil, &detail); err != nil {
			return "", err
		}
		if len(detail.Jobs) == 1 {
			var out struct {
				URL string `json:"url"`
			}
			err := c.api().post(ctx, "/jobs/"+detail.Jobs[0].ID+"/previews", map[string]any{"port": port}, &out)
			return out.URL, err
		}
		if len(detail.Jobs) > 1 {
			return "", fmt.Errorf("run has %d jobs; expose is supported for the single-job generated workflow", len(detail.Jobs))
		}
		if time.Now().After(deadline) {
			return "", fmt.Errorf("run has no job rows yet")
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
	}
}
