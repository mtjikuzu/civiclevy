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

type failingClosureQueue struct{ SuspensionFilingFixture }

func (q failingClosureQueue) QueueFinalPeriodInstruction(ctx context.Context, tx pgx.Tx, in FilingFinalPeriodInstruction) error {
	if err := q.SuspensionFilingFixture.QueueFinalPeriodInstruction(ctx, tx, in); err != nil {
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
	if len(fx.filing.FinalPeriodInstructions()) != 0 || len(fx.sim.PreparedReturns()) != 0 {
		t.Fatal("rollback leaked filing instruction or preparation")
	}
	requireStoredFilingInstructionCount(t, fx.filing, fx.s.store, FilingInstructionTruncate, "", "", "", 0)
	requireStoredFilingInstructionCount(t, fx.filing, fx.s.store, FilingInstructionRestore, "", "", "", 0)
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
	statusReq := e4bProposeDeregistration(t, fx, "CESS-MONTH")
	dispatchClosure(t, fx.s)
	got := fx.filing.FinalPeriodInstructions()[0].Targets[0]
	if got.FinalPeriodStart != "2026-06-01" || got.FinalPeriodEnd != "2026-06-18" || got.DueDate != "2026-06-28" || got.CancelledFrom != "2026-07-01" {
		t.Fatal(got)
	}
	requireStoredFilingInstructionCount(t, fx.filing, fx.s.store, FilingInstructionTruncate,
		statusReq.Reference, fx.app.TaxpayerRef, "", 1)
	stored := requireStoredFinalPeriodInstruction(t, fx.filing, fx.s.store, statusReq.Reference)
	if len(stored.Targets) != 1 {
		t.Fatalf("stored targets = %+v, want one VAT target", stored.Targets)
	}
	if target := stored.Targets[0]; target.FinalPeriodStart != got.FinalPeriodStart ||
		target.FinalPeriodEnd != got.FinalPeriodEnd || target.DueDate != got.DueDate ||
		target.CancelledFrom != got.CancelledFrom {
		t.Fatalf("stored target = %+v, want %+v", target, got)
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
	restarted := newSuspensionFilingAdapter()
	fx.s.svc.deregistrationFiling = restarted
	dispatchClosure(t, fx.s)
	if restarted.DeliveryCount() != 2 {
		t.Fatalf("initial delivery count = %d, want 2", restarted.DeliveryCount())
	}
	for _, kind := range []string{FilingInstructionTruncate, FilingInstructionRestore} {
		requireStoredFilingInstructionCount(t, restarted, fx.s.store, kind, "", "", "", 1)
		requireStoredFilingDelivery(t, restarted, fx.s.store, kind, "", true)
	}
	// Lose the acknowledgement and force a real redelivery of both messages
	// into a fresh recipient so the redelivery is observable.
	if _, err := fx.s.store.Exec(t.Context(), "UPDATE deregistration_filing_instruction SET delivered_at=NULL"); err != nil {
		t.Fatal(err)
	}
	redelivered := newSuspensionFilingAdapter()
	fx.s.svc.deregistrationFiling = redelivered
	dispatchClosure(t, fx.s)
	for _, kind := range []string{FilingInstructionTruncate, FilingInstructionRestore} {
		requireStoredFilingInstructionCount(t, redelivered, fx.s.store, kind, "", "", "", 1)
		requireStoredFilingDelivery(t, redelivered, fx.s.store, kind, "", true)
	}
	truncations, restores := redelivered.FinalPeriodInstructions(), redelivered.RestoreInstructions()
	if len(truncations) != 1 || len(restores) != 1 || len(truncations[0].Targets) != 1 || len(restores[0].Targets) != 1 {
		t.Fatal(truncations, restores)
	}
	if redelivered.DeliveryOrder(truncations[0].Reference) != 1 || redelivered.DeliveryOrder(restores[0].Reference) != 2 {
		t.Fatal(redelivered.DeliveryOrder(truncations[0].Reference), redelivered.DeliveryOrder(restores[0].Reference))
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
	statusReq := e4hProposeClose(t, fx, "CESS-JULY", "2026-07-18")
	dispatchClosure(t, f.testServer)
	adapter := f.svc.deregistrationFiling.(SuspensionFilingFixture)
	target := adapter.FinalPeriodInstructions()[0].Targets[0]
	if target.Frequency != "monthly" || target.FinalPeriodStart != "2026-07-01" || target.CancelledFrom != "2026-08-01" {
		t.Fatal(target)
	}
	requireStoredFilingInstructionCount(t, adapter, f.store, FilingInstructionTruncate,
		statusReq.Reference, "", "", 1)
	stored := requireStoredFinalPeriodInstruction(t, adapter, f.store, statusReq.Reference)
	if len(stored.Targets) != 1 || stored.Targets[0].Frequency != target.Frequency ||
		stored.Targets[0].FinalPeriodStart != target.FinalPeriodStart ||
		stored.Targets[0].CancelledFrom != target.CancelledFrom {
		t.Fatalf("stored target = %+v, want %+v", stored.Targets, target)
	}
}

func TestE14sLegacyMonthlyRestoreAndMalformedDelivery(t *testing.T) {
	t.Parallel()
	fx := newE4bFixture(t, "000000979", "Erin", "Lake")
	req := e4bProposeDeregistration(t, fx, "CESS-LEGACY")
	ctx := t.Context()
	if _, err := fx.s.store.Exec(ctx, `UPDATE deregistration_filing_instruction SET payload=payload #- '{targets,0,original_period_end}' WHERE case_ref=$1`, req.Reference); err != nil {
		t.Fatal(err)
	}
	withdraw := e4bDecide(t, fx, tokenMakerA, req.Reference, "withdraw", "continued trading", "")
	assertStatus(t, withdraw, http.StatusOK)
	if view := decodeTaxpayerStatusView(t, withdraw); view.Request == nil ||
		view.Request.DecisionState != TypeStatusRequestCancelled || view.Status != TaxpayerStatusActive {
		t.Fatalf("withdrawal view = %+v", view)
	}
	dispatchClosure(t, fx.s)
	restored := fx.filing.RestoreInstructions()[0].Targets[0]
	if restored.PeriodStart != "2026-06-01" || restored.PeriodEnd != "2026-06-30" {
		t.Fatal(restored)
	}
	requireStoredFilingInstructionCount(t, fx.filing, fx.s.store, FilingInstructionTruncate, req.Reference, "", "", 1)
	requireStoredFilingInstructionCount(t, fx.filing, fx.s.store, FilingInstructionRestore, req.Reference, "", "", 1)
	for _, kind := range []string{FilingInstructionTruncate, FilingInstructionRestore} {
		requireStoredFilingDelivery(t, fx.filing, fx.s.store, kind, req.Reference, true)
	}
	storedRestore := requireStoredRestoreInstruction(t, fx.filing, fx.s.store, req.Reference)
	if len(storedRestore.Targets) != 1 || storedRestore.Targets[0].PeriodStart != "2026-06-01" ||
		storedRestore.Targets[0].PeriodEnd != "2026-06-30" {
		t.Fatalf("stored restore targets = %+v, want 2026-06-01..2026-06-30", storedRestore.Targets)
	}
	if _, err := fx.s.store.Exec(ctx, `UPDATE deregistration_filing_instruction SET delivered_at=NULL,payload='{"targets":false}' WHERE case_ref=$1`, req.Reference); err != nil {
		t.Fatal(err)
	}
	retry := newSuspensionFilingAdapter()
	fx.s.svc.deregistrationFiling = retry
	if err := fx.s.svc.DispatchDeregistrationFiling(ctx); err == nil {
		t.Fatal("accepted invalid truncate")
	}
	if retry.DeliveryCount() != 0 || len(retry.RestoreInstructions()) != 0 {
		t.Fatal("restore overtook failed truncate")
	}
	for _, kind := range []string{FilingInstructionTruncate, FilingInstructionRestore} {
		requireStoredFilingInstructionCount(t, retry, fx.s.store, kind, req.Reference, "", "", 1)
		requireStoredFilingDelivery(t, retry, fx.s.store, kind, req.Reference, false)
	}
}

func TestE14sFilingFailureLeavesInstructionRetryable(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	receiver := newSuspensionFilingAdapter()
	svc := &Service{filing: newFilingSimulation()}
	for _, kind := range []string{FilingInstructionRestore, FilingInstructionTruncate} {
		if err := svc.receiveFiling(ctx, receiver, "case", kind, []byte("{")); err == nil {
			t.Fatal("accepted malformed instruction", kind)
		}
	}
	if err := svc.receiveFiling(ctx, receiver, "case", FilingInstructionTruncate, []byte(`{"targets":[{"due_date":"bad","missing_returns":[{}]}]}`)); err == nil {
		t.Fatal("accepted invalid deadline")
	}
	if receiver.DeliveryCount() != 0 {
		t.Fatal("failed instructions acknowledged")
	}
	if err := svc.DispatchDeregistrationFiling(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestE14sOccasionalObligationsOnlyWhenSpanningCessation(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	reg := TypeRegistration{Reference: "reg", Taxpayer: "party", Type: "vat", EffectiveStart: "2026-06-04", Frequency: "occasional"}
	svc := &Service{}
	const day = "2026-06-18"
	if got, err := svc.occasionalPeriods(ctx, reg, "", day, day, 10); err != nil || len(got) != 0 {
		t.Fatal(got, err)
	}
	sim := newFilingSimulation()
	svc.filing = sim
	sim.SeedMissingReturn("party", "vat", OutstandingReturn{"one", "2026-06-01", "2026-06-30", "2026-08-01"})
	sim.SeedReturn("party", "vat", OutstandingReturn{"two", "2026-06-19", "2026-06-30", "2026-08-01"})
	got, err := svc.occasionalPeriods(ctx, reg, "", day, day, 10)
	if err != nil || len(got) != 1 || len(got[0].MissingReturns) != 1 || got[0].FinalPeriodStart != reg.EffectiveStart || got[0].Obligation != "one" {
		t.Fatal(got, err)
	}
	if _, err := svc.occasionalPeriods(ctx, reg, "", day, "invalid", 10); err == nil {
		t.Fatal("accepted invalid opening day")
	}
	sim.SeedReturn("party", "vat", OutstandingReturn{DueDate: "invalid"})
	if _, err := svc.occasionalPeriods(ctx, reg, "", day, day, 10); err == nil {
		t.Fatal("ignored invalid Filing snapshot")
	}
}

func TestE14sLegacyScheduleAndInvalidCadence(t *testing.T) {
	t.Parallel()
	reg := TypeRegistration{Frequency: "monthly"}
	const day = "2026-06-18"
	got, err := buildFilingPeriodTarget(reg, day, "12-31", 10)
	if err != nil || got.FinalPeriodStart != "2026-06-01" {
		t.Fatal(got, err)
	}
	reg.Frequency = "non_regular"
	reg.EffectiveStart = day
	if _, err := buildFilingPeriodTarget(reg, day, "12-31", 10); err == nil {
		t.Fatal("invented recurring periods")
	}
}
