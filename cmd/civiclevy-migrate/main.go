// Command civiclevy-migrate sends migration requests to the registry API.
package main

import (
	"context"
	"errors"
	"flag"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"slices"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/auth"
)

const opPreview = "preview"

func main() {
	os.Exit(execute(context.Background(), os.Args[1:], os.Stdin, os.Stdout))
}

// execute runs one request and returns the process exit code.
func execute(ctx context.Context, args []string, input io.Reader, output io.Writer) int {
	if err := run(ctx, args, input, output); err != nil {
		slog.ErrorContext(ctx, "migration request failed", slog.Any("error", err))
		return 1
	}
	return 0
}

func run(ctx context.Context, args []string, input io.Reader, output io.Writer) error {
	flags := flag.NewFlagSet("civiclevy-migrate", flag.ContinueOnError)
	endpoint := flags.String("url", "http://127.0.0.1:8080", "registry base URL")
	principal := flags.String("principal", "", "synthetic principal token")
	source := flags.String("source", "", "stage this preview under an immutable source key")
	csv := flags.Bool("csv", false, "read a preview or screen batch as CSV")
	if err := flags.Parse(args); err != nil {
		return err
	}
	op := flags.Arg(0)
	ops := []string{opPreview, "import", "resolve", "reconcile", "screen", "release", "screen-operators"}
	if flags.NArg() != 1 || !slices.Contains(ops, op) || (op != opPreview && *source != "") || (*csv && op != opPreview && op != "screen") {
		return errors.New("expected [flags] preview | resolve | import | reconcile | screen | release | screen-operators with request body on stdin")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, *endpoint+"/api/v1/migrations/"+op, input)
	if err != nil {
		return err
	}
	if *source != "" {
		req.URL.RawQuery = url.Values{"source": {*source}}.Encode()
	}
	req.Header.Set(auth.SyntheticPrincipalHeader, *principal)
	req.Header.Set("Content-Type", "application/json")
	if *csv {
		req.Header.Set("Content-Type", "text/csv")
	}
	client := http.Client{Timeout: 5 * time.Minute, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if _, err = io.Copy(output, resp.Body); err != nil {
		return err
	}
	if resp.StatusCode != http.StatusOK {
		return errors.New(resp.Status)
	}
	return nil
}
