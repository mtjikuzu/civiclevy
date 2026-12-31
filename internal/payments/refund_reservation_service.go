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
	"github.com/mtjikuzu/civiclevy/internal/paymentcontract"
)

func (s refundClaims) startRefundReservation(ctx context.Context, tx pgx.Tx, c *RefundClaim, jobRun string) error {
	if c.State == refundCarriedForward {
		return nil
	}
	if c.State == refundVerifying {
		change := verificationChange{job: jobRun}
		if jobRun != "" || c.Intake == RefundIntakeDeregistration {
			change.actor = Source
		}
		return s.waitForVerification(ctx, tx, c, c.CreatedAt, change)
	}
	request := c.reservation()
	instruction, err := AppendInstruction(ctx, tx, c.CreatedAt, InstructionRequest{
		Message: request.Message, Reference: request.Reference, Payload: request.Payload,
	})
	if err != nil {
		return err
	}
	return recordReservation(ctx, tx, *c, instruction.ID)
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
	registry RegistryFacts, filing FilingFacts,
) map[string]InstructionAnswerHandler {
	return RefundAnswerHandlersWithEnrichment(ledger, c, pack, registry, filing, nil)
}

// RefundAnswerHandlersWithEnrichment binds claim transitions to the
// transaction that records each Accounting reply, sending enrichment checks
// through the supplied provider port.
func RefundAnswerHandlersWithEnrichment(ledger LedgerFacts, c clock.Clock,
	pack *countrypack.Pack, registry RegistryFacts, filing FilingFacts,
	enrichment Enrichment, confirmer ...RefundSettlementConfirmer,
) map[string]InstructionAnswerHandler {
	var settlementConfirmer RefundSettlementConfirmer
	if len(confirmer) > 0 {
		settlementConfirmer = confirmer[0]
	}
	s := refundClaims{ledger: ledger, clock: c, pack: pack, registry: registry,
		filing: filing, writer: audit.NewWriter(c), enrichment: enrichment,
		confirmer: settlementConfirmer}
	return map[string]InstructionAnswerHandler{
		instructionRefundApproved:                s.answerApproval,
		paymentcontract.RefundAgencyOffsetAction: s.answerAgencyOffset,
		paymentcontract.RefundInterestAction:     s.answerInterest,
		reservationReduced:                       s.answerReduction,
		reservationRequested:                     s.answerReservation,
		holdReleased:                             s.answerRelease,
		refundCancelledMessage:                   s.answerCancellation,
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
		change := verificationChange{actor: accountingActor, event: a.EventID}
		if err := s.waitForVerification(ctx, tx, &after, s.clock.Now(), change); err != nil {
			return err
		}
	}
	if err := s.saveAnswer(ctx, tx, a, before, after); err != nil {
		return err
	}
	return s.finishReservation(ctx, tx, a, after)
}

func (s refundClaims) finishReservation(ctx context.Context, tx pgx.Tx,
	answer InstructionAnswer, claim RefundClaim,
) error {
	if claim.State != refundReserved {
		return nil
	}
	at := s.clock.Now().UTC().Truncate(time.Microsecond)
	err := s.assessReserved(ctx, tx, claim, answer.EventID, at)
	if err != nil && !isRiskFactsUnavailable(err) {
		return err
	}
	return nil
}

func (s refundClaims) answerRelease(ctx context.Context, tx pgx.Tx, a InstructionAnswer) error {
	if a.Outcome != InstructionStateAnswered {
		return nil
	}
	v, err := findActiveVerification(ctx, tx, refundVerification{CreditReference: a.Reference})
	if err != nil || v.Reference == "" {
		return err
	}
	if a.LedgerReference != a.Reference {
		return domain.ErrMalformedPayload
	}
	now := s.clock.Now().UTC()
	next := v
	next.ReleasedAt, next.State = &now, verificationReleased
	next.Revision++
	if v.ClaimReference != "" {
		if err := next.closePause(ctx, tx, now, a.EventID); err != nil {
			return err
		}
		if err := s.resumeClaim(ctx, tx, a, v.ClaimReference); err != nil {
			return err
		}
	}
	change := verificationChange{actor: accountingActor, event: a.EventID, fields: []string{"released_at", "resumed_at", instructionStateField}}
	return s.saveVerification(ctx, tx, v, &next, change)
}

func (s refundClaims) resumeClaim(ctx context.Context, tx pgx.Tx, a InstructionAnswer, ref string) error {
	before, err := waitingRefund(ctx, tx, a.Reference)
	if err != nil {
		return err
	}
	if before.Reference != ref {
		return domain.ErrConflict
	}
	after, err := before.transitionReservation(a, ReservableCredit{}, JournalLock{})
	if err != nil {
		return err
	}
	// A claim may have joined after the release was sent. The instruction
	// key also makes this a no-op when the consumer already unparked it.
	request := before.reservation()
	instruction, err := AppendInstruction(ctx, tx, s.clock.Now(), InstructionRequest{
		Message: request.Message, Reference: request.Reference, Payload: request.Payload,
	})
	if err != nil {
		return err
	}
	if err := recordReservation(ctx, tx, after, instruction.ID); err != nil {
		return err
	}
	return s.saveAnswer(ctx, tx, a, before, after)
}

func (s refundClaims) saveAnswer(ctx context.Context, tx pgx.Tx, a InstructionAnswer, before, after RefundClaim) error {
	return s.saveClaimTransition(ctx, tx, before, after, audit.HistoryRecord{
		Actor: accountingActor, Channel: audit.ChannelService, CorrelationReference: a.EventID, Reason: a.Reason,
	})
}

func (s refundClaims) saveClaimTransition(ctx context.Context, tx pgx.Tx, before, after RefundClaim, record audit.HistoryRecord) error {
	if err := updateRefundClaim(ctx, tx, after); err != nil {
		return err
	}
	fields := []string{instructionStateField}
	if before.Amount != after.Amount {
		fields = append(fields, "amount")
	}
	if before.CreditReference != after.CreditReference {
		fields = append(fields, "credit_reference", "pause_reason", "verification_reference")
	}
	if before.State == RefundClaimStateOffsetting {
		fields = append(fields, "agency_offsets", "net_residual")
	} else if after.VoucherNumber != "" {
		fields = append(fields, "set_offs", "net_residual", "voucher_number")
	}
	if after.ApprovedBySystem != before.ApprovedBySystem {
		fields = append(fields, refundApprovedBySystem)
	}
	if after.RefusalReason != "" {
		fields = append(fields, "refusal_reason")
	}
	if after.JournalLockRequest != "" {
		fields = append(fields, "journal_lock_request")
	}
	record.Target, record.TargetKind, record.TargetRevision = after.Reference, refundClaimKind, after.Revision
	record.TaxpayerReference, record.Action = after.TaxpayerReference, refundClaimKind+"_"+after.State
	record.PreviousRevision, record.PreviousState, record.NextState = before.Revision, before.State, after.State
	record.ChangedFields = fields
	if err := WriteHistory(ctx, tx, s.writer, HistoryChange{Record: record, Before: before, After: after}); err != nil {
		return err
	}
	return confirmClosureRefund(ctx, s.confirmer, after)
}
