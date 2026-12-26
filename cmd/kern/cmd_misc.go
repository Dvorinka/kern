package main

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

func (c *cli) destructiveGate(opts map[string]string, action string, preview any) (bool, error) {
	if opts["dry-run"] == "true" {
		c.orJSON(preview, func() {
			fmt.Printf("dry-run: would %s (no change made)\n", action)
		})
		return false, nil
	}
	if opts["yes"] != "true" {
		return false, fmt.Errorf("%s is destructive - preview with --dry-run, then re-run with --yes", action)
	}
	return true, nil
}

func (c *cli) cmdOrgs(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: kern orgs list | create --slug S --name N")
	}
	if err := c.requireAuth(); err != nil {
		return err
	}
	switch args[0] {
	case "list":
		var out struct {
			Orgs []struct {
				ID     string `json:"id"`
				Slug   string `json:"slug"`
				Name   string `json:"name"`
				Role   string `json:"role"`
				Active bool   `json:"active"`
			} `json:"orgs"`
		}
		if err := c.api().get(ctx, "/orgs", nil, &out); err != nil {
			return err
		}
		c.orJSON(out.Orgs, func() {
			rows := make([][]string, 0, len(out.Orgs))
			for _, o := range out.Orgs {
				active := ""
				if o.Active {
					active = "*"
				}
				rows = append(rows, []string{active, o.Slug, o.Name, o.Role, o.ID})
			}
			table([]string{"", "SLUG", "NAME", "ROLE", "ID"}, rows)
		})
	case "create":
		opts, _ := parseFlags(args[1:], "slug", "name")
		if opts["name"] == "" {
			return fmt.Errorf("--name is required")
		}
		var out map[string]any
		if err := c.api().post(ctx, "/orgs", map[string]any{"slug": opts["slug"], "name": opts["name"]}, &out); err != nil {
			return err
		}
		c.orJSON(out, func() { fmt.Println("organization created") })
	default:
		return fmt.Errorf("unknown orgs subcommand %q - try `kern orgs list`", args[0])
	}
	return nil
}

func (c *cli) cmdMembers(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: kern members list|create|update|delete")
	}
	if err := c.requireAuth(); err != nil {
		return err
	}
	sub, rest := args[0], args[1:]
	switch sub {
	case "list":
		var out struct {
			Members []struct {
				ID    string `json:"id"`
				Email string `json:"email"`
				Name  string `json:"name"`
				Role  string `json:"role"`
			} `json:"members"`
		}
		if err := c.api().get(ctx, "/members", nil, &out); err != nil {
			return err
		}
		c.orJSON(out.Members, func() {
			rows := make([][]string, 0, len(out.Members))
			for _, m := range out.Members {
				rows = append(rows, []string{m.Email, m.Name, m.Role, m.ID})
			}
			table([]string{"EMAIL", "NAME", "ROLE", "ID"}, rows)
		})
	case "create":
		opts, _ := parseFlags(rest, "email", "name", "password", "role")
		if opts["email"] == "" || opts["role"] == "" {
			return fmt.Errorf("usage: kern members create --email E --name N --role member|admin|owner (password prompts on stdin; omit --password)")
		}
		password := opts["password"]
		if password == "" {
			pw, err := readPassword("member password: ")
			if err != nil {
				return err
			}
			password = pw
		}
		var out map[string]any
		body := map[string]any{
			"email": opts["email"], "name": opts["name"], "password": password, "role": opts["role"],
		}
		if err := c.api().post(ctx, "/members", body, &out); err != nil {
			return err
		}
		if c.json {
			printJSON(out)
		} else {
			fmt.Println("member created")
		}
	case "update":
		id, err := strarg(rest, 0, "member id")
		if err != nil {
			return err
		}
		opts, _ := parseFlags(rest[1:], "role")
		if opts["role"] == "" {
			return fmt.Errorf("--role is required (member|admin|owner)")
		}
		if err := c.api().patch(ctx, "/members/"+id, map[string]any{"role": opts["role"]}, nil); err != nil {
			return err
		}
		c.orJSON(map[string]any{"updated": true, "id": id, "role": opts["role"]}, func() {
			fmt.Println("member", id, "role ->", opts["role"])
		})
	case "delete":
		id, err := strarg(rest, 0, "member id")
		if err != nil {
			return err
		}
		opts, _ := parseFlagsEx(rest[1:], []string{"yes", "dry-run"})
		proceed, gerr := c.destructiveGate(opts, "delete member "+id, map[string]any{"action": "member.delete", "id": id})
		if gerr != nil || !proceed {
			return gerr
		}
		if err := c.api().del(ctx, "/members/"+id); err != nil {
			return err
		}
		c.orJSON(map[string]any{"deleted": true, "id": id}, func() { fmt.Println("member", id, "removed") })
	default:
		return fmt.Errorf("unknown members subcommand %q - try list|create|update|delete", sub)
	}
	return nil
}

func (c *cli) cmdSessions(ctx context.Context, args []string) error {
	if len(args) == 0 || args[0] == "list" || args[0] == "ls" {
		if err := c.requireAuth(); err != nil {
			return err
		}
		var out struct {
			Sessions []struct {
				ID        string     `json:"id"`
				CreatedAt time.Time  `json:"created_at"`
				ExpiresAt time.Time  `json:"expires_at"`
				LastSeen  *time.Time `json:"last_seen_at"`
				Current   bool       `json:"current"`
			} `json:"sessions"`
		}
		if err := c.api().get(ctx, "/auth/sessions", nil, &out); err != nil {
			return err
		}
		c.orJSON(out.Sessions, func() {
			rows := make([][]string, 0, len(out.Sessions))
			for _, s := range out.Sessions {
				cur := ""
				if s.Current {
					cur = "*"
				}
				rows = append(rows, []string{cur, shortID(s.ID), s.CreatedAt.Format(time.RFC3339), s.ExpiresAt.Format(time.RFC3339)})
			}
			table([]string{"", "ID", "CREATED", "EXPIRES"}, rows)
		})
		return nil
	}
	if err := c.requireAuth(); err != nil {
		return err
	}
	switch args[0] {
	case "revoke":
		id, err := strarg(args, 1, "session id")
		if err != nil {
			return err
		}
		opts, _ := parseFlagsEx(args[2:], []string{"yes", "dry-run"})
		proceed, gerr := c.destructiveGate(opts, "revoke session "+id, map[string]any{"action": "session.revoke", "id": id})
		if gerr != nil || !proceed {
			return gerr
		}
		if err := c.api().del(ctx, "/auth/sessions/"+url.PathEscape(id)); err != nil {
			return err
		}
		c.orJSON(map[string]any{"revoked": true, "id": id}, func() { fmt.Println("session", id, "revoked") })
	case "revoke-others":
		opts, _ := parseFlagsEx(args[1:], []string{"yes", "dry-run"})
		proceed, gerr := c.destructiveGate(opts, "revoke all other browser sessions", map[string]any{"action": "session.revoke-others"})
		if gerr != nil || !proceed {
			return gerr
		}
		var out struct {
			Revoked int `json:"revoked"`
		}
		if err := c.api().post(ctx, "/auth/sessions/revoke-others", map[string]any{}, &out); err != nil {
			return err
		}
		c.orJSON(out, func() { fmt.Printf("%d other session(s) revoked\n", out.Revoked) })
	default:
		return fmt.Errorf("unknown sessions subcommand %q - try list|revoke|revoke-others", args[0])
	}
	return nil
}

func (c *cli) cmdAudit(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: kern audit list [--limit N] | export [--from T --to T] [--out FILE]")
	}
	if err := c.requireAuth(); err != nil {
		return err
	}
	switch args[0] {
	case "list":
		opts, _ := parseFlags(args[1:], "limit")
		q := url.Values{}
		if opts["limit"] != "" {
			q.Set("limit", opts["limit"])
		}
		var out struct {
			Events []map[string]any `json:"events"`
		}
		if err := c.api().get(ctx, "/audit", q, &out); err != nil {
			return err
		}
		c.orJSON(out.Events, func() {
			rows := make([][]string, 0, len(out.Events))
			for _, e := range out.Events {
				meta := ""
				if raw, ok := e["metadata"].(map[string]any); ok {
					if id, ok := raw["token_id"]; ok {
						meta = "token=" + fmt.Sprint(id)
					}
				}
				rows = append(rows, []string{fmt.Sprint(e["created_at"]), fmt.Sprint(e["action"]),
					fmt.Sprint(e["target"]), fmt.Sprint(e["actor"]), meta})
			}
			table([]string{"WHEN", "ACTION", "TARGET", "ACTOR", "META"}, rows)
		})
	case "export":
		opts, _ := parseFlags(args[1:], "from", "to", "out")
		q := url.Values{}
		if v := opts["from"]; v != "" {
			q.Set("from", v)
		}
		if v := opts["to"]; v != "" {
			q.Set("to", v)
		}
		path := "/audit/export"
		if enc := q.Encode(); enc != "" {
			path += "?" + enc
		}
		var w io.Writer = os.Stdout
		var fh *os.File
		if outPath := opts["out"]; outPath != "" && outPath != "-" {
			f, err := os.Create(outPath)
			if err != nil {
				return err
			}
			defer f.Close()
			fh = f
			w = f
		}
		if err := c.api().download(ctx, path, w); err != nil {
			if fh != nil {
				os.Remove(fh.Name())
			}
			return err
		}
		if !c.json && fh != nil {
			fmt.Println("audit trail saved to", fh.Name())
		}
	default:
		return fmt.Errorf("unknown audit subcommand %q - try list|export", args[0])
	}
	return nil
}

func (c *cli) cmdDeliveries(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: kern deliveries webhooks|webhook <id>|notifications")
	}
	if err := c.requireAuth(); err != nil {
		return err
	}
	switch args[0] {
	case "webhooks":
		opts, _ := parseFlags(args[1:], "status", "event", "limit")
		q := url.Values{}
		for _, k := range []string{"status", "event", "limit"} {
			if v := opts[k]; v != "" {
				q.Set(k, v)
			}
		}
		var out map[string]any
		if err := c.api().get(ctx, "/webhooks/deliveries", q, &out); err != nil {
			return err
		}
		c.orJSON(out, func() {
			rows := [][]string{}
			if list, ok := out["deliveries"].([]any); ok {
				for _, raw := range list {
					if m, ok := raw.(map[string]any); ok {
						rows = append(rows, []string{shortID(fmt.Sprint(m["id"])), fmt.Sprint(m["event"]),
							fmt.Sprint(m["status"]), fmt.Sprint(m["error"]), fmt.Sprint(m["received_at"])})
					}
				}
			}
			table([]string{"ID", "EVENT", "STATUS", "ERROR", "RECEIVED"}, rows)
		})
	case "webhook":
		id, err := strarg(args, 1, "webhook delivery id")
		if err != nil {
			return err
		}
		var out map[string]any
		if err := c.api().get(ctx, "/webhooks/deliveries/"+url.PathEscape(id), nil, &out); err != nil {
			return err
		}
		c.orJSON(out, func() {
			if d, ok := out["delivery"].(map[string]any); ok {
				fmt.Printf("delivery %v event=%v status=%v\n", d["id"], d["event"], d["status"])
				return
			}
			fmt.Println("webhook delivery fetched")
		})
	case "notifications":
		opts, _ := parseFlags(args[1:], "limit")
		q := url.Values{}
		if opts["limit"] != "" {
			q.Set("limit", opts["limit"])
		}
		var out map[string]any
		if err := c.api().get(ctx, "/notifications/deliveries", q, &out); err != nil {
			return err
		}
		c.orJSON(out, func() {
			rows := [][]string{}
			if list, ok := out["deliveries"].([]any); ok {
				for _, raw := range list {
					if m, ok := raw.(map[string]any); ok {
						rows = append(rows, []string{shortID(fmt.Sprint(m["id"])), fmt.Sprint(m["event"]),
							fmt.Sprint(m["attempts"]), fmt.Sprint(m["last_error"]), fmt.Sprint(m["created_at"])})
					}
				}
			}
			table([]string{"ID", "EVENT", "ATTEMPTS", "LAST ERROR", "CREATED"}, rows)
		})
	default:
		return fmt.Errorf("unknown deliveries subcommand %q - try webhooks|webhook|notifications", args[0])
	}
	return nil
}

func (c *cli) cmdNotifications(ctx context.Context, args []string) error {
	if len(args) == 0 || args[0] != "list" {
		return fmt.Errorf("usage: kern notifications list")
	}
	if err := c.requireAuth(); err != nil {
		return err
	}
	var out map[string]any
	if err := c.api().get(ctx, "/notifications", nil, &out); err != nil {
		return err
	}
	c.orJSON(out, func() {
		rows := [][]string{}
		if list, ok := out["notifications"].([]any); ok {
			for _, raw := range list {
				if m, ok := raw.(map[string]any); ok {
					rows = append(rows, []string{fmt.Sprint(m["kind"]), fmt.Sprint(m["title"]), fmt.Sprint(m["detail"]), shortID(fmt.Sprint(m["id"]))})
				}
			}
		}
		table([]string{"KIND", "TITLE", "DETAIL", "ID"}, rows)
	})
	return nil
}

func (c *cli) cmdUsage(ctx context.Context, args []string) error {
	opts, _ := parseFlags(args, "days")
	if err := c.requireAuth(); err != nil {
		return err
	}
	q := url.Values{}
	if opts["days"] != "" {
		q.Set("days", opts["days"])
	}
	var out map[string]any
	if err := c.api().get(ctx, "/usage", q, &out); err != nil {
		return err
	}
	c.orJSON(out, func() {
		u, _ := out["usage"].(map[string]any)
		totals, _ := u["totals"].(map[string]any)
		fmt.Printf("days: %v  billable minutes: %v  hosted-equivalent: $%v\n",
			out["days"], totals["billable_minutes"], out["hosted_equiv_usd"])
	})
	return nil
}

func (c *cli) cmdGithubApp(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: kern github-app status | disconnect <app-id> [--yes]")
	}
	if err := c.requireAuth(); err != nil {
		return err
	}
	switch args[0] {
	case "status":
		var out map[string]any
		if err := c.api().get(ctx, "/github-app/status", nil, &out); err != nil {
			return err
		}
		c.orJSON(out, func() {
			apps, _ := out["apps"].([]any)
			rows := make([][]string, 0, len(apps))
			for _, raw := range apps {
				if m, ok := raw.(map[string]any); ok {
					rows = append(rows, []string{shortID(fmt.Sprint(m["id"])), fmt.Sprint(m["slug"]), fmt.Sprint(m["name"])})
				}
			}
			table([]string{"ID", "SLUG", "NAME"}, rows)
			if env, ok := out["env_app"].(map[string]any); ok {
				fmt.Printf("env app id: %v\n", env["app_id"])
			}
		})
	case "disconnect":
		id, err := strarg(args, 1, "GitHub App id")
		if err != nil {
			return err
		}
		opts, _ := parseFlagsEx(args[2:], []string{"yes", "dry-run"})
		proceed, gerr := c.destructiveGate(opts, "disconnect GitHub App "+id, map[string]any{"action": "github_app.disconnect", "id": id})
		if gerr != nil || !proceed {
			return gerr
		}
		var out map[string]any
		if err := c.api().del(ctx, "/github-app/"+url.PathEscape(id)); err != nil {
			// client.del has no response body; use raw do for JSON answer
			return err
		}
		c.orJSON(out, func() { fmt.Println("GitHub App", id, "disconnected") })
	default:
		return fmt.Errorf("unknown github-app subcommand %q - try status|disconnect", args[0])
	}
	return nil
}

func (c *cli) cmdPreviews(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: kern previews create <job-id> --port N | list <job-id> | revoke <preview-id> --yes")
	}
	if err := c.requireAuth(); err != nil {
		return err
	}
	switch args[0] {
	case "create":
		id, err := strarg(args, 1, "job id")
		if err != nil {
			return err
		}
		opts, _ := parseFlags(args[2:], "port")
		port := atoi(opts["port"])
		if port <= 0 || port > 65535 {
			return fmt.Errorf("--port N is required (1-65535)")
		}
		var out map[string]any
		if err := c.api().post(ctx, "/jobs/"+url.PathEscape(id)+"/previews", map[string]any{"port": port}, &out); err != nil {
			return err
		}
		c.orJSON(out, func() {
			fmt.Printf("preview created: %v\n", out["url"])
		})
	case "list":
		id, err := strarg(args, 1, "job id")
		if err != nil {
			return err
		}
		var out map[string]any
		if err := c.api().get(ctx, "/jobs/"+url.PathEscape(id)+"/previews", nil, &out); err != nil {
			return err
		}
		c.orJSON(out, func() {
			rows := [][]string{}
			if list, ok := out["previews"].([]any); ok {
				for _, raw := range list {
					if m, ok := raw.(map[string]any); ok {
						rows = append(rows, []string{shortID(fmt.Sprint(m["id"])), fmt.Sprint(m["port"]), fmt.Sprint(m["state"])})
					}
				}
			}
			table([]string{"ID", "PORT", "STATE"}, rows)
		})
	case "revoke":
		id, err := strarg(args, 1, "preview id")
		if err != nil {
			return err
		}
		opts, _ := parseFlagsEx(args[2:], []string{"yes", "dry-run"})
		proceed, gerr := c.destructiveGate(opts, "revoke preview "+id, map[string]any{"action": "preview.revoke", "preview_id": id})
		if gerr != nil || !proceed {
			return gerr
		}
		if err := c.api().del(ctx, "/previews/"+url.PathEscape(id)); err != nil {
			return err
		}
		c.orJSON(map[string]any{"revoked": true, "preview_id": id}, func() { fmt.Println("preview", id, "revoked") })
	default:
		return fmt.Errorf("unknown previews subcommand %q - try create|list|revoke", args[0])
	}
	return nil
}

func (c *cli) cmdSteps(ctx context.Context, args []string) error {
	if len(args) == 0 || args[0] != "summary" {
		return fmt.Errorf("usage: kern steps summary <step-id>")
	}
	if err := c.requireAuth(); err != nil {
		return err
	}
	id, err := strarg(args, 1, "step id")
	if err != nil {
		return err
	}
	var out struct {
		Text string `json:"text"`
	}
	if err := c.api().get(ctx, "/steps/"+url.PathEscape(id)+"/summary", nil, &out); err != nil {
		return err
	}
	c.orJSON(out, func() {
		if strings.TrimSpace(out.Text) == "" {
			fmt.Println("(no summary)")
			return
		}
		fmt.Print(out.Text)
		if !strings.HasSuffix(out.Text, "\n") {
			fmt.Println()
		}
	})
	return nil
}

func (c *cli) cmdMetrics(ctx context.Context, args []string) error {
	if len(args) > 0 {
		return fmt.Errorf("usage: kern metrics")
	}
	if err := c.requireAuth(); err != nil {
		return err
	}
	return c.api().download(ctx, "/metrics", os.Stdout)
}

var _ = http.MethodGet
