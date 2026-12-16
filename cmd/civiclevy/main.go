// Command civiclevy runs the CivicLevy HTTP service.
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/server"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

func main() {
	os.Exit(start(context.Background(), os.Getenv, os.Stdout))
}

// start wires the service and returns the process exit code. It derives the
// signal-handling context from parent; main passes context.Background, while
// tests pass a cancellable context to exercise both outcomes.
func start(parent context.Context, getenv func(string) string, stdout io.Writer) int {
	ctx, stop := signal.NotifyContext(parent, os.Interrupt, syscall.SIGTERM)
	defer stop()

	if err := run(ctx, getenv, stdout); err != nil {
		logger := slog.New(slog.NewTextHandler(stdout, nil))
		logger.ErrorContext(ctx, "civiclevy startup failed", slog.Any("error", err))
		return 1
	}
	return 0
}

// run builds the CivicLevy server and serves it until ctx is cancelled, then
// shuts down gracefully. It returns nil after a clean shutdown.
func run(ctx context.Context, getenv func(string) string, stdout io.Writer) error {
	return runWithListener(ctx, getenv, stdout, nil)
}

// packLoader loads the country pack at startup. It is a parameter so tests
// can inject a failing loader and prove a bad pack refuses to start.
type packLoader func(clock.Clock) (*countrypack.Pack, error)

// runWithListener is run with an injectable listener so tests can bind an
// ephemeral port. A nil listener makes runWithListener bind CIVICLEVY_ADDR.
func runWithListener(ctx context.Context, getenv func(string) string, stdout io.Writer, l net.Listener, loaders ...packLoader) error {
	if stdout == nil {
		stdout = io.Discard
	}
	logger := slog.New(slog.NewTextHandler(stdout, nil))

	loadPack := countrypack.Default
	if len(loaders) > 0 && loaders[0] != nil {
		loadPack = loaders[0]
	}
	pack, err := loadPack(clock.RealClock{})
	if err != nil {
		return fmt.Errorf("load country pack: %w", err)
	}

	ready, closeStore, err := buildReadiness(ctx, getenv, logger)
	if err != nil {
		return err
	}
	defer closeStore()

	if l == nil {
		addr := envOr(getenv, "CIVICLEVY_ADDR", ":8080")
		var lc net.ListenConfig
		var err error
		l, err = lc.Listen(ctx, "tcp", addr)
		if err != nil {
			return fmt.Errorf("listen: %w", err)
		}
	}

	// Authentication is out of scope: business routes resolve no principal until
	// a real authenticator is wired in. Health and readiness stay public.
	resolver := auth.ResolverFunc(func(context.Context, *http.Request) (auth.Principal, error) {
		return auth.Principal{}, domain.ErrUnauthorized
	})

	srv := &http.Server{
		Handler: server.New(clock.RealClock{}, ready, logger, resolver,
			server.WithRoute("/api/v1/pack", countrypack.NewHandler(pack))),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      15 * time.Second,
		IdleTimeout:       60 * time.Second,
	}

	errc := make(chan error, 1)
	go func() {
		logger.InfoContext(ctx, "civiclevy listening", slog.String("addr", l.Addr().String()))
		err := srv.Serve(l)
		if errors.Is(err, http.ErrServerClosed) {
			err = nil
		}
		errc <- err
	}()

	select {
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		if err := srv.Shutdown(shutdownCtx); err != nil {
			return fmt.Errorf("shutdown: %w", err)
		}
		if err := <-errc; err != nil {
			return fmt.Errorf("serve: %w", err)
		}
		return nil
	case err := <-errc:
		if err != nil {
			return fmt.Errorf("serve: %w", err)
		}
		return nil
	}
}

// buildReadiness wires the readiness checker from DATABASE_URL. When the
// database is absent it stays unavailable; when present it reports store
// readiness. The returned cleanup closes the store.
func buildReadiness(ctx context.Context, getenv func(string) string, logger *slog.Logger) (server.ReadinessChecker, func(), error) {
	noop := func() {}
	ready := server.ReadinessChecker(server.ReadinessFunc(func(context.Context) error {
		return errors.New("DATABASE_URL is not set")
	}))

	dbURL := envOr(getenv, "DATABASE_URL", "")
	if dbURL == "" {
		return ready, noop, nil
	}

	st, err := store.New(ctx, dbURL)
	if err != nil {
		return nil, noop, fmt.Errorf("configure database: %w", err)
	}
	if err := st.Init(ctx); err != nil {
		logger.ErrorContext(ctx, "database initialisation failed; readiness will stay unavailable", slog.Any("error", err))
	}
	return st, st.Close, nil
}

func envOr(getenv func(string) string, key, fallback string) string {
	if getenv == nil {
		return fallback
	}
	if v := getenv(key); v != "" {
		return v
	}
	return fallback
}
