package registration

import (
	"net/http"
	"testing"
	"time"
)

type e4hFixture struct {
	s      *testServer
	app    Application
	vat    TypeRegistration
	filing SuspensionFilingFixture
	sim    FilingSimulationFixture
	open   *LocalOpenCasesAdapter
	clock  *mutableClock
}

func newE4hFixture(t *testing.T, number, given, family, activationDay string) *e4hFixture {
	t.Helper()
	activation, err := time.Parse("2006-01-02", activationDay)
	if err != nil {
		t.Fatalf("parse activation day %q: %v", activationDay, err)
	}
	open := NewLocalOpenCasesAdapter()
	filing := newSuspensionFilingAdapter()
	sim := newFilingSimulation()
	s := newTestServerWith(t,
		WithOpenCasesPort(open), WithSuspensionFilingPort(filing), WithFilingSimulation(sim))
	clk := useMutableClock(t, s)
	clk.Set(activation.Add(9 * time.Hour))
	app := approveBusiness(t, s, number, given, family, "500000.00", []any{})
	batch := createLaterTypeBatch(t, s, tokenOwner, app.Taxpayer.TIN,
		map[string]any{"type": "vat", "requested_start": activationDay})
	if len(batch.Registrations) != 1 {
		t.Fatalf("VAT registration batch = %+v, want one registration", batch.Registrations)
	}
	approve := s.request(t, tokenCheckerA, http.MethodPost,
		typeActionPath(app.Taxpayer.TIN, batch.Registrations[0].Reference, "approve"),
		approveBody(t, 1), "")
	assertStatus(t, approve, http.StatusOK)
	vat := decodeTypeRegistration(t, approve)
	if vat.State != TypeRegistrationStateActive || vat.FirstPeriodStart != activationDay {
		t.Fatalf("activated VAT registration = %+v", vat)
	}
	seedZeroBalances(t, s, vat.Reference)
	return &e4hFixture{
		s: s, app: app, vat: vat, filing: filing, sim: sim,
		open: open, clock: clk,
	}
}

func e4hProposeClose(t *testing.T, fx *e4hFixture, reference, eventDate string) TypeStatusRequest {
	t.Helper()
	extra := map[string]any{
		"supporting_reference": reference,
		"event_date":           eventDate,
		"verification":         documentaryClosureVerification(reference, eventDate),
	}
	propose := fx.s.request(t, tokenMakerA, http.MethodPost,
		typeStatusRequestsPath(fx.app.Taxpayer.TIN, fx.vat.Reference),
		proposeStatusBody(t, 1, TypeStatusProposalClose, "type cessation", extra), "")
	assertStatus(t, propose, http.StatusOK)
	return decodeTypeStatusRequest(t, propose)
}

// requireStoredFinalPeriod checks the durable truncate instruction a closure
// case leaves for Filing and the simulated queue's delivery of it: exactly
// one, naming the case's registration, with the stated final period, due date
// and missing-return obligations.
func requireStoredFinalPeriod(t *testing.T, fx *e4hFixture, caseRef, periodEnd, due string,
	missing ...string,
) FilingFinalPeriodInstruction {
	t.Helper()
	requireStoredFilingInstructionCount(t, fx.filing, fx.s.store, FilingInstructionTruncate,
		caseRef, fx.app.TaxpayerRef, "", 1)
	instruction := requireStoredFinalPeriodInstruction(t, fx.filing, fx.s.store, caseRef)
	requireEqual(t, "stored truncate case", instruction.CaseReference, caseRef)
	requireEqual(t, "stored truncate instruction", instruction.Instruction, FilingInstructionTruncate)
	requireEqual(t, "truncate targets", int64(len(instruction.Targets)), 1)
	target := instruction.Targets[0]
	requireEqual(t, "truncate registration", target.Registration, fx.vat.Reference)
	requireEqual(t, "truncate final period end", target.FinalPeriodEnd, periodEnd)
	requireEqual(t, "truncate due date", target.DueDate, due)
	requireEqual(t, "truncate missing returns", int64(len(target.MissingReturns)), int64(len(missing)))
	for i, obligation := range missing {
		requireEqual(t, "truncate missing return "+obligation, target.MissingReturns[i].Obligation, obligation)
	}
	delivered := make([]FilingFinalPeriodInstruction, 0, 1)
	for _, item := range fx.filing.FinalPeriodInstructions() {
		if item.CaseReference == caseRef && item.Instruction == FilingInstructionTruncate {
			delivered = append(delivered, item)
		}
	}
	requireEqual(t, "delivered truncate instructions", int64(len(delivered)), 1)
	requireRows(t, fx.s, "case proposal history", 1,
		`SELECT count(*) FROM history_record WHERE target=$1 AND action='type_status_proposed' AND actor='principal-maker-a' AND reason='type cessation'`,
		fx.vat.Reference)
	return instruction
}

func TestE4hCase1GivenVATEnding18JuneAndCaseOpened20JuneThenDue30JuneAndJulyCancelled(t *testing.T) {
	t.Parallel()
	fx := newE4hFixture(t, "000000971", "Lena", "Linden", "2026-06-01")
	fx.clock.Set(time.Date(2026, 6, 20, 12, 0, 0, 0, time.UTC))
	refreshBalances(t, fx.s, fx.vat.Reference)

	statusReq := e4hProposeClose(t, fx, "CESS-E4H-1", "2026-06-18")
	if localDay(nil, statusReq.CreatedAt) != "2026-06-20" {
		t.Fatalf("case opening day = %s, want 2026-06-20", localDay(nil, statusReq.CreatedAt))
	}
	dispatchClosure(t, fx.s)
	instructions := fx.filing.FinalPeriodInstructions()
	if len(instructions) != 1 || len(instructions[0].Targets) != 1 {
		t.Fatalf("final-period instructions = %+v, want one VAT target", instructions)
	}
	target := instructions[0].Targets[0]
	if target.FinalPeriodStart != "2026-06-01" || target.FinalPeriodEnd != "2026-06-18" ||
		target.DueDate != "2026-06-30" || target.CancelledFrom != "2026-07-01" {
		t.Fatalf("final-period target = %+v, want June clipped at cessation, due 30 June, July cancelled", target)
	}
	if len(target.MissingReturns) != 1 {
		t.Fatalf("missing returns = %+v, want only the final June return", target.MissingReturns)
	}
	final := target.MissingReturns[0]
	if final.Obligation != "vat-2026-06" || final.PeriodStart != "2026-06-01" ||
		final.PeriodEnd != "2026-06-18" || final.DueDate != "2026-06-30" {
		t.Fatalf("missing final return = %+v, want clipped June due 30 June", final)
	}
	instruction := requireStoredFinalPeriod(t, fx, statusReq.Reference, "2026-06-18", "2026-06-30", "vat-2026-06")
	if got := localDay(fx.s.pack, instruction.CreatedAt); got != "2026-06-20" || instruction.DueIntervalDays != 10 {
		t.Fatalf("stored instruction created on %s with due interval %d, want 2026-06-20 and 10", got, instruction.DueIntervalDays)
	}
	requireEqual(t, "July cancellation on the stored instruction", instruction.Targets[0].CancelledFrom, "2026-07-01")
}

func TestE4hCase2GivenMissingMayAndExistingFinalJuneWhenClearanceOpensThenOnlyMayRequestedOnceDue28June(t *testing.T) {
	t.Parallel()
	fx := newE4hFixture(t, "000000972", "Mila", "Maple", "2026-05-01")
	fx.clock.Set(time.Date(2026, 6, 18, 12, 0, 0, 0, time.UTC))
	refreshBalances(t, fx.s, fx.vat.Reference)
	fx.sim.SeedMissingReturn(fx.app.TaxpayerRef, "vat", OutstandingReturn{
		Obligation: "vat-2026-05", PeriodStart: "2026-05-01", PeriodEnd: "2026-05-31",
		DueDate: "2026-06-20",
	})
	fx.sim.SeedReturn(fx.app.TaxpayerRef, "vat", OutstandingReturn{
		Obligation: "vat-2026-06", PeriodStart: "2026-06-01", PeriodEnd: "2026-06-18",
		DueDate: "2026-06-28",
	})
	fx.sim.SeedMissingReturn(fx.app.TaxpayerRef, "vat", OutstandingReturn{
		Obligation: "vat-2026-07", PeriodStart: "2026-07-01", PeriodEnd: "2026-07-31",
		DueDate: "2026-06-28",
	})

	statusReq := e4hProposeClose(t, fx, "CESS-E4H-2", "2026-06-18")
	clearance, err := fx.s.svc.GetDeregistrationClearance(t.Context(), statusReq.Reference)
	if err != nil {
		t.Fatalf("get clearance after opening: %v", err)
	}
	if clearance.CaseReference != statusReq.Reference {
		t.Fatalf("clearance case = %+v, want %s", clearance, statusReq.Reference)
	}
	dispatchClosure(t, fx.s)
	instructions := fx.filing.FinalPeriodInstructions()
	if len(instructions) != 1 || len(instructions[0].Targets) != 1 {
		t.Fatalf("final-period instructions = %+v, want one VAT target", instructions)
	}
	target := instructions[0].Targets[0]
	if target.FinalPeriodStart != "2026-06-01" || target.FinalPeriodEnd != "2026-06-18" ||
		target.DueDate != "2026-06-28" || target.CancelledFrom != "2026-07-01" {
		t.Fatalf("final-period target = %+v, want June due 28 June", target)
	}
	if len(target.MissingReturns) != 1 {
		t.Fatalf("missing returns = %+v, want only the missing May return", target.MissingReturns)
	}
	missing := target.MissingReturns[0]
	if missing.Obligation != "vat-2026-05" || missing.PeriodStart != "2026-05-01" ||
		missing.PeriodEnd != "2026-05-31" || missing.DueDate != "2026-06-28" {
		t.Fatalf("missing intervening return = %+v, want May requested due 28 June", missing)
	}
	assertOnlyMayPrepared(t, fx)

	approve := fx.s.request(t, tokenCheckerA, http.MethodPost,
		typeStatusDecisionPath(fx.app.Taxpayer.TIN, fx.vat.Reference, statusReq.Reference, "approve"),
		actionBody(t, 1, "closure review after missing return request"), "")
	assertStatus(t, approve, http.StatusOK)
	if got := len(fx.sim.PreparedReturns()); got != 1 {
		t.Fatalf("prepared returns after approval replay = %d, want 1", got)
	}
	dispatchClosure(t, fx.s)
	if got := len(fx.filing.FinalPeriodInstructions()); got != 1 {
		t.Fatalf("persisted truncate instructions = %d, want 1", got)
	}
	// The stored instruction asks for May once and never for the existing June
	// return or the July return that the cancellation covers.
	requireStoredFinalPeriod(t, fx, statusReq.Reference, "2026-06-18", "2026-06-28", "vat-2026-05")
}

func assertOnlyMayPrepared(t *testing.T, fx *e4hFixture) {
	t.Helper()
	prepared := fx.sim.PreparedReturns()
	if len(prepared) != 1 || prepared[0].Obligation != "vat-2026-05" ||
		prepared[0].PeriodEnd != "2026-05-31" || prepared[0].DueDate != "2026-06-28" {
		t.Fatalf("prepared returns = %+v, want only the missing May return once due 28 June", prepared)
	}
	for _, item := range prepared {
		if item.Obligation == "vat-2026-06" {
			t.Fatalf("existing final June return was regenerated: %+v", item)
		}
	}
}

func TestE4hSuspendedTypeOutstandingObligationsIncludedInMissingInterveningPeriods(t *testing.T) {
	t.Parallel()
	fx := newE4hFixture(t, "000000973", "Nico", "Nettle", "2026-05-01")
	fx.clock.Set(time.Date(2026, 6, 18, 12, 0, 0, 0, time.UTC))
	refreshBalances(t, fx.s, fx.vat.Reference)
	if _, err := fx.s.store.Exec(t.Context(),
		`UPDATE type_registration SET state = 'suspended' WHERE reference = $1`, fx.vat.Reference); err != nil {
		t.Fatalf("suspend VAT registration: %v", err)
	}
	fx.sim.SeedMissingReturn(fx.app.TaxpayerRef, "vat", OutstandingReturn{
		Obligation: "vat-2026-05", PeriodStart: "2026-05-01", PeriodEnd: "2026-05-31",
		DueDate: "2026-06-20",
	})
	fx.sim.SeedReturn(fx.app.TaxpayerRef, "vat", OutstandingReturn{
		Obligation: "vat-2026-06", PeriodStart: "2026-06-01", PeriodEnd: "2026-06-18",
		DueDate: "2026-06-28",
	})

	statusReq := e4hProposeClose(t, fx, "CESS-E4H-3", "2026-06-18")
	dispatchClosure(t, fx.s)
	instructions := fx.filing.FinalPeriodInstructions()
	if len(instructions) != 1 || len(instructions[0].Targets) != 1 {
		t.Fatalf("suspended type instructions = %+v, want one VAT target", instructions)
	}
	target := instructions[0].Targets[0]
	if target.Registration != fx.vat.Reference || target.TaxType != "vat" {
		t.Fatalf("suspended type target = %+v, want VAT registration", target)
	}
	if len(target.MissingReturns) != 1 || target.MissingReturns[0].Obligation != "vat-2026-05" ||
		target.MissingReturns[0].DueDate != "2026-06-28" {
		t.Fatalf("suspended type missing returns = %+v, want missing May due 28 June", target.MissingReturns)
	}
	prepared := fx.sim.PreparedReturns()
	if len(prepared) != 1 || prepared[0].Obligation != "vat-2026-05" {
		t.Fatalf("suspended type prepared returns = %+v, want only missing May once", prepared)
	}
	if statusReq.Registration != fx.vat.Reference {
		t.Fatalf("suspended closure case registration = %q, want %q", statusReq.Registration, fx.vat.Reference)
	}
	requireStoredFinalPeriod(t, fx, statusReq.Reference, "2026-06-18", "2026-06-28", "vat-2026-05")
	requireRows(t, fx.s, "suspended registration state kept", 1,
		`SELECT count(*) FROM type_registration WHERE reference=$1 AND state='suspended'`, fx.vat.Reference)
}

func TestE4hPeriodEnumerationAndDueDateEdges(t *testing.T) {
	t.Parallel()
	base := TypeRegistration{
		Reference: "typereg-e4h", Type: "vat", State: TypeRegistrationStateSuspended,
		Frequency: "monthly", FirstPeriodStart: "2026-05-15",
	}
	if _, err := buildFilingPeriodTarget(base, "2026-06-18", "12-31", 10, "bad-day"); err == nil {
		t.Fatal("invalid case opening day = nil error, want error")
	}
	target, err := buildFilingPeriodTarget(base, "2026-06-18", "12-31", 10, "2026-06-20")
	if err != nil {
		t.Fatalf("monthly filing returns: %v", err)
	}
	periods := target.MissingReturns
	if len(periods) != 2 ||
		periods[0].Obligation != "vat-2026-05" || periods[0].PeriodStart != "2026-05-15" ||
		periods[0].PeriodEnd != "2026-05-31" || periods[0].DueDate != "2026-06-30" ||
		periods[1].Obligation != "vat-2026-06" || periods[1].PeriodStart != "2026-06-01" ||
		periods[1].PeriodEnd != "2026-06-18" || periods[1].DueDate != "2026-06-30" {
		t.Fatalf("monthly filing periods = %+v", periods)
	}
	invalid := base
	invalid.Frequency = "unknown"
	if _, err := buildFilingPeriodTarget(invalid, "2026-06-18", "12-31", 10, "2026-06-20"); err == nil {
		t.Fatal("unsupported filing frequency = nil error, want error")
	}
	if !deregistrationReturnExists(FilingReturn{Obligation: "vat-2026-05"},
		[]OutstandingReturn{{Obligation: "vat-2026-05"}}) {
		t.Fatal("matching obligation should count as existing return")
	}
	if !deregistrationReturnExists(
		FilingReturn{Obligation: "vat-2026-05", PeriodStart: "2026-05-01", PeriodEnd: "2026-05-31"},
		[]OutstandingReturn{{PeriodStart: "2026-05-01", PeriodEnd: "2026-05-31"}}) {
		t.Fatal("matching period without obligation should count as existing return")
	}
	if deregistrationReturnExists(FilingReturn{Obligation: "vat-2026-07"},
		[]OutstandingReturn{{Obligation: "vat-2026-06"}}) {
		t.Fatal("different obligation counted as existing return")
	}
	sim := newFilingSimulation()
	if _, err := sim.PrepareReturns(t.Context(), FilingQuery{
		Through: "2026-06-28", DueDate: "bad-day",
	}); err == nil {
		t.Fatal("invalid filing due date = nil error, want error")
	}
	if _, err := sim.PrepareReturns(t.Context(), FilingQuery{
		Through: "2026-06-28", PeriodThrough: "bad-day",
	}); err == nil {
		t.Fatal("invalid filing period through date = nil error, want error")
	}
	if err := (&Service{}).prepareDeregistrationReturns(t.Context(), "tax", "tin", "vat",
		"2026-06-28", "2026-06-28", "2026-06-18"); err != nil {
		t.Fatalf("nil filing deregistration preparation error = %v, want nil", err)
	}
	var nilSvc Service
	if _, err := nilSvc.deregistrationFilingSnapshot(t.Context(), "tax", "tin", "vat", "2026-06-28"); err != nil {
		t.Fatalf("nil filing snapshot error = %v, want nil", err)
	}
}
