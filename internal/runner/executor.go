package runner

// executor runs a claimed job in a single ephemeral Docker container. Steps execute
// via `docker exec` so each step exposes its exit code; the container rootfs stays
// read-only and capabilities are dropped (plan.md execution invariants).
//
// State that must survive between steps lives on the mounted host dir /github/cmd:
// GITHUB_ENV accumulates exported variables, GITHUB_PATH carries PATH entries and
// GITHUB_OUTPUT carries step outputs; the host merges the files between steps.

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"go.uber.org/zap"
	"golang.org/x/sync/errgroup"

	"github.com/dvorinka/kern/internal/secrets"
)

const (
	containerWorkspace  = "/github/workspace"
	containerCmdDir     = "/github/cmd"
	containerScriptDir  = "/kern/scripts"
	containerCacheDir   = "/kern/cache"
	containerTmpDir     = "/kern/tmp"
	containerSandboxBin = "/kern/sandbox-bin"
	jobUID              = 1000 // container process runs unprivileged

	// privilegedKeepaliveCmd installs a passthrough sudo shim inline at
	// container start (avoiding a separate docker exec roundtrip) and waits on
	// sleep so SIGTERM exits promptly.
	privilegedKeepaliveCmd = `command -v sudo >/dev/null || { printf '#!/bin/sh\nexec "$@"\n' > /usr/local/bin/sudo && chmod +x /usr/local/bin/sudo; }; trap 'exit 0' TERM INT; while true; do sleep 30 & wait $!; done`
	sandboxKeepaliveCmd    = `trap 'exit 0' TERM INT; while true; do sleep 30 & wait $!; done`

	// sandboxSudoShim replaces an image's sudo in sandboxed jobs. The stock
	// sudo error ("The no new privileges flag is set") is opaque; this exits
	// non-zero with the actual trust boundary and the supported remedies.
	sandboxSudoShim = `#!/bin/sh
cat >&2 <<'EOF'
KERN: sudo is unavailable in this sandboxed job (uid 1000, --cap-drop ALL, no-new-privileges, read-only rootfs).
KERN: this step requires privileged runtime capabilities (root, package installation, systemd, podman, docker socket).
KERN: trusted/protected runs are privileged; for same-repo pull_request runs enable project setting pr_trust=trusted, or trigger the workflow on a trusted ref (push, workflow_dispatch, pull_request_target).
KERN: fork PR runs can never be promoted. The job's actual capabilities are in KERN_JOB_CAPABILITIES.
EOF
exit 1
`
)

// Capability labels advertised by runners and accepted as workflow requests.
const (
	privilegedCapabilityLabel = "kern-privileged"
	sandboxedCapabilityLabel  = "kern-sandboxed"
	systemdCapabilityLabel    = "kern-systemd"
)

// hostSystemdProbe reports whether this process is running directly on a
// Linux host with systemd as PID 1 plus the systemd-run executable. Docker
// job containers do not qualify; only a host executor can expose the host's
// systemd user-scope/bus to trusted steps.
var hostSystemdProbe = func() bool {
	if runtime.GOOS != "linux" {
		return false
	}
	if fi, err := os.Stat("/run/systemd/system"); err != nil || !fi.IsDir() {
		return false
	}
	if _, err := exec.LookPath("systemd-run"); err != nil {
		return false
	}
	return true
}

// cacheDir is the runner-level persistent cache root on the host: it lives
// beside the per-job dirs under WorkRoot but is never removed by cleanup().
func cacheDir(workRoot string) string {
	return filepath.Join(workRoot, "_cache")
}

// jobCacheDir picks the host dir mounted at /kern/cache. Trusted jobs share
// the runner-level cache (toolchains, pnpm store, gradle init.d). Untrusted
// fork/PR jobs get a per-job scratch dir instead — the shared tree contains
// executable material (gradle init scripts, action copies, tool binaries)
// that a poisoned write would aim at the next trusted job (#369).
func (e *executor) jobCacheDir() string {
	if !e.privileged() {
		dir := filepath.Join(e.cfg.WorkRoot, e.jobID, "cache")
		_ = os.MkdirAll(dir, 0o777)
		_ = os.Chmod(dir, 0o777) // MkdirAll honours umask; actions run as jobUID.
		return dir
	}
	return cacheDir(e.cfg.WorkRoot)
}

// ensureCacheMountLink points the in-container cache path at the runner's
// persistent cache. checkoutViaMirror runs git on the host but records
// container paths (/kern/cache) into worktree .git files; without the link
// the mirror lands in an unrelated directory the job container never
// mounts, and every git command inside the job fails with "not a git
// repository". This applies equally to native hosts and to containerized
// runners whose agent container does not bind-mount the work cache — in
// the latter case WorkRoot is mounted at the same path, so the link target
// is still the shared cache the job containers see.
func (a *Agent) ensureCacheMountLink() {
	if runtime.GOOS != "linux" {
		return
	}
	target := cacheDir(a.cfg.WorkRoot)
	if err := linkCachePath(containerCacheDir, target, a.log); err != nil {
		a.log.Warn("cache link failed", zap.String("path", containerCacheDir), zap.String("target", target), zap.Error(err))
	}
}

// linkCachePath makes link resolve to target. An existing directory that is
// not the target is moved aside (never deleted — it may hold warm caches);
// a wrong symlink or file is removed. No-op when link already resolves to
// target, e.g. a bind mount or containerized runner.
func linkCachePath(link, target string, log *zap.Logger) error {
	if err := os.MkdirAll(target, 0o777); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
		return err
	}
	if st, err := os.Lstat(link); err == nil {
		if tt, terr := os.Stat(target); terr == nil {
			if rst, rerr := os.Stat(link); rerr == nil && os.SameFile(rst, tt) {
				return nil
			}
		}
		if st.IsDir() {
			aside := fmt.Sprintf("%s.legacy-%d", link, time.Now().Unix())
			if rerr := os.Rename(link, aside); rerr != nil {
				return rerr
			}
			if log != nil {
				log.Info("cache link: moved stale dir aside", zap.String("from", link), zap.String("to", aside))
			}
		} else {
			_ = os.Remove(link)
		}
	}
	if err := os.Symlink(target, link); err != nil {
		return err
	}
	if log != nil {
		log.Info("cache link: created", zap.String("path", link), zap.String("target", target))
	}
	return nil
}

// hostCABundle is the trust store some job images do not ship.
// It is mounted at a KERN-owned path, never at /etc/ssl/certs — a distro
// package postinst (ca-certificates) replaces that file atomically and a
// bind mount makes it "Device or resource busy", failing every apt install.
const (
	hostCABundle       = "/etc/ssl/certs/ca-certificates.crt"
	containerCABundle  = "/kern/ca/ca-certificates.crt"
	containerCAEnvName = "SSL_CERT_FILE"
)

func jobCAMount() []string {
	if _, err := os.Stat(hostCABundle); err != nil {
		return nil
	}
	return []string{"-v", hostCABundle + ":" + containerCABundle + ":ro"}
}

// caEnv points the toolchains that read a bundle path at the mounted one.
// Go, curl, node, python and git each use their own variable.
func caEnv() []string {
	if _, err := os.Stat(hostCABundle); err != nil {
		return nil
	}
	return []string{
		"-e", containerCAEnvName + "=" + containerCABundle,
		"-e", "GIT_SSL_CAINFO=" + containerCABundle,
		"-e", "CURL_CA_BUNDLE=" + containerCABundle,
		"-e", "REQUESTS_CA_BUNDLE=" + containerCABundle,
		"-e", "NODE_EXTRA_CA_CERTS=" + containerCABundle,
	}
}

var (
	imageRe = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._/:@-]*$`)
	nonIDRe = regexp.MustCompile(`[^a-zA-Z0-9_-]`)
)

type executor struct {
	cfg     Config
	c       *client
	claim   *Claim
	secrets map[string]string
	// vars is the project configuration-variable map behind the `vars`
	// expression context. Values are plaintext like GitHub's — never masked.
	vars map[string]string
	log  *zap.Logger
	// logMask masks the per-run credentials (clone + GITHUB_TOKEN) that the
	// server-side secret masker cannot know about.
	logMask *secrets.Masker

	jobID     string
	container string
	// warmPool is the agent's optional standby pool; warmWorkRoot/warmWS are
	// set only when this job borrowed a pre-warmed single-use container.
	warm         *warmPool
	warmWorkRoot string
	warmWS       string
	warmChecked  bool // warm reservation attempted once per job before prepare phases
	// baseWorkRoot is the standard per-job dir created before prepare; when a
	// warm slot is borrowed cleanup removes it alongside the warm slot root.
	baseWorkRoot string
	// metrics accumulates docker stats peaks while the job container runs;
	// nil on the host executor and before the sampler starts (#134).
	metrics   *jobMetrics
	onMetrics func(*jobMetrics)
	// trashFn asynchronously deletes a renamed job work root so finishJob
	// never waits on removing large node_modules/target trees.
	trashFn func(string)
	// soloRunnerActive reports whether this job is currently the only active
	// job on the runner, enabling work-conserving JobCPUsMax expansion.
	soloRunnerActive func() bool
	// overloadActive reports whether runner pressure gates are tripped.
	overloadActive func() bool
	// testOutBuf retains up to 2 MiB of step output in memory for automatic
	// test timing/outcome parsing when no structured report file is written.
	testOutBuf cappedBuffer
	// phases records per-phase wall-clock timings (R4.5): image pull,
	// checkout, services, cache restore, step exec. Always non-nil so host
	// executors report phases too; merged into jobs.metrics at finish.
	phases *phaseTimer
	// bgPulls queues stale-while-revalidate image refreshes until this job's
	// containers are created, so a refresh cannot replace the tag between
	// metadata inspection and docker run for the job being prepared.
	bgPullMu sync.Mutex
	bgPulls  []func()
	// shell is the in-container interpreter; bash when present, sh otherwise
	// (GitHub runners fall back the same way — e.g. alpine images).
	shell string
	// imagePath is the job image's baked-in PATH, probed at container
	// create. The jobEnv PATH override must preserve it — toolchain images
	// like golang: add /usr/local/go/bin on top of the base list.
	imagePath       string
	cachedImageMeta *imageMetadata
	// imageInspectFn / imageProbeFn stub Docker metadata lookup and the
	// one-time throwaway metadata probe in tests.
	imageInspectFn func(context.Context, string) (string, string, error)
	imageProbeFn   func(context.Context, string) (imageProbeResult, error)
	// oomInspectFn stubs the authoritative Docker/cgroup OOM probe in tests.
	oomInspectFn func(context.Context, string) bool
	enc          *envBuilder
	// stepEnvExtra holds the multi-line vars docker's env-file cannot carry;
	// set per step by writeStepEnv and passed as -e args.
	stepEnvExtra map[string]string
	// stepEnvCtx is the current step's env: map, folded into the env
	// expression context for that step's interpolation and run body —
	// GitHub exposes a step's own env through ${{ env.* }}.
	stepEnvCtx map[string]string
	// eventPayload is the github.event expression context, built once at
	// container start and shared with the GITHUB_EVENT_PATH file.
	eventPayload map[string]any
	// jobEnvResolved caches claim.Job.Env after expression interpolation;
	// nil until the first expression context is built (post-prepare).
	jobEnvResolved map[string]string
	// runnerEnv carries operator-managed env overrides delivered on
	// heartbeat; merged into jobEnv so app values win over container
	// defaults but never over the GITHUB_*/RUNNER_* contract keys.
	runnerEnv map[string]string

	cancelled    atomic.Bool
	stepResults  map[string]*stepOutcome
	pendingCache []pendingCacheSave

	mu       sync.Mutex
	stop     chan struct{}
	stopped  sync.WaitGroup
	killFn   context.CancelFunc // kills the docker exec of the step in flight
	lastTail string             // log tail of the most recent step, for diagnosis
	// diskQuotaExceeded / hangDetected latch when the resource watchdogs
	// kill a step, so the diagnosis classifies the real cause.
	diskQuotaExceeded atomic.Bool
	hangDetected      atomic.Bool
	ann               annotationSink // ::error::/::warning:: commands seen by the step's log pumps

	scriptSeq         int               // unique script filenames across composite sub-steps
	sumBuf            bytes.Buffer      // composite sub-step summaries, folded into the parent step
	actionDirs        map[string]string // remote actions fetched this job, keyed by owner__repo__ref
	actionMu          sync.Mutex
	actionKeyLocks    map[string]*sync.Mutex
	actionCachePruned atomic.Bool    // persistent action cache swept once per job
	builtActionImages []string       // Dockerfile action images built during this job, removed in cleanup
	exprCtx           map[string]any // composite sub-step interpolation context; nil = runnerContext()

	postHooks []*actionHook          // post stack: armed lazily, popped LIFO
	postByKey map[string]*actionHook // dedup between pre-time and main-time arms
	preDone   map[string]bool        // top-level uses-steps whose pre phase was decided
	preFailed map[int]string         // step number -> setup/pre failure; main never runs

	// host marks the bare-metal executor: steps run as local processes with
	// no container boundary. The control plane only lets host runners claim
	// trusted trust tiers, so privileged() semantics still apply.
	host bool
	// eventHostPath is the host-side GITHUB_EVENT_PATH file on host executor;
	// docker mode mounts it at containerEventPath instead.
	eventHostPath string

	// preJobContainers snapshots daemon container IDs before this job's
	// container is created; cleanup reaps anything new that is not
	// KERN-managed. Nil when concurrency > 1 — parallel jobs cannot tell
	// their own spawns from a sibling's.
	preJobContainers map[string]bool

	// portReleases frees host-port holds taken by acquireServicePorts;
	// stopServices runs them once the service containers are gone.
	portReleases []func()

	// svcForwarders are the loopback port-forward containers started for
	// host:container service remaps on bridge jobs; stopServices removes
	// them alongside the service containers.
	svcForwarders []string
	svcForwardMu  sync.Mutex
	// svcSweepMu serializes orphan sweeps during parallel service starts.
	svcSweepMu     sync.Mutex
	svcPullMu      sync.Mutex
	servicesPulled bool

	// sweepOrphans removes kern-svc-*/kern-job-* containers leaked by dead
	// jobs before this job binds host ports; wired by the agent so the
	// executor stays daemon-agnostic in tests.
	sweepOrphans func(context.Context)

	// Service log streaming: docker logs -f per service folds into the
	// active step's log under a service:<name> marker. currentStep is the
	// last started step number; pending batches until a step exists.
	svcLogMu      sync.Mutex
	svcLogPending []byte
	svcLogWG      sync.WaitGroup
	svcLogCancel  context.CancelFunc
	currentStep   atomic.Int32

	// previewTunnels are per-preview cancellation handles for the runner-owned
	// reverse tunnels; previewsStopped prevents a late cancel-check respawning
	// them while cleanup is tearing the job down.
	previewMu       sync.Mutex
	previewTunnels  map[string]context.CancelFunc
	previewWG       sync.WaitGroup
	previewsStopped bool
}

type stepOutcome struct {
	Conclusion string // success | failure | skipped | cancelled
	Outcome    string // conclusion before continue-on-error is applied
	Outputs    map[string]string
}

func newJobExecutor(cfg Config, c *client, claim *Claim, secretMap, varMap map[string]string, log *zap.Logger) (*executor, error) {
	if !imageRe.MatchString(claim.Job.Image) {
		return nil, fmt.Errorf("invalid container image %q", claim.Job.Image)
	}
	id := sanitizeID(claim.Job.ID)
	if id == "" {
		return nil, fmt.Errorf("job id is empty")
	}
	workRoot := filepath.Join(cfg.WorkRoot, id)
	if err := initExecutorWorkRoot(workRoot); err != nil {
		return nil, err
	}
	// The persistent runner cache survives cleanup(); tool caches pointed at
	// it (GOMODCACHE, npm, pip) make warm runs skip network fetches entirely.
	if err := os.MkdirAll(cacheDir(cfg.WorkRoot), 0o777); err != nil {
		return nil, fmt.Errorf("create runner cache dir: %w", err)
	}
	_ = os.Chmod(cacheDir(cfg.WorkRoot), 0o777) // umask may have narrowed MkdirAll
	// _node holds the JavaScript action runtime; it must exist before
	// docker create or the daemon plants a root-owned dir the runner
	// cannot provision into.
	if err := os.MkdirAll(filepath.Join(cfg.WorkRoot, "_node"), 0o755); err != nil {
		return nil, fmt.Errorf("create node runtime dir: %w", err)
	}
	// The per-run GITHUB_TOKEN rides the claim payload; it joins the env-file
	// secrets so every step (shell, JS and Docker actions alike) sees it, and
	// both run tokens join the log masker — the server masker only knows
	// stored secrets, so without this an echoed token would land in the log
	// blob verbatim.
	maskValues := []string{}
	if claim.Run.CloneToken != "" {
		maskValues = append(maskValues, claim.Run.CloneToken)
	}
	if claim.Run.GitHubToken != "" {
		secretMap["GITHUB_TOKEN"] = claim.Run.GitHubToken
		maskValues = append(maskValues, claim.Run.GitHubToken)
	}
	// The job-scoped cache credential reaches steps as ACTIONS_RUNTIME_TOKEN;
	// an echoed value must not land in the log blob verbatim (#368).
	if claim.Job.CacheToken != "" {
		maskValues = append(maskValues, claim.Job.CacheToken)
	}
	// The job-scoped OIDC request credential reaches steps as
	// ACTIONS_ID_TOKEN_REQUEST_TOKEN; mask it like any other credential.
	if claim.Job.OIDCToken != "" {
		maskValues = append(maskValues, claim.Job.OIDCToken)
	}
	// Service registry credentials never reach step env, but a failed service
	// log/command can echo them — mask them in runner-side output too.
	for _, svc := range claim.Job.Services {
		if svc.Credentials != nil && svc.Credentials.Password != "" {
			maskValues = append(maskValues, svc.Credentials.Password)
		}
	}
	var logMask *secrets.Masker
	if len(maskValues) > 0 {
		logMask = secrets.NewMasker(maskValues)
	}
	return &executor{
		cfg: cfg, c: c, claim: claim, secrets: secretMap, vars: varMap, log: log, logMask: logMask,
		jobID:          claim.Job.ID,
		container:      fmt.Sprintf("kern-job-%s-%d", id, claim.Job.Attempt),
		baseWorkRoot:   workRoot,
		enc:            newEnvBuilder(claim, secretMap),
		stepResults:    map[string]*stepOutcome{},
		stop:           make(chan struct{}),
		host:           cfg.Executor == "host",
		phases:         newPhaseTimer(),
		previewTunnels: map[string]context.CancelFunc{},
	}, nil
}

// initExecutorWorkRoot prepares the standard per-job work-root layout. Warm
// slots call it too so a borrowed container sees the same directory shape.
func initExecutorWorkRoot(workRoot string) error {
	for _, dir := range []string{"workspace", "cmd", "scripts", "actions", "home", "tmp"} {
		p := filepath.Join(workRoot, dir)
		if err := os.MkdirAll(p, 0o755); err != nil {
			return fmt.Errorf("create %s dir: %w", dir, err)
		}
		if dir == "scripts" || dir == "actions" {
			continue // mounted read-only
		}
		// Job containers run as uid 1000; MkdirAll honours umask, so chmod
		// explicitly. Docker Desktop's uid mapping hid this on dev machines.
		if err := os.Chmod(p, 0o777); err != nil {
			return fmt.Errorf("chmod %s dir: %w", dir, err)
		}
	}
	// File-command targets exist before any step runs so non-shell executors
	// (JavaScript and Docker actions) find them already present; containers
	// run as uid 1000 so the files must be world-writable.
	for _, f := range []string{"GITHUB_ENV", "PATH_LINES", "GITHUB_OUTPUT", "STEP_SUMMARY", "GITHUB_STATE"} {
		p := filepath.Join(workRoot, "cmd", f)
		_ = os.WriteFile(p, nil, 0o666)
		_ = os.Chmod(p, 0o666)
	}
	return nil
}

// resetExecutorWorkRoot clears a warm slot in place: the container bind
// mounts point at these directory inodes, so contents are removed without
// unlinking the mounted roots themselves.
func resetExecutorWorkRoot(workRoot string) error {
	for _, dir := range []string{"workspace", "cmd", "scripts", "actions", "home", "tmp"} {
		p := filepath.Join(workRoot, dir)
		if err := os.MkdirAll(p, 0o755); err != nil {
			return err
		}
		entries, err := os.ReadDir(p)
		if err != nil {
			return err
		}
		for _, e := range entries {
			if err := os.RemoveAll(filepath.Join(p, e.Name())); err != nil {
				return err
			}
		}
	}
	entries, err := os.ReadDir(workRoot)
	if err != nil {
		return err
	}
	keep := map[string]bool{
		"workspace": true, "cmd": true, "scripts": true,
		"actions": true, "home": true, "tmp": true, "event.json": true,
	}
	for _, e := range entries {
		if keep[e.Name()] {
			continue
		}
		if err := os.RemoveAll(filepath.Join(workRoot, e.Name())); err != nil {
			return err
		}
	}
	if err := initExecutorWorkRoot(workRoot); err != nil {
		return err
	}
	// Truncate in place: event.json is also bind-mounted into the container.
	return os.WriteFile(filepath.Join(workRoot, "event.json"), nil, 0o644)
}

func sanitizeID(id string) string { return nonIDRe.ReplaceAllString(id, "-") }

func (e *executor) workRoot() string {
	if e.warmWorkRoot != "" {
		return e.warmWorkRoot
	}
	return filepath.Join(e.cfg.WorkRoot, sanitizeID(e.claim.Job.ID))
}

// wsContainer is the workspace path inside the job container. Privileged
// jobs get a per-job path: docker CLI calls resolve `./` client-side, so a
// compose bind becomes /github/workspaces/<job>/... — and the matching
// host-side symlink lands on this job's work root. A single global
// /github/workspace link races whenever concurrency > 1: a sibling job
// rewrites it mid-run and the daemon mounts the wrong (or a wiped)
// workspace.
func (e *executor) wsContainer() string {
	if e.warmWS != "" {
		return e.warmWS
	}
	if e.privileged() {
		return "/github/workspaces/" + sanitizeID(e.claim.Job.ID)
	}
	return containerWorkspace
}

// The helpers below resolve paths as executed code sees them: inside the job
// container for the docker executor, on the host filesystem for the host
// executor. The runner itself always uses the host paths (cmdDir, workRoot).
func (e *executor) wsPath() string {
	if e.host {
		return filepath.Join(e.workRoot(), "workspace")
	}
	return e.wsContainer()
}
func (e *executor) cmdEnvPath() string {
	if e.host {
		return e.cmdDir()
	}
	return containerCmdDir
}
func (e *executor) scriptDirPath() string {
	if e.host {
		return filepath.Join(e.workRoot(), "scripts")
	}
	return containerScriptDir
}
func (e *executor) actionsPath() string {
	if e.host {
		return filepath.Join(e.workRoot(), "actions")
	}
	return containerActionsDir
}
func (e *executor) cachePath() string {
	if e.host {
		return cacheDir(e.cfg.WorkRoot)
	}
	return containerCacheDir
}
func (e *executor) tmpPath() string {
	if e.host {
		return filepath.Join(e.workRoot(), "tmp")
	}
	return containerTmpDir
}
func (e *executor) actionHomePath() string {
	if e.host {
		return filepath.Join(e.workRoot(), "home")
	}
	return containerActionHome
}
func (e *executor) eventPath() string {
	if e.host {
		return e.eventHostPath
	}
	return containerEventPath
}

// prepare provisions the workspace and starts the idle job container. Lease
// renewal and the cancel watcher run throughout: a cold image pull can outlast
// the lease, and a requeue would race a second executor for the same job.
//
// In Docker mode, independent I/O phases (checkout, job image pull + metadata,
// baseline Node provisioning, egress/service network creation, service image
// pulls, and remote action prefetch) run concurrently before container start.
func (e *executor) prepare(ctx context.Context) error {
	e.stopped.Add(2)
	go func() {
		defer e.stopped.Done()
		e.leaseHeartbeat()
	}()
	go func() {
		defer e.stopped.Done()
		e.watchCancel()
	}()
	if e.host {
		e.phases.start("checkout")
		if err := e.checkout(ctx); err != nil {
			e.phases.stop("checkout")
			e.goStop()
			return fmt.Errorf("checkout: %w", err)
		}
		e.phases.stop("checkout")
		e.ensureGradleMirror()
		return e.prepareHost(ctx)
	}

	// Borrow the single-use warm container before checkout and remote-action
	// prefetch: prepare phases write into e.workRoot(), so the warm slot must
	// already be the active work root or the container mounts empty mounts.
	e.reserveWarmForWorkspace(ctx)
	g, gctx := errgroup.WithContext(ctx)
	g.Go(func() error {
		return e.prepareDockerWorkspace(gctx)
	})
	g.Go(func() error {
		e.phases.start("image_pull")
		err := e.pullImage(gctx)
		e.phases.stop("image_pull")
		if err != nil {
			return fmt.Errorf("pull image: %w", err)
		}
		meta := e.imageMetadata(gctx)
		e.mu.Lock()
		e.cachedImageMeta = &meta
		e.mu.Unlock()
		return nil
	})
	// Baseline toolset: node rides the provisioned runtime so `node`/`npm`
	// work in plain run steps. Best-effort - failures degrade to on-demand
	// provisioning inside JS actions.
	g.Go(func() error {
		if err := e.ensureNode(gctx, "node20"); err != nil {
			e.log.Warn("baseline node provision failed; JS actions will retry", zap.Error(err))
		} else {
			e.enc.persistPaths([]string{e.nodeBinDir("node20")})
		}
		return nil
	})
	g.Go(func() error {
		if !e.privileged() {
			if err := e.ensureEgress(gctx); err != nil {
				return fmt.Errorf("egress policy: %w", err)
			}
		}
		if err := e.ensureServiceNet(gctx); err != nil {
			return fmt.Errorf("service network: %w", err)
		}
		return nil
	})
	if len(e.claim.Job.Services) > 0 {
		g.Go(func() error {
			if err := e.pullServices(gctx); err != nil {
				return fmt.Errorf("start services: %w", err)
			}
			return nil
		})
	}
	g.Go(func() error {
		e.prefetchRemoteActions(gctx)
		return nil
	})
	if err := g.Wait(); err != nil {
		e.goStop()
		return err
	}

	if err := e.startContainer(ctx); err != nil {
		e.goStop()
		return fmt.Errorf("start container: %w", err)
	}
	e.startMetricsSampler(ctx)
	e.startDiskSampler(ctx)
	if len(e.claim.Job.Services) > 0 {
		e.phases.start("services")
		if err := e.startServices(ctx); err != nil {
			e.phases.stop("services")
			e.goStop()
			return fmt.Errorf("start services: %w", err)
		}
		e.phases.stop("services")
	}
	e.runQueuedBackgroundPulls()
	return nil
}

// reserveWarmForWorkspace snapshots pre-job containers, creates the shared
// buildx builder, and borrows a warm slot (when eligible) before any prepare
// phase writes to e.workRoot(). It is idempotent: prepare calls it before the
// concurrent prepare phases, and prepareDockerWorkspace calls it again so
// direct callers (and tests) get the same ordering.
func (e *executor) reserveWarmForWorkspace(ctx context.Context) {
	if e.warmChecked {
		e.ensureJobWorkspaceLink()
		return
	}
	e.warmChecked = true
	if !e.cfg.Local && e.cfg.Concurrency <= 1 {
		e.preJobContainers = containerIDs(ctx)
	}
	if e.privileged() {
		e.ensureBuildxBuilder(ctx)
	}
	e.tryStartWarm(ctx)
	// Publish the host-side workspace path before checkout rewrites the
	// worktree admin gitdir to its container path. Otherwise a sibling job
	// on the same multi-slot runner can run `git worktree prune` in the
	// window before the container starts and delete this live worktree.
	e.ensureJobWorkspaceLink()
}

// prepareDockerWorkspace reserves the container (warm slot first) and checks
// out the repository into the workspace that container will mount. Ordering
// matters: borrowing a warm container resets its slot work root empty, so a
// checkout that ran before the borrow would sit in the unused base job dir
// while the job sees an empty workspace (the v1.6.x warm-pool regression).
func (e *executor) prepareDockerWorkspace(ctx context.Context) error {
	e.reserveWarmForWorkspace(ctx)
	e.phases.start("checkout")
	err := e.checkout(ctx)
	e.phases.stop("checkout")
	if err != nil {
		return fmt.Errorf("checkout: %w", err)
	}
	e.ensureGradleMirror()
	// Only unprivileged jobs run as jobUID; privileged jobs run as root
	// and already own the cloned workspace when the runner is root.
	if !e.privileged() {
		chownTree(filepath.Join(e.workRoot(), "workspace"), jobUID)
	}
	return nil
}

// prepareHost finishes provisioning for the bare-metal executor: no image
// pull, no container, no services, no egress proxy — the job's trust tier
// already guarantees this runner only sees trusted work. Unsupported
// substrate features surface as explicit KERN: diagnostics in the first
// step's log rather than failing silently.
func (e *executor) prepareHost(ctx context.Context) error {
	e.shell = hostShell()
	if e.privileged() {
		e.ensureBuildxBuilder(ctx)
		e.prepareJobBuildxConfig()
	}
	e.eventPayload = e.eventPayloadMap()
	if p, err := e.writeEventPayload(); err != nil {
		e.log.Warn("event payload write failed; GITHUB_EVENT_PATH unset", zap.Error(err))
	} else {
		e.eventHostPath = p
	}
	notes := []string{}
	if e.claim.Job.Image != "" {
		notes = append(notes, fmt.Sprintf("container image %q ignored (no container on host executor)", e.claim.Job.Image))
	}
	svcNote := ""
	if n := len(e.claim.Job.Services); n > 0 {
		if dockerAvailable() {
			// kern-docker host: services run on the native daemon with the
			// VM reachability model — declared ports answer on loopback.
			if err := e.ensureServiceNet(ctx); err != nil {
				return fmt.Errorf("service network: %w", err)
			}
			if err := e.startServices(ctx); err != nil {
				e.goStop()
				return fmt.Errorf("start services: %w", err)
			}
			for _, svc := range e.claim.Job.Services {
				if len(svc.Ports) == 0 {
					svcNote = "service '" + svc.Name + "' has no ports — DNS-only between services; declare ports: for loopback access"
					break
				}
			}
		} else {
			svcNote = fmt.Sprintf("%d service container(s) ignored (services need a docker daemon on this host)", n)
		}
	}
	if svcNote != "" {
		notes = append(notes, svcNote)
	}
	if len(notes) > 0 && len(e.claim.Steps) > 0 {
		step := StepSpec{Number: e.claim.Steps[0].Number}
		e.logStep(step, "KERN: host executor on "+runtime.GOOS+"/"+runtime.GOARCH+" — "+strings.Join(notes, "; "))
	}
	// Host mode gets the same work-root budget as containers — ENOSPC is
	// worse bare-metal, where nothing isolates the job from the host fs.
	e.startDiskSampler(ctx)
	e.runQueuedBackgroundPulls()
	return nil
}

// hostShell picks the interpreter for host-mode steps: bash when present,
// sh otherwise — the same fallback the container path applies.
func hostShell() string {
	for _, p := range []string{"/bin/bash", "/bin/sh", "bash", "sh"} {
		if _, err := exec.LookPath(p); err == nil {
			return p
		}
	}
	return "/bin/sh"
}

// logEnvAudit writes the materialized environment into the first step's
// log — NAMES only, never values. A missing or stale env var (or a secret
// that never reached the job) is then a 30-second diagnosis instead of a
// guess; untrusted runs simply show an empty secrets list.
func (e *executor) logEnvAudit(step StepSpec) {
	e.logStep(step, e.envAuditLine())
}

func (e *executor) envAuditLine() string {
	envNames := make([]string, 0, 64)
	for k := range e.jobEnv() {
		envNames = append(envNames, k)
	}
	for k := range e.claim.Job.Env {
		if isReservedCapabilityKey(k) {
			continue
		}
		envNames = append(envNames, k)
	}
	sort.Strings(envNames)
	var b strings.Builder
	b.WriteString("KERN: env: ")
	b.WriteString(strings.Join(envNames, " "))
	if names := sortedKeys(e.secrets); len(names) > 0 {
		b.WriteString(" | secrets: ")
		b.WriteString(strings.Join(names, " "))
	}
	if names := sortedKeys(e.vars); len(names) > 0 {
		b.WriteString(" | vars: ")
		b.WriteString(strings.Join(names, " "))
	}
	if len(e.claim.ConfigWarnings) > 0 {
		// Claim-time findings: undefined secrets.*/vars.* refs (#413) and
		// id-token/OIDC availability warnings. Name them here so a missing
		// credential is a 30-second diagnosis instead of a silent skip.
		b.WriteString(" | warnings: ")
		b.WriteString(strings.Join(e.claim.ConfigWarnings, "; "))
	}
	b.WriteString(" | capabilities: ")
	b.WriteString(strings.Join(e.jobCapabilities(), ","))
	return b.String()
}

func sortedKeys(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func (e *executor) goStop() {
	select {
	case <-e.stop:
	default:
		close(e.stop)
	}
}

// docker runs a docker CLI command, attaching its output to errors.
func (e *executor) docker(ctx context.Context, args ...string) error {
	cmd := exec.CommandContext(ctx, "docker", args...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("docker %s: %s", strings.Join(args, " "), strings.TrimSpace(string(out)))
	}
	return nil
}

func (e *executor) pull(ctx context.Context) error {
	return e.pullImage(ctx)
}

// queueBackgroundPull stores a refresh to start after this job's containers
// are up. Callers run it best-effort; prepare failures discard the queue.
func (e *executor) queueBackgroundPull(fn func()) {
	if fn == nil {
		return
	}
	e.bgPullMu.Lock()
	e.bgPulls = append(e.bgPulls, fn)
	e.bgPullMu.Unlock()
}

func (e *executor) runQueuedBackgroundPulls() {
	e.bgPullMu.Lock()
	pulls := e.bgPulls
	e.bgPulls = nil
	e.bgPullMu.Unlock()
	for _, fn := range pulls {
		fn()
	}
}

func (e *executor) pullImage(ctx context.Context) error {
	if _, err := exec.LookPath("docker"); err != nil {
		return fmt.Errorf("docker binary not found on runner host")
	}
	image := e.claim.Job.Image
	policy := NormalizePullPolicy(e.cfg.PullPolicy)
	exists := false
	if policy != PullPolicyAlways {
		exists = e.imageExists(ctx, image)
	}
	pullSync, refreshAsync := pullSmartDecision(policy, image, exists, lastImagePull(image), time.Now())
	if !pullSync {
		recordImageUse(e.cfg.WorkRoot, image)
		if refreshAsync {
			e.queueBackgroundPull(func() {
				triggerBackgroundPull(image, func(bctx context.Context) error {
					return e.docker(bctx, "pull", "-q", image)
				})
			})
		}
		return nil
	}
	if err := e.docker(ctx, "pull", "-q", image); err != nil {
		// A registry hiccup or an unauthenticated private ref must not kill a
		// job whose image is already on the host; the daemon resolves the local
		// tag when create runs. Only a genuinely absent image fails the job.
		if !exists && !e.imageExists(ctx, image) {
			return err
		}
		e.log.Warn("image pull failed; using the locally cached image",
			zap.String("image", image), zap.Error(err))
	} else {
		markImagePulled(image, time.Now())
	}
	recordImageUse(e.cfg.WorkRoot, image)
	return nil
}

func (e *executor) imageExists(ctx context.Context, image string) bool {
	return exec.CommandContext(ctx, "docker", "image", "inspect", image).Run() == nil
}

// containerNetworkArgs returns the docker create network flags for the job
// container and whether it shares the host network namespace. Privileged
// docker jobs default to a per-job bridge with the daemon host reachable as
// host.docker.internal; KERN_RUNNER_HOST_NET=1 restores legacy --network
// host. Sandboxed tiers never receive host networking or the host-gateway
// alias.
func (e *executor) containerNetworkArgs() ([]string, bool) {
	if e.privilegedBridgeJob() {
		// Service-backed jobs get a dedicated per-job bridge so ported
		// services share this container's netns instead of serializing on
		// hostPortLocks (#372). Serviceless jobs reuse Docker's default
		// bridge (still an isolated netns per container) to avoid paying
		// per-job network create/rm overhead.
		if len(e.claim.Job.Services) > 0 {
			return []string{"--network", e.serviceNet(),
				"--add-host", "host.docker.internal:host-gateway"}, false
		}
		return []string{"--add-host", "host.docker.internal:host-gateway"}, false
	}
	if e.privilegedHostNetJob() {
		return []string{"--network", "host"}, true
	}
	if e.egressRestricted() {
		return []string{"--network", e.egressNet()}, false
	}
	if len(e.networkedServices()) > 0 {
		return []string{"--network", e.serviceNet()}, false
	}
	return nil, false
}

// startContainer launches the idle job container in a single `docker run -d`.
func (e *executor) startContainer(ctx context.Context) error {
	if e.warmWorkRoot != "" {
		return nil // reserved before checkout so prepare wrote to its mounts
	}
	e.mu.Lock()
	cached := e.cachedImageMeta
	e.mu.Unlock()
	var meta imageMetadata
	if cached != nil {
		meta = *cached
	} else {
		meta = e.imageMetadata(ctx)
	}
	workRoot := e.workRoot()
	// GITHUB_EVENT_PATH: third-party actions read github.event.* from this
	// file. A write failure degrades to today's behaviour (no payload), so
	// log and continue rather than fail the job.
	eventPath := ""
	e.eventPayload = e.eventPayloadMap()
	if p, err := e.writeEventPayload(); err != nil {
		e.log.Warn("event payload write failed; GITHUB_EVENT_PATH unset", zap.Error(err))
	} else {
		eventPath = p
	}
	cmdHome := filepath.Join(workRoot, "cmd")
	scriptDir := filepath.Join(workRoot, "scripts")
	args := []string{
		"run", "-d", "--rm", "--name", e.container,
	}
	// Privileged docker jobs run on a per-job bridge by default (see
	// containerNetworkArgs); KERN_RUNNER_HOST_NET=1 restores host networking
	// for workflows that need true host-net compatibility. Sandboxed jobs
	// keep the isolated bridge/egress network.
	netArgs, hostNet := e.containerNetworkArgs()
	args = append(args, netArgs...)
	for _, svc := range e.claim.Job.Services {
		// On host networking every service shares the job netns, so the name
		// always maps to localhost; on a bridge only ported services do.
		if len(svc.Ports) > 0 || hostNet {
			args = append(args, "--add-host", svc.Name+":127.0.0.1")
		}
	}
	if !e.privileged() {
		args = append(args,
			"--user", fmt.Sprintf("%d:%d", jobUID, jobUID),
			"--cap-drop", "ALL",
			"--security-opt", "no-new-privileges",
			"--read-only",
			"--tmpfs", "/tmp:rw,noexec,nosuid,size=512m",
			"--tmpfs", "/run:rw,noexec,nosuid,size=64m",
		)
	} else {
		args = append(args, "-v", "/var/run/docker.sock:/var/run/docker.sock")
		// Job images ship no docker client; GitHub's ubuntu image does. The
		// runner seeds its own CLI + plugins into the host-visible work root
		// (docker -v sources resolve on the host), then mounts them read-only.
		cliDir := filepath.Join(e.cfg.WorkRoot, "_cli")
		if seeded, serr := seedDockerCLI(cliDir); serr == nil {
			args = append(args,
				"-v", filepath.Join(seeded, "docker")+":/usr/bin/docker:ro",
			)
			if plugins := filepath.Join(seeded, "cli-plugins"); dirExists(plugins) {
				args = append(args, "-v", plugins+":/usr/libexec/docker/cli-plugins:ro")
			}
		} else {
			e.log.Warn("docker cli seed failed; docker steps will lack the client", zap.Error(serr))
		}
	}
	// GitHub's _actions dir is writable — setup-* actions chmod and copy
	// files inside their own dir. Keep it read-only for sandboxed jobs so a
	// fork PR cannot poison the shared action cache; trusted jobs run as
	// root and get the writable mount.
	actionsMount := filepath.Join(workRoot, "actions") + ":" + containerActionsDir
	if !e.privileged() {
		actionsMount += ":ro"
	}
	args = append(args,
		"--memory", e.jobMemoryLimit(),
		"--cpus", e.jobCPUsLimit(),
		"--cpu-shares", strconv.Itoa(e.jobCPUShares()),
		"-v", filepath.Join(workRoot, "workspace")+":"+e.wsContainer(),
		"-v", cmdHome+":"+containerCmdDir,
		"-v", scriptDir+":"+containerScriptDir+":ro",
		"-v", actionsMount,
		"-v", filepath.Join(e.cfg.WorkRoot, "_node")+":"+containerNodeRoot+":ro",
		"-v", e.jobCacheDir()+":"+containerCacheDir,
		"-v", filepath.Join(workRoot, "home")+":"+containerActionHome,
	)
	if !e.privileged() {
		// Sandboxed jobs get an actionable sudo shim ahead of the image's
		// own sudo (which otherwise fails with an opaque no-new-privileges
		// error). The mount is read-only and does not alter container
		// hardening: uid 1000, cap-drop ALL, no-new-privileges and the
		// read-only rootfs all stay in place.
		if err := e.writeSandboxShims(workRoot); err != nil {
			return err
		}
		args = append(args, "-v", filepath.Join(workRoot, "sandbox-bin")+":"+containerSandboxBin+":ro")
		// The rootfs is read-only, and JVM-based actions resolve user.home
		// via getpwuid — not $HOME — so they would write into the image's
		// own home (e.g. ~/.gradle) and fail. Give uid 1000's passwd home
		// the same writable per-job home volume.
		if meta.Home != "" && meta.Home != containerActionHome {
			args = append(args, "-v", filepath.Join(workRoot, "home")+":"+meta.Home)
		}
	}
	// Pre-provisioned Android SDK (ops-installed under WorkRoot/_android-sdk
	// with a .complete marker — GitHub images ship one, bare ubuntu does
	// not). Mounted for every job; harmless for non-Android work.
	if sdk := filepath.Join(e.cfg.WorkRoot, "_android-sdk"); pathExists(filepath.Join(sdk, ".complete")) {
		args = append(args,
			"-v", sdk+":/opt/android-sdk",
			"-e", "ANDROID_HOME=/opt/android-sdk",
			"-e", "ANDROID_SDK_ROOT=/opt/android-sdk",
		)
	}
	args = append(args, jobCAMount()...)
	args = append(args, caEnv()...)
	if eventPath != "" {
		args = append(args, "-v", eventPath+":"+containerEventPath+":ro")
	}
	e.imagePath = meta.Path
	args = append(args, e.dockerEnvArgs()...)
	if e.egressRestricted() {
		for k, v := range e.egressEnv() {
			args = append(args, "-e", k+"="+v)
		}
	}
	args = append(args,
		"-v", filepath.Join(workRoot, "tmp")+":"+containerTmpDir,
	)
	if eventPath != "" {
		args = append(args, "-e", "GITHUB_EVENT_PATH="+containerEventPath)
	}
	keepalive := sandboxKeepaliveCmd
	if e.privileged() {
		keepalive = privilegedKeepaliveCmd
	}
	args = append(args,
		"--entrypoint", "/bin/sh",
		e.claim.Job.Image, "-c", keepalive,
	)
	cmd := exec.CommandContext(ctx, "docker", args...)
	out, err := cmd.Output()
	if err != nil {
		msg := strings.TrimSpace(string(out))
		if ee, ok := err.(*exec.ExitError); ok {
			if s := strings.TrimSpace(string(ee.Stderr)); s != "" {
				if msg != "" {
					msg += ": "
				}
				msg += s
			}
		}
		return fmt.Errorf("docker run: %s", msg)
	}
	e.finishContainerStart(ctx, meta, strings.TrimSpace(string(out)), true)
	return nil
}

// finishContainerStart publishes container identity, picks the shell and
// applies privileged post-start setup. Shared by fresh and warm containers.
func (e *executor) finishContainerStart(ctx context.Context, meta imageMetadata, containerID string, sudoReady bool) {
	// The container ID is the only handle a step has for docker-network
	// fixtures that must join the job netns — persist it like a
	// $GITHUB_ENV write so every later step and `env.` expression sees it.
	if containerID != "" {
		e.enc.persistKV("KERN_JOB_CONTAINER_ID", containerID)
		e.enc.persistKV("KERN_JOB_CONTAINER", e.container)
	}
	e.shell = "/bin/sh"
	if meta.HasBash {
		e.shell = "/bin/bash"
	}
	if e.privileged() {
		e.prepareJobBuildxConfig()
		if !sudoReady {
			_ = exec.CommandContext(ctx, "docker", "exec", e.container, "sh", "-c",
				`command -v sudo >/dev/null || { printf '#!/bin/sh\nexec "$@"\n' > /usr/local/bin/sudo && chmod +x /usr/local/bin/sudo; }`).Run()
		}
		// docker-compose `./` volumes resolve client-side to the workspace
		// path but the daemon mounts host-side. /github is a host dir
		// bind-mounted into the runner; point per-job links at this job's
		// workspace so client paths land on the right host path at any
		// concurrency. The legacy /github/workspace link stays for jobs
		// still on the shared path.
		if !e.cfg.Local && dirExists("/github") {
			_ = os.Remove("/github/workspace")
			_ = os.Symlink(filepath.Join(e.workRoot(), "workspace"), "/github/workspace")
			e.ensureJobWorkspaceLink()
		}
	}
}

// ensureJobWorkspaceLink points the host-side per-job path at this job's
// workspace so worktree gitdir files rewritten to the container path remain
// resolvable by host-side git commands such as `git worktree prune`.
func (e *executor) ensureJobWorkspaceLink() {
	if e.host || e.cfg.Local || !dirExists("/github") {
		return
	}
	dir := filepath.Join("/github", "workspaces")
	jobKey := sanitizeID(e.claim.Job.ID)
	ensureWorkspaceLink(dir, jobKey, e.workRoot())
	// A warm slot's container workspace is /github/workspaces/<slot-tag>;
	// its worktree admin gitdir records that path, so host-side git
	// commands (worktree prune) need the slot link too.
	if ws := e.wsContainer(); ws != "" {
		if slot := filepath.Base(ws); slot != "" && slot != jobKey {
			ensureWorkspaceLink(dir, slot, e.workRoot())
		}
	}
}

func ensureWorkspaceLink(linksDir, jobID, workRoot string) {
	if err := os.MkdirAll(linksDir, 0o755); err != nil {
		return
	}
	link := filepath.Join(linksDir, jobID)
	_ = os.Remove(link)
	_ = os.Symlink(filepath.Join(workRoot, "workspace"), link)
}

// tryStartWarm borrows a pre-warmed single-use container for an eligible
// trusted job. It resets the slot work root, attaches the per-job bridge and
// refreshes the event payload. Failures fall back to a fresh container.
func (e *executor) tryStartWarm(ctx context.Context) bool {
	if e.warm == nil || e.host || e.cfg.Local || e.cfg.HostNet || !e.privileged() {
		return false
	}
	if !warmClaimEligible(e.claim) || e.claim.Job.Image != e.warm.image {
		return false
	}
	wc := e.warm.borrow(ctx, e.claim)
	if wc == nil {
		return false
	}
	if e.needsServiceNet() {
		if err := e.docker(ctx, "network", "connect", e.serviceNet(), wc.name); err != nil {
			e.log.Warn("warm container network attach failed; using fresh container",
				zap.String("container", wc.name), zap.Error(err))
			e.warm.destroy(wc)
			return false
		}
	}
	// Resize pre-warmed containers in place for resource classes, workflow
	// hints, or OOM boosts so warm-pool reuse stays high for trusted jobs.
	mem := e.jobMemoryLimit()
	cpus := e.jobCPUsLimit()
	shares := strconv.Itoa(e.jobCPUShares())
	if err := e.docker(ctx, "update", "--cpus", cpus, "--cpu-shares", shares, "--memory", mem, "--memory-swap", mem, wc.name); err != nil {
		e.log.Warn("warm container resource update failed; using fresh container",
			zap.String("container", wc.name), zap.Error(err))
		e.warm.destroy(wc)
		return false
	}
	oldContainer, oldWS := e.container, e.warmWS
	e.container = wc.name
	e.warmWorkRoot = wc.workRoot
	e.warmWS = wc.ws
	e.eventPayload = e.eventPayloadMap()
	if _, err := e.writeEventPayload(); err != nil {
		e.log.Warn("warm container event payload failed; using fresh container", zap.Error(err))
		e.warm.destroy(wc)
		e.container = oldContainer
		e.warmWorkRoot = ""
		e.warmWS = oldWS
		return false
	}
	e.mu.Lock()
	cached := e.cachedImageMeta
	e.mu.Unlock()
	var meta imageMetadata
	if cached != nil {
		meta = *cached
	} else {
		meta = e.imageMetadata(ctx)
	}
	e.imagePath = meta.Path
	e.finishContainerStart(ctx, meta, wc.id, true)
	return true
}

// jobEnv is the environment every step sees, expressed mode-aware: container
// paths for docker, host paths for host. The docker executor flattens it to
// `-e K=V` args; the host executor merges it into the process environment.
// Docker `-e` semantics apply in both modes: these values override the
// per-step env file.
func (e *executor) jobEnv() map[string]string {
	env := map[string]string{
		// setup-* actions resolve @actions/tool-cache via RUNNER_TOOL_CACHE;
		// pointing it at the persistent runner cache makes installed SDKs warm.
		"KERN_CACHE_DIR": e.cachePath(),
		// Sibling containers (docker run -v "$PWD:/repo" ...) cannot
		// resolve the worktree .git file — it points into /kern/cache.
		// KERN_GIT_MOUNT is the ready-made mount arg that makes it
		// resolve (#459): the same source this job mounts at /kern/cache,
		// in both native and containerized runner layouts.
		"KERN_GIT_MOUNT":    "-v " + e.jobCacheDir() + ":" + containerCacheDir + ":ro",
		"RUNNER_TOOL_CACHE": e.cachePath() + "/_toolcache",
		// Same trick for Playwright: `npx playwright install` lands browsers
		// in the persistent cache so the next job skips a ~15min download.
		"PLAYWRIGHT_BROWSERS_PATH": e.cachePath() + "/ms-playwright",
		// pnpm's `store path` is cwd-sensitive: at a package-less repo root
		// it reports <root>/node_modules/.pnpm-store while `pnpm install`
		// inside a sub-package uses <root>/.pnpm-store — setup-node's
		// cache-save then validates a path that never existed and fails the
		// job's post hook (#175). pnpm_config_store_dir (pnpm's own env
		// prefix; npm_config_store_dir is ignored) pins one absolute store
		// dir so every invocation agrees — and doubles as a warm cross-job
		// store on the persistent cache mount.
		"pnpm_config_store_dir": e.cachePath() + "/pnpm-store",
		// Persistent Gradle home: every job on the runner shares the
		// dependency/wrapper/build cache, and the init.d script seeded by
		// ensureGradleMirror steers Maven Central fetches to the fleet
		// mirror. A workflow-set GRADLE_USER_HOME in job or step env still
		// wins — the per-step env file overrides docker -e.
		"GRADLE_USER_HOME": e.cachePath() + "/gradle",
		// Same story for Rust: without CARGO_HOME every job re-downloads
		// the registry index and gigabytes of crates.
		"CARGO_HOME": e.cachePath() + "/cargo",
		// Actions that run `npm i -g` (tauri-action) need a writable
		// global prefix; the image's is root-owned.
		"NPM_CONFIG_PREFIX": e.actionHomePath() + "/.npm-global",
		// npm's `config get cache` redacts UUID-looking values and then
		// refuses to print them — the per-job workRoot is a UUID, so a
		// HOME-derived cache path makes setup-node's cache lookup fail on
		// host executors. Pin the cache to the shared uuid-free _cache
		// dir; it doubles as a warm cross-job store.
		"npm_config_cache": e.cachePath() + "/npm",
		// Language toolchains default to $HOME — which is the per-job
		// ephemeral actionHome — so without these every job rebuilds
		// cold (#372). Dir names match the gc.go eviction units so the
		// cache sweeper already bounds them.
		"GOMODCACHE":          e.cachePath() + "/gomod",
		"GOCACHE":             e.cachePath() + "/gocache",
		"GOLANGCI_LINT_CACHE": e.cachePath() + "/golangci-lint",
		"PIP_CACHE_DIR":       e.cachePath() + "/pip",
		"UV_CACHE_DIR":        e.cachePath() + "/uv",
		"YARN_CACHE_FOLDER":   e.cachePath() + "/yarn",
		"RUSTUP_HOME":         e.cachePath() + "/rustup",
		"SCCACHE_DIR":         e.cachePath() + "/sccache",
		// The provisioned node bin dir leads PATH so its bundled yarn,
		// yarnpkg and corepack shims resolve inside JS actions too -
		// setup-node@v4 runs `yarn --version` on seeing a lockfile and
		// hard-fails when PATH lacks it (the per-step env file only
		// covers run steps, not the action's own process). The tail is
		// the image's own PATH - docker -e replaces it wholesale, so a
		// fixed base list would break toolchain images (golang:'s
		// /usr/local/go/bin). Sandboxed jobs prepend /kern/sandbox-bin so
		// the actionable sudo shim wins over the image's opaque sudo.
		"PATH": e.jobPath(),
		// RUNNER_TEMP must be exec-allowed: setup-* actions extract and run
		// installers there, and the container's /tmp tmpfs is noexec.
		"RUNNER_TEMP": e.tmpPath(),
		// go build/test scratch (GOTMPDIR) and generic temp (TMPDIR) must be
		// exec-allowed and roomier than the noexec /tmp tmpfs — `go test`
		// writes and executes binaries there.
		"GOTMPDIR": e.tmpPath(),
		"TMPDIR":   e.tmpPath(),
		// Actions resolve $HOME for tool state (setup-go GOPATH, npm config);
		// images may carry no writable home for uid 1000 at all.
		"HOME":               e.actionHomePath(),
		"GITHUB_WORKSPACE":   e.wsPath(),
		"RUNNER_ENVIRONMENT": "self-hosted",
		// Explicit runtime capability contract: workflows (and agents
		// debugging them) can branch on / report the actual execution profile
		// instead of guessing from trust_level or probing sudo.
		"KERN_TRUST_LEVEL":        e.trustLevel(),
		"KERN_JOB_PRIVILEGED":     strconv.FormatBool(e.privileged()),
		"KERN_JOB_SYSTEMD":        strconv.FormatBool(e.hasSystemd()),
		"KERN_JOB_CAPABILITIES":   strings.Join(e.jobCapabilities(), ","),
		"GITHUB_REPOSITORY":       defaultStr(e.claim.Run.RepoFullName, e.claim.Run.Project),
		"GITHUB_REPOSITORY_OWNER": repoOwner(e.claim.Run.RepoFullName),
		"GITHUB_SHA":              e.claim.Run.SHA,
		"GITHUB_REF":              e.claim.Run.Ref,
		// ref_name/ref_type power the classic echo "version=${GITHUB_REF_NAME#v}"
		// >> $GITHUB_OUTPUT release pattern — unset, it writes an empty output
		// that reads back as a missing one (kern#247).
		"GITHUB_REF_NAME":    refName(e.claim.Run.Ref),
		"GITHUB_REF_TYPE":    refType(e.claim.Run.Ref),
		"GITHUB_HEAD_REF":    e.claim.Run.HeadRef,
		"GITHUB_RUN_ID":      e.claim.Run.ID,
		"GITHUB_RUN_NUMBER":  itoa(e.claim.Run.Number),
		"GITHUB_RUN_ATTEMPT": itoa(e.claim.Job.Attempt),
		"GITHUB_JOB":         e.claim.Job.Key,
		// Actions test GITHUB_ACTIONS to detect CI; gh and release actions
		// read the event/workflow/actor triple.
		"GITHUB_ACTIONS":          "true",
		"GITHUB_EVENT_NAME":       e.claim.Run.Event,
		"GITHUB_WORKFLOW":         e.claim.Run.Workflow,
		"GITHUB_ACTOR":            e.claim.Run.Actor,
		"GITHUB_SERVER_URL":       serverURL(e.claim.Run.RepoURL),
		"GITHUB_API_URL":          apiURL(e.claim.Run.RepoURL),
		"GITHUB_GRAPHQL_URL":      graphqlURL(e.claim.Run.RepoURL),
		"GITHUB_TRIGGERING_ACTOR": e.claim.Run.Actor,
		// @actions/cache (setup-node/setup-go cache:, actions/cache/*) speaks
		// the GitHub cache-service protocol; point it at the job-scoped
		// compat endpoint on the control plane.
		"ACTIONS_CACHE_URL":     strings.TrimRight(e.c.base, "/") + "/api/v1/runners/jobs/" + e.jobID + "/ghcache/",
		"ACTIONS_RUNTIME_TOKEN": valueOr(e.claim.Job.CacheToken, e.c.token),
		"RUNNER_OS":             runnerGOOS(),
		"RUNNER_ARCH":           runnerArch(),
		"RUNNER_NAME":           e.cfg.Name,
		"KERN":                  "true",
		"CI":                    "true",
		// Default Compose project to the job UUID so nested-directory compose
		// runs still carry a job-scoped label for cleanup and never collide
		// across concurrent jobs. Workflow/step env can override this.
		"COMPOSE_PROJECT_NAME": e.jobID,
		// The workspace is cloned by the runner (uid 0) but steps run as
		// jobUID — tell git the tree is safe so VCS stamping works.
		"GIT_CONFIG_COUNT":   "1",
		"GIT_CONFIG_KEY_0":   "safe.directory",
		"GIT_CONFIG_VALUE_0": "*",
	}
	// Standard POSIX login vars GitHub-hosted runners provide; images often
	// leave them unset, which breaks `set -u` scripts that read $USER. Host
	// steps inherit the runner process's own identity from os.Environ, with
	// a user.Current fallback for bare systemd units that omit USER/LOGNAME.
	if !e.host {
		user := e.jobUser()
		env["USER"] = user
		env["LOGNAME"] = user
	} else {
		envUser, envLog := hostLoginVars()
		if envUser != "" {
			env["USER"] = envUser
		}
		if envLog != "" {
			env["LOGNAME"] = envLog
		}
	}
	if shell := e.jobShell(); shell != "" {
		env["SHELL"] = shell
	}
	if e.privileged() {
		// Persistent BuildKit: jobs reuse one docker-container builder and
		// its cache instead of paying for an isolated buildx_* builder per
		// job (#372). BUILDX_CONFIG is per-job (seeded from the shared
		// builder) so concurrent jobs cannot overwrite each other's current
		// builder metadata. Only privileged tiers carry the docker socket
		// these variables can reach.
		env["DOCKER_BUILDKIT"] = "1"
		env["BUILDX_BUILDER"] = "kern"
		env["BUILDX_CONFIG"] = e.jobBuildxConfigPath()
	}
	// Host steps inherit os.Environ (hostStepCmd) plus PATH_LINES; a fixed
	// PATH here would drop toolchain dirs the runner image doesn't control
	// (/opt/homebrew/bin, /usr/local/go/bin).
	if e.host {
		delete(env, "PATH")
	}
	// Operator-managed runner env fills keys the system env doesn't own —
	// app values beat container/env-file defaults (jobEnv goes out as docker
	// -e, which wins over --env-file) but never the GITHUB_*/RUNNER_*
	// contract keys above. Egress-restricted fork jobs are hostile and must
	// not inherit operator environment at all: mirror endpoints, internal
	// hosts, credentials and other fleet configuration are both private and
	// usually unreachable through the allowlist proxy.
	if !e.egressRestricted() {
		for k, v := range e.runnerEnv {
			if _, taken := env[k]; !taken {
				env[k] = v
			}
		}
	}
	if b, _ := e.claim.Run.Source["base_ref"].(string); b != "" {
		env["GITHUB_BASE_REF"] = b
	}
	if p := e.eventPath(); p != "" {
		env["GITHUB_EVENT_PATH"] = p
	}
	// GitHub-compatible job OIDC: only when the control plane enabled the
	// issuer, minted a job-scoped request token, the run is on an eligible
	// trust tier, and the job explicitly declares id-token: write.
	if tok := e.claim.Job.OIDCToken; tok != "" && oidcTrustAllowed(e.claim.Run.TrustLevel) &&
		e.claim.Job.Permissions["id-token"] == "write" {
		base := strings.TrimRight(e.c.base, "/")
		env["ACTIONS_ID_TOKEN_REQUEST_URL"] = base + "/api/v1/runners/jobs/" + e.jobID + "/oidc-token?api-version=2.0"
		env["ACTIONS_ID_TOKEN_REQUEST_TOKEN"] = tok
	}
	// Flaky-test quarantine is opt-in per project; only trusted/CI tiers get
	// the comma-separated flaky test names.
	if e.claim.Job.FlakyQuarantine && quarantineEnvAllowed(e.claim.Run.TrustLevel) {
		env["KERN_QUARANTINED_TESTS"] = strings.Join(e.claim.Job.QuarantinedTests, ",")
	}
	// Built-in Content-Addressable Remote Build Cache (R12.2): trusted jobs
	// receive read/write job-scoped tokens; non-egress-restricted PR jobs may
	// receive read-only tokens (PUT is rejected server-side with 403).
	if tok := e.claim.Job.CASToken; tok != "" && !e.egressRestricted() && e.c != nil {
		casURL := strings.TrimRight(e.c.base, "/") + "/api/v1/runners/jobs/" + e.jobID + "/cas"
		env["KERN_CAS_URL"] = casURL
		env["KERN_CAS_TOKEN"] = tok
		if os.Getenv("KERN_CAS_SCCACHE") == "1" && e.privileged() {
			env["SCCACHE_WEBDAV_ENDPOINT"] = casURL
		}
	}
	return env
}

// quarantineEnvAllowed is the trusted/CI trust gate for test quarantine env.
func quarantineEnvAllowed(level string) bool {
	switch level {
	case "trusted", "protected", "deployment":
		return true
	default:
		return false
	}
}

// cappedBuffer keeps the first maxTestOutputBytes of step output in memory
// without extra disk I/O for stdout-based test result ingestion.
const maxTestOutputBytes = 2 << 20

type cappedBuffer struct {
	mu  sync.Mutex
	buf []byte
}

func (b *cappedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if rem := maxTestOutputBytes - len(b.buf); rem > 0 {
		if len(p) > rem {
			b.buf = append(b.buf, p[:rem]...)
		} else {
			b.buf = append(b.buf, p...)
		}
	}
	return len(p), nil
}

func (b *cappedBuffer) Bytes() []byte {
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.buf) == 0 {
		return nil
	}
	out := make([]byte, len(b.buf))
	copy(out, b.buf)
	return out
}

// ingestTestReports best-effort posts recognized workspace test reports (and
// fallback stdout-parsed outcomes) for the active job; failures never change
// the job conclusion.
func (e *executor) ingestTestReports(ctx context.Context) error {
	if e.c == nil || e.claim == nil || e.claim.Job.ID == "" {
		return nil
	}
	fileTests := CollectTestResults(e.wsPath())
	var outTests []TestResult
	if raw := e.testOutBuf.Bytes(); len(raw) > 0 {
		outTests = ParseTestOutput(raw)
	}
	tests := mergeTestResults(fileTests, outTests)
	if len(tests) == 0 {
		return nil
	}
	pctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
	defer cancel()
	if err := e.c.postTests(pctx, e.claim.Job.ID, tests); err != nil {
		return err
	}
	if e.log != nil {
		e.log.Info("ingested test results", zap.Int("tests", len(tests)))
	}
	return nil
}

// oidcTrustAllowed mirrors the control plane's id-token trust gate: fork and
// pull_request runs are hostile and never receive an OIDC request credential.
func oidcTrustAllowed(level string) bool {
	switch level {
	case "trusted", "protected", "deployment":
		return true
	default:
		return false
	}
}

// repoOwner is the owner half of a full repository name ("" when absent).
func repoOwner(fullName string) string {
	owner, _, _ := strings.Cut(fullName, "/")
	return owner
}

// graphqlURL mirrors GITHUB_GRAPHQL_URL — api.github.com/graphql for
// github.com, /api/graphql on GHES-style hosts.
func graphqlURL(repoURL string) string {
	host := strings.TrimPrefix(serverURL(repoURL), "https://")
	if host == "github.com" {
		return "https://api.github.com/graphql"
	}
	return "https://" + host + "/api/graphql"
}

// dockerEnvArgs flattens jobEnv into sorted `-e K=V` docker create args.
func (e *executor) dockerEnvArgs() []string {
	env := e.jobEnv()
	keys := make([]string, 0, len(env))
	for k := range env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	args := make([]string, 0, len(keys)*2)
	for _, k := range keys {
		args = append(args, "-e", k+"="+env[k])
	}
	return args
}

// privileged reports whether this job runs with GitHub parity — root, a
// writable rootfs, and the docker socket. Maintainer-controlled trust levels
// ("trusted", "protected") opt in; fork/untrusted runs keep the sandbox.
// jobMemoryLimit / jobCPUsLimit honor per-job resource hints declared in
// the workflow env (KERN_JOB_MEMORY / KERN_JOB_CPUS). Trusted runs only —
// a fork could otherwise pin the host's cgroup ceilings.
//
// An automatic OOM retry may carry a bounded memory multiplier
// (mem_boost_factor). It is honored only for non-untrusted tiers (never
// fork/pull_request), never pushes a request above the runner/host memory
// ceiling, and falls back to the base limit when the multiplier or ceiling
// cannot be established.
func (e *executor) jobMemoryLimit() string {
	limit := valueOr(e.cfg.JobMemory, "1g")
	if v := e.claim.Job.Env["KERN_JOB_MEMORY"]; e.privileged() && v != "" {
		limit = v
	} else if e.claim.Job.ResourceClass == "light" {
		const lightMax = 1536 << 20 // 1536 MiB cap for light fast-lane jobs
		if cur := parseHumanBytes(limit); cur <= 0 || cur > lightMax {
			limit = "1536m"
		}
	}
	factor := e.memBoostFactor()
	if factor <= 1 {
		return limit
	}
	base := parseHumanBytes(limit)
	if base <= 0 {
		return limit
	}
	boosted := boostedMemoryBytes(base, factor, e.hostMemoryCeilingBytes())
	if boosted <= base {
		return limit
	}
	return fmt.Sprintf("%d", boosted)
}

const maxMemBoostFactor = 2.0

func clampMemBoostFactor(f float64) float64 {
	if !(f > 1) { // false for NaN and sub-1 values
		return 1
	}
	if f > maxMemBoostFactor {
		return maxMemBoostFactor
	}
	return f
}

// boostedMemoryBytes applies the multiplier and clamps to the host ceiling.
// An unknown ceiling (<= 0) refuses the boost entirely so the factor can
// never bypass an unmeasured host memory cap.
func boostedMemoryBytes(base int64, factor float64, ceiling int64) int64 {
	f := clampMemBoostFactor(factor)
	if base <= 0 || f <= 1 || ceiling <= 0 {
		return base
	}
	boosted := int64(float64(base) * f)
	if boosted > ceiling {
		boosted = ceiling
	}
	if boosted < base {
		boosted = base
	}
	return boosted
}

// hostMemoryCeilingBytes is the maximum job-container memory this runner may
// grant: the operator-declared runner budget (KERN_RUNNER_MEM_LIMIT_BYTES)
// when set, otherwise the host's total RAM probe.
func (e *executor) hostMemoryCeilingBytes() int64 {
	if e.cfg.MemLimitBytes > 0 {
		return e.cfg.MemLimitBytes
	}
	total, _, ok := memInfo()
	if ok && total > 0 {
		return total
	}
	return 0
}

func (e *executor) memBoostFactor() float64 {
	if e.host || e.claim == nil || !memBoostTrustAllowed(e.claim.Run.TrustLevel) {
		return 1
	}
	return clampMemBoostFactor(e.claim.Job.MemBoostFactor)
}

// memBoostTrustAllowed mirrors the secrets trust boundary: fork and
// pull_request runs are untrusted and never receive the OOM memory bump.
func memBoostTrustAllowed(level string) bool {
	return level != "fork" && level != "pull_request"
}

// authoritativeOOM probes authoritative Docker/cgroup state after a non-zero
// step exit in Docker mode. The cgroup oom_kill counter catches process-level
// kills inside the still-running job container, where .State.OOMKilled stays
// false because the container's init is alive.
func (e *executor) authoritativeOOM(ctx context.Context) bool {
	if e.host || e.container == "" {
		return false
	}
	fn := e.oomInspectFn
	if fn == nil {
		fn = inspectContainerOOM
	}
	return fn(ctx, e.container)
}

func inspectContainerOOM(ctx context.Context, container string) bool {
	cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	out, err := exec.CommandContext(cctx, "docker", "inspect",
		"--format", "{{.State.OOMKilled}}", container).Output()
	if err == nil && strings.EqualFold(strings.TrimSpace(string(out)), "true") {
		return true
	}
	events, err := exec.CommandContext(cctx, "docker", "exec", "--user", "0:0", container,
		"sh", "-c", "cat /sys/fs/cgroup/memory.events 2>/dev/null || cat /sys/fs/cgroup/memory/memory.oom_control 2>/dev/null").Output()
	if err != nil {
		return false
	}
	return parseOOMKillCount(string(events)) > 0
}

// parseOOMKillCount reads cgroup v2 memory.events / v1 memory.oom_control
// and returns the oom_kill counter, 0 when absent or unreadable.
func parseOOMKillCount(out string) int64 {
	var n int64
	for _, line := range strings.Split(out, "\n") {
		fields := strings.Fields(line)
		if len(fields) != 2 || fields[0] != "oom_kill" {
			continue
		}
		var v int64
		if _, err := fmt.Sscanf(fields[1], "%d", &v); err == nil && v > n {
			n = v
		}
	}
	return n
}

// jobCPUShares returns Linux cgroup v2 relative CPU weight by resource class.
// Light fast-lane jobs run immediately when cores are free without starving
// heavy builds under contention.
func (e *executor) jobCPUShares() int {
	switch e.claim.Job.ResourceClass {
	case "heavy":
		return 2048
	case "light":
		return 256
	default:
		return 1024
	}
}

func (e *executor) jobCPUsLimit() string {
	if v := e.claim.Job.Env["KERN_JOB_CPUS"]; e.privileged() && v != "" {
		return v
	}
	base := valueOr(e.cfg.JobCPUs, "1")
	if e.claim.Job.ResourceClass == "light" {
		if n, err := strconv.ParseFloat(base, 64); err == nil && n > 2 {
			return "2"
		}
		return base
	}
	if maxCPUs := strings.TrimSpace(e.cfg.JobCPUsMax); maxCPUs != "" && e.privileged() {
		solo := e.soloRunnerActive == nil || e.soloRunnerActive()
		cool := e.overloadActive == nil || !e.overloadActive()
		if solo && cool {
			return maxCPUs
		}
	}
	return base
}

// jobDiskBudget is the job's work-root ceiling: a KERN_JOB_DISK value in
// the workflow env (trusted runs) wins over the runner-wide default.
// With neither set the budget falls back to half the free space on the
// work-root filesystem (#333) — a runaway job dies on disk_quota instead
// of pushing the host to mid-write ENOSPC. Unmeasurable free space (or a
// zero result) means unbounded, the old behaviour.
func (e *executor) jobDiskBudget() int64 {
	if v := e.claim.Job.Env["KERN_JOB_DISK"]; e.privileged() && v != "" {
		if n := parseHumanBytes(v); n > 0 {
			return n
		}
	}
	if e.cfg.JobDiskBytes > 0 {
		return e.cfg.JobDiskBytes
	}
	free, _ := diskSpace(e.workRoot())
	return free / 2
}

func (e *executor) privileged() bool {
	return e.claim.Run.TrustLevel == "trusted" || e.claim.Run.TrustLevel == "protected"
}

// trustLevel is the run's effective trust tier ("" treated as unspecified).
func (e *executor) trustLevel() string {
	if e.claim == nil {
		return ""
	}
	if level := strings.TrimSpace(e.claim.Run.TrustLevel); level != "" {
		return level
	}
	return "pull_request"
}

// jobUser is the login name standard tooling sees as $USER/$LOGNAME in the
// job container. It mirrors the step uid: root for privileged tiers, runner
// for the uid-1000 sandbox.
func (e *executor) jobUser() string {
	if e.privileged() {
		return "root"
	}
	return "runner"
}

// hostLoginVars returns the runner process's USER/LOGNAME, falling back to
// user.Current for bare systemd units that do not populate login env.
func hostLoginVars() (string, string) {
	var userName, logName string
	for _, kv := range os.Environ() {
		if k, v, ok := strings.Cut(kv, "="); ok {
			switch k {
			case "USER":
				userName = strings.TrimSpace(v)
			case "LOGNAME":
				logName = strings.TrimSpace(v)
			}
		}
	}
	if userName == "" || logName == "" {
		if cur, err := user.Current(); err == nil && cur != nil {
			if userName == "" {
				userName = cur.Username
			}
			if logName == "" {
				logName = cur.Username
			}
		}
	}
	return userName, logName
}

// jobPath composes the container PATH: sandbox shim dir (sandboxed only),
// provisioned node bin dir, then the image's own PATH.
func (e *executor) jobPath() string {
	base := e.nodeBinDir("node20") + ":" + defaultStr(e.imagePath,
		"/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin")
	if e.host {
		return base
	}
	if !e.privileged() {
		return containerSandboxBin + ":" + base
	}
	return base
}

// jobShell resolves the shell path exposed as $SHELL once metadata/prepare
// has selected it; empty before preparation so tests and host setup keep the
// inherited value.
func (e *executor) jobShell() string {
	if e.shell != "" {
		return e.shell
	}
	if e.host {
		return ""
	}
	e.mu.Lock()
	meta := e.cachedImageMeta
	e.mu.Unlock()
	if meta != nil && meta.HasBash {
		return "/bin/bash"
	}
	return "/bin/sh"
}

// jobCapabilities enumerates the actual runtime security profile for the
// KERN_JOB_CAPABILITIES env contract and the first-step audit line.
func (e *executor) jobCapabilities() []string {
	caps := []string{}
	if e.privileged() {
		caps = append(caps, "privileged")
	} else {
		caps = append(caps, "sandboxed")
	}
	if e.host {
		// Host steps run as the runner's own user; do not claim container
		// root/sudo/docker-socket capabilities here.
		caps = append(caps, "host-executor", "host-user")
		if e.hasSystemd() {
			caps = append(caps, "systemd")
		}
	} else {
		caps = append(caps, "container")
		if e.privileged() {
			caps = append(caps, "root", "sudo", "docker-socket", "writable-rootfs")
		} else {
			caps = append(caps, "uid-1000", "no-new-privileges", "read-only-rootfs")
		}
	}
	if e.host || e.privilegedHostNetJob() {
		caps = append(caps, "host-network")
	}
	if e.egressRestricted() {
		caps = append(caps, "egress-restricted")
	}
	return caps
}

// isReservedCapabilityKey reports whether a workflow/job env key belongs to
// the runner-owned capability contract and must not be overridden by the
// per-step env file (docker exec --env-file would otherwise mask the actual
// profile whenever a workflow sets KERN_JOB_PRIVILEGED as its request).
func isReservedCapabilityKey(k string) bool {
	switch k {
	case "KERN_TRUST_LEVEL", "KERN_JOB_PRIVILEGED", "KERN_JOB_SYSTEMD", "KERN_JOB_CAPABILITIES", "RUNNER_ENVIRONMENT":
		return true
	}
	return false
}

// hasSystemd reports whether this executor can expose host systemd user
// scopes and the system bus. Only a host executor directly on a systemd Linux
// host qualifies; a Docker job container is never systemd-capable.
func (e *executor) hasSystemd() bool {
	return e.host && hostSystemdProbe()
}

// jobRequiresSystemd scans shell steps for unambiguous systemd user-scope
// commands so a non-systemd runner can fail with an actionable preflight
// instead of installing packages for a minute and then failing at runtime.
func jobRequiresSystemd(steps []StepSpec) bool {
	for _, st := range steps {
		if st.Uses != "" || st.Run == "" {
			continue
		}
		for _, raw := range strings.Split(st.Run, "\n") {
			line := strings.TrimSpace(raw)
			if line == "" || strings.HasPrefix(line, "#") {
				continue
			}
			low := strings.ToLower(line)
			if strings.Contains(low, "systemd-run") ||
				strings.Contains(low, "loginctl enable-linger") ||
				strings.Contains(low, "systemctl start user@") ||
				strings.Contains(low, `systemctl start "user@`) ||
				strings.Contains(low, "systemctl --user") {
				return true
			}
		}
	}
	return false
}

// systemdPreflight refuses systemd-requiring workflows on executors that
// cannot provide host systemd, with the workable profile in the suggestion.
func (e *executor) systemdPreflight() *diagnosis {
	if e.hasSystemd() || !jobRequiresSystemd(e.claim.Steps) {
		return nil
	}
	d := &diagnosis{
		Kind:    "systemd_unavailable",
		Summary: "Step requires host systemd (systemd-run/systemctl user scope/loginctl) but this executor is not systemd-capable",
		Suggestion: "run this job on a systemd-capable privileged host runner: request runs-on: [self-hosted, kern-systemd] " +
			"and configure a Linux host-executor runner with KERN_RUNNER_EXECUTOR=host, KERN_RUNNER_LABELS_ONLY=1, " +
			"KERN_RUNNER_LABELS=kern-systemd, passwordless sudo, linger and a user D-Bus session; Docker job containers never have systemd PID 1",
		AgentPrompt: "A KERN CI job requires host systemd user scopes but ran on an executor without systemd. " +
			"Do not weaken isolation or rerun in a Docker job container. Route the job to a systemd-capable privileged host " +
			"runner (runs-on: [self-hosted, kern-systemd]) or replace the systemd-dependent probe with a container-safe check.",
	}
	return d
}

// requestsPrivilegedRuntime reports whether the workflow explicitly asked
// for the privileged execution profile via the documented kern-privileged
// runs-on label or KERN_JOB_PRIVILEGED env var.
func requestsPrivilegedRuntime(claim *Claim) bool {
	if claim == nil {
		return false
	}
	for _, label := range claim.Job.RunsOn {
		if strings.EqualFold(strings.TrimSpace(label), privilegedCapabilityLabel) {
			return true
		}
	}
	switch strings.ToLower(strings.TrimSpace(claim.Job.Env["KERN_JOB_PRIVILEGED"])) {
	case "1", "true", "yes", "on":
		return true
	}
	return false
}

// privilegePreflight returns a structured failure when a job explicitly
// requests privileged runtime capabilities but its trust tier is sandboxed.
// Trusted/protected runs are already privileged; fork and pull_request runs
// can never self-promote (only the project's pr_trust setting promotes
// same-repo PRs at run creation).
func (e *executor) privilegePreflight() *diagnosis {
	if !requestsPrivilegedRuntime(e.claim) || e.privileged() {
		return nil
	}
	level := e.trustLevel()
	suggestion := "run the job on a trusted/protected tier: enable project setting pr_trust=trusted for same-repo pull_request runs, or trigger on push, workflow_dispatch or pull_request_target"
	switch level {
	case "fork":
		suggestion = "fork PR runs can never be promoted; run this job on a trusted ref (push, workflow_dispatch, pull_request_target) or after merge"
	case "deployment":
		suggestion = "deployment runs stay sandboxed; move the privileged steps to a trusted/protected job triggered on push or workflow_dispatch"
	}
	d := &diagnosis{
		Kind: "privilege_required",
		Summary: fmt.Sprintf("Job requested privileged runtime capabilities (runs-on kern-privileged or KERN_JOB_PRIVILEGED) "+
			"but trust_level=%q runs sandboxed (uid 1000, cap-drop ALL, no-new-privileges, read-only rootfs)", level),
		Suggestion: suggestion,
		AgentPrompt: fmt.Sprintf("A KERN CI job explicitly requested privileged runtime capabilities but ran under "+
			"trust_level=%q, which is sandboxed. %s. Do not weaken runner isolation; change the trigger/trust tier "+
			"or remove the privileged steps.", level, suggestion),
	}
	return d
}

// failPreflight records a preflight refusal as a failed first step (with its
// log and structured diagnosis) and marks remaining steps skipped, so the
// dashboard, `kern runs logs`, and GitHub check metadata all carry the
// actionable error instead of an empty job.
func (e *executor) failPreflight(ctx context.Context, d *diagnosis) {
	if e.log != nil {
		e.log.Warn("job preflight failed", zap.String("kind", d.Kind), zap.String("reason", d.Summary))
	}
	if len(e.claim.Steps) == 0 {
		return
	}
	first := e.claim.Steps[0]
	_ = e.c.startStep(ctx, e.jobID, first.Number)
	e.logStep(first, "KERN: "+d.Summary)
	if d.Suggestion != "" {
		e.logStep(first, "KERN: remediation: "+d.Suggestion)
	}
	_ = e.c.finishStep(context.Background(), e.jobID, first.Number, "failure", 1, d, nil)
	for _, st := range e.claim.Steps[1:] {
		_ = e.c.finishStep(context.Background(), e.jobID, st.Number, "skipped", 0, nil, nil)
	}
}

// writeSandboxShims creates the read-only shim directory mounted into
// sandboxed job containers. Only the actionable sudo shim is installed; the
// underlying no-new-privileges/cap-drop/read-only hardening is unchanged.
func (e *executor) writeSandboxShims(workRoot string) error {
	dir := filepath.Join(workRoot, "sandbox-bin")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("create sandbox shim dir: %w", err)
	}
	shim := filepath.Join(dir, "sudo")
	if err := os.WriteFile(shim, []byte(sandboxSudoShim), 0o755); err != nil {
		return fmt.Errorf("write sandbox sudo shim: %w", err)
	}
	if err := os.Chmod(shim, 0o755); err != nil {
		return fmt.Errorf("chmod sandbox sudo shim: %w", err)
	}
	return nil
}

// execUID is the uid steps run as inside the job container.
func (e *executor) execUID() int {
	if e.privileged() {
		return 0
	}
	return jobUID
}

// checkout materialises the repository inside the workspace directory. An
// uploaded bundle (kern exec) replaces the git clone entirely.
func (e *executor) checkout(ctx context.Context) error {
	ws := filepath.Join(e.workRoot(), "workspace")
	// A re-claimed job reuses the job-id work root; a dead attempt's residue
	// makes git clone refuse the non-empty dir. Workspace is ephemeral — wipe.
	if err := resetWorkspaceDir(ws); err != nil {
		return err
	}
	run := e.claim.Run
	if run.BundleRef != "" {
		bundle := filepath.Join(e.workRoot(), "source.tar.gz")
		if err := e.c.downloadSource(ctx, e.jobID, bundle); err != nil {
			return fmt.Errorf("download source bundle: %w", err)
		}
		return untarGz(bundle, ws)
	}
	if err := e.materializeWorkspace(ctx, run, ws); err != nil {
		return err
	}
	if run.RepoURL == "" && run.LocalPath == "" {
		return nil
	}
	if err := verifyGitWorkspace(ctx, ws); err != nil {
		e.log.Warn("workspace checkout verification failed; retrying from clean workspace",
			zap.String("workspace", ws), zap.String("repo", run.RepoURL), zap.Error(err))
		if rerr := resetWorkspaceDir(ws); rerr != nil {
			return fmt.Errorf("workspace setup failed: %w (after: %v)", rerr, err)
		}
		if merr := e.materializeWorkspace(ctx, run, ws); merr != nil {
			return fmt.Errorf("workspace setup failed after retry: %w (first attempt: %v)", merr, err)
		}
		if verr := verifyGitWorkspace(ctx, ws); verr != nil {
			return fmt.Errorf("workspace setup failed: %w — checkout completed but the job workspace has no usable git worktree (workspace %s, cache %s); check runner logs/mirror integrity and retry the job", verr, ws, e.cachePath())
		}
	}
	e.persistGitPushAuth(ctx, ws)
	return nil
}

// resetWorkspaceDir clears a workspace in place rather than unlinking the
// directory: a borrowed warm container already bind-mounts this directory
// inode, so removing and recreating it would leave the container viewing an
// empty detached mount.
func resetWorkspaceDir(ws string) error {
	if err := os.MkdirAll(ws, 0o777); err != nil {
		return fmt.Errorf("recreate workspace: %w", err)
	}
	entries, err := os.ReadDir(ws)
	if err != nil {
		return fmt.Errorf("clear stale workspace: %w", err)
	}
	for _, e := range entries {
		if err := os.RemoveAll(filepath.Join(ws, e.Name())); err != nil {
			return fmt.Errorf("clear stale workspace: %w", err)
		}
	}
	if err := os.Chmod(ws, 0o777); err != nil {
		return fmt.Errorf("chmod workspace: %w", err)
	}
	return nil
}

// materializeWorkspace runs the checkout itself (mirror first when available,
// direct clone fallback). Verification and push-auth persistence live in
// checkout so a failed attempt is retried from a clean workspace.
func (e *executor) materializeWorkspace(ctx context.Context, run ClaimRun, ws string) error {
	if run.LocalPath != "" {
		// Local runs copy the host tree; the source repo stays untouched.
		if out, err := exec.CommandContext(ctx, "git", "clone", "--quiet", "--", run.LocalPath, ws).CombinedOutput(); err != nil {
			return fmt.Errorf("clone %s: %w (%s)", run.LocalPath, err, tailStr(string(out), 400))
		}
		return nil
	}
	if run.RepoURL == "" {
		return fmt.Errorf("run has neither repo_url nor local_path; there is nothing to check out")
	}
	// Mirror checkouts only work when the job container mounts the shared
	// runner cache: untrusted docker jobs get a per-job cache dir, so a
	// shared _repos mirror would be invisible inside the container.
	if (e.host || e.privileged()) && os.Getenv("KERN_GIT_MIRRORS") != "0" {
		if err := e.checkoutViaMirror(ctx, run, ws); err == nil {
			return nil
		} else {
			e.log.Warn("mirror checkout failed; falling back to direct clone",
				zap.String("repo", run.RepoURL), zap.Error(err))
			if rerr := resetWorkspaceDir(ws); rerr != nil {
				return rerr
			}
		}
	}
	args := cloneArgs(run, ws)
	if out, err := exec.CommandContext(ctx, "git", args...).CombinedOutput(); err != nil {
		return fmt.Errorf("clone %s: %w (%s)", run.RepoURL, err, tailStr(string(out), 400))
	}
	git := func(gargs ...string) error {
		x := exec.CommandContext(ctx, "git", append([]string{"-C", ws}, gargs...)...)
		out, err := x.CombinedOutput()
		if err != nil {
			return fmt.Errorf("%s: %w (%s)", strings.Join(gargs, " "), err, tailStr(string(out), 400))
		}
		return nil
	}
	if run.SHA != "" {
		if err := git("checkout", "--force", run.SHA); err != nil {
			return err
		}
	} else if branch := strings.TrimPrefix(run.Ref, "refs/heads/"); branch != "" && branch != run.Ref {
		// A refless clone lands on HEAD; align it with the run branch best effort.
		_ = exec.CommandContext(ctx, "git", "-C", ws, "checkout", "--force", branch).Run()
	}
	return nil
}

// verifyGitWorkspace proves a job workspace really is a usable git worktree
// before steps run. A checkout step must never report success against an
// empty or mis-mounted directory.
func verifyGitWorkspace(ctx context.Context, ws string) error {
	if _, err := os.Stat(filepath.Join(ws, ".git")); err != nil {
		return fmt.Errorf(".git missing in workspace %s: %w", ws, err)
	}
	// Sandboxed jobs chown the workspace to jobUID after checkout, while this
	// check runs from the runner process (uid 0 for containerized runners):
	// git's dubious-ownership guard would reject that otherwise. The step
	// environment already passes safe.directory=* via GIT_CONFIG_*.
	out, err := exec.CommandContext(ctx, "git", "-c", "safe.directory=*", "-C", ws, "rev-parse", "--is-inside-work-tree").CombinedOutput()
	if err != nil {
		return fmt.Errorf("git worktree invalid at %s: %w (%s)", ws, err, tailStr(string(out), 200))
	}
	if strings.TrimSpace(string(out)) != "true" {
		return fmt.Errorf("workspace %s is not a git worktree (rev-parse returned %q)", ws, strings.TrimSpace(string(out)))
	}
	return nil
}

// mirrorLocks serializes fetch/checkout per repository mirror so concurrent
// jobs on different repos do not block each other.
var mirrorLocks sync.Map

func mirrorLock(mirror string) *sync.Mutex {
	v, _ := mirrorLocks.LoadOrStore(mirror, &sync.Mutex{})
	return v.(*sync.Mutex)
}

func mirrorConfigNeeds(mirror string) (hasExtraHeader, hasRepoVer, hasWorktreeCfg bool) {
	data, err := os.ReadFile(filepath.Join(mirror, "config"))
	if err != nil {
		return true, false, false
	}
	lower := strings.ToLower(string(data))
	hasExtraHeader = strings.Contains(lower, "extraheader")
	hasRepoVer = strings.Contains(lower, "repositoryformatversion = 1")
	hasWorktreeCfg = strings.Contains(lower, "worktreeconfig = true")
	return hasExtraHeader, hasRepoVer, hasWorktreeCfg
}

// checkoutViaMirror keeps a bare mirror per repo under _cache/_repos,
// fetches just the target ref/SHA into it, and materializes the workspace
// as a detached worktree — objects hardlink into the mirror, so no
// full-history network clone and no object copy at all (#372).
func (e *executor) checkoutViaMirror(ctx context.Context, run ClaimRun, ws string) error {
	target := run.Ref
	if run.SHA != "" {
		target = run.SHA
	}
	if target == "" {
		return fmt.Errorf("no ref or sha to mirror")
	}
	sum := sha256.Sum256([]byte(run.RepoURL))
	mirror := filepath.Join(e.cachePath(), "_repos", hex.EncodeToString(sum[:8])+".git")

	mu := mirrorLock(mirror)
	mu.Lock()
	defer mu.Unlock()
	if fi, err := os.Stat(mirror); err != nil || !fi.IsDir() {
		if err := os.MkdirAll(filepath.Dir(mirror), 0o755); err != nil {
			return err
		}
		if out, err := exec.CommandContext(ctx, "git", "init", "--bare", "--quiet", mirror).CombinedOutput(); err != nil {
			return fmt.Errorf("init mirror: %w (%s)", err, tailStr(string(out), 300))
		}
		if out, err := exec.CommandContext(ctx, "git", "-C", mirror, "remote", "add", "origin", run.RepoURL).CombinedOutput(); err != nil {
			return fmt.Errorf("mirror remote: %w (%s)", err, tailStr(string(out), 300))
		}
	}
	hasExtraHeader, hasRepoVer, hasWorktreeCfg := mirrorConfigNeeds(mirror)
	// Older runners persisted a per-run CloneToken into the mirror config.
	// Those tokens expire and then even public fetches fail, so reusable
	// mirrors never keep auth headers: the current token rides -c below.
	if hasExtraHeader {
		clearMirrorAuth(ctx, mirror)
	}
	// Enable per-worktree config so persistGitPushAuth isolates per-run tokens
	// from the shared bare mirror.
	if !hasRepoVer {
		_ = exec.CommandContext(ctx, "git", "-C", mirror, "config", "core.repositoryFormatVersion", "1").Run()
	}
	if !hasWorktreeCfg {
		_ = exec.CommandContext(ctx, "git", "-C", mirror, "config", "extensions.worktreeConfig", "true").Run()
	}

	finishWorktree := func(ref string) error {
		_ = exec.CommandContext(ctx, "git", "-C", mirror, "worktree", "prune").Run()
		if out, err := exec.CommandContext(ctx, "git", mirrorWorktreeRefArgs(mirror, run.CloneToken, ws, ref)...).CombinedOutput(); err != nil {
			return fmt.Errorf("mirror worktree: %w (%s)", err, tailStr(string(out), 400))
		}
		// A bare mirror's shared config says core.bare=true. Without a
		// worktree-local override, in-job git commands treat the checkout as
		// bare and Go builds fail while collecting VCS stamping metadata.
		if out, err := exec.CommandContext(ctx, "git", "-C", ws, "config", "--worktree", "core.bare", "false").CombinedOutput(); err != nil {
			return fmt.Errorf("mirror worktree config: %w (%s)", err, tailStr(string(out), 300))
		}
		// The worktree's origin is the local mirror path - restore the real
		// remote so step git ops and push auth behave like a normal clone.
		_ = exec.CommandContext(ctx, "git", "-C", ws, "remote", "set-url", "origin", run.RepoURL).Run()
		e.fixWorktreeGitdir(ws, mirror)
		return nil
	}

	// Same-SHA fast path: when the exact commit is already in the mirror (and
	// this is not a tag/release checkout that needs fresh tag metadata), skip
	// the network fetch completely and fall back to fetching only if worktree
	// creation fails. A shallow mirror still fetches once to heal history so
	// in-workflow commands such as `git merge-base origin/master HEAD` work.
	isTag := strings.HasPrefix(run.Ref, "refs/tags/") || (e.claim != nil && e.claim.Run.Event == "release")
	shallow := mirrorIsShallow(ctx, mirror)
	if run.SHA != "" && !isTag && !shallow {
		if exec.CommandContext(ctx, "git", "-C", mirror, "cat-file", "-e", run.SHA+"^{commit}").Run() == nil {
			if err := finishWorktree(run.SHA); err == nil {
				return nil
			}
			_ = resetWorkspaceDir(ws)
		}
	}

	// Fetch the target commit without hundreds of tags on routine pushes and
	// PRs; release/tag jobs and explicit fetch-depth:0/fetch-tags:true steps
	// retain full tag visibility. Never shallow the shared mirror: a --depth=1
	// fetch poisons history for later full-history PR checks (merge-base fails),
	// so a pre-existing shallow mirror is unshallowed on the next fetch.
	needTags := jobNeedsTags(e.claim, run)
	fetch := append([]string{"-C", mirror}, gitAuthArgs(run.CloneToken)...)
	fetch = append(fetch, mirrorFetchArgs(target, needTags, shallow)...)
	if out, err := exec.CommandContext(ctx, "git", fetch...).CombinedOutput(); err != nil {
		// Retry without partial-clone support: hosts that reject --filter still
		// accept a full fetch (keeping --unshallow when healing a shallow mirror).
		full := make([]string, 0, len(fetch))
		for _, a := range fetch {
			if a != "--filter=blob:none" {
				full = append(full, a)
			}
		}
		if out2, err2 := exec.CommandContext(ctx, "git", full...).CombinedOutput(); err2 != nil {
			return fmt.Errorf("mirror fetch %s: %w (%s)", target, err2, tailStr(string(out)+string(out2), 400))
		}
	}
	// FETCH_HEAD is not a ref - pin it so the worktree can name it.
	if out, err := exec.CommandContext(ctx, "git", "-C", mirror, "update-ref", "refs/mirror/head", "FETCH_HEAD").CombinedOutput(); err != nil {
		return fmt.Errorf("mirror pin: %w (%s)", err, tailStr(string(out), 300))
	}
	return finishWorktree("refs/mirror/head")
}

// mirrorIsShallow reports whether the shared bare mirror lacks full history.
// Shallow mirrors break in-workflow `git merge-base origin/<default> HEAD`
// checks because the merge base lies beyond the truncted boundary.
func mirrorIsShallow(ctx context.Context, mirror string) bool {
	out, err := exec.CommandContext(ctx, "git", "-C", mirror, "rev-parse", "--is-shallow-repository").Output()
	return err == nil && strings.TrimSpace(string(out)) == "true"
}

// mirrorFetchArgs builds the fetch arguments for one mirror job. The shared
// mirror is never fetched with --depth=1 (that makes it shallow); a mirror
// that is already shallow gets --unshallow so subsequent full-history checks
// work.
func mirrorFetchArgs(target string, needTags, shallow bool) []string {
	args := []string{"fetch", "--filter=blob:none", "--prune"}
	if needTags {
		args = append(args, "--tags", "--force")
	} else {
		args = append(args, "--no-tags")
	}
	if shallow {
		args = append(args, "--unshallow")
	}
	return append(args, "origin", target)
}

// clearMirrorAuth removes every persisted http.*extraheader from a reusable
// mirror. Missing keys and a config without matches are normal; git exits 1
// for both, so failures are deliberately ignored.
func clearMirrorAuth(ctx context.Context, mirror string) {
	keys := map[string]bool{"http.extraheader": true}
	if out, err := exec.CommandContext(ctx, "git", "-C", mirror, "config", "--get-regexp", `^http\..*extraheader$`).Output(); err == nil {
		for _, line := range strings.Split(string(out), "\n") {
			key, _, _ := strings.Cut(line, " ")
			if key != "" {
				keys[key] = true
			}
		}
	}
	for key := range keys {
		_ = exec.CommandContext(ctx, "git", "-C", mirror, "config", "--unset-all", key).Run()
	}
}

// fixWorktreeGitdir rewrites the worktree's .git pointer to the path the
// job container actually mounts. git records the mirror's realpath — when
// /kern/cache is a symlink into the work cache (containerized agent), that
// realpath is a host path the job container cannot see, and every in-job
// git command fails with "not a git repository". The mirror's worktree
// admin dir resolves relative to the mirror, so only the prefix needs to
// become the container path; agent-side git still resolves it through the
// same link.
func (e *executor) fixWorktreeGitdir(ws, mirror string) {
	admin := rewriteWorktreeGitdir(filepath.Join(ws, ".git"), mirror, e.cachePath(), e.log)
	if e.host || admin == "" {
		return
	}
	// Git worktrees validate both directions; the admin gitdir still points
	// at the host workspace, invisible inside the job container.
	_ = os.WriteFile(filepath.Join(admin, "gitdir"), []byte(e.wsContainer()+"/.git\n"), 0o644)
}

func rewriteWorktreeGitdir(gitdirFile, mirror, containerCache string, log *zap.Logger) string {
	raw, err := os.ReadFile(gitdirFile)
	if err != nil {
		return ""
	}
	line := strings.TrimSpace(string(raw))
	if !strings.HasPrefix(line, "gitdir: ") {
		return ""
	}
	recorded := strings.TrimSpace(strings.TrimPrefix(line, "gitdir: "))
	resolved, err := filepath.EvalSymlinks(mirror)
	if err != nil {
		return ""
	}
	rel, err := filepath.Rel(resolved, recorded)
	if err != nil || strings.HasPrefix(rel, "..") {
		return ""
	}
	fixed := filepath.Join(containerCache, "_repos", filepath.Base(mirror), rel)
	if fixed != recorded {
		if err := os.WriteFile(gitdirFile, []byte("gitdir: "+fixed+"\n"), 0o644); err != nil {
			if log != nil {
				log.Warn("worktree gitdir rewrite failed", zap.String("path", gitdirFile), zap.Error(err))
			}
			return ""
		}
	}
	return fixed
}

func gitAuthArgs(token string) []string {
	if token == "" {
		return nil
	}
	// GitHub's git endpoint wants Basic auth: x-access-token:<token>.
	basic := base64.StdEncoding.EncodeToString([]byte("x-access-token:" + token))
	return []string{"-c", "http.extraHeader=Authorization: Basic " + basic}
}

func mirrorWorktreeArgs(mirror, token, ws string) []string {
	return mirrorWorktreeRefArgs(mirror, token, ws, "refs/mirror/head")
}

func mirrorWorktreeRefArgs(mirror, token, ws, ref string) []string {
	args := append([]string{"-C", mirror}, gitAuthArgs(token)...)
	return append(args, "worktree", "add", "--detach", ws, ref)
}

// persistGitPushAuth mirrors actions/checkout: on trust tiers that receive a
// GITHUB_TOKEN, the per-run token is written to the clone's http.extraheader
// so `git push` authenticates like on GitHub-hosted runners. Linked worktrees
// write into --worktree config so tokens never leak into the shared mirror.
// Fork and pull_request runs never get a GitHubToken, so nothing is persisted
// for them — untrusted work cannot push even if it tries.
func (e *executor) persistGitPushAuth(ctx context.Context, ws string) {
	run := e.claim.Run
	if run.GitHubToken == "" || run.RepoURL == "" {
		return
	}
	u, err := url.Parse(run.RepoURL)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return
	}
	basic := base64.StdEncoding.EncodeToString([]byte("x-access-token:" + run.GitHubToken))
	key := "http." + u.Scheme + "://" + u.Host + "/.extraheader"
	val := "AUTHORIZATION: basic " + basic
	if fi, serr := os.Stat(filepath.Join(ws, ".git")); serr == nil && !fi.IsDir() {
		if err := exec.CommandContext(ctx, "git", "-C", ws, "config", "--worktree", key, val).Run(); err == nil {
			return
		}
	}
	_ = exec.CommandContext(ctx, "git", "-C", ws, "config", key, val).Run()
}

// cloneArgs builds the git command line. A clone token rides an extra header
// so it never lands in .git/config or in clone error output.
func cloneArgs(run ClaimRun, ws string) []string {
	args := gitAuthArgs(run.CloneToken)
	if run.SHA != "" {
		// A SHA checkout needs history, so no --depth.
		return append(args, "clone", "--quiet", "--", run.RepoURL, ws)
	}
	return append(args, "clone", "--quiet", "--depth", "1", "--", run.RepoURL, ws)
}

// leaseRenewGiveUp is how many consecutive renewal failures abort a local
// job. Renewals are 20s apart and the server lease is 90s, so five misses
// means the control plane has already requeued the job. Keeping the
// container after that is how a reaped release keeps writing and pins the
// host load gate shut.
const leaseRenewGiveUp = 5

// Timings are vars so tests can shorten them without waiting on real ticks.
var (
	leaseHeartbeatInterval = 20 * time.Second
	leaseRenewTimeout      = 20 * time.Second // per-request cap, well inside the 90s default lease
	leaseRenewRetryDelay   = time.Second      // one immediate retry on timeout/network errors
	watchCancelInterval    = 5 * time.Second
	cancelCheckTimeout     = 10 * time.Second
)

// leaseRenewAbort decides whether the local job must die. A 404/409 means
// this runner no longer holds the lease (reaped, requeued, or finished) —
// the container is an orphan and has to stop now. Other errors, including
// a control plane that is briefly unreachable, accumulate and abort only
// past leaseRenewGiveUp. A successful renewal clears the streak.
func leaseRenewAbort(err error, cancelled bool, failures int) (abort bool, next int) {
	if err == nil {
		return cancelled, 0
	}
	var api *APIError
	if errors.As(err, &api) && (api.Status == http.StatusNotFound || api.Status == http.StatusConflict) {
		return true, 0
	}
	next = failures + 1
	return next >= leaseRenewGiveUp, next
}

// stopCtx returns a context canceled as soon as this executor's stop channel
// closes, so in-flight watcher HTTP calls do not outlive the job.
func (e *executor) stopCtx() (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(context.Background())
	if e.stop == nil {
		return ctx, cancel
	}
	go func() {
		select {
		case <-e.stop:
			cancel()
		case <-ctx.Done():
		}
	}()
	return ctx, cancel
}

func leaseRenewRetryable(err error) bool {
	if err == nil {
		return false
	}
	var api *APIError
	if errors.As(err, &api) {
		return api.Status >= 500 || api.Status == http.StatusTooManyRequests
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	if errors.Is(err, context.Canceled) {
		return false
	}
	var ne net.Error
	return errors.As(err, &ne)
}

func (e *executor) renewOnce(ctx context.Context) (bool, error) {
	rctx, cancel := context.WithTimeout(ctx, leaseRenewTimeout)
	defer cancel()
	return e.c.renew(rctx, e.jobID)
}

// renewLease performs one renewal, retrying once after a short delay when the
// first attempt fails with a timeout/network/transient server error.
func (e *executor) renewLease(ctx context.Context) (bool, error) {
	cancelled, err := e.renewOnce(ctx)
	if err == nil || !leaseRenewRetryable(err) {
		return cancelled, err
	}
	if leaseRenewRetryDelay > 0 {
		timer := time.NewTimer(leaseRenewRetryDelay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return cancelled, err
		case <-timer.C:
		}
	}
	if ctx.Err() != nil {
		return cancelled, err
	}
	return e.renewOnce(ctx)
}

// leaseHeartbeat renews the job lease while the job runs.
func (e *executor) leaseHeartbeat() {
	ctx, cancel := e.stopCtx()
	defer cancel()
	t := time.NewTicker(leaseHeartbeatInterval)
	defer t.Stop()
	failures := 0
	for {
		select {
		case <-e.stop:
			return
		case <-t.C:
			cancelled, err := e.renewLease(ctx)
			if ctx.Err() != nil {
				return
			}
			// Assign, don't := — a new name here would shadow the streak.
			var abort bool
			abort, failures = leaseRenewAbort(err, cancelled, failures)
			if abort {
				if err != nil {
					e.log.Warn("lease lost; aborting local job", zap.Error(err))
				}
				e.markCancelled()
				return
			}
			if err != nil {
				e.log.Warn("lease renewal failed", zap.Error(err))
			}
		}
	}
}

// watchCancel polls the control plane for a run-level cancel request.
func (e *executor) watchCancel() {
	ctx, cancel := e.stopCtx()
	defer cancel()
	t := time.NewTicker(watchCancelInterval)
	defer t.Stop()
	for {
		select {
		case <-e.stop:
			return
		case <-ctx.Done():
			return
		case <-t.C:
			rctx, rcancel := context.WithTimeout(ctx, cancelCheckTimeout)
			cancelled, previews, err := e.c.cancelCheck(rctx, e.jobID)
			rcancel()
			if ctx.Err() != nil {
				return
			}
			if err == nil {
				e.syncPreviewTunnels(previews)
			}
			if err == nil && cancelled {
				e.markCancelled()
				return
			}
		}
	}
}

func (e *executor) markCancelled() {
	e.cancelled.Store(true)
	e.kill()
}

// kill aborts the step currently in flight by cancelling its exec command.
// Cancelling an already-finished step context is harmless.
func (e *executor) kill() {
	e.mu.Lock()
	fn := e.killFn
	e.mu.Unlock()
	if fn != nil {
		fn()
	}
}

// cleanup stops the container runtime immediately, then moves the job work root
// into _trash/ so finishJob never blocks on removing large trees.
func (e *executor) cleanup() {
	e.stopRuntime()
	e.trashDir(e.workRoot())
	if e.baseWorkRoot != "" && e.baseWorkRoot != e.workRoot() {
		e.trashDir(e.baseWorkRoot)
	}
}

func (e *executor) stopRuntime() {
	e.goStop()
	e.stopPreviewTunnels()
	e.previewWG.Wait()
	e.stopped.Wait()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if !e.host {
		var wg sync.WaitGroup
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = exec.CommandContext(ctx, "docker", "rm", "-f", e.container).Run()
		}()
		wg.Add(1)
		go func() {
			defer wg.Done()
			e.stopServices(ctx)
		}()
		wg.Wait()
		if !e.cfg.Local {
			e.reapOrphanContainers(ctx)
			e.reapComposeResources(ctx)
		}
		var imgWG sync.WaitGroup
		for _, tag := range e.builtActionImages {
			imgWG.Add(1)
			go func(tag string) {
				defer imgWG.Done()
				_ = exec.CommandContext(ctx, "docker", "rmi", "-f", tag).Run()
			}(tag)
		}
		imgWG.Wait()
	} else if len(e.claim.Job.Services) > 0 {
		e.stopServices(ctx)
	}
	if !e.cfg.Local && !e.host && e.privileged() && dirExists("/github") {
		links := filepath.Join("/github", "workspaces")
		_ = os.Remove(filepath.Join(links, sanitizeID(e.claim.Job.ID)))
		if ws := e.wsContainer(); ws != "" {
			if slot := filepath.Base(ws); slot != "" {
				_ = os.Remove(filepath.Join(links, slot))
			}
		}
	}
}

func (e *executor) trashDir(dir string) {
	if dir == "" {
		return
	}
	if e.trashFn == nil || e.cfg.WorkRoot == "" {
		_ = os.RemoveAll(dir)
		return
	}
	trashRoot := filepath.Join(e.cfg.WorkRoot, "_trash")
	if err := os.MkdirAll(trashRoot, 0o755); err != nil {
		_ = os.RemoveAll(dir)
		return
	}
	dst := filepath.Join(trashRoot, fmt.Sprintf("%s-%d", sanitizeID(filepath.Base(dir)), time.Now().UnixNano()))
	if err := os.Rename(dir, dst); err != nil {
		_ = os.RemoveAll(dir)
		return
	}
	e.trashFn(dst)
}

// containerIDs snapshots every container ID the daemon knows about.
func containerIDs(ctx context.Context) map[string]bool {
	// -q alone: --format would be ignored alongside it.
	out, err := exec.CommandContext(ctx, "docker", "ps", "-aq").Output()
	if err != nil {
		return nil
	}
	ids := map[string]bool{}
	for _, id := range strings.Fields(string(out)) {
		ids[id] = true
	}
	return ids
}

// reapOrphanContainers removes containers the job spawned through the mounted
// docker socket (`docker run -d`, `compose up`) once the job ends. GitHub's
// runners are ephemeral so nothing survives a job; on a persistent fleet a
// leaked `docker run --name cal -p 8080` squats the name and port for every
// later run. Only new containers are touched — anything the daemon already
// knew at job start is left alone — and kern-*/buildx_* names are excluded:
// the former are KERN-managed, the latter carry build cache.
// ponytail: orphans leaked before this runner version are not reaped; the
// upgrade path is a `kern doctor` sweep or a name allowlist.
func (e *executor) reapOrphanContainers(ctx context.Context) {
	if e.preJobContainers == nil {
		return
	}
	// No -q: docker ignores --format when --quiet is set and prints bare
	// IDs, which carry no name — orphanedContainers would see no rows.
	out, err := exec.CommandContext(ctx, "docker", "ps", "-a", "--format", "{{.ID}}|{{.Names}}").Output()
	if err != nil {
		return
	}
	for _, id := range orphanedContainers(e.preJobContainers, string(out)) {
		if err := exec.CommandContext(ctx, "docker", "rm", "-f", id).Run(); err == nil {
			e.log.Info("reaped orphan container", zap.String("id", id))
		}
	}
}

// reapComposeResources removes named Docker Compose volumes and networks
// created by this job. Compose defaults its project name to the workspace
// directory basename, which inside a KERN job is the job UUID, so the label
// identifies this job's resources without touching sibling jobs on the same
// runner. Resources still attached to a container are left for Docker to
// remove once that container disappears.
func (e *executor) reapComposeResources(ctx context.Context) {
	if e.claim == nil || e.claim.Job.ID == "" {
		return
	}
	project := e.claim.Job.ID
	for _, resource := range []struct {
		kind  string
		ls    []string
		rm    []string
		noun  string
		label string
	}{
		{"volume", []string{"volume", "ls", "-q", "--filter", "label=com.docker.compose.project=" + project}, []string{"volume", "rm"}, "volume", "com.docker.compose.project"},
		{"network", []string{"network", "ls", "-q", "--filter", "label=com.docker.compose.project=" + project}, []string{"network", "rm"}, "network", "com.docker.compose.project"},
	} {
		out, err := exec.CommandContext(ctx, "docker", resource.ls...).Output()
		if err != nil {
			continue
		}
		for _, name := range strings.Fields(string(out)) {
			if err := exec.CommandContext(ctx, "docker", append(append([]string{}, resource.rm...), name)...).Run(); err == nil && e.log != nil {
				e.log.Info("reaped compose "+resource.noun, zap.String(resource.label, project), zap.String(resource.kind, name))
			}
		}
	}
}

// orphanedContainers picks the IDs of containers that appeared after the
// pre-job snapshot and are not KERN-managed or buildx builders. Input lines
// are `docker ps --format '{{.ID}}|{{.Names}}'` rows; unnamed containers
// (empty name) are reaped like any other spawn.
func orphanedContainers(pre map[string]bool, psOut string) []string {
	var out []string
	for _, line := range strings.Split(strings.TrimSpace(psOut), "\n") {
		id, name, ok := strings.Cut(line, "|")
		if !ok || id == "" {
			continue
		}
		name = strings.TrimPrefix(strings.TrimSpace(name), "/")
		if pre[id] {
			continue
		}
		if strings.HasPrefix(name, "kern-") || strings.HasPrefix(name, "buildx_") {
			continue
		}
		out = append(out, id)
	}
	return out
}

// chownTree gives every workspace entry to the job user. Best-effort: a
// runner without chown rights leaves the files as they are and the step
// surfaces its own EACCES diagnosis. Lchown keeps repository symlinks from
// reaching outside the workspace.
func chownTree(root string, uid int) {
	if uid == os.Geteuid() {
		return
	}
	_ = filepath.Walk(root, func(p string, _ os.FileInfo, err error) error {
		if err != nil {
			return nil
		}
		_ = os.Lchown(p, uid, uid)
		return nil
	})
}

func valueOr(v, def string) string {
	if strings.TrimSpace(v) == "" {
		return def
	}
	return v
}

func defaultStr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// serverURL derives the web origin actions expect in GITHUB_SERVER_URL from
// the run's clone URL; anything unparseable defaults to github.com.
func serverURL(repoURL string) string {
	u := strings.TrimPrefix(repoURL, "https://")
	u = strings.TrimPrefix(u, "http://")
	u = strings.TrimPrefix(u, "git@")
	u = strings.Replace(u, ":", "/", 1)
	host, _, _ := strings.Cut(u, "/")
	if host == "" {
		return "https://github.com"
	}
	return "https://" + host
}

// apiURL mirrors GITHUB_API_URL — api.github.com for github.com, /api/v3 on
// GHES-style hosts.
func apiURL(repoURL string) string {
	host := strings.TrimPrefix(serverURL(repoURL), "https://")
	if host == "github.com" {
		return "https://api.github.com"
	}
	return "https://" + host + "/api/v3"
}

var seedDockerCLIMu sync.Mutex

// seedDockerCLI copies the runner's own docker client and any cli-plugins
// into dir (a host-visible work-root path) so privileged job containers can
// mount them. Serialized with atomic temp+rename so concurrent slots never
// race with ETXTBSY.
func seedDockerCLI(dir string) (string, error) {
	seedDockerCLIMu.Lock()
	defer seedDockerCLIMu.Unlock()
	src, err := exec.LookPath("docker")
	if err != nil {
		return "", fmt.Errorf("docker cli not on runner PATH: %w", err)
	}
	src, _ = filepath.EvalSymlinks(src)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	dst := filepath.Join(dir, "docker")
	if _, err := os.Stat(dst); os.IsNotExist(err) {
		if err := atomicCopyFile(src, dst, 0o755); err != nil {
			return "", err
		}
	}
	pluginDst := filepath.Join(dir, "cli-plugins")
	for _, cand := range []string{"/usr/libexec/docker/cli-plugins", "/usr/lib/docker/cli-plugins"} {
		if !dirExists(cand) {
			continue
		}
		entries, _ := os.ReadDir(cand)
		for _, en := range entries {
			to := filepath.Join(pluginDst, en.Name())
			if _, err := os.Stat(to); err == nil {
				continue
			}
			_ = os.MkdirAll(pluginDst, 0o755)
			_ = atomicCopyFile(filepath.Join(cand, en.Name()), to, 0o755)
		}
		break
	}
	return dir, nil
}

func atomicCopyFile(src, dst string, mode os.FileMode) error {
	data, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(dst), ".tmp-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if err := tmp.Chmod(mode); err != nil {
		tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	if err := os.Rename(tmpName, dst); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	return nil
}

func dirExists(p string) bool {
	st, err := os.Stat(p)
	return err == nil && st.IsDir()
}

var (
	buildxMu      sync.Mutex
	buildxMissing bool // host has no buildx plugin; stop probing
)

// jobBuildxConfigPath is the per-job BUILDX_CONFIG path as the job sees it.
// It lives under the job's HOME so setup-buildx-action and docker buildx
// create/use/rm mutate only this job's builder list, never a sibling's.
func (e *executor) jobBuildxConfigPath() string {
	return e.actionHomePath() + "/.docker/buildx"
}

// jobBuildxConfigHostPath is the runner-side path of jobBuildxConfigPath.
func (e *executor) jobBuildxConfigHostPath() string {
	if e.host {
		return e.jobBuildxConfigPath()
	}
	return filepath.Join(e.workRoot(), "home", ".docker", "buildx")
}

// prepareJobBuildxConfig seeds the job's isolated buildx config with the
// runner-managed shared "kern" builder so jobs keep sharing its BuildKit
// cache while concurrent setup-buildx-action/create/use writes stay private.
func (e *executor) prepareJobBuildxConfig() {
	if !e.privileged() {
		return
	}
	data, err := os.ReadFile(filepath.Join(cacheDir(e.cfg.WorkRoot), "buildx", "instances", "kern"))
	if err != nil {
		return
	}
	cfgDir := e.jobBuildxConfigHostPath()
	instDir := filepath.Join(cfgDir, "instances")
	if err := os.MkdirAll(instDir, 0o700); err != nil {
		e.log.Warn("job buildx config dir failed", zap.String("path", instDir), zap.Error(err))
		return
	}
	if err := os.WriteFile(filepath.Join(instDir, "kern"), data, 0o600); err != nil {
		e.log.Warn("job buildx builder seed failed", zap.String("path", instDir), zap.Error(err))
		return
	}
	// Global makes the builder current regardless of the docker context key.
	if err := os.WriteFile(filepath.Join(cfgDir, "current"), []byte(`{"Name":"kern","Global":true}`), 0o600); err != nil {
		e.log.Warn("job buildx current seed failed", zap.String("path", cfgDir), zap.Error(err))
	}
}

// ensureBuildxBuilder creates the runner's persistent docker-container
// builder once per process — every job then shares it (and its BuildKit
// cache) instead of provisioning isolated buildx_* builders (#372). A
// missing buildx plugin on the host just skips the shared builder;
// jobs fall back to their own builders exactly as before.
//
// It runs per job rather than once per process: the builder's metadata can
// vanish under a long-lived runner (an older cache sweep evicted it), and a
// once-only check then failed every docker build until restart. The common
// path is one stat.
// jobNeedsTags reports whether a job requires full git tag visibility during
// mirror checkout (tag refs, release events, or explicit checkout options).
func jobNeedsTags(claim *Claim, run ClaimRun) bool {
	if strings.HasPrefix(run.Ref, "refs/tags/") || run.Event == "release" {
		return true
	}
	if claim == nil {
		return false
	}
	if strings.HasPrefix(claim.Run.Ref, "refs/tags/") || claim.Run.Event == "release" {
		return true
	}
	for _, st := range claim.Steps {
		if !strings.Contains(strings.ToLower(st.Uses), "actions/checkout") {
			continue
		}
		if withBool(st, "fetch-tags", false) {
			return true
		}
		if depth := strings.TrimSpace(withString(st, "fetch-depth", "")); depth == "0" {
			return true
		}
		if d, ok := st.With["fetch-depth"].(float64); ok && d == 0 {
			return true
		}
		if d, ok := st.With["fetch-depth"].(int); ok && d == 0 {
			return true
		}
	}
	return false
}

// renderBuildkitdTOML emits bounded BuildKit GC configuration so the shared
// docker-container builder cannot balloon uncontrollably across runners.
func renderBuildkitdTOML(keepBytes int64) string {
	if keepBytes <= 0 {
		keepBytes = 8 << 30
	}
	keepMB := keepBytes / (1 << 20)
	if keepMB < 512 {
		keepMB = 512
	}
	reserved := keepBytes / 4
	if reserved > 2<<30 {
		reserved = 2 << 30
	}
	return fmt.Sprintf(`[worker.oci]
  gc = true
  gckeepstorage = %d

  [[worker.oci.gcpolicy]]
    keepBytes = %d
    keepDuration = 172800
    filters = ["type==source.local", "type==exec.cachemount", "type==source.git.checkout"]

  [[worker.oci.gcpolicy]]
    all = true
    keepBytes = %d
    keepDuration = 604800
`, keepMB, reserved, keepBytes)
}

func writeBuildkitdConfig(buildxCfg string, keepBytes int64) (string, error) {
	if err := os.MkdirAll(buildxCfg, 0o777); err != nil {
		return "", err
	}
	body := renderBuildkitdTOML(keepBytes)
	tomlPath := filepath.Join(buildxCfg, "buildkitd.toml")
	if err := os.WriteFile(tomlPath, []byte(body), 0o644); err != nil {
		return "", err
	}
	sum := sha256.Sum256([]byte(body))
	_ = os.WriteFile(tomlPath+".sha256", []byte(hex.EncodeToString(sum[:])+"\n"), 0o644)
	return tomlPath, nil
}

func (e *executor) ensureBuildxBuilder(ctx context.Context) {
	buildxMu.Lock()
	defer buildxMu.Unlock()
	// Builder metadata lives in the shared cache mount; registry auth stays
	// isolated in each job's docker config.
	buildxCfg := filepath.Join(cacheDir(e.cfg.WorkRoot), "buildx")
	if buildxMissing || pathExists(filepath.Join(buildxCfg, "instances", "kern")) {
		return
	}
	func() {
		if err := exec.CommandContext(ctx, "docker", "buildx", "version").Run(); err != nil {
			buildxMissing = true
			return
		}
		tomlPath, err := writeBuildkitdConfig(buildxCfg, e.cfg.BuildxKeepBytes)
		if err != nil {
			e.log.Warn("buildx config dir failed", zap.String("path", buildxCfg), zap.Error(err))
			return
		}
		env := append(os.Environ(), "BUILDX_CONFIG="+buildxCfg)
		run := func(args ...string) error {
			cmd := exec.CommandContext(ctx, "docker", args...)
			cmd.Env = env
			return cmd.Run()
		}
		if err := run("buildx", "inspect", "kern"); err == nil {
			return
		}
		// An earlier agent may have created the builder in its own home —
		// invisible to jobs — leaving an orphaned buildx_buildkit_kern0
		// container that blocks recreating the shared instance.
		_ = exec.CommandContext(ctx, "docker", "rm", "-f", "buildx_buildkit_kern0").Run()
		if err := run("buildx", "create",
			"--name", "kern", "--driver", "docker-container",
			"--config", tomlPath); err != nil {
			e.log.Warn("shared buildx builder creation failed", zap.Error(err))
		}
	}()
}

func pathExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

func itoa(n int) string { return fmt.Sprintf("%d", n) }

func tailStr(s string, n int) string {
	if len(s) <= n {
		return strings.TrimSpace(s)
	}
	return strings.TrimSpace(s[len(s)-n:])
}
