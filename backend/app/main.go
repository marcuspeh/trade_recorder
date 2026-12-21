// Command trade_tracker is the Trade Tracker backend service.
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/marcuspeh/trade_recorder/backend/app/api"
	"github.com/marcuspeh/trade_recorder/backend/app/clients"
	"github.com/marcuspeh/trade_recorder/backend/app/config"
	"github.com/marcuspeh/trade_recorder/backend/app/database"
	"github.com/marcuspeh/trade_recorder/backend/app/database/repositories"
	"github.com/marcuspeh/trade_recorder/backend/app/middleware"
	"github.com/marcuspeh/trade_recorder/backend/app/services"
)

const shutdownTimeout = 10 * time.Second

func main() {
	if err := run(); err != nil {
		slog.Error("trade tracker failed", "err", err)
		os.Exit(1)
	}
}

func run() error {
	settings, err := config.Load()
	if err != nil {
		return fmt.Errorf("load settings: %w", err)
	}
	logger := setupLogging(settings)
	defer func() {
		if err := shutdownLogging(); err != nil {
			logger.Warn("logging shutdown failed", "err", err)
		}
	}()

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	db, err := database.Open(ctx, settings)
	if err != nil {
		return err
	}
	defer func() {
		if err := db.Close(); err != nil {
			logger.Warn("database close failed", "err", err)
		}
	}()

	store := services.NewStore(db)
	idempotencyStore := middleware.NewRepoIdempotencyStore(repositories.NewIdempotencyRepo(db))

	mds := clients.NewMDSSource(settings.MarketDataURL)
	valuation, market := services.NewCachedValuationService(db, mds, services.ValuationServiceConfig{Logger: logger})
	// Every ledger/cash-flow mutation runs the synchronous valuation recompute
	// after commit and assigns calendar-aware §6.1 effective dates through the
	// shared market cache (the same CachedSource the valuation service uses).
	ledger := services.NewLedgerService(store, services.Config{
		Trigger:  valuation,
		Calendar: market,
		Logger:   logger,
	})
	analytics := services.NewAnalyticsService(services.NewSQLAnalyticsStore(db), services.AnalyticsServiceConfig{
		Calendar: market,
		Logger:   logger,
	})
	scheduler, err := services.NewValuationScheduler(services.ValuationSchedulerConfig{
		Valuator:      valuation,
		Calendar:      market,
		ValuationTime: settings.ValuationTime,
		RetryInterval: settings.RetryInterval,
		Logger:        logger,
	})
	if err != nil {
		return fmt.Errorf("configure valuation scheduler: %w", err)
	}

	router := api.NewRouter(api.Deps{
		Service:     ledger,
		Analytics:   analytics,
		LastSession: valuation,
		DB:          db,
		Logger:      logger,
		Idempotency: idempotencyStore,
	})

	srv := &http.Server{
		Handler:           router,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      60 * time.Second,
		IdleTimeout:       120 * time.Second,
	}

	addr := fmt.Sprintf(":%d", settings.Port)
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return fmt.Errorf("listen on %s: %w", addr, err)
	}

	serveErr := make(chan error, 1)
	go func() {
		serveErr <- srv.Serve(ln)
	}()

	schedulerDone := make(chan struct{})
	go func() {
		defer close(schedulerDone)
		scheduler.Run(ctx)
	}()
	// Stop the scheduler and wait for any in-flight job before the deferred
	// db.Close and logging shutdown run (defers are LIFO).
	defer func() {
		scheduler.Stop()
		select {
		case <-schedulerDone:
		case <-time.After(shutdownTimeout):
			logger.Warn("valuation scheduler did not stop before shutdown timeout")
		}
	}()
	logger.Info("trade tracker started", "addr", ln.Addr().String())

	select {
	case err := <-serveErr:
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			return fmt.Errorf("http server: %w", err)
		}
		return nil
	case <-ctx.Done():
		logger.Info("shutdown signal received")
	}

	scheduler.Stop()
	shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		logger.Error("graceful shutdown failed; forcing close", "err", err)
		_ = srv.Close()
	}
	logger.Info("trade tracker stopped")
	return nil
}
