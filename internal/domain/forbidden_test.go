package domain

import "testing"

func TestNewForbiddenCarriesReasonAndAllReasonsAreUnique(t *testing.T) {
	t.Parallel()
	err := NewForbidden(ReasonRoleMissing, "/roles", "caller lacks the role")
	if err.Code() != CodeForbidden || err.Reason() != ReasonRoleMissing || err.Pointer() != "/roles" ||
		err.Detail() != "caller lacks the role" {
		t.Fatalf("forbidden error = %+v", err)
	}
	info := err.Conflict()
	if info.Reason != ReasonRoleMissing || info.Pointer != "/roles" || info.Detail == "" {
		t.Fatalf("forbidden info = %+v", info)
	}
	fallback := NewForbidden("", "", "")
	if fallback.Reason() != "forbidden" || fallback.Pointer() != "/" || fallback.Detail() != "forbidden" {
		t.Fatalf("fallback forbidden = %+v", fallback)
	}
	if info := ErrForbidden.Conflict(); info.Reason != "" {
		t.Fatalf("plain forbidden carries rule %q", info.Reason)
	}
	seen := map[Code]bool{}
	for _, reason := range AllForbiddenReasons() {
		if seen[reason] {
			t.Fatalf("duplicate forbidden reason %q", reason)
		}
		seen[reason] = true
	}
	for _, reason := range []Code{ReasonRoleMissing, ReasonOfficeScope} {
		if !seen[reason] {
			t.Fatalf("forbidden reasons missing %q", reason)
		}
	}
}
