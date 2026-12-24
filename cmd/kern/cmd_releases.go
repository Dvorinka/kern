package main

import (
	"context"
	"fmt"
	"net/url"
)

// cmdReleases lists the org's GitHub-release ledger assembled from release
// webhook deliveries. Pass --project for one project, --json for raw rows.
func (c *cli) cmdReleases(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: kern releases list [--project S] [--limit N]")
	}
	if err := c.requireAuth(); err != nil {
		return err
	}
	switch args[0] {
	case "list":
		opts, _ := parseFlags(args[1:], "project", "limit")
		path := "/releases"
		q := url.Values{}
		project := opts["project"]
		if project == "" {
			project = c.project
		}
		if project != "" {
			path = "/projects/" + url.PathEscape(project) + "/releases"
		}
		if v := opts["limit"]; v != "" {
			q.Set("limit", v)
		}
		var out struct {
			Releases []release `json:"releases"`
		}
		if err := c.api().get(ctx, path, q, &out); err != nil {
			return err
		}
		c.orJSON(out.Releases, func() {
			rows := make([][]string, 0, len(out.Releases))
			for _, r := range out.Releases {
				status := "published"
				if r.Draft {
					status = "draft"
				} else if r.Prerelease {
					status = "prerelease"
				}
				run := "-"
				if r.RunID != nil && r.RunNumber > 0 {
					run = fmt.Sprintf("#%d", r.RunNumber)
				}
				when := r.CreatedAt
				if r.PublishedAt != nil {
					when = *r.PublishedAt
				}
				sha := r.SHA
				if len(sha) > 8 {
					sha = sha[:8]
				}
				rows = append(rows, []string{
					shortID(r.ID), r.ProjectSlug, r.Tag, r.Name, sha, status, run, relT(when),
				})
			}
			table([]string{"ID", "PROJECT", "TAG", "NAME", "SHA", "STATUS", "RUN", "PUBLISHED"}, rows)
		})
	default:
		return fmt.Errorf("unknown releases subcommand %q", args[0])
	}
	return nil
}
