// kern-api boots the control plane: config, database, migrations, bootstrap
// org/user, blobs, secrets, orchestrator and the scheduler loop, then serves HTTP.
package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"go.uber.org/zap"

	"github.com/dvorinka/kern/internal/api"
	"github.com/dvorinka/kern/internal/auth"
	"github.com/dvorinka/kern/internal/blobs"
	"github.com/dvorinka/kern/internal/config"
	"github.com/dvorinka/kern/internal/orchestrator"
	"github.com/dvorinka/kern/internal/secrets"
	"github.com/dvorinka/kern/internal/settings"
	"github.com/dvorinka/kern/internal/store"
	"github.com/dvorinka/kern/internal/telemetry"
	"github.com/dvorinka/kern/internal/version"
	"github.com/dvorinka/kern/internal/workflows"
)

func main() {
	if code := run(); code != 0 {
		os.Exit(code)
	}
}

func run() int {
	cfg, err := config.Load()
	if err != nil {
		fmt.Fprintln(os.Stderr, "kern-api: config:", err)
		return 2
	}
	log, err := telemetry.NewLogger(cfg.Env, "api")
	if err != nil {
		fmt.Fprintln(os.Stderr, "kern-api: logger:", err)
		return 2
	}
	defer log.Sync()

	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()

	if shutdown, err := telemetry.InitTracing(ctx, "kern-api"); err != nil {
		log.Error("otel init failed", zap.Error(err))
	} else if shutdown != nil {
		defer func() {
			shCtx, shCancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer shCancel()
			_ = shutdown(shCtx)
		}()
	}

	flushSentry := telemetry.InitSentry(log, cfg.Env, version.Version)
	defer flushSentry()

	st, err := store.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		log.Error("database unavailable", zap.String("dsn", redact(cfg.DatabaseURL)), zap.Error(err))
		return 1
	}
	defer st.Close()

	if err := st.Migrate(ctx, cfg.DatabaseURL); err != nil {
		log.Error("migrations failed", zap.Error(err))
		return 1
	}

	hash, err := auth.HashPassword(cfg.BootstrapPass)
	if err != nil {
		log.Error("bootstrap password", zap.Error(err))
		return 1
	}
	if _, err := st.Bootstrap(ctx, cfg.BootstrapOrg, cfg.BootstrapOrg,
		cfg.BootstrapEmail, "Admin", hash); err != nil {
		log.Error("bootstrap org", zap.String("org", cfg.BootstrapOrg), zap.Error(err))
		return 1
	}

	cipher, err := secrets.NewWithFallback(cfg.SecretKey, cfg.SecretKeyPrevious)
	if err != nil {
		log.Error("secret cipher", zap.Error(err))
		return 1
	}

	// Apply persisted runtime setting overrides on top of ENV before building
	// blob store, compiler, orchestrator, and HTTP server.
	if persisted, err := st.ListInstanceSettings(ctx); err != nil {
		log.Error("load instance settings", zap.Error(err))
		return 1
	} else if len(persisted) > 0 {
		overrides := make(map[string]string, len(persisted))
		for _, row := range persisted {
			if row.IsSecret {
				plain, derr := cipher.DecryptAAD(row.Ciphertext, row.Nonce, "instance_setting|"+row.Key)
				if derr != nil {
					log.Warn("instance setting decrypt failed; skipping override",
						zap.String("key", row.Key), zap.Error(derr))
					continue
				}
				overrides[row.Key] = plain
			} else {
				overrides[row.Key] = row.Value
			}
		}
		if err := settings.ApplyToConfig(cfg, overrides); err != nil {
			log.Error("apply instance settings", zap.Error(err))
			return 1
		}
		log.Info("applied persisted instance settings", zap.Int("count", len(overrides)))
	}

	var blobStore blobs.Store
	if cfg.BlobS3.Bucket != "" {
		blobStore, err = blobs.NewS3(blobs.S3Config{
			Endpoint: cfg.BlobS3.Endpoint, Region: cfg.BlobS3.Region,
			Bucket: cfg.BlobS3.Bucket, Prefix: cfg.BlobS3.Prefix,
			AccessKey: cfg.BlobS3.AccessKey, SecretKey: cfg.BlobS3.SecretKey,
			Secure: cfg.BlobS3.Secure, PathStyle: cfg.BlobS3.PathStyle,
		})
	} else {
		blobStore, err = blobs.NewFilesystem(cfg.BlobDir)
	}
	if err != nil {
		log.Error("blob store", zap.String("dir", cfg.BlobDir), zap.Error(err))
		return 1
	}

	compiler := workflows.Compiler{
		DefaultImage: cfg.DefaultImage,
		LabelImages:  map[string]string{"ubuntu-latest": cfg.DefaultImage, "ubuntu-24.04": cfg.DefaultImage},
	}
	orch := orchestrator.New(st, log, compiler)
	orch.MaxAttempts = cfg.MaxJobAttempts
	orch.CacheMaxAge = cfg.CacheMaxAge
	orch.CacheProjectMaxBytes = cfg.CacheProjectMaxBytes
	orch.BlobMinFreePercent = cfg.BlobMinFreePercent
	orch.SourceRetention = cfg.SourceRetention
	orch.LogRetention = cfg.LogRetention
	orch.WebhookRetention = cfg.WebhookRetention
	orch.WebhookIgnoredRetention = cfg.WebhookIgnoredRetention
	orch.WebhookProcessedPayloadTTL = cfg.WebhookProcessedPayloadTTL
	orch.AuditRetention = cfg.AuditRetention
	orch.NotifyRetention = cfg.NotifyRetention
	orch.WorkflowVersionRetention = cfg.WorkflowVersionRetention
	orch.TestResultsRetention = cfg.TestResultsRetention
	orch.StepSpecRetention = cfg.StepSpecRetention
	orch.CASRetention = cfg.CASRetention
	orch.CASProjectMaxBytes = cfg.CASProjectMaxBytes
	orch.UnmatchedJobTTL = cfg.UnmatchedJobTTL
	orch.OrgMaxRunsPerHour = cfg.OrgMaxRunsPerHour
	orch.Blobs = blobStore
	srv := api.New(cfg, st, orch, blobStore, cipher, log)
	orch.NotifySweep = srv.DeliverNotifyBatch
	orch.RunnerOffline = srv.NotifyRunnersOffline

	// The scheduler advances gated runs between job completions.
	go schedulerLoop(ctx, cfg, orch, log)

	httpServer := &http.Server{Addr: cfg.HTTPAddr, Handler: srv.Engine, ReadHeaderTimeout: 10 * time.Second}
	errCh := make(chan error, 1)
	go func() {
		log.Info("kern api listening", zap.String("addr", cfg.HTTPAddr), zap.Bool("tls", cfg.TLSCert != ""),
			zap.String("env", cfg.Env), zap.String("version", version.Version))
		if serveErr := listenAndServe(httpServer, cfg); serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
			errCh <- serveErr
		}
	}()

	select {
	case <-ctx.Done():
	case err := <-errCh:
		cancel()
		log.Error("http server failed", zap.Error(err))
		return 1
	}
	srv.ClosePreviews()
	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer shutdownCancel()
	_ = httpServer.Shutdown(shutdownCtx)
	return 0
}

// listenAndServe serves HTTP by default and switches to native TLS only when
// both KERN_TLS_CERT and KERN_TLS_KEY are configured.
func listenAndServe(httpServer *http.Server, cfg *config.Config) error {
	if (cfg.TLSCert == "") != (cfg.TLSKey == "") {
		return fmt.Errorf("KERN_TLS_CERT and KERN_TLS_KEY must be set together")
	}
	if cfg.TLSCert != "" {
		return httpServer.ListenAndServeTLS(cfg.TLSCert, cfg.TLSKey)
	}
	return httpServer.ListenAndServe()
}

func schedulerLoop(ctx context.Context, cfg *config.Config, orch *orchestrator.Orchestrator, log *zap.Logger) {
	ticker := time.NewTicker(cfg.SchedulerTick)
	defer ticker.Stop()
	wake := orch.WakeTick()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			// Tick creates independent per-phase deadlines (critical, cron,
			// maintenance, notifications) derived from the loop's root ctx.
			orch.Tick(ctx)
		case <-wake:
			// Coalesce bursts of starts/approvals/completions into one tick.
			t := time.NewTimer(25 * time.Millisecond)
			select {
			case <-ctx.Done():
				t.Stop()
				return
			case <-t.C:
			}
			orch.Tick(ctx)
		}
	}
}

// redact strips credentials from a DSN before it reaches the log.
func redact(dsn string) string {
	pre, rest, ok := strings.Cut(dsn, "://")
	if !ok {
		return dsn
	}
	body, host, cut := strings.Cut(rest, "@")
	if !cut {
		return dsn
	}
	user, _, _ := strings.Cut(body, ":")
	return pre + "://" + user + ":*@" + host
}
