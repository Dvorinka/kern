package telemetry

import (
	"strings"
	"testing"

	"github.com/prometheus/common/expfmt"
	"github.com/prometheus/common/model"
)

func TestExpositionCountersGaugesHistograms(t *testing.T) {
	r := NewRegistry()
	r.IncCounter("test_requests_total", "requests", map[string]string{"route": "/a"})
	r.IncCounter("test_requests_total", "requests", map[string]string{"route": "/a"})
	r.SetGauge("test_queue", "queued", nil, 3)
	r.Observe("test_latency_seconds", "latency", []float64{0.1, 1}, map[string]string{"route": "/a"}, 0.05)
	r.Observe("test_latency_seconds", "latency", []float64{0.1, 1}, map[string]string{"route": "/a"}, 5)

	out := r.Exposition()
	parser := expfmt.NewTextParser(model.UTF8Validation)
	families, err := parser.TextToMetricFamilies(strings.NewReader(out))
	if err != nil {
		t.Fatalf("exposition did not parse as Prometheus text: %v\n---\n%s", err, out)
	}
	req, ok := families["test_requests_total"]
	if !ok || len(req.GetMetric()) != 1 {
		t.Fatalf("missing test_requests_total family: %v", families)
	}
	if got := req.GetMetric()[0].GetCounter().GetValue(); got != 2 {
		t.Fatalf("test_requests_total = %v, want 2", got)
	}
	if got := req.GetType().String(); got != "COUNTER" {
		t.Fatalf("test_requests_total type = %s", got)
	}
	queue, ok := families["test_queue"]
	if !ok || queue.GetMetric()[0].GetGauge().GetValue() != 3 {
		t.Fatalf("missing test_queue gauge: %v", families)
	}
	lat, ok := families["test_latency_seconds"]
	if !ok || len(lat.GetMetric()) != 1 {
		t.Fatalf("missing test_latency_seconds: %v", families)
	}
	h := lat.GetMetric()[0].GetHistogram()
	if h.GetSampleCount() != 2 || h.GetSampleSum() < 5.049 || h.GetSampleSum() > 5.051 {
		t.Fatalf("histogram count/sum = %v/%v, want 2/5.05", h.GetSampleCount(), h.GetSampleSum())
	}
	if got := h.GetBucket()[0].GetCumulativeCount(); got != 1 {
		t.Fatalf("le=0.1 bucket = %d, want 1", got)
	}
}
