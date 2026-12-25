package runner

// Image pull policy and cached image metadata.
//
// Runners used to pull every mutable tag on every job and spawn a throwaway
// `docker run --rm` probe per unprivileged job to read uid 1000's home (and
// another docker exec to test for bash). Image metadata is now keyed by the
// image's content ID (`docker image inspect`), so a repushed tag invalidates
// it automatically, and persisted in a bounded JSON cache under the work root.

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"go.uber.org/zap"
)

const (
	PullPolicyAlways       = "always"
	PullPolicyIfNotPresent = "if-not-present"
	PullPolicySmart        = "smart"

	mutableTagPullTTL = 15 * time.Minute

	imageMetadataFileName = "image-metadata.json"
	imageMetadataMaxCount = 256
	imageMetadataMaxBytes = 256 << 10
)

var semverTagRe = regexp.MustCompile(`^v?\d+\.\d+\.\d+(?:[-+][0-9A-Za-z][0-9A-Za-z.-]*)?$`)

// NormalizePullPolicy maps KERN_RUNNER_PULL_POLICY values to the three
// supported policies; empty or unknown values default to smart.
func NormalizePullPolicy(policy string) string {
	switch strings.ToLower(strings.TrimSpace(policy)) {
	case PullPolicyAlways:
		return PullPolicyAlways
	case PullPolicyIfNotPresent:
		return PullPolicyIfNotPresent
	case PullPolicySmart:
		return PullPolicySmart
	default:
		return PullPolicySmart
	}
}

// immutableImageRef reports whether image is digest-pinned or carries a
// semver tag — content that should not change without a new ref.
func immutableImageRef(image string) bool {
	if strings.Contains(image, "@sha256:") {
		return true
	}
	if strings.Contains(image, "@") {
		// Other digest algorithms are immutable too.
		if _, digest, ok := strings.Cut(image, "@"); ok && digest != "" {
			return true
		}
	}
	ref := image
	slash := strings.LastIndexByte(ref, '/')
	colon := strings.LastIndexByte(ref, ':')
	if colon <= slash {
		return false // no tag (implicitly :latest)
	}
	return semverTagRe.MatchString(ref[colon+1:])
}

// imagePullNeeded decides whether the runner should pull image under policy.
// exists reports whether a local copy is already present, lastPull is when
// this runner last pulled the ref (zero if unknown), and now is the reference
// time (injectable for tests).
func imagePullNeeded(policy, image string, exists bool, lastPull, now time.Time) bool {
	if !exists {
		return true
	}
	switch NormalizePullPolicy(policy) {
	case PullPolicyAlways:
		return true
	case PullPolicyIfNotPresent:
		return false
	default: // smart
		if immutableImageRef(image) {
			return false
		}
		return lastPull.IsZero() || now.Sub(lastPull) >= mutableTagPullTTL
	}
}

var imagePullState = struct {
	sync.Mutex
	last map[string]time.Time
}{last: map[string]time.Time{}}

func lastImagePull(image string) time.Time {
	imagePullState.Lock()
	defer imagePullState.Unlock()
	return imagePullState.last[image]
}

func markImagePulled(image string, at time.Time) {
	imagePullState.Lock()
	defer imagePullState.Unlock()
	imagePullState.last[image] = at
}

// pullSmartDecision splits imagePullNeeded into synchronous blocking pulls and
// stale-while-revalidate background refreshes. Missing images and always-policy
// refs pull synchronously; locally cached mutable tags under smart policy
// start immediately and refresh in the background.
func pullSmartDecision(policy, image string, exists bool, lastPull, now time.Time) (pullSync, refreshAsync bool) {
	if !exists {
		return true, false
	}
	switch NormalizePullPolicy(policy) {
	case PullPolicyAlways:
		return true, false
	case PullPolicyIfNotPresent:
		return false, false
	default: // smart
		if immutableImageRef(image) {
			return false, false
		}
		if lastPull.IsZero() || now.Sub(lastPull) >= mutableTagPullTTL {
			return false, true
		}
		return false, false
	}
}

var bgPullInFlight sync.Map

// triggerBackgroundPull starts a single-flight background refresh for image.
// Duplicate calls while a refresh is already running return immediately.
func triggerBackgroundPull(image string, pullFn func(context.Context) error) bool {
	if _, loaded := bgPullInFlight.LoadOrStore(image, struct{}{}); loaded {
		return false
	}
	go func() {
		defer bgPullInFlight.Delete(image)
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
		defer cancel()
		if err := pullFn(ctx); err == nil {
			markImagePulled(image, time.Now())
		}
	}()
	return true
}

// imageMetadata is the per-image-ID cache entry. The image ID is Docker's
// content digest: when a mutable tag is repushed, the ID changes and the stale
// entry is bypassed (and eventually evicted by the count bound).
type imageMetadata struct {
	Path     string `json:"path,omitempty"`
	Home     string `json:"home,omitempty"`
	HasBash  bool   `json:"has_bash"`
	LastUsed int64  `json:"last_used"`
}

type imageProbeResult struct {
	Home    string
	HasBash bool
}

var imageMetadataState = struct {
	sync.Mutex
	roots map[string]map[string]imageMetadata
}{roots: map[string]map[string]imageMetadata{}}

func imageMetadataPath(workRoot string) string {
	return filepath.Join(workRoot, imageMetadataFileName)
}

func loadImageMetadataFile(workRoot string) map[string]imageMetadata {
	out := map[string]imageMetadata{}
	data, err := os.ReadFile(imageMetadataPath(workRoot))
	if err == nil {
		_ = json.Unmarshal(data, &out)
	}
	for id, meta := range out {
		if id == "" {
			delete(out, id)
			continue
		}
		meta.Home = validImageHome(meta.Home)
		out[id] = meta
	}
	return out
}

// pruneImageMetadata bounds both entry count and serialized size, dropping the
// least recently used entries first.
func pruneImageMetadata(entries map[string]imageMetadata, maxEntries, maxBytes int) {
	if len(entries) == 0 {
		return
	}
	removeOldest := func() {
		oldest := ""
		var oldestAt int64
		for id, meta := range entries {
			if oldest == "" || meta.LastUsed < oldestAt || (meta.LastUsed == oldestAt && id < oldest) {
				oldest, oldestAt = id, meta.LastUsed
			}
		}
		if oldest != "" {
			delete(entries, oldest)
		}
	}
	for maxEntries > 0 && len(entries) > maxEntries {
		removeOldest()
	}
	for maxBytes > 0 && len(entries) > 0 {
		data, err := json.Marshal(entries)
		if err != nil || len(data) <= maxBytes {
			return
		}
		removeOldest()
	}
}

func saveImageMetadataFile(workRoot string, entries map[string]imageMetadata) {
	pruneImageMetadata(entries, imageMetadataMaxCount, imageMetadataMaxBytes)
	data, err := json.Marshal(entries)
	if err != nil {
		return
	}
	tmp, err := os.CreateTemp(workRoot, ".image-metadata-*.tmp")
	if err != nil {
		return
	}
	name := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		_ = os.Remove(name)
		return
	}
	if err := tmp.Chmod(0o640); err != nil {
		tmp.Close()
		_ = os.Remove(name)
		return
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(name)
		return
	}
	if err := os.Rename(name, imageMetadataPath(workRoot)); err != nil {
		_ = os.Remove(name)
	}
}

func imageMetadataForRootLocked(workRoot string) map[string]imageMetadata {
	entries, ok := imageMetadataState.roots[workRoot]
	if !ok {
		entries = loadImageMetadataFile(workRoot)
		imageMetadataState.roots[workRoot] = entries
	}
	return entries
}

func lookupImageMetadata(workRoot, id string, now time.Time) (imageMetadata, bool) {
	imageMetadataState.Lock()
	defer imageMetadataState.Unlock()
	entries := imageMetadataForRootLocked(workRoot)
	meta, ok := entries[id]
	if ok {
		meta.LastUsed = now.Unix()
		entries[id] = meta
	}
	return meta, ok
}

func storeImageMetadata(workRoot, id string, meta imageMetadata, now time.Time) {
	imageMetadataState.Lock()
	defer imageMetadataState.Unlock()
	entries := imageMetadataForRootLocked(workRoot)
	meta.LastUsed = now.Unix()
	entries[id] = meta
	pruneImageMetadata(entries, imageMetadataMaxCount, imageMetadataMaxBytes)
	saveImageMetadataFile(workRoot, entries)
}

func validImageHome(home string) string {
	home = strings.TrimSpace(home)
	if !strings.HasPrefix(home, "/home/") || strings.ContainsAny(home, " \t\n\r") {
		return ""
	}
	return home
}

func inspectDockerImage(ctx context.Context, image string) (id, path string, err error) {
	out, err := exec.CommandContext(ctx, "docker", "image", "inspect",
		"--format", "{{.Id}}\n{{range .Config.Env}}{{println .}}{{end}}", image).Output()
	if err != nil {
		return "", "", err
	}
	lines := strings.Split(strings.ReplaceAll(string(out), "\r\n", "\n"), "\n")
	for i, line := range lines {
		if i == 0 {
			id = strings.TrimSpace(line)
			continue
		}
		if v, ok := strings.CutPrefix(line, "PATH="); ok {
			path = v
			break
		}
	}
	return id, path, nil
}

func probeDockerImage(ctx context.Context, image string) (imageProbeResult, error) {
	script := `home=$(awk -F: '$3==1000 {print $6; exit}' /etc/passwd 2>/dev/null || true); printf 'KERN_HOME=%s\n' "$home"; if command -v bash >/dev/null 2>&1; then printf 'KERN_BASH=1\n'; else printf 'KERN_BASH=0\n'; fi`
	out, err := exec.CommandContext(ctx, "docker", "run", "--rm", "--network", "none",
		"--entrypoint", "sh", image, "-c", script).Output()
	if err != nil {
		return imageProbeResult{}, err
	}
	var res imageProbeResult
	for _, line := range strings.Split(string(out), "\n") {
		line = strings.TrimSpace(line)
		if v, ok := strings.CutPrefix(line, "KERN_HOME="); ok {
			res.Home = v
		} else if line == "KERN_BASH=1" {
			res.HasBash = true
		}
	}
	return res, nil
}

// imageUserHome reports the home directory of uid 1000 in the job image's
// /etc/passwd; metadata-cached by image ID like the other image facts.
func (e *executor) imageUserHome(ctx context.Context) string {
	return e.imageMetadata(ctx).Home
}

// imageEnvPath reads the PATH baked into the job image's config env.
// "" when the image declares none or the lookup fails — callers fall back
// to the standard list.
func (e *executor) imageEnvPath(ctx context.Context) string {
	return e.imageMetadata(ctx).Path
}

// imageMetadata resolves the job image's content ID and returns cached PATH,
// uid-1000 home and bash presence. On a cache miss it runs a single throwaway
// probe container and stores the result; subsequent jobs for the same image ID
// skip the probe entirely.
func (e *executor) imageMetadata(ctx context.Context) imageMetadata {
	ref := e.claim.Job.Image
	inspect := e.imageInspectFn
	if inspect == nil {
		inspect = inspectDockerImage
	}
	id, path, err := inspect(ctx, ref)
	if err != nil || id == "" {
		return imageMetadata{Path: path}
	}
	if meta, ok := lookupImageMetadata(e.cfg.WorkRoot, id, time.Now()); ok &&
		(path == "" || meta.Path == path) {
		return meta
	}
	probe := e.imageProbeFn
	if probe == nil {
		probe = probeDockerImage
	}
	res, perr := probe(ctx, ref)
	if perr != nil {
		if e.log != nil {
			e.log.Debug("image metadata probe failed", zap.String("image", ref), zap.Error(perr))
		}
		return imageMetadata{Path: path}
	}
	meta := imageMetadata{Path: path, Home: validImageHome(res.Home), HasBash: res.HasBash}
	storeImageMetadata(e.cfg.WorkRoot, id, meta, time.Now())
	return meta
}
