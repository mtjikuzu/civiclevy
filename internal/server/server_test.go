package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

func fixedPrincipal() auth.Principal {
	return auth.Principal{
		ID:      domain.PrincipalID("principal-1"),
		Roles:   []auth.Role{auth.RoleMaker},
		Office:  auth.Office("A"),
		Offices: []auth.Office{"A", "B"},
	}
}

func newTestHandler(t *testing.T, ready ReadinessChecker) http.Handler {
	t.Helper()
	return newTestHandlerWithResolver(t, ready, auth.NewStaticResolver(fixedPrincipal()))
}

func newTestHandlerWithResolver(t *testing.T, ready ReadinessChecker, resolver auth.Resolver) http.Handler {
	t.Helper()
	fixed := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	return New(clock.NewFixedClock(fixed), ready, slog.New(slog.DiscardHandler), resolver)
}

func doRequest(t *testing.T, h http.Handler, method, path string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), method, path, http.NoBody)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func decodeProblem(t *testing.T, rec *httptest.ResponseRecorder) api.Problem {
	t.Helper()
	var p api.Problem
	if err := json.Unmarshal(rec.Body.Bytes(), &p); err != nil {
		t.Fatalf("decode problem body %q: %v", rec.Body.String(), err)
	}
	return p
}

func TestHealthzReportsOK(t *testing.T) {
	t.Parallel()
	h := newTestHandler(t, ReadinessFunc(func(context.Context) error { return nil }))
	rec := doRequest(t, h, http.MethodGet, "/healthz")

	if rec.Code != http.StatusOK {
		t.Fatalf("GET /healthz status = %d, want %d", rec.Code, http.StatusOK)
	}
	var body map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode body: %v", err)
	}
	if body["status"] != "ok" {
		t.Fatalf("status = %q, want ok", body["status"])
	}
	if body["time"] != "2026-12-15T12:00:00Z" {
		t.Fatalf("time = %q, want fixed clock value", body["time"])
	}
}

func TestUnknownRouteReturnsSafe404Problem(t *testing.T) {
	t.Parallel()
	h := newTestHandler(t, ReadinessFunc(func(context.Context) error { return nil }))
	rec := doRequest(t, h, http.MethodGet, "/does-not-exist")

	if rec.Code != http.StatusNotFound {
		t.Fatalf("unknown route status = %d, want %d", rec.Code, http.StatusNotFound)
	}
	if ct := rec.Header().Get("Content-Type"); ct != api.ProblemMediaType {
		t.Fatalf("Content-Type = %q, want %q", ct, api.ProblemMediaType)
	}
	p := decodeProblem(t, rec)
	if p.Status != http.StatusNotFound || p.Title != "Not Found" {
		t.Fatalf("problem = %+v, want not-found title/status", p)
	}
	if strings.Contains(rec.Body.String(), "does-not-exist") {
		t.Fatalf("unknown route response leaked internal detail: %q", rec.Body.String())
	}
	if p.Instance == "" {
		t.Fatal("problem instance (request id) is empty")
	}
}

func TestPanicRecoversToSafe500(t *testing.T) {
	t.Parallel()
	ready := ReadinessFunc(func(context.Context) error {
		panic("secret internal failure")
	})
	h := newTestHandler(t, ready)
	rec := doRequest(t, h, http.MethodGet, "/readyz")

	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("panicking route status = %d, want %d", rec.Code, http.StatusInternalServerError)
	}
	p := decodeProblem(t, rec)
	if p.Detail != "internal server error" {
		t.Fatalf("panic problem detail = %q, want internal server error", p.Detail)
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
	rec := doRequest(t, h, http.MethodGet, "/readyz")

	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("GET /readyz status = %d, want %d", rec.Code, http.StatusServiceUnavailable)
	}
	p := decodeProblem(t, rec)
	if p.Status != http.StatusServiceUnavailable || p.Detail != "service is not ready" {
		t.Fatalf("problem = %+v, want 503 unavailable", p)
	}
	if strings.Contains(rec.Body.String(), "database is absent") {
		t.Fatalf("readiness response leaked internal detail: %q", rec.Body.String())
	}
}

func TestReadyzWhenReady(t *testing.T) {
	t.Parallel()
	h := newTestHandler(t, ReadinessFunc(func(context.Context) error { return nil }))
	rec := doRequest(t, h, http.MethodGet, "/readyz")

	if rec.Code != http.StatusOK {
		t.Fatalf("GET /readyz status = %d, want %d", rec.Code, http.StatusOK)
	}
	var body map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode body: %v", err)
	}
	if body["status"] != "ready" {
		t.Fatalf("status = %q, want ready", body["status"])
	}
}

type detailingReadiness map[string]string

func (d detailingReadiness) Ready(context.Context) error {
	return nil
}

func (d detailingReadiness) ReadinessDetails(context.Context) (map[string]string, error) {
	return d, nil
}

func TestReadyzReportsReadinessDetails(t *testing.T) {
	t.Parallel()
	h := newTestHandler(t, detailingReadiness{"accounting_mode": "real"})
	rec := doRequest(t, h, http.MethodGet, "/readyz")

	if rec.Code != http.StatusOK {
		t.Fatalf("GET /readyz status = %d, want %d", rec.Code, http.StatusOK)
	}
	var body map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode body: %v", err)
	}
	if body["status"] != "ready" || body["accounting_mode"] != "real" {
		t.Fatalf("readyz body = %v, want ready and accounting_mode real", body)
	}
}

func TestHealthzAndReadyzMethodNotAllowed(t *testing.T) {
	t.Parallel()
	h := newTestHandler(t, ReadinessFunc(func(context.Context) error { return nil }))

	for _, path := range []string{"/healthz", "/readyz"} {
		rec := doRequest(t, h, http.MethodPost, path)

		if rec.Code != http.StatusMethodNotAllowed {
			t.Fatalf("POST %s status = %d, want %d", path, rec.Code, http.StatusMethodNotAllowed)
		}
		allow := rec.Header().Get("Allow")
		if !strings.Contains(allow, http.MethodGet) || !strings.Contains(allow, http.MethodHead) {
			t.Fatalf("POST %s Allow = %q, want GET and HEAD", path, allow)
		}
		if ct := rec.Header().Get("Content-Type"); ct != api.ProblemMediaType {
			t.Fatalf("POST %s Content-Type = %q, want problem", path, ct)
		}
	}
}

func TestRequestIDEchoesSafeIncoming(t *testing.T) {
	t.Parallel()
	h := newTestHandler(t, ReadinessFunc(func(context.Context) error { return nil }))
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/missing", http.NoBody)
	req.Header.Set(requestIDHeader, "abc-123.xyz")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if got := rec.Header().Get(requestIDHeader); got != "abc-123.xyz" {
		t.Fatalf("echoed X-Request-Id = %q, want %q", got, "abc-123.xyz")
	}
}

func TestRequestIDGeneratesWhenAbsent(t *testing.T) {
	t.Parallel()
	h := newTestHandler(t, ReadinessFunc(func(context.Context) error { return nil }))
	rec := doRequest(t, h, http.MethodGet, "/missing")

	if got := rec.Header().Get(requestIDHeader); !safeRequestID(got) {
		t.Fatalf("generated X-Request-Id = %q, want a safe id", got)
	}
}

func TestRequestIDRejectsUnsafeIncoming(t *testing.T) {
	t.Parallel()
	h := newTestHandler(t, ReadinessFunc(func(context.Context) error { return nil }))
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/missing", http.NoBody)
	req.Header.Set(requestIDHeader, "bad id with spaces")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if got := rec.Header().Get(requestIDHeader); got == "bad id with spaces" {
		t.Fatalf("unsafe incoming id was echoed unchanged: %q", got)
	}
}

func TestRequestIDAttachesSlogContext(t *testing.T) {
	t.Parallel()
	var logs bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logs, nil))

	h := New(clock.NewFixedClock(time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)),
		ReadinessFunc(func(context.Context) error { return nil }), logger,
		auth.NewStaticResolver(fixedPrincipal()))

	// Reach the protected business route to exercise requestID after auth.
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/missing", http.NoBody)
	req.Header.Set(requestIDHeader, "req-42")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	// The context logger is attached; exercise it from a probe handler that runs
	// after requestID and principalLogger.
	var probe bytes.Buffer
	plog := slog.New(slog.NewTextHandler(&probe, nil))
	h2 := requestID(plog)(principalLogger(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		api.LoggerFrom(r.Context()).InfoContext(r.Context(), "probe")
		w.WriteHeader(http.StatusNoContent)
	})))
	preq := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", http.NoBody)
	preq = preq.WithContext(auth.WithPrincipal(preq.Context(), fixedPrincipal()))
	preq.Header.Set(requestIDHeader, "req-42")
	h2.ServeHTTP(httptest.NewRecorder(), preq)

	out := probe.String()
	for _, want := range []string{"request_id=req-42", "actor=principal-1", "office=A"} {
		if !strings.Contains(out, want) {
			t.Fatalf("probe log %q missing %q", out, want)
		}
	}
	_ = logs
}

func TestUnauthorizedProblemCarriesRequestID(t *testing.T) {
	t.Parallel()
	ready := ReadinessFunc(func(context.Context) error { return nil })
	unauth := auth.ResolverFunc(func(context.Context, *http.Request) (auth.Principal, error) {
		return auth.Principal{}, domain.ErrUnauthorized
	})
	h := newTestHandlerWithResolver(t, ready, unauth)

	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/missing", http.NoBody)
	req.Header.Set(requestIDHeader, "req-401")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated status = %d, want 401", rec.Code)
	}
	if got := rec.Header().Get(requestIDHeader); got != "req-401" {
		t.Fatalf("X-Request-Id = %q, want req-401", got)
	}
	p := decodeProblem(t, rec)
	if p.Instance != "req-401" {
		t.Fatalf("problem instance = %q, want req-401", p.Instance)
	}
}

func TestBusinessRouteRequiresAuthentication(t *testing.T) {
	t.Parallel()
	ready := ReadinessFunc(func(context.Context) error { return nil })

	unauth := auth.ResolverFunc(func(context.Context, *http.Request) (auth.Principal, error) {
		return auth.Principal{}, domain.ErrUnauthorized
	})
	rec := doRequest(t, newTestHandlerWithResolver(t, ready, unauth), http.MethodGet, "/missing")
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated status = %d, want %d", rec.Code, http.StatusUnauthorized)
	}

	authed := doRequest(t, newTestHandlerWithResolver(t, ready, auth.NewStaticResolver(fixedPrincipal())), http.MethodGet, "/missing")
	if authed.Code != http.StatusNotFound {
		t.Fatalf("authenticated status = %d, want %d", authed.Code, http.StatusNotFound)
	}
}

func TestHealthAndReadyArePublic(t *testing.T) {
	t.Parallel()
	unauth := auth.ResolverFunc(func(context.Context, *http.Request) (auth.Principal, error) {
		return auth.Principal{}, domain.ErrUnauthorized
	})
	h := newTestHandlerWithResolver(t, ReadinessFunc(func(context.Context) error { return nil }), unauth)

	if rec := doRequest(t, h, http.MethodGet, "/healthz"); rec.Code != http.StatusOK {
		t.Fatalf("healthz without auth status = %d, want 200", rec.Code)
	}
	if rec := doRequest(t, h, http.MethodGet, "/readyz"); rec.Code != http.StatusOK {
		t.Fatalf("readyz without auth status = %d, want 200", rec.Code)
	}
}

func TestSafeRequestID(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		in   string
		want bool
	}{
		{name: "letters and digits", in: "abc123", want: true},
		{name: "allowed punctuation", in: "a-b_c.d", want: true},
		{name: "empty", in: "", want: false},
		{name: "space", in: "a b", want: false},
		{name: "too long", in: strings.Repeat("a", 129), want: false},
		{name: "slash", in: "a/b", want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := safeRequestID(tt.in); got != tt.want {
				t.Fatalf("safeRequestID(%q) = %v, want %v", tt.in, got, tt.want)
			}
		})
	}
}

func TestNewRequestIDIsSafeAndUnique(t *testing.T) {
	t.Parallel()
	first := newRequestID()
	second := newRequestID()
	if !safeRequestID(first) || !safeRequestID(second) {
		t.Fatalf("newRequestID values %q, %q are not safe", first, second)
	}
	if first == second {
		t.Fatal("two generated request ids are identical")
	}
}

func TestStatusListPublicOnlyAtExactPath(t *testing.T) {
	t.Parallel()
	handler := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	srv := New(clock.RealClock{}, nil, nil, auth.NewSyntheticResolver(nil), WithStatusList(handler))
	if got := doRequest(t, srv, http.MethodGet, "/credentials/status"); got.Code != http.StatusOK {
		t.Fatalf("public list returned %d", got.Code)
	}
	if got := doRequest(t, srv, http.MethodGet, "/credentials/status/serial"); got.Code != http.StatusUnauthorized {
		t.Fatalf("unexpected public lookup %d", got.Code)
	}
}
