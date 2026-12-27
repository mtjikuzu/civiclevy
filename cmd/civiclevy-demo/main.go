// Command civiclevy-demo runs the guided walkthrough against a CivicLevy
// service started for local evaluation, and answers the container health check.
//
//	civiclevy-demo walkthrough [-server URL] [-clock-file PATH]
//	civiclevy-demo ready [-server URL]
//
// It signs in with the service's synthetic principals, so it works only against
// a service started with CIVICLEVY_SYNTHETIC_PRINCIPALS=enabled. See the
// "Try the demo" section of the README.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/demo"
)

const (
	defaultServer    = "http://127.0.0.1:8080"
	defaultClockFile = "/demo/clock"
	readyTimeout     = 3 * time.Second
	clockFileMode    = 0o600
)

func main() {
	os.Exit(execute(os.Args[1:], os.Stdout))
}

// execute runs one command and returns the process exit code. The walkthrough
// narrates to out; a failure goes to the log so a non-zero exit is never silent.
func execute(args []string, out io.Writer) int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, args, out); err != nil {
		slog.ErrorContext(ctx, "civiclevy-demo failed", slog.Any("error", err))
		return 1
	}
	return 0
}

func run(ctx context.Context, args []string, out io.Writer) error {
	if len(args) == 0 {
		return errors.New("usage: civiclevy-demo walkthrough|ready [flags]")
	}
	flags := flag.NewFlagSet("civiclevy-demo "+args[0], flag.ContinueOnError)
	server := flags.String("server", defaultServer, "base URL of the running service")
	clockFile := flags.String("clock-file", defaultClockFile, "file the service reads its demonstration clock from")
	if err := flags.Parse(args[1:]); err != nil {
		return err
	}
	switch args[0] {
	case "walkthrough":
		return demo.Run(ctx, demo.Options{
			BaseURL: *server,
			Out:     out,
			SetClock: func(_ context.Context, instant time.Time) error {
				return writeClock(*clockFile, instant)
			},
		})
	case "ready":
		return checkReady(ctx, *server)
	default:
		return fmt.Errorf("unknown command %q: want walkthrough or ready", args[0])
	}
}

// writeClock replaces the clock file's contents with the instant. The service
// rereads the file on every call, so the new time takes effect at once.
func writeClock(path string, instant time.Time) error {
	//nolint:gosec // G703: the path is the operator's own -clock-file flag on their own machine
	return os.WriteFile(path, []byte(instant.UTC().Format(time.RFC3339)+"\n"), clockFileMode)
}

// checkReady succeeds when the service answers /readyz with 200.
func checkReady(ctx context.Context, server string) error {
	ctx, cancel := context.WithTimeout(ctx, readyTimeout)
	defer cancel()
	//nolint:gosec // G704: the address is the operator's own -server flag
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, server+"/readyz", http.NoBody)
	if err != nil {
		return err
	}
	resp, err := (&http.Client{Timeout: readyTimeout}).Do(req) //nolint:gosec // G704: same operator-supplied address as above
	if err != nil {
		return err
	}
	if err := resp.Body.Close(); err != nil {
		return err
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("service answered %s", resp.Status)
	}
	return nil
}
