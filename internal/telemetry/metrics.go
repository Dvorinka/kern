// Package telemetry holds process-local metrics exported on /metrics
// alongside the store-backed series. Counters and gauges are exact, and the
// registry is backed by prometheus/client_golang so exposition is guaranteed
// to be valid Prometheus text format 0.0.4. All state is per-process —
// multi-replica deployments should scrape each replica and aggregate in
// Prometheus, which is the standard model anyway.
package telemetry

import (
	"errors"
	"net/http/httptest"
	"sort"
	"sync"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

// Registry wraps a prometheus.Registry with a dynamic-metric API keyed by
// metric name and arbitrary string labels. Label names are fixed on first
// use so every series of a family shares the same descriptor.
type Registry struct {
	reg *prometheus.Registry

	mu       sync.Mutex
	counters map[string]*prometheus.CounterVec
	gauges   map[string]*prometheus.GaugeVec
	hists    map[string]*prometheus.HistogramVec
}

// NewRegistry creates an empty registry backed by client_golang.
func NewRegistry() *Registry {
	return &Registry{
		reg:      prometheus.NewRegistry(),
		counters: map[string]*prometheus.CounterVec{},
		gauges:   map[string]*prometheus.GaugeVec{},
		hists:    map[string]*prometheus.HistogramVec{},
	}
}

// Default is the process-wide registry wired into /metrics.
var Default = NewRegistry()

// Gatherer exposes the underlying Prometheus gatherer for /metrics handlers.
func (r *Registry) Gatherer() prometheus.Gatherer {
	if r == nil || r.reg == nil {
		return prometheus.NewRegistry()
	}
	return r.reg
}

func sortedLabelNames(labels map[string]string) []string {
	if len(labels) == 0 {
		return nil
	}
	names := make([]string, 0, len(labels))
	for k := range labels {
		names = append(names, k)
	}
	sort.Strings(names)
	return names
}

func sortedLabelValues(labels map[string]string, names []string) []string {
	if len(names) == 0 {
		return nil
	}
	values := make([]string, len(names))
	for i, n := range names {
		values[i] = labels[n]
	}
	return values
}

func (r *Registry) counter(name, help string, labels map[string]string) prometheus.Counter {
	names := sortedLabelNames(labels)
	values := sortedLabelValues(labels, names)
	r.mu.Lock()
	vec, ok := r.counters[name]
	if !ok {
		vec = prometheus.NewCounterVec(prometheus.CounterOpts{Name: name, Help: help}, names)
		if err := r.reg.Register(vec); err != nil {
			var already prometheus.AlreadyRegisteredError
			if errors.As(err, &already) {
				if existing, ok := already.ExistingCollector.(*prometheus.CounterVec); ok {
					vec = existing
				}
			}
		}
		r.counters[name] = vec
	}
	r.mu.Unlock()
	c, err := vec.GetMetricWithLabelValues(values...)
	if err != nil {
		// Label cardinality mismatch: a counter with an invalid label set is
		// dropped rather than corrupting the scrape. Production call sites use
		// a fixed label set per metric name.
		return prometheus.NewCounter(prometheus.CounterOpts{Name: name + "_invalid", Help: help})
	}
	return c
}

func (r *Registry) gauge(name, help string, labels map[string]string) prometheus.Gauge {
	names := sortedLabelNames(labels)
	values := sortedLabelValues(labels, names)
	r.mu.Lock()
	vec, ok := r.gauges[name]
	if !ok {
		vec = prometheus.NewGaugeVec(prometheus.GaugeOpts{Name: name, Help: help}, names)
		if err := r.reg.Register(vec); err != nil {
			var already prometheus.AlreadyRegisteredError
			if errors.As(err, &already) {
				if existing, ok := already.ExistingCollector.(*prometheus.GaugeVec); ok {
					vec = existing
				}
			}
		}
		r.gauges[name] = vec
	}
	r.mu.Unlock()
	g, err := vec.GetMetricWithLabelValues(values...)
	if err != nil {
		return prometheus.NewGauge(prometheus.GaugeOpts{Name: name + "_invalid", Help: help})
	}
	return g
}

// IncCounter adds 1 to a counter series.
func (r *Registry) IncCounter(name, help string, labels map[string]string) {
	r.counter(name, help, labels).Inc()
}

// AddCounter adds v to a counter series.
func (r *Registry) AddCounter(name, help string, labels map[string]string, v float64) {
	r.counter(name, help, labels).Add(v)
}

// SetGauge assigns a gauge series.
func (r *Registry) SetGauge(name, help string, labels map[string]string, v float64) {
	r.gauge(name, help, labels).Set(v)
}

// Observe records one histogram sample into fixed buckets.
func (r *Registry) Observe(name, help string, buckets []float64, labels map[string]string, v float64) {
	names := sortedLabelNames(labels)
	values := sortedLabelValues(labels, names)
	r.mu.Lock()
	vec, ok := r.hists[name]
	if !ok {
		vec = prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name: name, Help: help, Buckets: buckets,
		}, names)
		if err := r.reg.Register(vec); err != nil {
			var already prometheus.AlreadyRegisteredError
			if errors.As(err, &already) {
				if existing, ok := already.ExistingCollector.(*prometheus.HistogramVec); ok {
					vec = existing
				}
			}
		}
		r.hists[name] = vec
	}
	r.mu.Unlock()
	obs, err := vec.GetMetricWithLabelValues(values...)
	if err != nil {
		return
	}
	obs.Observe(v)
}

// Exposition renders every series in Prometheus text format 0.0.4 using the
// client_golang handler. Used by tests and internal diagnostics.
func (r *Registry) Exposition() string {
	if r == nil || r.reg == nil {
		return ""
	}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/metrics", nil)
	promhttp.HandlerFor(r.reg, promhttp.HandlerOpts{}).ServeHTTP(rec, req)
	return rec.Body.String()
}

// ---- named instruments ----

var httpBuckets = []float64{0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10}

// ObserveHTTPRequest records one API request's latency.
func ObserveHTTPRequest(method, route, statusClass string, seconds float64) {
	Default.Observe("kern_http_request_duration_seconds",
		"HTTP request latency by route", httpBuckets,
		map[string]string{"method": method, "route": route, "status": statusClass}, seconds)
}

// IncGitHubAPI counts one GitHub API call by outcome.
func IncGitHubAPI(result string) {
	Default.IncCounter("kern_github_api_requests_total",
		"GitHub API requests by result", map[string]string{"result": result})
}

// SetGitHubRateLimit publishes the last seen X-RateLimit-Remaining value.
func SetGitHubRateLimit(remaining int) {
	Default.SetGauge("kern_github_rate_limit_remaining",
		"GitHub API rate limit remaining (last response)", nil, float64(remaining))
}

// SetSchedulerLeader reports whether this replica holds the tick lock.
func SetSchedulerLeader(leading bool) {
	v := 0.0
	if leading {
		v = 1
	}
	Default.SetGauge("kern_scheduler_leader",
		"1 when this replica holds the scheduler advisory lock", nil, v)
}

// IncNotify counts notification delivery outcomes.
func IncNotify(result string) {
	Default.IncCounter("kern_notify_deliveries_total",
		"Outbound notification deliveries by result", map[string]string{"result": result})
}

// ObserveSchedulerTick records one orchestrator tick's duration.
func ObserveSchedulerTick(seconds float64) {
	Default.Observe("kern_scheduler_tick_duration_seconds",
		"Orchestrator tick duration", httpBuckets, nil, seconds)
}

// phaseBuckets covers sub-second image pull through multi-minute exec phases.
var phaseBuckets = []float64{0.1, 0.5, 1, 2.5, 5, 10, 30, 60, 120, 300, 600}

// ObserveJobPhase records one job phase duration (R4.5). Phase is one of
// queue, image_pull, checkout, services, cache_restore, exec, total.
func ObserveJobPhase(phase string, seconds float64) {
	if seconds < 0 {
		seconds = 0
	}
	Default.Observe("kern_job_phase_duration_seconds",
		"Job phase wall-clock duration by phase", phaseBuckets,
		map[string]string{"phase": phase}, seconds)
}
