package api

import (
	"net/http"
	"strings"
	"testing"

	"net/http/httptest"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"github.com/prometheus/common/expfmt"
	"github.com/prometheus/common/model"

	"github.com/dvorinka/kern/internal/store"
)

// R7.4: /api/v1/metrics renders valid Prometheus 0.0.4 text via client_golang
// and seeds the org snapshot on the first scrape so later scrapes are cheap.
func TestMetricsEndpointRendersValidPrometheusText(t *testing.T) {
	st, ctx, _ := openHATestStore(t)
	user, token := bootstrapHAUser(t, ctx, st, "metrics", "metrics-pass-123456")
	srv, router := newHATestServer(t, st, nil, nil, nil, nil)

	w := haRequest(router, http.MethodGet, "/api/v1/metrics", token, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("metrics status = %d body=%s", w.Code, w.Body.String())
	}
	if ct := w.Header().Get("Content-Type"); !strings.Contains(ct, "text/plain") {
		t.Fatalf("content-type = %q, want text/plain", ct)
	}
	parser := expfmt.NewTextParser(model.UTF8Validation)
	families, err := parser.TextToMetricFamilies(strings.NewReader(w.Body.String()))
	if err != nil {
		t.Fatalf("metrics output is not valid Prometheus text: %v\n---\n%s", err, w.Body.String())
	}
	for _, name := range []string{
		"kern_runs_total",
		"kern_jobs_queued",
		"kern_job_queue_wait_seconds",
		"kern_step_duration_seconds",
		"kern_claim_query_seconds",
		"kern_cache_lookups_total",
	} {
		if _, ok := families[name]; !ok {
			t.Errorf("metrics output missing %s", name)
		}
	}
	if fam, ok := families["kern_claim_query_seconds"]; ok && fam.GetType().String() != "HISTOGRAM" {
		t.Errorf("kern_claim_query_seconds type = %s, want HISTOGRAM", fam.GetType())
	}
	if fam, ok := families["kern_runs_total"]; ok && fam.GetType().String() != "COUNTER" {
		t.Errorf("kern_runs_total type = %s, want COUNTER", fam.GetType())
	}

	snap, ok := srv.metrics.snapshotFor(user.OrgID)
	if !ok || snap == nil {
		t.Fatal("first scrape did not seed the org metrics snapshot")
	}
	// A second scrape inside the refresh window reuses the cached snapshot.
	before := snap.refreshedAt
	w2 := haRequest(router, http.MethodGet, "/api/v1/metrics", token, nil)
	if w2.Code != http.StatusOK {
		t.Fatalf("second scrape status = %d", w2.Code)
	}
	after, _ := srv.metrics.snapshotFor(user.OrgID)
	if after == nil || !after.refreshedAt.Equal(before) {
		t.Fatal("second scrape inside the 15s window should reuse the cached snapshot")
	}
}

// Runner utilization gauges emit only for populated optional fields, keeping
// absent metrics absent rather than zero-filled.
func TestDBMetricsCollectorRunnerSeries(t *testing.T) {
	cpu := 42.5
	mem := int64(1024)
	disk := int64(2048)
	snap := &dbSnapshot{
		runnersOK: true,
		runners: []store.RunnerUtilizationRow{{
			OrgSlug: "acme", Name: "runner-1", ActiveJobs: 2,
			CPUPercent: &cpu, MemUsedBytes: &mem, DiskFree: &disk,
		}},
	}
	reg := prometheus.NewRegistry()
	reg.MustRegister(&orgMetricsCollector{snap: snap})
	rec := httptest.NewRecorder()
	promhttp.HandlerFor(reg, promhttp.HandlerOpts{}).ServeHTTP(rec, httptest.NewRequest("GET", "/metrics", nil))
	parser := expfmt.NewTextParser(model.UTF8Validation)
	families, err := parser.TextToMetricFamilies(strings.NewReader(rec.Body.String()))
	if err != nil {
		t.Fatalf("collector output did not parse: %v\n%s", err, rec.Body.String())
	}
	for _, name := range []string{
		"kern_runner_active_jobs", "kern_runner_cpu_percent",
		"kern_runner_mem_used_bytes", "kern_runner_disk_free_bytes",
	} {
		if _, ok := families[name]; !ok {
			t.Errorf("missing runner series %s\n%s", name, rec.Body.String())
		}
	}
}
