package registration

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

func TestE14sQuarterlyRejection(t *testing.T) {
	t.Parallel()
	fx := newE4hFixture(t, "000000975", "Mona", "Vale", "2026-04-15")
	fx.clock.Set(time.Date(2026, 6, 18, 12, 0, 0, 0, time.UTC))
	if _, err := fx.s.store.Exec(t.Context(), "UPDATE type_registration SET frequency='quarterly' WHERE reference=$1", fx.vat.Reference); err != nil {
		t.Fatal(err)
	}
	req := e4hProposeClose(t, fx, "CESS-E14S", "2026-06-18")
	reject := fx.s.request(t, tokenCheckerA, http.MethodPost, typeStatusDecisionPath(fx.app.Taxpayer.TIN, fx.vat.Reference, req.Reference, "reject"), actionBody(t, 1, "insufficient evidence"), "")
	assertStatus(t, reject, http.StatusOK)
	checkRestartedFiling(t, fx, "2026-04-15", "2026-06-30")
}

type failingClosureQueue struct{ *LocalSuspensionFilingAdapter }

func (q failingClosureQueue) QueueFinalPeriodInstruction(ctx context.Context, tx pgx.Tx, in FilingFinalPeriodInstruction) error {
	if err := q.LocalSuspensionFilingAdapter.QueueFinalPeriodInstruction(ctx, tx, in); err != nil {
		return err
	}
	return errors.New("force rollback after enqueue")
}

func TestE14sRollback(t *testing.T) {
	t.Parallel()
	fx := newE4hFixture(t, "000000976", "Tony", "Hill", "2026-06-01")
	fx.clock.Set(time.Date(2026, 6, 18, 12, 0, 0, 0, time.UTC))
	fx.sim.SeedMissingReturn(fx.app.TaxpayerRef, "vat", OutstandingReturn{"vat-2026-06", "2026-06-01", "2026-06-18", "2026-06-28"})
	fx.s.svc.deregistrationFiling = failingClosureQueue{fx.filing}
	rec := fx.s.request(t, tokenMakerA, http.MethodPost, typeStatusRequestsPath(fx.app.Taxpayer.TIN, fx.vat.Reference),
		proposeStatusBody(t, 1, TypeStatusProposalClose, "type cessation", map[string]any{"event_date": "2026-06-18", "supporting_reference": "CESS-ROLLBACK", "verification": documentaryClosureVerification("CESS-ROLLBACK", "2026-06-18")}), "")
	assertStatus(t, rec, http.StatusInternalServerError)
	fx.s.svc.deregistrationFiling = fx.filing
	dispatchClosure(t, fx.s)
	if len(fx.filing.FinalPeriodInstructions()) != 0 || len(fx.sim.PreparedReturns()) != 0 || scalarInt(t, fx.s.store, "SELECT count(*) FROM deregistration_filing_instruction") != 0 {
		t.Fatal("rollback leaked filing instruction or preparation")
	}
}

func dispatchClosure(t *testing.T, s *testServer) {
	t.Helper()
	if err := s.svc.DispatchDeregistrationFiling(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func TestE14sMonthlyVAT(t *testing.T) {
	t.Parallel()
	fx := newE4bFixture(t, "000000977", "Joy", "Vale")
	e4bProposeDeregistration(t, fx, "CESS-MONTH")
	dispatchClosure(t, fx.s)
	got := fx.filing.FinalPeriodInstructions()[0].Targets[0]
	if got.FinalPeriodStart != "2026-06-01" || got.FinalPeriodEnd != "2026-06-18" || got.DueDate != "2026-06-28" || got.CancelledFrom != "2026-07-01" {
		t.Fatal(got)
	}
}

func TestE14sOccasionalWithdrawal(t *testing.T) {
	t.Parallel()
	fx := newE4hFixture(t, "000000978", "Zoe", "Vale", "2026-04-15")
	fx.clock.Set(time.Date(2026, 6, 18, 12, 0, 0, 0, time.UTC))
	if _, err := fx.s.store.Exec(t.Context(), "UPDATE type_registration SET frequency=NULL,first_period_start=NULL,first_period_end=NULL WHERE reference=$1", fx.vat.Reference); err != nil {
		t.Fatal(err)
	}
	fx.sim.SeedReturn(fx.app.TaxpayerRef, "vat", OutstandingReturn{"trade", "2026-05-17", "2026-07-15", "2026-08-01"})
	req := e4hProposeClose(t, fx, "CESS-OCC", "2026-06-18")
	withdraw := fx.s.request(t, tokenMakerA, http.MethodPost, typeStatusDecisionPath(fx.app.Taxpayer.TIN, fx.vat.Reference, req.Reference, "withdraw"), actionBody(t, 1, "continuing"), "")
	assertStatus(t, withdraw, http.StatusOK)
	checkRestartedFiling(t, fx, "2026-05-17", "2026-07-15")
}

func checkRestartedFiling(t *testing.T, fx *e4hFixture, start, end string) {
	t.Helper()
	restarted := NewLocalSuspensionFilingAdapter()
	fx.s.svc.deregistrationFiling = restarted
	dispatchClosure(t, fx.s)
	// Lose the acknowledgement and force a real redelivery of both messages.
	if _, err := fx.s.store.Exec(t.Context(), "UPDATE deregistration_filing_instruction SET delivered_at=NULL"); err != nil {
		t.Fatal(err)
	}
	dispatchClosure(t, fx.s)
	if got := scalarString(t, fx.s.store, "SELECT string_agg(instruction, ',' ORDER BY position) FROM deregistration_filing_instruction WHERE delivered_at IS NOT NULL"); got != "truncate,restore" {
		t.Fatal(got)
	}
	truncations, restores := restarted.FinalPeriodInstructions(), restarted.RestoreInstructions()
	if len(truncations) != 1 || len(restores) != 1 || len(truncations[0].Targets) != 1 || len(restores[0].Targets) != 1 {
		t.Fatal(truncations, restores)
	}
	if restarted.received[truncations[0].Reference] != 1 || restarted.received[restores[0].Reference] != 2 {
		t.Fatal(restarted.received)
	}
	original, restored := truncations[0].Targets[0], restores[0].Targets[0]
	if original.FinalPeriodStart != start || original.FinalPeriodEnd != "2026-06-18" || restored.PeriodStart != start || restored.PeriodEnd != end || restored.Registration != fx.vat.Reference {
		t.Fatal(original, restored)
	}
}

func TestE14sRecurringBounds(t *testing.T) {
	t.Parallel()
	for frequency, want := range map[string]string{"monthly": "2026-06-01", "every_two_months": "2026-05-01", "quarterly": "2026-04-01", "semi_annual": "2026-01-01", "annual": "2025-07-01"} {
		reg := TypeRegistration{Frequency: frequency, EffectiveStart: "2025-02-17", Type: "vat"}
		got, err := buildFilingPeriodTarget(reg, "2026-06-18", "06-30", 10)
		if err != nil || got.FinalPeriodStart != want || got.CancelledFrom != "2026-07-01" || got.MissingReturns[0].PeriodStart != reg.EffectiveStart {
			t.Errorf("%s: %+v %v", frequency, got, err)
		}
	}
}

func TestE14sClosureUsesApprovedJulyFrequency(t *testing.T) {
	t.Parallel()
	f := proposeFrequency(t, tokenMakerA)
	f.act(t, tokenSupervisor, "recommend", 1, http.StatusOK)
	f.act(t, commissionerToken, "approve", 2, http.StatusOK)
	f.svc.clock.(*mutableClock).Set(time.Date(2026, 7, 18, 12, 0, 0, 0, time.UTC))
	fx := &e4hFixture{s: f.testServer, app: Application{Taxpayer: &TaxpayerSummary{TIN: f.tin}}, vat: f.reg}
	e4hProposeClose(t, fx, "CESS-JULY", "2026-07-18")
	dispatchClosure(t, f.testServer)
	target := f.svc.deregistrationFiling.(*LocalSuspensionFilingAdapter).FinalPeriodInstructions()[0].Targets[0]
	if target.Frequency != "monthly" || target.FinalPeriodStart != "2026-07-01" || target.CancelledFrom != "2026-08-01" {
		t.Fatal(target)
	}
}
