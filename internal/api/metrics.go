package api

// Metrics for /metrics, backed by prometheus/client_golang (R7.4).
//
// Two layers feed one exposition:
//   - process-local collectors (cache lookups, job outcomes, claim query and
//     webhook histograms) updated in-process on each request/job;
//   - a background DB collector that refreshes the heavier store-backed
//     series (run/job counts, queue-wait and step-duration histograms, runner
//     utilization) every 15s into a per-org snapshot. A scrape reads that
//     snapshot instead of running seven aggregate queries synchronously.
//
// The handler gathers the process registry, telemetry.Default and a per-org
// registry built from the cached snapshot. Labels keep cardinality bounded
// (org slug + runner name, never raw IDs or routes). Counters reset on
// restart; Prometheus rate() handles resets.

import (
	"context"
	"net/http"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"go.uber.org/zap"

	"github.com/dvorinka/kern/internal/store"
	"github.com/dvorinka/kern/internal/telemetry"
)

const metricsRefreshInterval = 15 * time.Second

// dbSnapshot is one org's cached store-backed metrics.
type dbSnapshot struct {
	refreshedAt time.Time
	overview    store.Overview
	unmatched   int
	unmatchedOK bool

	queueWait    store.DurationHistogram
	queueWaitOK  bool
	stepDuration store.DurationHistogram
	stepDurOK    bool

	runners   []store.RunnerUtilizationRow
	runnersOK bool

	blobFree  uint64
	blobTotal uint64
	blobOK    bool
}

type kernMetrics struct {
	registry *prometheus.Registry

	cacheLookups   *prometheus.CounterVec
	jobFinishes    *prometheus.CounterVec
	claimQuery     prometheus.Histogram
	webhookProcess prometheus.Histogram

	mu        sync.RWMutex
	snapshots map[uuid.UUID]*dbSnapshot
	now       func() time.Time
}

func newKernMetrics() *kernMetrics {
	reg := prometheus.NewRegistry()
	m := &kernMetrics{
		registry:  reg,
		snapshots: map[uuid.UUID]*dbSnapshot{},
		now:       time.Now,
	}
	// ClaimJob runs every 500ms per idle worker; p99 should stay well
	// under a second even with a deep queue.
	m.claimQuery = prometheus.NewHistogram(prometheus.HistogramOpts{
		Name:    "kern_claim_query_seconds",
		Help:    "Job claim query duration",
		Buckets: []float64{0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5},
	})
	// Webhook processing includes run creation and GitHub API calls.
	m.webhookProcess = prometheus.NewHistogram(prometheus.HistogramOpts{
		Name:    "kern_webhook_process_seconds",
		Help:    "Webhook delivery processing time",
		Buckets: []float64{0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 30},
	})
	m.cacheLookups = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "kern_cache_lookups_total",
		Help: "Cache restore lookups by result",
	}, []string{"result"})
	m.jobFinishes = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "kern_jobs_finished_total",
		Help: "Finished jobs by conclusion and failure classification",
	}, []string{"conclusion", "classification"})
	reg.MustRegister(m.cacheLookups, m.jobFinishes, m.claimQuery, m.webhookProcess)
	for _, result := range []string{"exact", "prefix", "miss"} {
		m.cacheLookups.WithLabelValues(result)
	}
	return m
}

func (m *kernMetrics) observeCache(result string) {
	if m == nil {
		return
	}
	m.cacheLookups.WithLabelValues(result).Inc()
}

func (m *kernMetrics) observeClaimQuery(d time.Duration) {
	if m == nil {
		return
	}
	m.claimQuery.Observe(d.Seconds())
}

func (m *kernMetrics) observeWebhook(d time.Duration) {
	if m == nil {
		return
	}
	m.webhookProcess.Observe(d.Seconds())
}

func (m *kernMetrics) observeJobFinish(conclusion, classification string) {
	if m == nil {
		return
	}
	m.jobFinishes.WithLabelValues(conclusion, classification).Inc()
}

func (m *kernMetrics) knownOrgs() []uuid.UUID {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]uuid.UUID, 0, len(m.snapshots))
	for id := range m.snapshots {
		out = append(out, id)
	}
	return out
}

func (m *kernMetrics) snapshotFor(orgID uuid.UUID) (*dbSnapshot, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	snap, ok := m.snapshots[orgID]
	return snap, ok
}

func (m *kernMetrics) storeSnapshot(orgID uuid.UUID, snap *dbSnapshot) {
	m.mu.Lock()
	m.snapshots[orgID] = snap
	m.mu.Unlock()
}

// refreshOrgSnapshot recomputes the org's store-backed metrics. Errors on
// optional queries degrade individual series rather than failing the scrape.
func (s *Server) refreshOrgSnapshot(ctx context.Context, orgID uuid.UUID) *dbSnapshot {
	snap := &dbSnapshot{refreshedAt: time.Now()}
	o, err := s.Store.Overview(ctx, orgID)
	if err != nil {
		if s.Log != nil {
			s.Log.Warn("metrics: overview refresh", zap.Error(err))
		}
		return nil
	}
	snap.overview = o
	if unmatched, err := s.Store.UnmatchedQueuedJobs(ctx, orgID); err != nil {
		if s.Log != nil {
			s.Log.Warn("metrics: unmatched jobs refresh", zap.Error(err))
		}
	} else {
		snap.unmatched = len(unmatched)
		snap.unmatchedOK = true
	}
	if h, err := s.Store.QueueWaitHistogram(ctx, orgID); err != nil {
		if s.Log != nil {
			s.Log.Warn("metrics: queue wait histogram", zap.Error(err))
		}
	} else {
		snap.queueWait = h
		snap.queueWaitOK = true
	}
	if h, err := s.Store.StepDurationHistogram(ctx, orgID); err != nil {
		if s.Log != nil {
			s.Log.Warn("metrics: step duration histogram", zap.Error(err))
		}
	} else {
		snap.stepDuration = h
		snap.stepDurOK = true
	}
	if runners, err := s.Store.RunnerUtilization(ctx, orgID); err != nil {
		if s.Log != nil {
			s.Log.Warn("metrics: runner utilization", zap.Error(err))
		}
	} else {
		snap.runners = runners
		snap.runnersOK = true
	}
	snap.blobFree, snap.blobTotal, snap.blobOK = s.blobDisk()
	if s.metrics != nil {
		s.metrics.storeSnapshot(orgID, snap)
	}
	return snap
}

// startMetricsCollector refreshes every known org's store-backed metrics in
// the background every 15s. The first scrape of an org seeds its snapshot.
func (s *Server) startMetricsCollector() {
	if s.Store == nil || s.metrics == nil {
		return
	}
	ticker := time.NewTicker(metricsRefreshInterval)
	defer ticker.Stop()
	for range ticker.C {
		for _, orgID := range s.metrics.knownOrgs() {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			s.refreshOrgSnapshot(ctx, orgID)
			cancel()
		}
	}
}

// prometheusHandler renders valid Prometheus text 0.0.4 via client_golang.
func (s *Server) prometheusHandler(orgID uuid.UUID) http.Handler {
	gatherers := prometheus.Gatherers{}
	if s.metrics != nil {
		gatherers = append(gatherers, s.metrics.registry)
	}
	gatherers = append(gatherers, telemetry.Default.Gatherer())
	if s.metrics != nil {
		snap, ok := s.metrics.snapshotFor(orgID)
		if !ok || snap == nil || time.Since(snap.refreshedAt) > 2*metricsRefreshInterval {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			if fresh := s.refreshOrgSnapshot(ctx, orgID); fresh != nil {
				snap = fresh
			}
			cancel()
		}
		if snap != nil {
			reg := prometheus.NewRegistry()
			reg.MustRegister(&orgMetricsCollector{snap: snap})
			gatherers = append(gatherers, reg)
		}
	}
	return promhttp.HandlerFor(gatherers, promhttp.HandlerOpts{})
}

// orgMetricsCollector emits one org's cached DB snapshot as const metrics.
type orgMetricsCollector struct {
	snap *dbSnapshot
}

func (c *orgMetricsCollector) Describe(chan<- *prometheus.Desc) {}

func (c *orgMetricsCollector) Collect(ch chan<- prometheus.Metric) {
	snap := c.snap
	desc := func(name, help string, labels ...string) *prometheus.Desc {
		return prometheus.NewDesc(name, help, labels, nil)
	}
	emitGauge := func(name, help string, v float64) {
		ch <- prometheus.MustNewConstMetric(desc(name, help), prometheus.GaugeValue, v)
	}
	emitCounter := func(name, help string, v float64) {
		ch <- prometheus.MustNewConstMetric(desc(name, help), prometheus.CounterValue, v)
	}
	emitHistogram := func(name, help string, h store.DurationHistogram) {
		buckets := make(map[float64]uint64, len(h.Buckets))
		var cumulative uint64
		for i, edge := range h.Buckets {
			if i < len(h.Counts) {
				cumulative += h.Counts[i]
			}
			buckets[edge] = cumulative
		}
		m, err := prometheus.NewConstHistogram(desc(name, help), h.Count, h.Sum, buckets)
		if err == nil {
			ch <- m
		}
	}

	o := snap.overview
	emitCounter("kern_runs_total", "Total workflow runs", float64(o.RunsTotal))
	emitCounter("kern_runs_success_total", "Successful workflow runs", float64(o.RunsSuccess))
	emitCounter("kern_runs_failure_total", "Failed workflow runs", float64(o.RunsFailure))
	emitGauge("kern_runs_active", "Runs currently queued or running", float64(o.RunsActive))
	emitGauge("kern_jobs_queued", "Jobs waiting for a runner", float64(o.JobsQueued))
	emitGauge("kern_jobs_running", "Jobs currently executing", float64(o.JobsRunning))
	emitGauge("kern_runners_online", "Runners with a recent heartbeat", float64(o.RunnersOnline))
	emitGauge("kern_job_queue_seconds_avg", "Average queue wait over 24h", o.AvgQueueSeconds)
	emitGauge("kern_job_queue_seconds_p95", "p95 queue wait over 24h", o.P95QueueSeconds)
	emitGauge("kern_run_seconds_avg", "Average run duration", o.AvgRunSeconds)
	if snap.unmatchedOK {
		emitGauge("kern_jobs_unmatched", "Queued jobs no online runner can claim", float64(snap.unmatched))
	}
	if snap.blobOK {
		emitGauge("kern_blob_disk_free_bytes", "Free bytes on the blob filesystem", float64(snap.blobFree))
		emitGauge("kern_blob_disk_total_bytes", "Size of the blob filesystem", float64(snap.blobTotal))
	}
	if snap.queueWaitOK {
		emitHistogram("kern_job_queue_wait_seconds",
			"Job queue wait (queued to claimed), last 24h", snap.queueWait)
	}
	if snap.stepDurOK {
		emitHistogram("kern_step_duration_seconds",
			"Step execution duration, last 24h", snap.stepDuration)
	}
	if snap.runnersOK {
		active := desc("kern_runner_active_jobs", "Jobs in progress on the runner", "org", "runner")
		cpu := desc("kern_runner_cpu_percent", "Runner host CPU utilization", "org", "runner")
		mem := desc("kern_runner_mem_used_bytes", "Runner host memory in use", "org", "runner")
		disk := desc("kern_runner_disk_free_bytes", "Runner host free disk bytes", "org", "runner")
		for _, r := range snap.runners {
			ch <- prometheus.MustNewConstMetric(active, prometheus.GaugeValue, float64(r.ActiveJobs), r.OrgSlug, r.Name)
			if r.CPUPercent != nil {
				ch <- prometheus.MustNewConstMetric(cpu, prometheus.GaugeValue, *r.CPUPercent, r.OrgSlug, r.Name)
			}
			if r.MemUsedBytes != nil {
				ch <- prometheus.MustNewConstMetric(mem, prometheus.GaugeValue, float64(*r.MemUsedBytes), r.OrgSlug, r.Name)
			}
			if r.DiskFree != nil {
				ch <- prometheus.MustNewConstMetric(disk, prometheus.GaugeValue, float64(*r.DiskFree), r.OrgSlug, r.Name)
			}
		}
	}
}
