package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
)

// waitForStatus polls url until it responds with wantStatus, returning the
// response body for the caller to read.
func waitForStatus(t *testing.T, url string, wantStatus int) []byte {
	t.Helper()
	client := &http.Client{Timeout: time.Second}
	deadlineCtx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	var lastStatus int
	var lastErr error
	for deadlineCtx.Err() == nil {
		req, err := http.NewRequestWithContext(deadlineCtx, http.MethodGet, url, http.NoBody)
		if err != nil {
			t.Fatalf("build request: %v", err)
		}
		resp, err := client.Do(req)
		if err != nil {
			lastErr = err
		} else {
			body, readErr := io.ReadAll(resp.Body)
			closeErr := resp.Body.Close()
			if readErr != nil {
				t.Fatalf("read response body: %v", readErr)
			}
			if closeErr != nil {
				t.Fatalf("close response body: %v", closeErr)
			}
			if resp.StatusCode == wantStatus {
				return body
			}
			lastStatus = resp.StatusCode
		}
		time.Sleep(10 * time.Millisecond)
	}
	if lastErr != nil {
		t.Fatalf("GET %s: %v", url, lastErr)
	}
	t.Fatalf("GET %s: last status %d, want %d", url, lastStatus, wantStatus)
	return nil
}

// listenLocal binds an ephemeral loopback listener for a test.
func listenLocal(t *testing.T) net.Listener {
	t.Helper()
	l, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	return l
}

func TestRunServesHealthzAndShutsDown(t *testing.T) {
	t.Parallel()
	l := listenLocal(t)
	getenv := func(string) string { return "" }

	ctx, cancel := context.WithCancel(context.Background())
	errc := make(chan error, 1)
	go func() {
		errc <- runWithListener(ctx, getenv, io.Discard, l)
	}()

	body := waitForStatus(t, "http://"+l.Addr().String()+"/healthz", http.StatusOK)
	if !strings.Contains(string(body), `"status":"ok"`) {
		t.Fatalf("healthz body = %q, want status ok", body)
	}

	cancel()
	if err := <-errc; err != nil {
		t.Fatalf("run = %v, want nil after context cancellation", err)
	}
}

func TestRunWithoutDatabaseReportsNotReady(t *testing.T) {
	t.Parallel()
	l := listenLocal(t)
	getenv := func(string) string { return "" }

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	errc := make(chan error, 1)
	go func() {
		errc <- runWithListener(ctx, getenv, io.Discard, l)
	}()

	body := waitForStatus(t, "http://"+l.Addr().String()+"/readyz", http.StatusServiceUnavailable)
	if !strings.Contains(string(body), `"detail":"service is not ready"`) {
		t.Fatalf("readyz body = %q, want service is not ready problem", body)
	}

	cancel()
	if err := <-errc; err != nil {
		t.Fatalf("run = %v, want nil", err)
	}
}

func TestRunInvalidDatabaseURL(t *testing.T) {
	t.Parallel()
	getenv := func(key string) string {
		if key == "DATABASE_URL" {
			return "://not-a-url"
		}
		return ""
	}
	if err := run(t.Context(), getenv, io.Discard); err == nil {
		t.Fatal("run with invalid DATABASE_URL = nil, want error")
	}
}

func TestRunBindsConfiguredAddress(t *testing.T) {
	t.Parallel()
	probe := listenLocal(t)
	port := probe.Addr().(*net.TCPAddr).Port
	_ = probe.Close()

	getenv := func(key string) string {
		if key == "CIVICLEVY_ADDR" {
			return fmt.Sprintf("127.0.0.1:%d", port)
		}
		return ""
	}

	ctx, cancel := context.WithCancel(context.Background())
	errc := make(chan error, 1)
	go func() {
		errc <- run(ctx, getenv, io.Discard)
	}()

	waitForStatus(t, fmt.Sprintf("http://127.0.0.1:%d/healthz", port), http.StatusOK)

	cancel()
	if err := <-errc; err != nil {
		t.Fatalf("run = %v, want nil", err)
	}
}

// closedPortURL returns a database URL pointing at a local port that is
// guaranteed to be closed when this helper returns.
func closedPortURL(t *testing.T) string {
	t.Helper()
	l := listenLocal(t)
	addr := l.Addr().String()
	if err := l.Close(); err != nil {
		t.Fatalf("close listener: %v", err)
	}
	_, port, err := net.SplitHostPort(addr)
	if err != nil {
		t.Fatalf("split host port: %v", err)
	}
	return "postgres://nobody@127.0.0.1:" + port + "/nope?sslmode=disable"
}

func TestRunWithUnreachableDatabaseStartsButNotReady(t *testing.T) {
	t.Parallel()
	l := listenLocal(t)
	getenv := func(key string) string {
		if key == "DATABASE_URL" {
			return closedPortURL(t)
		}
		return ""
	}

	ctx, cancel := context.WithCancel(context.Background())
	errc := make(chan error, 1)
	go func() {
		errc <- runWithListener(ctx, getenv, nil, l)
	}()

	waitForStatus(t, "http://"+l.Addr().String()+"/readyz", http.StatusServiceUnavailable)

	cancel()
	if err := <-errc; err != nil {
		t.Fatalf("run = %v, want nil", err)
	}
}

func TestEnvOrNilGetter(t *testing.T) {
	t.Parallel()
	if got := envOr(nil, "KEY", "fallback"); got != "fallback" {
		t.Fatalf("envOr(nil) = %q, want fallback", got)
	}
}

func TestStartStartupFailureLogsAndReturnsOne(t *testing.T) {
	t.Parallel()
	getenv := func(key string) string {
		if key == "DATABASE_URL" {
			return "://not-a-url"
		}
		return ""
	}

	var logs bytes.Buffer
	if code := start(t.Context(), getenv, &logs); code != 1 {
		t.Fatalf("start with invalid DATABASE_URL = %d, want 1", code)
	}
	got := logs.String()
	if !strings.Contains(got, "civiclevy startup failed") {
		t.Fatalf("start log = %q, want startup failure message", got)
	}
	if !strings.Contains(got, "level=ERROR") {
		t.Fatalf("start log = %q, want error level", got)
	}
}

func TestRunFailsWhenPackInvalid(t *testing.T) {
	t.Parallel()
	_ = t.Context()
	l := listenLocal(t)
	getenv := func(string) string { return "" }
	failingLoader := func(clock.Clock) (*countrypack.Pack, error) {
		return nil, errors.New("invalid pack")
	}

	if err := runWithListener(t.Context(), getenv, io.Discard, l, failingLoader); err == nil {
		t.Fatal("runWithListener with invalid pack = nil, want error")
	}
}

// TestPackEndpointRequiresAuthentication proves the public choices endpoint is
// mounted behind authentication on the running service.
func TestPackEndpointRequiresAuthentication(t *testing.T) {
	t.Parallel()
	l := listenLocal(t)
	getenv := func(string) string { return "" }

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	errc := make(chan error, 1)
	go func() {
		errc <- runWithListener(ctx, getenv, io.Discard, l)
	}()

	body := waitForStatus(t, "http://"+l.Addr().String()+"/api/v1/pack", http.StatusUnauthorized)
	if !strings.Contains(string(body), `"status":401`) {
		t.Fatalf("pack endpoint body = %q, want 401 problem", body)
	}

	cancel()
	if err := <-errc; err != nil {
		t.Fatalf("run = %v, want nil", err)
	}
}

func TestStartCleanRunReturnsZero(t *testing.T) {
	t.Parallel()
	probe := listenLocal(t)
	port := probe.Addr().(*net.TCPAddr).Port
	_ = probe.Close()

	getenv := func(key string) string {
		if key == "CIVICLEVY_ADDR" {
			return fmt.Sprintf("127.0.0.1:%d", port)
		}
		return ""
	}

	ctx, cancel := context.WithCancel(context.Background())
	codec := make(chan int, 1)
	go func() {
		codec <- start(ctx, getenv, io.Discard)
	}()

	waitForStatus(t, fmt.Sprintf("http://127.0.0.1:%d/healthz", port), http.StatusOK)

	cancel()
	if code := <-codec; code != 0 {
		t.Fatalf("start = %d, want 0", code)
	}
}
