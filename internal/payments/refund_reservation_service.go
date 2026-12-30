package payments

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

func startRefundReservation(ctx context.Context, tx pgx.Tx, c RefundClaim) error {
	if c.State == refundVerifying {
		return openRefundVerification(ctx, tx, c, c.CreatedAt, "")
	}
	request := c.reservation()
	_, err := AppendInstruction(ctx, tx, c.CreatedAt, InstructionRequest{
		Message: request.Message, Reference: request.Reference, Payload: request.Payload,
	})
	if err != nil {
		return err
	}
	return recordReservation(ctx, tx, c, request.Reference)
}

func parkWaitingRefund(ctx context.Context, tx pgx.Tx, request *InstructionRequest) error {
	if request.Message != holdReleased || request.Parked != nil {
		return nil
	}
	c, err := waitingRefund(ctx, tx, request.Reference)
	if err != nil || c.Reference == "" {
		return err
	}
	parked := c.reservation()
	request.Parked = &parked
	return nil
}

// RefundAnswerHandlers binds claim transitions to the transaction that
// records each Accounting reply and appends any parked instruction.
func RefundAnswerHandlers(ledger LedgerFacts, c clock.Clock, pack *countrypack.Pack,
	registry RegistryFacts,
) map[string]InstructionAnswerHandler {
	s := refundClaims{ledger: ledger, clock: c, pack: pack, registry: registry, writer: audit.NewWriter(c)}
	return map[string]InstructionAnswerHandler{
		reservationRequested:   s.answerReservation,
		holdReleased:           s.answerRelease,
		refundCancelledMessage: s.answerCancellation,
	}
}

func (s refundClaims) answerReservation(ctx context.Context, tx pgx.Tx, a InstructionAnswer) error {
	before, err := loadRefundClaim(ctx, tx, a.Reference)
	if errors.Is(err, domain.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if refundClosed(before.State) {
		return nil
	}
	var credit ReservableCredit
	var lock JournalLock
	switch a.Reason {
	case holdActive:
		credit, err = s.credit(ctx, &before)
	case string(domain.ReasonJournalLockActive):
		lock, err = s.ledger.JournalLock(ctx, before.TaxpayerReference)
		if err == nil && lock.Taxpayer != before.TaxpayerReference {
			return domain.ErrUnavailable
		}
	}
	if err != nil {
		return err
	}
	after, err := before.transitionReservation(a, credit, lock)
	if err != nil {
		return err
	}
	if after.State == refundVerifying {
		if err := openRefundVerification(ctx, tx, after, s.clock.Now(), a.EventID); err != nil {
			return err
		}
	}
	if err := s.saveAnswer(ctx, tx, a, before, after); err != nil {
		return err
	}
	if after.State == refundReserved {
		at := s.clock.Now().UTC().Truncate(time.Microsecond)
		return s.assessReserved(ctx, tx, after, a.EventID, at)
	}
	return nil
}

func (s refundClaims) answerRelease(ctx context.Context, tx pgx.Tx, a InstructionAnswer) error {
	if a.Outcome != InstructionStateAnswered {
		return nil
	}
	before, err := waitingRefund(ctx, tx, a.Reference)
	if err != nil || before.Reference == "" {
		return err
	}
	after, err := before.transitionReservation(a, ReservableCredit{}, JournalLock{})
	if err != nil {
		return err
	}
	if err := releaseVerification(ctx, tx, a.Reference, s.clock.Now()); err != nil {
		return err
	}
	if err := recordReservation(ctx, tx, after, before.reservation().Reference); err != nil {
		return err
	}
	return s.saveAnswer(ctx, tx, a, before, after)
}

func (s refundClaims) saveAnswer(ctx context.Context, tx pgx.Tx, a InstructionAnswer, before, after RefundClaim) error {
	if err := updateRefundClaim(ctx, tx, after); err != nil {
		return err
	}
	fields := []string{instructionStateField}
	if before.CreditReference != after.CreditReference {
		fields = append(fields, "credit_reference")
	}
	if after.RefusalReason != "" {
		fields = append(fields, "refusal_reason")
	}
	if after.JournalLockRequest != "" {
		fields = append(fields, "journal_lock_request")
	}
	return WriteHistory(ctx, tx, s.writer, HistoryChange{
		Record: audit.HistoryRecord{
			Target: after.Reference, TargetKind: refundClaimKind, TargetRevision: after.Revision,
			TaxpayerReference: after.TaxpayerReference, Action: refundClaimKind + "_" + after.State,
			PreviousRevision: before.Revision, PreviousState: before.State, NextState: after.State,
			Actor: accountingActor, Channel: audit.ChannelService, CorrelationReference: a.EventID,
			ChangedFields: fields, Reason: a.Reason,
		}, Before: before, After: after,
	})
}
