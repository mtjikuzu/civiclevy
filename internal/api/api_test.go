package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/mtjikuzu/civiclevy/internal/domain"
)

func TestWriteProblemFull(t *testing.T) {
	t.Parallel()
	rec := httptest.NewRecorder()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/x", http.NoBody)

	WriteProblem(rec, req, Problem{
		Type:     "https://example.test/probs/validation",
		Title:    "Validation failed",
		Status:   http.StatusUnprocessableEntity,
		Detail:   "safe detail",
		Instance: "req-1",
		Errors: []FieldError{
			{Pointer: "/applicant/national_id", Reason: "tin_invalid", Detail: "not a TIN"},
		},
	})

	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusUnprocessableEntity)
	}
	if ct := rec.Header().Get("Content-Type"); ct != ProblemMediaType {
		t.Fatalf("Content-Type = %q, want %q", ct, ProblemMediaType)
	}

	var body Problem
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode body %q: %v", rec.Body.String(), err)
	}
	if body.Type != "https://example.test/probs/validation" {
		t.Fatalf("type = %q", body.Type)
	}
	if body.Title != "Validation failed" {
		t.Fatalf("title = %q", body.Title)
	}
	if body.Status != http.StatusUnprocessableEntity {
		t.Fatalf("status field = %d", body.Status)
	}
	if len(body.Errors) != 1 || body.Errors[0].Pointer != "/applicant/national_id" {
		t.Fatalf("errors = %#v", body.Errors)
	}
}

func TestWriteProblemDefaultsAndOmissions(t *testing.T) {
	t.Parallel()
	rec := httptest.NewRecorder()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/x", http.NoBody)

	WriteProblem(rec, req, Problem{Status: http.StatusNotFound})

	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d", rec.Code)
	}
	if body := rec.Body.String(); body != "{\"type\":\"about:blank\",\"title\":\"Not Found\",\"status\":404}\n" {
		t.Fatalf("body = %q, want defaults with no detail/instance/errors", body)
	}
}

func TestWriteProblemHEADWritesNoBody(t *testing.T) {
	t.Parallel()
	rec := httptest.NewRecorder()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodHead, "/x", http.NoBody)

	WriteProblem(rec, req, Problem{Status: http.StatusNotFound})

	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d", rec.Code)
	}
	if rec.Body.Len() != 0 {
		t.Fatalf("HEAD body = %q, want empty", rec.Body.String())
	}
}

func TestStatusMapping(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		err  error
		want int
	}{
		{name: "nil", err: nil, want: http.StatusOK},
		{name: "bad request", err: domain.ErrBadRequest, want: http.StatusBadRequest},
		{name: "unauthorized", err: domain.ErrUnauthorized, want: http.StatusUnauthorized},
		{name: "forbidden", err: domain.ErrForbidden, want: http.StatusForbidden},
		{name: "not found", err: domain.ErrNotFound, want: http.StatusNotFound},
		{name: "conflict", err: domain.ErrConflict, want: http.StatusConflict},
		{name: "invalid", err: domain.NewError(domain.CodeInvalid, "bad tin"), want: http.StatusUnprocessableEntity},
		{name: "unavailable", err: domain.ErrUnavailable, want: http.StatusServiceUnavailable},
		{name: "wrapped conflict", err: errors.Join(errors.New("ctx"), domain.ErrConflict), want: http.StatusConflict},
		{name: "body too large", err: ErrBodyTooLarge, want: http.StatusRequestEntityTooLarge},
		{name: "bad json", err: ErrBadJSON, want: http.StatusBadRequest},
		{name: "multiple values", err: ErrMultipleJSONValues, want: http.StatusBadRequest},
		{name: "unknown", err: errors.New("boom"), want: http.StatusInternalServerError},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := Status(tt.err); got != tt.want {
				t.Fatalf("Status(%v) = %d, want %d", tt.err, got, tt.want)
			}
		})
	}
}

func TestDecodeJSONValid(t *testing.T) {
	t.Parallel()
	var got struct {
		Name string `json:"name"`
	}
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/x",
		strings.NewReader(`{"name":"Example"}`))

	if err := DecodeJSON(req, &got); err != nil {
		t.Fatalf("DecodeJSON = %v, want nil", err)
	}
	if got.Name != "Example" {
		t.Fatalf("Name = %q, want Example", got.Name)
	}
}

func TestDecodeJSONUnknownFieldRejected(t *testing.T) {
	t.Parallel()
	var got struct {
		Name string `json:"name"`
	}
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/x",
		strings.NewReader(`{"name":"x","secret":"leak"}`))

	err := DecodeJSON(req, &got)
	if !errors.Is(err, ErrBadJSON) {
		t.Fatalf("DecodeJSON = %v, want ErrBadJSON", err)
	}
}

func TestDecodeJSONSingleObjectOnly(t *testing.T) {
	t.Parallel()
	var got struct {
		Name string `json:"name"`
	}
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/x",
		strings.NewReader(`{"name":"x"}{"name":"y"}`))

	err := DecodeJSON(req, &got)
	if !errors.Is(err, ErrMultipleJSONValues) {
		t.Fatalf("DecodeJSON = %v, want ErrMultipleJSONValues", err)
	}
}

func TestDecodeJSONMalformedAndEmpty(t *testing.T) {
	t.Parallel()
	for _, body := range []string{``, `{`, `not json`} {
		var got struct {
			Name string `json:"name"`
		}
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/x", strings.NewReader(body))
		err := DecodeJSON(req, &got)
		if !errors.Is(err, ErrBadJSON) {
			t.Fatalf("DecodeJSON(%q) = %v, want ErrBadJSON", body, err)
		}
	}
}

func TestDecodeJSONBodyTooLarge(t *testing.T) {
	t.Parallel()
	var got struct {
		Name string `json:"name"`
	}
	body := `{"name":"` + strings.Repeat("x", MaxRequestBytes) + `"}`
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/x", strings.NewReader(body))

	err := DecodeJSON(req, &got)
	if !errors.Is(err, ErrBodyTooLarge) {
		t.Fatalf("DecodeJSON = %v, want ErrBodyTooLarge", err)
	}
}

func TestRequestIDContextRoundTrip(t *testing.T) {
	t.Parallel()
	ctx := WithRequestID(t.Context(), "abc-123")
	if got := RequestID(ctx); got != "abc-123" {
		t.Fatalf("RequestID = %q, want abc-123", got)
	}
	if got := RequestID(t.Context()); got != "" {
		t.Fatalf("RequestID without value = %q, want empty", got)
	}
}

func TestRequestMetadataContextRoundTrip(t *testing.T) {
	t.Parallel()
	if got := RequestMetadataFrom(t.Context()); got != (RequestMetadata{}) {
		t.Fatalf("RequestMetadataFrom without value = %+v, want empty", got)
	}
	metadata := RequestMetadata{SessionReference: "session-1", ClientAddress: "203.0.113.7"}
	ctx := WithRequestMetadata(t.Context(), metadata)
	if got := RequestMetadataFrom(ctx); got != metadata {
		t.Fatalf("RequestMetadataFrom = %+v, want %+v", got, metadata)
	}
	if got := SessionReference(ctx); got != metadata.SessionReference {
		t.Fatalf("SessionReference = %q, want %q", got, metadata.SessionReference)
	}
	if got := ClientAddress(ctx); got != metadata.ClientAddress {
		t.Fatalf("ClientAddress = %q, want %q", got, metadata.ClientAddress)
	}
}

func TestLoggerContextRoundTrip(t *testing.T) {
	t.Parallel()
	l := slog.New(slog.DiscardHandler)
	ctx := WithLogger(t.Context(), l)
	if LoggerFrom(ctx) != l {
		t.Fatalf("LoggerFrom returned a different logger")
	}
	if LoggerFrom(context.Background()) == nil {
		t.Fatal("LoggerFrom without value = nil, want slog.Default")
	}
}

type emptyConflictError struct {
	info domain.ConflictInfo
}

func (e emptyConflictError) Error() string                 { return "conflict" }
func (e emptyConflictError) Conflict() domain.ConflictInfo { return e.info }

func TestSafeDetailMapsEveryStatus(t *testing.T) {
	t.Parallel()
	tests := []struct {
		status int
		want   string
	}{
		{http.StatusBadRequest, "invalid request body"},
		{http.StatusUnauthorized, "authentication required"},
		{http.StatusForbidden, "forbidden"},
		{http.StatusNotFound, "not found"},
		{http.StatusConflict, "conflict"},
		{http.StatusRequestEntityTooLarge, "request body too large"},
		{http.StatusUnprocessableEntity, "invalid input"},
		{http.StatusServiceUnavailable, "service unavailable"},
		{http.StatusInternalServerError, "internal server error"},
	}
	for _, tt := range tests {
		if got := SafeDetail(tt.status); got != tt.want {
			t.Errorf("SafeDetail(%d) = %q, want %q", tt.status, got, tt.want)
		}
	}
}

func TestConflictFieldsAndErrorProblem(t *testing.T) {
	t.Parallel()
	_, ok := ConflictFields(domain.ErrNotFound)
	if ok {
		t.Fatal("non-conflict error produced conflict fields")
	}
	if _, ok := ConflictFields(errors.New("plain")); ok {
		t.Fatal("plain error produced conflict fields")
	}
	fields, ok := ConflictFields(domain.NewConflict(domain.ReasonStaleRevision, "/revision", "stale"))
	if !ok || len(fields) != 1 || fields[0].Pointer != "/revision" ||
		fields[0].Reason != string(domain.ReasonStaleRevision) || fields[0].Detail != "stale" {
		t.Fatalf("conflict fields = %+v, %v", fields, ok)
	}
	fields, ok = ConflictFields(emptyConflictError{info: domain.ConflictInfo{Reason: domain.ReasonInvalidState}})
	if !ok || len(fields) != 1 || fields[0].Pointer != "/" || fields[0].Detail != "conflict" {
		t.Fatalf("fallback conflict fields = %+v, %v", fields, ok)
	}
	if _, ok := ConflictFields(emptyConflictError{}); ok {
		t.Fatal("empty conflict reason produced fields")
	}
}

func TestWriteErrorProblemConflictAndOtherErrors(t *testing.T) {
	t.Parallel()
	conflictRec := httptest.NewRecorder()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/x", http.NoBody)
	WriteErrorProblem(conflictRec, req, domain.NewConflict(domain.ReasonStaleRevision, "/revision", "stale"))
	if conflictRec.Code != http.StatusConflict {
		t.Fatalf("conflict status = %d", conflictRec.Code)
	}
	var conflict Problem
	if err := json.Unmarshal(conflictRec.Body.Bytes(), &conflict); err != nil {
		t.Fatal(err)
	}
	if conflict.Detail != "conflict" || len(conflict.Errors) != 1 || conflict.Errors[0].Reason != string(domain.ReasonStaleRevision) {
		t.Fatalf("conflict problem = %+v", conflict)
	}
	notFoundRec := httptest.NewRecorder()
	WriteErrorProblem(notFoundRec, req, domain.ErrNotFound)
	if notFoundRec.Code != http.StatusNotFound {
		t.Fatalf("not found status = %d", notFoundRec.Code)
	}
	var notFound Problem
	if err := json.Unmarshal(notFoundRec.Body.Bytes(), &notFound); err != nil {
		t.Fatal(err)
	}
	if notFound.Detail != "not found" || len(notFound.Errors) != 0 {
		t.Fatalf("not found problem = %+v", notFound)
	}
	plainForbiddenRec := httptest.NewRecorder()
	WriteErrorProblem(plainForbiddenRec, req, domain.ErrForbidden)
	if plainForbiddenRec.Code != http.StatusForbidden {
		t.Fatalf("plain forbidden status = %d", plainForbiddenRec.Code)
	}
	var plainForbidden Problem
	if err := json.Unmarshal(plainForbiddenRec.Body.Bytes(), &plainForbidden); err != nil {
		t.Fatal(err)
	}
	if plainForbidden.Detail != "forbidden" || len(plainForbidden.Errors) != 0 {
		t.Fatalf("plain forbidden problem = %+v", plainForbidden)
	}
	namedForbiddenRec := httptest.NewRecorder()
	WriteErrorProblem(namedForbiddenRec, req,
		domain.NewForbidden(domain.ReasonRoleMissing, "/roles", "caller lacks the role"))
	if namedForbiddenRec.Code != http.StatusForbidden {
		t.Fatalf("named forbidden status = %d", namedForbiddenRec.Code)
	}
	var namedForbidden Problem
	if err := json.Unmarshal(namedForbiddenRec.Body.Bytes(), &namedForbidden); err != nil {
		t.Fatal(err)
	}
	if namedForbidden.Detail != "forbidden" || len(namedForbidden.Errors) != 1 ||
		namedForbidden.Errors[0].Pointer != "/roles" ||
		namedForbidden.Errors[0].Reason != string(domain.ReasonRoleMissing) ||
		namedForbidden.Errors[0].Detail != "caller lacks the role" {
		t.Fatalf("named forbidden problem = %+v", namedForbidden)
	}
}

func TestTransactionRollbackProblem(t *testing.T) {
	t.Parallel()
	for _, code := range []string{"40P01", "40001"} {
		err := fmt.Errorf("save claim: %w", &pgconn.PgError{Code: code, Message: "private database detail"})
		rec := httptest.NewRecorder()
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/", http.NoBody)
		WriteErrorProblem(rec, req, err)
		if Status(err) != http.StatusServiceUnavailable || rec.Code != http.StatusServiceUnavailable ||
			rec.Header().Get("Retry-After") != "1" || strings.Contains(rec.Body.String(), "private") {
			t.Errorf("%s: status %d headers %v problem %s", code, rec.Code, rec.Header(), rec.Body)
			continue
		}
		var p Problem
		if err := json.Unmarshal(rec.Body.Bytes(), &p); err != nil || len(p.Errors) != 1 ||
			p.Errors[0].Reason != "transaction_retry" || p.Errors[0].Pointer != "/" {
			t.Errorf("%s: problem = %+v, err = %v", code, p, err)
		}
	}
}
