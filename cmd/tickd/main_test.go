package main

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"testing"
	"time"

	"tickd/internal/alert"
	"tickd/internal/clock"
	"tickd/internal/config"
	"tickd/internal/failurepool"
	"tickd/internal/runner"
	"tickd/internal/runstate"
	"tickd/internal/scheduler"
	"tickd/internal/store"
)

func TestShutdownStopsComponentsWithinBudget(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	dir := t.TempDir()
	st, err := store.Open(ctx, dir+"/tickd.db", []byte("01234567890123456789012345678901"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	cfg := config.Config{
		WorkDir:         dir + "/work",
		LogDir:          dir + "/logs",
		CheckinDir:      dir + "/checkins",
		MaxWorkers:      1,
		MaxQueue:        10,
		ShutdownTimeout: 2 * time.Second,
		AlertTimeout:    time.Second,
	}
	state := runstate.New()
	alerts := alert.New(cfg, logger, nil)
	alerts.Start(ctx)
	run := runner.New(st, cfg, clock.System{}, logger, nil, alerts, state, nil)
	sched := scheduler.New(st, cfg, clock.System{}, logger, nil, run.Wake)
	go sched.Run(ctx)
	go run.Run(ctx)
	cancel()

	maintenanceDone := make(chan struct{})
	close(maintenanceDone)
	server := &http.Server{Handler: http.NotFoundHandler()}
	digest, err := failurepool.NewDigestWorker(st, config.Config{}, clock.System{}, logger, nil, alerts, nil)
	if err != nil {
		t.Fatal(err)
	}
	digest.Start(ctx)
	start := time.Now()
	if !shutdown(server, run, sched, alerts, digest, state, maintenanceDone, st, cfg, logger) {
		t.Fatal("shutdown reported components still running")
	}
	if elapsed := time.Since(start); elapsed > cfg.ShutdownTimeout+time.Second {
		t.Fatalf("shutdown took %s, expected within budget %s", elapsed, cfg.ShutdownTimeout)
	}
	if !state.ShuttingDown() {
		t.Fatal("shutdown did not mark run state as shutting down")
	}
}

func TestShutdownWaitsForDigestWorker(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	dir := t.TempDir()
	st, err := store.Open(ctx, dir+"/tickd.db", []byte("01234567890123456789012345678901"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	cfg := config.Config{
		WorkDir:         dir + "/work",
		LogDir:          dir + "/logs",
		CheckinDir:      dir + "/checkins",
		MaxWorkers:      1,
		MaxQueue:        10,
		ShutdownTimeout: 2 * time.Second,
		AlertTimeout:    time.Second,
	}
	state := runstate.New()
	alerts := alert.New(cfg, logger, nil)
	alerts.Start(ctx)
	run := runner.New(st, cfg, clock.System{}, logger, nil, alerts, state, nil)
	sched := scheduler.New(st, cfg, clock.System{}, logger, nil, run.Wake)
	go sched.Run(ctx)
	go run.Run(ctx)
	digest, err := failurepool.NewDigestWorker(st, config.Config{}, clock.System{}, logger, nil, alerts, nil)
	if err != nil {
		t.Fatal(err)
	}
	digest.Start(ctx)
	cancel()
	maintenanceDone := make(chan struct{})
	close(maintenanceDone)
	start := time.Now()
	if !shutdown(&http.Server{Handler: http.NotFoundHandler()}, run, sched, alerts, digest, state, maintenanceDone, st, cfg, logger) {
		t.Fatal("shutdown reported digest worker still running")
	}
	if elapsed := time.Since(start); elapsed > cfg.ShutdownTimeout+time.Second {
		t.Fatalf("shutdown took %s, expected within budget %s", elapsed, cfg.ShutdownTimeout)
	}
	if !digest.Wait(ctx) {
		t.Fatal("digest worker should be stopped")
	}
}
