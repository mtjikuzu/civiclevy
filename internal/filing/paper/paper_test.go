package paper

import (
	"slices"
	"testing"
)

func TestF7aPaperOfficerRoles(t *testing.T) {
	t.Parallel()
	want := []string{
		"capture_officer", "capture_supervisor", "dispatch_officer", "intake_officer",
	}
	got := OfficerRoles()
	if !slices.Equal(got, want) {
		t.Fatalf("OfficerRoles() = %v, want %v", got, want)
	}
	if !slices.IsSorted(got) || len(slices.Compact(slices.Clone(got))) != len(want) {
		t.Fatalf("OfficerRoles() = %v, want unique sorted codes", got)
	}
}
