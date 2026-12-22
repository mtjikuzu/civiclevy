package registration

import (
	"errors"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/outbox"
)

func TestE16iWrongSettlementLeavesBalanceBlocked(t *testing.T) {
	t.Parallel()
	fx := newE4cFixture(t, "000000996", "Fara", "Field")
	fx.balances.SeedBalance(TaxTypeBalance{TaxType: "vat", Amount: "50.00", Kind: BalanceKindCredit})
	ref := e4cProposeDeregistration(t, fx, "CESS-E16I-1").Reference
	reg := fx.vat.Reference
	refund := deregistrationRefundReference(ref, "vat")
	for _, evidence := range []RefundSettlement{
		{ref, reg, "another-refund"},
		{ref, "another-registration", refund},
		{"another-case", reg, refund},
		{ref, reg, ""},
		{ref, "", refund},
		{"", reg, refund},
	} {
		if _, err := fx.s.svc.ConfirmDeregistrationRefund(t.Context(), ScheduledServicePrincipal(), "wrong-settlement", evidence); !errors.Is(err, ErrDeregistrationRefundNotFound) {
			t.Fatalf("mismatched evidence %+v returned %v", evidence, err)
		}
	}
	e4cRunDaily(t, fx, "after-wrong-settlement")
	e4iAssertRefundStateRequested(t, fx, ref)
	r4cAssertGate(t, e4cClearance(t, fx, ref), SuspensionCheckBalances, SuspensionCheckFailed, DeregistrationReasonCreditRefundPending)
	e4cAssertBlockedApproval(t, e4cAttemptApproval(t, fx, ref))

	fx.balances.ClearBalance("vat")
	e4cRunDaily(t, fx, "balance-now-zero")
	r4cAssertGate(t, e4cClearance(t, fx, ref), SuspensionCheckBalances, SuspensionCheckFailed, DeregistrationReasonCreditRefundPending)
}

func TestE16iDuplicateSettlementRecordsOneConfirmationAndOneTask(t *testing.T) {
	t.Parallel()
	fx := newE4cFixture(t, "000000997", "Gina", "Grove")
	fx.balances.SeedBalance(TaxTypeBalance{TaxType: "vat", Amount: "50.00", Kind: BalanceKindCredit})
	ref := e4cProposeDeregistration(t, fx, "CESS-E16I-2").Reference
	event := e4iStoredEvent(t, fx, outbox.RefundClearanceEventType, ref)
	if event.Data.RegistrationReference != fx.vat.Reference || event.Data.TaskPayload.Registration != fx.vat.Reference {
		t.Fatalf("refund task registration = %+v", event.Data)
	}
	evidence := RefundSettlement{ref, fx.vat.Reference, event.Data.TaskPayload.RefundReference}
	for _, id := range []string{"settled", "replayed"} {
		if _, err := fx.s.svc.ConfirmDeregistrationRefund(t.Context(), ScheduledServicePrincipal(), id, evidence); err != nil {
			t.Fatal(err)
		}
		fx.clock.Set(fx.clock.Now().Add(time.Hour))
	}
	e4cRunDaily(t, fx, "after-settlement")
	e4cRunDaily(t, fx, "repeat-clearance")
	if got := scalarInt(t, fx.s.store, `SELECT count(*) FROM mutation_audit WHERE target=$1 AND action='refund_confirmed'`, evidence.RefundReference); got != 1 {
		t.Fatalf("confirmations = %d, want 1", got)
	}
	r4cAssertGate(t, e4cClearance(t, fx, ref), SuspensionCheckBalances, SuspensionCheckPassed, DeregistrationReasonCreditRefundConfirmed)
	e4iAssertSettledRefundAndApproval(t, fx, ref, RefundClearanceIdempotencyKey(ref, "vat"))
}
