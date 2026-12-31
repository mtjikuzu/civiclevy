package payments

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/paymentcontract"
)

type refundSettlementNoticeInput struct {
	claim         RefundClaim
	setOffs       []paymentcontract.LiabilityAmount
	agencyOffsets []AgencyOffset
	interestMinor int64
}

func refundNoticeMoney(currency string, digits int, minor int64) (string, error) {
	money, err := domain.NewMoney(currency, digits, minor)
	if err != nil {
		return "", domain.ErrUnavailable
	}
	return money.String(), nil
}

func refundNoticeAmountMinor(raw string, digits int) (int64, error) {
	value := strings.TrimSpace(raw)
	if value == "" {
		return 0, domain.ErrUnavailable
	}
	_, minor, err := domain.ParseMoneyInput(value, digits)
	if err != nil {
		return 0, domain.ErrUnavailable
	}
	return minor, nil
}

func refundNoticeSetOffs(in refundSettlementNoticeInput, remaining int64) ([]paymentcontract.LiabilityAmount, int64, error) {
	lines := make([]paymentcontract.LiabilityAmount, 0, len(in.setOffs))
	for _, line := range in.setOffs {
		reference := strings.TrimSpace(line.LiabilityReference)
		minor, err := refundNoticeAmountMinor(line.Amount, in.claim.fractionalDigits)
		if reference == "" || err != nil || minor <= 0 || minor > remaining {
			return nil, 0, domain.ErrUnavailable
		}
		amount, err := refundNoticeMoney(in.claim.Currency, in.claim.fractionalDigits, minor)
		if err != nil {
			return nil, 0, err
		}
		remaining -= minor
		lines = append(lines, paymentcontract.LiabilityAmount{
			LiabilityReference: reference, Amount: amount,
		})
	}
	return lines, remaining, nil
}

func refundNoticeAgencyOffsets(in refundSettlementNoticeInput, remaining int64) ([]AgencyOffset, int64, error) {
	var lines []AgencyOffset
	for _, line := range in.agencyOffsets {
		minor, err := refundNoticeAmountMinor(line.Amount, in.claim.fractionalDigits)
		if strings.TrimSpace(line.AgencyCode) == "" || strings.TrimSpace(line.AgencyClaimReference) == "" ||
			strings.TrimSpace(line.Basis) == "" || err != nil || minor <= 0 || minor > remaining {
			return nil, 0, domain.ErrUnavailable
		}
		amount, err := refundNoticeMoney(in.claim.Currency, in.claim.fractionalDigits, minor)
		if err != nil {
			return nil, 0, err
		}
		remaining -= minor
		lines = append(lines, AgencyOffset{
			AgencyCode: line.AgencyCode, AgencyClaimReference: line.AgencyClaimReference,
			Amount: amount, Basis: line.Basis,
		})
	}
	return lines, remaining, nil
}

func refundSettlementClaimReady(claim RefundClaim, interestMinor int64) bool {
	return strings.TrimSpace(claim.Reference) != "" &&
		strings.TrimSpace(claim.TaxpayerReference) != "" &&
		strings.TrimSpace(claim.Currency) != "" && claim.fractionalDigits >= 0 &&
		claim.residualMinor != nil && *claim.residualMinor >= 0 && interestMinor >= 0
}

type refundSettlementAmounts struct {
	approved, interest, paid string
}

func formatRefundSettlementAmounts(claim RefundClaim, approvedMinor, remaining,
	interestMinor int64,
) (refundSettlementAmounts, error) {
	approved, err := refundNoticeMoney(claim.Currency, claim.fractionalDigits, approvedMinor)
	if err != nil {
		return refundSettlementAmounts{}, err
	}
	interest, err := refundNoticeMoney(claim.Currency, claim.fractionalDigits, interestMinor)
	if err != nil {
		return refundSettlementAmounts{}, err
	}
	paid, err := refundNoticeMoney(claim.Currency, claim.fractionalDigits, remaining+interestMinor)
	if err != nil {
		return refundSettlementAmounts{}, err
	}
	return refundSettlementAmounts{approved: approved, interest: interest, paid: paid}, nil
}

// buildRefundSettledNotified reconciles the approved amount with every
// deduction and the interest line so the signed lines equal the amount paid.
func buildRefundSettledNotified(in refundSettlementNoticeInput) (RefundSettledNotified, error) {
	claim := in.claim
	if !refundSettlementClaimReady(claim, in.interestMinor) {
		return RefundSettledNotified{}, domain.ErrUnavailable
	}
	approvedMinor, err := refundNoticeAmountMinor(claim.Amount, claim.fractionalDigits)
	if err != nil || approvedMinor <= 0 {
		return RefundSettledNotified{}, domain.ErrUnavailable
	}
	setOffs, remaining, err := refundNoticeSetOffs(in, approvedMinor)
	if err != nil {
		return RefundSettledNotified{}, err
	}
	agencyOffsets, remaining, err := refundNoticeAgencyOffsets(in, remaining)
	if err != nil {
		return RefundSettledNotified{}, err
	}
	if remaining != *claim.residualMinor || in.interestMinor > math.MaxInt64-remaining {
		return RefundSettledNotified{}, domain.ErrUnavailable
	}
	amounts, err := formatRefundSettlementAmounts(claim, approvedMinor, remaining, in.interestMinor)
	if err != nil {
		return RefundSettledNotified{}, err
	}
	return RefundSettledNotified{
		PayloadSchema:  domain.VersionOne(SchemaRefundSettledNotified),
		ClaimReference: claim.Reference, TaxpayerReference: claim.TaxpayerReference,
		RefundReference: claim.Reference, ApprovedAmount: amounts.approved,
		SetOffs: setOffs, AgencyOffsets: agencyOffsets,
		Interest: amounts.interest, AmountPaid: amounts.paid,
	}, nil
}

func appliedRefundAgencyOffsets(ctx context.Context, tx pgx.Tx, claim RefundClaim) ([]AgencyOffset, error) {
	allocations, err := loadAgencyOffsets(ctx, tx, claim.Reference)
	if err != nil {
		return nil, err
	}
	lines := make([]AgencyOffset, 0, len(allocations))
	for _, line := range allocations {
		if !line.applied {
			continue
		}
		amount, err := refundNoticeMoney(claim.Currency, claim.fractionalDigits, line.minor)
		if err != nil {
			return nil, err
		}
		lines = append(lines, AgencyOffset{
			AgencyCode: line.agency, AgencyClaimReference: line.claim,
			Amount: amount, Basis: line.basis,
		})
	}
	return lines, nil
}

func refundSettlementNotice(ctx context.Context, tx pgx.Tx, claim RefundClaim) (RefundSettledNotified, error) {
	setOffs, err := loadRefundSetOffs(ctx, tx, claim)
	if err != nil {
		return RefundSettledNotified{}, err
	}
	agencyOffsets, err := appliedRefundAgencyOffsets(ctx, tx, claim)
	if err != nil {
		return RefundSettledNotified{}, err
	}
	interest, _, err := latestRefundInterestCredit(ctx, tx, claim.Reference)
	if err != nil {
		return RefundSettledNotified{}, err
	}
	return buildRefundSettledNotified(refundSettlementNoticeInput{
		claim: claim, setOffs: setOffs, agencyOffsets: agencyOffsets, interestMinor: interest,
	})
}

func publishRefundSettledNotified(ctx context.Context, tx pgx.Tx, claim RefundClaim,
	notice RefundSettledNotified, at time.Time,
) error {
	data, err := json.Marshal(notice)
	if err != nil {
		return fmt.Errorf("encode refund settled notice: %w", err)
	}
	return appendPaymentEvent(ctx, tx, Event{
		ID:   RefundSettledNotifiedAction + ":" + claim.Reference,
		Type: RefundSettledNotifiedType, Subject: claim.Reference,
		Time: at.UTC().Truncate(time.Microsecond), Data: data,
	}, claim.Revision)
}
