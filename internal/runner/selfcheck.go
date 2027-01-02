package runner

// Runner-side self-check: periodic diagnostics for the failure modes that
// otherwise only show up as cryptic job errors — broken git mirrors, stale
// job workspaces, unwritable cache, and broken warm-pool slots. Findings ride
// the heartbeat capabilities JSON so `kern doctor` can surface them.

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"go.uber.org/zap"
)

type selfCheckReport struct {
	Issues          []string
	StaleWorkspaces int
	BrokenMirrors   int
	WarmPoolIdle    int
}

func applySelfCheck(caps *Capabilities, rep selfCheckReport) {
	caps.SelfCheck = rep.Issues
	caps.StaleWorkspaces = rep.StaleWorkspaces
	caps.BrokenMirrors = rep.BrokenMirrors
	caps.WarmPoolIdle = rep.WarmPoolIdle
}

func (a *Agent) selfCheckLoop(ctx context.Context) {
	run := func() {
		rep := a.selfCheck(ctx)
		a.selfCheckPtr.Store(&rep)
		if p := a.capsPtr.Load(); p != nil {
			cp := *p
			applySelfCheck(&cp, rep)
			a.capsPtr.Store(&cp)
		}
		if len(rep.Issues) > 0 {
			a.log.Warn("runner self-check found issues", zap.Strings("issues", rep.Issues))
		} else if a.log != nil {
			a.log.Debug("runner self-check ok")
		}
	}
	run()
	ticker := time.NewTicker(5 * time.Minute)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			run()
		}
	}
}

// selfCheck inspects local runner state without mutating it. It is bounded
// and safe to run on a timer.
func (a *Agent) selfCheck(ctx context.Context) selfCheckReport {
	var rep selfCheckReport
	if a.cfg.WorkRoot == "" {
		return rep
	}
	if fi, err := os.Stat(a.cfg.WorkRoot); err != nil {
		rep.Issues = append(rep.Issues, "work root missing: "+err.Error())
		return rep
	} else if !fi.IsDir() {
		rep.Issues = append(rep.Issues, "work root is not a directory: "+a.cfg.WorkRoot)
		return rep
	}
	cache := cacheDir(a.cfg.WorkRoot)
	if fi, err := os.Stat(cache); err != nil {
		rep.Issues = append(rep.Issues, "cache dir missing: "+err.Error())
	} else if !fi.IsDir() {
		rep.Issues = append(rep.Issues, "cache path is not a directory: "+cache)
	} else if f, err := os.CreateTemp(cache, ".kern-selfcheck-*"); err != nil {
		rep.Issues = append(rep.Issues, "cache dir not writable: "+err.Error())
	} else {
		name := f.Name()
		_ = f.Close()
		_ = os.Remove(name)
	}
	rep.StaleWorkspaces = a.countStaleWorkspaces()
	if rep.StaleWorkspaces > 0 {
		rep.Issues = append(rep.Issues, fmt.Sprintf("%d stale job workspace(s) under %s older than %s", rep.StaleWorkspaces, a.cfg.WorkRoot, staleWorkspaceAge))
	}
	rep.BrokenMirrors = a.checkMirrors(ctx)
	if rep.BrokenMirrors > 0 {
		rep.Issues = append(rep.Issues, fmt.Sprintf("%d broken git mirror(s) under %s/_repos (delete them to re-clone; jobs retry direct clone)", rep.BrokenMirrors, cache))
	}
	if a.warmPool != nil {
		a.warmPool.mu.Lock()
		idle := append([]*warmContainer(nil), a.warmPool.idle...)
		lastErr := a.warmPool.lastErr
		closed := a.warmPool.closed
		a.warmPool.mu.Unlock()
		rep.WarmPoolIdle = len(idle)
		if !closed && lastErr != "" {
			rep.Issues = append(rep.Issues, "warm pool refill failed: "+lastErr)
		}
		for _, c := range idle {
			if !dirExists(filepath.Join(c.workRoot, "workspace")) {
				rep.Issues = append(rep.Issues, "warm pool slot "+c.name+" missing workspace dir")
			}
		}
	}
	return rep
}

func (a *Agent) countStaleWorkspaces() int {
	entries, err := os.ReadDir(a.cfg.WorkRoot)
	if err != nil {
		return 0
	}
	protected := map[string]bool{}
	a.activeJobs.Range(func(k, _ any) bool {
		if id, ok := k.(string); ok {
			protected[sanitizeID(id)] = true
		}
		return true
	})
	cutoff := time.Now().Add(-staleWorkspaceAge)
	n := 0
	for _, e := range entries {
		if !e.IsDir() || strings.HasPrefix(e.Name(), "_") || protected[e.Name()] {
			continue
		}
		info, err := e.Info()
		if err == nil && info.ModTime().Before(cutoff) {
			n++
		}
	}
	return n
}

func (a *Agent) checkMirrors(ctx context.Context) int {
	root := filepath.Join(cacheDir(a.cfg.WorkRoot), "_repos")
	entries, err := os.ReadDir(root)
	if err != nil {
		return 0
	}
	broken := 0
	for _, e := range entries {
		if !e.IsDir() || !strings.HasSuffix(e.Name(), ".git") {
			continue
		}
		mirror := filepath.Join(root, e.Name())
		if _, err := os.Stat(filepath.Join(mirror, "config")); err != nil {
			broken++
			continue
		}
		mctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		out, err := exec.CommandContext(mctx, "git", "-C", mirror, "rev-parse", "--is-bare-repository").CombinedOutput()
		cancel()
		if err != nil || strings.TrimSpace(string(out)) != "true" {
			broken++
		}
	}
	return broken
}
