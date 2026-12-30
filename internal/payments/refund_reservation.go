package payments

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"github.com/mtjikuzu/civiclevy/internal/delivery"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/paymentcontract"
)

const (
	// RefundReservedAction is Accounting's confirmation of a reservation.
	RefundReservedAction = "refund_reserved"
	reservationRequested = "refund_reservation_requested"
	holdReleased         = "refund_hold_released"
	holdActive           = "refund_hold_active"
)

// A second attempt needs its own instruction log and outbox identity. The
// subject and refund reference on the wire always identify the original claim.
func (c RefundClaim) reservation() ParkedInstruction {
	in := &paymentcontract.RefundReservationRequested{AccountReference: c.AccountReference}
	*in.Marker() = domain.VersionOne("RefundReservationRequested")
	in.RefundReference, in.Amount = c.Reference, c.Amount
	key := c.Reference
	if c.State == refundVerifying && c.Revision > 1 {
		key += ":" + strconv.Itoa(c.Revision)
	}
	return ParkedInstruction{Message: reservationRequested, Reference: key, Payload: in}
}

func decodeRefundReserved(event delivery.Event) (InstructionAnswer, bool, error) {
	var payload struct {
		domain.PayloadSchema
		RefundReference  string `json:"refund_reference"`
		AccountReference string `json:"account_reference"`
		Amount           string `json:"amount"`
	}
	if err := json.Unmarshal(event.Data, &payload); err != nil {
		return InstructionAnswer{}, false, fmt.Errorf("%w: decode refund reservation: %w", domain.ErrMalformedPayload, err)
	}
	if err := checkAnswerSchema(payload.SchemaID, payload.SchemaVersion, "RefundReserved"); err != nil {
		return InstructionAnswer{}, false, err
	}
	if strings.TrimSpace(payload.RefundReference) == "" || payload.RefundReference != event.Subject ||
		strings.TrimSpace(payload.AccountReference) == "" || strings.TrimSpace(payload.Amount) == "" {
		return InstructionAnswer{}, false, domain.ErrMalformedPayload
	}
	return InstructionAnswer{
		EventID: event.ID, Source: Source, Message: reservationRequested, Outcome: InstructionStateAnswered,
		Reference: payload.RefundReference, AccountReference: payload.AccountReference, Amount: payload.Amount,
	}, true, nil
}

func (c RefundClaim) releaseConfirmed(a InstructionAnswer) bool {
	return c.State == refundVerifying && a.Message == holdReleased &&
		a.Outcome == InstructionStateAnswered && a.Reference == c.CreditReference
}

func (c RefundClaim) transitionReservation(a InstructionAnswer, credit ReservableCredit, lock JournalLock) (RefundClaim, error) {
	switch {
	case c.releaseConfirmed(a):
		c.CreditReference, c.State = "", refundSubmitted
		c.VerificationReference, c.PauseReason = "", ""
	case c.State != refundSubmitted || a.Message != reservationRequested || a.Reference != c.Reference:
		return RefundClaim{}, domain.ErrConflict
	case a.Outcome == InstructionStateAnswered:
		if a.AccountReference != c.AccountReference || a.Amount != c.Amount {
			return RefundClaim{}, domain.ErrMalformedPayload
		}
		c.State = refundReserved
	case a.Outcome != InstructionStateRefused || a.Reason == "":
		return RefundClaim{}, domain.ErrMalformedPayload
	case a.Reason == holdActive:
		if err := c.waitForCredit(credit); err != nil {
			return RefundClaim{}, err
		}
	default:
		c.State, c.RefusalReason = refundRefused, a.Reason
		if a.Reason == string(domain.ReasonJournalLockActive) && lock.Held {
			c.JournalLockRequest = lock.Request
		}
	}
	c.Revision++
	return c, nil
}
