package server

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/clock"
)

func newTestHandler(t *testing.T, ready ReadinessChecker) http.Handler {
	t.Helper()
	fixed := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	return New(clock.NewFixedClock(fixed), ready, slog.New(slog.DiscardHandler))
}

func doGet(t *testing.T, h http.Handler, path string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, http.NoBody)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func decodeBody(t *testing.T, rec *httptest.ResponseRecorder) map[string]string {
	t.Helper()
	var body map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode response body %q: %v", rec.Body.String(), err)
	}
	return body
}

func TestHealthzReportsOK(t *testing.T) {
	t.Parallel()
	h := newTestHandler(t, ReadinessFunc(func(context.Context) error { return nil }))
	rec := doGet(t, h, "/healthz")

	if rec.Code != http.StatusOK {
		t.Fatalf("GET /healthz status = %d, want %d", rec.Code, http.StatusOK)
	}
	body := decodeBody(t, rec)
	if body["status"] != "ok" {
		t.Fatalf("GET /healthz status field = %q, want %q", body["status"], "ok")
	}
	if body["time"] != "2026-12-15T12:00:00Z" {
		t.Fatalf("GET /healthz time field = %q, want fixed clock value", body["time"])
	}
}

func TestUnknownRouteReturnsSafe404(t *testing.T) {
	t.Parallel()
	h := newTestHandler(t, ReadinessFunc(func(context.Context) error { return nil }))
	rec := doGet(t, h, "/does-not-exist")

	if rec.Code != http.StatusNotFound {
		t.Fatalf("unknown route status = %d, want %d", rec.Code, http.StatusNotFound)
	}
	body := decodeBody(t, rec)
	if body["message"] != "not found" {
		t.Fatalf("unknown route message = %q, want %q", body["message"], "not found")
	}
	if strings.Contains(rec.Body.String(), "does-not-exist") {
		t.Fatalf("unknown route response leaked internal detail: %q", rec.Body.String())
	}
}

func TestPanicRecoversToSafe500(t *testing.T) {
	t.Parallel()
	ready := ReadinessFunc(func(context.Context) error {
		panic("secret internal failure")
	})
	h := newTestHandler(t, ready)
	rec := doGet(t, h, "/readyz")

	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("panicking route status = %d, want %d", rec.Code, http.StatusInternalServerError)
	}
	body := decodeBody(t, rec)
	if body["message"] != "internal server error" {
		t.Fatalf("panic response message = %q, want %q", body["message"], "internal server error")
	}
	if strings.Contains(rec.Body.String(), "secret internal failure") {
		t.Fatalf("panic response leaked internal detail: %q", rec.Body.String())
	}
}

func TestReadyzWhenDatabaseAbsentNeverReportsReady(t *testing.T) {
	t.Parallel()
	h := newTestHandler(t, ReadinessFunc(func(context.Context) error {
		return errors.New("database is absent")
	}))
	rec := doGet(t, h, "/readyz")

	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("GET /readyz status = %d, want %d", rec.Code, http.StatusServiceUnavailable)
	}
	body := decodeBody(t, rec)
	if body["status"] != "unavailable" {
		t.Fatalf("GET /readyz status field = %q, want %q", body["status"], "unavailable")
	}
	if strings.Contains(rec.Body.String(), "database is absent") {
		t.Fatalf("readiness response leaked internal detail: %q", rec.Body.String())
	}
}

func TestReadyzWhenReady(t *testing.T) {
	t.Parallel()
	h := newTestHandler(t, ReadinessFunc(func(context.Context) error { return nil }))
	rec := doGet(t, h, "/readyz")

	if rec.Code != http.StatusOK {
		t.Fatalf("GET /readyz status = %d, want %d", rec.Code, http.StatusOK)
	}
	body := decodeBody(t, rec)
	if body["status"] != "ready" {
		t.Fatalf("GET /readyz status field = %q, want %q", body["status"], "ready")
	}
}

func TestHealthzAndReadyzMethodNotAllowed(t *testing.T) {
	t.Parallel()
	h := newTestHandler(t, ReadinessFunc(func(context.Context) error { return nil }))

	for _, path := range []string{"/healthz", "/readyz"} {
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, path, http.NoBody)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)

		if rec.Code != http.StatusMethodNotAllowed {
			t.Fatalf("POST %s status = %d, want %d", path, rec.Code, http.StatusMethodNotAllowed)
		}
		allow := rec.Header().Get("Allow")
		if !strings.Contains(allow, http.MethodGet) || !strings.Contains(allow, http.MethodHead) {
			t.Fatalf("POST %s Allow = %q, want GET and HEAD", path, allow)
		}
	}
}

func TestWriteErrorProducesSafeJSON(t *testing.T) {
	t.Parallel()
	rec := httptest.NewRecorder()
	writeError(rec, http.StatusServiceUnavailable, "service is not ready")

	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("writeError status = %d, want %d", rec.Code, http.StatusServiceUnavailable)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "application/json" {
		t.Fatalf("writeError Content-Type = %q, want application/json", ct)
	}
	body := decodeBody(t, rec)
	if body["status"] != "error" {
		t.Fatalf("writeError status field = %q, want error", body["status"])
	}
	if body["message"] != "service is not ready" {
		t.Fatalf("writeError message field = %q, want service is not ready", body["message"])
	}
}
