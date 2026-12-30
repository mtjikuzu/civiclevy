package payments

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/mtjikuzu/civiclevy/internal/accountingcontract"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/delivery"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/paymentcontract"
)

// RefundClaimStateOffsetting keeps an approved refund out of funding while
// Accounting applies deductions from the post-tax balance.
const RefundClaimStateOffsetting = "offsetting"

// AgencyOffset identifies one agency deduction on the taxpayer's notice.
type AgencyOffset struct {
	AgencyCode           string `json:"agency_code"`
	AgencyClaimReference string `json:"agency_claim_reference"`
	Amount               string `json:"amount"`
	Basis                string `json:"basis"`
}

type agencyAllocation struct {
	claim, agency, basis, key string
	minor                     int64
	applied                   bool
}

func allocateAgencyOffsets(ordered []agencyAllocation, remaining int64) []agencyAllocation {
	var plan []agencyAllocation
	for _, line := range ordered {
		if remaining <= 0 {
			break
		}
		line.minor = min(line.minor, remaining)
		remaining -= line.minor
		plan = append(plan, line)
	}
	return plan
}

func (line agencyAllocation) instruction(c RefundClaim) (InstructionRequest, error) {
	amount, err := domain.NewMoney(c.Currency, c.fractionalDigits, line.minor)
	if err != nil {
		return InstructionRequest{}, err
	}
	in := &paymentcontract.RefundAgencyOffset{
		Refund:     paymentcontract.Refund{RefundReference: c.Reference},
		AgencyCode: line.agency, AgencyClaimReference: line.key, Amount: amount.String(),
	}
	*in.Marker() = domain.VersionOne("RefundAgencyOffset")
	return InstructionRequest{Message: paymentcontract.RefundAgencyOffsetAction, Reference: line.key, Payload: in}, nil
}

func decodeAgencyOffsets(event delivery.Event) (InstructionAnswer, bool, error) {
	var payload struct {
		domain.PayloadSchema
		RefundReference string         `json:"refund_reference"`
		Offsets         []AgencyOffset `json:"offsets"`
		Payable         string         `json:"payable"`
	}
	if err := json.Unmarshal(event.Data, &payload); err != nil {
		return InstructionAnswer{}, false, fmt.Errorf("%w: decode agency offsets: %w", domain.ErrMalformedPayload, err)
	}
	if err := checkAnswerSchema(payload.SchemaID, payload.SchemaVersion, accountingcontract.SchemaRefundOffsetApplied); err != nil {
		return InstructionAnswer{}, false, err
	}
	if strings.TrimSpace(payload.RefundReference) == "" || payload.RefundReference != event.Subject ||
		len(payload.Offsets) == 0 || strings.TrimSpace(payload.Payable) == "" {
		return InstructionAnswer{}, false, domain.ErrMalformedPayload
	}
	return InstructionAnswer{
		EventID: event.ID, Source: Source, Message: paymentcontract.RefundAgencyOffsetAction, Outcome: InstructionStateAnswered,
		Reference: payload.RefundReference, Offsets: payload.Offsets, NetResidual: payload.Payable,
	}, true, nil
}

// Accounting reports a cumulative prefix in journal order. Only new lines
// reduce the last confirmed residual. Use the stored basis for the notice.
func reconcileAgencyOffsets(pack *countrypack.Pack, c RefundClaim, plan []agencyAllocation, a InstructionAnswer) (RefundClaim, []AgencyOffset, error) {
	if pack == nil || c.residualMinor == nil || c.Currency != pack.Currency || c.fractionalDigits != pack.FractionalDigits {
		return RefundClaim{}, nil, domain.ErrUnavailable
	}
	notice := make([]AgencyOffset, 0, len(a.Offsets))
	remaining := *c.residualMinor
	for _, item := range a.Offsets {
		if len(plan) == 0 {
			return RefundClaim{}, nil, domain.ErrMalformedPayload
		}
		line := plan[0]
		plan = plan[1:]
		amount, err := pack.Money(item.Amount)
		if err != nil || amount.MinorUnits() != line.minor || item.AgencyClaimReference != line.key || item.AgencyCode != line.agency {
			return RefundClaim{}, nil, domain.ErrMalformedPayload
		}
		if !line.applied {
			remaining -= line.minor
		}
		notice = append(notice, AgencyOffset{
			AgencyCode: line.agency, AgencyClaimReference: line.claim, Amount: amount.String(), Basis: line.basis,
		})
	}
	payable, err := pack.Money(a.NetResidual)
	if err != nil || remaining != payable.MinorUnits() {
		return RefundClaim{}, nil, domain.ErrMalformedPayload
	}
	c.NetResidual, c.residualMinor = payable.String(), &remaining
	c.Revision++
	if len(plan) == 0 {
		c.State = refundPayableState(remaining)
	}
	return c, notice, nil
}
