package registration

import (
	"net/http"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/outbox"
)

// A settlement Accounting posts for the wrong refund, registration or case is
// refused and audited, and the balance gate keeps waiting for the real one even
// after the balance reads zero.
func TestE16iWrongSettlementLeavesBalanceBlocked(t *testing.T) {
	t.Parallel()
	fx := newE4cFixture(t, "000000996", "Fara", "Field")
	seedBalance(t, fx.s, fx.vat.Reference, creditBalance("50.00"))
	ref := e4cProposeDeregistration(t, fx, "CESS-E16I-1").Reference
	reg := fx.vat.Reference
	refund := deregistrationRefundReference(ref, "vat")
	var notFound, invalid int64
	for _, tc := range []struct {
		name, registration, caseRef, refundRef string
		status                                 int
	}{
		{"another refund", reg, ref, "another-refund", http.StatusNotFound},
		{"another registration", "typereg-another", ref, refund, http.StatusNotFound},
		{"another case", reg, "another-case", refund, http.StatusNotFound},
		{"blank refund", reg, ref, "", http.StatusUnprocessableEntity},
		{"blank case", reg, "", refund, http.StatusUnprocessableEntity},
	} {
		want, reason := &notFound, refusalReasonNotFound
		if tc.status == http.StatusUnprocessableEntity {
			want, reason = &invalid, refusalReasonValidationFailed
		}
		*want++
		rec := e4cSettle(t, fx, tokenService, tc.registration, tc.caseRef, tc.refundRef, "")
		e4cAssertSettlementRefused(t, fx, rec, tc.status, "principal-service", reason, *want)
	}
	e4cRunDaily(t, fx, "after-wrong-settlement")
	e4iAssertRefundStateRequested(t, fx, ref)
	r4cAssertGate(t, e4cClearance(t, fx, ref), SuspensionCheckBalances, SuspensionCheckFailed, DeregistrationReasonCreditRefundPending)
	e4cAssertBlockedApproval(t, e4cAttemptApproval(t, fx, ref),
		SuspensionCheckBalances+":"+DeregistrationReasonCreditRefundPending)

	seedBalance(t, fx.s, fx.vat.Reference, zeroBalance())
	e4cRunDaily(t, fx, "balance-now-zero")
	r4cAssertGate(t, e4cClearance(t, fx, ref), SuspensionCheckBalances, SuspensionCheckFailed, DeregistrationReasonCreditRefundPending)
	e4cAssertBlockedApproval(t, e4cAttemptApproval(t, fx, ref),
		SuspensionCheckBalances+":"+DeregistrationReasonCreditRefundPending)
}

// Accounting posting the same settlement again, under the same idempotency key
// or a new one, records one confirmation and leaves one refund task.
func TestE16iDuplicateSettlementRecordsOneConfirmationAndOneTask(t *testing.T) {
	t.Parallel()
	fx := newE4cFixture(t, "000000997", "Gina", "Grove")
	seedBalance(t, fx.s, fx.vat.Reference, creditBalance("50.00"))
	ref := e4cProposeDeregistration(t, fx, "CESS-E16I-2").Reference
	event := e4iStoredEvent(t, fx, outbox.RefundClearanceEventType, ref)
	if event.Data.RegistrationReference != fx.vat.Reference || event.Data.TaskPayload.Registration != fx.vat.Reference {
		t.Fatalf("refund task registration = %+v", event.Data)
	}
	refund := event.Data.TaskPayload.RefundReference
	for _, key := range []string{"settled", "settled", "replayed"} {
		rec := e4cSettle(t, fx, tokenService, fx.vat.Reference, ref, refund, key)
		assertStatus(t, rec, http.StatusOK)
		requireEqual(t, "settled refund state", e4cDecodeRefund(t, rec).State, DeregistrationRefundStateConfirmed)
		fx.clock.Set(fx.clock.Now().Add(time.Hour))
	}
	e4cRunDaily(t, fx, "after-settlement")
	e4cRunDaily(t, fx, "repeat-clearance")
	requireRows(t, fx.s, "refund confirmations", 1,
		`SELECT count(*) FROM mutation_audit WHERE target = $1 AND action = 'refund_confirmed'`, refund)
	requireRows(t, fx.s, "settlement audit records", 1,
		`SELECT count(*) FROM audit_record WHERE target = $1 AND action = $2 AND outcome = 'success'`,
		refund, actionRefundSettlementRecorded)
	r4cAssertGate(t, e4cClearance(t, fx, ref), SuspensionCheckBalances, SuspensionCheckPassed, DeregistrationReasonCreditRefundConfirmed)
	e4iAssertSettledRefundAndApproval(t, fx, ref, RefundClearanceIdempotencyKey(ref, "vat"))
}
