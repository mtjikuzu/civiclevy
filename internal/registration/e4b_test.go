package registration

import (
	"context"
	"errors"
	"net/http"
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
	filing *LocalSuspensionFilingAdapter
	clock  *mutableClock
}

func newE4bFixture(t *testing.T, number, given, family string) *e4bFixture {
	t.Helper()
	filing := NewLocalSuspensionFilingAdapter()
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
	err := fx.s.svc.AuthorizeTaxTypeOperation(t.Context(), fx.vat.Reference, TaxTypeOperationMaintenance)
	var locked *SuspensionLockedError
	if !errors.As(err, &locked) {
		t.Fatalf("maintenance operation while pending = %v, want SuspensionLockedError", err)
	}
	if locked.CaseReference != caseRef || locked.TaxType != "vat" {
		t.Fatalf("lock error = %+v, want case %s", locked, caseRef)
	}
	if _, err := fx.s.store.Exec(t.Context(),
		`UPDATE type_registration SET state = 'closed' WHERE reference = $1`, fx.vat.Reference); err == nil || !isSuspensionLockViolation(err) {
		t.Fatalf("direct maintenance update error = %v, want lock violation", err)
	}
}

func e4bAssertUnlocked(t *testing.T, fx *e4bFixture) {
	t.Helper()
	for _, operation := range []TaxTypeOperation{TaxTypeOperationMaintenance, TaxTypeOperationTransfer} {
		if err := fx.s.svc.AuthorizeTaxTypeOperation(t.Context(), fx.vat.Reference, operation); err != nil {
			t.Fatalf("%s after release = %v, want nil", operation, err)
		}
	}
	if _, err := fx.s.store.Exec(t.Context(),
		`UPDATE type_registration SET updated_at = updated_at WHERE reference = $1`, fx.vat.Reference); err != nil {
		t.Fatalf("direct maintenance update after release = %v, want nil", err)
	}
	if _, found, err := ActiveReservation(t.Context(), fx.s.store, fx.app.TaxpayerRef, fx.vat.Reference); err != nil || found {
		t.Fatalf("active reservation after release found=%v err=%v, want none", found, err)
	}
}

func TestE4bCase1CommitRequestsFinalPeriodAndLocksTarget(t *testing.T) {
	t.Parallel()
	fx := newE4bFixture(t, "000000901", "Quinn", "Quartz")
	statusReq := e4bProposeDeregistration(t, fx, "CESS-E4B-1")
	if statusReq.DecisionState != TypeStatusRequestPending {
		t.Fatalf("deregistration case state = %q, want pending", statusReq.DecisionState)
	}
	e4bAssertLocked(t, fx, statusReq.Reference)

	approved := fx.s.request(t, tokenCheckerA, http.MethodPost,
		taxpayerStatusDecisionPath(fx.app.Taxpayer.TIN, statusReq.Reference, "approve"),
		actionBody(t, 1, "deregistration grounds verified"), "")
	approvedView := decodeTaxpayerStatusView(t, approved)
	if approvedView.Status != TaxpayerStatusDeregistered || !approvedView.Archived {
		t.Fatalf("approved deregistration view = %+v", approvedView)
	}

	assertCommittedVAT(t, fx, statusReq)
	// Replaying the commit must not queue a second final-period instruction.
	replayed, err := fx.s.svc.ApproveTaxpayerStatus(t.Context(), e4bChecker,
		"req-e4b-replay-commit", fx.app.Taxpayer.TIN, statusReq.Reference,
		TypeStatusDecisionRequest{})
	if err != nil {
		t.Fatalf("replayed approval = %v, want nil", err)
	}
	if replayed.Status != TaxpayerStatusDeregistered {
		t.Fatalf("replayed approval view = %+v", replayed)
	}
	dispatchClosure(t, fx.s)
	if got := len(fx.filing.FinalPeriodInstructions()); got != 1 {
		t.Fatalf("final-period instructions after replay = %d, want 1", got)
	}
	if got := scalarInt(t, fx.s.store,
		`SELECT count(*) FROM deregistration_filing_instruction WHERE case_ref = $1`,
		statusReq.Reference); got != 1 {
		t.Fatalf("persisted instructions after replay = %d, want 1", got)
	}
}

func TestE4bCase2WithdrawalRestoresTargetIdempotently(t *testing.T) {
	t.Parallel()
	fx := newE4bFixture(t, "000000902", "Rory", "River")
	statusReq := e4bProposeDeregistration(t, fx, "CESS-E4B-2")
	e4bAssertLocked(t, fx, statusReq.Reference)

	view, err := fx.s.svc.WithdrawTaxpayerStatus(t.Context(), e4bMaker, "req-e4b-withdraw",
		fx.app.Taxpayer.TIN, statusReq.Reference,
		TypeStatusDecisionRequest{Revision: stringInt(1), Reason: stringPtr("applicant withdrew")})
	if err != nil {
		t.Fatalf("withdraw pending case: %v", err)
	}
	if view.Request == nil || view.Request.DecisionState != TypeStatusRequestCancelled ||
		view.Status != TaxpayerStatusActive {
		t.Fatalf("withdrawn view = %+v", view)
	}
	dispatchClosure(t, fx.s)
	restores := fx.filing.RestoreInstructions()
	if len(restores) != 1 {
		t.Fatalf("restore instructions = %+v, want 1", restores)
	}
	restore := restores[0]
	if restore.CaseReference != statusReq.Reference ||
		restore.Reference != statusReq.Reference+"-filing-restore" ||
		restore.Instruction != FilingInstructionRestore ||
		restore.EffectiveDate != "2026-06-18" {
		t.Fatalf("restore instruction = %+v", restore)
	}
	if len(restore.Targets) != 1 || restore.Targets[0].Registration != fx.vat.Reference {
		t.Fatalf("restore targets = %+v, want VAT target", restore.Targets)
	}
	e4bAssertUnlocked(t, fx)

	// Replaying withdrawal keeps exactly one restoration instruction and the
	// target remains available.
	replayed, err := fx.s.svc.WithdrawTaxpayerStatus(t.Context(), e4bMaker, "req-e4b-withdraw-replay",
		fx.app.Taxpayer.TIN, statusReq.Reference,
		TypeStatusDecisionRequest{Revision: stringInt(1), Reason: stringPtr("applicant withdrew")})
	if err != nil {
		t.Fatalf("replayed withdrawal = %v, want nil", err)
	}
	if replayed.Request == nil || replayed.Request.DecisionState != TypeStatusRequestCancelled {
		t.Fatalf("replayed withdrawn view = %+v", replayed)
	}
	dispatchClosure(t, fx.s)
	if got := len(fx.filing.RestoreInstructions()); got != 1 {
		t.Fatalf("restore instructions after replay = %d, want 1", got)
	}
	if got := scalarInt(t, fx.s.store,
		`SELECT count(*) FROM deregistration_filing_instruction
		 WHERE case_ref = $1 AND instruction = 'restore'`, statusReq.Reference); got != 1 {
		t.Fatalf("persisted restore instructions after replay = %d, want 1", got)
	}
	e4bAssertUnlocked(t, fx)
}

func TestE4bRejectionRestoresTargetAndReleasesLock(t *testing.T) {
	t.Parallel()
	fx := newE4bFixture(t, "000000903", "Sage", "Stone")
	statusReq := e4bProposeDeregistration(t, fx, "CESS-E4B-3")
	e4bAssertLocked(t, fx, statusReq.Reference)

	rejected, err := fx.s.svc.RejectTaxpayerStatus(t.Context(), e4bChecker, "req-e4b-reject",
		fx.app.Taxpayer.TIN, statusReq.Reference,
		TypeStatusDecisionRequest{Revision: stringInt(1), Reason: stringPtr("grounds insufficient")})
	if err != nil {
		t.Fatalf("reject pending case: %v", err)
	}
	if rejected.Request == nil || rejected.Request.DecisionState != TypeStatusRequestRejected {
		t.Fatalf("rejected view = %+v", rejected)
	}
	dispatchClosure(t, fx.s)
	if got := len(fx.filing.RestoreInstructions()); got != 1 {
		t.Fatalf("restore instructions after rejection = %d, want 1", got)
	}
	e4bAssertUnlocked(t, fx)

	replay, err := fx.s.svc.RejectTaxpayerStatus(t.Context(), e4bChecker, "req-e4b-reject-replay",
		fx.app.Taxpayer.TIN, statusReq.Reference, TypeStatusDecisionRequest{})
	if err != nil {
		t.Fatalf("replayed rejection = %v, want nil", err)
	}
	if replay.Request == nil || replay.Request.DecisionState != TypeStatusRequestRejected {
		t.Fatalf("replayed rejected view = %+v", replay)
	}
	dispatchClosure(t, fx.s)
	if got := len(fx.filing.RestoreInstructions()); got != 1 {
		t.Fatalf("restore instructions after rejection replay = %d, want 1", got)
	}
	if got := scalarInt(t, fx.s.store,
		`SELECT count(*) FROM deregistration_filing_instruction
		 WHERE case_ref = $1 AND instruction = 'restore'`, statusReq.Reference); got != 1 {
		t.Fatalf("persisted restore instructions after rejection replay = %d, want 1", got)
	}
	e4bAssertUnlocked(t, fx)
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

func TestE4bWithdrawalAuthorizationAndAdapterValidation(t *testing.T) {
	t.Parallel()
	fx := newE4bFixture(t, "000000905", "Uma", "Umber")
	statusReq := e4bProposeDeregistration(t, fx, "CESS-E4B-5")

	e4bAssertWithdrawalForbidden(t, fx, statusReq)
	e4bAssertWithdrawalValidationErrors(t, fx, statusReq)
	e4bAssertOwnerWithdrawal(t, fx, statusReq)
	e4bAssertFilingAdapterValidation(t, fx)
}

func e4bAssertWithdrawalForbidden(t *testing.T, fx *e4bFixture, statusReq TaxpayerStatusRequest) {
	t.Helper()
	if _, err := fx.s.svc.WithdrawTaxpayerStatus(t.Context(), auth.Principal{}, "req-e4b-anon",
		fx.app.Taxpayer.TIN, statusReq.Reference, TypeStatusDecisionRequest{Reason: stringPtr("anon")}); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("anonymous withdrawal error = %v, want forbidden", err)
	}
	other := auth.Principal{ID: domain.PrincipalID("principal-other"), Roles: []auth.Role{auth.RoleApplicant}}
	if _, err := fx.s.svc.WithdrawTaxpayerStatus(t.Context(), other, "req-e4b-other",
		fx.app.Taxpayer.TIN, statusReq.Reference, TypeStatusDecisionRequest{Reason: stringPtr("other")}); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("other actor withdrawal error = %v, want forbidden", err)
	}
}

func e4bAssertWithdrawalValidationErrors(t *testing.T, fx *e4bFixture, statusReq TaxpayerStatusRequest) {
	t.Helper()
	if _, err := fx.s.svc.WithdrawTaxpayerStatus(t.Context(), e4bMaker, "req-e4b-missing-reason",
		fx.app.Taxpayer.TIN, statusReq.Reference, TypeStatusDecisionRequest{}); err == nil {
		t.Fatal("withdrawal without reason = nil error, want validation error")
	}
	if _, err := fx.s.svc.WithdrawTaxpayerStatus(t.Context(), e4bMaker, "req-e4b-missing",
		fx.app.Taxpayer.TIN, "taxpayerstat-missing", TypeStatusDecisionRequest{Reason: stringPtr("missing")}); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("withdrawal of missing case = %v, want not found", err)
	}
}

func e4bAssertOwnerWithdrawal(t *testing.T, fx *e4bFixture, statusReq TaxpayerStatusRequest) {
	t.Helper()
	// The owner may withdraw their own pending request.
	owner := auth.Principal{ID: domain.PrincipalID("principal-owner"), Roles: []auth.Role{auth.RoleApplicant}}
	view, err := fx.s.svc.WithdrawTaxpayerStatus(t.Context(), owner, "req-e4b-owner-withdraw",
		fx.app.Taxpayer.TIN, statusReq.Reference, TypeStatusDecisionRequest{Reason: stringPtr("owner withdrew")})
	if err != nil || view.Request == nil || view.Request.DecisionState != TypeStatusRequestCancelled {
		t.Fatalf("owner withdrawal = %+v/%v", view, err)
	}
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

func e4bAssertFinalPeriodInstructionErrors(ctx context.Context, t *testing.T, adapter *LocalSuspensionFilingAdapter, tx pgx.Tx) {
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

func e4bAssertRestoreInstructionErrors(ctx context.Context, t *testing.T, adapter *LocalSuspensionFilingAdapter, tx pgx.Tx) {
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
	if _, err := fx.s.svc.RejectTaxpayerStatus(t.Context(), e4bChecker, "req-e4b-rej",
		fx.app.Taxpayer.TIN, statusReq.Reference,
		TypeStatusDecisionRequest{Revision: stringInt(1), Reason: stringPtr("rejected")}); err != nil {
		t.Fatalf("reject case: %v", err)
	}
	if _, err := fx.s.svc.WithdrawTaxpayerStatus(t.Context(), e4bMaker, "req-e4b-withdraw-rejected",
		fx.app.Taxpayer.TIN, statusReq.Reference,
		TypeStatusDecisionRequest{Reason: stringPtr("withdraw rejected")}); !errors.Is(err, ErrStateConflict) {
		t.Fatalf("withdrawal of rejected case = %v, want state conflict", err)
	}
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
	if got := scalarInt(t, fx.s.store,
		`SELECT count(*) FROM deregistration_filing_instruction
		 WHERE case_ref = $1 AND instruction = 'truncate'`, statusReq.Reference); got != 1 {
		t.Fatalf("persisted truncate instructions = %d, want 1", got)
	}

}
