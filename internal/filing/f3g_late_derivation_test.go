package filing_test

import (
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/filing"
)

func TestF3gLateDerivedOrdinaryPeriodKeepsItsOrdinaryDueDate(t *testing.T) {
	t.Parallel()
	st, pack, _ := seedDailyRegistrations(t, 2, "typereg-f3g-late")
	c := newDailyTestClock(time.Date(2027, time.April, 15, 2, 0, 0, 0, time.UTC))
	daily := filing.NewDaily(st, pack, c)
	if err := daily.RunHorizon(t.Context()); err != nil {
		t.Fatalf("RunHorizon after missed runs: %v", err)
	}
	obligations := readF3gObligations(t, st, "typereg-f3g-late")
	var march *filing.Obligation
	for i := range obligations {
		if obligations[i].PeriodStart == "2027-03-01" {
			march = &obligations[i]
		}
	}
	if march == nil {
		t.Fatalf("obligations after missed horizon = %+v, want March 2027 period", obligations)
	}
	wantDue := f1dEffectiveDue(t, pack, "2027-04-20")
	if march.EffectiveDueDate != wantDue {
		t.Fatalf("late-derived March period = due %s state %s; want ordinary due %s (no back-period grace)",
			march.EffectiveDueDate, march.State, wantDue)
	}
	if march.StatutoryDueDate != "2027-04-20" {
		t.Fatalf("late-derived March statutory due = %s, want 2027-04-20", march.StatutoryDueDate)
	}
}

func TestF3gBackPeriodGraceUsesRegistrationLearningDay(t *testing.T) {
	t.Parallel()
	pack := f1dReferencePack(t)
	got, err := filing.DeriveObligations(f3gView(), pack, "2026-12-15")
	if err != nil {
		t.Fatalf("DeriveObligations: %v", err)
	}
	if len(got) < 4 {
		t.Fatalf("DeriveObligations = %d periods, want at least July through October", len(got))
	}
	want := []filing.Obligation{
		{PeriodStart: "2026-07-01", EffectiveDueDate: "2026-11-09", StatutoryDueDate: "2026-08-20"},
		{PeriodStart: "2026-08-01", EffectiveDueDate: "2026-11-09", StatutoryDueDate: "2026-09-20"},
		{PeriodStart: "2026-09-01", EffectiveDueDate: "2026-11-09", StatutoryDueDate: "2026-10-20"},
		{PeriodStart: "2026-10-01", EffectiveDueDate: "2026-11-20", StatutoryDueDate: "2026-11-20"},
	}
	for i, wantObligation := range want {
		if got[i].PeriodStart != wantObligation.PeriodStart ||
			got[i].EffectiveDueDate != wantObligation.EffectiveDueDate ||
			got[i].StatutoryDueDate != wantObligation.StatutoryDueDate {
			t.Fatalf("period %d = %+v, want due %s statutory %s", i, got[i],
				wantObligation.EffectiveDueDate, wantObligation.StatutoryDueDate)
		}
	}
}
