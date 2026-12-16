package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/gin-gonic/gin"
	"golang.org/x/sys/unix"

	"tickd/internal/alert"
	"tickd/internal/auth"
	"tickd/internal/clock"
	"tickd/internal/config"
	"tickd/internal/httpapi"
	"tickd/internal/instance"
	"tickd/internal/metrics"
	"tickd/internal/runner"
	"tickd/internal/runstate"
	"tickd/internal/scheduler"
	"tickd/internal/service"
	"tickd/internal/store"
)

var version = "dev"

func main() {
	if err := run(); err != nil {
		slog.Error("tickd exited with error", "error", err)
		os.Exit(1)
	}
}

func run() error {
	cfg, err := config.Load()
	if err != nil {
		return fmt.Errorf("load config: %w", err)
	}
	logger := newLogger(cfg)
	slog.SetDefault(logger)
	gin.SetMode(gin.ReleaseMode)
	clearSecretEnv()
	hardenProcess(logger)

	if err := ensureDirectory(cfg.LogDir); err != nil {
		return err
	}
	if err := ensureDirectory(cfg.WorkDir); err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	lock, err := instance.Acquire(cfg.DBPath + ".lock")
	if err != nil {
		return fmt.Errorf("acquire instance lock: %w", err)
	}
	defer lock.Close()

	st, err := store.Open(ctx, cfg.DBPath, cfg.SecretKey)
	if err != nil {
		return fmt.Errorf("open store: %w", err)
	}
	cfg.SecretKey = nil
	defer func() {
		if st != nil {
			_ = st.Close()
		}
	}()

	credentials := auth.NewManager(st, clock.System{})
	syncResult, err := credentials.Sync(ctx, cfg)
	if err != nil {
		return fmt.Errorf("sync web credentials: %w", err)
	}
	// The raw bootstrap passwords are only needed during Sync.
	cfg.AdminBootstrapPassword = ""
	cfg.OperatorBootstrapPassword = ""
	for _, role := range syncResult.Seeded {
		logger.Info("web credential initialized; password change required on first login", "role", role)
	}
	for _, role := range syncResult.Reset {
		logger.Warn("web credential reset from environment; password change required", "role", role)
	}
	for _, role := range syncResult.UsernameUpdated {
		logger.Info("web credential username updated from environment", "role", role)
	}
	for _, role := range syncResult.Disabled {
		logger.Warn("web credential disabled because environment password is unset", "role", role)
	}
	passwordLogin, err := credentials.HasUsers(ctx)
	if err != nil {
		return fmt.Errorf("check web credentials: %w", err)
	}

	m := metrics.New(st, logger)
	state := runstate.New()
	alerts := alert.New(cfg, logger, m)
	svc := service.New(st, cfg, clock.System{}, logger, m, state, alerts)
	alerts.SetResultHandler(svc.RecordAlertOutcome)
	if err := svc.ConfigureAlerts(ctx); err != nil {
		return fmt.Errorf("configure alerts: %w", err)
	}
	alerts.Start(ctx)
	run := runner.New(st, cfg, clock.System{}, logger, m, alerts, state, nil)
	sched := scheduler.New(st, cfg, clock.System{}, logger, m, run.Wake)
	svc.SetWake(func() {
		run.Wake()
		sched.Wake()
	})

	recovered, err := svc.RecoverInterrupted(ctx)
	if err != nil {
		return fmt.Errorf("recover interrupted runs: %w", err)
	}
	if recovered > 0 {
		logger.Warn("recovered runs left by a previous process", "count", recovered)
	}
	if err := svc.CleanupOrphanLogs(ctx); err != nil {
		logger.Warn("cleanup orphan logs failed", "error", err)
	}
	if _, err := svc.Purge(ctx); err != nil {
		logger.Warn("initial run retention failed", "error", err)
	}
	maintenanceDone := make(chan struct{})
	go func() {
		defer close(maintenanceDone)
		maintenanceLoop(ctx, svc, logger)
	}()
	go sched.Run(ctx)
	go run.Run(ctx)

	ready := func(ctx context.Context) error {
		if state.ShuttingDown() {
			return errors.New("shutting down")
		}
		if err := st.Ping(ctx); err != nil {
			return err
		}
		if !sched.Ready(time.Now()) {
			return errors.New("scheduler has not completed a tick")
		}
		return nil
	}
	router := httpapi.NewRouter(cfg, svc, credentials, m, logger, ready, state.ShuttingDown)
	server := &http.Server{
		Addr:              cfg.HTTPAddr,
		Handler:           router,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       120 * time.Second,
		MaxHeaderBytes:    64 << 10,
	}

	serverErr := make(chan error, 1)
	go func() {
		logger.Info("tickd started",
			"version", version,
			"http_addr", cfg.HTTPAddr,
			"db_path", cfg.DBPath,
			"log_dir", cfg.LogDir,
			"work_dir", cfg.WorkDir,
			"max_workers", cfg.MaxWorkers,
			"password_login", passwordLogin,
			"alerting", alerts.Enabled())
		if err := server.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			serverErr <- err
		}
	}()

	select {
	case err := <-serverErr:
		stop()
		allStopped := shutdown(server, run, sched, state, st, cfg, logger)
		waitMaintenance(maintenanceDone, logger)
		if allStopped {
			if closeErr := st.Close(); closeErr != nil {
				logger.Error("close store", "error", closeErr)
			}
		} else {
			logger.Error("workers still running; leaving database open until process exit")
		}
		st = nil
		return fmt.Errorf("http server: %w", err)
	case <-ctx.Done():
		// Restore default signal handling so a second SIGTERM can force abort
		// a stuck shutdown.
		stop()
		logger.Info("shutting down", "timeout", cfg.ShutdownTimeout)
	}

	allStopped := shutdown(server, run, sched, state, st, cfg, logger)
	waitMaintenance(maintenanceDone, logger)
	if allStopped {
		if closeErr := st.Close(); closeErr != nil {
			logger.Error("close store", "error", closeErr)
		}
	} else {
		logger.Error("workers still running; leaving database open until process exit")
	}
	st = nil
	return nil
}

func shutdown(server *http.Server, run *runner.Runner, sched *scheduler.Scheduler, state *runstate.Manager,
	st *store.SQLiteStore, cfg config.Config, logger *slog.Logger) bool {
	// Stop accepting new API calls first. The scheduler and dispatcher already
	// stop when the signal context is canceled.
	state.SetShuttingDown(true)
	httpCtx, cancelHTTP := context.WithTimeout(context.Background(), 5*time.Second)
	_ = server.Shutdown(httpCtx)
	cancelHTTP()

	waitTimeout := cfg.ShutdownTimeout - 5*time.Second
	if waitTimeout < 5*time.Second {
		waitTimeout = 5 * time.Second
	}
	waitCtx, cancelWait := context.WithTimeout(context.Background(), waitTimeout)
	completed := run.Wait(waitCtx)
	cancelWait()
	if !completed {
		logger.Warn("workers still running; canceling", "count", state.CancelAll())
		// Shell cancellation may need SIGTERM grace plus WaitDelay before it
		// returns; give workers enough time to finish their terminal DB write.
		killCtx, cancelKill := context.WithTimeout(context.Background(), 15*time.Second)
		completed = run.Wait(killCtx)
		cancelKill()
		if completed {
			if _, err := st.MarkRunningInterrupted(context.Background(), "shutdown", time.Now().UTC()); err != nil {
				logger.Error("mark running runs interrupted", "error", err)
			}
		} else {
			logger.Error("workers did not stop after cancellation; leaving runs for startup recovery")
		}
	}
	schedCtx, cancelSched := context.WithTimeout(context.Background(), 2*time.Second)
	if !sched.Wait(schedCtx) {
		logger.Warn("scheduler did not stop within 2s")
	}
	cancelSched()
	logger.Info("shutdown complete", "workers_stopped", completed)
	return completed
}

func waitMaintenance(done <-chan struct{}, logger *slog.Logger) {
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		logger.Warn("maintenance loop did not stop within 2s")
	}
}

func maintenanceLoop(ctx context.Context, svc *service.Service, logger *slog.Logger) {
	ticker := time.NewTicker(time.Hour)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			safeMaintenance(ctx, svc, logger)
		}
	}
}

func safeMaintenance(ctx context.Context, svc *service.Service, logger *slog.Logger) {
	defer func() {
		if rec := recover(); rec != nil {
			logger.Error("maintenance panic recovered", "panic", rec)
		}
	}()
	purgeCtx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	if _, err := svc.Purge(purgeCtx); err != nil {
		logger.Error("run retention failed", "error", err)
	}
	if err := svc.CleanupOrphanLogs(purgeCtx); err != nil {
		logger.Warn("cleanup orphan logs failed", "error", err)
	}
}

func ensureDirectory(path string) error {
	if err := os.MkdirAll(path, 0o750); err != nil {
		return fmt.Errorf("create directory %s: %w", path, err)
	}
	info, err := os.Stat(path)
	if err != nil {
		return fmt.Errorf("stat directory %s: %w", path, err)
	}
	if !info.IsDir() {
		return fmt.Errorf("%s is not a directory", path)
	}
	return nil
}

func newLogger(cfg config.Config) *slog.Logger {
	options := &slog.HandlerOptions{Level: cfg.LogLevel}
	var handler slog.Handler
	if cfg.LogFormat == "json" {
		handler = slog.NewJSONHandler(os.Stdout, options)
	} else {
		handler = slog.NewTextHandler(os.Stdout, options)
	}
	return slog.New(handler)
}

// hardenProcess prevents same-UID child processes from reading tickd's
// /proc/<pid>/environ through ptrace-like access. It is best effort.
func hardenProcess(logger *slog.Logger) {
	if err := unix.Prctl(unix.PR_SET_DUMPABLE, 0, 0, 0, 0); err != nil {
		logger.Warn("disable process dumpable failed", "error", err)
	}
}

// clearSecretEnv removes secrets from the process environment after config
// has been loaded. Shell tasks get a filtered environment, and this removes
// the values from ordinary environment inspection as well.
func clearSecretEnv() {
	for _, key := range []string{
		"TICKD_SECRET_KEY", "TICKD_SECRET_KEY_FILE",
		"TICKD_ADMIN_KEY", "TICKD_ADMIN_KEY_FILE",
		"TICKD_OPERATOR_KEY", "TICKD_OPERATOR_KEY_FILE",
		"TICKD_ADMIN_PASSWORD", "TICKD_ADMIN_PASSWORD_FILE",
		"TICKD_OPERATOR_PASSWORD", "TICKD_OPERATOR_PASSWORD_FILE",
		"TICKD_ALERT_WEBHOOK_SECRET", "TICKD_ALERT_WEBHOOK_SECRET_FILE",
		"TICKD_ALERT_WEBHOOK_URL",
	} {
		_ = os.Unsetenv(key)
	}
}
