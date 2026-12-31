package payments

import (
	"context"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/paymentcontract"
)

func payoutInterestPendingError() error {
	return domain.NewConflict(domain.ReasonInterestPending,
		payoutBatchClaimsPointer, payoutInterestPendingDetail)
}

// resolvePayoutAmounts sends each late claim's final interest instruction for
// the preparation day. It reports pending while any answer is outstanding so
// the statement of instructions commits before the caller receives 409.
func (s *PayoutBatchService) resolvePayoutAmounts(ctx context.Context, tx pgx.Tx,
	claims []RefundClaim, now time.Time,
) (map[string]int64, bool, error) {
	day, err := s.pack.LocalDay(now)
	if err != nil {
		return nil, false, domain.ErrUnavailable
	}
	amounts := make(map[string]int64, len(claims))
	pending := false
	for i := range claims {
		claim := claims[i]
		amount, waiting, err := s.claimPayoutAmount(ctx, tx, claim, day, now)
		if err != nil {
			return nil, false, err
		}
		amounts[claim.Reference] = amount
		if waiting {
			pending = true
		}
	}
	return amounts, pending, nil
}

func (s *PayoutBatchService) claimPayoutAmount(ctx context.Context, tx pgx.Tx,
	claim RefundClaim, day string, now time.Time,
) (int64, bool, error) {
	policy, ok, err := RefundPolicyFor(s.pack, claim.TaxType)
	if err != nil {
		return 0, false, err
	}
	if !ok {
		return 0, false, domain.ErrUnavailable
	}
	pauses, err := loadRefundClockPauses(ctx, tx, claim.Reference)
	if err != nil {
		return 0, false, err
	}
	summary, err := refundClockSummary(s.pack, policy, claim.CreatedAt, now, pauses)
	if err != nil {
		return 0, false, err
	}
	intervals, days := refundInterestIntervals(summary.Late)
	if days == 0 {
		return *claim.residualMinor, false, nil
	}
	reference := claim.Reference + ":" + day
	record, err := AppendInstruction(ctx, tx, now, InstructionRequest{
		Message: paymentcontract.RefundInterestAction, Reference: reference,
		Payload: refundInterestDuePayload(claim.Reference, intervals),
	})
	if err != nil {
		return 0, false, err
	}
	if err := recordPayoutInterestNotice(ctx, tx, claim.Reference, day, days, record, now); err != nil {
		return 0, false, err
	}
	if record.State != InstructionStateAnswered {
		return 0, true, nil
	}
	outstanding, err := refundInterestAnswerOutstanding(ctx, tx, claim.Reference)
	if err != nil {
		return 0, false, err
	}
	if outstanding {
		return 0, true, nil
	}
	payable, found, err := refundInterestAnswerPayable(ctx, tx, claim.Reference, reference)
	if err != nil {
		return 0, false, err
	}
	if !found {
		return 0, true, nil
	}
	return payable, false, nil
}

func recordPayoutInterestNotice(ctx context.Context, tx pgx.Tx, claim, day string,
	days int, record Instruction, now time.Time,
) error {
	sent, err := refundInterestNoticeExists(ctx, tx, claim, day)
	if err != nil || sent {
		return err
	}
	return insertRefundInterestNotice(ctx, tx, refundInterestNotice{
		claim: claim, day: day, days: days, instructionID: record.ID, recordedAt: now,
	})
}

func (s *PayoutBatchService) sendRefundDisbursed(ctx context.Context, tx pgx.Tx,
	claims []RefundClaim, amounts map[string]int64, at time.Time,
) error {
	bank, err := payoutRefundBankAccount(s.pack)
	if err != nil {
		return err
	}
	for _, claim := range claims {
		amount, err := domain.NewMoney(s.pack.Currency, s.pack.FractionalDigits, amounts[claim.Reference])
		if err != nil {
			return domain.ErrUnavailable
		}
		payload := &paymentcontract.RefundDisbursed{
			RefundAmount: paymentcontract.RefundAmount{
				Refund: paymentcontract.Refund{RefundReference: claim.Reference},
				Amount: amount.String(),
			},
			BankAccount: bank,
		}
		*payload.Marker() = domain.VersionOne("RefundDisbursed")
		if _, err := AppendInstruction(ctx, tx, at, InstructionRequest{
			Message: payoutRefundDisbursedAction, Reference: claim.Reference, Payload: payload,
		}); err != nil {
			return err
		}
	}
	return nil
}

func payoutRefundBankAccount(pack *countrypack.Pack) (string, error) {
	if pack == nil {
		return "", domain.ErrUnavailable
	}
	for _, bank := range pack.Accounting.BankAccounts {
		if strings.TrimSpace(bank.Code) != "" && bank.Purpose == "refund" {
			return bank.Code, nil
		}
	}
	return "", domain.ErrUnavailable
}
