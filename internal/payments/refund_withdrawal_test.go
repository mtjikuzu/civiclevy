package payments

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/accountingcontract"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

func refundWithdrawalPath(ref string) string {
	return strings.Replace(RefundClaimWithdrawalPath, "{claim}", ref, 1)
}

func openRefundTestClaim(t *testing.T, h http.Handler, account string) RefundClaim {
	t.Helper()
	rec := payoutHTTP(t, h, payoutOwner(), http.MethodPost, refundTestPath, refundTestBody(account))
	var claim RefundClaim
	if rec.Code != http.StatusCreated || json.Unmarshal(rec.Body.Bytes(), &claim) != nil || claim.Reference == "" {
		t.Fatalf("open claim = %d %s", rec.Code, rec.Body)
	}
	return claim
}

func confirmRefundTestReservation(t *testing.T, consumer *AnswerConsumer, claim RefundClaim) {
	t.Helper()
	event := answerTestEvent(RefundReservedAction, "confirmation", fmt.Sprintf(
		`{"schema_id":"RefundReserved","schema_version":1,"refund_reference":%q,"account_reference":%q,"amount":%q}`,
		claim.Reference, claim.AccountReference, claim.Amount))
	event.Subject = claim.Reference
	if err := consumer.Consume(t.Context(), event); err != nil {
		t.Fatal(err)
	}
}

func consumeRefundCancellation(t *testing.T, consumer *AnswerConsumer, action, id, ref string) {
	t.Helper()
	var body string
	if action == accountingcontract.ActionInstructionApplied {
		body = fmt.Sprintf(`{"schema_id":"InstructionApplied","schema_version":1,"message":"refund_cancelled","reference":%q,"subject":%q}`, ref, ref)
	} else {
		body = fmt.Sprintf(`{"schema_id":"InstructionRefused","schema_version":1,"source":%q,"message":"refund_cancelled","reference":%q,"reason":"reservation_unknown"}`, Source, ref)
	}
	if err := consumer.Consume(t.Context(), answerTestEvent(action, id, body)); err != nil {
		t.Fatal(err)
	}
}

func assertWithdrawalEvent(t *testing.T, st *Store, claim RefundClaim, wantState string) {
	t.Helper()
	var count, valid int
	err := st.QueryRow(t.Context(), `SELECT count(*), count(*) FILTER (
		WHERE subject=$1 AND data->>'claim_reference'=$1 AND data->>'state'=$2
		AND data->>'taxpayer_reference'=$3 AND data->>'schema_id'=$4
		AND data->>'schema_version'='1'
	) FROM payments.outbox WHERE event_type=$5`, claim.Reference, wantState, payoutTestTaxpayer,
		SchemaRefundClaimDecided, RefundClaimDecidedType).Scan(&count, &valid)
	if err != nil || count != 1 || valid != 1 {
		t.Fatalf("decided events = %d, valid = %d, err = %v", count, valid, err)
	}
}

func refundCancellationCount(t *testing.T, st *Store, ref string) (outbox, instructions int) {
	t.Helper()
	err := st.QueryRow(t.Context(), `SELECT
		(SELECT count(*) FROM payments.outbox WHERE event_type=$1 AND subject=$2),
		(SELECT count(*) FROM payments.instruction WHERE message=$3 AND reference=$2)`,
		"io.civiclevy.payments.refund_cancelled", ref, refundCancelledMessage).Scan(&outbox, &instructions)
	if err != nil {
		t.Fatal(err)
	}
	return outbox, instructions
}

func assertCancellationPending(t *testing.T, st *Store, ref string, want bool) {
	t.Helper()
	var pending bool
	err := st.QueryRow(t.Context(), `SELECT cancellation_pending FROM payments.refund_claim WHERE reference=$1`, ref).Scan(&pending)
	if err != nil || pending != want {
		t.Fatalf("cancellation pending = %t, want %t, err = %v", pending, want, err)
	}
}

func TestRefundWithdrawalOfReservedClaimWaitsForCancellation(t *testing.T) {
	t.Parallel()
	registry := payoutRegistry()
	svc := payoutTestService(t, registry, payoutTestStepUp{valid: payoutTestCode})
	account := createPayoutTestAccount(t, svc)
	verifyRefundDestination(t, svc, account.Reference)
	ledger := refundLedger(svc.pack.Currency)
	h := NewRefundClaimHandler(svc.store, svc.pack, svc.clock, registry, ledger)
	claim := openRefundTestClaim(t, h, account.Reference)
	consumer := NewAnswerConsumer(svc.store, svc.clock, RefundAnswerHandlers(ledger, svc.clock, svc.pack, registry, &stubFilingFacts{}))
	confirmRefundTestReservation(t, consumer, claim)
	rec := payoutHTTP(t, h, payoutOwner(), http.MethodPost, refundWithdrawalPath(claim.Reference), "")
	var after RefundClaim
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &after) != nil ||
		after.State != RefundClaimStateWithdrawn || after.Revision <= 2 {
		t.Fatalf("withdraw = %d %s", rec.Code, rec.Body)
	}
	assertCancellationPending(t, svc.store, claim.Reference, true)
	if outbox, instructions := refundCancellationCount(t, svc.store, claim.Reference); outbox != 1 || instructions != 1 {
		t.Fatalf("cancellation outbox=%d instructions=%d", outbox, instructions)
	}
	assertWithdrawalEvent(t, svc.store, claim, RefundClaimStateWithdrawn)
	assertPayoutHTTPProblem(t, h, payoutOwner(), payoutHTTPProblemCase{
		method: http.MethodPost, path: refundTestPath, body: refundTestBody(account.Reference),
		status: http.StatusConflict, reason: string(domain.ReasonClaimAlreadyOpen),
	})
	consumeRefundCancellation(t, consumer, accountingcontract.ActionInstructionApplied, "cancel-applied", claim.Reference)
	assertCancellationPending(t, svc.store, claim.Reference, false)
	replacement := openRefundTestClaim(t, h, account.Reference)
	if replacement.Reference == claim.Reference || replacement.State != refundSubmitted {
		t.Fatalf("replacement = %+v", replacement)
	}
}

func TestRefundWithdrawalOfVerifyingClaimSkipsCancellation(t *testing.T) {
	t.Parallel()
	registry := payoutRegistry()
	svc := payoutTestService(t, registry, payoutTestStepUp{valid: payoutTestCode})
	account := createPayoutTestAccount(t, svc)
	verifyRefundDestination(t, svc, account.Reference)
	ledger := refundLedger(svc.pack.Currency)
	ledger.credit.Free, ledger.credit.Held = "0.00", ledger.credit.Reservable
	ledger.credit.Credits = []ReservableCreditLot{{Held: true, CreditReference: holdRef}}
	h := NewRefundClaimHandler(svc.store, svc.pack, svc.clock, registry, ledger)
	claim := openRefundTestClaim(t, h, account.Reference)
	if claim.State != refundVerifying || claim.CreditReference != holdRef {
		t.Fatalf("waiting claim = %+v", claim)
	}
	rec := payoutHTTP(t, h, payoutOwner(), http.MethodPost, refundWithdrawalPath(claim.Reference), "")
	var after RefundClaim
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &after) != nil ||
		after.State != RefundClaimStateWithdrawn {
		t.Fatalf("withdraw = %d %s", rec.Code, rec.Body)
	}
	assertCancellationPending(t, svc.store, claim.Reference, false)
	if outbox, instructions := refundCancellationCount(t, svc.store, claim.Reference); outbox != 0 || instructions != 0 {
		t.Fatalf("verifying cancellation outbox=%d instructions=%d", outbox, instructions)
	}
	assertWithdrawalEvent(t, svc.store, claim, RefundClaimStateWithdrawn)
	replacement := openRefundTestClaim(t, h, account.Reference)
	if replacement.State != refundVerifying || replacement.CreditReference != holdRef {
		t.Fatalf("replacement = %+v", replacement)
	}
	var open int
	err := svc.store.QueryRow(t.Context(), `SELECT count(*) FROM payments.refund_verification
		WHERE credit_reference=$1 AND claim_reference=$2 AND state='open'`, holdRef, replacement.Reference).Scan(&open)
	if err != nil || open != 1 {
		t.Fatalf("open verification = %d, %v", open, err)
	}
}

func TestRefundRejectionByCheckerAndWithdrawalGuards(t *testing.T) {
	t.Parallel()
	registry := payoutRegistry()
	svc := payoutTestService(t, registry, payoutTestStepUp{valid: payoutTestCode})
	account := createPayoutTestAccount(t, svc)
	verifyRefundDestination(t, svc, account.Reference)
	ledger := refundLedger(svc.pack.Currency)
	h := NewRefundClaimHandler(svc.store, svc.pack, svc.clock, registry, ledger)
	claim := openRefundTestClaim(t, h, account.Reference)
	approver := auth.Principal{ID: "refund-approver", Roles: []auth.Role{RoleRefundApprover}}
	rec := payoutHTTP(t, h, approver, http.MethodPost, refundWithdrawalPath(claim.Reference), "")
	var after RefundClaim
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &after) != nil ||
		after.State != RefundClaimStateRejected {
		t.Fatalf("reject = %d %s", rec.Code, rec.Body)
	}
	assertWithdrawalEvent(t, svc.store, claim, RefundClaimStateRejected)
	if outbox, instructions := refundCancellationCount(t, svc.store, claim.Reference); outbox != 1 || instructions != 1 {
		t.Fatalf("reject cancellation outbox=%d instructions=%d", outbox, instructions)
	}
	consumer := NewAnswerConsumer(svc.store, svc.clock, RefundAnswerHandlers(ledger, svc.clock, svc.pack, registry, &stubFilingFacts{}))
	confirmRefundTestReservation(t, consumer, claim)
	assertCancellationPending(t, svc.store, claim.Reference, true)
	consumeRefundCancellation(t, consumer, accountingcontract.ActionInstructionRefused, "cancel-refused", claim.Reference)
	assertCancellationPending(t, svc.store, claim.Reference, false)
	assertPayoutHTTPProblem(t, h, approver, payoutHTTPProblemCase{
		method: http.MethodPost, path: refundWithdrawalPath(claim.Reference),
		status: http.StatusConflict, reason: string(domain.ReasonInvalidState),
	})
	assertRefundWithdrawalGuardFailures(t, h, claim.Reference, account.Reference)
}

func assertRefundWithdrawalGuardFailures(t *testing.T, h http.Handler, claimRef, account string) {
	t.Helper()
	assertPayoutHTTPProblem(t, h, payoutOwner(), payoutHTTPProblemCase{
		method: http.MethodGet, path: refundWithdrawalPath(claimRef),
		status: http.StatusMethodNotAllowed,
	})
	assertPayoutHTTPProblem(t, h, auth.Principal{}, payoutHTTPProblemCase{
		method: http.MethodPost, path: refundWithdrawalPath(claimRef), status: http.StatusUnauthorized,
	})
	assertPayoutHTTPProblem(t, h, payoutOfficer(payoutMakerID), payoutHTTPProblemCase{
		method: http.MethodPost, path: refundWithdrawalPath(claimRef),
		status: http.StatusForbidden, reason: string(domain.ReasonRoleMissing),
	})
	other := auth.Principal{ID: "other-applicant", Roles: []auth.Role{auth.RoleApplicant}}
	assertPayoutHTTPProblem(t, h, other, payoutHTTPProblemCase{
		method: http.MethodPost, path: refundWithdrawalPath(claimRef), status: http.StatusNotFound,
	})
	assertPayoutHTTPProblem(t, h, payoutOwner(), payoutHTTPProblemCase{
		method: http.MethodPost, path: refundWithdrawalPath("RFC-MISSING"), status: http.StatusNotFound,
	})
	unwired := NewRefundClaimHandler(nil, nil, nil, nil, nil)
	assertPayoutHTTPProblem(t, unwired, payoutOwner(), payoutHTTPProblemCase{
		method: http.MethodPost, path: refundWithdrawalPath(account), status: http.StatusServiceUnavailable,
	})
}
