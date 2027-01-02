// Command civiclevy-verify checks a scanned link against a private bundle on stdin.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/credential"
)

func main() {
	client := &http.Client{Timeout: 30 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	os.Exit(execute(context.Background(), os.Args[1:], os.Stdin, os.Stdout, client))
}

// execute runs one verification and returns the process exit code.
func execute(ctx context.Context, args []string, input io.Reader, output io.Writer, client *http.Client) int {
	if err := run(ctx, args, input, output, client); err != nil {
		slog.ErrorContext(ctx, "verification failed", slog.Any("error", err))
		return 1
	}
	return 0
}

func run(ctx context.Context, args []string, input io.Reader, output io.Writer, client *http.Client) error {
	flags := flag.NewFlagSet("civiclevy-verify", flag.ContinueOnError)
	var pin countrypack.CredentialPolicy
	flags.StringVar(&pin.PublicKey, "key", "", "pinned Ed25519 public key in hex")
	flags.StringVar(&pin.Issuer, "issuer", "", "trusted issuer identifier")
	flags.StringVar(&pin.StatusListURL, "status-url", "", "trusted HTTPS status list URL")
	live := flags.Bool("live", false, "fetch a fresh signed revocation list")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 1 || pin.Issuer == "" || pin.PublicKey == "" || !strings.HasPrefix(pin.StatusListURL, "https://") {
		return errors.New("expected -key, -issuer, -status-url and one scanned link")
	}
	var bundle credential.Bundle
	if err := json.NewDecoder(input).Decode(&bundle); err != nil {
		return errors.New("invalid verification bundle")
	}
	var list string
	var fetchErr error
	if *live {
		list, fetchErr = fetchList(ctx, client, pin.StatusListURL)
	}
	result, err := bundle.Verify(flags.Arg(0), pin, list)
	return errors.Join(err, fetchErr, json.NewEncoder(output).Encode(result))
}

func fetchList(ctx context.Context, client *http.Client, endpoint string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Cache-Control", "no-cache")
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return "", errors.New("issuer status unavailable")
	}
	data, err := io.ReadAll(resp.Body)
	if err != nil || len(data) == 0 {
		return "", errors.New("missing issuer status list")
	}
	return string(data), nil
}
