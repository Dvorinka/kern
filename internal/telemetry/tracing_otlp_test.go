package telemetry

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	coltracepb "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	"google.golang.org/protobuf/proto"
)

// TestInitTracingExportsOTLPProtobuf starts a stub OTLP/HTTP collector and
// verifies a span is exported as a valid protobuf ExportTraceServiceRequest
// with the pinned service.name resource attribute and HTTP 200 handling.
func TestInitTracingExportsOTLPProtobuf(t *testing.T) {
	var mu sync.Mutex
	var received []byte
	var path string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		received = body
		path = r.URL.Path
		mu.Unlock()
		w.Header().Set("Content-Type", "application/x-protobuf")
		out, _ := proto.Marshal(&coltracepb.ExportTraceServiceResponse{})
		_, _ = w.Write(out)
	}))
	defer srv.Close()

	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", srv.URL)
	t.Setenv("OTEL_EXPORTER_OTLP_PROTOCOL", "http/protobuf")
	t.Setenv("OTEL_EXPORTER_OTLP_TRACES_ENDPOINT", "")
	t.Setenv("OTEL_BSP_SCHEDULE_DELAY", "20")

	ctx := context.Background()
	shutdown, err := InitTracing(ctx, "kern-test")
	if err != nil {
		t.Fatalf("InitTracing: %v", err)
	}
	if shutdown == nil {
		t.Fatal("InitTracing returned nil shutdown with endpoint configured")
	}
	_, span := StartSpan(ctx, "smoke.span")
	span.End()
	shutCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := shutdown(shutCtx); err != nil {
		t.Fatalf("shutdown: %v", err)
	}

	mu.Lock()
	body := append([]byte(nil), received...)
	reqPath := path
	mu.Unlock()
	if reqPath != "/v1/traces" {
		t.Fatalf("collector path = %q, want /v1/traces", reqPath)
	}
	if len(body) == 0 {
		t.Fatal("collector received no payload")
	}
	var req coltracepb.ExportTraceServiceRequest
	if err := proto.Unmarshal(body, &req); err != nil {
		t.Fatalf("payload is not a valid OTLP ExportTraceServiceRequest: %v", err)
	}
	if len(req.ResourceSpans) == 0 {
		t.Fatal("payload has no resource spans")
	}
	foundService, foundSpan := false, false
	for _, rs := range req.ResourceSpans {
		for _, kv := range rs.Resource.GetAttributes() {
			if kv.GetKey() == "service.name" && kv.GetValue().GetStringValue() == "kern-test" {
				foundService = true
			}
		}
		for _, ss := range rs.ScopeSpans {
			for _, sp := range ss.Spans {
				if sp.GetName() == "smoke.span" {
					foundSpan = true
				}
			}
		}
	}
	if !foundService {
		t.Error("exported resource missing service.name=kern-test")
	}
	if !foundSpan {
		t.Error("exported span smoke.span missing")
	}
}

func TestInitTracingRejectsUnsupportedProtocol(t *testing.T) {
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "http://127.0.0.1:1")
	t.Setenv("OTEL_EXPORTER_OTLP_PROTOCOL", "grpc")
	if _, err := InitTracing(context.Background(), "kern-test"); err == nil {
		t.Fatal("expected error for unsupported OTEL_EXPORTER_OTLP_PROTOCOL=grpc")
	}
}

func TestTraceparentRoundTrip(t *testing.T) {
	const tp = "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01"
	prev := otel.GetTracerProvider()
	otel.SetTracerProvider(sdktrace.NewTracerProvider())
	defer otel.SetTracerProvider(prev)
	otel.SetTextMapPropagator(propagation.TraceContext{})

	ctx := ExtractTraceparent(context.Background(), tp)
	if got := TraceparentFromContext(ctx); got != tp {
		t.Fatalf("traceparent = %q, want parent span preserved", got)
	}
	childCtx, span := StartSpan(ctx, "child")
	defer span.End()
	child := TraceparentFromContext(childCtx)
	sc := span.SpanContext()
	if !sc.IsValid() {
		t.Fatal("child span context invalid")
	}
	if got, want := sc.TraceID().String(), "4bf92f3577b34da6a3ce929d0e0e4736"; got != want {
		t.Fatalf("child trace id = %s, want %s", got, want)
	}
	if child == tp {
		t.Fatal("child traceparent must carry a fresh span id")
	}
}

func TestExtractTraceparentEmptyIsNoop(t *testing.T) {
	ctx := context.Background()
	if got := ExtractTraceparent(ctx, "  "); got != ctx {
		t.Fatal("empty traceparent should return ctx unchanged")
	}
	if got := TraceparentFromContext(ctx); got != "" {
		t.Fatalf("traceparent without span = %q", got)
	}
}
