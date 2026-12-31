package payments

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/domain"
)

func (s refundClaims) answerApproval(ctx context.Context, tx pgx.Tx, a InstructionAnswer) error {
	before, err := lockRefundClaim(ctx, tx, a.Reference)
	if errors.Is(err, domain.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	after, amounts, err := before.transitionSetOff(s.pack, a)
	if err != nil {
		return err
	}
	if err := s.startAgencyOffsets(ctx, tx, &after); err != nil {
		return err
	}
	if err := s.saveAnswer(ctx, tx, a, before, after); err != nil {
		return err
	}
	if a.Outcome == InstructionStateRefused {
		return recordApprovalRefusal(ctx, tx, after, a)
	}
	if err := recordRefundSetOffs(ctx, tx, after, amounts); err != nil {
		return err
	}
	at := s.clock.Now().UTC()
	if err := reducePlansForSetOff(ctx, tx, at, claimSetOffRefs(after)); err != nil {
		return err
	}
	if after.State == RefundClaimStateOffsetting {
		return nil
	}
	return s.notifyRefundSetOff(ctx, tx, after, nil, at)
}

func (s refundClaims) notifyRefundSetOff(ctx context.Context, tx pgx.Tx,
	claim RefundClaim, offsets []AgencyOffset, at time.Time,
) error {
	interest, err := s.refundNoticeInterest(ctx, tx, claim)
	if err != nil {
		return err
	}
	data, err := json.Marshal(RefundSetOffNotified{
		PayloadSchema:  domain.VersionOne(SchemaRefundSetOffNotified),
		ClaimReference: claim.Reference, TaxpayerReference: claim.TaxpayerReference,
		RefundReference: claim.Reference, SetOffs: claim.SetOffs,
		NetResidual: claim.NetResidual, Interest: interest,
		VoucherNumber: claim.VoucherNumber, AgencyOffsets: offsets,
	})
	if err != nil {
		return err
	}
	return appendPaymentEvent(ctx, tx, Event{
		ID:   RefundSetOffNotifiedAction + ":" + claim.Reference,
		Type: RefundSetOffNotifiedType, Subject: claim.Reference, Time: at, Data: data,
	}, claim.Revision)
}

func (s refundClaims) refundNoticeInterest(ctx context.Context, tx pgx.Tx,
	claim RefundClaim,
) (string, error) {
	if s.pack == nil {
		return "", domain.ErrUnavailable
	}
	minor, found, err := latestRefundInterestCredit(ctx, tx, claim.Reference)
	if err != nil {
		return "", err
	}
	if !found && s.ledger != nil {
		ledger, ledgerErr := s.ledger.RefundLedger(ctx, claim.Reference)
		if ledgerErr != nil && !errors.Is(ledgerErr, domain.ErrNotFound) {
			return "", ledgerErr
		}
		if ledger.Payable != nil && ledger.Payable.Interest != "" {
			minor, err = s.pack.MoneyMinor(ledger.Payable.Interest)
			if err != nil {
				return "", domain.ErrUnavailable
			}
		}
	}
	money, err := domain.NewMoney(s.pack.Currency, s.pack.FractionalDigits, minor)
	if err != nil {
		return "", domain.ErrUnavailable
	}
	return money.String(), nil
}

func claimSetOffRefs(claim RefundClaim) []string {
	refs := make([]string, len(claim.SetOffs))
	for index, line := range claim.SetOffs {
		refs[index] = line.LiabilityReference
	}
	return refs
}
