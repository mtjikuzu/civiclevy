// Command civiclevy runs the CivicLevy HTTP service.
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/server"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if err := run(ctx, os.Args, os.Getenv, os.Stdout); err != nil {
		log.Fatal(err)
	}
}

// run builds the CivicLevy server and serves it until ctx is cancelled, then
// shuts down gracefully. It returns nil after a clean shutdown.
func run(ctx context.Context, args []string, getenv func(string) string, stdout io.Writer) error {
	return runWithListener(ctx, args, getenv, stdout, nil)
}

// runWithListener is run with an injectable listener so tests can bind an
// ephemeral port. A nil listener makes runWithListener bind CIVICLEVY_ADDR.
func runWithListener(ctx context.Context, args []string, getenv func(string) string, stdout io.Writer, l net.Listener) error {
	if stdout == nil {
		stdout = io.Discard
	}
	logger := log.New(stdout, "", log.LstdFlags)

	var ready server.ReadinessChecker = server.ReadinessFunc(func(context.Context) error {
		return errors.New("DATABASE_URL is not set")
	})

	if dbURL := envOr(getenv, "DATABASE_URL", ""); dbURL != "" {
		st, err := store.New(ctx, dbURL)
		if err != nil {
			return fmt.Errorf("configure database: %w", err)
		}
		defer st.Close()

		if err := st.Init(ctx); err != nil {
			logger.Printf("database initialisation failed; readiness will stay unavailable: %v", err)
		}
		ready = st
	}

	if l == nil {
		addr := envOr(getenv, "CIVICLEVY_ADDR", ":8080")
		var err error
		l, err = net.Listen("tcp", addr)
		if err != nil {
			return fmt.Errorf("listen: %w", err)
		}
	}

	srv := &http.Server{
		Handler:           server.New(clock.RealClock{}, ready, logger),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      15 * time.Second,
		IdleTimeout:       60 * time.Second,
	}

	errc := make(chan error, 1)
	go func() {
		logger.Printf("civiclevy listening on %s", l.Addr())
		err := srv.Serve(l)
		if errors.Is(err, http.ErrServerClosed) {
			err = nil
		}
		errc <- err
	}()

	select {
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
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

func envOr(getenv func(string) string, key, fallback string) string {
	if getenv == nil {
		return fallback
	}
	if v := getenv(key); v != "" {
		return v
	}
	return fallback
}
