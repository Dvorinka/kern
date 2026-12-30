package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// cmdInvite manages contributor invites (docs/contributor-access.md).
// create/list/revoke run as the maintainer (or their agent); accept runs as
// the invited contributor and needs no prior login.
func (c *cli) cmdInvite(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: kern invite create|list|revoke|accept|claim")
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
		opts, pos := parseFlagsEx(args[1:], []string{"yes", "dry-run"}, "project")
		if len(pos) == 0 {
			return fmt.Errorf("usage: kern invite revoke <invite-id> --project S [--yes]")
		}
		id := pos[0]
		if err := c.requireAuth(); err != nil {
			return err
		}
		project := first(opts["project"], c.project)
		if project == "" {
			return fmt.Errorf("--project is required")
		}
		proceed, gerr := c.destructiveGate(opts, "revoke invite "+id+" on "+project, map[string]any{"action": "invite.revoke", "id": id, "project": project})
		if gerr != nil || !proceed {
			return gerr
		}
		if err := c.api().del(ctx, "/projects/"+url.PathEscape(project)+"/invites/"+url.PathEscape(id)); err != nil {
			return err
		}
		c.orJSON(map[string]any{"revoked": true, "id": id}, func() {
			fmt.Println("invite revoked; any token it issued is deleted")
		})
	case "accept":
		opts, pos := parseFlagsEx(args[1:], []string{"no-wait"}, "context")
		if len(pos) == 0 {
			return fmt.Errorf("usage: kern invite accept '<invite URL>' [--context NAME] [--no-wait]")
		}
		return c.acceptInviteMode(ctx, pos[0], opts["context"], opts["no-wait"] == "true", false)
	case "claim":
		opts, pos := parseFlags(args[1:], "context")
		if len(pos) == 0 {
			return fmt.Errorf("usage: kern invite claim '<invite URL>' [--context NAME]")
		}
		return c.acceptInviteMode(ctx, pos[0], opts["context"], false, true)
	default:
		return fmt.Errorf("unknown invite subcommand %q — use create, list, revoke, accept or claim", args[0])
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

// invitePollFloor keeps device-flow polling polite in production; tests lower
// it to exercise pending/claim transitions without waiting seconds.
var invitePollFloor = 5 * time.Second

// invitePending is a started-but-unclaimed device flow, persisted next to
// the CLI config (0600 — it carries the invite secret and device code) so an
// interrupted accept can resume polling with the same device code instead of
// starting a new one. One slot: the last started invite wins.
type invitePending struct {
	Server          string    `json:"server"`
	ID              string    `json:"id"`
	Secret          string    `json:"secret"`
	DeviceCode      string    `json:"device_code"`
	UserCode        string    `json:"user_code"`
	VerificationURI string    `json:"verification_uri"`
	Interval        int       `json:"interval"`
	ExpiresAt       time.Time `json:"expires_at"`
	GitHubLogin     string    `json:"github_login"`
	Project         string    `json:"project"`
	PullRequest     int       `json:"pull_request"`
	Profile         string    `json:"profile"`
	Context         string    `json:"context,omitempty"`
}

func invitePendingPath() string {
	return filepath.Join(filepath.Dir(configPath()), "invite-pending.json")
}

func loadInvitePending(server, id, secret string) (invitePending, bool) {
	data, err := os.ReadFile(invitePendingPath())
	if err != nil {
		return invitePending{}, false
	}
	var p invitePending
	if json.Unmarshal(data, &p) != nil || p.Server != server || p.ID != id || p.Secret != secret || p.DeviceCode == "" {
		return invitePending{}, false
	}
	return p, true
}

func saveInvitePending(p invitePending) error {
	path := invitePendingPath()
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		return err
	}
	data, err := json.Marshal(p)
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(data, '\n'), 0o600)
}

func clearInvitePending() {
	_ = os.Remove(invitePendingPath())
}

// acceptInvite proves the invited GitHub account through the device flow
// and saves the issued token as a CLI context.
func (c *cli) acceptInvite(ctx context.Context, raw, ctxName string) error {
	return c.acceptInviteMode(ctx, raw, ctxName, false, false)
}

// acceptInviteMode is acceptInvite with the resumable split: noWait starts
// the flow, persists it and exits; resumeOnly (invite claim) requires a
// persisted flow and polls it to completion. Plain accept resumes a live
// persisted flow for the same invite instead of starting a new one.
func (c *cli) acceptInviteMode(ctx context.Context, raw, ctxName string, noWait, resumeOnly bool) error {
	server, id, secret, err := parseInviteURL(raw)
	if err != nil {
		return err
	}
	api := newClient(server, "")
	pending, resumed := loadInvitePending(server, id, secret)
	if resumed && time.Now().After(pending.ExpiresAt) {
		clearInvitePending()
		resumed = false
	}
	if resumeOnly && !resumed {
		return errors.New("no pending invite flow to claim — run `kern invite accept '<invite URL>' --no-wait` first")
	}
	if !resumed {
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
		pending = invitePending{
			Server: server, ID: id, Secret: secret, DeviceCode: start.DeviceCode,
			UserCode: start.UserCode, VerificationURI: start.VerificationURI, Interval: start.Interval,
			ExpiresAt:   time.Now().Add(time.Duration(max(start.ExpiresIn, 60)) * time.Second),
			GitHubLogin: start.GitHubLogin, Project: start.Project, PullRequest: start.PullRequest,
			Profile: start.Profile, Context: ctxName,
		}
		if err := saveInvitePending(pending); err != nil {
			return fmt.Errorf("save pending invite state: %w", err)
		}
	}
	if ctxName == "" {
		ctxName = pending.Context
	}
	scope := pending.Project
	if pending.PullRequest > 0 {
		scope += fmt.Sprintf(" PR #%d", pending.PullRequest)
	}
	// stderr keeps --json stdout clean for agents that relay the code.
	if resumed {
		fmt.Fprintf(os.Stderr, "Resuming pending invite approval (%s).\n", pending.ExpiresAt.Local().Format(time.RFC1123))
	}
	fmt.Fprintf(os.Stderr, "Invite: %s access to %s on %s, for GitHub account @%s.\n", pending.Profile, scope, server, pending.GitHubLogin)
	fmt.Fprintf(os.Stderr, "Open %s and enter code %s, signed in as @%s.\n", pending.VerificationURI, pending.UserCode, pending.GitHubLogin)
	if noWait {
		fmt.Fprintf(os.Stderr, "Waiting skipped; after approval run: kern invite claim '%s'\n", raw)
		return nil
	}
	if !c.json && !resumed {
		_ = openBrowser(pending.VerificationURI)
	}
	interval := max(time.Duration(pending.Interval)*time.Second, invitePollFloor)
	for {
		select {
		case <-ctx.Done():
			return fmt.Errorf("%w — the pending approval is saved; re-run `kern invite claim '%s'` to resume", ctx.Err(), raw)
		case <-time.After(interval):
		}
		if time.Now().After(pending.ExpiresAt) {
			clearInvitePending()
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
			map[string]string{"secret": secret, "device_code": pending.DeviceCode}, &res); err != nil {
			return err
		}
		switch {
		case res.Token != "":
			clearInvitePending()
			c.server = server
			if ctxName == "" {
				ctxName = pending.Project
				if pending.PullRequest > 0 {
					ctxName += "-pr-" + strconv.Itoa(pending.PullRequest)
				}
			}
			return c.finishLogin(ctxName, res.Token, res.Record.ID, res.Record.Prefix, "@"+pending.GitHubLogin, pending.Project)
		case res.Status == "slow_down":
			interval += 5 * time.Second
		}
	}
}
