package main

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestRunRejectsMissingAndUnknownCommands(t *testing.T) {
	t.Parallel()
	if err := run(t.Context(), nil, &bytes.Buffer{}); err == nil || !strings.Contains(err.Error(), "usage") {
		t.Fatalf("run without a command = %v, want a usage error", err)
	}
	if err := run(t.Context(), []string{"dance"}, &bytes.Buffer{}); err == nil || !strings.Contains(err.Error(), `"dance"`) {
		t.Fatalf("run with an unknown command = %v, want it named", err)
	}
	if err := run(t.Context(), []string{"ready", "-nope"}, &bytes.Buffer{}); err == nil {
		t.Fatal("run with an unknown flag = nil, want an error")
	}
}

func TestReadyFollowsTheServiceReadinessAnswer(t *testing.T) {
	t.Parallel()
	var status atomic.Int32
	status.Store(http.StatusOK)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/readyz" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.WriteHeader(int(status.Load()))
	}))
	t.Cleanup(server.Close)

	if err := run(t.Context(), []string{"ready", "-server", server.URL}, &bytes.Buffer{}); err != nil {
		t.Fatalf("ready against a ready service = %v, want nil", err)
	}
	status.Store(http.StatusServiceUnavailable)
	if err := run(t.Context(), []string{"ready", "-server", server.URL}, &bytes.Buffer{}); err == nil {
		t.Fatal("ready against a service that answers 503 = nil, want an error")
	}
	server.Close()
	if err := run(t.Context(), []string{"ready", "-server", server.URL}, &bytes.Buffer{}); err == nil {
		t.Fatal("ready against a closed service = nil, want an error")
	}
}

func TestWalkthroughWritesTheClockFileAndReportsFailure(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/parties/drafts" {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		_, _ = w.Write([]byte(`{"name":"Republic of Example","edition":"EXAMPLE-1"}`))
	}))
	t.Cleanup(server.Close)
	clockFile := filepath.Join(t.TempDir(), "clock")

	var out bytes.Buffer
	err := run(t.Context(), []string{"walkthrough", "-server", server.URL, "-clock-file", clockFile}, &out)
	if err == nil || !strings.Contains(err.Error(), "step 2") {
		t.Fatalf("walkthrough against a broken service = %v, want a step 2 failure", err)
	}
	written, readErr := os.ReadFile(clockFile)
	if readErr != nil {
		t.Fatalf("read clock file: %v", readErr)
	}
	if got := strings.TrimSpace(string(written)); got != "2026-12-15T12:00:00Z" {
		t.Fatalf("clock file = %q, want the registration instant", got)
	}
	if !strings.Contains(out.String(), "Step 1 of 9") {
		t.Fatalf("narration lacks the first step:\n%s", out.String())
	}
}

func TestWriteClockFailsWhenTheFileCannotBeWritten(t *testing.T) {
	t.Parallel()
	if err := writeClock(filepath.Join(t.TempDir(), "absent", "clock"), time.Date(2026, time.December, 15, 12, 0, 0, 0, time.UTC)); err == nil {
		t.Fatal("writeClock into a missing directory = nil, want an error")
	}
}

func TestExecuteReturnsTheExitCode(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	t.Cleanup(server.Close)
	if code := execute([]string{"ready", "-server", server.URL}, &bytes.Buffer{}); code != 0 {
		t.Fatalf("execute against a ready service = %d, want 0", code)
	}
	if code := execute([]string{"dance"}, &bytes.Buffer{}); code != 1 {
		t.Fatalf("execute with an unknown command = %d, want 1", code)
	}
}
