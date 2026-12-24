package runner

// actions/cache, actions/cache/restore and actions/cache/save, executed natively
// like the artifact actions. Archives are tar.gz of workspace-relative paths;
// the control plane owns lookup and storage. A combined actions/cache step
// restores immediately and defers its save to the end of the job — GitHub's
// post-job semantics — so later steps can change what gets cached.

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/klauspost/compress/zstd"
)

// pendingCacheSave is a combined actions/cache step that restored something
// other than its primary key (or missed entirely) and must save at job end.
type pendingCacheSave struct {
	step  int
	key   string
	paths []string
}

func (e *executor) cacheRestoreStep(step StepSpec, combined bool) (string, int) {
	key := withString(step, "key", "")
	paths := withLines(step, "path")
	if key == "" || len(paths) == 0 {
		e.logStep(step, "KERN: actions/cache requires with.key and with.path")
		return "failure", 1
	}
	tmp := filepath.Join(e.workRoot(), "cache-restore.tar")
	defer os.Remove(tmp)
	e.phases.start("cache_restore")
	matched, found, err := e.c.restoreCache(context.Background(), e.jobID, key,
		withLines(step, "restore-keys"), tmp)
	e.phases.stop("cache_restore")
	if err != nil {
		e.logStep(step, "KERN: cache restore: "+err.Error())
		return "failure", 1
	}
	// A combined actions/cache saves at job end unless lookup-only, or the exact
	// key was already hit — saves are immutable so a hit means nothing to write.
	deferSave := combined && withString(step, "lookup-only", "") != "true"
	if !found {
		e.setStepOutput("cache-hit", "false")
		e.logStep(step, "Cache not found for key: "+key)
		if withString(step, "fail-on-cache-miss", "") == "true" {
			return "failure", 1
		}
		if deferSave {
			e.pendingCache = append(e.pendingCache, pendingCacheSave{step: step.Number, key: key, paths: paths})
		}
		return "success", 0
	}
	ws := filepath.Join(e.workRoot(), "workspace")
	home := filepath.Join(e.workRoot(), "home")
	if err := extractCacheArchive(tmp, ws, home); err != nil {
		e.logStep(step, "KERN: extract cache: "+err.Error())
		return "failure", 1
	}
	// Extraction ran as the runner user; steps run as execUID (#369).
	chownTree(ws, e.execUID())
	if _, err := os.Stat(home); err == nil {
		chownTree(home, e.execUID())
	}
	e.setStepOutput("cache-hit", strconv.FormatBool(matched == key))
	if matched == key {
		e.logStep(step, "Cache restored from key: "+matched)
	} else {
		e.logStep(step, fmt.Sprintf("Cache restored from key: %s (matched restore-keys, requested %s)", matched, key))
	}
	if deferSave && matched != key {
		e.pendingCache = append(e.pendingCache, pendingCacheSave{step: step.Number, key: key, paths: paths})
	}
	return "success", 0
}

func (e *executor) cacheSaveStep(step StepSpec) (string, int) {
	key := withString(step, "key", "")
	paths := withLines(step, "path")
	if key == "" || len(paths) == 0 {
		e.logStep(step, "KERN: actions/cache/save requires with.key and with.path")
		return "failure", 1
	}
	if err := e.saveCacheArchive(key, paths); err != nil {
		if errors.Is(err, errCacheExists) || errors.Is(err, errCacheEmpty) {
			e.logStep(step, "KERN: "+err.Error())
			return "success", 0
		}
		e.logStep(step, "KERN: "+err.Error())
		return "failure", 1
	}
	e.logStep(step, "Cache saved with key: "+key)
	return "success", 0
}

// saveCaches flushes deferred combined-action saves at job end. Failures are
// warnings, never job failures — same contract as GitHub's post action.
func (e *executor) saveCaches() {
	for _, p := range e.pendingCache {
		if err := e.saveCacheArchive(p.key, p.paths); err != nil {
			e.logStep(StepSpec{Number: p.step}, "KERN: cache save: "+err.Error())
			continue
		}
		e.logStep(StepSpec{Number: p.step}, "Cache saved with key: "+p.key)
	}
}

var (
	errCacheExists = errors.New("cache key already taken")
	// errCacheEmpty means no cache path resolved to files. GitHub treats this
	// as a warning, not a failure — composite actions (trivy, setup-trivy)
	// cache paths outside the workspace and must not fail the step for it.
	errCacheEmpty = errors.New("no files found for cache path(s)")
	// errCacheTooLarge is the server's KERN_CACHE_MAX_BYTES refusal; the
	// archive was not stored, so the step must say so rather than imply a save.
	errCacheTooLarge = errors.New("cache archive exceeds the server size limit")
)

func (e *executor) saveCacheArchive(key string, paths []string) error {
	ws := filepath.Join(e.workRoot(), "workspace")
	tmp, err := os.CreateTemp(e.workRoot(), "cache-save-*.tar")
	if err != nil {
		return err
	}
	tmp.Close()
	defer os.Remove(tmp.Name())
	n, err := tarPaths(ws, paths, tmp.Name())
	if err != nil {
		return fmt.Errorf("pack cache: %w", err)
	}
	if n == 0 {
		return fmt.Errorf("%w: %s", errCacheEmpty, strings.Join(paths, ", "))
	}
	err = e.c.saveCache(context.Background(), e.jobID, key, tmp.Name())
	if apiErr, ok := err.(*APIError); ok {
		switch apiErr.Status {
		case 409:
			return fmt.Errorf("%w: unable to reserve cache with key %q, another job may be creating this cache",
				errCacheExists, key)
		case 413:
			return fmt.Errorf("%w: %s", errCacheTooLarge, apiErr.Body)
		}
	}
	return err
}

// setStepOutput appends a key=value pair to the GITHUB_OUTPUT file the host
// merges after the step, so uses-steps expose outputs like run-steps do.
func (e *executor) setStepOutput(k, v string) {
	f, err := os.OpenFile(filepath.Join(e.cmdDir(), "GITHUB_OUTPUT"),
		os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return
	}
	defer f.Close()
	fmt.Fprintf(f, "%s=%s\n", k, v)
}

// cacheHomePrefix marks ~/$HOME-relative entries in a cache archive. Workspace
// entries stay unprefixed so archives written before home-relative paths were
// supported keep restoring into the workspace.
const cacheHomePrefix = ".kern-cache-home/"

// resolveCachePath maps an action cache path to a host path beneath either the
// job workspace or its isolated home directory. Traversal above either root is
// rejected; only ~/, $HOME/ and ${HOME}/ prefixes address the home root.
func resolveCachePath(p, ws, home string) (root, rel string, isHome bool, err error) {
	raw := strings.TrimSpace(p)
	if raw == "" {
		return "", "", false, fmt.Errorf("empty cache path")
	}
	rel = raw
	switch {
	case raw == "~" || raw == "$HOME" || raw == "${HOME}":
		isHome = true
		rel = "."
	case strings.HasPrefix(raw, "~/") || strings.HasPrefix(raw, `~\`):
		isHome = true
		rel = raw[2:]
	case strings.HasPrefix(raw, "$HOME/") || strings.HasPrefix(raw, `$HOME\`):
		isHome = true
		rel = raw[len("$HOME/"):]
	case strings.HasPrefix(raw, "${HOME}/") || strings.HasPrefix(raw, `${HOME}\`):
		isHome = true
		rel = raw[len("${HOME}/"):]
	case strings.HasPrefix(raw, "~"):
		return "", "", false, fmt.Errorf("cache path %q uses an unsupported home form; use ~/ or $HOME/", p)
	}
	label := "workspace"
	root = ws
	if isHome {
		label = "home"
		root = home
	}
	rel = strings.ReplaceAll(rel, `\`, "/")
	if path.IsAbs(rel) || (len(rel) >= 2 && rel[1] == ':') {
		return "", "", false, fmt.Errorf("cache path %q escapes the job %s", p, label)
	}
	clean := path.Clean(rel)
	if clean == ".." || strings.HasPrefix(clean, "../") || path.IsAbs(clean) {
		return "", "", false, fmt.Errorf("cache path %q escapes the job %s", p, label)
	}
	return root, filepath.FromSlash(clean), isHome, nil
}

func pathWithin(root, p string) bool {
	rel, err := filepath.Rel(root, p)
	if err != nil {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)))
}

// tarPaths packs workspace-relative and ~/$HOME-relative paths into out using
// the job's sibling home directory. Unsafe or traversing paths are rejected.
func tarPaths(ws string, relPaths []string, out string) (int, error) {
	ws = filepath.Clean(ws)
	home := filepath.Join(filepath.Dir(ws), "home")
	return tarCachePaths(ws, home, relPaths, out)
}

// tarCachePaths packs workspace-relative and home-relative cache paths into
// out. Every path must stay beneath its job root, including through symlinks;
// home entries are written with cacheHomePrefix so restore routes them back
// into the job HOME rather than the workspace.
func tarCachePaths(ws, home string, relPaths []string, out string) (int, error) {
	ws = filepath.Clean(ws)
	home = filepath.Clean(home)
	var entries []artifactEntry
	for _, rp := range relPaths {
		root, rel, isHome, err := resolveCachePath(rp, ws, home)
		if err != nil {
			return 0, err
		}
		label := "workspace"
		if isHome {
			label = "home"
		}
		rootAbs, err := filepath.Abs(root)
		if err != nil {
			return 0, err
		}
		rootReal, err := filepath.EvalSymlinks(rootAbs)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return 0, err
		}
		full := filepath.Join(rootAbs, rel)
		if !pathWithin(rootAbs, full) {
			return 0, fmt.Errorf("cache path %q escapes the job %s", rp, label)
		}
		info, err := os.Stat(full)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return 0, fmt.Errorf("cache path %q: %w", rp, err)
		}
		real, err := filepath.EvalSymlinks(full)
		if err != nil {
			return 0, fmt.Errorf("cache path %q: %w", rp, err)
		}
		if !pathWithin(rootReal, real) {
			return 0, fmt.Errorf("cache path %q escapes the job %s", rp, label)
		}
		prefix := ""
		if isHome {
			prefix = cacheHomePrefix
		}
		if !info.IsDir() {
			entries = append(entries, artifactEntry{file: full, root: rootAbs, prefix: prefix})
			continue
		}
		walkErr := filepath.WalkDir(full, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			if !d.Type().IsRegular() && d.Type()&fs.ModeSymlink == 0 {
				return nil
			}
			if d.Type()&fs.ModeSymlink != 0 && !symlinkWithin(p, rootAbs, rootReal) {
				return fmt.Errorf("cache path %q contains a symlink escaping the job %s", rp, label)
			}
			entries = append(entries, artifactEntry{file: p, root: rootAbs, prefix: prefix})
			return nil
		})
		if walkErr != nil {
			return 0, walkErr
		}
	}
	if len(entries) == 0 {
		return 0, nil
	}
	return len(entries), tarCompressed(entries, out, cacheCodec())
}

// symlinkWithin rejects a cached symlink whose target resolves above the job
// root. Broken links are allowed when their lexical target stays beneath root.
func symlinkWithin(link, rootAbs, rootReal string) bool {
	target, err := os.Readlink(link)
	if err != nil {
		return false
	}
	if !filepath.IsAbs(target) {
		target = filepath.Join(filepath.Dir(link), target)
	}
	target = filepath.Clean(target)
	absTarget, err := filepath.Abs(target)
	if err != nil || !pathWithin(rootAbs, absTarget) {
		return false
	}
	if real, err := filepath.EvalSymlinks(absTarget); err == nil {
		return pathWithin(rootReal, real)
	}
	return true
}

// extractCacheArchive restores workspace entries into ws and home-prefixed
// entries into home. Each subset is extracted through archivex, keeping its
// symlink containment checks on top of the split.
func extractCacheArchive(archive, ws, home string) error {
	fh, err := os.Open(archive)
	if err != nil {
		return err
	}
	defer fh.Close()
	var magic [4]byte
	if _, err := io.ReadFull(fh, magic[:]); err != nil {
		return err
	}
	if _, err := fh.Seek(0, io.SeekStart); err != nil {
		return err
	}
	var cr io.Reader
	if magic == [4]byte{0x28, 0xB5, 0x2F, 0xFD} {
		zr, err := zstd.NewReader(fh)
		if err != nil {
			return err
		}
		defer zr.Close()
		cr = zr
	} else {
		gr, err := gzip.NewReader(fh)
		if err != nil {
			return err
		}
		defer gr.Close()
		cr = gr
	}
	base := filepath.Dir(ws)
	wsFile, err := os.CreateTemp(base, "cache-ws-*.tar.gz")
	if err != nil {
		return err
	}
	defer os.Remove(wsFile.Name())
	defer wsFile.Close()
	homeFile, err := os.CreateTemp(base, "cache-home-*.tar.gz")
	if err != nil {
		return err
	}
	defer os.Remove(homeFile.Name())
	defer homeFile.Close()
	wsGz, homeGz := gzip.NewWriter(wsFile), gzip.NewWriter(homeFile)
	wsTw, homeTw := tar.NewWriter(wsGz), tar.NewWriter(homeGz)
	var wsCount, homeCount int
	fail := func(err error) error {
		_ = wsTw.Close()
		_ = homeTw.Close()
		_ = wsGz.Close()
		_ = homeGz.Close()
		return err
	}
	tr := tar.NewReader(cr)
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return fail(err)
		}
		h2 := *hdr
		tw := wsTw
		count := &wsCount
		if strings.HasPrefix(h2.Name, cacheHomePrefix) {
			rest := strings.TrimPrefix(h2.Name, cacheHomePrefix)
			if rest == "" || rest == "." {
				continue
			}
			if !safeCacheEntryName(rest) {
				return fail(fmt.Errorf("cache archive entry %q escapes the job home", hdr.Name))
			}
			h2.Name = rest
			tw = homeTw
			count = &homeCount
		} else if !safeCacheEntryName(h2.Name) {
			return fail(fmt.Errorf("cache archive entry %q escapes the job workspace", hdr.Name))
		}
		if err := tw.WriteHeader(&h2); err != nil {
			return fail(err)
		}
		if hdr.Typeflag == tar.TypeReg || hdr.Typeflag == tar.TypeRegA {
			if _, err := io.Copy(tw, tr); err != nil {
				return fail(err)
			}
		}
		*count++
	}
	for _, tw := range []*tar.Writer{wsTw, homeTw} {
		if err := tw.Close(); err != nil {
			return fail(err)
		}
	}
	for _, gz := range []*gzip.Writer{wsGz, homeGz} {
		if err := gz.Close(); err != nil {
			return err
		}
	}
	for _, f := range []*os.File{wsFile, homeFile} {
		if err := f.Close(); err != nil {
			return err
		}
	}
	if wsCount > 0 {
		if err := untarAuto(wsFile.Name(), ws); err != nil {
			return err
		}
	}
	if homeCount > 0 {
		if err := os.MkdirAll(home, 0o755); err != nil {
			return err
		}
		if err := untarAuto(homeFile.Name(), home); err != nil {
			return err
		}
	}
	return nil
}

func safeCacheEntryName(name string) bool {
	n := path.Clean(strings.ReplaceAll(name, `\`, "/"))
	return n != "." && n != ".." && !strings.HasPrefix(n, "../") && !path.IsAbs(n)
}

// cacheCodec picks the archive codec for new cache blobs — zstd by
// default (GitHub's own codec; ~2x faster decompress at better ratio
// than gzip), KERN_CACHE_CODEC=gzip opts back for cross-tool compat.
// Restore sniffs magic bytes so old gzip blobs keep working (#369).
func cacheCodec() string {
	if os.Getenv("KERN_CACHE_CODEC") == "gzip" {
		return "gzip"
	}
	return "zstd"
}
