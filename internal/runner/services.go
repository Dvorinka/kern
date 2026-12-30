package runner

// Service containers (jobs.<id>.services). A service without ports runs on a
// dedicated per-job network where its name resolves as a DNS alias — GitHub's
// container-job model (servicename:port). A service that declares ports shares
// the job container's network namespace instead — GitHub's VM model where the
// published port lands on the runner's localhost; the job container also gets
// a /etc/hosts entry so servicename:port keeps working.
// The job container joins the same network in startContainer.

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"go.uber.org/zap"
	"golang.org/x/sync/errgroup"

	"github.com/dvorinka/kern/internal/workflows"
)

// privilegedBridgeJob reports whether a privileged docker job rides its own
// per-job bridge instead of the host network. Every privileged docker job
// defaults here so concurrent jobs can bind the same service port inside
// separate netns without serializing on hostPortLocks (#372). Setting
// KERN_RUNNER_HOST_NET=1 restores legacy --network host; host executors have
// no job container and are handled separately.
func (e *executor) privilegedBridgeJob() bool {
	return e.privileged() && !e.host && !e.cfg.HostNet
}

// privilegedHostNetJob reports whether a privileged docker job uses the
// legacy host network namespace (KERN_RUNNER_HOST_NET=1).
func (e *executor) privilegedHostNetJob() bool {
	return e.privileged() && !e.host && e.cfg.HostNet
}

// usesHostServicePorts reports whether this job's services publish on the
// runner host's loopback rather than inside a per-job netns: host executors
// always do, and privileged docker jobs only in legacy host-net mode. Only
// these paths take hostPortLocks.
func (e *executor) usesHostServicePorts() bool {
	return e.host || e.privilegedHostNetJob()
}

// serviceNet names the per-job bridge network. Fork-trust jobs already sit
// on the egress-restricted internal network, which doubles as their service
// network so services inherit the same egress policy.
func (e *executor) serviceNet() string {
	if e.egressRestricted() {
		return e.egressNet()
	}
	return "kern-svc-" + sanitizeID(e.claim.Job.ID)
}

// networkedServices returns the services that join the dedicated job network
// (those without ports); port-declaring services share the job netns.
func (e *executor) networkedServices() []ClaimService {
	var out []ClaimService
	for _, svc := range e.claim.Job.Services {
		if len(svc.Ports) == 0 {
			out = append(out, svc)
		}
	}
	return out
}

// needsServiceNet reports whether this job requires a per-job bridge:
// service-backed privileged bridge jobs, host-executor service sets
// (inter-service DNS), and unprivileged docker jobs with port-less services.
// Serviceless privileged jobs use Docker's default bridge (isolated netns per
// container, host.docker.internal via host-gateway) without paying per-job
// network create/rm overhead.
func (e *executor) needsServiceNet() bool {
	return (e.privilegedBridgeJob() && len(e.claim.Job.Services) > 0) ||
		(e.host && len(e.claim.Job.Services) > 0) ||
		(!e.privileged() && len(e.networkedServices()) > 0)
}

// ensureServiceNet creates the per-job bridge when the job's network layout
// needs one. It runs before the job container so the container can join the
// net - prepare() calls it for every executor, privileged included (#410).
// Host executors need it for every service set — inter-service DNS is the
// only name resolution available there, even for port-declaring services.
func (e *executor) ensureServiceNet(ctx context.Context) error {
	// The egress network is created --internal by ensureEgress; creating it
	// here as a normal bridge would silently lift the egress restriction.
	if e.egressRestricted() || !e.needsServiceNet() {
		return nil
	}
	out, err := exec.CommandContext(ctx, "docker", "network", "create", e.serviceNet()).CombinedOutput()
	if err != nil && !strings.Contains(string(out), "already exists") {
		return fmt.Errorf("create service network: %s", tailStr(string(out), 300))
	}
	return nil
}

// pullServices pulls all declared service images in bounded parallel. Guarded
// so prepare() can overlap pulls with checkout/job-image pull and startServices
// skips redundant work when called next.
func (e *executor) pullServices(ctx context.Context) error {
	if len(e.claim.Job.Services) == 0 {
		return nil
	}
	e.svcPullMu.Lock()
	if e.servicesPulled {
		e.svcPullMu.Unlock()
		return nil
	}
	e.svcPullMu.Unlock()
	const bootConcurrency = 4
	services := e.claim.Job.Services
	pullErrs := make([]error, len(services))
	var pullGroup errgroup.Group
	pullGroup.SetLimit(bootConcurrency)
	for i, svc := range services {
		i, svc := i, svc
		pullGroup.Go(func() error {
			if err := e.pullService(ctx, svc); err != nil {
				pullErrs[i] = fmt.Errorf("service %s: %w", svc.Name, err)
			}
			return nil
		})
	}
	_ = pullGroup.Wait()
	if err := firstServiceError(pullErrs); err != nil {
		return err
	}
	e.svcPullMu.Lock()
	e.servicesPulled = true
	e.svcPullMu.Unlock()
	return nil
}

// startServices boots every declared service after the job container exists —
// localhost-mode services attach to its network namespace. Health is then
// awaited where the spec carries health options or the image ships a
// HEALTHCHECK.
func (e *executor) startServices(ctx context.Context) error {
	if len(e.claim.Job.Services) == 0 {
		return nil
	}
	// Only host-published services share the host loopback where an orphaned
	// kern-svc container can squat a port; bridge-mode services live inside
	// this job's fresh netns (and still retry on isPortBindErr below).
	if e.usesHostServicePorts() && e.sweepOrphans != nil {
		e.sweepOrphans(ctx)
	}
	if err := e.acquireServicePorts(ctx); err != nil {
		return err
	}
	// streamCtx bounds the docker logs -f followers and the flush pump;
	// stopServiceLogs cancels it once the containers are gone.
	var streamCtx context.Context
	streamCtx, e.svcLogCancel = context.WithCancel(ctx)
	e.svcLogWG.Add(1)
	go func() {
		defer e.svcLogWG.Done()
		e.serviceLogPump(streamCtx)
	}()
	net := e.serviceNet()
	const bootConcurrency = 4
	services := e.claim.Job.Services
	if err := e.pullServices(ctx); err != nil {
		return err
	}

	startErrs := make([]error, len(services))
	var startGroup errgroup.Group
	startGroup.SetLimit(bootConcurrency)
	for i, svc := range services {
		i, svc := i, svc
		startGroup.Go(func() error {
			err := e.startService(ctx, net, svc)
			if err != nil && isPortBindErr(err) && e.sweepOrphans != nil {
				// The port lock only serializes kern jobs on this runner;
				// a foreign process or a sweep-missed orphan can still hold
				// the bind. Clear our partial containers, sweep once more
				// and retry the service before failing the job.
				e.svcSweepMu.Lock()
				e.sweepOrphans(ctx)
				e.svcSweepMu.Unlock()
				e.removeServiceContainers(ctx, svc)
				if err2 := e.startService(ctx, net, svc); err2 != nil {
					startErrs[i] = fmt.Errorf("service %s: %w", svc.Name, err2)
					return nil
				}
			} else if err != nil {
				startErrs[i] = fmt.Errorf("service %s: %w", svc.Name, err)
				return nil
			}
			e.streamServiceLogs(streamCtx, svc)
			return nil
		})
	}
	_ = startGroup.Wait()
	if err := firstServiceError(startErrs); err != nil {
		return err
	}

	healthErrs := make([]error, len(services))
	var healthGroup errgroup.Group
	healthGroup.SetLimit(bootConcurrency)
	for i, svc := range services {
		i, svc := i, svc
		healthGroup.Go(func() error {
			if err := e.waitServiceHealthyAndRecover(ctx, net, streamCtx, svc); err != nil {
				healthErrs[i] = fmt.Errorf("service %s: %w", svc.Name, err)
			}
			return nil
		})
	}
	_ = healthGroup.Wait()
	if err := firstServiceError(healthErrs); err != nil {
		e.recordServiceFailure(ctx, services, healthErrs)
		return err
	}
	return nil
}

// firstServiceError returns the first failure in service declaration order.
func firstServiceError(errs []error) error {
	for _, err := range errs {
		if err != nil {
			return err
		}
	}
	return nil
}

func (e *executor) pullService(ctx context.Context, svc ClaimService) error {
	policy := NormalizePullPolicy(e.cfg.PullPolicy)
	exists := false
	if policy != PullPolicyAlways {
		exists = e.imageExists(ctx, svc.Image)
	}
	pullSync, refreshAsync := pullSmartDecision(policy, svc.Image, exists, lastImagePull(svc.Image), time.Now())
	// Credentialed service pulls stay synchronous instead of carrying the
	// registry credential object in a background closure past the job.
	if refreshAsync && svc.Credentials != nil {
		pullSync, refreshAsync = true, false
	}
	if !pullSync {
		recordImageUse(e.cfg.WorkRoot, svc.Image)
		if refreshAsync {
			svcCopy := svc
			e.queueBackgroundPull(func() {
				triggerBackgroundPull(svc.Image, func(bctx context.Context) error {
					return e.pullServiceImage(bctx, svcCopy)
				})
			})
		}
		return nil
	}
	if err := e.pullServiceImage(ctx, svc); err != nil {
		return err
	}
	markImagePulled(svc.Image, time.Now())
	recordImageUse(e.cfg.WorkRoot, svc.Image)
	return nil
}

func (e *executor) pullServiceImage(ctx context.Context, svc ClaimService) error {
	var pullArgs []string
	if svc.Credentials != nil && svc.Credentials.Username != "" {
		cfgDir, cleanup, err := e.registryLogin(ctx, svc.Image, svc.Credentials.Username, svc.Credentials.Password)
		if err != nil {
			return fmt.Errorf("registry login: %w", err)
		}
		defer cleanup()
		pullArgs = append(pullArgs, "--config", cfgDir)
	}
	pullArgs = append(pullArgs, "pull", "-q", svc.Image)
	return e.docker(ctx, pullArgs...)
}

// registryLogin authenticates docker against the registry embedded in image
// for one pull. The credential lives only in a throwaway --config dir whose
// cleanup func is invoked by the caller after docker pull completes — it never
// touches the runner user's docker config.
func (e *executor) registryLogin(ctx context.Context, image, user, pass string) (string, func(), error) {
	dir, err := os.MkdirTemp("", "kern-regcred-")
	if err != nil {
		return "", nil, err
	}
	args := []string{"--config", dir, "login"}
	if reg := registryHost(image); reg != "" {
		args = append(args, reg)
	}
	args = append(args, "-u", user, "--password-stdin")
	cmd := exec.CommandContext(ctx, "docker", args...)
	cmd.Stdin = strings.NewReader(pass)
	if out, err := cmd.CombinedOutput(); err != nil {
		_ = os.RemoveAll(dir)
		return "", nil, fmt.Errorf("docker login: %s", tailStr(string(out), 200))
	}
	return dir, func() { _ = os.RemoveAll(dir) }, nil
}

// registryHost extracts the registry authority from an image reference:
// the first path component when it carries a '.' or ':' or is "localhost";
// empty means Docker Hub, which docker login reaches with no argument.
func registryHost(image string) string {
	image = strings.TrimSpace(image)
	if i := strings.Index(image, "@"); i >= 0 {
		image = image[:i]
	}
	// Strip the tag: a ':' after the last '/', never the registry port.
	if j := strings.LastIndex(image, "/"); j >= 0 {
		if k := strings.Index(image[j:], ":"); k >= 0 {
			image = image[:j+k]
		}
	} else if k := strings.Index(image, ":"); k >= 0 {
		image = image[:k]
	}
	first, _, _ := strings.Cut(image, "/")
	if first == "localhost" || strings.ContainsAny(first, ".:") {
		return first
	}
	return ""
}

func (e *executor) serviceContainerName(svc ClaimService) string {
	return fmt.Sprintf("kern-svc-%s-%s", sanitizeID(e.claim.Job.ID), svc.Name)
}

// PostgreSQL 18 changed the official image's data layout. Never infer
// a data directory for unversioned tags or third-party images.
var postgresDataImage = regexp.MustCompile(`^(?:docker\.io/library/)?postgres:1[3-7](?:[.-][a-zA-Z0-9_.-]+)?(?:@sha256:[a-f0-9]{64})?$`)

// serviceArgs assembles the docker run invocation for one service; split
// from startService so the executor-specific placement rules stay testable
// without a daemon.
func (e *executor) serviceArgs(net string, svc ClaimService) ([]string, error) {
	if svc.Image == "" || strings.HasPrefix(svc.Image, "-") {
		return nil, errors.New("invalid service image")
	}
	options, ignored, err := workflows.ServiceOptions(svc.Options)
	if err != nil {
		return nil, err
	}
	if len(ignored) > 0 {
		return nil, errors.New("unsupported service options")
	}
	if (e.runnerEnv["KERN_POSTGRES_TMPFS"] == "1" || os.Getenv("KERN_POSTGRES_TMPFS") == "1") &&
		postgresDataImage.MatchString(svc.Image) && svc.Env["PGDATA"] == "" && !slices.Contains(options, "--tmpfs") {
		options = append(options, "--tmpfs", "/var/lib/postgresql/data:rw,nosuid,nodev,noexec,size=1g")
	}
	// No --rm: a failed startup exits into a retained state so readiness
	// failures can capture State.Health.Log/OOMKilled/ExitCode and the last
	// 30 log lines. stopServices and removeServiceContainers remove it.
	args := []string{
		"run", "-d",
		"--name", e.serviceContainerName(svc),
	}
	switch {
	case e.host:
		// Host executor: the job is a host process — the VM model applies
		// verbatim. Declared ports publish on the host loopback; every
		// service joins the job bridge so service-to-service name DNS
		// works. A service without ports stays DNS-only (reachable from
		// sibling services, not the job) — there is no job-side hosts
		// entry on a bare-metal step.
		args = append(args, "--network", net, "--network-alias", svc.Name)
		for _, p := range svc.Ports {
			args = append(args, "-p", "127.0.0.1:"+publishSpec(p))
		}
	case e.privilegedHostNetJob() && len(svc.Ports) > 0:
		// Legacy host-net job: publish real port mappings on the host's
		// localhost - the same netns the job sees, so host:container remaps
		// work.
		for _, p := range svc.Ports {
			args = append(args, "-p", "127.0.0.1:"+publishSpec(p))
		}
	case len(svc.Ports) > 0 || e.privilegedHostNetJob():
		// Localhost-mode service shares the job netns. On legacy host
		// networking that is the host netns; on the default bridge it is
		// the job container's per-job netns. The job's /etc/hosts entry
		// covers the name.
		args = append(args, "--network", "container:"+e.container)
	default:
		args = append(args, "--network", net, "--network-alias", svc.Name)
	}
	args = append(args, options...)
	svcEnv := map[string]string{}
	for k, v := range svc.Env {
		svcEnv[k] = v
	}
	e.applyEgressEnv(svcEnv)
	for k, v := range svcEnv {
		args = append(args, "-e", k+"="+v)
	}
	return append(args, svc.Image), nil
}

func (e *executor) startService(ctx context.Context, net string, svc ClaimService) error {
	args, err := e.serviceArgs(net, svc)
	if err != nil {
		return err
	}
	out, err := exec.CommandContext(ctx, "docker", args...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("start: %s", tailStr(string(out), 300))
	}
	return e.startPortForwards(ctx, svc)
}

// isPortBindErr reports whether a service start failed on a host-port bind —
// the signature of a leaked kern-svc container or a foreign process
// squatting the loopback port, both recoverable by sweep + retry.
func isPortBindErr(err error) bool {
	m := strings.ToLower(err.Error())
	for _, sig := range []string{
		"port is already allocated",
		"address already in use",
		"bind: address already in use",
		"driver failed programming external connectivity",
		"failed to set up container networking",
	} {
		if strings.Contains(m, sig) {
			return true
		}
	}
	return false
}

// removeServiceContainers force-removes every container named for this
// service — the service itself plus any -fwd- port forwarders a partial
// startService attempt may have left behind.
func (e *executor) removeServiceContainers(ctx context.Context, svc ClaimService) {
	prefix := e.serviceContainerName(svc)
	// A service name can be a prefix of a sibling. Match only this
	// service and its numeric port forwarders before removing volumes.
	out, err := exec.CommandContext(ctx, "docker", "ps", "-aq",
		"--filter", "name=^/"+regexp.QuoteMeta(prefix)+"(-fwd-[0-9]+)?$").Output()
	if err != nil {
		return
	}
	for _, id := range strings.Fields(string(out)) {
		_ = exec.CommandContext(ctx, "docker", "rm", "-f", "-v", id).Run()
	}
}

// publishSpec normalises a workflow `ports:` entry ("5433:5432", "5432",
// "8080:80/tcp", "53:53/udp") into docker's host:container publish form,
// preserving the protocol suffix — dropping it would silently publish TCP
// for a UDP service.
func publishSpec(p string) string {
	proto := ""
	if i := strings.LastIndex(p, "/"); i >= 0 {
		proto, p = p[i:], p[:i]
	}
	if i := strings.Index(p, ":"); i >= 0 {
		return p + proto
	}
	return p + ":" + p + proto
}

// portSpecParts splits a compiled ports: entry into host port, container
// port and protocol. Single-port entries report the same port twice.
func portSpecParts(p string) (host, container, proto string) {
	if i := strings.LastIndex(p, "/"); i >= 0 {
		proto, p = p[i:], p[:i]
	}
	if i := strings.Index(p, ":"); i >= 0 {
		return p[:i], p[i+1:], proto
	}
	return p, p, proto
}

// startPortForwards honours `ports:` host-side remaps on bridge jobs. The
// service shares the job's netns and binds its own port on the shared
// localhost; GitHub's contract is that the workflow's host port answers
// instead, so for every host:container pair that differs a sibling
// forwarder container joins the same netns and splices host→container.
// Legacy host-net privileged jobs publish real -p mappings, and host
// executors already publish remapped -p spec directly, so neither reaches
// this.
func (e *executor) startPortForwards(ctx context.Context, svc ClaimService) error {
	if e.usesHostServicePorts() {
		return nil
	}
	var remaps [][2]string
	for _, p := range svc.Ports {
		host, cont, proto := portSpecParts(p)
		if host == cont {
			continue
		}
		if proto != "" && proto != "/tcp" {
			e.log.Warn("service port remap skipped (tcp only)",
				zap.String("service", svc.Name), zap.String("port", p))
			continue
		}
		remaps = append(remaps, [2]string{host, cont})
	}
	if len(remaps) == 0 {
		return nil
	}
	image, err := e.ensureEgressImage(ctx)
	if err != nil {
		return fmt.Errorf("port-forward image: %w", err)
	}
	for _, m := range remaps {
		name := fmt.Sprintf("%s-fwd-%s", e.serviceContainerName(svc), m[0])
		out, err := exec.CommandContext(ctx, "docker",
			"run", "-d", "--rm", "--name", name,
			"--network", "container:"+e.container,
			image, "port-forward",
			"--listen", ":"+m[0], "--to", "127.0.0.1:"+m[1]).CombinedOutput()
		if err != nil {
			return fmt.Errorf("port forward %s→%s: %s", m[0], m[1], tailStr(string(out), 300))
		}
		e.svcForwardMu.Lock()
		e.svcForwarders = append(e.svcForwarders, name)
		e.svcForwardMu.Unlock()
	}
	return nil
}

// hostPortLocks serializes host-published service ports across the jobs one
// runner executes concurrently. Trusted jobs publish services on the host
// loopback, and the runner process is the contention domain — one
// kern-runner per docker host — so an in-process lock suffices. A contending
// job waits for the port instead of failing at docker-proxy bind time.
var hostPortLocks = struct {
	sync.Mutex
	sems map[string]chan struct{}
}{sems: map[string]chan struct{}{}}

func hostPortSem(key string) chan struct{} {
	hostPortLocks.Lock()
	defer hostPortLocks.Unlock()
	sem, ok := hostPortLocks.sems[key]
	if !ok {
		sem = make(chan struct{}, 1)
		hostPortLocks.sems[key] = sem
	}
	return sem
}

// publishLockKey reduces a workflow ports: entry to the host-side bind it
// will request — ip:hostPort/proto — the exact socket docker-proxy must own.
// "/tcp" and no suffix share a socket, so they share a key.
func publishLockKey(p string) string {
	spec := publishSpec(p)
	host := spec
	if i := strings.IndexByte(host, ':'); i >= 0 {
		host = host[:i]
	}
	proto := ""
	if i := strings.LastIndexByte(spec, '/'); i >= 0 {
		proto = spec[i:]
		if proto == "/tcp" {
			proto = ""
		}
	}
	return "127.0.0.1:" + host + proto
}

// acquireServicePorts takes a hold on every host port this job's services
// will publish, before any service container starts. Only host executors and
// legacy host-net privileged jobs publish on the host - default bridge jobs
// keep services inside the per-job netns and never lock. Keys are sorted so
// concurrent multi-port jobs cannot deadlock on lock ordering. Privileged
// services without a ports: entry share the job/host netns directly; their
// bind port is image-defined and outside what the runner can lock - a
// residual collision GitHub's VM-per-job model never sees.
func (e *executor) acquireServicePorts(ctx context.Context) error {
	// Default bridge-mode privileged jobs never publish on the host - their
	// services share the per-job netns, so no lock is needed (#372).
	if !e.usesHostServicePorts() {
		return nil
	}
	var keys []string
	for _, svc := range e.claim.Job.Services {
		for _, p := range svc.Ports {
			keys = append(keys, publishLockKey(p))
		}
	}
	if len(keys) == 0 {
		return nil
	}
	sort.Strings(keys)
	for _, key := range keys {
		sem := hostPortSem(key)
		select {
		case sem <- struct{}{}:
			e.portReleases = append(e.portReleases, func() { <-sem })
			continue
		default:
		}
		e.log.Info("waiting for service port held by another job", zap.String("port", key))
		select {
		case sem <- struct{}{}:
			e.portReleases = append(e.portReleases, func() { <-sem })
		case <-ctx.Done():
			e.releaseServicePorts()
			return ctx.Err()
		}
	}
	return nil
}

// releaseServicePorts frees every port hold; cleanup calls it after the
// service containers are removed.
func (e *executor) releaseServicePorts() {
	for i := len(e.portReleases) - 1; i >= 0; i-- {
		e.portReleases[i]()
	}
	e.portReleases = nil
}

// Service readiness polling knobs. Package-level so unit tests can shorten
// them without waiting two minutes; production values bound every wait and
// dial so a stuck service cannot hang a job forever.
var (
	serviceHealthTimeout    = 2 * time.Minute
	serviceHealthPoll       = 500 * time.Millisecond
	serviceProbeDialTimeout = 750 * time.Millisecond
)

// serviceFailure carries the authoritative classification and masked detail
// for a service that failed readiness or exited during startup.
type serviceFailure struct {
	Kind      string // service_oom or service_crashed; empty for unhealthy
	ExitCode  int
	OOMKilled bool
	Retryable bool
	Detail    string
}

func (f *serviceFailure) Error() string {
	if f.Kind == "" {
		return f.Detail
	}
	return f.Kind + ": " + f.Detail
}

// serviceHealthCommand extracts the workflow's --health-cmd from normalized
// service options so readiness does not have to wait for Docker's health
// interval (often 5s) after the command already succeeds.
func serviceHealthCommand(svc ClaimService) string {
	options, ignored, err := workflows.ServiceOptions(svc.Options)
	if err != nil || len(ignored) > 0 {
		return ""
	}
	for i := 0; i+1 < len(options); i += 2 {
		if options[i] == "--health-cmd" {
			return options[i+1]
		}
	}
	return ""
}

func probeServiceHealthCommand(ctx context.Context, container, command string) error {
	pctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	return exec.CommandContext(pctx, "docker", "exec", container, "/bin/sh", "-c", command).Run()
}

// waitServiceHealthy polls until the container reports healthy, or simply
// running when no healthcheck is defined. A service without a Docker
// HEALTHCHECK must actively accept TCP connections on every declared tcp port
// before it is declared ready; the whole wait is bounded at two minutes and
// honours ctx cancellation. When the workflow supplies --health-cmd, KERN
// runs that same command directly on the 500ms poll cadence and declares the
// service ready on its first success, avoiding Docker's interval delay.
func (e *executor) waitServiceHealthy(ctx context.Context, svc ClaimService) error {
	name := e.serviceContainerName(svc)
	timeout := serviceHealthTimeout
	if timeout <= 0 {
		timeout = 2 * time.Minute
	}
	poll := serviceHealthPoll
	if poll <= 0 {
		poll = 500 * time.Millisecond
	}
	healthCmd := serviceHealthCommand(svc)
	waitCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var lastProbe error
	for {
		if waitCtx.Err() != nil {
			return serviceWaitError(ctx, lastProbe)
		}
		out, err := exec.CommandContext(waitCtx, "docker", "inspect",
			"--format", "{{if .State.Health}}{{.State.Health.Status}}{{else}}{{.State.Status}}{{end}}",
			name).CombinedOutput()
		if err != nil {
			if waitCtx.Err() != nil {
				return serviceWaitError(ctx, lastProbe)
			}
			return fmt.Errorf("inspect: %s", tailStr(string(out), 200))
		}
		status := strings.TrimSpace(string(out))
		if status == "starting" && healthCmd != "" && probeServiceHealthCommand(waitCtx, name, healthCmd) == nil {
			return nil
		}
		switch status {
		case "healthy":
			return nil
		case "running":
			// No HEALTHCHECK: "running" does not mean the listener is up —
			// dial every declared tcp port before declaring readiness, or
			// step 1 eats an ECONNREFUSED (#373).
			if err := e.probeServicePorts(waitCtx, svc); err == nil {
				return nil
			} else {
				lastProbe = err
			}
		case "unhealthy":
			return e.serviceUnhealthyFailure(waitCtx, name)
		case "exited", "dead", "removing":
			return e.serviceCrashFailure(waitCtx, name)
		}
		timer := time.NewTimer(poll)
		select {
		case <-waitCtx.Done():
			timer.Stop()
			return serviceWaitError(ctx, lastProbe)
		case <-timer.C:
		}
	}
}

func serviceWaitError(parent context.Context, lastProbe error) error {
	if parent.Err() != nil {
		return parent.Err()
	}
	if lastProbe != nil {
		return fmt.Errorf("timed out waiting for service port: %s", lastProbe)
	}
	return fmt.Errorf("timed out waiting for service to become healthy")
}

// waitServiceHealthyAndRecover allows one bounded recreate-and-retry when a
// service exits with a transient startup crash during readiness wait before
// step 1. The second attempt never recreates again.
func (e *executor) waitServiceHealthyAndRecover(ctx context.Context, net string, streamCtx context.Context, svc ClaimService) error {
	err := e.waitServiceHealthy(ctx, svc)
	if err == nil {
		return nil
	}
	var sf *serviceFailure
	if !errors.As(err, &sf) || !sf.Retryable || (sf.Kind != "service_oom" && sf.Kind != "service_crashed") {
		return err
	}
	if e.log != nil {
		e.log.Warn("service crashed during startup; recreating once",
			zap.String("service", svc.Name), zap.String("kind", sf.Kind),
			zap.Int("exit_code", sf.ExitCode))
	}
	e.appendStepNote(ctx, fmt.Sprintf("KERN: service %s %s during startup (exit code %d); recreating once",
		svc.Name, sf.Kind, sf.ExitCode))
	e.removeServiceContainers(ctx, svc)
	if startErr := e.startService(ctx, net, svc); startErr != nil {
		return fmt.Errorf("recreate after %s: %w", sf.Kind, startErr)
	}
	e.streamServiceLogs(streamCtx, svc)
	return e.waitServiceHealthy(ctx, svc)
}

// appendStepNote writes a masked progress/diagnostic line to the first step's
// log without changing step state. No-op when no client is wired (unit tests).
func (e *executor) appendStepNote(ctx context.Context, msg string) {
	if len(e.claim.Steps) == 0 || e.c == nil || e.c.http == nil {
		return
	}
	msg = e.maskServiceText(msg)
	_ = e.c.appendLog(ctx, e.jobID, e.claim.Steps[0].Number, []byte(msg+"\n"))
}

// recordServiceFailure writes masked service failure details into the first
// step's log and records a step diagnosis for service_oom/service_crashed so
// the control plane can classify and transiently retry the job. It runs before
// any step starts (prepare phase).
func (e *executor) recordServiceFailure(ctx context.Context, services []ClaimService, errs []error) {
	var lines []string
	var first *serviceFailure
	firstSvc := ""
	for i, err := range errs {
		if err == nil || i >= len(services) {
			continue
		}
		var sf *serviceFailure
		if !errors.As(err, &sf) {
			continue
		}
		svc := services[i]
		msg := fmt.Sprintf("KERN: service %s failed: %s", svc.Name, sf.Detail)
		if sf.Kind != "" {
			msg = fmt.Sprintf("KERN: service %s failed (%s): %s", svc.Name, sf.Kind, sf.Detail)
		}
		lines = append(lines, e.maskServiceText(msg))
		if first == nil && sf.Kind != "" {
			first = sf
			firstSvc = svc.Name
		}
	}
	if len(lines) == 0 || len(e.claim.Steps) == 0 || e.c == nil || e.c.http == nil {
		return
	}
	step := e.claim.Steps[0]
	var diag *diagnosis
	if first != nil {
		diag = serviceDiagnosis(firstSvc, first.OOMKilled, first.ExitCode, first.Detail, first.Retryable)
		diag.Runner = e.cfg.Name
		_ = e.c.startStep(ctx, e.jobID, step.Number)
	}
	for _, line := range lines {
		_ = e.c.appendLog(ctx, e.jobID, step.Number, []byte(line+"\n"))
	}
	if diag != nil {
		_ = e.c.finishStep(context.Background(), e.jobID, step.Number, "failure", first.ExitCode, diag, nil)
	}
}

// probeServicePorts TCP-dials every declared tcp port of a running service on
// all candidate addresses for its network layout. Host executors and legacy
// host-net jobs publish on loopback (IPv4/IPv6); per-job bridge services share
// the job container's network namespace, whose bridge addresses are inspected
// as IPv4 and IPv6 candidates. Unprobeable layouts return nil - "running"
// remains the signal. nil when nothing is declared.
func (e *executor) probeServicePorts(ctx context.Context, svc ClaimService) error {
	if len(svc.Ports) == 0 {
		return nil
	}
	targets, err := e.serviceProbeTargets(ctx)
	if err != nil {
		return err
	}
	if len(targets) == 0 {
		return nil // cannot resolve the job IP — treat as unprobeable
	}
	dialTimeout := serviceProbeDialTimeout
	if dialTimeout <= 0 {
		dialTimeout = 750 * time.Millisecond
	}
	for _, p := range svc.Ports {
		host, _, proto := portSpecParts(p)
		if proto != "" && proto != "/tcp" {
			continue
		}
		port := host
		if port == "" {
			continue
		}
		var portErr error
		ready := false
		for _, target := range targets {
			addr := net.JoinHostPort(target, port)
			dialCtx, cancel := context.WithTimeout(ctx, dialTimeout)
			var d net.Dialer
			conn, dialErr := d.DialContext(dialCtx, "tcp", addr)
			cancel()
			if dialErr == nil {
				_ = conn.Close()
				ready = true
				break
			}
			portErr = fmt.Errorf("port %s not listening on %s: %s", p, addr, tailStr(dialErr.Error(), 120))
			if ctx.Err() != nil {
				return ctx.Err()
			}
		}
		if !ready {
			if portErr == nil {
				portErr = fmt.Errorf("port %s not listening", p)
			}
			return portErr
		}
	}
	return nil
}

// serviceProbeTargets returns the candidate addresses where a service's
// declared ports should accept TCP connections. Host-published services answer
// on the runner host's loopback; netns-shared services answer on the job
// container's bridge addresses.
func (e *executor) serviceProbeTargets(ctx context.Context) ([]string, error) {
	if e.usesHostServicePorts() {
		return []string{"127.0.0.1", "::1"}, nil
	}
	out, err := exec.CommandContext(ctx, "docker", "inspect",
		"--format", "{{.NetworkSettings.IPAddress}}\n{{.NetworkSettings.GlobalIPv6Address}}\n{{range .NetworkSettings.Networks}}{{.IPAddress}}\n{{.GlobalIPv6Address}}\n{{end}}",
		e.container).CombinedOutput()
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, fmt.Errorf("inspect job network: %s", tailStr(string(out), 200))
	}
	var targets []string
	seen := map[string]bool{}
	for _, field := range strings.Fields(string(out)) {
		ip := net.ParseIP(field)
		if ip == nil {
			continue
		}
		s := ip.String()
		if !seen[s] {
			seen[s] = true
			targets = append(targets, s)
		}
	}
	return targets, nil
}

// serviceSnapshot is the authoritative Docker state captured for a failed
// service container.
type serviceSnapshot struct {
	OOMKilled bool
	ExitCode  int
	HealthLog string
	Logs      string
}

func (e *executor) inspectServiceSnapshot(ctx context.Context, name string) serviceSnapshot {
	var snap serviceSnapshot
	state, _ := exec.CommandContext(ctx, "docker", "inspect",
		"--format", "OOMKilled={{.State.OOMKilled}} ExitCode={{.State.ExitCode}}", name).CombinedOutput()
	snap.OOMKilled, snap.ExitCode = parseServiceState(string(state))
	health, _ := exec.CommandContext(ctx, "docker", "inspect",
		"--format", "{{range .State.Health.Log}}{{.Output}}{{end}}", name).CombinedOutput()
	snap.HealthLog = strings.TrimSpace(string(health))
	logs, _ := exec.CommandContext(ctx, "docker", "logs", "--tail", "30", name).CombinedOutput()
	snap.Logs = strings.TrimSpace(string(logs))
	return snap
}

func parseServiceState(out string) (oomKilled bool, exitCode int) {
	for _, field := range strings.Fields(out) {
		switch {
		case strings.HasPrefix(field, "OOMKilled="):
			oomKilled = strings.EqualFold(strings.TrimPrefix(field, "OOMKilled="), "true")
		case strings.HasPrefix(field, "ExitCode="):
			if n, err := strconv.Atoi(strings.TrimPrefix(field, "ExitCode=")); err == nil {
				exitCode = n
			}
		}
	}
	return oomKilled, exitCode
}

func (e *executor) serviceDetail(snap serviceSnapshot) string {
	var b strings.Builder
	fmt.Fprintf(&b, "OOMKilled=%t ExitCode=%d", snap.OOMKilled, snap.ExitCode)
	if snap.HealthLog != "" {
		b.WriteString("\nState.Health.Log:\n")
		b.WriteString(tailStr(snap.HealthLog, 2000))
	}
	if snap.Logs != "" {
		b.WriteString("\ncontainer logs (last 30 lines):\n")
		b.WriteString(tailStr(snap.Logs, 6000))
	}
	return e.maskServiceText(b.String())
}

func (e *executor) serviceUnhealthyFailure(ctx context.Context, name string) *serviceFailure {
	snap := e.inspectServiceSnapshot(ctx, name)
	return &serviceFailure{
		ExitCode:  snap.ExitCode,
		OOMKilled: snap.OOMKilled,
		Detail:    "healthcheck reports unhealthy: " + e.serviceDetail(snap),
	}
}

func (e *executor) serviceCrashFailure(ctx context.Context, name string) *serviceFailure {
	snap := e.inspectServiceSnapshot(ctx, name)
	kind := "service_crashed"
	if snap.OOMKilled || snap.ExitCode == 137 {
		kind = "service_oom"
	}
	return &serviceFailure{
		Kind:      kind,
		ExitCode:  snap.ExitCode,
		OOMKilled: snap.OOMKilled,
		Retryable: snap.OOMKilled || snap.ExitCode != 0,
		Detail:    e.serviceDetail(snap),
	}
}

func (e *executor) maskServiceText(s string) string {
	if e.logMask != nil {
		return e.logMask.Mask(s)
	}
	return s
}

// streamServiceLogs follows `docker logs -f` for a service and folds its
// output into the job's step logs under a service:<name> marker. KERN has no
// job-level log surface, so lines land in whichever step is active — the
// same merged-timeline approximation GitHub's UI makes. Lines arriving
// before the first step or between steps buffer and flush into the next
// step's log; a chatty service is capped so a flood cannot grow memory.
func (e *executor) streamServiceLogs(ctx context.Context, svc ClaimService) {
	name := e.serviceContainerName(svc)
	cmd := exec.CommandContext(ctx, "docker", "logs", "-f", "--tail", "0", name)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return
	}
	if err := cmd.Start(); err != nil {
		e.log.Debug("service log stream unavailable", zap.String("service", svc.Name), zap.Error(err))
		return
	}
	e.svcLogWG.Add(1)
	go func() {
		defer e.svcLogWG.Done()
		var wg sync.WaitGroup
		for _, r := range []io.Reader{stdout, stderr} {
			wg.Add(1)
			go func(r io.Reader) {
				defer wg.Done()
				sc := bufio.NewScanner(r)
				sc.Buffer(make([]byte, 64*1024), 1024*1024)
				for sc.Scan() {
					e.svcLogLine(svc.Name, sc.Text())
				}
			}(r)
		}
		wg.Wait()
		_ = cmd.Wait()
	}()
}

// svcLogPendingCap bounds buffered service output between flushes; overflow
// drops the oldest quarter and marks the gap so logs never look complete.
const svcLogPendingCap = 256 << 10

func (e *executor) svcLogLine(svc, line string) {
	line = e.maskServiceText(line)
	msg := []byte("service:" + svc + " | " + line + "\n")
	e.svcLogMu.Lock()
	if len(e.svcLogPending)+len(msg) > svcLogPendingCap {
		e.svcLogPending = trimServiceLogCap(e.svcLogPending, svcLogPendingCap-len(msg))
	}
	e.svcLogPending = append(e.svcLogPending, msg...)
	e.svcLogMu.Unlock()
}

// trimServiceLogCap drops the oldest bytes on a newline boundary so UTF-8
// runes and log lines are never split in half.
func trimServiceLogCap(buf []byte, keep int) []byte {
	marker := []byte("service:log | ... truncated ...\n")
	if keep <= len(marker) {
		return marker
	}
	target := keep - len(marker)
	if len(buf) <= target {
		return buf
	}
	cut := len(buf) - target
	if nl := bytes.IndexByte(buf[cut:], '\n'); nl >= 0 {
		cut += nl + 1
	} else {
		cut = len(buf)
	}
	return append(marker, buf[cut:]...)
}

// flushServiceLogs posts buffered service output to the most recently
// started step. No-op before the first step or when nothing is pending.
func (e *executor) flushServiceLogs() {
	e.svcLogMu.Lock()
	data := e.svcLogPending
	e.svcLogPending = nil
	e.svcLogMu.Unlock()
	n := e.currentStep.Load()
	if len(data) == 0 || n <= 0 {
		if len(data) > 0 {
			e.svcLogMu.Lock()
			combined := append(data, e.svcLogPending...)
			if len(combined) > svcLogPendingCap {
				combined = trimServiceLogCap(combined, svcLogPendingCap)
			}
			e.svcLogPending = combined
			e.svcLogMu.Unlock()
		}
		return
	}
	_ = e.c.appendLog(context.Background(), e.jobID, int(n), data)
}

// serviceLogPump flushes pending service lines every 2s so output appears
// during long quiet steps, not only at step boundaries. It also flushes on
// shutdown via stopServiceLogs.
func (e *executor) serviceLogPump(ctx context.Context) {
	t := time.NewTicker(2 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			e.flushServiceLogs()
		}
	}
}

func (e *executor) stopServiceLogs(ctx context.Context) {
	if e.svcLogCancel != nil {
		e.svcLogCancel()
	}
	e.svcLogWG.Wait()
	e.flushServiceLogs()
}

// stopServices removes the service containers and forwarders in parallel, then
// removes the per-job network and releases host port holds.
func (e *executor) stopServices(ctx context.Context) {
	e.stopServiceLogs(ctx)
	e.svcForwardMu.Lock()
	forwarders := append([]string(nil), e.svcForwarders...)
	e.svcForwarders = nil
	e.svcForwardMu.Unlock()
	var wg sync.WaitGroup
	for _, svc := range e.claim.Job.Services {
		name := e.serviceContainerName(svc)
		wg.Add(1)
		go func(name string) {
			defer wg.Done()
			_ = exec.CommandContext(ctx, "docker", "rm", "-f", "-v", name).Run()
		}(name)
	}
	for _, name := range forwarders {
		wg.Add(1)
		go func(name string) {
			defer wg.Done()
			_ = exec.CommandContext(ctx, "docker", "rm", "-f", "-v", name).Run()
		}(name)
	}
	wg.Wait()
	e.stopEgress(ctx)
	if e.egressRestricted() || e.needsServiceNet() {
		_ = exec.CommandContext(ctx, "docker", "network", "rm", e.serviceNet()).Run()
	}
	e.releaseServicePorts()
}
