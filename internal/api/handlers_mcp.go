package api

// MCP endpoint (Model Context Protocol, streamable-HTTP transport, stateless
// mode): agents connect with their API token and call tools that wrap the
// same store operations the console uses. Each POST is one JSON-RPC message;
// notifications get 202, everything else gets a JSON-RPC response body.
//
// Client setup: { "url": "<kern>/api/v1/mcp", "headers": {
// "Authorization": "Bearer <api token>" } } — tokens come from Settings or
// `kern login`.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"github.com/dvorinka/kern/internal/auth"
	"github.com/dvorinka/kern/internal/blobs"
	"github.com/dvorinka/kern/internal/offload"
	"github.com/dvorinka/kern/internal/store"
	"github.com/dvorinka/kern/internal/version"
	"github.com/dvorinka/kern/internal/workflows"
)

const mcpProtocolVersion = "2025-06-18"

type rpcRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params"`
}

type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func rpcOK(id json.RawMessage, result any) rpcResponse {
	return rpcResponse{JSONRPC: "2.0", ID: id, Result: result}
}

func rpcErr(id json.RawMessage, code int, msg string) rpcResponse {
	return rpcResponse{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: code, Message: msg}}
}

// mcpTool is one callable tool: JSON Schema for inputs plus the implementation.
// Annotations let agent clients auto-approve safe calls (readOnlyHint) and
// flag irreversible ones (destructiveHint) per the 2025-06-18 spec.
type mcpTool struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"inputSchema"`
	Annotations map[string]any `json:"annotations,omitempty"`
}

// mcpAnn builds a ToolAnnotations value. Kern's surface is closed — every
// tool stays inside this deployment (openWorldHint false).
func mcpAnn(readOnly, destructive, idempotent bool) map[string]any {
	return map[string]any{
		"readOnlyHint":    readOnly,
		"destructiveHint": destructive,
		"idempotentHint":  idempotent,
		"openWorldHint":   false,
	}
}

// mcpVersions the server negotiates. Clients pin one after initialize via
// the MCP-Protocol-Version header.
var mcpVersions = map[string]bool{"2025-03-26": true, "2025-06-18": true}

func (s *Server) mcp(c *gin.Context) {
	// Origin must target this host when present — the streamable-HTTP spec
	// requires it to stop browser pages on other origins (DNS rebinding)
	// from driving the endpoint. CLI clients send no Origin.
	if origin := c.GetHeader("Origin"); origin != "" {
		u, err := url.Parse(origin)
		if err != nil || !strings.EqualFold(u.Host, c.Request.Host) {
			fail(c, http.StatusForbidden, "origin_denied", "untrusted Origin")
			return
		}
	}
	if v := c.GetHeader("MCP-Protocol-Version"); v != "" && !mcpVersions[v] {
		fail(c, http.StatusBadRequest, "mcp_version", "unsupported MCP-Protocol-Version")
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(c.Writer, c.Request.Body, 4<<20))
	if err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			c.JSON(http.StatusRequestEntityTooLarge, rpcErr(nil, -32700, "request too large"))
			return
		}
		c.JSON(http.StatusBadRequest, rpcErr(nil, -32700, "failed to read request body"))
		return
	}
	trim := bytes.TrimSpace(body)
	if len(trim) == 0 {
		c.JSON(http.StatusBadRequest, rpcErr(nil, -32600, "invalid request"))
		return
	}
	// A session id the client echoes must name a live session; an id the
	// server never minted (or one that expired) is a 404 per the spec.
	sess, sessOK := s.mcpSessionFor(c)
	if !sessOK {
		c.JSON(http.StatusNotFound, rpcErr(nil, -32600, "unknown or expired Mcp-Session-Id"))
		return
	}
	if sess != nil {
		c.Set(mcpSessionCtxKey, sess)
	}
	var reqs []rpcRequest
	batch := trim[0] == '['
	if batch {
		if err := json.Unmarshal(trim, &reqs); err != nil || len(reqs) == 0 {
			c.JSON(http.StatusBadRequest, rpcErr(nil, -32700, "parse error"))
			return
		}
	} else {
		var req rpcRequest
		if err := json.Unmarshal(trim, &req); err != nil {
			c.JSON(http.StatusBadRequest, rpcErr(nil, -32700, "parse error"))
			return
		}
		reqs = []rpcRequest{req}
	}
	var resps []rpcResponse
	for _, req := range reqs {
		if r := s.mcpHandle(c, req); r != nil {
			resps = append(resps, *r)
		}
	}
	// Every message was a notification — the spec wants 202 with no body.
	if len(resps) == 0 {
		c.Status(http.StatusAccepted)
		return
	}
	if batch {
		c.JSON(http.StatusOK, resps)
		return
	}
	c.JSON(http.StatusOK, resps[0])
}

// mcpHandle executes one JSON-RPC message. A nil result means the message
// was a notification and produces no response body.
func (s *Server) mcpHandle(c *gin.Context, req rpcRequest) *rpcResponse {
	// Notifications carry no id and get no response.
	if len(req.ID) == 0 {
		return nil
	}
	if req.JSONRPC != "2.0" {
		r := rpcErr(req.ID, -32600, `invalid request: jsonrpc must be "2.0"`)
		return &r
	}
	var resp rpcResponse
	switch req.Method {
	case "initialize":
		resp = rpcOK(req.ID, map[string]any{
			"protocolVersion": mcpProtocolVersion,
			"serverInfo":      map[string]any{"name": "kern", "version": version.Version},
			"capabilities": map[string]any{
				"tools":     map[string]any{},
				"resources": map[string]any{},
				"prompts":   map[string]any{},
			},
		})
		// Mint the streamable-HTTP session: clients echo this id back in
		// Mcp-Session-Id on later requests and on the GET/DELETE stream.
		user, _ := currentUser(c)
		sess := &mcpSession{id: uuid.NewString(), userID: user.ID,
			created: time.Now(), notify: make(chan []byte, 32)}
		s.mcpSessions.Store(sess.id, sess)
		c.Header("Mcp-Session-Id", sess.id)
	case "ping":
		resp = rpcOK(req.ID, map[string]any{})
	case "tools/list":
		resp = rpcOK(req.ID, map[string]any{"tools": mcpVisibleTools(c)})
	case "resources/list":
		return s.mcpResources(c, req)
	case "resources/templates/list":
		return s.mcpResourceTemplates(c, req)
	case "resources/read":
		return s.mcpResourceRead(c, req)
	case "prompts/list":
		resp = rpcOK(req.ID, map[string]any{"prompts": mcpPrompts()})
	case "prompts/get":
		return s.mcpPromptGet(c, req)
	case "tools/call":
		return s.mcpCall(c, req)
	default:
		resp = rpcErr(req.ID, -32601, "method not found")
	}
	return &resp
}

func props(defs map[string]map[string]any) map[string]any {
	return map[string]any{"type": "object", "properties": defs}
}

func str(desc string) map[string]any { return map[string]any{"type": "string", "description": desc} }
func num(desc string) map[string]any { return map[string]any{"type": "integer", "description": desc} }

func mcpTools() []mcpTool {
	return []mcpTool{
		{Name: "kern_list_projects", Description: "List CI projects in the org.",
			Annotations: mcpAnn(true, false, true),
			InputSchema: props(map[string]map[string]any{})},
		{Name: "kern_list_runs", Description: "List workflow runs, newest first.",
			Annotations: mcpAnn(true, false, true),
			InputSchema: func() map[string]any {
				p := props(map[string]map[string]any{
					"project": str("project slug to filter by"),
					"status":  str("queued | in_progress | completed | cancelled"),
					"limit":   num("max runs, default 20"),
					"pr":      num("pull request number to filter by"),
				})
				return p
			}()},
		{Name: "kern_get_run", Description: "Run detail with every job and its steps (status, conclusion, diagnosis).",
			Annotations: mcpAnn(true, false, true),
			InputSchema: func() map[string]any {
				p := props(map[string]map[string]any{"run_id": str("run UUID")})
				p["required"] = []string{"run_id"}
				return p
			}()},
		{Name: "kern_step_log", Description: "Step log bytes. Default: tail of the log; pass offset to page forward instead.",
			Annotations: mcpAnn(true, false, true),
			InputSchema: func() map[string]any {
				p := props(map[string]map[string]any{
					"job_id": str("job UUID"),
					"step":   num("step number"),
					"tail":   num("bytes to read, default 8192"),
					"offset": num("byte offset to read from; omit for the tail"),
				})
				p["required"] = []string{"job_id", "step"}
				return p
			}()},
		{Name: "kern_list_runners", Description: "Fleet runners with status, labels and active jobs.",
			Annotations: mcpAnn(true, false, true),
			InputSchema: props(map[string]map[string]any{})},
		{Name: "kern_set_runner_drain", Description: "Drain or undrain a runner (id or name). Draining runners take no new jobs.",
			Annotations: mcpAnn(false, false, true),
			InputSchema: func() map[string]any {
				p := props(map[string]map[string]any{
					"runner":   str("runner UUID or name"),
					"draining": map[string]any{"type": "boolean", "description": "true to drain, false to undrain"},
				})
				p["required"] = []string{"runner", "draining"}
				return p
			}()},
		{Name: "kern_get_project", Description: "Project detail with its workflows.",
			Annotations: mcpAnn(true, false, true),
			InputSchema: func() map[string]any {
				p := props(map[string]map[string]any{"project": str("project slug")})
				p["required"] = []string{"project"}
				return p
			}()},
		{Name: "kern_exec_command", Description: "Offload one shell command to the fleet on an uploaded source bundle: generates the workflow for you, optionally uploads result artifact paths and exposes a web port. Requires bundle_ref from PUT /projects/:project/source; use kern_wait_run and artifact download for results.",
			Annotations: mcpAnn(false, false, false),
			InputSchema: func() map[string]any {
				p := props(map[string]map[string]any{
					"project":    str("project slug"),
					"command":    str("shell command to execute in the uploaded workspace"),
					"bundle_ref": str("source bundle ref returned by PUT /projects/:project/source"),
					"artifacts":  map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "workspace-relative files/globs/directories to upload as kern-exec-result"},
					"runs_on":    map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "runner labels; default self-hosted, linux, x64"},
					"serve":      str("workspace-relative directory to serve as a static preview after the command succeeds"),
					"port":       num("static server port for serve; defaults to a random high port"),
					"expose":     num("job TCP port to expose as a shared preview URL; defaults to port when serve is set"),
					"ttl":        str("how long the preview stays up once serving starts, as a Go duration (5m-6h, default 1h); the job then finishes and the URL closes. kern_cancel_run closes it early"),
					"inputs":     map[string]any{"type": "object", "description": "workflow_dispatch inputs"},
					"ref":        str("git ref metadata for the run"),
					"sha":        str("commit SHA metadata for the run"),
				})
				p["required"] = []string{"project", "command", "bundle_ref"}
				return p
			}()},
		{Name: "kern_exec_repro", Description: "Run a candidate patch and command in a sandboxed fork-trust reproduction run: digest-scoped ephemeral workflow (never a user-visible workflow row), read-only rootfs, no docker socket, no repository secrets, egress-filtered. Returns run and job IDs; follow with kern_wait_run and kern_diagnose_run.",
			Annotations: mcpAnn(false, false, false),
			InputSchema: func() map[string]any {
				p := props(map[string]map[string]any{
					"project":         str("project slug"),
					"patch_diff":      str("unified diff to apply inside the checkout (workspace-relative paths only)"),
					"command":         str("shell command to validate the patched tree"),
					"ref":             str("git ref metadata for the run, default the project's default branch"),
					"sha":             str("commit SHA metadata for the run"),
					"runs_on":         map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "runner labels; default self-hosted, linux, x64"},
					"timeout_seconds": num("job timeout in seconds, default 600, max 3600"),
				})
				p["required"] = []string{"project", "patch_diff", "command"}
				return p
			}()},
		{Name: "kern_trigger_run", Description: "Start a workflow run (workflow_dispatch by default). Supports multi-runner fan-out (each_runner, runners), runtime sharding (split, split_auto), and heavy-task offload: pass workflow_yaml + bundle_ref (from PUT /projects/:project/source) to execute an ad-hoc workflow on an uploaded workspace — see the offload_heavy_build prompt.",
			Annotations: mcpAnn(false, false, false),
			InputSchema: func() map[string]any {
				p := props(map[string]map[string]any{
					"project":       str("project slug"),
					"workflow":      str("workflow UUID, path or name — omit when workflow_yaml is given"),
					"event":         str("event name, default workflow_dispatch"),
					"ref":           str("git ref, default the project's default branch"),
					"sha":           str("commit SHA, default the workflow version's SHA"),
					"inputs":        map[string]any{"type": "object", "description": "workflow_dispatch inputs as a JSON object"},
					"each_runner":   map[string]any{"type": "boolean", "description": "fan out every job onto each eligible online runner"},
					"runners":       map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "pin fan-out to specific named runners"},
					"split":         num("runtime shard count override (2-64) for jobs without declared split"),
					"split_auto":    map[string]any{"type": "boolean", "description": "dynamically size shards to available fleet slots"},
					"bundle_ref":    str("offload: source bundle ref from PUT /projects/:project/source — the runner untars it instead of git clone"),
					"workflow_yaml": str("offload: inline workflow YAML — no synced workflow needed; pair with workflow_path + bundle_ref"),
					"workflow_path": str("offload: display label for inline YAML; stored versions stay under the synthetic kern-exec workflow"),
				})
				p["required"] = []string{"project"}
				return p
			}()},
		{Name: "kern_rerun_run", Description: "Re-run a completed or failed run from its original inputs. failed=true or jobs=[name] re-run jobs in place instead of seeding a fresh run.",
			Annotations: mcpAnn(false, false, false),
			InputSchema: func() map[string]any {
				p := props(map[string]map[string]any{
					"run_id": str("run UUID"),
					"failed": map[string]any{"type": "boolean", "description": "re-run only the failed jobs in place"},
					"jobs":   map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "job names to re-run in place"},
				})
				p["required"] = []string{"run_id"}
				return p
			}()},
		{Name: "kern_list_secrets", Description: "Secret names and scopes for the org — never values. Optionally filtered by project slug and/or environment name.",
			Annotations: mcpAnn(true, false, true),
			InputSchema: props(map[string]map[string]any{
				"project":     str("project slug"),
				"environment": str("environment name (requires project)"),
			})},
		{Name: "kern_approve_run", Description: "Release a fork-gated run (awaiting_approval -> queued).",
			Annotations: mcpAnn(false, false, true),
			InputSchema: func() map[string]any {
				p := props(map[string]map[string]any{"run_id": str("run UUID")})
				p["required"] = []string{"run_id"}
				return p
			}()},
		{Name: "kern_cancel_run", Description: "Cancel a queued or in-progress run.",
			Annotations: mcpAnn(false, true, true),
			InputSchema: func() map[string]any {
				p := props(map[string]map[string]any{"run_id": str("run UUID")})
				p["required"] = []string{"run_id"}
				return p
			}()},
		{Name: "kern_diagnose_run", Description: "Single-call failure bundle: verdict, run context, jobs/steps, failed-step log tails bounded by max_bytes, runner map.",
			Annotations: mcpAnn(true, false, true),
			InputSchema: func() map[string]any {
				p := props(map[string]map[string]any{
					"run_id":    str("run UUID"),
					"tail":      num("per-failed-step log tail bytes, default 8192"),
					"max_steps": num("max failed steps to tail, default 5"),
					"max_bytes": num("total log-tail byte budget across all steps, default 16384"),
				})
				p["required"] = []string{"run_id"}
				return p
			}()},
		{Name: "kern_search_logs", Description: "Search step logs for a string across a project or run.",
			Annotations: mcpAnn(true, false, true),
			InputSchema: func() map[string]any {
				p := props(map[string]map[string]any{
					"q":       str("case-insensitive substring to find"),
					"project": str("project slug to scope the search"),
					"run":     str("run UUID to scope the search"),
					"limit":   num("max hits, default 100"),
				})
				p["required"] = []string{"q"}
				return p
			}()},
		{Name: "kern_wait_run", Description: "Block until a run reaches a terminal state (or timeout) and return the final state.",
			Annotations: mcpAnn(true, false, false),
			InputSchema: func() map[string]any {
				p := props(map[string]map[string]any{
					"run_id":  str("run UUID"),
					"timeout": num("seconds to wait, default 120, max 600"),
				})
				p["required"] = []string{"run_id"}
				return p
			}()},
		{Name: "kern_list_artifacts", Description: "Artifacts produced by a run.",
			Annotations: mcpAnn(true, false, true),
			InputSchema: func() map[string]any {
				p := props(map[string]map[string]any{"run_id": str("run UUID")})
				p["required"] = []string{"run_id"}
				return p
			}()},
		{Name: "kern_create_preview", Description: "Create a shared live-preview URL for one TCP port in a queued/running job. The capability URL is shown once; store or share it deliberately.",
			Annotations: mcpAnn(false, false, false),
			InputSchema: func() map[string]any {
				p := props(map[string]map[string]any{
					"job_id": str("job UUID or unambiguous hex prefix"),
					"port":   num("TCP port inside the job container, 1-65535"),
				})
				p["required"] = []string{"job_id", "port"}
				return p
			}()},
		{Name: "kern_list_previews", Description: "List live, ended and revoked previews for a job. Token values are never returned.",
			Annotations: mcpAnn(true, false, true),
			InputSchema: func() map[string]any {
				p := props(map[string]map[string]any{"job_id": str("job UUID or unambiguous hex prefix")})
				p["required"] = []string{"job_id"}
				return p
			}()},
		{Name: "kern_revoke_preview", Description: "Revoke a shared live-preview URL immediately.",
			Annotations: mcpAnn(false, true, true),
			InputSchema: func() map[string]any {
				p := props(map[string]map[string]any{"preview_id": str("preview UUID")})
				p["required"] = []string{"preview_id"}
				return p
			}()},
		{Name: "kern_sync_project", Description: "Re-discover and compile .github/workflows for a project (local dir or GitHub contents API).",
			Annotations: mcpAnn(false, false, true),
			InputSchema: func() map[string]any {
				p := props(map[string]map[string]any{"project": str("project slug")})
				p["required"] = []string{"project"}
				return p
			}()},
		{Name: "kern_remediate_job", Description: "Approve a step's remediation proposal and requeue the failed job.",
			Annotations: mcpAnn(false, false, false),
			InputSchema: func() map[string]any {
				p := props(map[string]map[string]any{
					"job_id": str("job UUID"),
					"step":   num("step number carrying the proposal"),
				})
				p["required"] = []string{"job_id", "step"}
				return p
			}()},
		{Name: "kern_approve_deployment", Description: "Release a job waiting on an environment approval.",
			Annotations: mcpAnn(false, false, false),
			InputSchema: func() map[string]any {
				p := props(map[string]map[string]any{"job_id": str("job UUID")})
				p["required"] = []string{"job_id"}
				return p
			}()},
		{Name: "kern_doctor", Description: "Deployment health: database reachability, queue depth, runner fleet, recent failure rate.",
			Annotations: mcpAnn(true, false, true),
			InputSchema: props(map[string]map[string]any{
				"project": str("scope the report to one project slug"),
			})},
		{Name: "kern_predict_run", Description: "Estimate queue wait and duration for a run on a project from queue depth, runner capacity and run history.",
			Annotations: mcpAnn(true, false, true),
			InputSchema: func() map[string]any {
				p := props(map[string]map[string]any{
					"project":  str("project slug"),
					"workflow": str("workflow path or name to narrow the estimate"),
				})
				p["required"] = []string{"project"}
				return p
			}()},
		{Name: "kern_optimize_project", Description: "CI tuning suggestions for a project from its run, queue and failure stats.",
			Annotations: mcpAnn(true, false, true),
			InputSchema: func() map[string]any {
				p := props(map[string]map[string]any{"project": str("project slug")})
				p["required"] = []string{"project"}
				return p
			}()},
		{Name: "kern_list_flakes", Description: "Flaky tests for a project ranked by flip score over the last 14 days (same-SHA fail->pass flips or high flip rate).",
			Annotations: mcpAnn(true, false, true),
			InputSchema: func() map[string]any {
				p := props(map[string]map[string]any{"project": str("project slug")})
				p["required"] = []string{"project"}
				return p
			}()},
		{Name: "kern_exec_job", Description: "Run a command inside a live job's container and return its output. Trusted, running docker jobs only.",
			Annotations: mcpAnn(false, false, false),
			InputSchema: func() map[string]any {
				p := props(map[string]map[string]any{
					"job_id":  str("job UUID (must be in_progress on a docker runner)"),
					"command": str("shell command to run"),
					"timeout": num("seconds to wait for completion, default 60, max 120"),
					"tail":    num("output bytes to return, default 8192, max 65536"),
				})
				p["required"] = []string{"job_id", "command"}
				return p
			}()},
		{Name: "kern_mint_agent_token", Description: "Mint a short-lived scoped API token for an agent session. Grants are narrowed to the caller's own.",
			Annotations: mcpAnn(false, false, false),
			InputSchema: func() map[string]any {
				p := props(map[string]map[string]any{
					"name":        str("token name, e.g. agent session id"),
					"ttl_minutes": num("lifetime in minutes, default 60, max 1440"),
					"projects":    map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "project slugs the token may touch"},
					"labels":      map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "runner labels the token may dispatch to"},
					"write":       map[string]any{"type": "boolean", "description": "grant write scope (trigger/rerun); default read-only"},
				})
				p["required"] = []string{"name"}
				return p
			}()},
	}
}

// mcpCallResult wraps tool output in the MCP content envelope.
func mcpText(format string, args ...any) map[string]any {
	return map[string]any{"content": []map[string]any{
		{"type": "text", "text": fmt.Sprintf(format, args...)},
	}}
}

func mcpJSON(v any) (map[string]any, error) {
	data, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	return map[string]any{"content": []map[string]any{
		{"type": "text", "text": string(data)},
	}}, nil
}

func mcpArgString(args map[string]json.RawMessage, key string) (string, bool) {
	raw, ok := args[key]
	if !ok {
		return "", false
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s, true
	}
	var n int
	if json.Unmarshal(raw, &n) == nil {
		return fmt.Sprint(n), true
	}
	return "", false
}

func mcpArgInt(args map[string]json.RawMessage, key string, def int) int {
	raw, ok := args[key]
	if !ok {
		return def
	}
	var n int
	if err := json.Unmarshal(raw, &n); err != nil {
		// JSON numbers may arrive as floats (5.0); accept those too.
		var f float64
		if json.Unmarshal(raw, &f) != nil {
			return def
		}
		return int(f)
	}
	return n
}

func (s *Server) mcpCall(c *gin.Context, req rpcRequest) *rpcResponse {
	var call struct {
		Name      string                     `json:"name"`
		Arguments map[string]json.RawMessage `json:"arguments"`
	}
	if err := json.Unmarshal(req.Params, &call); err != nil {
		r := rpcErr(req.ID, -32602, "invalid params")
		return &r
	}
	// Project-scoped tokens reach MCP, but only inside their grant.
	if gerr := s.mcpToolAllowed(c, call.Name, call.Arguments); gerr != nil {
		r := rpcOK(req.ID, map[string]any{
			"isError": true,
			"content": []map[string]any{{"type": "text", "text": gerr.Error()}},
		})
		return &r
	}
	user, _ := currentUser(c)
	ctx := c.Request.Context()
	var out any
	var err error
	switch call.Name {
	case "kern_list_projects":
		var projects []store.Project
		projects, err = s.Store.Projects(ctx, user.OrgID)
		if granted := tokenProjects(c); err == nil && len(granted) > 0 {
			filtered := projects[:0]
			for _, p := range projects {
				if grantHas(granted, p.Slug) {
					filtered = append(filtered, p)
				}
			}
			projects = filtered
		}
		out = projects
	case "kern_list_runs":
		f := store.RunFilter{OrgID: user.OrgID, Status: mcpArgStringOr(call.Arguments, "status"), Limit: mcpArgInt(call.Arguments, "limit", 20)}
		if pr := mcpArgInt(call.Arguments, "pr", 0); pr > 0 {
			f.PR = strconv.Itoa(pr)
		}
		if pr := tokenPR(c); pr > 0 {
			f.PR = strconv.Itoa(pr) // a contributor token only ever sees its PR
		}
		if slug := mcpArgStringOr(call.Arguments, "project"); slug != "" {
			var p store.Project
			p, err = s.Store.Project(ctx, user.OrgID, slug)
			if err == nil {
				f.ProjectID = &p.ID
			}
		}
		if err == nil {
			var runs []store.Run
			runs, _, err = s.Store.Runs(ctx, f)
			out = guestRuns(c, runs)
		}
	case "kern_get_run":
		id, perr := s.mcpResolveRunID(c, mcpArgStringOr(call.Arguments, "run_id"))
		if perr != nil {
			err = perr
			break
		}
		var run store.Run
		run, err = s.Store.Run(ctx, id)
		if err == nil && run.OrgID != user.OrgID {
			err = fmt.Errorf("run not found")
		}
		if err == nil {
			var jobs []store.Job
			jobs, err = s.Store.JobsForRun(ctx, run.ID)
			type jobView struct {
				store.Job
				Steps []store.Step `json:"steps"`
			}
			jobIDs := make([]uuid.UUID, len(jobs))
			for i := range jobs {
				jobIDs[i] = jobs[i].ID
			}
			stepsByJob, _ := s.Store.StepsForJobs(ctx, jobIDs)
			views := []jobView{}
			for _, j := range jobs {
				views = append(views, jobView{Job: j, Steps: stepsByJob[j.ID]})
			}
			if err == nil {
				out = map[string]any{"run": guestRuns(c, []store.Run{run})[0], "jobs": views}
			}
		}
	case "kern_step_log":
		jobID, perr := s.mcpResolveJobID(ctx, user.OrgID, mcpArgStringOr(call.Arguments, "job_id"))
		if perr != nil {
			err = perr
			break
		}
		n := mcpArgInt(call.Arguments, "step", 0)
		tail := mcpArgInt(call.Arguments, "tail", 8192)
		if tail <= 0 {
			tail = 8192
		}
		// The job must belong to the caller's org before its log is read.
		var runID uuid.UUID
		runID, _, err = s.Store.JobRunID(ctx, jobID)
		if err == nil {
			var run store.Run
			run, err = s.Store.Run(ctx, runID)
			if err == nil && run.OrgID != user.OrgID {
				err = fmt.Errorf("job not found")
			}
		}
		var ref string
		var size int64
		if err == nil {
			ref, size, err = s.Store.StepLogRef(ctx, jobID, n)
		}
		if err == nil && ref == "" {
			// Skipped/cancelled steps never posted a log — report the
			// conclusion as the log body instead of an isError result.
			var steps []store.Step
			steps, err = s.Store.StepsForJob(ctx, jobID)
			if err != nil {
				break
			}
			conclusion := ""
			for _, st := range steps {
				if st.Number == n {
					conclusion = st.Conclusion
				}
			}
			if conclusion == "skipped" || conclusion == "cancelled" {
				text := "KERN: step " + conclusion + "\n"
				out = map[string]any{"step": n, "offset": 0, "bytes": len(text),
					"total_size": len(text), "next_offset": 0, "log": text}
			} else {
				err = fmt.Errorf("step has no log")
			}
		}
		if err == nil && out == nil {
			offset := int64(0)
			if o := mcpArgInt(call.Arguments, "offset", -1); o >= 0 {
				offset = int64(o)
			} else if size > int64(tail) {
				offset = size - int64(tail)
			}
			var data []byte
			data, _, err = s.blobStore(ctx).ReadFrom(ref, offset, tail)
			if err == nil {
				out = map[string]any{"step": n, "offset": offset, "bytes": len(data),
					"total_size": size, "next_offset": offset + int64(len(data)),
					"log": string(data)}
			}
		}
	case "kern_list_runners":
		var runners []store.Runner
		runners, err = s.Store.Runners(ctx, user.OrgID)
		if err == nil {
			type runnerView struct {
				store.Runner
				ActiveJobs []store.Job `json:"active_jobs"`
			}
			runnerIDs := make([]uuid.UUID, len(runners))
			for i := range runners {
				runnerIDs[i] = runners[i].ID
			}
			jobsByRunner, _ := s.Store.RunnerActiveJobsBatch(ctx, runnerIDs)
			views := []runnerView{}
			for _, r := range runners {
				views = append(views, runnerView{Runner: r, ActiveJobs: jobsByRunner[r.ID]})
			}
			if err == nil {
				out = views
			}
		}
	case "kern_get_project":
		slug := mcpArgStringOr(call.Arguments, "project")
		if slug == "" {
			err = fmt.Errorf("project is required")
			break
		}
		var p store.Project
		p, err = s.Store.Project(ctx, user.OrgID, slug)
		if err == nil {
			var wfs []store.Workflow
			wfs, err = s.Store.Workflows(ctx, p.ID)
			if err == nil {
				out = map[string]any{"project": p, "workflows": wfs}
			}
		}
	case "kern_exec_repro":
		if !scopeAllows(c, "write") {
			err = fmt.Errorf("token requires the write scope")
			break
		}
		out, err = s.mcpExecRepro(ctx, user, call.Arguments, tokenLabels(c), dispatchTokenID(c))
	case "kern_exec_command":
		if !scopeAllows(c, "write") {
			err = fmt.Errorf("token requires the write scope")
			break
		}
		slug := mcpArgStringOr(call.Arguments, "project")
		command := strings.TrimSpace(mcpArgStringOr(call.Arguments, "command"))
		bundleRef := mcpArgStringOr(call.Arguments, "bundle_ref")
		if slug == "" || command == "" || bundleRef == "" {
			err = fmt.Errorf("project, command and bundle_ref are required")
			break
		}
		var p store.Project
		p, err = s.Store.Project(ctx, user.OrgID, slug)
		if err != nil {
			break
		}
		if !s.validSourceBundleRef(ctx, p, bundleRef) {
			err = fmt.Errorf("bundle_ref does not reference an uploaded source bundle for this project")
			break
		}
		serveDir, serveErr := offload.CleanServeDir(mcpArgStringOr(call.Arguments, "serve"))
		if serveErr != nil {
			err = serveErr
			break
		}
		servePort := mcpArgInt(call.Arguments, "port", offload.DefaultServePort())
		exposePort := mcpArgInt(call.Arguments, "expose", 0)
		if servePort < 1 || servePort > 65535 || exposePort < 0 || exposePort > 65535 {
			err = fmt.Errorf("port and expose must be TCP ports between 1 and 65535")
			break
		}
		if serveDir != "" && exposePort == 0 {
			exposePort = servePort
		}
		previewTTL := time.Duration(0)
		if exposePort != 0 {
			previewTTL = offload.DefaultPreviewTTL
			if raw := mcpArgStringOr(call.Arguments, "ttl"); raw != "" {
				d, perr := time.ParseDuration(raw)
				if perr != nil || d < offload.MinPreviewTTL || d > offload.MaxPreviewTTL {
					err = fmt.Errorf("ttl must be a duration between 5m and 6h, e.g. 30m or 2h")
					break
				}
				previewTTL = d
			}
		}
		// No KERN_PREVIEW_URL: expose through a zero-setup quick tunnel.
		tunnelPort := 0
		if exposePort != 0 && s.Cfg.PreviewBaseURL == "" {
			tunnelPort = exposePort
		}
		runsOn := mcpArgStringSlice(call.Arguments, "runs_on")
		if len(runsOn) == 0 {
			runsOn = []string{"self-hosted", "linux", "x64"}
		}
		var inputs map[string]any
		if raw, ok := mcpArgRaw(call.Arguments, "inputs"); ok {
			if uerr := json.Unmarshal(raw, &inputs); uerr != nil || inputs == nil {
				err = fmt.Errorf("inputs must be a JSON object")
				break
			}
		}
		treq := triggerRequest{
			Event:        "workflow_dispatch",
			Ref:          mcpArgStringOr(call.Arguments, "ref"),
			SHA:          mcpArgStringOr(call.Arguments, "sha"),
			BundleRef:    bundleRef,
			WorkflowPath: offload.GeneratedWorkflowLabel,
			WorkflowYAML: offload.GeneratedExecWorkflow(command, runsOn, mcpArgStringSlice(call.Arguments, "artifacts"), serveDir, servePort, tunnelPort, previewTTL),
			Inputs:       inputs,
		}
		var run store.Run
		run, err = s.startRunByPath(ctx, user, p, treq, tokenLabels(c), dispatchTokenID(c))
		if err != nil {
			break
		}
		s.Store.Audit(ctx, user.OrgID, &user.ID, "run.trigger", run.ID.String())
		result := map[string]any{"run": run}
		if previewTTL > 0 {
			result["preview_expires_in"] = offload.FormatTTL(previewTTL)
		}
		if tunnelPort != 0 {
			result["preview"] = "quick tunnel: once the job runs, its log prints '" + offload.QuickTunnelPrefix + "https://<name>.trycloudflare.com' (public link, first open can take ~30s to resolve; ends with the job)"
		} else if exposePort != 0 {
			previewURL, previewErr := s.createPreviewWhenJobAppears(ctx, user, run.ID, exposePort)
			if previewErr != nil {
				result["preview_error"] = previewErr.Error()
			} else {
				result["preview_url"] = previewURL
			}
		}
		out = result
	case "kern_trigger_run":
		// Mirror POST /projects/:project/workflows/:id/runs (write scope).
		if !scopeAllows(c, "write") {
			err = fmt.Errorf("token requires the write scope")
			break
		}
		slug := mcpArgStringOr(call.Arguments, "project")
		want := mcpArgStringOr(call.Arguments, "workflow")
		yaml := mcpArgStringOr(call.Arguments, "workflow_yaml")
		wfPath := mcpArgStringOr(call.Arguments, "workflow_path")
		bundleRef := mcpArgStringOr(call.Arguments, "bundle_ref")
		if slug == "" {
			err = fmt.Errorf("project is required")
			break
		}
		if want == "" && yaml == "" {
			err = fmt.Errorf("workflow is required when workflow_yaml is not given")
			break
		}
		var p store.Project
		p, err = s.Store.Project(ctx, user.OrgID, slug)
		if err != nil {
			break
		}
		if yaml != "" || wfPath != "" {
			// Offload path: inline YAML (+ optional bundle) — same core as
			// POST /projects/:project/runs. workflow_yaml without a path
			// gets a synthetic label.
			if wfPath == "" {
				wfPath = ".github/workflows/offload.yml"
			}
			var treq triggerRequest
			treq.Event = mcpArgStringOr(call.Arguments, "event")
			treq.Ref = mcpArgStringOr(call.Arguments, "ref")
			treq.SHA = mcpArgStringOr(call.Arguments, "sha")
			treq.BundleRef = bundleRef
			treq.WorkflowPath = wfPath
			treq.WorkflowYAML = yaml
			if raw, ok := mcpArgRaw(call.Arguments, "inputs"); ok {
				_ = json.Unmarshal(raw, &treq.Inputs)
			}
			if raw, ok := mcpArgRaw(call.Arguments, "runners"); ok {
				_ = json.Unmarshal(raw, &treq.Runners)
			}
			each, _ := mcpArgBool(call.Arguments, "each_runner")
			treq.EachRunner = each
			treq.Split = mcpArgInt(call.Arguments, "split", 0)
			treq.SplitAuto, _ = mcpArgBool(call.Arguments, "split_auto")
			var run store.Run
			run, err = s.startRunByPath(ctx, user, p, treq, tokenLabels(c), dispatchTokenID(c))
			if err == nil {
				s.Store.Audit(ctx, user.OrgID, &user.ID, "run.trigger", run.ID.String())
				out = run
			}
			break
		}
		var wf store.Workflow
		wf, err = s.mcpResolveWorkflow(ctx, p.ID, want)
		if err != nil {
			break
		}
		event := mcpArgStringOr(call.Arguments, "event")
		if event == "" {
			event = "workflow_dispatch"
		}
		ref := mcpArgStringOr(call.Arguments, "ref")
		if ref == "" {
			ref = "refs/heads/" + p.DefaultBranch
		}
		var version store.WorkflowVersion
		wf, version, err = s.Store.LatestWorkflowVersion(ctx, p.ID, wf.Path)
		if err != nil {
			break
		}
		if !version.Valid {
			err = fmt.Errorf("stored workflow version is invalid; fix the diagnostics and sync again")
			break
		}
		var inputs map[string]any
		if raw, ok := mcpArgRaw(call.Arguments, "inputs"); ok {
			if uerr := json.Unmarshal(raw, &inputs); uerr != nil {
				err = fmt.Errorf("inputs must be a JSON object")
				break
			}
		}
		source := map[string]any{
			"repo_url":       p.RepoURL,
			"repo_full_name": p.RepoFullName,
			"local_path":     p.LocalPath,
			"default_branch": p.DefaultBranch,
		}
		if bundleRef != "" {
			if !s.validSourceBundleRef(ctx, p, bundleRef) {
				err = fmt.Errorf("bundle_ref does not reference an uploaded source bundle for this project")
				break
			}
			source["bundle_ref"] = bundleRef
		}
		// HTTP parity: resolve the ref's current head and compile the
		// workflow as it exists there — the stored version goes stale
		// between syncs.
		sha := s.resolveTriggerSHA(ctx, p, ref, mcpArgStringOr(call.Arguments, "sha"))
		if p.RepoFullName != "" && sha != "" {
			if v, _, verr := s.workflowAtSHA(ctx, p.OrgID, p.RepoFullName, p.ID, wf, sha, false); verr == nil {
				version = v
			}
		}
		// A manual dispatch against a PR ref carries the same pull_request
		// payload fields the webhook path synthesizes.
		if (event == "pull_request" || event == "pull_request_target") && p.RepoFullName != "" {
			if num, ok := prNumberFromRef(ref); ok {
				if gh, gerr := s.githubClientForOrg(ctx, p.OrgID, p.RepoFullName); gerr == nil {
					if pr, perr := gh.PullRequest(ctx, p.RepoFullName, num); perr == nil {
						source["pr_number"] = pr.Number
						source["head_ref"] = pr.Head.Ref
						source["head_sha"] = pr.Head.SHA
						source["head_repo"] = pr.Head.RepoFullName
						source["head_repo_fork"] = pr.Head.RepoFork
						source["base_ref"] = pr.Base.Ref
						source["base_sha"] = pr.Base.SHA
					}
				}
			}
		}
		// Label-pool tokens may only dispatch workflows that fit their pool.
		if labels := tokenLabels(c); len(labels) > 0 {
			var plan workflows.Plan
			if len(version.Parsed) == 0 || json.Unmarshal(version.Parsed, &plan) != nil {
				err = fmt.Errorf("this token is limited to a runner pool and the workflow plan could not be checked")
				break
			}
			if msg := runsOnDenial(labels, plan.Jobs); msg != "" {
				err = fmt.Errorf("%s", msg)
				break
			}
		}
		var targetRunners []string
		if raw, ok := mcpArgRaw(call.Arguments, "runners"); ok {
			_ = json.Unmarshal(raw, &targetRunners)
		}
		eachFlag, _ := mcpArgBool(call.Arguments, "each_runner")
		eachRunner := eachFlag || len(targetRunners) > 0
		splitN := mcpArgInt(call.Arguments, "split", 0)
		splitAuto, _ := mcpArgBool(call.Arguments, "split_auto")
		var run store.Run
		run, err = s.Orch.StartRun(ctx, store.CreateRunParams{
			ProjectID:         p.ID,
			WorkflowID:        wf.ID,
			WorkflowVersionID: version.ID,
			Event:             event,
			Ref:               ref,
			SHA:               firstNonEmpty(sha, version.CommitSHA),
			Actor:             actorFor(c, user),
			TrustLevel:        "trusted",
			Source:            source,
			Inputs:            inputs,
			DispatchTokenID:   dispatchTokenID(c),
			EachRunner:        eachRunner,
			RunnerNames:       targetRunners,
			SplitN:            splitN,
			SplitAuto:         splitAuto,
		})
		if err == nil {
			s.Store.Audit(ctx, user.OrgID, &user.ID, "run.trigger", run.ID.String())
			out = run
		}
	case "kern_rerun_run":
		// Mirror POST /runs/:id/rerun (write scope).
		if !scopeAllows(c, "write") {
			err = fmt.Errorf("token requires the write scope")
			break
		}
		id, perr := s.mcpResolveRunID(c, mcpArgStringOr(call.Arguments, "run_id"))
		if perr != nil {
			err = perr
			break
		}
		orig, rerr := s.Store.Run(ctx, id)
		if rerr == nil && orig.OrgID != user.OrgID {
			rerr = fmt.Errorf("run not found")
		}
		if rerr != nil {
			err = rerr
			break
		}
		// failed=true or jobs=[name] re-run the finished run's jobs in
		// place — gh rerun --failed semantics.
		failed, _ := mcpArgBool(call.Arguments, "failed")
		var jobNames []string
		if raw, ok := mcpArgRaw(call.Arguments, "jobs"); ok {
			_ = json.Unmarshal(raw, &jobNames)
		}
		if failed || len(jobNames) > 0 {
			n, rjerr := s.Store.RerunJobs(ctx, orig.ID, jobNames, dispatchTokenID(c))
			if rjerr != nil {
				err = rjerr
				break
			}
			if s.Orch != nil {
				s.Orch.TriggerTick()
			}
			s.auditAs(ctx, c, user, "run.rerun_jobs", orig.ID.String())
			var run store.Run
			run, err = s.Store.Run(ctx, orig.ID)
			if err == nil {
				out = map[string]any{"run": run, "jobs": n}
			}
			break
		}
		if ver, verr := s.Store.WorkflowVersion(ctx, orig.WorkflowVersionID); verr == nil {
			if msg := mcpLabelDenial(c, ver.Parsed); msg != "" {
				err = fmt.Errorf("%s", msg)
				break
			}
		}
		var source map[string]any
		_ = json.Unmarshal(orig.Source, &source)
		var run store.Run
		run, err = s.Orch.StartRun(ctx, store.CreateRunParams{
			ProjectID:         orig.ProjectID,
			WorkflowID:        orig.WorkflowID,
			WorkflowVersionID: orig.WorkflowVersionID,
			Event:             orig.Event,
			Ref:               orig.Ref,
			SHA:               orig.SHA,
			CommitMessage:     orig.CommitMessage,
			Actor:             actorFor(c, user),
			TrustLevel:        orig.TrustLevel,
			Source:            source,
			ConcurrencyGroup:  orig.ConcurrencyGroup,
			DispatchTokenID:   dispatchTokenID(c),
		})
		if err == nil {
			// Re-triggering a cancelled run retires the cancelled entry
			// from the default lists; the row stays reachable by id.
			if orig.Status == "cancelled" || orig.Conclusion == "cancelled" {
				_, _ = s.Store.ClearRun(ctx, orig.ID)
			}
			s.auditAs(ctx, c, user, "run.rerun", orig.ID.String())
			out = run
		}
	case "kern_list_secrets":
		// Names and scopes only — secret values never leave the store.
		var projectID, envID *uuid.UUID
		if slug := mcpArgStringOr(call.Arguments, "project"); slug != "" {
			p, perr := s.Store.Project(ctx, user.OrgID, slug)
			if perr != nil {
				err = perr
				break
			}
			projectID = &p.ID
		}
		if envName := mcpArgStringOr(call.Arguments, "environment"); envName != "" {
			if projectID == nil {
				err = fmt.Errorf("environment scope requires project")
				break
			}
			env, eerr := s.Store.Environment(ctx, *projectID, envName)
			if eerr != nil {
				err = eerr
				break
			}
			envID = &env.ID
		}
		var rows []store.Secret
		if projectID == nil && envID == nil {
			rows, err = s.Store.AllSecrets(ctx, user.OrgID)
		} else {
			rows, err = s.Store.Secrets(ctx, user.OrgID, projectID, envID)
		}
		if err == nil {
			out = map[string]any{"secrets": secretSummaries(rows)}
		}
	case "kern_set_runner_drain":
		// Mirror POST /runners/:id/drain — admin scope plus admin role.
		if !scopeAllows(c, "admin") {
			err = fmt.Errorf("token requires the admin scope")
			break
		}
		if roleRank(user.Role) < roleRank("admin") {
			err = fmt.Errorf("requires the admin role")
			break
		}
		name := mcpArgStringOr(call.Arguments, "runner")
		draining, dok := mcpArgBool(call.Arguments, "draining")
		if name == "" || !dok {
			err = fmt.Errorf("runner and draining are required")
			break
		}
		runners, rerr := s.Store.Runners(ctx, user.OrgID)
		if rerr != nil {
			err = rerr
			break
		}
		var target *store.Runner
		for i := range runners {
			if runners[i].ID.String() == name || runners[i].Name == name {
				target = &runners[i]
				break
			}
		}
		if target == nil {
			err = fmt.Errorf("runner %q not found", name)
			break
		}
		if derr := s.Store.SetRunnerDraining(ctx, user.OrgID, target.ID, draining); derr != nil {
			err = derr
			break
		}
		s.Store.Audit(ctx, user.OrgID, &user.ID, "runner.drain",
			fmt.Sprintf("%s draining=%t", target.ID, draining))
		out = map[string]any{"runner": target.Name, "id": target.ID, "draining": draining}
	case "kern_approve_run", "kern_cancel_run":
		// Mirror the HTTP gates: cancel needs write scope, approve needs
		// admin scope plus the admin role (same as POST /runs/:id/approve).
		need := "write"
		if call.Name == "kern_approve_run" {
			need = "admin"
		}
		if !scopeAllows(c, need) {
			err = fmt.Errorf("token requires the %s scope", need)
			break
		}
		id, perr := s.mcpResolveRunID(c, mcpArgStringOr(call.Arguments, "run_id"))
		if perr != nil {
			err = perr
			break
		}
		// Tenant check before any mutation: a foreign run id must look
		// identical to a missing one (#368).
		if r, rerr := s.Store.Run(ctx, id); rerr != nil {
			err = rerr
			break
		} else if r.OrgID != user.OrgID {
			err = fmt.Errorf("run not found")
			break
		}
		if call.Name == "kern_approve_run" {
			if roleRank(user.Role) < roleRank("admin") {
				err = fmt.Errorf("requires the admin role")
				break
			}
			err = s.Store.ApproveRunHold(ctx, id)
			if err == nil {
				if s.Orch != nil {
					s.Orch.TriggerTick()
				}
				s.Store.Audit(ctx, user.OrgID, &user.ID, "run.approve", id.String())
				out = mcpText("run %s approved", id)
			}
		} else {
			var run store.Run
			run, err = s.Store.CancelRun(ctx, id)
			if err == nil {
				s.auditAs(ctx, c, user, "run.cancel", id.String())
				out = run
			}
		}
	case "kern_diagnose_run":
		runID, perr := uuid.Parse(mcpArgStringOr(call.Arguments, "run_id"))
		if perr != nil {
			err = fmt.Errorf("run_id must be a UUID")
			break
		}
		out, err = s.mcpDiagnoseRun(ctx, user, runID,
			mcpArgInt(call.Arguments, "tail", 8192),
			mcpArgInt(call.Arguments, "max_steps", 5),
			mcpArgInt(call.Arguments, "max_bytes", 16384))
	case "kern_search_logs":
		q := strings.TrimSpace(mcpArgStringOr(call.Arguments, "q"))
		if q == "" {
			err = fmt.Errorf("q is required")
			break
		}
		var runID uuid.UUID
		if v := mcpArgStringOr(call.Arguments, "run"); v != "" {
			var perr error
			runID, perr = uuid.Parse(v)
			if perr != nil {
				err = fmt.Errorf("run must be a uuid")
				break
			}
		}
		sctx, cancel := context.WithTimeout(ctx, logSearchDeadline)
		hits, stepsSeen, scanned, truncated, lerr := s.logSearchHits(sctx, user.OrgID, q,
			mcpArgStringOr(call.Arguments, "project"), runID,
			mcpArgInt(call.Arguments, "limit", logSearchDefaultHit))
		cancel()
		if lerr != nil {
			err = lerr
			break
		}
		out = map[string]any{"hits": hits, "steps_scanned": stepsSeen,
			"bytes_scanned": scanned, "truncated": truncated}
	case "kern_wait_run":
		runID, perr := uuid.Parse(mcpArgStringOr(call.Arguments, "run_id"))
		if perr != nil {
			err = fmt.Errorf("run_id must be a UUID")
			break
		}
		timeout := mcpArgInt(call.Arguments, "timeout", 120)
		if timeout <= 0 || timeout > 600 {
			timeout = 120
		}
		out, err = s.mcpWaitRun(ctx, user, runID, time.Duration(timeout)*time.Second,
			s.mcpProgressFn(c, req))
	case "kern_list_artifacts":
		runID, perr := uuid.Parse(mcpArgStringOr(call.Arguments, "run_id"))
		if perr != nil {
			err = fmt.Errorf("run_id must be a UUID")
			break
		}
		out, err = s.Store.Artifacts(ctx, user.OrgID, &runID, 200)
	case "kern_create_preview":
		if !scopeAllows(c, "write") {
			err = fmt.Errorf("token requires the write scope")
			break
		}
		var jobID uuid.UUID
		jobID, err = s.mcpResolveJobID(ctx, user.OrgID, mcpArgStringOr(call.Arguments, "job_id"))
		if err != nil {
			break
		}
		port := mcpArgInt(call.Arguments, "port", 0)
		var pv store.Preview
		var previewURL string
		pv, previewURL, err = s.createPreviewForJob(ctx, user, jobID, port)
		if err == nil {
			out = map[string]any{"preview": previewJSON(pv), "url": previewURL}
		}
	case "kern_list_previews":
		var jobID uuid.UUID
		jobID, err = s.mcpResolveJobID(ctx, user.OrgID, mcpArgStringOr(call.Arguments, "job_id"))
		if err != nil {
			break
		}
		var job store.Job
		job, err = s.Store.Job(ctx, jobID)
		if err == nil {
			var run store.Run
			run, err = s.Store.Run(ctx, job.RunID)
			if err == nil && run.OrgID != user.OrgID {
				err = fmt.Errorf("job not found")
			}
		}
		if err == nil {
			var rows []store.Preview
			rows, err = s.Store.PreviewsForJob(ctx, jobID)
			if err == nil {
				views := make([]gin.H, len(rows))
				for i, pv := range rows {
					views[i] = previewJSON(pv)
				}
				out = map[string]any{"previews": views}
			}
		}
	case "kern_revoke_preview":
		if !scopeAllows(c, "write") {
			err = fmt.Errorf("token requires the write scope")
			break
		}
		previewID, perr := uuid.Parse(mcpArgStringOr(call.Arguments, "preview_id"))
		if perr != nil {
			err = fmt.Errorf("preview_id must be a UUID")
			break
		}
		var revoked bool
		revoked, err = s.Store.RevokePreview(ctx, user.OrgID, previewID)
		if err == nil && !revoked {
			err = fmt.Errorf("preview not found")
		}
		if err == nil {
			s.previews.close(previewID)
			s.Store.Audit(ctx, user.OrgID, &user.ID, "preview.revoke", previewID.String())
			out = map[string]any{"ok": true}
		}
	case "kern_sync_project":
		p, perr := s.Store.Project(ctx, user.OrgID, mcpArgStringOr(call.Arguments, "project"))
		if perr != nil {
			err = perr
			break
		}
		out, err = s.syncProjectData(ctx, user, p)
	case "kern_remediate_job":
		jobID, perr := uuid.Parse(mcpArgStringOr(call.Arguments, "job_id"))
		step := mcpArgInt(call.Arguments, "step", 0)
		if perr != nil || step <= 0 {
			err = fmt.Errorf("job_id must be a UUID and step a positive number")
			break
		}
		var fix []string
		fix, err = s.Store.ApproveRemediation(ctx, user.OrgID, jobID, step)
		if err == nil {
			s.Store.AuditMeta(ctx, user.OrgID, &user.ID, "remediation.approve",
				fmt.Sprintf("job %s step %d", jobID, step), map[string]any{"fix": fix})
			out = map[string]any{"ok": true, "requeued": true}
		}
	case "kern_approve_deployment":
		jobID, perr := uuid.Parse(mcpArgStringOr(call.Arguments, "job_id"))
		if perr != nil {
			err = fmt.Errorf("job_id must be a UUID")
			break
		}
		var dep store.Deployment
		var released bool
		dep, released, err = s.Store.ApproveDeployment(ctx, user.OrgID, jobID, user.ID, user.Email, user.Role)
		if err == nil {
			s.Store.Audit(ctx, user.OrgID, &user.ID, "deployment.approve",
				dep.EnvironmentName+" job "+jobID.String())
			out = map[string]any{"deployment": dep, "released": released}
		}
	case "kern_doctor":
		out, err = s.mcpDoctor(ctx, user, mcpArgStringOr(call.Arguments, "project"))
	case "kern_predict_run":
		out, err = s.mcpPredictRun(ctx, user, mcpArgStringOr(call.Arguments, "project"),
			mcpArgStringOr(call.Arguments, "workflow"))
	case "kern_optimize_project":
		out, err = s.mcpOptimizeProject(ctx, user, mcpArgStringOr(call.Arguments, "project"))
	case "kern_list_flakes":
		out, err = s.mcpListFlakes(ctx, user, mcpArgStringOr(call.Arguments, "project"))
	case "kern_exec_job":
		// Mirror POST /jobs/:id/exec exactly: exec enters a trusted job's
		// environment, so it stays behind admin role plus admin token scope.
		if !scopeAllows(c, "admin") {
			err = fmt.Errorf("token requires the admin scope")
			break
		}
		if roleRank(user.Role) < roleRank("admin") {
			err = fmt.Errorf("requires the admin role")
			break
		}
		jobID, perr := uuid.Parse(mcpArgStringOr(call.Arguments, "job_id"))
		command := strings.TrimSpace(mcpArgStringOr(call.Arguments, "command"))
		if perr != nil || command == "" {
			err = fmt.Errorf("job_id must be a UUID and command is required")
			break
		}
		out, err = s.mcpExecJob(ctx, user, jobID, command,
			mcpArgInt(call.Arguments, "timeout", 60),
			mcpArgInt(call.Arguments, "tail", 8192))
	case "kern_mint_agent_token":
		out, err = s.mcpMintAgentToken(c, user, call.Arguments)
	default:
		r := rpcErr(req.ID, -32602, "unknown tool "+call.Name)
		return &r
	}
	if err != nil {
		msg := err.Error()
		if errors.Is(err, store.ErrNotFound) || strings.Contains(msg, "no rows") {
			msg = "not found"
		}
		r := rpcOK(req.ID, map[string]any{
			"isError": true,
			"content": []map[string]any{{"type": "text", "text": msg}},
		})
		return &r
	}
	var env map[string]any
	if m, ok := out.(map[string]any); ok && m["content"] != nil {
		env = m
	} else {
		env, err = mcpJSON(out)
		if err != nil {
			r := rpcErr(req.ID, -32603, "encode result")
			return &r
		}
	}
	r := rpcOK(req.ID, env)
	return &r
}

// mcpToolAllowed confines a project-scoped token to its projects — the same
// boundary constrainGrant draws on the REST surface. Unscoped tokens pass.
func (s *Server) mcpToolAllowed(c *gin.Context, name string, args map[string]json.RawMessage) error {
	granted := tokenProjects(c)
	if len(granted) == 0 {
		return nil
	}
	ctx := c.Request.Context()
	runProjectSlug := func(runID uuid.UUID) (string, bool) {
		run, err := s.Store.Run(ctx, runID)
		if err != nil {
			return "", false
		}
		p, err := s.Store.ProjectByID(ctx, run.ProjectID)
		if err != nil {
			return "", false
		}
		return p.Slug, true
	}
	pr := tokenPR(c)
	if pr > 0 && !mcpPRTools[name] {
		return fmt.Errorf("tool %q is not available to a token limited to pull request #%d", name, pr)
	}
	// runInGrant also holds a PR-scoped token to its pull request.
	runInGrant := func(runID uuid.UUID) bool {
		run, err := s.Store.Run(ctx, runID)
		if err != nil {
			return false
		}
		if pr > 0 && runPR(run) != pr {
			return false
		}
		p, err := s.Store.ProjectByID(ctx, run.ProjectID)
		return err == nil && grantHas(granted, p.Slug)
	}
	runAllowed := func(key string) bool {
		id, err := uuid.Parse(mcpArgStringOr(args, key))
		return err == nil && runInGrant(id)
	}
	projectDenied := fmt.Errorf("project must be one of this token's projects")
	switch name {
	case "kern_list_projects":
		// Result rows are filtered to granted slugs in the handler.
	case "kern_list_runs", "kern_get_project", "kern_trigger_run", "kern_exec_command", "kern_sync_project",
		"kern_predict_run", "kern_optimize_project", "kern_list_flakes", "kern_exec_repro":
		if !grantHas(granted, mcpArgStringOr(args, "project")) {
			return projectDenied
		}
	case "kern_doctor":
		// Scoped tokens must scope the report to a granted project.
		if !grantHas(granted, mcpArgStringOr(args, "project")) {
			return projectDenied
		}
	case "kern_exec_job":
		// The matching REST route is outside grantRouteAllowed. Exec enters a
		// trusted job's environment, so scoped tokens must never reach it.
		return fmt.Errorf("tool %q is not available to project-scoped tokens", name)
	case "kern_remediate_job", "kern_approve_deployment", "kern_create_preview", "kern_list_previews":
		jobID, perr := uuid.Parse(mcpArgStringOr(args, "job_id"))
		if perr != nil {
			return fmt.Errorf("job_id must be a UUID")
		}
		job, jerr := s.Store.Job(ctx, jobID)
		if jerr != nil {
			return fmt.Errorf("job is outside this token's projects")
		}
		slug, ok := runProjectSlug(job.RunID)
		if !ok || !grantHas(granted, slug) {
			return fmt.Errorf("job is outside this token's projects")
		}
	case "kern_revoke_preview":
		previewID, perr := uuid.Parse(mcpArgStringOr(args, "preview_id"))
		if perr != nil {
			return fmt.Errorf("preview_id must be a UUID")
		}
		pv, verr := s.Store.Preview(ctx, previewID)
		if verr != nil || !runInGrant(pv.RunID) {
			return fmt.Errorf("preview is outside this token's projects")
		}
	case "kern_mint_agent_token":
		// Narrowing happens in the handler — scoped tokens may only mint
		// tokens for their own granted projects/labels.
	case "kern_get_run", "kern_rerun_run", "kern_approve_run", "kern_cancel_run",
		"kern_diagnose_run", "kern_wait_run", "kern_list_artifacts":
		if !runAllowed("run_id") {
			return fmt.Errorf("run is outside this token's projects")
		}
	case "kern_search_logs":
		if run := mcpArgStringOr(args, "run"); run != "" {
			if !runAllowed("run") {
				return fmt.Errorf("run is outside this token's projects")
			}
		} else if !grantHas(granted, mcpArgStringOr(args, "project")) {
			return projectDenied
		}
	case "kern_step_log":
		jobID, perr := uuid.Parse(mcpArgStringOr(args, "job_id"))
		if perr != nil {
			return fmt.Errorf("job_id must be a UUID")
		}
		job, jerr := s.Store.Job(ctx, jobID)
		if jerr != nil || !runInGrant(job.RunID) {
			return fmt.Errorf("job is outside this token's grant")
		}
	case "kern_list_secrets":
		if slug := mcpArgStringOr(args, "project"); slug == "" || !grantHas(granted, slug) {
			return projectDenied
		}
	default:
		return fmt.Errorf("tool %q is not available to project-scoped tokens", name)
	}
	return nil
}

func mcpArgStringOr(args map[string]json.RawMessage, key string) string {
	s, _ := mcpArgString(args, key)
	return s
}

// mcpArgRaw returns the raw JSON value of one tool argument.
func mcpArgRaw(args map[string]json.RawMessage, key string) (json.RawMessage, bool) {
	raw, ok := args[key]
	return raw, ok
}

func mcpArgBool(args map[string]json.RawMessage, key string) (bool, bool) {
	raw, ok := mcpArgRaw(args, key)
	if !ok {
		return false, false
	}
	var b bool
	if json.Unmarshal(raw, &b) != nil {
		return false, false
	}
	return b, true
}

func mcpArgStringSlice(args map[string]json.RawMessage, key string) []string {
	raw, ok := mcpArgRaw(args, key)
	if !ok {
		return nil
	}
	var list []string
	if json.Unmarshal(raw, &list) == nil {
		return list
	}
	var one string
	if json.Unmarshal(raw, &one) == nil && strings.TrimSpace(one) != "" {
		return []string{one}
	}
	return nil
}

// mcpResolveWorkflow accepts a workflow UUID, exact path/name, or basename —
// the same resolution the CLI applies for `kern runs trigger`.
func (s *Server) mcpResolveWorkflow(ctx context.Context, projectID uuid.UUID, want string) (store.Workflow, error) {
	if id, perr := uuid.Parse(want); perr == nil {
		wf, err := s.Store.WorkflowByID(ctx, id)
		if err != nil || wf.ProjectID != projectID {
			return store.Workflow{}, fmt.Errorf("workflow not found in this project")
		}
		return wf, nil
	}
	wfs, err := s.Store.Workflows(ctx, projectID)
	if err != nil {
		return store.Workflow{}, err
	}
	var matches []store.Workflow
	for _, w := range wfs {
		if w.Path == want || w.Name == want || path.Base(w.Path) == want {
			matches = append(matches, w)
		}
	}
	switch len(matches) {
	case 0:
		return store.Workflow{}, fmt.Errorf("no workflow matching %q", want)
	case 1:
		return matches[0], nil
	default:
		return store.Workflow{}, fmt.Errorf("workflow %q is ambiguous", want)
	}
}

// mcpDiagnoseRun builds the single-call failure bundle kern_diagnose_run
// returns: run state, jobs with their steps, tails of the failed steps'
// logs, and the runner map an agent needs to triage in one round trip.
func (s *Server) mcpDiagnoseRun(ctx context.Context, user store.User, runID uuid.UUID, tail, maxSteps, maxBytes int) (map[string]any, error) {
	if tail <= 0 || tail > 1<<20 {
		tail = 8192
	}
	if maxSteps <= 0 || maxSteps > 20 {
		maxSteps = 5
	}
	if maxBytes <= 0 || maxBytes > 1<<20 {
		maxBytes = 16384 // one tool call ≈ one context page
	}
	run, err := s.Store.Run(ctx, runID)
	if err != nil {
		return nil, err
	}
	if run.OrgID != user.OrgID {
		return nil, fmt.Errorf("run not found")
	}
	jobs, err := s.Store.JobsForRun(ctx, runID)
	if err != nil {
		return nil, err
	}
	type stepView struct {
		store.Step
		LogTail string `json:"log_tail,omitempty"`
	}
	type jobView struct {
		store.Job
		Steps      []stepView `json:"steps"`
		RunnerName string     `json:"runner_name,omitempty"`
	}
	runners, _ := s.Store.Runners(ctx, user.OrgID)
	names := map[uuid.UUID]string{}
	for _, r := range runners {
		names[r.ID] = r.Name
	}
	views := make([]jobView, 0, len(jobs))
	tailed, budget := 0, maxBytes
	for _, j := range jobs {
		steps, err := s.Store.StepsForJob(ctx, j.ID)
		if err != nil {
			return nil, err
		}
		sv := make([]stepView, 0, len(steps))
		for _, st := range steps {
			v := stepView{Step: st}
			if tailed < maxSteps && budget > 0 && st.Conclusion == "failure" && st.LogRef != "" {
				want := tail
				if want > budget {
					want = budget
				}
				size := st.LogBytes
				offset := int64(0)
				if size > int64(want) {
					offset = size - int64(want)
				}
				if data, _, rerr := s.blobStore(ctx).ReadFrom(st.LogRef, offset, want); rerr == nil {
					v.LogTail = string(data)
					budget -= len(data)
					tailed++
				}
			}
			sv = append(sv, v)
		}
		jv := jobView{Job: j, Steps: sv}
		if j.RunnerID != nil {
			jv.RunnerName = names[*j.RunnerID]
		}
		views = append(views, jv)
	}
	return map[string]any{
		"verdict":     mcpVerdict(jobs, run.Classification),
		"run_context": mcpRunContext(run),
		"run":         run,
		"jobs":        views,
	}, nil
}

// mcpVerdict folds job classifications into the failure bundle's headline:
// what kind of failure this is, whether a retry is worth anything, and how
// sure the classification is.
func mcpVerdict(jobs []store.Job, runClass string) map[string]any {
	kind := ""
	failed := 0
	for _, j := range jobs {
		if j.Conclusion != "failure" {
			continue
		}
		failed++
		if kind == "" && j.Classification != "" {
			kind = j.Classification
		}
	}
	if kind == "" {
		kind = runClass
	}
	if failed == 0 && kind == "" {
		return map[string]any{"class": "none", "retryable": false, "confidence": "high",
			"summary": "run did not fail"}
	}
	class, retryable := "code", false
	switch {
	case transientRetryKinds[kind]:
		class, retryable = "flake", true
	case map[string]bool{
		"ghcr_token": true, "github_token_scope": true, "missing_binary": true,
		"missing_library": true, "permission_denied": true, "unsupported_action": true,
		"pnpm_store": true, "stale_lock": true,
	}[kind]:
		class = "config"
	case kind == "script_failure", kind == "prepare", kind == "":
		class = "code"
	case kind == "step_timeout", kind == "timeout", kind == "infra":
		class, retryable = "infra", true
	}
	confidence := "low"
	if kind != "" {
		confidence = "medium"
	}
	for _, j := range jobs {
		if j.Conclusion == "failure" && j.Classification != "" {
			confidence = "high"
			break
		}
	}
	return map[string]any{
		"class":      class,
		"retryable":  retryable,
		"confidence": confidence,
		"summary":    fmt.Sprintf("%d job(s) failed%s", failed, map[bool]string{true: " — " + kind, false: ""}[kind != ""]),
	}
}

// mcpRunContext is the repository slice of the bundle: what to check out to
// reproduce the failure.
func mcpRunContext(run store.Run) map[string]any {
	ctx := map[string]any{
		"project":    run.ProjectSlug,
		"workflow":   run.WorkflowName,
		"ref":        run.Ref,
		"sha":        run.SHA,
		"event":      run.Event,
		"actor":      run.Actor,
		"run_number": run.RunNumber,
	}
	if len(run.Source) > 0 {
		var srcAny struct {
			PR json.RawMessage `json:"pr_number"`
		}
		if json.Unmarshal(run.Source, &srcAny) == nil && len(srcAny.PR) > 0 {
			var n int
			var s string
			if json.Unmarshal(srcAny.PR, &n) == nil {
				ctx["pr_number"] = n
			} else if json.Unmarshal(srcAny.PR, &s) == nil {
				ctx["pr_number"] = s
			}
		}
	}
	return ctx
}

// mcpWaitRun polls until the run reaches a terminal status or the timeout
// lapses — an agent blocking on a result burns one call instead of polling.
func (s *Server) mcpWaitRun(ctx context.Context, user store.User, runID uuid.UUID, timeout time.Duration,
	progress func(total, done int, msg string)) (map[string]any, error) {
	deadline := time.Now().Add(timeout)
	for {
		run, err := s.Store.Run(ctx, runID)
		if err != nil {
			return nil, err
		}
		if run.OrgID != user.OrgID {
			return nil, fmt.Errorf("run not found")
		}
		switch run.Status {
		case "completed", "cancelled":
			return map[string]any{"run": run, "terminal": true}, nil
		}
		if progress != nil {
			jobs, _ := s.Store.JobsForRun(ctx, runID)
			done := 0
			for _, j := range jobs {
				if j.Status == "completed" {
					done++
				}
			}
			progress(len(jobs), done, "run "+run.Status)
		}
		if time.Now().After(deadline) {
			return map[string]any{"run": run, "terminal": false}, nil
		}
		select {
		case <-ctx.Done():
			return map[string]any{"run": run, "terminal": false, "note": "client disconnected"}, nil
		case <-time.After(2 * time.Second):
		}
	}
}

// mcpDoctor composes the deployment-health bundle: database reachability,
// queue depth, runner fleet shape, and recent run stats — the first call an
// agent makes when something looks wrong.
func (s *Server) mcpDoctor(ctx context.Context, user store.User, project string) (map[string]any, error) {
	out := map[string]any{}
	dbCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	dbErr := s.Store.Pool().Ping(dbCtx)
	cancel()
	out["database"] = map[string]any{"reachable": dbErr == nil}
	if dbErr != nil {
		out["database"].(map[string]any)["error"] = "database unreachable"
	}
	out["uptime_seconds"] = int(time.Since(s.Started).Seconds())
	out["version"] = version.Version

	ov, err := s.Store.Overview(ctx, user.OrgID)
	if err != nil {
		return nil, err
	}
	out["queue"] = map[string]any{
		"jobs_queued":      ov.JobsQueued,
		"jobs_running":     ov.JobsRunning,
		"avg_wait_seconds": int(ov.AvgQueueSeconds),
		"p95_wait_seconds": int(ov.P95QueueSeconds),
		"runs_active":      ov.RunsActive,
		"avg_run_seconds":  int(ov.AvgRunSeconds),
	}
	runners, err := s.Store.Runners(ctx, user.OrgID)
	if err != nil {
		return nil, err
	}
	online, draining := 0, 0
	for _, r := range runners {
		if r.Status == "online" {
			online++
		}
		if r.Draining {
			draining++
		}
	}
	out["runners"] = map[string]any{
		"total": len(runners), "online": online, "draining": draining,
	}
	if project != "" {
		p, err := s.Store.Project(ctx, user.OrgID, project)
		if err != nil {
			return nil, err
		}
		counts, err := s.Store.RunCounts(ctx, user.OrgID, &p.ID, false)
		if err != nil {
			return nil, err
		}
		failed, completed := counts["failed"], counts["completed"]
		rate := 0.0
		if completed > 0 {
			rate = float64(failed) / float64(completed)
		}
		out["project"] = map[string]any{
			"slug":           project,
			"runs_running":   counts["running"],
			"runs_completed": completed,
			"runs_failed":    failed,
			"failure_rate":   rate,
			"median_seconds": counts["median_seconds"],
		}
	}
	return out, nil
}

// mcpPredictRun estimates queue wait + duration for the next run on a
// project. Queue wait scales the measured average by queued-per-runner;
// duration is the project's median run time. A honest estimate, not a
// scheduler promise.
func (s *Server) mcpPredictRun(ctx context.Context, user store.User, project, workflow string) (map[string]any, error) {
	p, err := s.Store.Project(ctx, user.OrgID, project)
	if err != nil {
		return nil, err
	}
	counts, err := s.Store.RunCounts(ctx, user.OrgID, &p.ID, false)
	if err != nil {
		return nil, err
	}
	ov, err := s.Store.Overview(ctx, user.OrgID)
	if err != nil {
		return nil, err
	}
	runners := ov.RunnersOnline
	if runners < 1 {
		runners = 1
	}
	// Queued jobs ahead of us share the online fleet; each adds roughly
	// the average job wait to the expected wait.
	wait := ov.AvgQueueSeconds * (1.0 + float64(ov.JobsQueued)/float64(runners))
	dur := counts["median_seconds"]
	return map[string]any{
		"project":                project,
		"workflow":               workflow,
		"estimated_wait_seconds": int(wait),
		"estimated_run_seconds":  dur,
		"jobs_queued":            ov.JobsQueued,
		"runners_online":         ov.RunnersOnline,
		"basis":                  "avg queue wait scaled by queued/runners; median project run duration",
	}, nil
}

// mcpOptimizeProject turns project stats into concrete tuning suggestions —
// the same levers a human operator would check, in order.
func (s *Server) mcpOptimizeProject(ctx context.Context, user store.User, project string) (map[string]any, error) {
	p, err := s.Store.Project(ctx, user.OrgID, project)
	if err != nil {
		return nil, err
	}
	counts, err := s.Store.RunCounts(ctx, user.OrgID, &p.ID, false)
	if err != nil {
		return nil, err
	}
	ov, err := s.Store.Overview(ctx, user.OrgID)
	if err != nil {
		return nil, err
	}
	var suggestions []map[string]string
	add := func(area, suggestion string) {
		suggestions = append(suggestions, map[string]string{"area": area, "suggestion": suggestion})
	}
	completed := counts["completed"]
	failed := counts["failed"]
	if completed > 10 && float64(failed)/float64(completed) > 0.2 {
		add("reliability", fmt.Sprintf(
			"%.0f%% of runs fail — review the failure feed for a dominant classification before adding compute",
			100*float64(failed)/float64(completed)))
	}
	if ov.AvgQueueSeconds > 60 && ov.JobsQueued > ov.RunnersOnline {
		add("capacity", fmt.Sprintf(
			"queue wait averages %ds with %d jobs queued against %d online runners — add runners or raise concurrency",
			int(ov.AvgQueueSeconds), ov.JobsQueued, ov.RunnersOnline))
	}
	if med := counts["median_seconds"]; med > 30*60 {
		add("duration", fmt.Sprintf(
			"median run is %dm — split long test suites across jobs (`kern split --timings`) and cache dependency dirs",
			med/60))
	}
	if len(suggestions) == 0 {
		add("general", "no obvious bottleneck — queue wait, failure rate and median duration are all in normal range")
	}
	return map[string]any{
		"project":     project,
		"stats":       counts,
		"suggestions": suggestions,
	}, nil
}

// mcpListFlakes returns the project's flaky tests over the default window.
func (s *Server) mcpListFlakes(ctx context.Context, user store.User, project string) (map[string]any, error) {
	if project == "" {
		return nil, fmt.Errorf("project is required")
	}
	p, err := s.Store.Project(ctx, user.OrgID, project)
	if err != nil {
		return nil, err
	}
	flakes, err := s.Store.ProjectFlakes(ctx, user.OrgID, p.ID,
		store.FlakeWindowDays, store.FlakeFlipRateThreshold)
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"project":     p.Slug,
		"window_days": store.FlakeWindowDays,
		"threshold":   store.FlakeFlipRateThreshold,
		"flakes":      flakes,
	}, nil
}

// mcpMintAgentToken issues a short-lived scoped token for an agent session.
// The grants mirror the REST createToken rules: a scoped caller can only
// narrow its own projects/labels, never widen.
func (s *Server) mcpMintAgentToken(c *gin.Context, user store.User, args map[string]json.RawMessage) (map[string]any, error) {
	name := strings.TrimSpace(mcpArgStringOr(args, "name"))
	if name == "" {
		return nil, fmt.Errorf("name is required")
	}
	ttl := mcpArgInt(args, "ttl_minutes", 60)
	if ttl <= 0 || ttl > 1440 {
		ttl = 60
	}
	scopes := []string{"read"}
	if w, _ := mcpArgBool(args, "write"); w {
		scopes = []string{"read", "write"}
	}
	var projects, labels []string
	if raw, ok := mcpArgRaw(args, "projects"); ok {
		_ = json.Unmarshal(raw, &projects)
	}
	if raw, ok := mcpArgRaw(args, "labels"); ok {
		_ = json.Unmarshal(raw, &labels)
	}
	var err error
	if projects, err = cleanGrantList("project", projects, true); err != nil {
		return nil, err
	}
	if labels, err = cleanGrantList("label", labels, false); err != nil {
		return nil, err
	}
	// A scoped token must not mint a wider one — same check createToken runs.
	if c.GetString(ctxAuthKind) == "api_token" {
		if !scopeAllows(c, maxScope(scopes)) {
			return nil, fmt.Errorf("token cannot mint a broader scope than its own")
		}
		if err := narrowList("project", tokenProjects(c), projects); err != nil {
			return nil, err
		}
		if err := narrowList("label", tokenLabels(c), labels); err != nil {
			return nil, err
		}
	}
	expires := time.Now().Add(time.Duration(ttl) * time.Minute)
	token, hash, err := auth.NewToken(auth.APIPrefix)
	if err != nil {
		return nil, err
	}
	rec, err := s.Store.CreateAPIToken(c.Request.Context(), user.ID, name,
		auth.TokenPrefix(token), hash, scopes, &expires, projects, labels, 0)
	if err != nil {
		return nil, err
	}
	s.Store.AuditMeta(c.Request.Context(), user.OrgID, &user.ID, "token.create", name,
		map[string]any{"scopes": scopes, "projects": projects, "labels": labels, "agent": true})
	return map[string]any{
		"token":      token,
		"id":         rec.ID,
		"prefix":     rec.Prefix,
		"scopes":     scopes,
		"projects":   projects,
		"labels":     labels,
		"expires_at": expires.UTC().Format(time.RFC3339),
		"note":       "shown once — store it securely",
	}, nil
}

// mcpExecJob runs a command inside a live job's container through the exec
// subsystem — the same gates the HTTP route enforces (trusted run, docker
// executor, job in progress) — and returns the finished output tail.
func (s *Server) mcpExecJob(ctx context.Context, user store.User, jobID uuid.UUID, command string, timeout, tail int) (map[string]any, error) {
	if timeout <= 0 || timeout > 120 {
		timeout = 60
	}
	if tail <= 0 || tail > 64<<10 {
		tail = 8192
	}
	ex, err := s.createExecSession(ctx, user, jobID, command, false, false)
	if err != nil {
		return nil, err
	}
	deadline := time.Now().Add(time.Duration(timeout) * time.Second)
	for {
		ex, err = s.Store.Exec(ctx, ex.ID)
		if err != nil {
			return nil, err
		}
		if ex.State == "done" || ex.State == "failed" || ex.State == "cancelled" {
			break
		}
		if time.Now().After(deadline) {
			return map[string]any{
				"exec_id": ex.ID, "state": ex.State,
				"timed_out": true, "note": "session still running — output may grow",
			}, nil
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(2 * time.Second):
		}
	}
	key := blobs.ExecOutKey(ex.JobID.String(), ex.ID.String())
	_, size, err := s.blobStore(ctx).ReadFrom(key, 0, 0)
	out := ""
	if err == nil && size > 0 {
		off := size - int64(tail)
		if off < 0 {
			off = 0
		}
		if data, _, rerr := s.blobStore(ctx).ReadFrom(key, off, tail); rerr == nil {
			out = string(data)
		}
	}
	return map[string]any{
		"exec_id":   ex.ID,
		"state":     ex.State,
		"exit_code": ex.ExitCode,
		"error":     ex.Error,
		"output":    out,
		"log_size":  size,
	}, nil
}
func (s *Server) mcpResolveRunID(c *gin.Context, raw string) (uuid.UUID, error) {
	exact, prefix, ok := store.ParseIDPrefix(raw)
	if !ok {
		return uuid.Nil, fmt.Errorf("run_id must be a UUID or a 4+ char hex prefix")
	}
	if prefix == "" {
		return exact, nil
	}
	user, _ := currentUser(c)
	cands, err := s.Store.RunPrefix(c.Request.Context(), user.OrgID, prefix)
	if err != nil {
		return uuid.Nil, err
	}
	if projects := tokenProjects(c); len(projects) > 0 {
		cands, err = s.runsInGrant(c, cands, projects)
		if err != nil {
			return uuid.Nil, err
		}
	}
	switch len(cands) {
	case 0:
		return uuid.Nil, fmt.Errorf("run %q not found", raw)
	case 1:
		return cands[0].ID, nil
	default:
		return uuid.Nil, fmt.Errorf("run_id prefix %q is ambiguous (%d matches) — pass more characters", raw, len(cands))
	}
}

func (s *Server) mcpResolveJobID(ctx context.Context, orgID uuid.UUID, raw string) (uuid.UUID, error) {
	exact, prefix, ok := store.ParseIDPrefix(raw)
	if !ok {
		return uuid.Nil, fmt.Errorf("job_id must be a UUID or a 4+ char hex prefix")
	}
	if prefix == "" {
		return exact, nil
	}
	cands, err := s.Store.JobPrefix(ctx, orgID, prefix)
	if err != nil {
		return uuid.Nil, err
	}
	switch len(cands) {
	case 0:
		return uuid.Nil, fmt.Errorf("job %q not found", raw)
	case 1:
		return cands[0], nil
	default:
		return uuid.Nil, fmt.Errorf("job_id prefix %q is ambiguous (%d matches) — pass more characters", raw, len(cands))
	}
}

// --- Streamable-HTTP sessions (#377) -------------------------------------
// initialize mints a session id the client echoes back in Mcp-Session-Id.
// GET /mcp opens the server->client SSE channel for notifications
// (progress events); DELETE ends the session. Sessions live in-process:
// a restart drops them and clients re-initialize, matching the spec's
// MAY-not-MUST stance on resumability.

const mcpSessionTTL = 24 * time.Hour

type mcpSession struct {
	id      string
	userID  uuid.UUID
	created time.Time
	notify  chan []byte // buffered; slow clients drop notifications
}

func (s *Server) mcpSessionFor(c *gin.Context) (*mcpSession, bool) {
	sid := c.GetHeader("Mcp-Session-Id")
	if sid == "" {
		return nil, true // stateless request — allowed
	}
	v, ok := s.mcpSessions.Load(sid)
	if !ok {
		return nil, false
	}
	sess := v.(*mcpSession)
	if time.Since(sess.created) > mcpSessionTTL {
		s.mcpSessions.CompareAndDelete(sid, sess)
		return nil, false
	}
	user, ok := currentUser(c)
	if !ok || sess.userID != user.ID {
		return nil, false
	}
	return sess, true
}

func (s *Server) mcpNotify(sess *mcpSession, msg map[string]any) {
	if sess == nil {
		return
	}
	data, err := json.Marshal(msg)
	if err != nil {
		return
	}
	select {
	case sess.notify <- data:
	default: // drop for slow consumers — never block the caller
	}
}

// mcpOpenStream serves GET /mcp: the session's server->client channel.
func (s *Server) mcpOpenStream(c *gin.Context) {
	sess, ok := s.mcpSessionFor(c)
	if !ok {
		fail(c, http.StatusNotFound, "unknown_session", "unknown or expired Mcp-Session-Id")
		return
	}
	if sess == nil {
		fail(c, http.StatusBadRequest, "session_required", "GET requires a Mcp-Session-Id from initialize")
		return
	}
	c.Header("Content-Type", "text/event-stream")
	c.Header("Cache-Control", "no-cache")
	c.Header("Connection", "keep-alive")
	c.Status(http.StatusOK)
	flusher, _ := c.Writer.(http.Flusher)
	ping := time.NewTicker(25 * time.Second)
	defer ping.Stop()
	for {
		select {
		case <-c.Request.Context().Done():
			return
		case data := <-sess.notify:
			c.Writer.WriteString("data: ")
			c.Writer.Write(data)
			c.Writer.WriteString("\n\n")
			if flusher != nil {
				flusher.Flush()
			}
		case <-ping.C:
			c.Writer.WriteString(": ping\n\n")
			if flusher != nil {
				flusher.Flush()
			}
		}
	}
}

// mcpCloseSession serves DELETE /mcp.
func (s *Server) mcpCloseSession(c *gin.Context) {
	sid := c.GetHeader("Mcp-Session-Id")
	if sid == "" {
		fail(c, http.StatusBadRequest, "session_required", "DELETE requires Mcp-Session-Id")
		return
	}
	v, ok := s.mcpSessions.Load(sid)
	if !ok {
		fail(c, http.StatusNotFound, "unknown_session", "unknown or expired Mcp-Session-Id")
		return
	}
	sess := v.(*mcpSession)
	user, ok := currentUser(c)
	if !ok || sess.userID != user.ID {
		fail(c, http.StatusNotFound, "unknown_session", "unknown or expired Mcp-Session-Id")
		return
	}
	if !s.mcpSessions.CompareAndDelete(sid, sess) {
		fail(c, http.StatusNotFound, "unknown_session", "unknown or expired Mcp-Session-Id")
		return
	}
	c.Status(http.StatusOK)
}

const mcpSessionCtxKey = "kern.mcp_session"

// mcpProgressFn returns the progress publisher for this call when the
// request carries params._meta.progressToken AND the client holds a live
// session — otherwise nil so callers skip the extra bookkeeping.
func (s *Server) mcpProgressFn(c *gin.Context, req rpcRequest) func(total, done int, msg string) {
	var params struct {
		Meta struct {
			Token json.RawMessage `json:"progressToken"`
		} `json:"_meta"`
	}
	if json.Unmarshal(req.Params, &params) != nil || len(params.Meta.Token) == 0 {
		return nil
	}
	v, ok := c.Get(mcpSessionCtxKey)
	if !ok {
		return nil
	}
	sess := v.(*mcpSession)
	return func(total, done int, msg string) {
		// Progress is best-effort — drop for slow consumers.
		s.mcpNotify(sess, map[string]any{
			"jsonrpc": "2.0",
			"method":  "notifications/progress",
			"params": map[string]any{
				"progressToken": params.Meta.Token,
				"progress":      done,
				"total":         total,
				"message":       msg,
			},
		})
	}
}

// mcpPRTools is everything a PR-scoped contributor token may call: read its
// PR's runs and logs, wait on them, rerun or cancel them.
var mcpPRTools = map[string]bool{
	"kern_list_projects": true, "kern_get_project": true, "kern_list_runs": true,
	"kern_get_run": true, "kern_diagnose_run": true, "kern_wait_run": true,
	"kern_list_artifacts": true, "kern_step_log": true,
	"kern_rerun_run": true, "kern_cancel_run": true,
}

// mcpLabelDenial reports why a label-scoped token cannot dispatch the plan
// carried in a stored workflow version. Unlike enforceDispatchLabels it
// returns the reason instead of writing an HTTP response — MCP errors are
// JSON-RPC errors, not HTTP failures (#368).
func mcpLabelDenial(c *gin.Context, parsed json.RawMessage) string {
	labels := tokenLabels(c)
	if len(labels) == 0 {
		return ""
	}
	var plan workflows.Plan
	if len(parsed) == 0 || json.Unmarshal(parsed, &plan) != nil {
		return "this token is limited to a runner pool and the workflow plan could not be checked"
	}
	return runsOnDenial(labels, plan.Jobs)
}

// mcpVisibleTools advertises only tools the caller's grant can call, so an
// agent does not spend turns discovering refusals one call at a time.
func mcpVisibleTools(c *gin.Context) []mcpTool {
	all := mcpTools()
	if len(tokenProjects(c)) == 0 {
		return all
	}
	pr := tokenPR(c)
	out := make([]mcpTool, 0, len(all))
	for _, t := range all {
		if t.Name == "kern_exec_job" || (pr > 0 && !mcpPRTools[t.Name]) {
			continue
		}
		out = append(out, t)
	}
	return out
}
