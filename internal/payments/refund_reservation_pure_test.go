package payments

import (
	"errors"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/domain"
)

func TestRefundReservedAnswerRequiresCompleteEvidence(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		body string
		want error
	}{
		{`{"schema_id":"RefundReserved","schema_version":1,"refund_reference":"RFC-1","account_reference":"ACC-1","amount":"300.00"}`, nil},
		{`{"schema_id":"RefundReserved","schema_version":1,"refund_reference":"RFC-1","amount":"300.00"}`, domain.ErrMalformedPayload},
		{`{"schema_id":"RefundReserved","schema_version":2}`, domain.ErrUnknownVersion},
		{"{", domain.ErrMalformedPayload},
	} {
		event := answerTestEvent("refund_reserved", answerEventOne, tc.body)
		event.Subject = "RFC-1"
		answer, keep, err := decodeInstructionAnswer(event)
		if !errors.Is(err, tc.want) || keep != (tc.want == nil) {
			t.Errorf("decode %s = %+v, %v", tc.body, answer, err)
		}
	}
}

func TestRefundReservationTransitions(t *testing.T) {
	t.Parallel()
	submitted := RefundClaim{State: refundSubmitted, Reference: "RFC-1", Revision: 1,
		AccountReference: refundTestAccount, Amount: "300.00"}
	waiting := submitted
	waiting.State, waiting.CreditReference = refundVerifying, holdRef
	held := ReservableCredit{Credits: []ReservableCreditLot{{Held: true, CreditReference: holdRef}}}
	lock := JournalLock{Held: true, Request: "AR-2"}
	confirmed := InstructionAnswer{Message: reservationRequested, Reference: submitted.Reference,
		Outcome: InstructionStateAnswered, AccountReference: submitted.AccountReference, Amount: submitted.Amount}
	wrong := confirmed
	wrong.Amount = "200.00"
	release := InstructionAnswer{Message: holdReleased, Reference: holdRef, Outcome: InstructionStateAnswered}
	refused := func(reason string) InstructionAnswer {
		return InstructionAnswer{Message: reservationRequested, Reference: submitted.Reference,
			Outcome: InstructionStateRefused, Reason: reason}
	}
	for _, tc := range []struct {
		name                           string
		before                         RefundClaim
		answer                         InstructionAnswer
		state, reason, request, credit string
		want                           error
	}{
		{"confirmed", submitted, confirmed, refundReserved, "", "", "", nil},
		{"amount mismatch", submitted, wrong, "", "", "", "", domain.ErrMalformedPayload},
		{"late hold", submitted, refused(holdActive), refundVerifying, "", "", holdRef, nil},
		{"lock", submitted, refused("journal_lock_active"), refundRefused, "journal_lock_active", lock.Request, "", nil},
		{"insufficient", submitted, refused("credit_insufficient"), refundRefused, "credit_insufficient", "", "", nil},
		{"no reason", submitted, refused(""), "", "", "", "", domain.ErrMalformedPayload},
		{"release", waiting, release, refundSubmitted, "", "", "", nil},
		{"unexpected confirmation", waiting, confirmed, "", "", "", "", domain.ErrConflict},
	} {
		after, err := tc.before.transitionReservation(tc.answer, held, lock)
		if !errors.Is(err, tc.want) || after.State != tc.state || after.RefusalReason != tc.reason ||
			after.JournalLockRequest != tc.request || after.CreditReference != tc.credit || err == nil && after.Revision != 2 {
			t.Errorf("%s: after = %+v, err = %v", tc.name, after, err)
		}
	}
	if _, err := submitted.transitionReservation(refused(holdActive), ReservableCredit{}, lock); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("missing held credit = %v", err)
	}
}
