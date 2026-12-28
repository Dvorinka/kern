package main

import (
	"context"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/dvorinka/kern/internal/version"
)

// dispVersion renders a version with exactly one leading "v" — stored
// versions already carry it, so naive "v%s" formatting printed "vv0.18.1".
func dispVersion(v string) string {
	v = strings.TrimSpace(v)
	if v == "" {
		return v
	}
	if !strings.HasPrefix(v, "v") {
		v = "v" + v
	}
	return v
}

var versionSkewOnce sync.Once

// warnVersionSkew flags CLI/server drift on major.minor: an old binary
// against a newer /api/v1 fails confusingly (404s, ignored fields), so say
// so on stderr. Patch drift and dev builds stay quiet. Emitted at most once
// per process so --watch doesn't spam stderr every 3s.
func warnVersionSkew(server string) {
	core := func(v string) string {
		v = strings.TrimPrefix(strings.TrimSpace(v), "v")
		if i := strings.IndexByte(v, '-'); i >= 0 {
			v = v[:i]
		}
		parts := strings.SplitN(v, ".", 3)
		if len(parts) < 2 {
			return v
		}
		return parts[0] + "." + parts[1]
	}
	client, srv := core(version.Version), core(server)
	if client == "" || client == "dev" || srv == "" || srv == "dev" || client == srv {
		return
	}
	versionSkewOnce.Do(func() {
		fmt.Fprintf(os.Stderr, "kern: warning: CLI %s vs server %s — some commands may not work; upgrade the CLI\n",
			dispVersion(version.Version), dispVersion(server))
	})
}

// cmdStatus prints the control-plane dashboard: api meta, queue depth, and
// runner counts. --watch refreshes every few seconds until Ctrl-C.
func (c *cli) cmdStatus(ctx context.Context, args []string) error {
	watch := false
	for _, a := range args {
		switch a {
		case "--watch", "-w":
			watch = true
		default:
			return fmt.Errorf("usage: kern status [--watch]")
		}
	}
	if err := c.requireAuth(); err != nil {
		return err
	}
	for {
		if err := c.printStatus(ctx, watch); err != nil {
			return err
		}
		if !watch {
			return nil
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(3 * time.Second):
		}
	}
}

func (c *cli) printStatus(ctx context.Context, ndjson bool) error {
	var meta struct {
		Name    string `json:"name"`
		Version string `json:"version"`
		Env     string `json:"env"`
	}
	if err := c.api().get(ctx, "/meta", nil, &meta); err != nil {
		return err
	}
	warnVersionSkew(meta.Version)
	var ov struct {
		UnmatchedQueued int64 `json:"unmatched_queued"`
		Overview        struct {
			RunsTotal     int64      `json:"runs_total"`
			RunsSuccess   int64      `json:"runs_success"`
			RunsFailure   int64      `json:"runs_failure"`
			RunsActive    int64      `json:"runs_active"`
			JobsQueued    int64      `json:"jobs_queued"`
			JobsRunning   int64      `json:"jobs_running"`
			RunnersOnline int64      `json:"runners_online"`
			RunnersTotal  int64      `json:"runners_total"`
			LastRunAt     *time.Time `json:"last_run_at"`
		} `json:"overview"`
	}
	if err := c.api().get(ctx, "/overview", nil, &ov); err != nil {
		return err
	}
	var fleet struct {
		Runners []runnerRow `json:"runners"`
	}
	if err := c.api().get(ctx, "/runners", nil, &fleet); err != nil {
		return err
	}
	var qsum *queueSummaryView
	if sum, qerr := c.fetchQueueSummary(ctx, ""); qerr == nil {
		qsum = &sum
	}
	o := ov.Overview
	online, draining, offline := 0, 0, 0
	var lastBeat *time.Time
	for _, r := range fleet.Runners {
		switch {
		case r.Draining:
			draining++
		case r.Status == "online":
			online++
		default:
			offline++
		}
		if r.LastHeartbeatAt != nil && (lastBeat == nil || r.LastHeartbeatAt.After(*lastBeat)) {
			lastBeat = r.LastHeartbeatAt
		}
	}
	if c.json {
		payload := map[string]any{
			"server": c.server, "version": meta.Version, "env": meta.Env,
			"runs_active": o.RunsActive, "jobs_queued": o.JobsQueued,
			"jobs_running": o.JobsRunning, "runners_online": online,
			"unmatched_queued": ov.UnmatchedQueued,
			"runners_draining": draining, "runners_offline": offline,
			"runners_total": o.RunnersTotal, "last_heartbeat": lastBeat,
			"last_run": o.LastRunAt,
		}
		if qsum != nil {
			payload["queue"] = qsum
		}
		if ndjson {
			printNDJSON(payload)
		} else {
			printJSON(payload)
		}
		return nil
	}
	fmt.Printf("%s %s · %s · %s\n", meta.Name, meta.Version, meta.Env, c.server)
	fmt.Printf("runs:    %d active · %d total (%d ok, %d failed)\n", o.RunsActive, o.RunsTotal, o.RunsSuccess, o.RunsFailure)
	fmt.Printf("queue:   %d queued · %d running", o.JobsQueued, o.JobsRunning)
	if qsum != nil {
		fmt.Printf(" · %d active runs · %d stuck · %d unmatched",
			qsum.Totals.ActiveRuns, len(qsum.Stuck), qsum.UnmatchedQueued)
		if qsum.Runners.ClaimsPaused > 0 {
			fmt.Printf(" · %d runner(s) claims-paused", qsum.Runners.ClaimsPaused)
		}
	} else if ov.UnmatchedQueued > 0 {
		fmt.Printf(" · %d unmatched (no runner)", ov.UnmatchedQueued)
	}
	fmt.Println()
	fmt.Printf("runners: %d online · %d draining · %d offline (of %d) · last beat %s\n",
		online, draining, offline, o.RunnersTotal, rel(lastBeat))
	fmt.Printf("last run: %s\n", rel(o.LastRunAt))
	return nil
}
