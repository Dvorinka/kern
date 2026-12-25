package telemetry

// OpenTelemetry tracing, opt-in via the standard OTEL_EXPORTER_OTLP_ENDPOINT
// (or OTEL_EXPORTER_OTLP_TRACES_ENDPOINT) environment variable. When unset the
// global tracer stays a no-op and the otelgin/otelpgx instrumentation costs
// nothing (#374). OTLP over HTTP keeps the gRPC stack out of the binary.
//
// Wire compatibility with collectors (R7.4):
//   - semantic conventions are pinned to semconv/v1.45.0 so the emitted
//     resource schema_url matches the SDK rather than drifting between builds;
//   - OTEL_EXPORTER_OTLP_PROTOCOL defaults to http/protobuf (the only
//     protocol KERN exports); an explicit unsupported value fails loudly
//     instead of silently sending a schema the collector rejects;
//   - batching knobs honor the standard OTEL_BSP_* variables with bounded
//     defaults so a slow collector never stalls job shutdown.

import (
	"context"
	"fmt"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	semconv "go.opentelemetry.io/otel/semconv/v1.45.0"
	"go.opentelemetry.io/otel/trace"
)

type rateLimitedErrorHandler struct {
	mu         sync.Mutex
	interval   time.Duration
	last       time.Time
	suppressed int
	emit       func(string)
	now        func() time.Time
}

func newRateLimitedErrorHandler(interval time.Duration, emit func(string)) *rateLimitedErrorHandler {
	return &rateLimitedErrorHandler{
		interval: interval,
		emit:     emit,
		now:      time.Now,
	}
}

func (h *rateLimitedErrorHandler) Handle(err error) {
	if err == nil {
		return
	}
	h.mu.Lock()
	now := h.now()
	if !h.last.IsZero() && now.Sub(h.last) < h.interval {
		h.suppressed++
		h.mu.Unlock()
		return
	}
	sup := h.suppressed
	h.suppressed = 0
	h.last = now
	h.mu.Unlock()
	if sup > 0 {
		h.emit(fmt.Sprintf("otel: %v (suppressed %d similar errors in the last %s)", err, sup, h.interval))
		return
	}
	h.emit(fmt.Sprintf("otel: %v", err))
}

// tracingEnabled reports whether an OTLP/HTTP endpoint is configured.
func tracingEnabled() bool {
	return strings.TrimSpace(os.Getenv("OTEL_EXPORTER_OTLP_ENDPOINT")) != "" ||
		strings.TrimSpace(os.Getenv("OTEL_EXPORTER_OTLP_TRACES_ENDPOINT")) != ""
}

// envMillis parses an OpenTelemetry millisecond duration env var. Invalid or
// non-positive values fall back to def.
func envMillis(name string, def time.Duration) time.Duration {
	raw := strings.TrimSpace(os.Getenv(name))
	if raw == "" {
		return def
	}
	ms, err := strconv.Atoi(raw)
	if err != nil || ms <= 0 {
		return def
	}
	return time.Duration(ms) * time.Millisecond
}

func envInt(name string, def int) int {
	raw := strings.TrimSpace(os.Getenv(name))
	if raw == "" {
		return def
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n <= 0 {
		return def
	}
	return n
}

func otlpProtocol() (string, error) {
	raw := strings.TrimSpace(os.Getenv("OTEL_EXPORTER_OTLP_PROTOCOL"))
	if raw == "" {
		return "http/protobuf", nil
	}
	switch raw {
	case "http/protobuf":
		return raw, nil
	default:
		return "", fmt.Errorf("unsupported OTEL_EXPORTER_OTLP_PROTOCOL %q: kern exports http/protobuf", raw)
	}
}

// InitTracing installs the global TracerProvider and W3C trace-context
// propagator when an OTLP endpoint is configured. The returned shutdown
// flushes the batcher; it is nil-safe.
func InitTracing(ctx context.Context, serviceName string) (func(context.Context) error, error) {
	// Install the W3C TraceContext propagator unconditionally: traceparent
	// extraction/injection is a no-op without a live provider but works
	// immediately once a provider is installed.
	otel.SetTextMapPropagator(propagation.NewCompositeTextMapPropagator(
		propagation.TraceContext{}, propagation.Baggage{},
	))
	if !tracingEnabled() {
		return nil, nil
	}
	if _, err := otlpProtocol(); err != nil {
		return nil, err
	}
	otel.SetErrorHandler(newRateLimitedErrorHandler(5*time.Minute, func(msg string) {
		fmt.Fprintln(os.Stderr, msg)
	}))
	exp, err := otlptracehttp.New(ctx)
	if err != nil {
		return nil, err
	}
	res := resource.NewWithAttributes(
		semconv.SchemaURL,
		semconv.ServiceName(serviceName),
	)
	// OTEL_RESOURCE_ATTRIBUTES extends (never overrides service.name) the
	// pinned resource when operators tag deployments.
	if attrs, aerr := resource.New(ctx, resource.WithFromEnv()); aerr == nil {
		if merged, merr := resource.Merge(res, attrs); merr == nil {
			res = merged
		}
	}
	tp := sdktrace.NewTracerProvider(
		sdktrace.WithResource(res),
		sdktrace.WithBatcher(exp,
			sdktrace.WithBatchTimeout(envMillis("OTEL_BSP_SCHEDULE_DELAY", 5*time.Second)),
			sdktrace.WithExportTimeout(envMillis("OTEL_BSP_EXPORT_TIMEOUT", 30*time.Second)),
			sdktrace.WithMaxExportBatchSize(envInt("OTEL_BSP_MAX_EXPORT_BATCH_SIZE", 512)),
			sdktrace.WithMaxQueueSize(envInt("OTEL_BSP_MAX_QUEUE_SIZE", 2048)),
		),
	)
	otel.SetTracerProvider(tp)
	return tp.Shutdown, nil
}

// TraceparentFromContext renders the W3C traceparent header for the active
// span in ctx, or "" when no valid span context is present.
func TraceparentFromContext(ctx context.Context) string {
	sc := trace.SpanContextFromContext(ctx)
	if !sc.IsValid() {
		return ""
	}
	return fmt.Sprintf("00-%s-%s-%02x", sc.TraceID().String(), sc.SpanID().String(), byte(sc.TraceFlags()))
}

// ExtractTraceparent seeds ctx with the remote span context carried by a W3C
// traceparent string. Invalid or empty inputs return ctx unchanged.
func ExtractTraceparent(ctx context.Context, traceparent string) context.Context {
	traceparent = strings.TrimSpace(traceparent)
	if traceparent == "" {
		return ctx
	}
	return propagation.TraceContext{}.Extract(ctx, propagation.MapCarrier{"traceparent": traceparent})
}

// StartSpan starts a child span from ctx using the global tracer provider.
// With no provider installed this returns a no-op span.
func StartSpan(ctx context.Context, name string, attrs ...attribute.KeyValue) (context.Context, trace.Span) {
	return otel.Tracer("github.com/dvorinka/kern").Start(ctx, name, trace.WithAttributes(attrs...))
}
