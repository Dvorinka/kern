package main

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strings"

	"github.com/google/uuid"
)

// cmdCompose implements `kern compose up`: pull the image tarball artifact(s)
// a KERN run built remotely, `docker load` them locally, then hand off to
// `docker compose up` with the freshly loaded tags already present so compose
// never reaches a registry for them (R8.2).
func (c *cli) cmdCompose(ctx context.Context, args []string) error {
	opts, err := parseComposeArgs(args)
	if err != nil {
		return err
	}
	if err := c.requireAuth(); err != nil {
		return err
	}
	var out struct {
		Artifacts []artifact `json:"artifacts"`
	}
	if err := c.api().get(ctx, "/artifacts", map[string][]string{"run_id": {opts.Run}, "limit": {"500"}}, &out); err != nil {
		return err
	}
	mine := make([]artifact, 0, len(out.Artifacts))
	for _, a := range out.Artifacts {
		if a.RunID == opts.Run {
			mine = append(mine, a)
		}
	}
	selected, err := selectComposeArtifacts(mine, opts.Artifact)
	if err != nil {
		return err
	}
	if opts.DryRun {
		for _, line := range composeDryRunLines(selected, opts) {
			fmt.Fprintln(os.Stdout, line)
		}
		return nil
	}
	var tmpFiles []string
	defer func() {
		for _, p := range tmpFiles {
			_ = os.Remove(p)
		}
	}()
	var loaded []string
	for _, a := range selected {
		f, err := os.CreateTemp("", "kern-compose-*.tar")
		if err != nil {
			return err
		}
		tmp := f.Name()
		tmpFiles = append(tmpFiles, tmp)
		dlErr := c.api().download(ctx, "/artifacts/"+a.ID+"/download", f)
		closeErr := f.Close()
		if dlErr != nil {
			return fmt.Errorf("download artifact %s: %w", a.Name, dlErr)
		}
		if closeErr != nil {
			return closeErr
		}
		loadOut, err := exec.CommandContext(ctx, "docker", "load", "-i", tmp).CombinedOutput()
		if err != nil {
			return fmt.Errorf("docker load %s: %w: %s", a.Name, err, strings.TrimSpace(string(loadOut)))
		}
		loaded = append(loaded, parseDockerLoadedImages(string(loadOut))...)
	}
	if len(loaded) > 0 {
		fmt.Fprintf(os.Stdout, "loaded images: %s\n", strings.Join(loaded, ", "))
	}
	argv := composeUpArgv(opts)
	cmd := exec.CommandContext(ctx, "docker", argv...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("docker compose up: %w", err)
	}
	return nil
}

type composeOptions struct {
	Run         string
	Artifact    string
	File        string
	ProjectName string
	DryRun      bool
	UpArgs      []string
}

// parseComposeArgs parses `kern compose up --run RUN [--artifact NAME]
// [--file FILE] [--project-name NAME] [--dry-run] [-- COMPOSE_ARGS...]`.
func parseComposeArgs(args []string) (composeOptions, error) {
	opts := composeOptions{File: "docker-compose.yml"}
	if len(args) == 0 || args[0] != "up" {
		return opts, fmt.Errorf("usage: kern compose up --run <id> [--artifact NAME] [--file FILE] [--dry-run] [-- ARGS...]")
	}
	var pos []string
	for i := 1; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			pos = append(pos, args[i+1:]...)
			break
		}
		switch {
		case a == "--run" || a == "-r":
			if i+1 >= len(args) {
				return opts, fmt.Errorf("%s requires a run id", a)
			}
			i++
			opts.Run = args[i]
		case strings.HasPrefix(a, "--run="):
			opts.Run = strings.TrimPrefix(a, "--run=")
		case a == "--artifact" || a == "-a":
			if i+1 >= len(args) {
				return opts, fmt.Errorf("%s requires an artifact name", a)
			}
			i++
			opts.Artifact = args[i]
		case strings.HasPrefix(a, "--artifact="):
			opts.Artifact = strings.TrimPrefix(a, "--artifact=")
		case a == "--file" || a == "-f":
			if i+1 >= len(args) {
				return opts, fmt.Errorf("%s requires a compose file", a)
			}
			i++
			opts.File = args[i]
		case strings.HasPrefix(a, "--file="):
			opts.File = strings.TrimPrefix(a, "--file=")
		case a == "--project-name" || a == "-p":
			if i+1 >= len(args) {
				return opts, fmt.Errorf("%s requires a name", a)
			}
			i++
			opts.ProjectName = args[i]
		case strings.HasPrefix(a, "--project-name="):
			opts.ProjectName = strings.TrimPrefix(a, "--project-name=")
		case a == "--dry-run":
			opts.DryRun = true
		case strings.HasPrefix(a, "-"):
			return opts, fmt.Errorf("unknown flag %s", a)
		default:
			pos = append(pos, a)
		}
	}
	opts.UpArgs = pos
	if _, err := uuid.Parse(opts.Run); err != nil {
		return opts, fmt.Errorf("--run must be a run UUID")
	}
	if strings.TrimSpace(opts.File) == "" {
		return opts, fmt.Errorf("--file must not be empty")
	}
	return opts, nil
}

// selectComposeArtifacts picks the image tarball artifact(s) to load. With an
// explicit --artifact filter it matches an exact name/ID or a shell glob;
// without one it selects artifacts whose names look like docker/OCI image
// tarballs (names containing image/docker or *.tar, plus compressed tar forms).
func selectComposeArtifacts(items []artifact, filter string) ([]artifact, error) {
	var out []artifact
	filter = strings.TrimSpace(filter)
	if filter != "" {
		for _, a := range items {
			if a.Name == filter || a.ID == filter {
				out = append(out, a)
				continue
			}
			if strings.ContainsAny(filter, "*?[") {
				if ok, err := path.Match(filter, filepath.Base(a.Name)); err == nil && ok {
					out = append(out, a)
				}
			}
		}
		if len(out) == 0 {
			return nil, fmt.Errorf("no artifact matching %q on this run", filter)
		}
		return out, nil
	}
	for _, a := range items {
		if looksLikeImageTarball(a.Name) {
			out = append(out, a)
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("no image tarball artifacts on this run; pass --artifact <name>")
	}
	return out, nil
}

func looksLikeImageTarball(name string) bool {
	base := strings.ToLower(filepath.Base(name))
	ext := ""
	for _, e := range []string{".tar.gz", ".tgz", ".tar.zst", ".tar.xz", ".tar.bz2", ".tar", ".oci"} {
		if strings.HasSuffix(base, e) {
			ext = e
			break
		}
	}
	if ext == "" {
		return false
	}
	stem := strings.TrimSuffix(base, ext)
	return strings.Contains(stem, "image") || strings.Contains(base, "docker") || ext == ".tar" || ext == ".oci"
}

// composeUpArgv builds the `docker compose ... up` argv. `--pull never` keeps
// compose from replacing freshly `docker load`ed tags with registry copies.
func composeUpArgv(opts composeOptions) []string {
	args := []string{"compose", "-f", opts.File}
	if opts.ProjectName != "" {
		args = append(args, "-p", opts.ProjectName)
	}
	args = append(args, "up", "--pull", "never")
	args = append(args, opts.UpArgs...)
	return args
}

// composeDryRunLines renders the full action plan without touching docker:
// one load per selected artifact plus the compose invocation.
func composeDryRunLines(arts []artifact, opts composeOptions) []string {
	lines := make([]string, 0, len(arts)+1)
	for _, a := range arts {
		lines = append(lines, fmt.Sprintf("docker load -i <download:%s>  # artifact %s (%d bytes)", a.Name, a.ID, a.SizeBytes))
	}
	lines = append(lines, "docker "+strings.Join(composeUpArgv(opts), " "))
	return lines
}

// parseDockerLoadedImages extracts image refs from docker load output.
func parseDockerLoadedImages(out string) []string {
	var images []string
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if ref, ok := strings.CutPrefix(line, "Loaded image: "); ok && strings.TrimSpace(ref) != "" {
			images = append(images, strings.TrimSpace(ref))
		}
	}
	return images
}
