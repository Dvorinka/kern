package main

import (
	"context"
	"fmt"
	"net/url"
)

type flakeRow struct {
	TestName     string  `json:"test_name"`
	JobKey       string  `json:"job_key"`
	Score        float64 `json:"score"`
	FlipRate     float64 `json:"flip_rate"`
	SameSHAFlips int     `json:"same_sha_flips"`
	Failures     int     `json:"failures"`
	Passes       int     `json:"passes"`
	Total        int     `json:"total"`
	LastStatus   string  `json:"last_status"`
	LastSeen     string  `json:"last_seen"`
}

func (c *cli) cmdTests(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: kern tests flakes [--project P]")
	}
	if err := c.requireAuth(); err != nil {
		return err
	}
	sub, rest := args[0], args[1:]
	switch sub {
	case "flakes":
		opts, pos := parseFlags(rest, "project", "days", "threshold")
		project := first(opts["project"], c.project)
		if project == "" && len(pos) > 0 {
			project = pos[0]
		}
		if project == "" {
			return fmt.Errorf("project required — pass --project S or positionally")
		}
		q := url.Values{}
		for _, k := range []string{"days", "threshold"} {
			if opts[k] != "" {
				q.Set(k, opts[k])
			}
		}
		var out struct {
			Flakes     []flakeRow `json:"flakes"`
			WindowDays int        `json:"window_days"`
			Threshold  float64    `json:"threshold"`
		}
		if err := c.api().get(ctx, "/projects/"+url.PathEscape(project)+"/flakes", q, &out); err != nil {
			return err
		}
		c.orJSON(out, func() {
			rows := make([][]string, 0, len(out.Flakes))
			for _, f := range out.Flakes {
				rows = append(rows, []string{
					f.TestName,
					f.JobKey,
					fmt.Sprintf("%.2f", f.Score),
					fmt.Sprintf("%d", f.SameSHAFlips),
					fmt.Sprintf("%d/%d", f.Failures, f.Passes),
					styleStatus(f.LastStatus),
				})
			}
			fmt.Printf("flakes for %s (last %dd, flip-rate > %.2f)\n",
				project, out.WindowDays, out.Threshold)
			table([]string{"TEST", "JOB", "SCORE", "SAME-SHA FLIPS", "FAIL/PASS", "LAST"}, rows)
		})
		return nil
	default:
		return fmt.Errorf("unknown tests subcommand %q (usage: kern tests flakes [--project P])", sub)
	}
}
