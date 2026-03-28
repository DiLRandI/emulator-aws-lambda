package main

import (
	"context"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"emulator-aws-lambda/internal/api/lambda"
	"emulator-aws-lambda/internal/auth"
	"emulator-aws-lambda/internal/backend/sam"
	"emulator-aws-lambda/internal/clock"
	"emulator-aws-lambda/internal/config"
	"emulator-aws-lambda/internal/poller/sqs"
	"emulator-aws-lambda/internal/service/eventsourcemapping"
	"emulator-aws-lambda/internal/service/functions"
	"emulator-aws-lambda/internal/service/invoke"
	sqlitestore "emulator-aws-lambda/internal/storage/sqlite"
)

func main() {
	cfg := config.Load()
	if err := cfg.Validate(); err != nil {
		panic(err)
	}

	logger := slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{
		Level: parseLogLevel(cfg.LogLevel),
	}))

	store, err := sqlitestore.Open(cfg.DataSource)
	if err != nil {
		logger.Error("failed to open storage", "error", err)
		os.Exit(1)
	}
	defer store.Close()

	ctx := context.Background()
	if err := store.Init(ctx); err != nil {
		logger.Error("failed to initialize storage", "error", err)
		os.Exit(1)
	}

	registry := auth.NewRegistry(cfg.AccountID, auth.Credential{
		AccessKeyID:     cfg.DefaultAccessKeyID,
		SecretAccessKey: cfg.DefaultSecretAccessKey,
		SessionToken:    cfg.DefaultSessionToken,
		AccountID:       cfg.AccountID,
	})
	if err := registry.LoadFile(cfg.CredentialsFile); err != nil {
		logger.Error("failed to load credentials", "error", err)
		os.Exit(1)
	}

	functionService := functions.New(store)
	discovered, err := config.LoadDiscoveredFunctions(cfg)
	if err != nil {
		logger.Error("failed to load function definitions", "error", err)
		os.Exit(1)
	}
	if len(discovered) > 0 {
		if err := functionService.SyncDiscovered(ctx, discovered); err != nil {
			logger.Error("failed to sync discovered functions", "error", err)
			os.Exit(1)
		}
	}

	backend := sam.New(cfg.SAMEndpoint, cfg.SAMReadinessPath)
	invokeService := invoke.New(functionService, backend)
	pollerManager, err := sqs.NewManager(cfg, store, functionService, invokeService, logger)
	if err != nil {
		logger.Error("failed to initialize SQS poller manager", "error", err)
		os.Exit(1)
	}
	if err := pollerManager.Start(ctx); err != nil {
		logger.Error("failed to start SQS poller manager", "error", err)
		os.Exit(1)
	}
	defer pollerManager.Close()

	mappingService, err := eventsourcemapping.New(cfg, store, functionService, pollerManager)
	if err != nil {
		logger.Error("failed to initialize event source mapping service", "error", err)
		os.Exit(1)
	}

	server := &http.Server{
		Addr: cfg.ListenAddr,
		Handler: lambda.Server{
			Auth:      auth.NewService(cfg.AuthMode, clock.RealClock{}, registry, cfg.AllowedRegions, cfg.Region, cfg.AccountID),
			Backend:   backend,
			Functions: functionService,
			Invoke:    invokeService,
			Mappings:  mappingService,
			Store:     store,
			Logger:    logger,
		},
		ReadTimeout:       30 * time.Second,
		ReadHeaderTimeout: 5 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       60 * time.Second,
	}

	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGINT, syscall.SIGTERM)
	go func() {
		<-stop
		pollerManager.Close()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = server.Shutdown(shutdownCtx)
	}()

	logger.Info("starting lambdad", "listen_addr", cfg.ListenAddr, "public_base_url", cfg.PublicBaseURL, "region", cfg.Region, "sam_endpoint", cfg.SAMEndpoint, "sqs_endpoint", cfg.SQSEndpoint)
	if err := server.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		logger.Error("server stopped with error", "error", err)
		os.Exit(1)
	}
}

func parseLogLevel(raw string) slog.Level {
	switch strings.ToUpper(raw) {
	case "DEBUG":
		return slog.LevelDebug
	case "WARN":
		return slog.LevelWarn
	case "ERROR":
		return slog.LevelError
	default:
		return slog.LevelInfo
	}
}
