package payments

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/delivery"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/paymentcontract"
)

// Claim states and event identifiers for the ledger's approval answer.
const (
	RefundClaimStateAwaitingFunding = "awaiting_funding"
	RefundClaimStateSettledBySetOff = "settled_by_set_off"
	RefundReadyAction               = "refund_ready"
	RefundSetOffNotifiedAction      = "refund_set_off_notified"
	RefundSetOffNotifiedType        = paymentcontract.TypePrefix + RefundSetOffNotifiedAction
	SchemaRefundSetOffNotified      = "RefundSetOffNotified"
)

// RefundSetOffNotified lists the debts Accounting cleared in allocation order.
type RefundSetOffNotified struct {
	domain.PayloadSchema
	ClaimReference    string                            `json:"claim_reference"`
	TaxpayerReference string                            `json:"taxpayer_reference"`
	RefundReference   string                            `json:"refund_reference"`
	SetOffs           []paymentcontract.LiabilityAmount `json:"set_offs"`
	NetResidual       string                            `json:"net_residual"`
	Interest          string                            `json:"interest"`
	VoucherNumber     string                            `json:"voucher_number"`
	AgencyOffsets     []AgencyOffset                    `json:"agency_offsets,omitempty"`
}

func decodeRefundReady(event delivery.Event) (InstructionAnswer, bool, error) {
	var payload struct {
		domain.PayloadSchema
		RefundReference string                            `json:"refund_reference"`
		SetOffs         []paymentcontract.LiabilityAmount `json:"set_offs"`
		NetResidual     string                            `json:"net_residual"`
		VoucherNumber   string                            `json:"voucher_number"`
	}
	if err := json.Unmarshal(event.Data, &payload); err != nil {
		return InstructionAnswer{}, false, fmt.Errorf("%w: decode refund_ready: %w", domain.ErrMalformedPayload, err)
	}
	if err := checkAnswerSchema(payload.SchemaID, payload.SchemaVersion, "RefundReady"); err != nil {
		return InstructionAnswer{}, false, err
	}
	if strings.TrimSpace(payload.RefundReference) == "" || event.Subject != payload.RefundReference ||
		payload.SetOffs == nil || strings.TrimSpace(payload.NetResidual) == "" || strings.TrimSpace(payload.VoucherNumber) == "" {
		return InstructionAnswer{}, false, domain.ErrMalformedPayload
	}
	return InstructionAnswer{
		EventID: event.ID, Outcome: InstructionStateAnswered, Source: Source,
		Message: instructionRefundApproved, Reference: payload.RefundReference,
		SetOffs: payload.SetOffs, NetResidual: payload.NetResidual, VoucherNumber: payload.VoucherNumber,
	}, true, nil
}

func (c RefundClaim) transitionSetOff(pack *countrypack.Pack, a InstructionAnswer) (RefundClaim, []int64, error) {
	if c.State != refundApproved || a.Message != instructionRefundApproved || a.Reference != c.Reference {
		return RefundClaim{}, nil, domain.ErrConflict
	}
	c.Revision++
	if a.Outcome == InstructionStateRefused && a.Reason != "" {
		c.State, c.RefusalReason, c.ApprovedBySystem = refundPendingApproval, a.Reason, false
		return c, nil, nil
	}
	if a.Outcome != InstructionStateAnswered || a.SetOffs == nil || a.VoucherNumber == "" {
		return RefundClaim{}, nil, domain.ErrMalformedPayload
	}
	if pack == nil || pack.Currency != c.Currency || pack.FractionalDigits != c.fractionalDigits {
		return RefundClaim{}, nil, domain.ErrUnavailable
	}
	residual, err := pack.Money(a.NetResidual)
	if err != nil {
		return RefundClaim{}, nil, domain.ErrMalformedPayload
	}
	minor := residual.MinorUnits()
	lines, err := reconcileSetOffs(pack, c.Amount, minor, a.SetOffs)
	if err != nil {
		return RefundClaim{}, nil, err
	}
	c.State = refundPayableState(minor)
	c.SetOffs, c.NetResidual, c.VoucherNumber = a.SetOffs, residual.String(), a.VoucherNumber
	c.residualMinor = &minor
	return c, lines, nil
}

func refundPayableState(minor int64) string {
	if minor == 0 {
		return RefundClaimStateSettledBySetOff
	}
	return RefundClaimStateAwaitingFunding
}

// Check the ledger totals without selecting debts or allocating credit.
// Subtracting each bounded line avoids overflow even for a malformed reply.
func reconcileSetOffs(pack *countrypack.Pack, amount string, residual int64, lines []paymentcontract.LiabilityAmount) ([]int64, error) {
	remaining, err := pack.MoneyMinor(amount)
	if err != nil {
		return nil, domain.ErrUnavailable
	}
	seen := make(map[string]bool, len(lines))
	amounts := make([]int64, len(lines))
	for i, line := range lines {
		ref := strings.TrimSpace(line.LiabilityReference)
		minor, err := pack.MoneyMinor(line.Amount)
		if ref == "" || ref != line.LiabilityReference || seen[ref] || err != nil || minor <= 0 || minor > remaining {
			return nil, domain.ErrMalformedPayload
		}
		seen[ref] = true
		amounts[i] = minor
		remaining -= minor
	}
	if remaining != residual {
		return nil, domain.ErrMalformedPayload
	}
	return amounts, nil
}
