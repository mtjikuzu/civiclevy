package payments

import (
	"strconv"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/paymentcontract"
)

const reservationReduced = "refund_reservation_reduced"

func (c RefundClaim) reducedAmount(pack *countrypack.Pack, input string) (domain.Money, error) {
	policy, ok, err := RefundPolicyFor(pack, c.TaxType)
	if err != nil || !ok || c.Currency != pack.Currency || c.fractionalDigits != pack.FractionalDigits {
		return domain.Money{}, domain.ErrUnavailable
	}
	amount, err := pack.Money(input)
	minor := amount.MinorUnits()
	if err != nil || minor <= 0 || minor < policy.PayoutFloorMinor || minor >= c.amountMinor {
		return domain.Money{}, refundAmountError(string(domain.ReasonReducedAmountInvalid),
			"Supply a positive amount at or above the refund floor and below the current claim amount.")
	}
	return amount, nil
}

func (c RefundClaim) reduction(amount domain.Money) InstructionRequest {
	payload := &paymentcontract.RefundReservationReduced{}
	*payload.Marker() = domain.VersionOne("RefundReservationReduced")
	payload.RefundReference, payload.Amount = c.Reference, amount.String()
	return InstructionRequest{
		Message: reservationReduced, Reference: c.Reference + ":" + strconv.Itoa(c.Revision), Payload: payload,
	}
}

func (c RefundClaim) transitionReduction(a InstructionAnswer, minor int64) (RefundClaim, error) {
	if c.State != RefundClaimStateReducing || c.Reference != a.Reference {
		return RefundClaim{}, domain.ErrConflict
	}
	c.State, c.Revision = refundPendingApproval, c.Revision+1
	if a.Outcome == InstructionStateRefused && a.Reason != "" {
		c.RefusalReason = a.Reason
		return c, nil
	}
	amount, err := domain.NewMoney(c.Currency, c.fractionalDigits, minor)
	if err != nil || a.Outcome != InstructionStateAnswered || a.AccountReference != c.AccountReference ||
		minor <= 0 || minor >= c.amountMinor || a.Amount != amount.String() {
		return RefundClaim{}, domain.ErrMalformedPayload
	}
	c.Amount, c.amountMinor = a.Amount, minor
	return c, nil
}
