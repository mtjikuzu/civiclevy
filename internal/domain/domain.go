// Package domain holds leaf value types shared by every feature slice.
// It imports the standard library only and carries no behaviour beyond pure
// value construction and validation of those values.
package domain

import (
	"errors"
	"log/slog"
)

// TIN is a taxpayer identification number. Its format and check algorithm are
// supplied by the country pack, so TIN never validates itself: callers build
// one through NewTIN with the pack's validator.
type TIN string

// ReasonTINReuseForbidden is shared by registration problems and import rows.
const ReasonTINReuseForbidden = "ERR_TIN_REUSE_FORBIDDEN"

// ErrTINReuseForbidden rejects a claim without identifying the prior holder.
var ErrTINReuseForbidden = errors.New("TIN is permanently reserved")

// TerminalTaxpayerStatus includes dissolution, recorded as deregistration.
func TerminalTaxpayerStatus(status string) bool {
	return status == "deceased" || status == "deregistered" || status == "merged"
}

// TINValidator reports whether a candidate TIN satisfies the pack's format
// and check algorithm.
type TINValidator interface {
	// ValidTIN reports whether s is a syntactically valid TIN.
	ValidTIN(s string) bool
}

// NewTIN returns s as a TIN when v accepts it, or an invalid-value error
// otherwise.
func NewTIN(s string, v TINValidator) (TIN, error) {
	if v == nil {
		return "", NewError(CodeInvalid, "missing TIN validator")
	}
	if !v.ValidTIN(s) {
		return "", NewError(CodeInvalid, "invalid TIN")
	}
	return TIN(s), nil
}

// String returns the TIN value.
func (t TIN) String() string {
	return string(t)
}

// LogValue redacts the TIN so national identifiers never reach the log.
func (t TIN) LogValue() slog.Value {
	return slog.StringValue("REDACTED")
}

// PrincipalID is an opaque, stable identifier of a verified actor.
type PrincipalID string

// String returns the principal identifier.
func (p PrincipalID) String() string {
	return string(p)
}

// Code is a stable, machine-readable reason or error kind. It is the value
// carried in problem responses and matched by handlers.
type Code string

// Stable machine codes shared across slices.
const (
	CodeBadRequest   Code = "bad_request"
	CodeUnauthorized Code = "unauthorized"
	CodeForbidden    Code = "forbidden"
	CodeNotFound     Code = "not_found"
	CodeConflict     Code = "conflict"
	CodeInvalid      Code = "invalid"
	CodeUnavailable  Code = "unavailable"
)

// Error is a domain error carrying a stable machine code and a safe message.
type Error struct {
	code Code
	msg  string
}

// NewError returns an Error with the given code and safe message.
func NewError(code Code, msg string) *Error {
	return &Error{code: code, msg: msg}
}

// Error implements the error interface.
func (e *Error) Error() string {
	return string(e.code) + ": " + e.msg
}

// Code returns the stable machine code.
func (e *Error) Code() Code {
	return e.code
}

// Is reports whether target is a domain Error with the same code, so callers
// can match sentinel errors with errors.Is regardless of which message a
// wrapped error carries.
func (e *Error) Is(target error) bool {
	t, ok := target.(*Error)
	return ok && t.code == e.code
}

// Sentinel errors for the stable codes. Handlers map these to HTTP statuses.
var (
	ErrBadRequest   = NewError(CodeBadRequest, "bad request")
	ErrUnauthorized = NewError(CodeUnauthorized, "unauthenticated")
	ErrForbidden    = NewError(CodeForbidden, "forbidden")
	ErrNotFound     = NewError(CodeNotFound, "not found")
	ErrConflict     = NewError(CodeConflict, "conflict")
	ErrInvalid      = NewError(CodeInvalid, "invalid")
	ErrUnavailable  = NewError(CodeUnavailable, "unavailable")
)
