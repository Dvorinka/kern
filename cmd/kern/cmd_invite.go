package main

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
)

// cmdInvite manages contributor invites (docs/contributor-access.md).
// create/list/revoke run as the maintainer (or their agent); accept runs as
// the invited contributor and needs no prior login.
func (c *cli) cmdInvite(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: kern invite create|list|revoke|accept")
	}
	switch args[0] {
	case "create":
		opts, _ := parseFlags(args[1:], "project", "pr", "github", "profile", "ttl", "expires", "concurrency")
		if err := c.requireAuth(); err != nil {
			return err
		}
		project := first(opts["project"], c.project)
		if project == "" {
			return fmt.Errorf("--project is required")
		}
		body := map[string]any{
			"profile":      opts["profile"],
			"pull_request": atoi(opts["pr"]),
			"github_login": opts["github"],
			"token_ttl":    opts["ttl"],
			"invite_ttl":   opts["expires"],
		}
		if v := opts["concurrency"]; v != "" {
			body["max_concurrent_jobs"] = atoi(v)
		}
		var out struct {
			Invite        inviteRow `json:"invite"`
			URL           string    `json:"url"`
			AcceptCommand string    `json:"accept_command"`
			DeviceFlow    bool      `json:"device_flow"`
		}
		if err := c.api().post(ctx, "/projects/"+url.PathEscape(project)+"/invites", body, &out); err != nil {
			return err
		}
		c.orJSON(out, func() {
			scope := out.Invite.Project
			if out.Invite.PullRequest > 0 {
				scope += fmt.Sprintf(" PR #%d", out.Invite.PullRequest)
			}
			fmt.Printf("invite for @%s (%s, %s), expires %s\n", out.Invite.GitHubLogin, out.Invite.Profile, scope,
				out.Invite.ExpiresAt.Local().Format(time.RFC1123))
			fmt.Printf("send this to them; it only works for GitHub account @%s:\n\n  %s\n\n", out.Invite.GitHubLogin, out.AcceptCommand)
			if !out.DeviceFlow {
				fmt.Fprintln(os.Stderr, "warning: this server has no KERN_GITHUB_CLIENT_ID; the invite cannot be claimed until an admin configures GitHub device flow")
			}
		})
	case "list", "ls":
		opts, _ := parseFlags(args[1:], "project")
		if err := c.requireAuth(); err != nil {
			return err
		}
		project := first(opts["project"], c.project)
		if project == "" {
			return fmt.Errorf("--project is required")
		}
		var out struct {
			Invites []inviteRow `json:"invites"`
		}
		if err := c.api().get(ctx, "/projects/"+url.PathEscape(project)+"/invites", nil, &out); err != nil {
			return err
		}
		c.orJSON(out.Invites, func() {
			rows := make([][]string, 0, len(out.Invites))
			for _, i := range out.Invites {
				pr := "-"
				if i.PullRequest > 0 {
					pr = "#" + strconv.Itoa(i.PullRequest)
				}
				rows = append(rows, []string{i.ID, "@" + i.GitHubLogin, i.Profile, pr, i.State, relT(i.CreatedAt), i.ExpiresAt.Local().Format("2006-01-02 15:04")})
			}
			table([]string{"ID", "GITHUB", "PROFILE", "PR", "STATE", "CREATED", "EXPIRES"}, rows)
		})
	case "revoke":
		opts, pos := parseFlags(args[1:], "project")
		if len(pos) == 0 {
			return fmt.Errorf("usage: kern invite revoke <invite-id> --project S")
		}
		id := pos[0]
		if err := c.requireAuth(); err != nil {
			return err
		}
		project := first(opts["project"], c.project)
		if project == "" {
			return fmt.Errorf("--project is required")
		}
		if err := c.api().del(ctx, "/projects/"+url.PathEscape(project)+"/invites/"+url.PathEscape(id)); err != nil {
			return err
		}
		c.orJSON(map[string]any{"revoked": true, "id": id}, func() {
			fmt.Println("invite revoked; any token it issued is deleted")
		})
	case "accept":
		opts, pos := parseFlags(args[1:], "context")
		if len(pos) == 0 {
			return fmt.Errorf("usage: kern invite accept '<invite URL>' [--context NAME]")
		}
		return c.acceptInvite(ctx, pos[0], opts["context"])
	default:
		return fmt.Errorf("unknown invite subcommand %q — use create, list, revoke or accept", args[0])
	}
	return nil
}

type inviteRow struct {
	ID          string    `json:"id"`
	Project     string    `json:"project"`
	Profile     string    `json:"profile"`
	PullRequest int       `json:"pull_request"`
	GitHubLogin string    `json:"github_login"`
	State       string    `json:"state"`
	ExpiresAt   time.Time `json:"expires_at"`
	CreatedAt   time.Time `json:"created_at"`
}

// parseInviteURL splits https://kern.example/invite/<id>#<secret>.
func parseInviteURL(raw string) (server, id, secret string, err error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Scheme == "" || u.Host == "" {
		return "", "", "", fmt.Errorf("not an invite URL: %q", raw)
	}
	prefix, rest, ok := strings.Cut(u.Path, "/invite/")
	if !ok || rest == "" || strings.Contains(rest, "/") {
		return "", "", "", fmt.Errorf("not an invite URL (want …/invite/<id>#<secret>): %q", raw)
	}
	if u.Fragment == "" {
		return "", "", "", errors.New("the invite URL is missing its #secret part; copy the whole link")
	}
	return u.Scheme + "://" + u.Host + prefix, rest, u.Fragment, nil
}

// acceptInvite proves the invited GitHub account through the device flow
// and saves the issued token as a CLI context.
func (c *cli) acceptInvite(ctx context.Context, raw, ctxName string) error {
	server, id, secret, err := parseInviteURL(raw)
	if err != nil {
		return err
	}
	api := newClient(server, "")
	var start struct {
		DeviceCode      string `json:"device_code"`
		UserCode        string `json:"user_code"`
		VerificationURI string `json:"verification_uri"`
		Interval        int    `json:"interval"`
		ExpiresIn       int    `json:"expires_in"`
		GitHubLogin     string `json:"github_login"`
		Project         string `json:"project"`
		PullRequest     int    `json:"pull_request"`
		Profile         string `json:"profile"`
	}
	if err := api.post(ctx, "/invites/"+url.PathEscape(id)+"/start", map[string]string{"secret": secret}, &start); err != nil {
		return err
	}
	scope := start.Project
	if start.PullRequest > 0 {
		scope += fmt.Sprintf(" PR #%d", start.PullRequest)
	}
	// stderr keeps --json stdout clean for agents that relay the code.
	fmt.Fprintf(os.Stderr, "Invite: %s access to %s on %s, for GitHub account @%s.\n", start.Profile, scope, server, start.GitHubLogin)
	fmt.Fprintf(os.Stderr, "Open %s and enter code %s, signed in as @%s.\n", start.VerificationURI, start.UserCode, start.GitHubLogin)
	if !c.json {
		_ = openBrowser(start.VerificationURI)
	}
	interval := time.Duration(max(start.Interval, 5)) * time.Second
	deadline := time.Now().Add(time.Duration(max(start.ExpiresIn, 60)) * time.Second)
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(interval):
		}
		if time.Now().After(deadline) {
			return errors.New("the GitHub code expired; run kern invite accept again")
		}
		var res struct {
			Status string `json:"status"`
			Token  string `json:"token"`
			Record struct {
				ID     string `json:"id"`
				Prefix string `json:"prefix"`
			} `json:"record"`
		}
		if err := api.post(ctx, "/invites/"+url.PathEscape(id)+"/claim",
			map[string]string{"secret": secret, "device_code": start.DeviceCode}, &res); err != nil {
			return err
		}
		switch {
		case res.Token != "":
			c.server = server
			if ctxName == "" {
				ctxName = start.Project
				if start.PullRequest > 0 {
					ctxName += "-pr-" + strconv.Itoa(start.PullRequest)
				}
			}
			return c.finishLogin(ctxName, res.Token, res.Record.ID, res.Record.Prefix, "@"+start.GitHubLogin, start.Project)
		case res.Status == "slow_down":
			interval += 5 * time.Second
		}
	}
}
