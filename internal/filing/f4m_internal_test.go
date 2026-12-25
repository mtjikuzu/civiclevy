package filing

import (
	"slices"
	"testing"
)

func TestF4mExpectedMonthsAndMonthKey(t *testing.T) {
	t.Parallel()
	months, err := expectedMonths("2026-01-01", "2027-01-01")
	if err != nil {
		t.Fatalf("expectedMonths full year: %v", err)
	}
	want := []string{
		"2026-01", "2026-02", "2026-03", "2026-04", "2026-05", "2026-06",
		"2026-07", "2026-08", "2026-09", "2026-10", "2026-11", "2026-12",
	}
	if !slices.Equal(months, want) {
		t.Fatalf("expectedMonths = %v, want %v", months, want)
	}
	if key, err := monthKey("2026-03-01"); err != nil || key != "2026-03" {
		t.Fatalf("monthKey = %q, %v; want 2026-03", key, err)
	}
	for _, tc := range [][2]string{
		{"bad", "2027-01-01"},
		{"2026-01-01", "bad"},
		{"2027-01-01", "2026-01-01"},
		{"2026-01-01", "2026-01-01"},
	} {
		if _, err := expectedMonths(tc[0], tc[1]); err == nil {
			t.Fatalf("expectedMonths(%q, %q) = nil error, want refusal", tc[0], tc[1])
		}
	}
	if _, err := monthKey("bad"); err == nil {
		t.Fatal("monthKey bad = nil error, want refusal")
	}
}
