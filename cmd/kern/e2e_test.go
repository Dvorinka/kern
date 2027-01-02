package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dvorinka/kern/internal/auth"
	"github.com/dvorinka/kern/internal/store"
)

var (
	e2eBuildOnce sync.Once
	e2eBuildDir  string
	e2eBuildErr  error
)

func TestMain(m *testing.M) {
	code := m.Run()
	if e2eBuildDir != "" {
		_ = os.RemoveAll(e2eBuildDir)
	}
	os.Exit(code)
}

func e2eBinaries(t *testing.T) (apiBin, kernBin string) {
	t.Helper()
	e2eBuildOnce.Do(func() {
		wd, err := os.Getwd()
		if err != nil {
			e2eBuildErr = err
			return
		}
		root := filepath.Clean(filepath.Join(wd, "..", ".."))
		dir, err := os.MkdirTemp("", "kern-e2e-bin-")
		if err != nil {
			e2eBuildErr = err
			return
		}
		e2eBuildDir = dir
		apiBin = filepath.Join(dir, "kern-api")
		kernBin = filepath.Join(dir, "kern")
		for _, target := range []struct{ out, pkg string }{
			{apiBin, "./cmd/api"},
			{kernBin, "./cmd/kern"},
		} {
			cmd := exec.Command("go", "build", "-o", target.out, target.pkg)
			cmd.Dir = root
			cmd.Env = os.Environ()
			if out, err := cmd.CombinedOutput(); err != nil {
				e2eBuildErr = fmt.Errorf("go build %s: %v\n%s", target.pkg, err, out)
				return
			}
		}
	})
	if e2eBuildErr != nil {
		t.Fatalf("build e2e binaries: %v", e2eBuildErr)
	}
	return filepath.Join(e2eBuildDir, "kern-api"), filepath.Join(e2eBuildDir, "kern")
}

func e2eDSN(t *testing.T) string {
	t.Helper()
	dsn := os.Getenv("KERN_E2E_DATABASE_URL")
	if dsn == "" {
		dsn = os.Getenv("KERN_TEST_DATABASE_URL")
	}
	if dsn == "" {
		t.Skip("KERN_E2E_DATABASE_URL / KERN_TEST_DATABASE_URL not set; skipping live server E2E")
	}
	if !strings.Contains(dsn, "kern_test") && !strings.Contains(dsn, "kern_phase2") {
		t.Skip("refusing to run E2E against a database outside the scratch kern_test name")
	}
	return dsn
}

func freePort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("free port: %v", err)
	}
	defer ln.Close()
	return ln.Addr().(*net.TCPAddr).Port
}

type e2eServer struct {
	t          *testing.T
	base       string
	dsn        string
	http       *http.Client
	adminToken string
	kernBin    string
	apiBin     string
	logBuf     *safeBuffer
	env        []string
	envFile    string
	cmd        *exec.Cmd
}

type safeBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *safeBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *safeBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// lockE2EDB acquires the shared kern_test advisory lock so parallel go test
// packages (internal/store, internal/orchestrator, internal/api) cannot wipe
// rows out from under a running kern-api E2E subprocess.
func lockE2EDB(t *testing.T, dsn string) {
	t.Helper()
	ctx := context.Background()
	st, err := store.Open(ctx, dsn)
	if err != nil {
		t.Fatalf("open lock store: %v", err)
	}
	conn, err := st.Pool().Acquire(ctx)
	if err != nil {
		st.Close()
		t.Fatalf("acquire e2e db lock: %v", err)
	}
	const sharedTestDBLock int64 = 8424242
	for {
		var got bool
		if err := conn.QueryRow(ctx, `SELECT pg_try_advisory_lock($1)`, sharedTestDBLock).Scan(&got); err != nil {
			conn.Release()
			st.Close()
			t.Fatalf("try lock e2e db: %v", err)
		}
		if got {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Cleanup(func() {
		_, _ = conn.Exec(context.Background(), `SELECT pg_advisory_unlock($1)`, sharedTestDBLock)
		conn.Release()
		st.Close()
	})
}

func startE2EServer(t *testing.T) *e2eServer {
	t.Helper()
	dsn := e2eDSN(t)
	lockE2EDB(t, dsn)
	apiBin, kernBin := e2eBinaries(t)
	port := freePort(t)
	base := fmt.Sprintf("http://127.0.0.1:%d", port)
	dir := t.TempDir()
	envFile := filepath.Join(dir, "kern.env")
	// Bootstrap ENV only: the managed env file starts with a comment and no
	// settings, so every runtime value in this suite comes from the API.
	if err := os.WriteFile(envFile, []byte("# managed by kern - runtime settings are written here\n"), 0o600); err != nil {
		t.Fatalf("seed managed env file: %v", err)
	}
	srv := &e2eServer{
		t: t, base: base, dsn: dsn, http: &http.Client{Timeout: 20 * time.Second},
		kernBin: kernBin, apiBin: apiBin, logBuf: &safeBuffer{}, envFile: envFile,
		env: append(os.Environ(),
			"KERN_ENV=development",
			"KERN_HTTP_ADDR=127.0.0.1:"+fmt.Sprint(port),
			"KERN_DATABASE_URL="+dsn,
			"KERN_BLOB_DIR="+filepath.Join(dir, "blobs"),
			"KERN_PUBLIC_URL="+base,
			"KERN_RUNNER_JOIN_TOKEN=kern-e2e-join",
			"KERN_BOOTSTRAP_EMAIL=admin@kern.local",
			"KERN_BOOTSTRAP_PASSWORD=kern-admin-password",
			"KERN_BOOTSTRAP_ORG=kern-e2e-"+uuidSuffix(),
			"KERN_ENV_FILE="+envFile,
			"NO_COLOR=1",
		),
	}
	srv.start()
	t.Cleanup(srv.stop)
	srv.adminToken = srv.loginToken("admin@kern.local", "kern-admin-password", "e2e-admin")
	return srv
}

// start launches kern-api with the server's environment and waits for it to
// answer /healthz. Paired with stop so a test can restart the process and
// prove that state survived in the database and the managed env file.
func (s *e2eServer) start() {
	s.t.Helper()
	cmd := exec.Command(s.apiBin)
	cmd.Env = s.env
	cmd.Stdout = s.logBuf
	cmd.Stderr = s.logBuf
	if err := cmd.Start(); err != nil {
		s.t.Fatalf("start kern-api: %v", err)
	}
	s.cmd = cmd
	deadline := time.Now().Add(30 * time.Second)
	for {
		resp, err := s.http.Get(s.base + "/healthz")
		if err == nil {
			resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return
			}
		}
		if time.Now().After(deadline) {
			s.t.Fatalf("kern-api did not become healthy; log:\n%s", s.logBuf.String())
		}
		time.Sleep(150 * time.Millisecond)
	}
}

func (s *e2eServer) stop() {
	if s.cmd == nil || s.cmd.Process == nil {
		return
	}
	cmd := s.cmd
	s.cmd = nil
	_ = cmd.Process.Signal(os.Interrupt)
	done := make(chan struct{})
	go func() { _ = cmd.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		_ = cmd.Process.Kill()
		<-done
	}
}

func (s *e2eServer) restart() {
	s.t.Helper()
	s.stop()
	s.start()
}

func (s *e2eServer) request(method, path, token string, body any, contentType string) (int, []byte, http.Header) {
	s.t.Helper()
	var reader io.Reader
	if body != nil {
		if raw, ok := body.([]byte); ok {
			reader = bytes.NewReader(raw)
		} else if str, ok := body.(string); ok {
			reader = strings.NewReader(str)
		} else {
			data, err := json.Marshal(body)
			if err != nil {
				s.t.Fatalf("marshal body: %v", err)
			}
			reader = bytes.NewReader(data)
		}
	}
	req, err := http.NewRequest(method, s.base+path, reader)
	if err != nil {
		s.t.Fatalf("new request: %v", err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if body != nil {
		if contentType == "" {
			contentType = "application/json"
		}
		req.Header.Set("Content-Type", contentType)
	}
	resp, err := s.http.Do(req)
	if err != nil {
		s.t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	return resp.StatusCode, data, resp.Header
}

func (s *e2eServer) mustJSON(method, path, token string, body any, out any) int {
	s.t.Helper()
	status, data, _ := s.request(method, path, token, body, "")
	if out != nil && len(data) > 0 {
		if err := json.Unmarshal(data, out); err != nil {
			s.t.Fatalf("decode %s %s (status %d): %v\n%s", method, path, status, err, data)
		}
	}
	return status
}

func (s *e2eServer) loginToken(email, password, name string) string {
	s.t.Helper()
	var out struct {
		Token string `json:"token"`
	}
	status := s.mustJSON("POST", "/api/v1/auth/token", "", map[string]any{
		"email": email, "password": password, "name": name, "days": 1,
	}, &out)
	if status != http.StatusCreated || out.Token == "" {
		s.t.Fatalf("auth/token status=%d token empty", status)
	}
	return out.Token
}

type seededRun struct {
	Slug        string
	RunID       string
	ProjectID   string
	WorkflowID  string
	FailedJobID string
	StepID      string
}

func uuidSuffix() string {
	return fmt.Sprintf("%d", time.Now().UnixNano()%1_000_000_000)
}

func (s *e2eServer) seedFailedRun(t *testing.T) seededRun {
	t.Helper()
	suffix := uuidSuffix()
	slug := "e2e-" + suffix
	repoDir := filepath.Join(t.TempDir(), "repo")
	if err := os.MkdirAll(filepath.Join(repoDir, ".github", "workflows"), 0o755); err != nil {
		t.Fatal(err)
	}
	workflow := `name: E2E MCP CI
on: [workflow_dispatch]
jobs:
  build:
    runs-on: [self-hosted, linux]
    steps:
      - name: Compile
        run: echo compile
      - name: Test
        run: echo test
  lint:
    runs-on: [self-hosted, linux]
    steps:
      - name: Lint
        run: echo lint
`
	if err := os.WriteFile(filepath.Join(repoDir, ".github", "workflows", "e2e.yml"), []byte(workflow), 0o644); err != nil {
		t.Fatal(err)
	}
	var created struct {
		Project struct {
			ID string `json:"id"`
		} `json:"project"`
	}
	status := s.mustJSON("POST", "/api/v1/projects", s.adminToken, map[string]any{
		"slug": slug, "name": "E2E " + suffix, "local_path": repoDir,
	}, &created)
	if status != http.StatusCreated {
		t.Fatalf("create project status=%d", status)
	}
	status = s.mustJSON("POST", "/api/v1/projects/"+slug+"/sync", s.adminToken, map[string]any{}, nil)
	if status != http.StatusOK {
		t.Fatalf("sync project status=%d", status)
	}
	var wfs struct {
		Workflows []struct {
			ID string `json:"id"`
		} `json:"workflows"`
	}
	s.mustJSON("GET", "/api/v1/projects/"+slug+"/workflows", s.adminToken, nil, &wfs)
	if len(wfs.Workflows) == 0 {
		t.Fatal("no workflow discovered")
	}
	runID := s.triggerAndSimulateFailure(t, slug, wfs.Workflows[0].ID, suffix)
	var detail struct {
		Run struct {
			ID string `json:"id"`
		} `json:"run"`
		Jobs []struct {
			ID     string `json:"id"`
			Key    string `json:"key"`
			JobKey string `json:"job_key"`
			Name   string `json:"name"`
		} `json:"jobs"`
	}
	s.mustJSON("GET", "/api/v1/runs/"+runID, s.adminToken, nil, &detail)
	seed := seededRun{Slug: slug, RunID: runID, ProjectID: created.Project.ID, WorkflowID: wfs.Workflows[0].ID}
	for _, j := range detail.Jobs {
		if strings.Contains(strings.ToLower(j.Key+j.JobKey+j.Name), "build") {
			seed.FailedJobID = j.ID
		}
	}
	if seed.FailedJobID == "" {
		t.Fatal("failed build job not found in seeded run")
	}
	var jobDetail struct {
		Jobs []struct {
			ID    string `json:"id"`
			Steps []struct {
				ID         string `json:"id"`
				Number     int    `json:"number"`
				Conclusion string `json:"conclusion"`
			} `json:"steps"`
		} `json:"jobs"`
	}
	s.mustJSON("GET", "/api/v1/runs/"+runID, s.adminToken, nil, &jobDetail)
	for _, j := range jobDetail.Jobs {
		if j.ID != seed.FailedJobID {
			continue
		}
		for _, st := range j.Steps {
			if st.Conclusion == "failure" {
				seed.StepID = st.ID
			}
		}
	}
	if seed.StepID == "" {
		t.Fatal("failed step id not found")
	}
	return seed
}

func (s *e2eServer) triggerAndSimulateFailure(t *testing.T, slug, workflowID, suffix string) string {
	t.Helper()
	runnerName := "e2e-sim-" + suffix
	var enroll struct {
		Token string `json:"token"`
	}
	status := s.mustJSON("POST", "/api/v1/enroll-tokens", s.adminToken, map[string]any{
		"name": runnerName,
	}, &enroll)
	if status != http.StatusCreated || enroll.Token == "" {
		t.Fatalf("create enroll token status=%d", status)
	}
	var reg struct {
		RunnerID string `json:"runner_id"`
		Name     string `json:"name"`
		Token    string `json:"token"`
	}
	status = s.mustJSON("POST", "/api/v1/runners/register", "", map[string]any{
		"join_token": enroll.Token, "name": runnerName, "hostname": runnerName + ".local",
		"os": "linux", "arch": "amd64", "cpus": 4, "memory_bytes": 8 << 30, "disk_bytes": 100 << 30,
		"labels": []string{"linux"}, "version": "0.30.0", "executor": "host", "concurrency": 2,
	}, &reg)
	if status != http.StatusCreated {
		t.Fatalf("register runner status=%d", status)
	}
	var trig struct {
		Run struct {
			ID string `json:"id"`
		} `json:"run"`
	}
	status = s.mustJSON("POST", "/api/v1/projects/"+slug+"/workflows/"+workflowID+"/runs", s.adminToken, map[string]any{
		"event": "workflow_dispatch", "ref": "refs/heads/main", "commit_message": "e2e failure seed",
	}, &trig)
	if status != http.StatusCreated || trig.Run.ID == "" {
		t.Fatalf("trigger run status=%d id=%q", status, trig.Run.ID)
	}
	runID := trig.Run.ID
	type claimJob struct {
		Run struct {
			ID string `json:"id"`
		} `json:"run"`
		Job struct {
			ID   string `json:"id"`
			Key  string `json:"key"`
			Name string `json:"name"`
		} `json:"job"`
		Steps []struct {
			Number int    `json:"number"`
			Name   string `json:"name"`
		} `json:"steps"`
	}
	claimedForRun := 0
	deadline := time.Now().Add(25 * time.Second)
	for time.Now().Before(deadline) && claimedForRun < 2 {
		status, data, _ := s.request("POST", "/api/v1/runners/claim?wait=0", reg.Token, nil, "")
		if status == http.StatusNoContent {
			time.Sleep(120 * time.Millisecond)
			continue
		}
		if status != http.StatusOK {
			t.Fatalf("claim status=%d body=%s", status, data)
		}
		var claim claimJob
		if err := json.Unmarshal(data, &claim); err != nil {
			t.Fatalf("claim decode: %v body=%s", err, data)
		}
		if claim.Run.ID != runID {
			// Drain unrelated queued work from a reused scratch database.
			s.runnerPost(t, reg.Token, fmt.Sprintf("/runners/jobs/%s/finish", claim.Job.ID), map[string]any{
				"conclusion": "success", "error": "", "outputs": map[string]any{}, "metrics": map[string]any{},
			}, "")
			continue
		}
		claimedForRun++
		failing := strings.Contains(strings.ToLower(claim.Job.Key+" "+claim.Job.Name), "build")
		for i, st := range claim.Steps {
			s.runnerPost(t, reg.Token, fmt.Sprintf("/runners/jobs/%s/steps/%d/start", claim.Job.ID, st.Number), map[string]any{}, "")
			failStep := failing && i == len(claim.Steps)-1
			logText := st.Name + " output\nplain success line\n"
			if failStep {
				logText = "Compile stage\nboom e2e failure\n##[error]boom e2e failure\n"
			}
			s.runnerPost(t, reg.Token, fmt.Sprintf("/runners/jobs/%s/steps/%d/logs", claim.Job.ID, st.Number), []byte(logText), "text/plain")
			body := map[string]any{"conclusion": "success", "exit_code": 0}
			if failStep {
				body = map[string]any{
					"conclusion": "failure", "exit_code": 1,
					"diagnosis": map[string]any{
						"kind": "script_failure", "summary": "E2E injected failure",
						"suggestion": "Fix the E2E fixture script", "agent_prompt": "Fix the E2E fixture script", "fixable": false,
					},
				}
			}
			s.runnerPost(t, reg.Token, fmt.Sprintf("/runners/jobs/%s/steps/%d/finish", claim.Job.ID, st.Number), body, "")
		}
		conclusion, errMsg := "success", ""
		if failing {
			conclusion, errMsg = "failure", "e2e injected failure"
		}
		s.runnerPost(t, reg.Token, fmt.Sprintf("/runners/jobs/%s/finish", claim.Job.ID), map[string]any{
			"conclusion": conclusion, "error": errMsg, "outputs": map[string]any{}, "metrics": map[string]any{},
		}, "")
	}
	if claimedForRun != 2 {
		t.Fatalf("claimed %d of 2 jobs", claimedForRun)
	}
	waitDeadline := time.Now().Add(20 * time.Second)
	for {
		var detail struct {
			Run struct {
				Status string `json:"status"`
			} `json:"run"`
		}
		s.mustJSON("GET", "/api/v1/runs/"+runID, s.adminToken, nil, &detail)
		if detail.Run.Status == "completed" {
			break
		}
		if time.Now().After(waitDeadline) {
			t.Fatalf("seeded run did not complete, status=%s", detail.Run.Status)
		}
		time.Sleep(150 * time.Millisecond)
	}
	return runID
}

func (s *e2eServer) runnerPost(t *testing.T, token, path string, body any, contentType string) []byte {
	t.Helper()
	status, data, _ := s.request("POST", "/api/v1"+path, token, body, contentType)
	if status >= 300 {
		t.Fatalf("runner POST %s status=%d body=%s", path, status, data)
	}
	return data
}

// --- MCP streamable HTTP client ------------------------------------------

type mcpHTTPClient struct {
	t       *testing.T
	base    string
	token   string
	session string
	id      int
	client  *http.Client
}

func newMCPHTTP(t *testing.T, base, token string) *mcpHTTPClient {
	return &mcpHTTPClient{t: t, base: base, token: token, client: &http.Client{Timeout: 30 * time.Second}}
}

func (m *mcpHTTPClient) post(method string, params any, notify bool) (map[string]any, http.Header, int) {
	m.t.Helper()
	req := map[string]any{"jsonrpc": "2.0", "method": method}
	if params != nil {
		req["params"] = params
	}
	if !notify {
		m.id++
		req["id"] = m.id
	}
	data, _ := json.Marshal(req)
	httpReq, err := http.NewRequest("POST", m.base+"/api/v1/mcp", bytes.NewReader(data))
	if err != nil {
		m.t.Fatalf("mcp request: %v", err)
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Authorization", "Bearer "+m.token)
	if m.session != "" {
		httpReq.Header.Set("Mcp-Session-Id", m.session)
	}
	resp, err := m.client.Do(httpReq)
	if err != nil {
		m.t.Fatalf("mcp %s: %v", method, err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	var out map[string]any
	if len(bytes.TrimSpace(body)) > 0 {
		if err := json.Unmarshal(body, &out); err != nil {
			m.t.Fatalf("mcp %s decode: %v body=%s", method, err, body)
		}
	}
	return out, resp.Header, resp.StatusCode
}

func (m *mcpHTTPClient) initialize() {
	m.t.Helper()
	resp, hdr, status := m.post("initialize", map[string]any{
		"protocolVersion": "2025-06-18", "capabilities": map[string]any{},
		"clientInfo": map[string]any{"name": "kern-e2e", "version": "1"},
	}, false)
	if status != http.StatusOK {
		m.t.Fatalf("initialize status=%d body=%v", status, resp)
	}
	m.session = hdr.Get("Mcp-Session-Id")
	if m.session == "" {
		m.t.Fatal("initialize returned no Mcp-Session-Id")
	}
	result, _ := resp["result"].(map[string]any)
	info, _ := result["serverInfo"].(map[string]any)
	if info["name"] != "kern" {
		m.t.Fatalf("serverInfo=%v", info)
	}
	m.post("notifications/initialized", map[string]any{}, true)
}

func (m *mcpHTTPClient) callTool(name string, args map[string]any) (string, bool) {
	m.t.Helper()
	resp, _, status := m.post("tools/call", map[string]any{"name": name, "arguments": args}, false)
	if status != http.StatusOK {
		m.t.Fatalf("tools/call %s status=%d body=%v", name, status, resp)
	}
	result, _ := resp["result"].(map[string]any)
	if rerr, ok := resp["error"]; ok {
		m.t.Fatalf("tools/call %s rpc error=%v", name, rerr)
	}
	content, _ := result["content"].([]any)
	if len(content) == 0 {
		m.t.Fatalf("tools/call %s returned no content: %v", name, resp)
	}
	item, _ := content[0].(map[string]any)
	text, _ := item["text"].(string)
	isErr, _ := result["isError"].(bool)
	return text, isErr
}

func decodeToolMap(t *testing.T, text string) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal([]byte(text), &out); err != nil {
		t.Fatalf("tool text is not JSON object: %v\n%s", err, text)
	}
	return out
}

func mcpFindFailedRun(t *testing.T, call func(string, map[string]any) (string, bool), slug, wantID string) string {
	t.Helper()
	text, isErr := call("find_runs", map[string]any{"view": "runs", "project": slug, "status": "completed", "limit": 50})
	if isErr {
		t.Fatalf("find_runs error: %s", text)
	}
	var runs []map[string]any
	if err := json.Unmarshal([]byte(text), &runs); err != nil {
		var wrapped map[string]any
		if werr := json.Unmarshal([]byte(text), &wrapped); werr == nil {
			if list, ok := wrapped["runs"].([]any); ok {
				for _, raw := range list {
					if m, ok := raw.(map[string]any); ok {
						runs = append(runs, m)
					}
				}
			}
		} else {
			t.Fatalf("find_runs decode: %v (%v)\n%s", err, werr, text)
		}
	}
	for _, r := range runs {
		if fmt.Sprint(r["id"]) == wantID {
			return fmt.Sprint(r["conclusion"])
		}
	}
	t.Fatalf("seeded failed run %s not found in find_runs result\n%s", wantID, text)
	return ""
}

func mcpDiagnoseAndRerun(t *testing.T, call func(string, map[string]any) (string, bool), runID string) {
	t.Helper()
	text, isErr := call("diagnose_run", map[string]any{"run_id": runID})
	if isErr {
		t.Fatalf("diagnose_run error: %s", text)
	}
	bundle := decodeToolMap(t, text)
	if bundle["untrusted_data"] != true {
		t.Fatalf("diagnose_run missing untrusted_data marker: %v", bundle)
	}
	verdict, _ := bundle["verdict"].(map[string]any)
	if verdict["class"] == "" || verdict["class"] == nil {
		t.Fatalf("diagnose_run missing verdict class: %v", bundle)
	}
	if !strings.Contains(text, "boom e2e failure") {
		t.Fatalf("diagnose bundle missing failed step log tail: %s", text)
	}
	text, isErr = call("control_run", map[string]any{"action": "rerun_failed", "run_id": runID})
	if isErr {
		t.Fatalf("control_run rerun_failed error: %s", text)
	}
	res := decodeToolMap(t, text)
	jobs, _ := res["jobs"].(float64)
	if jobs < 1 {
		t.Fatalf("rerun_failed did not report requeued jobs: %s", text)
	}
	run, _ := res["run"].(map[string]any)
	if run["id"] != runID {
		t.Fatalf("rerun result run id = %v, want %s", run["id"], runID)
	}
}

// --- MCP stdio client ----------------------------------------------------

type stdioMCP struct {
	t      *testing.T
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	lines  chan string
	id     int
	stderr *safeBuffer
}

func startStdioMCP(t *testing.T, kernBin, base, token string) *stdioMCP {
	t.Helper()
	home := t.TempDir()
	cmd := exec.Command(kernBin, "mcp", "serve")
	cmd.Env = append(os.Environ(),
		"KERN_URL="+base, "KERN_TOKEN="+token,
		"HOME="+home, "XDG_CONFIG_HOME="+filepath.Join(home, "xdg"),
		"KERN_CONTEXT=", "KERN_PROJECT=", "NO_COLOR=1",
	)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	stderr := &safeBuffer{}
	cmd.Stderr = stderr
	if err := cmd.Start(); err != nil {
		t.Fatalf("start kern mcp serve: %v", err)
	}
	sc := &stdioMCP{t: t, cmd: cmd, stdin: stdin, lines: make(chan string, 64), stderr: stderr}
	go func() {
		scanner := bufio.NewScanner(stdout)
		scanner.Buffer(make([]byte, 0, 64<<10), 8<<20)
		for scanner.Scan() {
			sc.lines <- scanner.Text()
		}
		close(sc.lines)
	}()
	t.Cleanup(func() {
		_ = stdin.Close()
		if cmd.Process != nil {
			_ = cmd.Process.Signal(os.Interrupt)
			done := make(chan struct{})
			go func() { _ = cmd.Wait(); close(done) }()
			select {
			case <-done:
			case <-time.After(4 * time.Second):
				_ = cmd.Process.Kill()
				<-done
			}
		}
	})
	return sc
}

func (c *stdioMCP) send(method string, params any, notify bool) map[string]any {
	c.t.Helper()
	req := map[string]any{"jsonrpc": "2.0", "method": method}
	if params != nil {
		req["params"] = params
	}
	if !notify {
		c.id++
		req["id"] = c.id
	}
	data, _ := json.Marshal(req)
	if _, err := c.stdin.Write(append(data, '\n')); err != nil {
		c.t.Fatalf("stdio write %s: %v (stderr: %s)", method, err, c.stderr.String())
	}
	if notify {
		return nil
	}
	select {
	case line, ok := <-c.lines:
		if !ok {
			c.t.Fatalf("stdio closed while waiting for %s (stderr: %s)", method, c.stderr.String())
		}
		var out map[string]any
		if err := json.Unmarshal([]byte(line), &out); err != nil {
			c.t.Fatalf("stdio decode %s: %v line=%s", method, err, line)
		}
		return out
	case <-time.After(30 * time.Second):
		c.t.Fatalf("stdio timeout waiting for %s (stderr: %s)", method, c.stderr.String())
		return nil
	}
}

func (c *stdioMCP) initialize() {
	c.t.Helper()
	resp := c.send("initialize", map[string]any{
		"protocolVersion": "2025-06-18", "capabilities": map[string]any{},
		"clientInfo": map[string]any{"name": "kern-stdio-e2e", "version": "1"},
	}, false)
	result, _ := resp["result"].(map[string]any)
	info, _ := result["serverInfo"].(map[string]any)
	if info["name"] != "kern" {
		c.t.Fatalf("stdio initialize result=%v", resp)
	}
	c.send("notifications/initialized", map[string]any{}, true)
}

func (c *stdioMCP) callTool(name string, args map[string]any) (string, bool) {
	c.t.Helper()
	resp := c.send("tools/call", map[string]any{"name": name, "arguments": args}, false)
	if rerr, ok := resp["error"]; ok {
		c.t.Fatalf("stdio tools/call %s rpc error=%v", name, rerr)
	}
	result, _ := resp["result"].(map[string]any)
	content, _ := result["content"].([]any)
	if len(content) == 0 {
		c.t.Fatalf("stdio tools/call %s no content: %v", name, resp)
	}
	item, _ := content[0].(map[string]any)
	text, _ := item["text"].(string)
	isErr, _ := result["isError"].(bool)
	return text, isErr
}

// --- CLI invocations -----------------------------------------------------

type cliResult struct {
	stdout, stderr string
	code           int
}

func runKern(t *testing.T, kernBin, base, token string, extraEnv []string, args ...string) cliResult {
	t.Helper()
	return runKernCmd(t, kernBin, base, token, extraEnv, "", args...)
}

// runKernCmd is runKern with optional stdin, for commands that read a secret
// from stdin rather than accepting it as an argument.
func runKernCmd(t *testing.T, kernBin, base, token string, extraEnv []string, stdin string, args ...string) cliResult {
	t.Helper()
	home := t.TempDir()
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, kernBin, args...)
	env := append(os.Environ(),
		"KERN_URL="+base,
		"HOME="+home,
		"XDG_CONFIG_HOME="+filepath.Join(home, "xdg"),
		"KERN_CONTEXT=", "KERN_PROJECT=", "NO_COLOR=1", "TERM=dumb",
	)
	if token != "" {
		env = append(env, "KERN_TOKEN="+token)
	} else {
		env = append(env, "KERN_TOKEN=")
	}
	env = append(env, extraEnv...)
	cmd.Env = env
	if stdin != "" {
		cmd.Stdin = strings.NewReader(stdin)
	}
	var out, errBuf bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &errBuf
	err := cmd.Run()
	code := 0
	if err != nil {
		if exit, ok := err.(*exec.ExitError); ok {
			code = exit.ExitCode()
		} else {
			code = -1
		}
	}
	return cliResult{stdout: out.String(), stderr: errBuf.String(), code: code}
}

// --- E2E tests -----------------------------------------------------------

func TestE2EMCPHTTPFindFailedRunDiagnoseRerun(t *testing.T) {
	srv := startE2EServer(t)
	seed := srv.seedFailedRun(t)
	mcp := newMCPHTTP(t, srv.base, srv.adminToken)
	mcp.initialize()

	resp, _, status := mcp.post("tools/list", nil, false)
	if status != http.StatusOK {
		t.Fatalf("tools/list status=%d", status)
	}
	result, _ := resp["result"].(map[string]any)
	tools, _ := result["tools"].([]any)
	if len(tools) != 30 {
		t.Fatalf("canonical tools/list count = %d, want 30", len(tools))
	}
	rawTools, _ := json.Marshal(tools)
	t.Logf("MCP_TOOL_METRICS tools=%d bytes=%d est_tokens_4b=%d", len(tools), len(rawTools), (len(rawTools)+3)/4)
	var toolNames []string
	for _, raw := range tools {
		m, _ := raw.(map[string]any)
		name := fmt.Sprint(m["name"])
		toolNames = append(toolNames, name)
		if strings.HasPrefix(name, "kern_") {
			t.Fatalf("legacy alias %s leaked into tools/list", name)
		}
	}
	if !strings.Contains(strings.Join(toolNames, ","), "control_run") || !strings.Contains(strings.Join(toolNames, ","), "diagnose_run") {
		t.Fatalf("canonical task tools missing: %v", toolNames)
	}
	for _, raw := range tools {
		m, _ := raw.(map[string]any)
		switch m["name"] {
		case "doctor":
			ann, _ := m["annotations"].(map[string]any)
			if ann["readOnlyHint"] != true {
				t.Fatalf("doctor must be readOnly: %v", ann)
			}
		case "control_run":
			ann, _ := m["annotations"].(map[string]any)
			if ann["destructiveHint"] != true {
				t.Fatalf("control_run must be destructiveHint: %v", ann)
			}
			schema, _ := m["inputSchema"].(map[string]any)
			props, _ := schema["properties"].(map[string]any)
			action, _ := props["action"].(map[string]any)
			if action["enum"] == nil {
				t.Fatalf("control_run action schema lacks enum: %v", action)
			}
		}
	}
	if got := mcpFindFailedRun(t, mcp.callTool, seed.Slug, seed.RunID); got != "failure" {
		t.Fatalf("seeded run conclusion = %q", got)
	}
	mcpDiagnoseAndRerun(t, mcp.callTool, seed.RunID)

	// Resources and prompts.
	resp, _, _ = mcp.post("resources/templates/list", nil, false)
	result, _ = resp["result"].(map[string]any)
	templates, _ := result["resourceTemplates"].([]any)
	joined := fmt.Sprint(templates)
	if !strings.Contains(joined, "kern://artifacts/{artifact_id}/provenance") || !strings.Contains(joined, "kern://runs/{run_id}/diagnose") {
		t.Fatalf("resource templates incomplete: %s", joined)
	}
	resp, _, _ = mcp.post("prompts/list", nil, false)
	result, _ = resp["result"].(map[string]any)
	prompts, _ := result["prompts"].([]any)
	if !strings.Contains(fmt.Sprint(prompts), "onboard_agent") || !strings.Contains(fmt.Sprint(prompts), "triage_failed_run") {
		t.Fatalf("prompts incomplete: %v", prompts)
	}
	// Close the streamable-HTTP session cleanly.
	req, _ := http.NewRequest("DELETE", srv.base+"/api/v1/mcp", nil)
	req.Header.Set("Authorization", "Bearer "+srv.adminToken)
	req.Header.Set("Mcp-Session-Id", mcp.session)
	respDel, err := srv.http.Do(req)
	if err != nil || respDel.StatusCode != http.StatusOK {
		t.Fatalf("DELETE /mcp status=%v err=%v", respDel, err)
	}
	respDel.Body.Close()
	_, _, status = mcp.post("tools/list", nil, false)
	if status != http.StatusNotFound {
		t.Fatalf("closed session status=%d, want 404", status)
	}
}

func TestE2EMCPStdioFindFailedRunDiagnoseRerun(t *testing.T) {
	srv := startE2EServer(t)
	seed := srv.seedFailedRun(t)
	stdio := startStdioMCP(t, srv.kernBin, srv.base, srv.adminToken)
	stdio.initialize()
	listResp := stdio.send("tools/list", nil, false)
	result, _ := listResp["result"].(map[string]any)
	tools, _ := result["tools"].([]any)
	if len(tools) != 30 {
		t.Fatalf("stdio tools/list count = %d, want 30", len(tools))
	}
	if got := mcpFindFailedRun(t, stdio.callTool, seed.Slug, seed.RunID); got != "failure" {
		t.Fatalf("seeded run conclusion = %q", got)
	}
	mcpDiagnoseAndRerun(t, stdio.callTool, seed.RunID)
}

func TestE2ECLIFindFailedRunDiagnoseRerun(t *testing.T) {
	srv := startE2EServer(t)
	seed := srv.seedFailedRun(t)

	list := runKern(t, srv.kernBin, srv.base, srv.adminToken, nil, "runs", "list", "--project", seed.Slug, "--json")
	if list.code != 0 {
		t.Fatalf("runs list exit=%d stderr=%s", list.code, list.stderr)
	}
	var runs []map[string]any
	if err := json.Unmarshal([]byte(list.stdout), &runs); err != nil {
		t.Fatalf("runs list json: %v\n%s", err, list.stdout)
	}
	found := false
	for _, r := range runs {
		if fmt.Sprint(r["id"]) == seed.RunID && fmt.Sprint(r["conclusion"]) == "failure" {
			found = true
		}
	}
	if !found {
		t.Fatalf("failed run %s not in CLI list: %s", seed.RunID, list.stdout)
	}
	diag := runKern(t, srv.kernBin, srv.base, srv.adminToken, nil, "diagnose", seed.RunID, "--json")
	if diag.code != 0 {
		t.Fatalf("diagnose exit=%d stderr=%s", diag.code, diag.stderr)
	}
	if !strings.Contains(diag.stdout, seed.RunID) || !strings.Contains(diag.stdout, "boom e2e failure") {
		t.Fatalf("diagnose bundle missing run id or log tail: %s", diag.stdout)
	}
	var bundle map[string]any
	if err := json.Unmarshal([]byte(diag.stdout), &bundle); err != nil {
		t.Fatalf("diagnose json: %v", err)
	}
	if fmt.Sprint(bundle["server"]) != srv.base {
		t.Fatalf("diagnose server=%v", bundle["server"])
	}
	rerun := runKern(t, srv.kernBin, srv.base, srv.adminToken, nil, "runs", "rerun", seed.RunID, "--failed", "--json")
	if rerun.code != 0 {
		t.Fatalf("rerun exit=%d stdout=%s stderr=%s", rerun.code, rerun.stdout, rerun.stderr)
	}
	var rerunRun map[string]any
	if err := json.Unmarshal([]byte(rerun.stdout), &rerunRun); err != nil {
		t.Fatalf("rerun json: %v\n%s", err, rerun.stdout)
	}
	if fmt.Sprint(rerunRun["id"]) != seed.RunID {
		t.Fatalf("rerun run id = %v, want %s", rerunRun["id"], seed.RunID)
	}
	// Verify the failed job was actually requeued (in place).
	var detail struct {
		Jobs []struct {
			ID         string `json:"id"`
			Status     string `json:"status"`
			Conclusion string `json:"conclusion"`
		} `json:"jobs"`
	}
	srv.mustJSON("GET", "/api/v1/runs/"+seed.RunID, srv.adminToken, nil, &detail)
	requeued := false
	for _, j := range detail.Jobs {
		if j.ID == seed.FailedJobID && j.Conclusion != "failure" {
			requeued = true
		}
	}
	if !requeued {
		t.Fatalf("failed job was not requeued in place: %+v", detail.Jobs)
	}

	// --check talks to /instance/update; --token is rejected (never an argument).
	check := runKern(t, srv.kernBin, srv.base, srv.adminToken, nil, "upgrade", "--check", "--json")
	if check.code != 0 || !strings.Contains(check.stdout, `"available"`) {
		t.Fatalf("upgrade --check exit=%d out=%s err=%s", check.code, check.stdout, check.stderr)
	}
	bad := runKern(t, srv.kernBin, srv.base, "", nil, "status", "--token", "kern_leak")
	if bad.code != 2 || !strings.Contains(bad.stderr, "never accepted as a CLI argument") {
		t.Fatalf("--token should exit 2 with guidance: code=%d stderr=%s", bad.code, bad.stderr)
	}
	// Token from stdin saves a profile that works without KERN_TOKEN.
	home := t.TempDir()
	cmd := exec.Command(srv.kernBin, "auth", "login", "--url", srv.base, "--with-token", "--context", "e2e")
	cmd.Env = append(os.Environ(), "HOME="+home, "XDG_CONFIG_HOME="+filepath.Join(home, "xdg"),
		"KERN_TOKEN=", "KERN_URL=", "KERN_CONTEXT=", "NO_COLOR=1")
	cmd.Stdin = strings.NewReader(srv.adminToken + "\n")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("login --with-token: %v\n%s", err, out)
	}
	st := runKernWithHome(t, srv.kernBin, home, "", "", "status", "--json")
	if st.code != 0 || !strings.Contains(st.stdout, srv.base) {
		t.Fatalf("saved profile status exit=%d out=%s err=%s", st.code, st.stdout, st.stderr)
	}
}

func runKernWithHome(t *testing.T, kernBin, home, base, token string, args ...string) cliResult {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, kernBin, args...)
	cmd.Env = append(os.Environ(), "HOME="+home, "XDG_CONFIG_HOME="+filepath.Join(home, "xdg"),
		"KERN_URL="+base, "KERN_TOKEN="+token, "KERN_CONTEXT=", "NO_COLOR=1", "TERM=dumb")
	var out, errBuf bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errBuf
	err := cmd.Run()
	code := 0
	if err != nil {
		if exit, ok := err.(*exec.ExitError); ok {
			code = exit.ExitCode()
		} else {
			code = -1
		}
	}
	return cliResult{stdout: out.String(), stderr: errBuf.String(), code: code}
}

func TestE2ESafetyReadOnlyTenantAndAudit(t *testing.T) {
	srv := startE2EServer(t)
	seed := srv.seedFailedRun(t)

	// Scoped read-only token owned by the bootstrap admin.
	var roCreated struct {
		Token  string `json:"token"`
		Record struct {
			ID string `json:"id"`
		} `json:"record"`
	}
	status := srv.mustJSON("POST", "/api/v1/auth/tokens", srv.adminToken, map[string]any{
		"name": "e2e-readonly", "scopes": []string{"read"}, "days": 1,
	}, &roCreated)
	if status != http.StatusCreated {
		t.Fatalf("create read token status=%d", status)
	}
	roToken := roCreated.Token

	// A write token for audit attribution assertions.
	var rwCreated struct {
		Token  string `json:"token"`
		Record struct {
			ID string `json:"id"`
		} `json:"record"`
	}
	status = srv.mustJSON("POST", "/api/v1/auth/tokens", srv.adminToken, map[string]any{
		"name": "e2e-agent-writer", "scopes": []string{"read", "write"}, "days": 1,
	}, &rwCreated)
	if status != http.StatusCreated || rwCreated.Token == "" {
		t.Fatalf("create write token status=%d", status)
	}

	// Read-only token cannot write through the CLI.
	cliWrite := runKern(t, srv.kernBin, srv.base, roToken, nil, "runs", "cancel", seed.RunID, "--yes")
	if cliWrite.code == 0 {
		t.Fatalf("read-only CLI cancel succeeded: out=%s", cliWrite.stdout)
	}
	if !strings.Contains(cliWrite.stderr, "write scope") && !strings.Contains(cliWrite.stderr, "insufficient_scope") {
		t.Fatalf("CLI read-only refusal unclear: %s", cliWrite.stderr)
	}
	var detail struct {
		Run struct {
			Status     string `json:"status"`
			Conclusion string `json:"conclusion"`
		} `json:"run"`
	}
	srv.mustJSON("GET", "/api/v1/runs/"+seed.RunID, srv.adminToken, nil, &detail)
	if detail.Run.Status == "cancelled" {
		t.Fatal("read-only CLI write mutated the run")
	}

	// Read-only token cannot write through MCP HTTP and stdio.
	mcpRO := newMCPHTTP(t, srv.base, roToken)
	mcpRO.initialize()
	text, isErr := mcpRO.callTool("control_run", map[string]any{"action": "cancel", "run_id": seed.RunID, "confirm": true})
	if !isErr || !strings.Contains(text, "write scope") {
		t.Fatalf("read-only MCP HTTP write refusal wrong: isErr=%v text=%s", isErr, text)
	}
	stdioRO := startStdioMCP(t, srv.kernBin, srv.base, roToken)
	stdioRO.initialize()
	text, isErr = stdioRO.callTool("manage_project", map[string]any{"action": "sync", "project": seed.Slug})
	if !isErr || !strings.Contains(text, "write scope") {
		t.Fatalf("read-only MCP stdio write refusal wrong: isErr=%v text=%s", isErr, text)
	}

	// Second org with an admin API token: every foreign target looks missing.
	ctx := context.Background()
	st, err := store.Open(ctx, srv.dsn)
	if err != nil {
		t.Fatalf("open scratch store: %v", err)
	}
	defer st.Close()
	suffix := uuidSuffix()
	hash, err := auth.HashPassword("org-b-pass-123456")
	if err != nil {
		t.Fatal(err)
	}
	userB, err := st.Bootstrap(ctx, "org-b-"+suffix, "Org B "+suffix, "b-"+suffix+"@kern.local", "B", hash)
	if err != nil {
		t.Fatalf("bootstrap org B: %v", err)
	}
	tokRaw, hashB, err := auth.NewToken(auth.APIPrefix)
	if err != nil {
		t.Fatal(err)
	}
	tokB, err := st.CreateAPIToken(ctx, userB.ID, "e2e-org-b-admin", auth.TokenPrefix(tokRaw), hashB,
		[]string{"read", "write", "admin"}, nil, nil, nil, 0)
	if err != nil {
		t.Fatalf("create org B token: %v", err)
	}
	_ = tokB

	// CLI: foreign read and rerun look not found and exit non-zero.
	cliShow := runKern(t, srv.kernBin, srv.base, tokRaw, nil, "runs", "show", seed.RunID, "--json")
	if cliShow.code == 0 || !strings.Contains(cliShow.stderr, "not_found") {
		t.Fatalf("cross-org CLI show exit=%d out=%s err=%s", cliShow.code, cliShow.stdout, cliShow.stderr)
	}
	cliRerun := runKern(t, srv.kernBin, srv.base, tokRaw, nil, "runs", "rerun", seed.RunID, "--failed", "--json")
	if cliRerun.code == 0 {
		t.Fatalf("cross-org CLI rerun succeeded: %s", cliRerun.stdout)
	}
	// MCP HTTP and stdio both refuse the foreign run.
	mcpB := newMCPHTTP(t, srv.base, tokRaw)
	mcpB.initialize()
	text, isErr = mcpB.callTool("get_run", map[string]any{"run_id": seed.RunID})
	if !isErr || !strings.Contains(text, "not found") {
		t.Fatalf("cross-org MCP HTTP get_run: isErr=%v text=%s", isErr, text)
	}
	text, isErr = mcpB.callTool("control_run", map[string]any{"action": "cancel", "run_id": seed.RunID, "confirm": true})
	if !isErr {
		t.Fatalf("cross-org MCP HTTP cancel succeeded: %s", text)
	}
	stdioB := startStdioMCP(t, srv.kernBin, srv.base, tokRaw)
	stdioB.initialize()
	text, isErr = stdioB.callTool("get_run", map[string]any{"run_id": seed.RunID})
	if !isErr || !strings.Contains(text, "not found") {
		t.Fatalf("cross-org MCP stdio get_run: isErr=%v text=%s", isErr, text)
	}
	text, isErr = stdioB.callTool("control_run", map[string]any{"action": "cancel", "run_id": seed.RunID, "confirm": true})
	if !isErr {
		t.Fatalf("cross-org MCP stdio cancel succeeded: %s", text)
	}

	// Agent writes are audited with the token identity: MCP write + CLI write.
	mcpRW := newMCPHTTP(t, srv.base, rwCreated.Token)
	mcpRW.initialize()
	text, isErr = mcpRW.callTool("control_run", map[string]any{"action": "rerun_failed", "run_id": seed.RunID})
	if isErr {
		t.Fatalf("write-token MCP rerun_failed failed: %s", text)
	}
	var audit struct {
		Events []struct {
			Action   string         `json:"action"`
			Target   string         `json:"target"`
			Metadata map[string]any `json:"metadata"`
		} `json:"events"`
	}
	srv.mustJSON("GET", "/api/v1/audit?limit=200", srv.adminToken, nil, &audit)
	foundMCP := false
	for _, e := range audit.Events {
		if e.Action == "mcp.control_run" && e.Metadata["token_id"] == rwCreated.Record.ID && e.Metadata["token_name"] == "e2e-agent-writer" {
			foundMCP = true
		}
	}
	if !foundMCP {
		t.Fatalf("no mcp.control_run audit row with token identity: %+v", audit.Events)
	}
	seedCLI := srv.seedFailedRun(t)
	cliRW := runKern(t, srv.kernBin, srv.base, rwCreated.Token, nil, "runs", "rerun", seedCLI.RunID, "--failed", "--json")
	if cliRW.code != 0 {
		t.Fatalf("write token CLI rerun failed: exit=%d err=%s", cliRW.code, cliRW.stderr)
	}
	audit.Events = nil
	srv.mustJSON("GET", "/api/v1/audit?limit=200", srv.adminToken, nil, &audit)
	foundCLI := false
	for _, e := range audit.Events {
		if e.Action == "api.write" && e.Metadata["token_id"] == rwCreated.Record.ID && e.Metadata["token_name"] == "e2e-agent-writer" {
			foundCLI = true
		}
	}
	if !foundCLI {
		t.Fatalf("no api.write audit row with token identity for CLI write: %+v", audit.Events)
	}

	// Risky writes return a preview until confirm / --yes; CLI dry-run previews
	// without mutating, and --yes applies.
	var queued struct {
		Run struct {
			ID string `json:"id"`
		} `json:"run"`
	}
	status = srv.mustJSON("POST", "/api/v1/projects/"+seed.Slug+"/workflows/"+seed.WorkflowID+"/runs", srv.adminToken, map[string]any{
		"event": "workflow_dispatch", "ref": "refs/heads/main",
	}, &queued)
	if status != http.StatusCreated || queued.Run.ID == "" {
		t.Fatalf("trigger queued run status=%d", status)
	}
	confirmRunID := queued.Run.ID
	text, isErr = mcpRW.callTool("control_run", map[string]any{"action": "cancel", "run_id": confirmRunID})
	if isErr {
		t.Fatalf("MCP cancel preview errored: %s", text)
	}
	preview := decodeToolMap(t, text)
	if preview["preview"] != true || preview["requires_confirmation"] != true {
		t.Fatalf("MCP risky write did not return preview: %s", text)
	}
	srv.mustJSON("GET", "/api/v1/runs/"+confirmRunID, srv.adminToken, nil, &detail)
	if detail.Run.Status == "cancelled" {
		t.Fatal("MCP preview mutated the run")
	}
	dry := runKern(t, srv.kernBin, srv.base, rwCreated.Token, nil, "runs", "cancel", confirmRunID, "--dry-run", "--json")
	if dry.code != 0 || !strings.Contains(dry.stdout, `"action": "run.cancel"`) {
		t.Fatalf("CLI dry-run preview wrong: exit=%d out=%s err=%s", dry.code, dry.stdout, dry.stderr)
	}
	noYes := runKern(t, srv.kernBin, srv.base, rwCreated.Token, nil, "runs", "cancel", confirmRunID)
	if noYes.code == 0 || !strings.Contains(noYes.stderr, "--yes") {
		t.Fatalf("CLI destructive without --yes wrong: exit=%d out=%s err=%s", noYes.code, noYes.stdout, noYes.stderr)
	}
	srv.mustJSON("GET", "/api/v1/runs/"+confirmRunID, srv.adminToken, nil, &detail)
	if detail.Run.Status == "cancelled" {
		t.Fatal("CLI preview/no-yes mutated the run")
	}
	stdioRW := startStdioMCP(t, srv.kernBin, srv.base, rwCreated.Token)
	stdioRW.initialize()
	text, isErr = stdioRW.callTool("control_run", map[string]any{"action": "cancel", "run_id": confirmRunID, "confirm": true})
	if isErr {
		t.Fatalf("stdio confirmed cancel failed: %s", text)
	}
	srv.mustJSON("GET", "/api/v1/runs/"+confirmRunID, srv.adminToken, nil, &detail)
	if detail.Run.Status != "cancelled" && detail.Run.Conclusion != "cancelled" {
		t.Fatalf("stdio confirmed cancel did not cancel run: %+v", detail.Run)
	}

	// Last-connected timestamp refreshes when an agent initializes MCP.
	var tokens struct {
		Tokens []struct {
			ID         string  `json:"id"`
			LastUsedAt *string `json:"last_used_at"`
		} `json:"tokens"`
	}
	srv.mustJSON("GET", "/api/v1/auth/tokens", srv.adminToken, nil, &tokens)
	seen := false
	for _, tok := range tokens.Tokens {
		if tok.ID == rwCreated.Record.ID {
			seen = true
			if tok.LastUsedAt == nil {
				t.Fatal("MCP initialize did not record last_used_at")
			}
		}
	}
	if !seen {
		t.Fatal("write token missing from token list")
	}

	// Capped tokens cannot mint unlimited or more generous children over HTTP
	// or stdio (canonical TTL-based manage_tokens and legacy alias paths).
	var capped struct {
		Token  string `json:"token"`
		Record struct {
			ID string `json:"id"`
		} `json:"record"`
	}
	status = srv.mustJSON("POST", "/api/v1/auth/tokens", srv.adminToken, map[string]any{
		"name": "e2e-capped", "scopes": []string{"read", "write"}, "max_concurrent": 1, "days": 1,
	}, &capped)
	if status != http.StatusCreated || capped.Token == "" {
		t.Fatalf("create capped token status=%d", status)
	}
	mcpCap := newMCPHTTP(t, srv.base, capped.Token)
	mcpCap.initialize()
	for _, args := range []map[string]any{
		{"action": "create", "name": "unlimited-child", "ttl_minutes": 30, "max_concurrent": 0},
		{"action": "create", "name": "wider-child", "ttl_minutes": 30, "max_concurrent": 2},
		{"action": "create", "name": "default-unlimited-child", "ttl_minutes": 30},
	} {
		text, isErr = mcpCap.callTool("manage_tokens", args)
		if !isErr || !strings.Contains(text, "capped token cannot mint") {
			t.Fatalf("capped HTTP child %v: isErr=%v text=%s", args, isErr, text)
		}
	}
	text, isErr = mcpCap.callTool("manage_tokens", map[string]any{
		"action": "create", "name": "capped-ok", "ttl_minutes": 30, "max_concurrent": 1,
	})
	if isErr || !strings.Contains(text, "kern_") {
		t.Fatalf("capped HTTP allowed child: isErr=%v text=%s", isErr, text)
	}
	stdioCap := startStdioMCP(t, srv.kernBin, srv.base, capped.Token)
	stdioCap.initialize()
	text, isErr = stdioCap.callTool("kern_mint_agent_token", map[string]any{
		"name": "legacy-wider", "write": true, "ttl_minutes": 30, "max_concurrent": 2,
	})
	if !isErr || !strings.Contains(text, "capped token cannot mint") {
		t.Fatalf("capped stdio legacy TTL child: isErr=%v text=%s", isErr, text)
	}
	text, isErr = stdioCap.callTool("kern_mint_agent_token", map[string]any{
		"name": "legacy-unlimited", "write": true, "max_concurrent": 0,
	})
	if !isErr || !strings.Contains(text, "capped token cannot mint") {
		t.Fatalf("capped stdio legacy child: isErr=%v text=%s", isErr, text)
	}
	text, isErr = stdioCap.callTool("kern_mint_agent_token", map[string]any{
		"name": "legacy-ok", "write": true, "ttl_minutes": 15, "max_concurrent": 1,
	})
	if isErr || !strings.Contains(text, "kern_") {
		t.Fatalf("capped stdio allowed TTL child: isErr=%v text=%s", isErr, text)
	}
	text, isErr = stdioCap.callTool("kern_mint_agent_token", map[string]any{
		"name": "legacy-rest-ok", "write": true, "max_concurrent": 1,
	})
	if isErr || !strings.Contains(text, "kern_") {
		t.Fatalf("capped stdio allowed legacy REST child: isErr=%v text=%s", isErr, text)
	}
}

// TestE2ERuntimeSettingsLifecycle proves the fresh-install contract: a control
// plane started with bootstrap ENV only can be configured through the CLI and
// MCP, the values are written to the managed env file, they survive a restart,
// injected ENV drift is detected and repaired, and secrets never leak into a
// response, the CLI output, or the audit trail.
func TestE2ERuntimeSettingsLifecycle(t *testing.T) {
	srv := startE2EServer(t)
	const secret = "e2e-github-webhook-secret-value"

	readEnv := func() map[string]string {
		data, err := os.ReadFile(srv.envFile)
		if err != nil {
			t.Fatalf("read managed env file: %v", err)
		}
		out := map[string]string{}
		for _, line := range strings.Split(string(data), "\n") {
			line = strings.TrimSpace(line)
			if line == "" || strings.HasPrefix(line, "#") {
				continue
			}
			k, v, ok := strings.Cut(line, "=")
			if ok {
				out[strings.TrimSpace(k)] = strings.Trim(strings.TrimSpace(v), `"'`)
			}
		}
		return out
	}
	runtimeJSON := func() string {
		status, data, _ := srv.request(http.MethodGet, "/api/v1/settings/runtime", srv.adminToken, nil, "")
		if status != http.StatusOK {
			t.Fatalf("GET /settings/runtime = %d %s", status, data)
		}
		return string(data)
	}

	// CLI sets a hot string and a secret read from stdin.
	if res := runKern(t, srv.kernBin, srv.base, srv.adminToken, nil,
		"settings", "set", "--scope", "runtime", "default_image", "ghcr.io/e2e/ci:1"); res.code != 0 {
		t.Fatalf("cli set default_image: code=%d out=%s err=%s", res.code, res.stdout, res.stderr)
	}
	res := runKernCmd(t, srv.kernBin, srv.base, srv.adminToken, nil, secret+"\n",
		"settings", "set", "--scope", "runtime", "github_webhook_secret", "-")
	if res.code != 0 {
		t.Fatalf("cli set secret: code=%d out=%s err=%s", res.code, res.stdout, res.stderr)
	}
	if strings.Contains(res.stdout+res.stderr, secret) {
		t.Fatalf("cli output echoed the secret: %s%s", res.stdout, res.stderr)
	}
	// A secret never takes a positional value.
	if res := runKern(t, srv.kernBin, srv.base, srv.adminToken, nil,
		"settings", "set", "--scope", "runtime", "github_webhook_secret", secret); res.code == 0 {
		t.Fatal("cli accepted a positional secret value")
	}

	// Managed env file: values written, mode 0600, comments preserved.
	envMap := readEnv()
	if envMap["KERN_DEFAULT_IMAGE"] != "ghcr.io/e2e/ci:1" || envMap["KERN_GITHUB_WEBHOOK_SECRET"] != secret {
		t.Fatalf("env writeback = %v", envMap)
	}
	fi, err := os.Stat(srv.envFile)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("managed env file mode = %v, want 0600", fi.Mode().Perm())
	}
	if data, _ := os.ReadFile(srv.envFile); !strings.Contains(string(data), "# managed by kern") {
		t.Fatalf("managed env file lost its comment: %s", data)
	}

	// The API reports the secret as set without returning it.
	body := runtimeJSON()
	if strings.Contains(body, secret) {
		t.Fatal("GET /settings/runtime leaked the secret value")
	}
	if !strings.Contains(body, `"secret_set":true`) {
		t.Fatalf("secret_set not reported: %s", body)
	}

	// MCP sets a restart-required value and reads the surface back.
	mcp := newMCPHTTP(t, srv.base, srv.adminToken)
	mcp.initialize()
	if text, isErr := mcp.callTool("kern_set_settings", map[string]any{
		"key": "oidc_issuer", "value": "https://idp.e2e.test",
	}); isErr {
		t.Fatalf("mcp kern_set_settings: %s", text)
	}
	if text, isErr := mcp.callTool("kern_get_settings", map[string]any{}); isErr || !strings.Contains(text, "https://idp.e2e.test") {
		t.Fatalf("mcp kern_get_settings: isErr=%v text=%s", isErr, text)
	}
	if envMap = readEnv(); envMap["KERN_OIDC_ISSUER"] != "https://idp.e2e.test" {
		t.Fatalf("mcp set did not write the env file: %v", envMap)
	}

	// Restart: the values come back from the database, not from process memory.
	srv.restart()
	srv.adminToken = srv.loginToken("admin@kern.local", "kern-admin-password", "e2e-admin")
	body = runtimeJSON()
	for _, want := range []string{"ghcr.io/e2e/ci:1", "https://idp.e2e.test"} {
		if !strings.Contains(body, want) {
			t.Fatalf("settings did not survive restart (%q missing): %s", want, body)
		}
	}

	// Inject drift, detect it, and repair it.
	if err := os.WriteFile(srv.envFile, []byte("KERN_DEFAULT_IMAGE=drifted-value\nKERN_OIDC_ISSUER=https://idp.e2e.test\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if body = runtimeJSON(); !strings.Contains(body, `"drift":true`) {
		t.Fatalf("drift not detected: %s", body)
	}
	if res := runKern(t, srv.kernBin, srv.base, srv.adminToken, nil, "settings", "diff"); res.code != 0 {
		t.Fatalf("settings diff: code=%d err=%s", res.code, res.stderr)
	}
	if res := runKern(t, srv.kernBin, srv.base, srv.adminToken, nil, "settings", "sync", "--yes"); res.code != 0 {
		t.Fatalf("settings sync: code=%d out=%s err=%s", res.code, res.stdout, res.stderr)
	}
	envMap = readEnv()
	if envMap["KERN_DEFAULT_IMAGE"] != "ghcr.io/e2e/ci:1" {
		t.Fatalf("sync did not repair drift: %v", envMap)
	}
	if envMap["KERN_GITHUB_WEBHOOK_SECRET"] != secret {
		t.Fatalf("sync dropped the persisted secret: %v", envMap)
	}

	// Unset removes the override and the managed env entry.
	if res := runKern(t, srv.kernBin, srv.base, srv.adminToken, nil,
		"settings", "unset", "--scope", "runtime", "default_image", "--yes"); res.code != 0 {
		t.Fatalf("settings unset: code=%d out=%s err=%s", res.code, res.stdout, res.stderr)
	}
	if _, ok := readEnv()["KERN_DEFAULT_IMAGE"]; ok {
		t.Fatalf("unset left the managed env entry: %v", readEnv())
	}
	if body = runtimeJSON(); strings.Contains(body, "ghcr.io/e2e/ci:1") {
		t.Fatalf("unset left the override: %s", body)
	}

	// Bootstrap-only keys stay environment-only.
	if res := runKern(t, srv.kernBin, srv.base, srv.adminToken, nil,
		"settings", "set", "--scope", "runtime", "database_url", "postgres://nope"); res.code == 0 {
		t.Fatal("cli accepted a bootstrap-only key")
	}

	// No step leaked the secret into the audit trail.
	status, audit, _ := srv.request(http.MethodGet, "/api/v1/audit", srv.adminToken, nil, "")
	if status != http.StatusOK {
		t.Fatalf("GET /audit = %d %s", status, audit)
	}
	if strings.Contains(string(audit), secret) {
		t.Fatal("audit trail leaked the secret value")
	}
	if !strings.Contains(string(audit), "settings.github_webhook_secret") {
		t.Fatalf("secret write was not audited: %s", audit)
	}
}
