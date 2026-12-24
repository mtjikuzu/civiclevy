package filing_test

import (
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/filing"
)

func TestClockObligationStatesAndDayCounts(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name       string
		obligation filing.Obligation
		today      string
		state      string
		remaining  *int
		overdue    *int
		failed     bool
	}{
		{
			name: "scheduled before window opens",
			obligation: filing.Obligation{OpensOn: "2027-01-02", EffectiveDueDate: "2027-01-20",
				State: "scheduled"},
			today: "2027-01-01", state: "scheduled", remaining: intPtr(19),
		},
		{
			name: "opens on the day",
			obligation: filing.Obligation{OpensOn: "2027-01-01", EffectiveDueDate: "2027-01-20",
				State: "scheduled"},
			today: "2027-01-01", state: "open", remaining: intPtr(19),
		},
		{
			name: "open still on the due date",
			obligation: filing.Obligation{OpensOn: "2027-01-01", EffectiveDueDate: "2027-01-20",
				State: "open"},
			today: "2027-01-20", state: "open", remaining: intPtr(0),
		},
		{
			name: "day after the due date is overdue",
			obligation: filing.Obligation{OpensOn: "2027-01-01", EffectiveDueDate: "2027-01-20",
				State: "open"},
			today: "2027-01-21", state: "overdue", overdue: intPtr(1),
		},
		{
			name: "escalated after the due date stays escalated",
			obligation: filing.Obligation{OpensOn: "2027-01-01", EffectiveDueDate: "2027-01-20",
				State: "escalated"},
			today: "2027-04-21", state: "escalated", overdue: intPtr(91),
		},
		{
			name: "extension moves a stored overdue back to open",
			obligation: filing.Obligation{OpensOn: "2027-01-01", EffectiveDueDate: "2027-02-19",
				State: "overdue"},
			today: "2027-01-21", state: "open", remaining: intPtr(29),
		},
		{
			name: "filed is terminal and carries no day count",
			obligation: filing.Obligation{OpensOn: "2027-01-01", EffectiveDueDate: "2027-01-20",
				State: "filed"},
			today: "2027-01-21", state: "filed",
		},
		{
			name: "cancelled is terminal",
			obligation: filing.Obligation{OpensOn: "2027-01-01", EffectiveDueDate: "2027-01-20",
				State: "cancelled"},
			today: "2027-01-01", state: "cancelled",
		},
		{
			name: "waived is terminal",
			obligation: filing.Obligation{OpensOn: "2027-01-01", EffectiveDueDate: "2027-01-20",
				State: "waived"},
			today: "2027-01-01", state: "waived",
		},
		{
			name: "invalid today fails",
			obligation: filing.Obligation{OpensOn: "2027-01-01", EffectiveDueDate: "2027-01-20",
				State: "open"},
			today: "bad", failed: true,
		},
		{
			name: "invalid opens_on fails",
			obligation: filing.Obligation{OpensOn: "bad", EffectiveDueDate: "2027-01-20",
				State: "open"},
			today: "2027-01-01", failed: true,
		},
		{
			name: "invalid effective due date fails",
			obligation: filing.Obligation{OpensOn: "2027-01-01", EffectiveDueDate: "bad",
				State: "open"},
			today: "2027-01-01", failed: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := filing.ClockObligation(tc.obligation, tc.today)
			if tc.failed {
				if err == nil {
					t.Fatalf("ClockObligation = %+v, want error", got)
				}
				return
			}
			if err != nil {
				t.Fatalf("ClockObligation: %v", err)
			}
			if got.State != tc.state || !equalIntPtr(got.DaysRemaining, tc.remaining) ||
				!equalIntPtr(got.DaysOverdue, tc.overdue) {
				t.Fatalf("ClockObligation = %+v, want state %s remaining %v overdue %v",
					got, tc.state, tc.remaining, tc.overdue)
			}
		})
	}
}

func intPtr(v int) *int { return &v }

func equalIntPtr(left, right *int) bool {
	if left == nil || right == nil {
		return left == nil && right == nil
	}
	return *left == *right
}

func TestDecodeObligationCursorRejectsMalformedPositions(t *testing.T) {
	t.Parallel()
	cursor := filing.ObligationCursor{Due: "2027-01-20", PeriodStart: "2026-12-15", Reference: "ob-1"}
	encoded := filing.EncodeObligationCursor(cursor)
	got, err := filing.DecodeObligationCursor(encoded)
	if err != nil || got != cursor {
		t.Fatalf("DecodeObligationCursor(%q) = %+v, %v, want %+v", encoded, got, err, cursor)
	}
	if empty, err := filing.DecodeObligationCursor(""); err != nil || empty != (filing.ObligationCursor{}) {
		t.Fatalf("empty cursor = %+v, %v", empty, err)
	}
	for _, raw := range []string{"not-base64!", "e30", filing.EncodeObligationCursor(
		filing.ObligationCursor{Due: "bad", PeriodStart: "2026-12-15", Reference: "ob-1"})} {
		if _, err := filing.DecodeObligationCursor(raw); err == nil {
			t.Fatalf("DecodeObligationCursor(%q) = nil error, want refusal", raw)
		}
	}
}
