package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/UnitVectorY-Labs/ghprdashboard/internal/config"
	"github.com/UnitVectorY-Labs/ghprdashboard/internal/consumer"
	"github.com/UnitVectorY-Labs/ghprdashboard/internal/github"
	"github.com/UnitVectorY-Labs/ghprdashboard/internal/store"
	"github.com/UnitVectorY-Labs/ghprdashboard/internal/web"
)

// Version is set at build time via -ldflags "-X 'main.Version=...'".
var Version = "dev"

type runtimeOptions struct {
	Mode                    string
	ConfigPath              string
	DatabaseURL             string
	HTTPAddr                string
	Organization            string
	TrustedContributors     string
	PubSubProjectID         string
	PubSubSubscriptionID    string
	Retention               time.Duration
	GitHubAppID             int64
	GitHubAppInstallationID int64
	GitHubAppPrivateKeyPath string
	GitHubAppPrivateKey     string
	GitHubToken             string
	ShowVersion             bool
}

type storeSourceAdapter struct {
	store  *store.Store
	logger *slog.Logger
}

func (a *storeSourceAdapter) Snapshot(ctx context.Context) (*store.Snapshot, error) {
	return a.store.Snapshot(ctx)
}

func (a *storeSourceAdapter) Listen(ctx context.Context, onChange func()) {
	if err := a.store.Listen(ctx, onChange); err != nil && !errors.Is(err, context.Canceled) {
		a.logger.Warn("postgres listener stopped", "error", err.Error())
	}
}

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	slog.SetDefault(logger)

	if err := run(os.Args[1:], os.Stdout, logger); err != nil {
		logger.Error("fatal error", "error", err.Error())
		os.Exit(1)
	}
}

func parseOptions(args []string, getenv func(string) string) (runtimeOptions, error) {
	opts := runtimeOptions{
		Mode:                    strings.TrimSpace(getenv("GHPR_DASHBOARD_MODE")),
		ConfigPath:              firstNonEmpty(getenv("CONFIG_PATH"), getenv("GHPR_DASHBOARD_CONFIG")),
		DatabaseURL:             strings.TrimSpace(getenv("DATABASE_URL")),
		HTTPAddr:                firstNonEmpty(getenv("HTTP_ADDR"), ":8080"),
		Organization:            strings.TrimSpace(getenv("GHPR_DASHBOARD_ORGANIZATION")),
		TrustedContributors:     strings.TrimSpace(getenv("GHPR_DASHBOARD_TRUSTED_CONTRIBUTORS")),
		PubSubProjectID:         strings.TrimSpace(getenv("PUBSUB_PROJECT_ID")),
		PubSubSubscriptionID:    strings.TrimSpace(getenv("PUBSUB_SUBSCRIPTION_ID")),
		Retention:               7 * 24 * time.Hour,
		GitHubAppPrivateKeyPath: strings.TrimSpace(getenv("GITHUB_APP_PRIVATE_KEY_PATH")),
		GitHubAppPrivateKey:     getenv("GITHUB_APP_PRIVATE_KEY"),
		GitHubToken:             strings.TrimSpace(getenv("GITHUB_TOKEN")),
	}

	if raw := strings.TrimSpace(getenv("PRUNE_RETENTION")); raw != "" {
		d, err := time.ParseDuration(raw)
		if err != nil {
			return opts, fmt.Errorf("invalid PRUNE_RETENTION: %w", err)
		}
		opts.Retention = d
	}
	if raw := strings.TrimSpace(getenv("GITHUB_APP_ID")); raw != "" {
		v, err := strconv.ParseInt(raw, 10, 64)
		if err != nil {
			return opts, fmt.Errorf("invalid GITHUB_APP_ID: %w", err)
		}
		opts.GitHubAppID = v
	}
	if raw := strings.TrimSpace(getenv("GITHUB_APP_INSTALLATION_ID")); raw != "" {
		v, err := strconv.ParseInt(raw, 10, 64)
		if err != nil {
			return opts, fmt.Errorf("invalid GITHUB_APP_INSTALLATION_ID: %w", err)
		}
		opts.GitHubAppInstallationID = v
	}

	// Check for top-level version flags or subcommands.
	if len(args) > 0 {
		switch args[0] {
		case "--version", "-v", "version":
			opts.ShowVersion = true
			return opts, nil
		case "web", "consumer", "migrate", "backfill":
			opts.Mode = args[0]
			args = args[1:]
		default:
			if !strings.HasPrefix(args[0], "-") {
				return opts, fmt.Errorf("unknown subcommand %q (expected web, consumer, migrate, backfill, or version)", args[0])
			}
		}
	}

	if opts.Mode == "" {
		opts.Mode = "web"
	}

	fs := flag.NewFlagSet("ghprdashboard", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.BoolVar(&opts.ShowVersion, "version", false, "print version and exit")
	fs.BoolVar(&opts.ShowVersion, "v", false, "print version and exit")
	fs.StringVar(&opts.ConfigPath, "config", opts.ConfigPath, "path to YAML configuration file")
	fs.StringVar(&opts.DatabaseURL, "database-url", opts.DatabaseURL, "PostgreSQL connection URL")
	fs.StringVar(&opts.HTTPAddr, "http-addr", opts.HTTPAddr, "HTTP listen address")
	fs.StringVar(&opts.Organization, "organization", opts.Organization, "GitHub organization name")
	fs.StringVar(&opts.TrustedContributors, "trusted-contributors", opts.TrustedContributors, "comma-separated trusted contributor logins")
	fs.StringVar(&opts.PubSubProjectID, "pubsub-project", opts.PubSubProjectID, "GCP Pub/Sub project ID")
	fs.StringVar(&opts.PubSubSubscriptionID, "pubsub-subscription", opts.PubSubSubscriptionID, "GCP Pub/Sub subscription ID")
	fs.DurationVar(&opts.Retention, "retention", opts.Retention, "pruning retention window")
	fs.Int64Var(&opts.GitHubAppID, "github-app-id", opts.GitHubAppID, "GitHub App ID")
	fs.Int64Var(&opts.GitHubAppInstallationID, "github-app-installation-id", opts.GitHubAppInstallationID, "GitHub App Installation ID")
	fs.StringVar(&opts.GitHubAppPrivateKeyPath, "github-app-private-key-path", opts.GitHubAppPrivateKeyPath, "path to GitHub App PEM private key")

	if err := fs.Parse(args); err != nil {
		return opts, err
	}
	if fs.NArg() > 0 {
		return opts, fmt.Errorf("unexpected arguments: %s", strings.Join(fs.Args(), " "))
	}
	if opts.ShowVersion {
		return opts, nil
	}

	switch opts.Mode {
	case "web", "consumer", "migrate", "backfill":
	default:
		return opts, fmt.Errorf("invalid mode %q (expected web, consumer, migrate, or backfill)", opts.Mode)
	}

	if opts.DatabaseURL == "" {
		return opts, errors.New("DATABASE_URL is required")
	}
	if opts.Mode == "consumer" {
		if opts.PubSubProjectID == "" {
			return opts, errors.New("PUBSUB_PROJECT_ID is required in consumer mode")
		}
		if opts.PubSubSubscriptionID == "" {
			return opts, errors.New("PUBSUB_SUBSCRIPTION_ID is required in consumer mode")
		}
	}

	return opts, nil
}

func run(args []string, stdout io.Writer, logger *slog.Logger) error {
	opts, err := parseOptions(args, os.Getenv)
	if err != nil {
		return err
	}
	if opts.ShowVersion {
		_, err := fmt.Fprintln(stdout, Version)
		return err
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	database, err := store.Open(ctx, opts.DatabaseURL)
	if err != nil {
		return fmt.Errorf("failed to connect to database: %w", err)
	}
	defer database.Close()

	switch opts.Mode {
	case "migrate":
		if err := database.Migrate(ctx); err != nil {
			return fmt.Errorf("migration failed: %w", err)
		}
		logger.Info("database migrations applied", "version", Version)
		return nil

	case "backfill":
		cfg, err := loadConfig(opts)
		if err != nil {
			return err
		}
		if cfg.Organization == "" {
			return errors.New("organization is required in backfill mode (via config file, --organization, or GHPR_DASHBOARD_ORGANIZATION)")
		}
		if _, err := database.Snapshot(ctx); err != nil {
			return fmt.Errorf("database schema preflight failed (run migrate first): %w", err)
		}
		authCfg, err := buildGitHubAuth(opts)
		if err != nil {
			return err
		}
		ghClient, err := github.NewClient(authCfg, logger)
		if err != nil {
			return fmt.Errorf("failed to initialize GitHub client: %w", err)
		}
		logger.Info("starting organization backfill", "organization", cfg.Organization, "version", Version)
		repos, prs, err := ghClient.BackfillOrganization(ctx, cfg.Organization)
		if err != nil {
			return fmt.Errorf("backfill fetch failed: %w", err)
		}
		res, err := database.UpsertBackfill(ctx, repos, prs)
		if err != nil {
			return fmt.Errorf("backfill persistence failed: %w", err)
		}
		logger.Info("organization backfill complete",
			"organization", cfg.Organization,
			"repositories", len(repos),
			"open_prs", len(prs),
			"upserted", res.Upserted,
			"closed", res.Closed,
		)
		return nil

	case "web":
		cfg, err := loadConfig(opts)
		if err != nil {
			return err
		}
		if _, err := database.Snapshot(ctx); err != nil {
			return fmt.Errorf("database schema preflight failed (run migrate first): %w", err)
		}
		src := &storeSourceAdapter{store: database, logger: logger}
		dashboard, err := web.NewServer(src, cfg, Version, logger)
		if err != nil {
			return fmt.Errorf("failed to initialize web server: %w", err)
		}
		mux := http.NewServeMux()
		registerHealthEndpoints(mux, database)
		mux.Handle("/", dashboard.Handler())

		return serveWithWorkers(ctx, opts.HTTPAddr, mux, logger, func(workerCtx context.Context) error {
			dashboard.Run(workerCtx)
			return nil
		})

	case "consumer":
		if _, err := database.Snapshot(ctx); err != nil {
			return fmt.Errorf("database schema preflight failed (run migrate first): %w", err)
		}
		mux := http.NewServeMux()
		registerHealthEndpoints(mux, database)

		return serveWithWorkers(ctx, opts.HTTPAddr, mux, logger,
			func(workerCtx context.Context) error {
				return consumer.Run(workerCtx, opts.PubSubProjectID, opts.PubSubSubscriptionID, database, logger)
			},
			func(workerCtx context.Context) error {
				runPruneLoop(workerCtx, database, opts.Retention, logger)
				return nil
			},
		)
	}

	return nil
}

func loadConfig(opts runtimeOptions) (*config.Config, error) {
	// Temporarily honor CLI flag overrides through the standard loader behavior.
	cfg, err := config.Load(opts.ConfigPath)
	if err != nil {
		return nil, fmt.Errorf("failed to load configuration: %w", err)
	}
	if opts.Organization != "" {
		cfg.Organization = opts.Organization
	}
	if opts.TrustedContributors != "" {
		parts := strings.Split(opts.TrustedContributors, ",")
		var cleaned []string
		for _, p := range parts {
			if s := strings.TrimSpace(p); s != "" {
				cleaned = append(cleaned, s)
			}
		}
		if len(cleaned) > 0 {
			cfg.TrustedContributors = cleaned
			// Rebuild lookup maps by round-tripping through a temporary helper or setter.
			cfg.RebuildIndexes()
		}
	}
	return cfg, nil
}

func buildGitHubAuth(opts runtimeOptions) (github.AuthConfig, error) {
	if opts.GitHubAppID > 0 || opts.GitHubAppInstallationID > 0 || opts.GitHubAppPrivateKeyPath != "" || opts.GitHubAppPrivateKey != "" {
		if opts.GitHubAppID <= 0 || opts.GitHubAppInstallationID <= 0 {
			return github.AuthConfig{}, errors.New("GITHUB_APP_ID and GITHUB_APP_INSTALLATION_ID must both be set for GitHub App authentication")
		}
		var pemBytes []byte
		switch {
		case opts.GitHubAppPrivateKeyPath != "":
			data, err := os.ReadFile(opts.GitHubAppPrivateKeyPath)
			if err != nil {
				return github.AuthConfig{}, fmt.Errorf("failed to read GitHub App private key file: %w", err)
			}
			pemBytes = data
		case opts.GitHubAppPrivateKey != "":
			pemBytes = []byte(opts.GitHubAppPrivateKey)
		default:
			return github.AuthConfig{}, errors.New("GITHUB_APP_PRIVATE_KEY_PATH or GITHUB_APP_PRIVATE_KEY is required for GitHub App authentication")
		}
		return github.AuthConfig{
			AppID:          opts.GitHubAppID,
			InstallationID: opts.GitHubAppInstallationID,
			PrivateKeyPEM:  pemBytes,
		}, nil
	}
	if opts.GitHubToken != "" {
		return github.AuthConfig{Token: opts.GitHubToken}, nil
	}
	return github.AuthConfig{}, errors.New("GitHub App credentials (GITHUB_APP_ID, GITHUB_APP_INSTALLATION_ID, GITHUB_APP_PRIVATE_KEY_PATH/GITHUB_APP_PRIVATE_KEY) or GITHUB_TOKEN are required in backfill mode")
}

func registerHealthEndpoints(mux *http.ServeMux, database *store.Store) {
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok\n"))
	})
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		pingCtx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
		defer cancel()
		if err := database.Ping(pingCtx); err != nil {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte("database unavailable\n"))
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ready\n"))
	})
}

func runPruneLoop(ctx context.Context, database *store.Store, retention time.Duration, logger *slog.Logger) {
	ticker := time.NewTicker(time.Hour)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			pruneCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
			deleted, err := database.Prune(pruneCtx, retention)
			cancel()
			if err != nil {
				logger.Warn("prune failed", "error", err.Error())
				continue
			}
			if deleted > 0 {
				logger.Info("pruned expired records", "deleted", deleted)
			}
		}
	}
}

func serveWithWorkers(ctx context.Context, addr string, handler http.Handler, logger *slog.Logger, workers ...func(context.Context) error) error {
	workerCtx, cancelWorkers := context.WithCancel(ctx)
	defer cancelWorkers()

	srv := &http.Server{
		Addr:              addr,
		Handler:           handler,
		ReadHeaderTimeout: 5 * time.Second,
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    32 << 10,
		BaseContext: func(_ net.Listener) context.Context {
			return workerCtx
		},
	}

	errCh := make(chan error, len(workers)+1)

	go func() {
		logger.Info("http server listening", "addr", addr, "version", Version)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- fmt.Errorf("http server error: %w", err)
		}
	}()

	workersDone := make(chan struct{})
	go func() {
		defer close(workersDone)
		done := make(chan error, len(workers))
		for _, w := range workers {
			w := w
			go func() {
				done <- w(workerCtx)
			}()
		}
		for range workers {
			if err := <-done; err != nil && !errors.Is(err, context.Canceled) {
				errCh <- err
			}
		}
	}()

	var runErr error
	select {
	case <-ctx.Done():
		logger.Info("shutdown signal received")
	case err := <-errCh:
		runErr = err
		logger.Error("worker exited with error", "error", err.Error())
	}

	cancelWorkers()
	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer shutdownCancel()

	if err := srv.Shutdown(shutdownCtx); err != nil && runErr == nil {
		runErr = fmt.Errorf("http server shutdown error: %w", err)
	}

	select {
	case <-workersDone:
	case <-shutdownCtx.Done():
		logger.Warn("timed out waiting for background workers to stop")
	}

	return runErr
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}
