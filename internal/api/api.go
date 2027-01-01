// Package api provides the single RFC 9457 problem writer, mapping from
// domain errors to status codes, strict JSON request decoding, and the
// request-context helpers shared across the HTTP surface.
package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"

	"github.com/mtjikuzu/civiclevy/internal/domain"
)

// ProblemMediaType is the RFC 9457 media type.
const ProblemMediaType = "application/problem+json"

// TypeBlank is the RFC 9457 default problem type for generic errors.
const TypeBlank = "about:blank"

// MaxRequestBytes bounds JSON request bodies.
const MaxRequestBytes = 1 << 20 // 1 MiB

// FieldError describes one validation failure with a JSON Pointer to the
// offending field, a stable machine reason and a safe detail.
type FieldError struct {
	Pointer string `json:"pointer"`
	Reason  string `json:"reason"`
	Detail  string `json:"detail"`
}

// Problem is an RFC 9457 problem document.
type Problem struct {
	Type     string       `json:"type"`
	Title    string       `json:"title"`
	Status   int          `json:"status"`
	Detail   string       `json:"detail,omitempty"`
	Instance string       `json:"instance,omitempty"`
	Errors   []FieldError `json:"errors,omitempty"`
}

// SafeDetail returns the safe top-level detail for a status code. Internal
// or rule text never reaches the top-level detail.
func SafeDetail(status int) string {
	switch status {
	case http.StatusBadRequest:
		return "invalid request body"
	case http.StatusUnauthorized:
		return "authentication required"
	case http.StatusForbidden:
		return "forbidden"
	case http.StatusNotFound:
		return "not found"
	case http.StatusConflict:
		return "conflict"
	case http.StatusRequestEntityTooLarge:
		return "request body too large"
	case http.StatusUnprocessableEntity:
		return "invalid input"
	case http.StatusServiceUnavailable:
		return "service unavailable"
	default:
		return "internal server error"
	}
}

// ConflictFields returns the structured issue for a conflict or forbidden
// error that names its rule. The pointer, stable machine reason and safe detail
// follow the same convention as validation issues.
func ConflictFields(err error) ([]FieldError, bool) {
	var conflict domain.ConflictError
	if !errors.As(err, &conflict) {
		return nil, false
	}
	info := conflict.Conflict()
	if info.Reason == "" {
		return nil, false
	}
	pointer := info.Pointer
	if pointer == "" {
		pointer = "/"
	}
	detail := info.Detail
	if detail == "" {
		detail = "conflict"
	}
	return []FieldError{{Pointer: pointer, Reason: string(info.Reason), Detail: detail}}, true
}

// WriteErrorProblem writes a safe problem and identifies transactions that
// PostgreSQL aborted. Only the caller can decide whether to retry a command.
func WriteErrorProblem(w http.ResponseWriter, r *http.Request, err error) {
	status := Status(err)
	fields, _ := ConflictFields(err)
	if status == http.StatusServiceUnavailable && transactionAborted(err) {
		w.Header().Set("Retry-After", "1")
		fields = []FieldError{{
			Pointer: "/", Reason: "transaction_retry",
			Detail: "The transaction was rolled back. Retry the same request after the indicated delay.",
		}}
	}
	WriteProblem(w, r, Problem{
		Type:     TypeBlank,
		Title:    http.StatusText(status),
		Status:   status,
		Detail:   SafeDetail(status),
		Instance: RequestID(r.Context()),
		Errors:   fields,
	})
}

func transactionAborted(err error) bool {
	var dbErr interface{ SQLState() string }
	return errors.As(err, &dbErr) && (dbErr.SQLState() == "40P01" || dbErr.SQLState() == "40001")
}

// WriteProblem writes p as application/problem+json with the given status.
// A HEAD request writes headers only. Internal details must already be absent
// from p; this function echoes nothing else.
func WriteProblem(w http.ResponseWriter, r *http.Request, p Problem) {
	if p.Status == 0 {
		p.Status = http.StatusInternalServerError
	}
	if p.Type == "" {
		p.Type = TypeBlank
	}
	if p.Title == "" {
		p.Title = http.StatusText(p.Status)
	}

	w.Header().Set("Content-Type", ProblemMediaType)
	w.WriteHeader(p.Status)
	if r != nil && r.Method == http.MethodHead {
		return
	}
	_ = json.NewEncoder(w).Encode(p)
}

// ErrBodyTooLarge reports a request body over MaxRequestBytes.
var ErrBodyTooLarge = errors.New("request body too large")

// ErrBadJSON reports malformed JSON, an unknown field or an empty body.
var ErrBadJSON = errors.New("invalid JSON request body")

// ErrMultipleJSONValues reports more than one JSON value in the body.
var ErrMultipleJSONValues = errors.New("request body must contain one JSON value")

// Status maps an error to an HTTP status code. Unknown errors map to 500 so
// internal details are never reflected in a status choice.
func Status(err error) int {
	if err == nil {
		return http.StatusOK
	}

	if transactionAborted(err) {
		return http.StatusServiceUnavailable
	}

	var de *domain.Error
	if errors.As(err, &de) {
		switch de.Code() {
		case domain.CodeBadRequest:
			return http.StatusBadRequest
		case domain.CodeUnauthorized:
			return http.StatusUnauthorized
		case domain.CodeForbidden:
			return http.StatusForbidden
		case domain.CodeNotFound:
			return http.StatusNotFound
		case domain.CodeConflict:
			return http.StatusConflict
		case domain.CodeInvalid:
			return http.StatusUnprocessableEntity
		case domain.CodeUnavailable:
			return http.StatusServiceUnavailable
		}
	}

	switch {
	case errors.Is(err, ErrBodyTooLarge):
		return http.StatusRequestEntityTooLarge
	case errors.Is(err, ErrBadJSON), errors.Is(err, ErrMultipleJSONValues):
		return http.StatusBadRequest
	}

	return http.StatusInternalServerError
}

// DecodeJSON decodes a single JSON value from r into dst. It rejects unknown
// fields, bodies larger than MaxRequestBytes, empty bodies and trailing data.
func DecodeJSON(r *http.Request, dst any) error {
	if r == nil || r.Body == nil {
		return ErrBadJSON
	}
	r.Body = http.MaxBytesReader(nil, r.Body, RequestLimit(r))
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()

	if err := dec.Decode(dst); err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			return ErrBodyTooLarge
		}
		return ErrBadJSON
	}

	var extra any
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		return ErrMultipleJSONValues
	}
	return nil
}

type requestIDContextKey struct{}

// WithRequestID attaches a request correlation id to ctx.
func WithRequestID(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, requestIDContextKey{}, id)
}

// RequestID returns the request correlation id attached to ctx, or "".
func RequestID(ctx context.Context) string {
	id, _ := ctx.Value(requestIDContextKey{}).(string)
	return id
}

type loggerContextKey struct{}

// WithLogger attaches l to ctx for slog *Context calls.
func WithLogger(ctx context.Context, l *slog.Logger) context.Context {
	return context.WithValue(ctx, loggerContextKey{}, l)
}

// LoggerFrom returns the logger attached to ctx, or slog.Default.
func LoggerFrom(ctx context.Context) *slog.Logger {
	if l, ok := ctx.Value(loggerContextKey{}).(*slog.Logger); ok {
		return l
	}
	return slog.Default()
}

// SessionReferenceHeader carries the caller's opaque session reference for
// request attribution. It is recorded as request metadata and never used for
// authorization.
const SessionReferenceHeader = "X-Session-Reference"

// RequestMetadata is the trusted request attribution attached to a context:
// the caller's session reference and client address.
type RequestMetadata struct {
	SessionReference string
	ClientAddress    string
}

type requestMetadataContextKey struct{}

// WithRequestMetadata attaches m to ctx.
func WithRequestMetadata(ctx context.Context, m RequestMetadata) context.Context {
	return context.WithValue(ctx, requestMetadataContextKey{}, m)
}

// RequestMetadataFrom returns the request metadata attached to ctx, or the
// zero value.
func RequestMetadataFrom(ctx context.Context) RequestMetadata {
	m, _ := ctx.Value(requestMetadataContextKey{}).(RequestMetadata)
	return m
}

// SessionReference returns the session reference attached to ctx, or "".
func SessionReference(ctx context.Context) string {
	return RequestMetadataFrom(ctx).SessionReference
}

// ClientAddress returns the client address attached to ctx, or "".
func ClientAddress(ctx context.Context) string {
	return RequestMetadataFrom(ctx).ClientAddress
}

type limitKey struct{}

// WithRequestLimit gives the idempotency reader and JSON decoder the same bound.
func WithRequestLimit(r *http.Request, n int64) *http.Request {
	return r.WithContext(context.WithValue(r.Context(), limitKey{}, n))
}

// RequestLimit defaults to the ordinary JSON limit.
func RequestLimit(r *http.Request) int64 {
	if n, ok := r.Context().Value(limitKey{}).(int64); ok {
		return n
	}
	return MaxRequestBytes
}
