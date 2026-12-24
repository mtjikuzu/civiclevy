package domain

import (
	"errors"
	"log/slog"
	"testing"
)

type tinValidatorFunc func(string) bool

func (f tinValidatorFunc) ValidTIN(s string) bool { return f(s) }

func TestNewTIN(t *testing.T) {
	t.Parallel()

	acceptAll := tinValidatorFunc(func(string) bool { return true })
	rejectAll := tinValidatorFunc(func(string) bool { return false })

	tests := []struct {
		name      string
		value     string
		validator TINValidator
		want      TIN
		wantErr   bool
	}{
		{name: "accepted value", value: "000000012", validator: acceptAll, want: "000000012"},
		{name: "rejected value", value: "bad", validator: rejectAll, wantErr: true},
		{name: "empty value", value: "", validator: acceptAll, want: ""},
		{name: "nil validator", value: "000000012", validator: nil, wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := NewTIN(tt.value, tt.validator)
			if tt.wantErr {
				if err == nil {
					t.Fatalf("NewTIN(%q) = %q, want error", tt.value, got)
				}
				if !errors.Is(err, ErrInvalid) {
					t.Fatalf("NewTIN error = %v, want invalid code", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("NewTIN(%q) = error %v, want %q", tt.value, err, tt.want)
			}
			if got != tt.want {
				t.Fatalf("NewTIN(%q) = %q, want %q", tt.value, got, tt.want)
			}
		})
	}
}

func TestTINString(t *testing.T) {
	t.Parallel()
	got, err := NewTIN("000000012", tinValidatorFunc(func(string) bool { return true }))
	if err != nil {
		t.Fatalf("NewTIN: %v", err)
	}
	if got.String() != "000000012" {
		t.Fatalf("TIN.String() = %q, want %q", got.String(), "000000012")
	}
}

func TestTINLogValueRedacts(t *testing.T) {
	t.Parallel()
	tin, err := NewTIN("000000012", tinValidatorFunc(func(string) bool { return true }))
	if err != nil {
		t.Fatalf("NewTIN: %v", err)
	}
	got := tin.LogValue()
	if got.Kind() != slog.KindString {
		t.Fatalf("LogValue kind = %v, want string", got.Kind())
	}
	if got.String() == "000000012" {
		t.Fatalf("LogValue leaked the TIN: %q", got.String())
	}
	if got.String() != "REDACTED" {
		t.Fatalf("LogValue = %q, want REDACTED", got.String())
	}
}

func TestPrincipalIDString(t *testing.T) {
	t.Parallel()
	if got := PrincipalID("principal-1").String(); got != "principal-1" {
		t.Fatalf("PrincipalID.String() = %q, want %q", got, "principal-1")
	}
}

func TestErrorIsMatchesByCode(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		err    error
		target error
		want   bool
	}{
		{name: "same code", err: NewError(CodeConflict, "different content"), target: ErrConflict, want: true},
		{name: "same sentinel", err: ErrForbidden, target: ErrForbidden, want: true},
		{name: "different code", err: NewError(CodeInvalid, "bad"), target: ErrConflict, want: false},
		{name: "wrapped", err: errors.Join(errors.New("outer"), NewError(CodeNotFound, "missing")), target: ErrNotFound, want: true},
		{name: "non domain target", err: ErrNotFound, target: errors.New("other"), want: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := errors.Is(tt.err, tt.target); got != tt.want {
				t.Fatalf("errors.Is(%v, %v) = %v, want %v", tt.err, tt.target, got, tt.want)
			}
		})
	}
}

func TestErrorCodeAndMessage(t *testing.T) {
	t.Parallel()
	e := NewError(CodeConflict, "stale revision")
	if e.Code() != CodeConflict {
		t.Fatalf("Code() = %q, want %q", e.Code(), CodeConflict)
	}
	if e.Error() != "conflict: stale revision" {
		t.Fatalf("Error() = %q, want %q", e.Error(), "conflict: stale revision")
	}
}

func TestSentinelErrorsAreDistinct(t *testing.T) {
	t.Parallel()
	codes := []Code{
		CodeBadRequest, CodeUnauthorized, CodeForbidden, CodeNotFound,
		CodeConflict, CodeInvalid, CodeUnavailable,
	}
	seen := map[Code]bool{}
	for _, c := range codes {
		if seen[c] {
			t.Fatalf("duplicate code %q", c)
		}
		seen[c] = true
	}
}

func TestTerminalTaxpayerStatus(t *testing.T) {
	t.Parallel()
	for status, want := range map[string]bool{
		"deceased": true, "deregistered": true, "merged": true,
		"active": false, "suspended": false, "dormant": false, "": false,
	} {
		if got := TerminalTaxpayerStatus(status); got != want {
			t.Errorf("TerminalTaxpayerStatus(%q) = %t, want %t", status, got, want)
		}
	}
}

func TestNewConflictAndConflictInfo(t *testing.T) {
	t.Parallel()
	e := NewConflict(ReasonStaleRevision, "/revision", "revision is stale")
	if e.Code() != CodeConflict || e.Reason() != ReasonStaleRevision || e.Pointer() != "/revision" ||
		e.Detail() != "revision is stale" || e.Error() != "conflict: revision is stale" {
		t.Fatalf("conflict error = %+v", e)
	}
	info := e.Conflict()
	if info.Pointer != "/revision" || info.Reason != ReasonStaleRevision || info.Detail != "revision is stale" {
		t.Fatalf("conflict info = %+v", info)
	}
	fallback := NewConflict("", "", "")
	if fallback.Reason() != ReasonConflict || fallback.Pointer() != "/" || fallback.Detail() != "conflict" {
		t.Fatalf("fallback conflict = %+v", fallback)
	}
	plain := NewError(CodeInvalid, "bad input")
	if plain.Reason() != CodeInvalid || plain.Pointer() != "/" || plain.Detail() != "bad input" ||
		plain.Conflict().Reason != "" {
		t.Fatalf("plain error conflict info = %+v", plain.Conflict())
	}
}

func TestAllConflictReasonsAreUnique(t *testing.T) {
	t.Parallel()
	seen := map[Code]bool{}
	reasons := AllConflictReasons()
	if len(reasons) == 0 {
		t.Fatal("no conflict reasons documented")
	}
	for _, reason := range reasons {
		if reason == "" || seen[reason] {
			t.Fatalf("invalid or duplicate conflict reason %q", reason)
		}
		seen[reason] = true
	}
	for _, required := range []Code{
		ReasonStaleRevision, ReasonClosureAlreadyPending, ReasonConfirmationRequired,
		ReasonClosurePaused, ReasonDuplicateHold, ReasonBankAccountInUse,
	} {
		if !seen[required] {
			t.Errorf("missing conflict reason %q", required)
		}
	}
}
