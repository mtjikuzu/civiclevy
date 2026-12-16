package main

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"
)

// waitForStatus polls url until it responds with wantStatus, returning the
// response for the caller to read and close.
func waitForStatus(t *testing.T, url string, wantStatus int) *http.Response {
	t.Helper()
	client := &http.Client{Timeout: time.Second}
	deadline := time.Now().Add(5 * time.Second)

	var lastResp *http.Response
	var lastErr error
	for time.Now().Before(deadline) {
		resp, err := client.Get(url)
		if err == nil && resp.StatusCode == wantStatus {
			return resp
		}
		if err != nil {
			lastErr = err
		} else {
			lastResp = resp
			_ = resp.Body.Close()
		}
		time.Sleep(10 * time.Millisecond)
	}
	if lastErr != nil {
		t.Fatalf("GET %s: %v", url, lastErr)
	}
	t.Fatalf("GET %s: last status %d, want %d", url, lastResp.StatusCode, wantStatus)
	return nil
}

func TestRunServesHealthzAndShutsDown(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	getenv := func(string) string { return "" }

	ctx, cancel := context.WithCancel(context.Background())
	errc := make(chan error, 1)
	go func() {
		errc <- runWithListener(ctx, nil, getenv, io.Discard, l)
	}()

	resp := waitForStatus(t, "http://"+l.Addr().String()+"/healthz", http.StatusOK)
	body, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if err != nil {
		t.Fatalf("read healthz body: %v", err)
	}
	if !strings.Contains(string(body), `"status":"ok"`) {
		t.Fatalf("healthz body = %q, want status ok", body)
	}

	cancel()
	if err := <-errc; err != nil {
		t.Fatalf("run = %v, want nil after context cancellation", err)
	}
}

func TestRunWithoutDatabaseReportsNotReady(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	getenv := func(string) string { return "" }

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	errc := make(chan error, 1)
	go func() {
		errc <- runWithListener(ctx, nil, getenv, io.Discard, l)
	}()

	resp := waitForStatus(t, "http://"+l.Addr().String()+"/readyz", http.StatusServiceUnavailable)
	body, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if err != nil {
		t.Fatalf("read readyz body: %v", err)
	}
	if !strings.Contains(string(body), `"status":"unavailable"`) {
		t.Fatalf("readyz body = %q, want status unavailable", body)
	}

	cancel()
	if err := <-errc; err != nil {
		t.Fatalf("run = %v, want nil", err)
	}
}

func TestRunInvalidDatabaseURL(t *testing.T) {
	getenv := func(key string) string {
		if key == "DATABASE_URL" {
			return "://not-a-url"
		}
		return ""
	}
	if err := run(context.Background(), nil, getenv, io.Discard); err == nil {
		t.Fatal("run with invalid DATABASE_URL = nil, want error")
	}
}

func TestRunBindsConfiguredAddress(t *testing.T) {
	probe, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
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
		errc <- run(ctx, nil, getenv, io.Discard)
	}()

	resp := waitForStatus(t, fmt.Sprintf("http://127.0.0.1:%d/healthz", port), http.StatusOK)
	_ = resp.Body.Close()

	cancel()
	if err := <-errc; err != nil {
		t.Fatalf("run = %v, want nil", err)
	}
}

// closedPortURL returns a database URL pointing at a local port that is
// guaranteed to be closed when this helper returns.
func closedPortURL(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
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
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	getenv := func(key string) string {
		if key == "DATABASE_URL" {
			return closedPortURL(t)
		}
		return ""
	}

	ctx, cancel := context.WithCancel(context.Background())
	errc := make(chan error, 1)
	go func() {
		errc <- runWithListener(ctx, nil, getenv, nil, l)
	}()

	resp := waitForStatus(t, "http://"+l.Addr().String()+"/readyz", http.StatusServiceUnavailable)
	_ = resp.Body.Close()

	cancel()
	if err := <-errc; err != nil {
		t.Fatalf("run = %v, want nil", err)
	}
}

func TestEnvOrNilGetter(t *testing.T) {
	if got := envOr(nil, "KEY", "fallback"); got != "fallback" {
		t.Fatalf("envOr(nil) = %q, want fallback", got)
	}
}
