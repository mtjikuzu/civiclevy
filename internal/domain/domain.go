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
// Conflict errors also carry the rule reason, the JSON Pointer it concerns and
// a safe detail for the problem issue.
type Error struct {
	code    Code
	msg     string
	reason  Code
	pointer string
	detail  string
}

// NewError returns an Error with the given code and safe message.
func NewError(code Code, msg string) *Error {
	return &Error{code: code, msg: msg}
}

// NewConflict returns a conflict Error naming the refused rule, the JSON
// Pointer it concerns and a safe detail. Empty pointer or detail fall back to
// "/" and "conflict".
func NewConflict(reason Code, pointer, detail string) *Error {
	if reason == "" {
		reason = ReasonConflict
	}
	if pointer == "" {
		pointer = "/"
	}
	if detail == "" {
		detail = "conflict"
	}
	return &Error{code: CodeConflict, msg: detail, reason: reason, pointer: pointer, detail: detail}
}

// NewForbidden returns a forbidden Error naming the forbidden rule, the JSON
// Pointer it concerns and a safe detail. Empty pointer or detail fall back to
// "/" and "forbidden".
func NewForbidden(reason Code, pointer, detail string) *Error {
	if reason == "" {
		reason = "forbidden"
	}
	if pointer == "" {
		pointer = "/"
	}
	if detail == "" {
		detail = "forbidden"
	}
	return &Error{code: CodeForbidden, msg: detail, reason: reason, pointer: pointer, detail: detail}
}

// Error implements the error interface.
func (e *Error) Error() string {
	return string(e.code) + ": " + e.msg
}

// Code returns the stable machine code.
func (e *Error) Code() Code {
	return e.code
}

// Reason returns the conflict rule reason, or the domain code for other errors.
func (e *Error) Reason() Code {
	if e.reason != "" {
		return e.reason
	}
	return e.code
}

// Pointer returns the JSON Pointer concerned by a conflict.
func (e *Error) Pointer() string {
	if e.pointer != "" {
		return e.pointer
	}
	return "/"
}

// Detail returns the safe conflict detail.
func (e *Error) Detail() string {
	if e.detail != "" {
		return e.detail
	}
	return e.msg
}

// Conflict reports the structured rule for a conflict Error, or a forbidden
// Error that names its forbidden rule. A plain forbidden Error carries no rule
// so callers keep the generic problem shape.
func (e *Error) Conflict() ConflictInfo {
	reason := e.Reason()
	if e.code != CodeConflict && (e.code != CodeForbidden || e.reason == "") {
		reason = ""
	}
	return ConflictInfo{Pointer: e.Pointer(), Reason: reason, Detail: e.Detail()}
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
	ErrConflict     = NewConflict(ReasonConflict, "/", "conflict")
	ErrInvalid      = NewError(CodeInvalid, "invalid")
	ErrUnavailable  = NewError(CodeUnavailable, "unavailable")
)
