package runner

// Runner-side garbage collection of pulled job images. Images the agent pulled
// are tracked in a small JSON ledger under WorkRoot; a sweep removes entries
// unused for longer than Config.ImageMaxAge. Only images KERN itself recorded
// are touched — never the operator's own images — and a sweep runs only while
// no job is in flight, so an active job's image can never disappear mid-run.

import (
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"go.uber.org/zap"
)

const imageLedgerName = "image-usage.json"

func imageLedgerPath(workRoot string) string {
	return filepath.Join(workRoot, imageLedgerName)
}

// imageLedgerMu serializes ledger read-modify-write across recordImageUse and
// the sweeps — unlocked writers previously lost entries and could leave a
// torn file after a mid-write crash (#373).
var imageLedgerMu sync.Mutex

// writeImageLedger persists via temp+rename so a reader never sees a partial
// file.
func writeImageLedger(workRoot string, ledger map[string]int64) {
	data, err := json.Marshal(ledger)
	if err != nil {
		return
	}
	tmp := imageLedgerPath(workRoot) + ".tmp"
	if err := os.WriteFile(tmp, data, 0o640); err != nil {
		return
	}
	_ = os.Rename(tmp, imageLedgerPath(workRoot))
}

// recordImageUse notes that image was just pulled for a job. Best effort: a
// lost ledger entry only means the image is never GC'd.
func recordImageUse(workRoot, image string) {
	imageLedgerMu.Lock()
	defer imageLedgerMu.Unlock()
	ledger := loadImageLedger(workRoot)
	ledger[image] = time.Now().Unix()
	writeImageLedger(workRoot, ledger)
}

func loadImageLedger(workRoot string) map[string]int64 {
	out := map[string]int64{}
	data, err := os.ReadFile(imageLedgerPath(workRoot))
	if err == nil {
		_ = json.Unmarshal(data, &out)
	}
	return out
}

// imageGCLoop sweeps on an interval and once at startup, skipping periods when
// any job is active. ImageMaxAge <= 0 disables ledger collection;
// JobImageMaxAge <= 0 disables stale in-job-built image collection.
func (a *Agent) imageGCLoop(ctx context.Context) {
	if a.cfg.ImageMaxAge <= 0 && a.cfg.JobImageMaxAge <= 0 {
		return
	}
	a.sweepImages(ctx)
	a.sweepStaleJobImages(ctx)
	t := time.NewTicker(time.Hour)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			a.sweepImages(ctx)
			a.sweepStaleJobImages(ctx)
		}
	}
}

func (a *Agent) sweepImages(ctx context.Context) {
	if a.cfg.ImageMaxAge <= 0 {
		return
	}
	a.sweepImagesOlder(ctx, a.cfg.ImageMaxAge)
}

// dockerImageRow describes one local image returned by `docker images`.
type dockerImageRow struct {
	ID        string
	Ref       string
	CreatedAt time.Time
}

// selectStaleJobImages returns image refs/IDs eligible for idle cleanup:
// older than maxAge, not referenced by any container, not in the runner image
// ledger, not prepulled/warm-pooled, and not KERN/BuildKit infrastructure.
func selectStaleJobImages(rows []dockerImageRow, inUse map[string]bool, protected map[string]bool, cutoff time.Time) []string {
	var drop []string
	seen := map[string]bool{}
	for _, row := range rows {
		if row.ID == "" || row.CreatedAt.IsZero() || !row.CreatedAt.Before(cutoff) {
			continue
		}
		ref := strings.TrimSpace(row.Ref)
		if inUse[row.ID] || (ref != "" && inUse[ref]) {
			continue
		}
		if protected[row.ID] || (ref != "" && protected[ref]) {
			continue
		}
		if isProtectedInfraImage(ref) {
			continue
		}
		target := ref
		if target == "" || strings.Contains(target, "<none>") {
			target = row.ID
		}
		if seen[target] {
			continue
		}
		seen[target] = true
		drop = append(drop, target)
	}
	return drop
}

func isProtectedInfraImage(ref string) bool {
	lower := strings.ToLower(ref)
	return strings.Contains(lower, "moby/buildkit") ||
		strings.Contains(lower, "kern-runner") ||
		strings.Contains(lower, "kern-egress")
}

// parseDockerCreatedAt parses timestamps emitted by `docker images --format {{.CreatedAt}}`.
func parseDockerCreatedAt(raw string) time.Time {
	raw = strings.TrimSpace(raw)
	for _, layout := range []string{
		"2006-01-02 15:04:05 -0700 MST",
		"2006-01-02 15:04:05 -0700 -07",
		"2006-01-02 15:04:05 +0000 UTC",
		time.RFC3339,
	} {
		if t, err := time.Parse(layout, raw); err == nil {
			return t
		}
	}
	return time.Time{}
}

// sweepStaleJobImages prunes in-job-built images not tracked in image-usage.json
// once they exceed JobImageMaxAge while the runner is idle.
func (a *Agent) sweepStaleJobImages(ctx context.Context) {
	if a.cfg.JobImageMaxAge <= 0 || !a.dockerOK() || a.active.Load() > 0 {
		return
	}
	lctx, lcancel := context.WithTimeout(ctx, 30*time.Second)
	psOut, _ := exec.CommandContext(lctx, "docker", "ps", "-a", "--format", "{{.Image}}").Output()
	imgOut, err := exec.CommandContext(lctx, "docker", "images", "--no-trunc", "--format", "{{.ID}}\t{{.Repository}}:{{.Tag}}\t{{.CreatedAt}}").Output()
	lcancel()
	if err != nil {
		return
	}
	inUse := map[string]bool{}
	for _, line := range strings.Split(strings.TrimSpace(string(psOut)), "\n") {
		if line = strings.TrimSpace(line); line != "" {
			inUse[line] = true
		}
	}
	protected := map[string]bool{}
	imageLedgerMu.Lock()
	for img := range loadImageLedger(a.cfg.WorkRoot) {
		protected[img] = true
	}
	imageLedgerMu.Unlock()
	for _, img := range a.cfg.Prepull {
		protected[img] = true
	}
	if a.cfg.WarmPoolImage != "" {
		protected[a.cfg.WarmPoolImage] = true
	}
	var rows []dockerImageRow
	for _, line := range strings.Split(strings.TrimSpace(string(imgOut)), "\n") {
		parts := strings.SplitN(line, "\t", 3)
		if len(parts) != 3 {
			continue
		}
		rows = append(rows, dockerImageRow{
			ID:        strings.TrimSpace(parts[0]),
			Ref:       strings.TrimSpace(parts[1]),
			CreatedAt: parseDockerCreatedAt(parts[2]),
		})
	}
	drop := selectStaleJobImages(rows, inUse, protected, time.Now().Add(-a.cfg.JobImageMaxAge))
	for _, target := range drop {
		if a.active.Load() > 0 {
			return
		}
		rctx, rcancel := context.WithTimeout(ctx, 60*time.Second)
		out, err := exec.CommandContext(rctx, "docker", "rmi", target).CombinedOutput()
		rcancel()
		if err != nil {
			a.log.Debug("job image gc skipped", zap.String("image", target), zap.String("docker", tailStr(string(out), 200)))
			continue
		}
		a.log.Info("job image gc: removed", zap.String("image", target))
	}
}

// sweepImagesOlder removes ledger-tracked images unused for longer than
// maxAge — the same rules as sweepImages but at the caller's horizon.
func (a *Agent) sweepImagesOlder(ctx context.Context, maxAge time.Duration) {
	if a.active.Load() > 0 {
		return // never pull an image out from under a running job
	}
	cutoff := time.Now().Add(-maxAge).Unix()
	imageLedgerMu.Lock()
	ledger := loadImageLedger(a.cfg.WorkRoot)
	imageLedgerMu.Unlock()
	dirty := false
	for image, usedAt := range ledger {
		if usedAt >= cutoff {
			continue
		}
		dirty = true
		ctxCmd, cancel := context.WithTimeout(ctx, 60*time.Second)
		out, err := exec.CommandContext(ctxCmd, "docker", "rmi", image).CombinedOutput()
		cancel()
		if err != nil {
			// Still referenced by a container, or already gone — drop the
			// ledger line for gone images, keep retrying referenced ones.
			ictx, icancel := context.WithTimeout(ctx, 15*time.Second)
			gone := exec.CommandContext(ictx, "docker", "image", "inspect", image).Run() != nil
			icancel()
			if gone {
				delete(ledger, image)
				continue
			}
			a.log.Debug("image gc skipped", zap.String("image", image), zap.String("docker", tailStr(string(out), 200)))
			continue
		}
		a.log.Info("image gc: removed", zap.String("image", image))
		delete(ledger, image)
	}
	if dirty {
		imageLedgerMu.Lock()
		writeImageLedger(a.cfg.WorkRoot, ledger)
		imageLedgerMu.Unlock()
	}
}

// pruneUnusedImages removes every image no container references. The ledger
// only knows images KERN pulled itself; images fetched by steps through the
// mounted docker socket or left behind by in-job docker builds have no
// ledger entry and would otherwise sit until manual cleanup (#412). Critical
// tier only — the caller is already idle-gated, and a queued job simply
// re-pulls what it needs.
func (a *Agent) pruneUnusedImages(ctx context.Context) {
	ctxCmd, cancel := context.WithTimeout(ctx, 5*time.Minute)
	out, err := exec.CommandContext(ctxCmd, "docker", "image", "prune", "-af").CombinedOutput()
	cancel()
	if err != nil {
		a.log.Warn("critical image prune failed", zap.String("docker", tailStr(string(out), 200)))
		return
	}
	a.log.Info("critical image prune", zap.String("out", tailStr(strings.TrimSpace(string(out)), 200)))
}

// --- disk hygiene ---------------------------------------------------------

const (
	diskSweepInterval = 15 * time.Minute
	staleWorkspaceAge = 24 * time.Hour
	legacyCacheDirAge = 7 * 24 * time.Hour
)

// diskGCLoop removes leftover per-job work dirs and, when free space on the
// work-root filesystem drops below Config.DiskMinFreePct, prunes Docker
// reclaimable space. The stale-dir sweep always runs; the Docker prune only
// fires under pressure and only while no job is in flight, so a running job's
// image layers and in-flight build cache are never pulled out from under it.
func (a *Agent) diskGCLoop(ctx context.Context) {
	a.sweepTrash()
	a.sweepWorkspaces()
	a.sweepBoundedCache()
	a.sweepLegacyCacheDirs()
	a.sweepToolcacheIncomplete()
	a.sweepOrphanServices(ctx)
	a.sweepStaleWorkspaceContainers(ctx)
	a.sweepWorkspaceLinks()
	a.pruneDangling(ctx)
	a.sweepBuildx(ctx)
	a.maybePruneDisk(ctx)
	t := time.NewTicker(diskSweepInterval)
	defer t.Stop()
	buildxTicks := 0
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			a.sweepTrash()
			a.sweepWorkspaces()
			a.sweepBoundedCache()
			a.sweepLegacyCacheDirs()
			a.sweepToolcacheIncomplete()
			a.sweepOrphanServices(ctx)
			a.sweepStaleWorkspaceContainers(ctx)
			a.sweepWorkspaceLinks()
			a.pruneDangling(ctx)
			buildxTicks++
			if buildxTicks >= 4 { // hourly alongside 15m disk sweep
				buildxTicks = 0
				a.sweepBuildx(ctx)
			}
			a.maybePruneDisk(ctx)
		case <-a.pruneCh:
			// Reactive reclaim: the claim gate just latched disk pressure —
			// prune now instead of waiting out the 15m interval (#373).
			a.sweepTrash()
			a.maybePruneDisk(ctx)
		}
	}
}

// sweepTrash removes renamed job work roots queued for background deletion.
func (a *Agent) sweepTrash() {
	if a.cfg.WorkRoot == "" {
		return
	}
	root := filepath.Join(a.cfg.WorkRoot, "_trash")
	entries, err := os.ReadDir(root)
	if err != nil {
		return
	}
	for _, e := range entries {
		path := filepath.Join(root, e.Name())
		if err := os.RemoveAll(path); err != nil && a.log != nil {
			a.log.Warn("trash sweep: remove failed", zap.String("path", path), zap.Error(err))
		}
	}
}

// workspaceRef finds a job id stamped into a container label by a step that
// started its own compose stack. Those containers are not named kern-*, so
// the kern-job sweep never sees them, and a runner that dies mid-job never
// comes back to reap them.
var workspaceRef = regexp.MustCompile(`/github/workspaces/([0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12})`)

func workspaceIDsFromLabels(labels string) []string {
	seen := map[string]struct{}{}
	var out []string
	for _, m := range workspaceRef.FindAllStringSubmatch(labels, -1) {
		id := strings.ToLower(m[1])
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		out = append(out, id)
	}
	return out
}

// staleWorkspaceContainer is true when every job id named in the labels is
// gone. A label that names a live job keeps the container.
func staleWorkspaceContainer(labels string, live func(id string) bool) bool {
	ids := workspaceIDsFromLabels(labels)
	if len(ids) == 0 {
		return false
	}
	for _, id := range ids {
		if live(id) {
			return false
		}
	}
	return true
}

// sweepStaleWorkspaceContainers removes compose stacks a job started and
// then abandoned. Live means the job is executing here or its work dir is
// still on disk.
func (a *Agent) sweepStaleWorkspaceContainers(ctx context.Context) {
	out, err := exec.CommandContext(ctx, "docker", "ps", "-a", "--format", "{{.ID}}\t{{.Names}}\t{{.Labels}}").Output()
	if err != nil {
		return
	}
	live := func(id string) bool {
		if a.jobActive(id) {
			return true
		}
		if dirExists(filepath.Join("/github/workspaces", id)) {
			return true
		}
		return a.cfg.WorkRoot != "" && dirExists(filepath.Join(a.cfg.WorkRoot, id))
	}
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		id, rest, ok := strings.Cut(line, "\t")
		if !ok {
			continue
		}
		name, labels, ok := strings.Cut(rest, "\t")
		if !ok || id == "" || !staleWorkspaceContainer(labels, live) {
			continue
		}
		rctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		err := exec.CommandContext(rctx, "docker", "rm", "-f", id).Run()
		cancel()
		if err != nil {
			a.log.Debug("workspace sweep: rm failed", zap.String("name", name), zap.Error(err))
			continue
		}
		a.log.Info("workspace sweep: removed stale container", zap.String("name", name))
	}
}

// sweepOrphanServices removes kern-svc-*/kern-job-* containers and
// kern-svc-* networks left behind when a runner died mid-job: cleanup()
// never ran, the containers are --rm but still running, and they squat
// host ports (postgres:5432 conflicts) and serve stale state to later
// jobs. A resource is live only while its job ID sits in activeJobs —
// one runner per docker host is the documented model (same assumption
// hostPortLocks already makes).
func (a *Agent) sweepOrphanServices(ctx context.Context) {
	// Host executors run services on the native docker daemon too — the
	// same kern-svc-* leak applies; docker-less hosts no-op on the failed
	// docker ps below.
	// No -q: docker ignores --format when --quiet is set and prints bare
	// IDs, which carry no name to match against activeJobs — the sweep
	// would silently never remove anything.
	out, err := exec.CommandContext(ctx, "docker", "ps", "-a", "--filter", "name=kern-", "--format", "{{.ID}}|{{.Names}}").Output()
	if err == nil {
		for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
			id, name, ok := strings.Cut(line, "|")
			name = strings.TrimPrefix(strings.TrimSpace(name), "/")
			if !ok || id == "" || a.jobActive(name) ||
				(!strings.HasPrefix(name, "kern-svc-") && !strings.HasPrefix(name, "kern-job-") &&
					!strings.HasPrefix(name, "kern-egro-") && !strings.HasPrefix(name, "kern-action-")) {
				continue
			}
			rctx, cancel := context.WithTimeout(ctx, 30*time.Second)
			if err := exec.CommandContext(rctx, "docker", "rm", "-f", id).Run(); err == nil {
				a.log.Info("orphan sweep: removed container", zap.String("name", name))
			} else {
				a.log.Debug("orphan sweep: rm failed", zap.String("id", id), zap.Error(err))
			}
			cancel()
		}
	}
	out, err = exec.CommandContext(ctx, "docker", "network", "ls", "--filter", "name=kern-", "--format", "{{.Name}}").Output()
	if err != nil {
		return
	}
	for _, name := range strings.Fields(string(out)) {
		if a.jobActive(name) ||
			(!strings.HasPrefix(name, "kern-svc-") && !strings.HasPrefix(name, "kern-ego-") && !strings.HasPrefix(name, "kern-egro-")) {
			continue
		}
		rctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		if err := exec.CommandContext(rctx, "docker", "network", "rm", name).Run(); err == nil {
			a.log.Info("orphan sweep: removed network", zap.String("name", name))
		}
		cancel()
	}
}

// jobActive reports whether name belongs to a job currently executing on
// this runner. Container names embed the job ID (kern-svc-<id>-<svc>,
// kern-job-<id>-<attempt>); network names end with it (kern-svc-<id>).
func (a *Agent) jobActive(name string) bool {
	active := false
	a.activeJobs.Range(func(k, _ any) bool {
		if id, ok := k.(string); ok && strings.Contains(name, id) {
			active = true
			return false
		}
		return true
	})
	return active
}

// sweepWorkspaceLinks removes /github/workspaces/<job> symlinks whose target
// work dir is gone — residue from jobs whose cleanup() never ran. Live links
// are kept so a running job's docker CLI calls keep resolving.
func (a *Agent) sweepWorkspaceLinks() {
	entries, err := os.ReadDir("/github/workspaces")
	if err != nil {
		return
	}
	for _, e := range entries {
		if e.Type()&os.ModeSymlink == 0 {
			continue
		}
		path := filepath.Join("/github/workspaces", e.Name())
		target, err := os.Readlink(path)
		if err != nil {
			continue
		}
		// Stat the work root, not workspace itself: checkout wipes and
		// recreates workspace mid-job, and a sweep landing in that window
		// must not pull the link from under a live job.
		if _, err := os.Stat(filepath.Dir(target)); err != nil {
			_ = os.Remove(path)
			a.log.Info("workspace link sweep: removed stale link", zap.String("path", path))
		}
	}
}

// pruneDangling drops untagged image layers every sweep while idle —
// cheap, always safe, and keeps disk creep from partial pulls and
// retagged builds from accumulating between pressure events.
func (a *Agent) pruneDangling(ctx context.Context) {
	if !a.dockerOK() || a.active.Load() > 0 {
		return
	}
	pctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	out, err := exec.CommandContext(pctx, "docker", "image", "prune", "-f").CombinedOutput()
	cancel()
	if err != nil {
		a.log.Debug("dangling prune failed", zap.String("docker", tailStr(string(out), 200)))
		return
	}
	if s := strings.TrimSpace(string(out)); s != "" && !strings.Contains(s, "Total reclaimed space: 0B") {
		a.log.Info("dangling prune", zap.String("out", tailStr(s, 200)))
	}
}

// sweepWorkspaces deletes non-underscore directories under WorkRoot older
// than staleWorkspaceAge — residue from jobs whose cleanup() never ran.
// _cache/_node/_cli/_tool/_actions and the image ledger are managed state and
// are never touched.
func (a *Agent) sweepWorkspaces() {
	a.sweepWorkspacesOlderThan(staleWorkspaceAge)
}

// sweepWorkspacesOlderThan is sweepWorkspaces at the caller's horizon —
// critical disk pressure tightens the stale age.
func (a *Agent) sweepWorkspacesOlderThan(age time.Duration) {
	entries, err := os.ReadDir(a.cfg.WorkRoot)
	if err != nil {
		return
	}
	cutoff := time.Now().Add(-age)
	// Never touch a live job's workspace: a long job whose top-level dir mtime
	// drifted past the horizon was previously swept mid-run (#373).
	protected := map[string]bool{}
	a.activeJobs.Range(func(k, _ any) bool {
		protected[sanitizeID(k.(string))] = true
		return true
	})
	for _, e := range entries {
		if !e.IsDir() || strings.HasPrefix(e.Name(), "_") || protected[e.Name()] {
			continue
		}
		info, err := e.Info()
		if err != nil || info.ModTime().After(cutoff) {
			continue
		}
		path := filepath.Join(a.cfg.WorkRoot, e.Name())
		if err := os.RemoveAll(path); err != nil {
			a.log.Warn("workspace sweep: remove failed", zap.String("path", path), zap.Error(err))
			continue
		}
		a.log.Info("workspace sweep: removed stale dir", zap.String("path", path))
	}
}

// sweepBoundedCache enforces Config.CacheMaxBytes on the _cache tree.
// Eviction is by atomic unit, not loose files: removing part of an
// extracted module, installed tool, or action checkout corrupts it — go
// stamps module files with uniformly old mtimes, so file-level eviction
// shredded gomod trees first (missing .go/.s files under intact dirs).
// Every unit is a rebuildable cache entry; a miss just costs a
// re-download or recompile. Skipped while a job is active so an
// in-flight build never loses its warm cache mid-step.
func (a *Agent) sweepBoundedCache() {
	a.sweepBoundedCacheTo(a.cfg.CacheMaxBytes)
}

// sweepBoundedCacheTo is sweepBoundedCache against the caller's floor —
// critical disk pressure evicts to a tighter bound than the daily cap.
func (a *Agent) sweepBoundedCacheTo(limit int64) {
	if limit <= 0 {
		return
	}
	a.sweepCache(func(total int64) int64 {
		if total <= limit {
			return 0
		}
		return total - limit
	}, zap.Int64("cap_bytes", limit))
}

// sweepBoundedCacheForBytes evicts at least need bytes of cache (LRU units)
// to raise free disk space. Used when a claim gate is latched above the base
// cap fraction and the generic cap sweep would free nothing.
func (a *Agent) sweepBoundedCacheForBytes(need int64) {
	if need <= 0 {
		return
	}
	a.sweepCache(func(int64) int64 { return need }, zap.Int64("need_bytes", need))
}

func (a *Agent) sweepCache(evictFor func(total int64) int64, limitField zap.Field) {
	if a.active.Load() > 0 {
		return
	}
	root := filepath.Join(a.cfg.WorkRoot, "_cache")
	type unit struct {
		path string
		dir  bool
		size int64
		mod  time.Time
	}
	units := map[string]*unit{}
	var total int64
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			// _repos mirrors back live job worktrees — evicting one
			// mid-run leaves .git pointers dangling. They are small
			// (blobless bare clones) and correctness-critical, so they
			// sit outside the bound entirely.
			if path == filepath.Join(root, "_repos") {
				return filepath.SkipDir
			}
			// buildx holds the shared builder's metadata: a few KB, but
			// once evicted every privileged job's BUILDX_BUILDER=kern fails
			// with `no builder "kern" found`.
			if path == filepath.Join(root, "buildx") {
				return filepath.SkipDir
			}
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return nil
		}
		upath, udir := cacheEvictionUnit(root, rel)
		u := units[upath]
		if u == nil {
			u = &unit{path: upath, dir: udir}
			units[upath] = u
		}
		u.size += info.Size()
		if info.ModTime().After(u.mod) {
			u.mod = info.ModTime()
		}
		total += info.Size()
		return nil
	})
	if err != nil || total <= 0 {
		return
	}
	need := evictFor(total)
	if need <= 0 {
		return
	}
	list := make([]*unit, 0, len(units))
	for _, u := range units {
		list = append(list, u)
	}
	sort.Slice(list, func(i, j int) bool { return list[i].mod.Before(list[j].mod) })
	var freed int64
	for _, u := range list {
		if freed >= need {
			break
		}
		var err error
		if u.dir {
			err = os.RemoveAll(u.path)
			// toolcache done-markers sit beside the install dir.
			_ = os.Remove(u.path + ".complete")
		} else {
			err = os.Remove(u.path)
		}
		if err != nil {
			continue
		}
		total -= u.size
		freed += u.size
	}
	if freed > 0 {
		a.log.Info("cache bound: evicted oldest entries",
			zap.Int64("freed_bytes", freed), zap.Int64("remaining_bytes", total),
			limitField)
	}
}

// sweepLegacyCacheDirs reclaims <containerCacheDir>.legacy-* directories left
// behind by linkCachePath once they age past legacyCacheDirAge.
func (a *Agent) sweepLegacyCacheDirs() {
	if runtime.GOOS != "linux" || a.active.Load() > 0 {
		return
	}
	sweepLegacyCacheDirsAt(containerCacheDir, legacyCacheDirAge, a.log)
}

func sweepLegacyCacheDirsAt(link string, maxAge time.Duration, log *zap.Logger) {
	matches, err := filepath.Glob(link + ".legacy-*")
	if err != nil {
		return
	}
	cutoff := time.Now().Add(-maxAge)
	prefix := link + ".legacy-"
	for _, path := range matches {
		fi, err := os.Lstat(path)
		if err != nil || !fi.IsDir() {
			continue
		}
		stamp := fi.ModTime()
		if raw, ok := strings.CutPrefix(path, prefix); ok {
			if sec, perr := strconv.ParseInt(raw, 10, 64); perr == nil && sec > 0 {
				stamp = time.Unix(sec, 0)
			}
		}
		if !stamp.Before(cutoff) {
			continue
		}
		if err := os.RemoveAll(path); err != nil {
			if log != nil {
				log.Warn("legacy cache sweep: remove failed", zap.String("path", path), zap.Error(err))
			}
			continue
		}
		if log != nil {
			log.Info("legacy cache sweep: removed stale dir", zap.String("path", path))
		}
	}
}

// sweepToolcacheIncomplete removes _cache/_toolcache/<tool>/<ver> dirs that
// carry no done-marker. A fetch or unpack interrupted mid-install (disk
// pressure, cache GC, container kill) leaves a skeleton that setup-* actions
// still report as cached — observed on ci-runner-906, whose empty
// Java_Temurin-Hotspot_jdk dir failed every setup-java job with
// missing_binary: java until fixed by hand. Idle-gated like the other
// mutating sweeps: an in-flight install is markerless by definition, so the
// sweep must never race a running job.
func (a *Agent) sweepToolcacheIncomplete() {
	if a.active.Load() > 0 {
		return
	}
	root := filepath.Join(a.cfg.WorkRoot, "_cache", "_toolcache")
	tools, err := os.ReadDir(root)
	if err != nil {
		return
	}
	for _, tool := range tools {
		if !tool.IsDir() {
			continue
		}
		tdir := filepath.Join(root, tool.Name())
		vers, err := os.ReadDir(tdir)
		if err != nil {
			continue
		}
		for _, ver := range vers {
			if !ver.IsDir() {
				continue
			}
			vdir := filepath.Join(tdir, ver.Name())
			if toolcacheComplete(vdir) {
				continue
			}
			if err := os.RemoveAll(vdir); err != nil {
				a.log.Warn("toolcache sweep: remove failed", zap.String("path", vdir), zap.Error(err))
				continue
			}
			a.log.Info("toolcache sweep: removed incomplete install", zap.String("path", vdir))
		}
		// A <tool> dir left holding only markerless versions still reads as
		// installed to actions — drop it once nothing complete remains.
		if rest, err := os.ReadDir(tdir); err == nil && len(rest) == 0 {
			if err := os.Remove(tdir); err == nil {
				a.log.Info("toolcache sweep: removed empty tool dir", zap.String("path", tdir))
			}
		}
	}
}

// toolcacheComplete reports whether a <tool>/<ver> install dir carries a
// done-marker: either an arch marker file inside (<ver>/<arch>.complete) or
// the arch-less convention's sibling (<ver>.complete).
func toolcacheComplete(vdir string) bool {
	if _, err := os.Stat(vdir + ".complete"); err == nil {
		return true
	}
	kids, err := os.ReadDir(vdir)
	if err != nil {
		return false
	}
	for _, k := range kids {
		if !k.IsDir() && strings.HasSuffix(k.Name(), ".complete") {
			return true
		}
	}
	return false
}

// cacheEvictionUnit maps a file under the persistent _cache tree to the
// smallest subtree that may be removed atomically. Tree sections return
// their entry dir (dir=true); flat content-addressed sections and loose
// files return the file itself.
//
//   - gomod: <mod>@<ver> extracted trees and per-module @v download dirs
//     are atomic — go assumes an existing module dir is complete.
//   - _toolcache/<tool>/<ver>: install trees; sibling <ver>.complete
//     markers resolve to the same unit.
//   - _actions/<entry>, ms-playwright/<entry>: one checkout/install per
//     direct child.
//   - cargo/registry/src/<index>/<crate>-<ver>: extracted crate trees —
//     cargo re-extracts on a miss. cargo/git/{db,checkouts}/<repo>: one
//     repo per unit. cargo/registry/{cache,index} entries are
//     content-addressed — file-level, a miss is a re-download.
//   - gocache, pnpm-store, gotmp, gopath: content-addressed flat files —
//     a missing entry is a plain cache miss.
//   - unknown sections: direct children evict whole — coarse but always
//     safe; add a case if finer granularity is needed.
func cacheEvictionUnit(root, rel string) (string, bool) {
	parts := strings.Split(rel, string(filepath.Separator))
	if len(parts) == 1 {
		return filepath.Join(root, rel), false
	}
	switch parts[0] {
	case "gomod":
		for i := 1; i < len(parts)-1; i++ {
			if strings.Contains(parts[i], "@") {
				return filepath.Join(append([]string{root}, parts[:i+1]...)...), true
			}
		}
	case "_toolcache":
		if len(parts) >= 3 {
			ver := strings.TrimSuffix(parts[2], ".complete")
			return filepath.Join(root, parts[0], parts[1], ver), true
		}
	case "_actions", "ms-playwright":
		return filepath.Join(root, parts[0], parts[1]), true
	case "cargo":
		// Without a case the whole registry evicts as one multi-GB unit.
		if len(parts) >= 5 && parts[1] == "registry" && parts[2] == "src" {
			return filepath.Join(append([]string{root}, parts[:5]...)...), true
		}
		if len(parts) >= 4 && parts[1] == "git" {
			return filepath.Join(append([]string{root}, parts[:4]...)...), true
		}
		// jarvis: credentials.toml can age out under cap pressure —
		// private-registry users should pass CARGO_REGISTRIES_*_TOKEN.
		return filepath.Join(root, rel), false
	case "gocache", "pnpm-store", "gotmp", "gopath":
	default:
		return filepath.Join(root, parts[0], parts[1]), true
	}
	return filepath.Join(root, rel), false
}

// Critical-tier horizons: under critical pressure the runner reclaims
// harder than the warn tier's docker prune — ledger images unused past a
// day, workspaces older than a couple of hours, and the cache floor
// halves. Everything stays gated on active == 0.
const (
	criticalImageAge     = 24 * time.Hour
	criticalWorkspaceAge = 2 * time.Hour
	criticalTmpAge       = 24 * time.Hour
	warnTmpAge           = 72 * time.Hour
)

// tmpStalePatterns are directory names under the job temp root that are
// safe to delete when stale: test-tool scratch dirs, never workspaces or
// operator paths. Anything not matching stays — especially gha-* and
// kern-job-* trees a live job might still touch.
// #333: go-build* is the Go toolchain's per-invocation scratch — the
// residue the Cloudreve release hit — plus pip/cargo temp trees. The age
// gate keeps an in-flight build's fresh tmp dir safe.
var tmpStalePatterns = []string{"pytest-of-*", "trivy-*", "playwright-*",
	"go-build*", "pip-*", "cargo-*"}

// sweepTmpStale removes aged scratch dirs under os.TempDir() at the
// critical horizon. Co-located runners (GHA fleets, test frameworks)
// leave multi-gigabyte residue in /tmp that docker prune never sees.
func (a *Agent) sweepTmpStale(age time.Duration) {
	root := os.TempDir()
	entries, err := os.ReadDir(root)
	if err != nil {
		return
	}
	cutoff := time.Now().Add(-age)
	for _, e := range entries {
		matched := false
		for _, pat := range tmpStalePatterns {
			if ok, _ := filepath.Match(pat, e.Name()); ok {
				matched = true
				break
			}
		}
		if !matched {
			continue
		}
		info, err := e.Info()
		if err != nil || info.ModTime().After(cutoff) {
			continue
		}
		path := filepath.Join(root, e.Name())
		if err := os.RemoveAll(path); err != nil {
			a.log.Warn("tmp sweep: remove failed", zap.String("path", path), zap.Error(err))
			continue
		}
		a.log.Info("tmp sweep: removed stale scratch dir", zap.String("path", path))
	}
}

func (a *Agent) maybePruneDisk(ctx context.Context) {
	basePct := a.cfg.DiskMinFreePct
	if basePct <= 0 {
		return
	}
	a.sweepTrash()
	pct := basePct
	if a.diskPaused.Load() {
		// Claims stay latched until free climbs to threshold + resume margin;
		// reclaim must use the same target or a runner between the two
		// thresholds never runs the sweep that would let it recover.
		pct += diskClaimResumeMarginPct
	}
	free, total := diskSpaceFn(a.cfg.WorkRoot)
	critical := diskCritical(free, total, a.cfg.DiskCriticalFreePct, a.cfg.DiskCriticalFloorBytes)
	if !diskUnderPressure(free, total, pct) && !critical {
		return
	}
	targetPct := basePct + diskClaimResumeMarginPct
	targetFree := diskFreeTargetBytes(total, targetPct)
	// Docker prunes run whenever a daemon is reachable — host executors with
	// the kern-docker capability share the filesystem and benefit the same
	// (#373). They only touch stopped/unused objects — a running job's
	// containers, images, volumes and networks are in use and skipped by the
	// daemon. Deferring all reclaim to idle was the defect that let jobs die
	// on ENOSPC mid-write: pressure is worst exactly while jobs hold space.
	hasDocker := a.dockerOK()
	if hasDocker {
		a.log.Warn("disk pressure: pruning docker",
			zap.Int64("free_bytes", free), zap.Int64("total_bytes", total),
			zap.Float64("min_free_pct", pct), zap.Bool("critical", critical))
		// Prune both the shared docker-container "kern" buildx builder (via
		// BUILDX_CONFIG) and the default daemon builder to the keep budget.
		a.sweepBuildx(ctx)
		prune := [][]string{
			{"builder", "prune", "-af", "--keep-storage", a.buildxKeep()},
			{"container", "prune", "-f"}, // stopped containers only
			{"image", "prune", "-f"},     // dangling images only; tagged job images stay
			{"network", "prune", "-f"},   // unused networks
		}
		for _, args := range prune {
			ctxCmd, cancel := context.WithTimeout(ctx, 2*time.Minute)
			out, err := exec.CommandContext(ctxCmd, "docker", args...).CombinedOutput()
			cancel()
			if err != nil {
				a.log.Warn("disk prune step failed", zap.Strings("args", args), zap.String("docker", tailStr(string(out), 200)))
				continue
			}
			a.log.Info("disk prune", zap.Strings("args", args), zap.String("out", tailStr(strings.TrimSpace(string(out)), 200)))
		}
		if free2, _ := diskSpaceFn(a.cfg.WorkRoot); free2 > free {
			a.log.Info("disk prune complete",
				zap.Int64("reclaimed_bytes", free2-free),
				zap.Int64("free_before", free), zap.Int64("free_after", free2))
		}
	}
	// Stale workspaces protect active job IDs and aged /tmp scratch is far
	// older than a live step, so both are safe while jobs run. They are the
	// reclaim that still works when a long build keeps active > 0 (otherwise
	// the claim gate can stay latched for the whole build).
	if critical {
		a.sweepWorkspacesOlderThan(criticalWorkspaceAge)
		a.sweepTmpStale(criticalTmpAge)
	} else {
		a.sweepTmpStale(warnTmpAge)
	}
	// Cache eviction and image removal can pull files out from under a live
	// job, so those stay idle-gated. The repeated prune signal from the claim
	// gate retries this immediately after the last job finishes.
	if a.active.Load() > 0 {
		a.log.Warn("disk pressure: jobs active, cache/image reclaim deferred",
			zap.Int64("free_bytes", free), zap.Int64("total_bytes", total),
			zap.Float64("min_free_pct", pct), zap.Bool("critical", critical))
		return
	}
	imagesPruned := false
	if critical {
		a.log.Warn("disk critical: escalating reclaim",
			zap.Int64("free_bytes", free), zap.Int64("total_bytes", total),
			zap.Float64("critical_free_pct", a.cfg.DiskCriticalFreePct),
			zap.Int64("critical_floor_bytes", a.cfg.DiskCriticalFloorBytes))
		if hasDocker {
			a.sweepImagesOlder(ctx, criticalImageAge)
			a.pruneUnusedImages(ctx)
			imagesPruned = true
		}
		a.sweepBoundedCacheTo(a.cfg.CacheMaxBytes / 2)
	} else {
		// Warn tier while idle: a 3/4 cache floor. Image horizons stay at
		// steady state; tightening those on warn pressure would churn hot
		// caches for space docker prune may already recover.
		a.sweepBoundedCacheTo(a.cfg.CacheMaxBytes * 3 / 4)
	}
	// The coarse caps above can free nothing even while a latched claim gate
	// needs threshold + 3 points to resume (e.g. cache already under 3/4 of
	// its cap). Evict just enough cache to hit that target, then prune unused
	// images as the last idle-gated fallback.
	if free2, _ := diskSpaceFn(a.cfg.WorkRoot); free2 < targetFree {
		a.sweepBoundedCacheForBytes(targetFree - free2)
		if free3, _ := diskSpaceFn(a.cfg.WorkRoot); free3 < targetFree && hasDocker && !imagesPruned {
			a.pruneUnusedImages(ctx)
		}
		if free4, _ := diskSpaceFn(a.cfg.WorkRoot); free4 > free {
			a.log.Info("disk pressure reclaim completed",
				zap.Int64("free_before", free), zap.Int64("free_after", free4),
				zap.Int64("target_free", targetFree))
		}
	}
	if a.diskPaused.Load() {
		if freeAfter, totalAfter := diskSpaceFn(a.cfg.WorkRoot); !diskUnderPressure(freeAfter, totalAfter, basePct+diskClaimResumeMarginPct) {
			if a.diskPaused.CompareAndSwap(true, false) {
				a.log.Info("disk pressure cleared after reclaim: resuming claims")
				a.wakeGates()
			}
		}
	}
}

// buildxKeepBytes returns the BuildKit keep-storage bound in bytes, default 8 GiB.
func (a *Agent) buildxKeepBytes() int64 {
	if a.cfg.BuildxKeepBytes > 0 {
		return a.cfg.BuildxKeepBytes
	}
	return 8 << 30
}

// buildxKeep renders the BuildKit keep-storage bound for docker prune.
func (a *Agent) buildxKeep() string {
	return fmt.Sprintf("%d", a.buildxKeepBytes())
}

// buildxPruneCmd constructs the command to prune the shared "kern" buildx
// docker-container builder with the right BUILDX_CONFIG.
func buildxPruneCmd(ctx context.Context, workRoot, keep string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, "docker", "buildx", "prune", "--builder", "kern", "-af", "--keep-storage", keep)
	cmd.Env = append(os.Environ(), "BUILDX_CONFIG="+filepath.Join(cacheDir(workRoot), "buildx"))
	return cmd
}

// sweepBuildx keeps the shared "kern" docker-container BuildKit builder within
// its keep-storage cap. Calling only `docker builder prune` misses the
// docker-container builder completely and allows its state volume to grow
// unchecked until disk exhaustion.
func (a *Agent) sweepBuildx(ctx context.Context) {
	if !a.dockerOK() || a.cfg.WorkRoot == "" {
		return
	}
	if !pathExists(filepath.Join(cacheDir(a.cfg.WorkRoot), "buildx", "instances", "kern")) {
		return
	}
	pctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	out, err := buildxPruneCmd(pctx, a.cfg.WorkRoot, a.buildxKeep()).CombinedOutput()
	if err != nil {
		a.log.Warn("buildx prune failed", zap.String("docker", tailStr(string(out), 200)))
		return
	}
	if s := strings.TrimSpace(string(out)); s != "" && !strings.Contains(s, "Total:\t0B") && !strings.Contains(s, "Total: 0B") {
		a.log.Info("buildx prune", zap.String("out", tailStr(s, 200)))
	}
}

// diskUnderPressure reports whether free space is below pct percent of total.
// pct <= 0 disables the check; total == 0 means statfs failed.
func diskUnderPressure(free, total int64, pct float64) bool {
	return pct > 0 && total > 0 && float64(free)*100 < float64(total)*pct
}

// diskFreeTargetBytes is the byte count that satisfies pct percent free.
// The +1 keeps integer truncation from landing a byte under the strict gate
// comparison in diskUnderPressure.
func diskFreeTargetBytes(total int64, pct float64) int64 {
	if total <= 0 || pct <= 0 {
		return 0
	}
	return int64(float64(total)*pct/100) + 1
}

// diskCritical reports the critical tier: free space below pct percent of
// total OR below the absolute floor, whichever trips first. Either bound
// of zero disables that half.
func diskCritical(free, total int64, pct float64, floor int64) bool {
	if diskUnderPressure(free, total, pct) {
		return true
	}
	return floor > 0 && free < floor
}

// prepullLoop pulls Config.Prepull images at startup and hourly so job image
// pulls hit the local daemon instead of the registry. Best effort: failures
// are retried next tick and never block claiming.
func (a *Agent) prepullLoop(ctx context.Context) {
	a.prepull(ctx)
	t := time.NewTicker(time.Hour)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			a.prepull(ctx)
		}
	}
}

func (a *Agent) prepull(ctx context.Context) {
	for _, image := range a.cfg.Prepull {
		ctxCmd, cancel := context.WithTimeout(ctx, 10*time.Minute)
		out, err := exec.CommandContext(ctxCmd, "docker", "pull", image).CombinedOutput()
		cancel()
		if err != nil {
			a.log.Warn("prepull failed", zap.String("image", image), zap.String("docker", tailStr(string(out), 200)))
			continue
		}
		markImagePulled(image, time.Now())
		recordImageUse(a.cfg.WorkRoot, image)
		a.log.Info("prepull: image ready", zap.String("image", image))
	}
}
