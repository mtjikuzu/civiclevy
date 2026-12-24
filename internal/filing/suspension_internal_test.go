package filing

import "testing"

func TestF3bObligationClockState(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name                   string
		opensOn, due, extended string
		day, want              string
	}{
		{name: "before window opens", opensOn: "2026-12-01", due: "2026-12-21", day: "2026-11-30", want: ObligationScheduled},
		{name: "on opening day", opensOn: "2026-12-01", due: "2026-12-21", day: "2026-12-01", want: ObligationOpen},
		{name: "on due date", opensOn: "2026-12-01", due: "2026-12-21", day: "2026-12-21", want: ObligationOpen},
		{name: "after due date", opensOn: "2026-12-01", due: "2026-12-21", day: "2026-12-22", want: ObligationOverdue},
		{name: "extended due date", opensOn: "2026-12-01", due: "2026-12-21", extended: "2027-01-15", day: "2026-12-22", want: ObligationOpen},
		{name: "after extended due", opensOn: "2026-12-01", due: "2026-12-21", extended: "2027-01-15", day: "2027-01-16", want: ObligationOverdue},
	}
	for _, tc := range cases {
		if got := obligationClockState(tc.opensOn, tc.due, tc.extended, tc.day); got != tc.want {
			t.Fatalf("%s: clock state = %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestF3bLifecyclePayloadSchemas(t *testing.T) {
	t.Parallel()
	if got := (ObligationCancelledPayload{}).Schema(); got.SchemaID != "ObligationCancelled" || got.SchemaVersion != 1 {
		t.Fatalf("cancelled schema = %+v", got)
	}
	if got := (ObligationRestoredPayload{}).Schema(); got.SchemaID != "ObligationRestored" || got.SchemaVersion != 1 {
		t.Fatalf("restored schema = %+v", got)
	}
}
