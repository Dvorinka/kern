package telemetry

// OpenTelemetry tracing, opt-in via the standard OTEL_EXPORTER_OTLP_ENDPOINT
// environment variable. When unset the global tracer stays a no-op and the
// otelgin/otelpgx instrumentation costs nothing (#374). OTLP over HTTP keeps
// the gRPC stack out of the binary.

import (
	"context"
	"fmt"
	"os"
	"sync"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	semconv "go.opentelemetry.io/otel/semconv/v1.26.0"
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

// InitTracing installs the global TracerProvider when an OTLP endpoint is
// configured. The returned shutdown flushes the batcher; it is nil-safe.
func InitTracing(ctx context.Context, serviceName string) (func(context.Context) error, error) {
	if os.Getenv("OTEL_EXPORTER_OTLP_ENDPOINT") == "" {
		return nil, nil
	}
	otel.SetErrorHandler(newRateLimitedErrorHandler(5*time.Minute, func(msg string) {
		fmt.Fprintln(os.Stderr, msg)
	}))
	exp, err := otlptracehttp.New(ctx) // endpoint and headers come from the env
	if err != nil {
		return nil, err
	}
	tp := sdktrace.NewTracerProvider(
		sdktrace.WithBatcher(exp),
		sdktrace.WithResource(resource.NewWithAttributes(
			semconv.SchemaURL,
			semconv.ServiceName(serviceName),
		)),
	)
	otel.SetTracerProvider(tp)
	return tp.Shutdown, nil
}
