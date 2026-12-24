package registration

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

var (
	e4bMaker = auth.Principal{
		ID:      domain.PrincipalID("principal-maker-a"),
		Roles:   []auth.Role{auth.RoleMaker},
		Office:  auth.Office("A"),
		Offices: []auth.Office{"A"},
	}
	e4bChecker = auth.Principal{
		ID:      domain.PrincipalID("principal-checker-a"),
		Roles:   []auth.Role{auth.RoleChecker},
		Office:  auth.Office("A"),
		Offices: []auth.Office{"A"},
	}
)

type e4bFixture struct {
	s      *testServer
	app    Application
	vat    TypeRegistration
	filing SuspensionFilingFixture
	clock  *mutableClock
}

func newE4bFixture(t *testing.T, number, given, family string) *e4bFixture {
	t.Helper()
	filing := newSuspensionFilingAdapter()
	s := newTestServerWith(t, WithDeregistrationFilingPort(filing))
	clk := useMutableClock(t, s)
	clk.Set(time.Date(2026, 6, 1, 9, 0, 0, 0, time.UTC))
	app := approveBusiness(t, s, number, given, family, "500000.00", []any{})
	active := activateTypes(t, s, app.Taxpayer.TIN, "2026-06-01", "vat")
	clk.Set(time.Date(2026, 6, 18, 12, 0, 0, 0, time.UTC))
	seedZeroBalances(t, s, active["vat"].Reference)
	return &e4bFixture{
		s: s, app: app, vat: active["vat"], filing: filing, clock: clk,
	}
}

func e4bProposeDeregistration(t *testing.T, fx *e4bFixture, supporting string) TaxpayerStatusRequest {
	t.Helper()
	propose := proposeWithVerification(t, fx.s, fx.app.Taxpayer.TIN, TaxpayerStatusDeregistered,
		supporting, "2026-06-18", documentaryClosureVerification(supporting, "2026-06-18"))
	assertStatus(t, propose, http.StatusOK)
	return decodeTaxpayerStatusRequest(t, propose)
}

func e4bAssertLocked(t *testing.T, fx *e4bFixture, caseRef string) {
	t.Helper()
	today := localDay(fx.s.pack, fx.s.svc.clock.Now())
	revision := int(scalarInt(t, fx.s.store,
		`SELECT revision FROM type_registration WHERE reference = $1`, fx.vat.Reference))
	_, err := fx.s.svc.ProposeTypeStatus(t.Context(), e4bMaker, "req-e4b-lock-maintenance",
		fx.app.Taxpayer.TIN, fx.vat.Reference, TypeStatusProposalRequest{
			Revision:      &revision,
			ProposedState: stringPtr(TypeStatusProposalSuspended),
			Reason:        stringPtr("maintenance while pending"),
			EventDate:     &today,
		})
	var locked *SuspensionLockedError
	if !errors.As(err, &locked) {
		t.Fatalf("maintenance operation while pending = %v, want SuspensionLockedError", err)
	}
	if locked.CaseReference != caseRef || locked.TaxType != "vat" || locked.Operation != TaxTypeOperationMaintenance {
		t.Fatalf("maintenance lock error = %+v, want case %s on vat", locked, caseRef)
	}
	_, err = fx.s.svc.RequestRelocation(t.Context(), testPrincipal(t, tokenOwner),
		"req-e4b-lock-transfer", fx.app.Taxpayer.TIN,
		RelocationRequest{Address: relocationAddress("HOME"), Reason: "transfer while pending"})
	var conflict *ReservationConflictError
	if !errors.As(err, &conflict) {
		t.Fatalf("transfer operation while pending = %v, want ReservationConflictError", err)
	}
	if conflict.HolderKind != ReservationHolderClosure || conflict.ActiveID != caseRef || conflict.Taxpayer != fx.app.TaxpayerRef {
		t.Fatalf("transfer reservation conflict = %+v, want closure %s on %s", conflict, caseRef, fx.app.TaxpayerRef)
	}
	requireRows(t, fx.s, "transfer cases after refused relocation", 0,
		`SELECT count(*) FROM transfer_case WHERE taxpayer = $1`, fx.app.TaxpayerRef)
	if _, err := fx.s.store.Exec(t.Context(),
		`UPDATE type_registration SET state = 'closed' WHERE reference = $1`, fx.vat.Reference); err == nil || !isSuspensionLockViolation(err) {
		t.Fatalf("direct maintenance update error = %v, want lock violation", err)
	}
}

func e4bAssertUnlocked(t *testing.T, fx *e4bFixture) {
	t.Helper()
	assertMaintenanceCommandAllowed(t, fx.s, fx.app.Taxpayer.TIN, fx.vat.Reference)
	assertTransferCommandAllowed(t, fx.s, fx.app.Taxpayer.TIN, fx.app.TaxpayerRef)
	if _, err := fx.s.store.Exec(t.Context(),
		`UPDATE type_registration SET updated_at = updated_at WHERE reference = $1`, fx.vat.Reference); err != nil {
		t.Fatalf("direct maintenance update after release = %v, want nil", err)
	}
	if _, found, err := ActiveReservation(t.Context(), fx.s.store, fx.app.TaxpayerRef, fx.vat.Reference); err != nil || found {
		t.Fatalf("active reservation after release found=%v err=%v, want none", found, err)
	}
}

// e4bDecide posts one checker or maker decision on a parent status request
// through its route, as the shipped binary receives it.
func e4bDecide(t *testing.T, fx *e4bFixture, token, ref, action, reason, key string) *httptest.ResponseRecorder {
	t.Helper()
	return fx.s.request(t, token, http.MethodPost,
		taxpayerStatusDecisionPath(fx.app.Taxpayer.TIN, ref, action), actionBody(t, 1, reason), key)
}

func e4bRestoreCount(t *testing.T, fx *e4bFixture, ref string) int64 {
	t.Helper()
	count, err := fx.filing.StoredInstructionCount(t.Context(), fx.s.store,
		FilingInstructionRestore, ref, "", "")
	if err != nil {
		t.Fatalf("read stored restore instructions for %s: %v", ref, err)
	}
	return count
}

func TestE4bCase1CommitRequestsFinalPeriodAndLocksTarget(t *testing.T) {
	t.Parallel()
	fx := newE4bFixture(t, "000000901", "Quinn", "Quartz")
	statusReq := e4bProposeDeregistration(t, fx, "CESS-E4B-1")
	if statusReq.DecisionState != TypeStatusRequestPending {
		t.Fatalf("deregistration case state = %q, want pending", statusReq.DecisionState)
	}
	e4bAssertLocked(t, fx, statusReq.Reference)

	approved := e4bDecide(t, fx, tokenCheckerA, statusReq.Reference, "approve", "deregistration grounds verified", "")
	assertStatus(t, approved, http.StatusOK)
	approvedView := decodeTaxpayerStatusView(t, approved)
	if approvedView.Status != TaxpayerStatusDeregistered || !approvedView.Archived {
		t.Fatalf("approved deregistration view = %+v", approvedView)
	}

	assertCommittedVAT(t, fx, statusReq)
	// Replaying the commit must not queue a second final-period instruction.
	replayed := e4bDecide(t, fx, tokenCheckerA, statusReq.Reference, "approve", "replayed approval", "")
	assertStatus(t, replayed, http.StatusOK)
	if view := decodeTaxpayerStatusView(t, replayed); view.Status != TaxpayerStatusDeregistered {
		t.Fatalf("replayed approval view = %+v", view)
	}
	dispatchClosure(t, fx.s)
	requireEqual(t, "final-period instructions after replay", len(fx.filing.FinalPeriodInstructions()), 1)
	requireStoredFilingInstructionCount(t, fx.filing, fx.s.store, FilingInstructionTruncate,
		statusReq.Reference, fx.app.TaxpayerRef, "", 1)
	requireRows(t, fx.s, "terminal history rows after replay", 1,
		`SELECT count(*) FROM history_record WHERE target = $1 AND action = $2`,
		fx.app.TaxpayerRef, ActionTaxpayerDeregistered)
}

// The officer withdraws the closure through its route. Each replay, under the
// same idempotency key, a new key or none, keeps exactly one restoration
// instruction and one withdrawal history row, and the reservation stays
// released.
func TestE4bCase2WithdrawalRestoresTargetIdempotently(t *testing.T) {
	t.Parallel()
	fx := newE4bFixture(t, "000000902", "Rory", "River")
	statusReq := e4bProposeDeregistration(t, fx, "CESS-E4B-2")
	e4bAssertLocked(t, fx, statusReq.Reference)

	for _, attempt := range []struct{ name, key string }{
		{"withdraw", "e4b-withdraw"},
		{"same key replay", "e4b-withdraw"},
		{"new key replay", "e4b-withdraw-again"},
		{"keyless replay", ""},
	} {
		rec := e4bDecide(t, fx, tokenMakerA, statusReq.Reference, "withdraw", "applicant withdrew", attempt.key)
		assertStatus(t, rec, http.StatusOK)
		view := decodeTaxpayerStatusView(t, rec)
		if view.Request == nil || view.Request.DecisionState != TypeStatusRequestCancelled ||
			view.Request.DecidedBy != "principal-maker-a" || view.Status != TaxpayerStatusActive {
			t.Fatalf("%s view = %+v", attempt.name, view)
		}
		dispatchClosure(t, fx.s)
		requireEqual(t, attempt.name+" restore instructions sent", len(fx.filing.RestoreInstructions()), 1)
		requireEqual(t, attempt.name+" restore instructions stored", e4bRestoreCount(t, fx, statusReq.Reference), 1)
		requireRows(t, fx.s, attempt.name+" withdrawal history", 1,
			`SELECT count(*) FROM history_record WHERE target = $1 AND action = $2`,
			fx.app.TaxpayerRef, ActionTaxpayerStatusWithdrawn)
		e4bAssertUnlocked(t, fx)
	}
	requireStoredFilingInstructionCount(t, fx.filing, fx.s.store, FilingInstructionTruncate,
		statusReq.Reference, fx.app.TaxpayerRef, "", 1)
	restore := fx.filing.RestoreInstructions()[0]
	if restore.CaseReference != statusReq.Reference ||
		restore.Reference != statusReq.Reference+"-filing-restore" ||
		restore.Instruction != FilingInstructionRestore ||
		restore.EffectiveDate != "2026-06-18" {
		t.Fatalf("restore instruction = %+v", restore)
	}
	if len(restore.Targets) != 1 || restore.Targets[0].Registration != fx.vat.Reference {
		t.Fatalf("restore targets = %+v, want VAT target", restore.Targets)
	}
	storedRestore := requireStoredRestoreInstruction(t, fx.filing, fx.s.store, statusReq.Reference)
	if storedRestore.CaseReference != restore.CaseReference ||
		storedRestore.Reference != restore.Reference ||
		storedRestore.Instruction != restore.Instruction ||
		storedRestore.EffectiveDate != restore.EffectiveDate ||
		mustJSON(t, storedRestore.Targets) != mustJSON(t, restore.Targets) {
		t.Fatalf("stored restore instruction = %+v, want %+v", storedRestore, restore)
	}
	requireEqual(t, "stored request after withdrawal", scalarString(t, fx.s.store,
		`SELECT decision_state || ':' || decided_by || ':' || decision_reason FROM taxpayer_status_request WHERE reference = $1`,
		statusReq.Reference), TypeStatusRequestCancelled+":principal-maker-a:applicant withdrew")
	requireEqual(t, "stored taxpayer status", scalarString(t, fx.s.store,
		`SELECT status FROM taxpayer WHERE reference = $1`, fx.app.TaxpayerRef), TaxpayerStatusActive)
}

func TestE4bRejectionRestoresTargetAndReleasesLock(t *testing.T) {
	t.Parallel()
	fx := newE4bFixture(t, "000000903", "Sage", "Stone")
	statusReq := e4bProposeDeregistration(t, fx, "CESS-E4B-3")
	e4bAssertLocked(t, fx, statusReq.Reference)

	for _, attempt := range []string{"reject", "replay"} {
		rec := e4bDecide(t, fx, tokenCheckerA, statusReq.Reference, "reject", "grounds insufficient", "")
		assertStatus(t, rec, http.StatusOK)
		if view := decodeTaxpayerStatusView(t, rec); view.Request == nil ||
			view.Request.DecisionState != TypeStatusRequestRejected {
			t.Fatalf("%s view = %+v", attempt, view)
		}
		dispatchClosure(t, fx.s)
		requireEqual(t, attempt+" restore instructions sent", len(fx.filing.RestoreInstructions()), 1)
		requireEqual(t, attempt+" restore instructions stored", e4bRestoreCount(t, fx, statusReq.Reference), 1)
		requireRows(t, fx.s, attempt+" rejection history", 1,
			`SELECT count(*) FROM history_record WHERE target = $1 AND action = $2`,
			fx.app.TaxpayerRef, ActionTaxpayerStatusRejected)
		e4bAssertUnlocked(t, fx)
	}
}

func TestE4bFinalPeriodDueDateAndEdges(t *testing.T) {
	t.Parallel()
	base := TypeRegistration{
		Reference: "typereg-e4b", Type: "vat", State: TypeRegistrationStateActive,
		Frequency: "monthly", FirstPeriodStart: "2026-06-01",
	}
	target, err := buildFilingPeriodTarget(base, "2026-06-30", "12-31", 10)
	if err != nil {
		t.Fatalf("month-end final period: %v", err)
	}
	if target.FinalPeriodStart != "2026-06-01" || target.FinalPeriodEnd != "2026-06-30" ||
		target.DueDate != "2026-07-10" || target.CancelledFrom != "2026-07-01" {
		t.Fatalf("month-end target = %+v", target)
	}
	midMonth := base
	midMonth.FirstPeriodStart = "2026-06-10"
	target, err = buildFilingPeriodTarget(midMonth, "2026-06-18", "12-31", 14)
	if err != nil {
		t.Fatalf("mid-month final period: %v", err)
	}
	if target.FinalPeriodStart != "2026-06-10" || target.FinalPeriodEnd != "2026-06-18" ||
		target.DueDate != "2026-07-02" {
		t.Fatalf("mid-month target = %+v", target)
	}
	invalid := base
	invalid.Frequency = "unknown"
	if _, err := buildFilingPeriodTarget(invalid, "2026-06-18", "12-31", 10); err == nil {
		t.Fatal("unsupported frequency = nil error, want error")
	}
	if _, err := buildFilingPeriodTarget(base, "bad-day", "12-31", 10); err == nil {
		t.Fatal("invalid effective date = nil error, want error")
	}
	if _, err := buildFilingPeriodTarget(base, "2026-06-18", "12-31", 0); err == nil {
		t.Fatal("invalid due interval = nil error, want error")
	}
	badFirst := base
	badFirst.FirstPeriodStart = "bad-day"
	if _, err := buildFilingPeriodTarget(badFirst, "2026-06-18", "12-31", 10); err == nil {
		t.Fatal("invalid first period start = nil error, want error")
	}

	if got := (&Service{}).deregistrationDueIntervalDays(); got != 10 {
		t.Fatalf("nil pack due interval = %d, want 10", got)
	}
	pack := *newE4bFixture(t, "000000904", "Tate", "Tide").s.pack
	pack.Taxes.VAT.FinalReturnDueDays = 14
	if got := (&Service{pack: &pack}).deregistrationDueIntervalDays(); got != 14 {
		t.Fatalf("pack due interval = %d, want 14", got)
	}
}

// Refused withdrawals leave the case pending and locked, queue no restoration
// and are audited; the owner may then withdraw their own request.
func TestE4bWithdrawalAuthorizationAndAdapterValidation(t *testing.T) {
	t.Parallel()
	fx := newE4bFixture(t, "000000905", "Uma", "Umber")
	statusReq := e4bProposeDeregistration(t, fx, "CESS-E4B-5")

	for _, tc := range []struct {
		name, token, ref, reason, refusal string
		status                            int
	}{
		{"anonymous", "", statusReq.Reference, "anon", "", http.StatusUnauthorized},
		{"another applicant", tokenOther, statusReq.Reference, "other", refusalReasonForbidden, http.StatusForbidden},
		{"maker in another office", tokenMakerB, statusReq.Reference, "other office", refusalReasonForbidden, http.StatusForbidden},
		{"checker", tokenCheckerA, statusReq.Reference, "checker", refusalReasonForbidden, http.StatusForbidden},
		{"missing reason", tokenMakerA, statusReq.Reference, "", refusalReasonValidationFailed, http.StatusUnprocessableEntity},
		{"unknown case", tokenMakerA, "taxpayerstat-missing", "missing", refusalReasonNotFound, http.StatusNotFound},
	} {
		rec := e4bDecide(t, fx, tc.token, tc.ref, "withdraw", tc.reason, "")
		assertStatus(t, rec, tc.status)
		if tc.refusal != "" {
			requireRows(t, fx.s, tc.name+" refusal audit", 1,
				`SELECT count(*) FROM audit_record WHERE action = 'refusal' AND outcome = 'failed' AND actor = $1 AND reason = $2`,
				string(testPrincipals()[tc.token].ID), tc.refusal)
		}
		requireEqual(t, tc.name+" leaves the case pending", scalarString(t, fx.s.store,
			`SELECT decision_state FROM taxpayer_status_request WHERE reference = $1`, statusReq.Reference),
			TypeStatusRequestPending)
		dispatchClosure(t, fx.s)
		requireEqual(t, tc.name+" queues no restoration", e4bRestoreCount(t, fx, statusReq.Reference), 0)
		requireEqual(t, tc.name+" delivers no restoration", len(fx.filing.RestoreInstructions()), 0)
		e4bAssertLocked(t, fx, statusReq.Reference)
	}

	malformed := fx.s.request(t, tokenMakerA, http.MethodPost,
		taxpayerStatusDecisionPath(fx.app.Taxpayer.TIN, statusReq.Reference, "withdraw"), "{", "")
	assertStatus(t, malformed, http.StatusBadRequest)
	dispatchClosure(t, fx.s)
	requireEqual(t, "malformed withdrawal queues no restoration", e4bRestoreCount(t, fx, statusReq.Reference), 0)
	requireEqual(t, "malformed withdrawal delivers no restoration", len(fx.filing.RestoreInstructions()), 0)

	owner := e4bDecide(t, fx, tokenOwner, statusReq.Reference, "withdraw", "owner withdrew", "")
	assertStatus(t, owner, http.StatusOK)
	if view := decodeTaxpayerStatusView(t, owner); view.Request == nil ||
		view.Request.DecisionState != TypeStatusRequestCancelled || view.Request.DecidedBy != "principal-owner" {
		t.Fatalf("owner withdrawal view = %+v", view)
	}
	dispatchClosure(t, fx.s)
	requireEqual(t, "owner withdrawal restore instructions", e4bRestoreCount(t, fx, statusReq.Reference), 1)
	requireEqual(t, "owner withdrawal delivered restorations", len(fx.filing.RestoreInstructions()), 1)
	e4bAssertUnlocked(t, fx)
	e4bAssertFilingAdapterValidation(t, fx)
}

func e4bAssertFilingAdapterValidation(t *testing.T, fx *e4bFixture) {
	t.Helper()
	adapter := fx.filing
	if err := adapter.QueueFinalPeriodInstruction(t.Context(), nil, FilingFinalPeriodInstruction{}); err == nil ||
		!strings.Contains(err.Error(), "transaction unavailable") {
		t.Fatalf("nil-tx final instruction error = %v", err)
	}
	if err := adapter.QueueRestoreInstruction(t.Context(), nil, FilingRestoreInstruction{}); err == nil ||
		!strings.Contains(err.Error(), "transaction unavailable") {
		t.Fatalf("nil-tx restore instruction error = %v", err)
	}
	err := fx.s.store.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		e4bAssertFinalPeriodInstructionErrors(ctx, t, adapter, tx)
		e4bAssertRestoreInstructionErrors(ctx, t, adapter, tx)
		return nil
	})
	if err != nil {
		t.Fatalf("adapter validation transaction: %v", err)
	}
}

func e4bAssertFinalPeriodInstructionErrors(ctx context.Context, t *testing.T, adapter SuspensionFilingFixture, tx pgx.Tx) {
	t.Helper()
	if err := adapter.QueueFinalPeriodInstruction(ctx, tx, FilingFinalPeriodInstruction{}); err == nil ||
		!strings.Contains(err.Error(), "missing required field") {
		t.Fatalf("missing final instruction fields error = %v", err)
	}
	if err := adapter.QueueFinalPeriodInstruction(ctx, tx, FilingFinalPeriodInstruction{
		Reference: "r", CaseReference: "c", Taxpayer: "t", EffectiveDate: "2026-06-18", Instruction: "pause",
	}); err == nil || !strings.Contains(err.Error(), "invalid instruction") {
		t.Fatalf("invalid final instruction kind error = %v", err)
	}
}

func e4bAssertRestoreInstructionErrors(ctx context.Context, t *testing.T, adapter SuspensionFilingFixture, tx pgx.Tx) {
	t.Helper()
	if err := adapter.QueueRestoreInstruction(ctx, tx, FilingRestoreInstruction{}); err == nil ||
		!strings.Contains(err.Error(), "missing required field") {
		t.Fatalf("missing restore instruction fields error = %v", err)
	}
	if err := adapter.QueueRestoreInstruction(ctx, tx, FilingRestoreInstruction{
		Reference: "r", CaseReference: "c", Taxpayer: "t", Instruction: "pause",
	}); err == nil || !strings.Contains(err.Error(), "invalid instruction") {
		t.Fatalf("invalid restore instruction kind error = %v", err)
	}
}

func TestE4bWithdrawRejectedCaseConflict(t *testing.T) {
	t.Parallel()
	fx := newE4bFixture(t, "000000906", "Vera", "Vine")
	statusReq := e4bProposeDeregistration(t, fx, "CESS-E4B-6")
	assertStatus(t, e4bDecide(t, fx, tokenCheckerA, statusReq.Reference, "reject", "rejected", ""), http.StatusOK)
	withdraw := e4bDecide(t, fx, tokenMakerA, statusReq.Reference, "withdraw", "withdraw rejected", "")
	assertStatus(t, withdraw, http.StatusConflict)
	requireEqual(t, "rejected case after refused withdrawal", scalarString(t, fx.s.store,
		`SELECT decision_state FROM taxpayer_status_request WHERE reference = $1`, statusReq.Reference),
		TypeStatusRequestRejected)
	requireRows(t, fx.s, "withdrawal history after conflict", 0,
		`SELECT count(*) FROM history_record WHERE target = $1 AND action = $2`,
		fx.app.TaxpayerRef, ActionTaxpayerStatusWithdrawn)
	requireRows(t, fx.s, "conflict refusal audit", 1,
		`SELECT count(*) FROM audit_record WHERE action = 'refusal' AND outcome = 'failed' AND actor = $1 AND reason = 'conflict'`,
		"principal-maker-a")
}

func assertCommittedVAT(t *testing.T, fx *e4bFixture, statusReq TaxpayerStatusRequest) {
	t.Helper()
	dispatchClosure(t, fx.s)
	instructions := fx.filing.FinalPeriodInstructions()
	if len(instructions) != 1 {
		t.Fatalf("final-period instructions = %+v, want 1", instructions)
	}
	instruction := instructions[0]
	if instruction.CaseReference != statusReq.Reference ||
		instruction.Reference != statusReq.Reference+"-filing-truncate" ||
		instruction.Instruction != FilingInstructionTruncate ||
		instruction.EffectiveDate != "2026-06-18" ||
		instruction.DueIntervalDays != 10 {
		t.Fatalf("final-period instruction = %+v", instruction)
	}
	requireStoredFilingInstructionCount(t, fx.filing, fx.s.store, FilingInstructionTruncate,
		statusReq.Reference, fx.app.TaxpayerRef, "", 1)
	stored := requireStoredFinalPeriodInstruction(t, fx.filing, fx.s.store, statusReq.Reference)
	if stored.Reference != instruction.Reference || stored.CaseReference != instruction.CaseReference ||
		stored.EffectiveDate != instruction.EffectiveDate ||
		stored.DueIntervalDays != instruction.DueIntervalDays ||
		stored.Instruction != instruction.Instruction ||
		mustJSON(t, stored.Targets) != mustJSON(t, instruction.Targets) {
		t.Fatalf("stored final-period instruction = %+v, want %+v", stored, instruction)
	}
	if len(instruction.Targets) != 1 {
		t.Fatalf("final-period targets = %+v, want one VAT target", instruction.Targets)
	}
	target := instruction.Targets[0]
	if target.Registration != fx.vat.Reference || target.TaxType != "vat" ||
		target.Frequency != "monthly" ||
		target.FinalPeriodStart != "2026-06-01" ||
		target.FinalPeriodEnd != "2026-06-18" ||
		target.DueDate != "2026-06-28" ||
		target.CancelledFrom != "2026-07-01" {
		t.Fatalf("final-period target = %+v", target)
	}
	if len(target.MissingReturns) != 1 ||
		target.MissingReturns[0].PeriodStart != "2026-06-01" ||
		target.MissingReturns[0].PeriodEnd != "2026-06-18" ||
		target.MissingReturns[0].DueDate != "2026-06-28" {
		t.Fatalf("missing final returns = %+v", target.MissingReturns)
	}
}
