package telemetry

// Error reporting to the self-hosted Rustrak instance (Sentry protocol).
// Errors go to Rustrak, traces go to Maple: one signal, one backend. SENTRY_DSN
// unset keeps the SDK a no-op, matching the tracing gate above.

import (
	"os"
	"time"

	"github.com/getsentry/sentry-go"
	"go.uber.org/zap"
)

// InitSentry installs the global Sentry hub when SENTRY_DSN is set and returns
// the flush function the process should defer. It never fails the boot: a
// broken error reporter must not take the control plane down.
func InitSentry(log *zap.Logger, env, release string) func() {
	dsn := os.Getenv("SENTRY_DSN")
	if dsn == "" {
		return func() {}
	}
	if err := sentry.Init(sentry.ClientOptions{
		Dsn:              dsn,
		Environment:      env,
		Release:          release,
		SendDefaultPII:   false,
		AttachStacktrace: true,
	}); err != nil {
		log.Error("sentry init failed; error reporting disabled", zap.Error(err))
		return func() {}
	}
	return func() { sentry.Flush(3 * time.Second) }
}
