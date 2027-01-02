package payments

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

// Release signs a prepared batch with a second treasury officer, stores the
// signature and key id, marks its instructions sent and commits one pending
// channel handoff in the same transaction. A failed channel attempt leaves
// the handoff pending for RetryHandoffs.
func (s *PayoutBatchService) Release(ctx context.Context, actor auth.Principal,
	requestID, reference string,
) (PayoutBatch, error) {
	if err := s.releaseAvailable(); err != nil {
		return PayoutBatch{}, err
	}
	if err := s.authorize(actor); err != nil {
		return PayoutBatch{}, err
	}
	reference = strings.TrimSpace(reference)
	if reference == "" {
		return PayoutBatch{}, domain.ErrNotFound
	}
	var out PayoutBatch
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		view, err := s.releaseTx(ctx, tx, actor, requestID, reference)
		if err != nil {
			return err
		}
		out = view
		return nil
	})
	if err != nil {
		if conflict, ok := errors.AsType[domain.ConflictError](err); ok &&
			conflict.Conflict().Reason == domain.ReasonBatchAlreadyReleased {
			s.handOffAfterCommit(ctx, reference)
		}
		return PayoutBatch{}, err
	}
	s.handOffAfterCommit(ctx, reference)
	return out, nil
}

func (s *PayoutBatchService) handOffAfterCommit(ctx context.Context, reference string) {
	s.store.AfterCommit(ctx, func(ctx context.Context) {
		_ = s.handOff(ctx, reference)
	})
}

func (s *PayoutBatchService) releaseTx(ctx context.Context, tx pgx.Tx,
	actor auth.Principal, requestID, reference string,
) (PayoutBatch, error) {
	row, instructions, err := s.loadReleasableBatch(ctx, tx, actor, reference)
	if err != nil {
		return PayoutBatch{}, err
	}
	if err := s.guardReleaseClaims(ctx, tx, releaseGuardInput{
		row: row, instructions: instructions, actor: actor,
	}); err != nil {
		return PayoutBatch{}, err
	}
	signed, err := s.signReleaseFile(ctx, row)
	if err != nil {
		return PayoutBatch{}, err
	}
	before, err := payoutBatchView(row, instructions)
	if err != nil {
		return PayoutBatch{}, err
	}
	now := s.clock.Now().UTC().Truncate(time.Microsecond)
	updated := releasedPayoutBatchRow(row, actor, signed, now)
	if err := updatePayoutBatchReleased(ctx, tx, updated, row.Revision); err != nil {
		return PayoutBatch{}, err
	}
	if err := sentPayoutInstructions(ctx, tx, row.Reference, len(instructions)); err != nil {
		return PayoutBatch{}, err
	}
	after, err := payoutBatchView(updated,
		payoutInstructionsInState(instructions, PayoutInstructionStateSent))
	if err != nil {
		return PayoutBatch{}, err
	}
	handoff := storedPayoutHandoff{
		BatchReference: row.Reference, MessageID: row.Reference,
		State: payoutHandoffStatePending, CreatedAt: now,
	}
	if err := insertPayoutHandoff(ctx, tx, handoff); err != nil {
		return PayoutBatch{}, err
	}
	if err := s.writeReleasedHistory(ctx, tx, actor, requestID, before, after); err != nil {
		return PayoutBatch{}, err
	}
	return after, nil
}

func (s *PayoutBatchService) loadReleasableBatch(ctx context.Context, tx pgx.Tx,
	actor auth.Principal, reference string,
) (storedPayoutBatch, []storedPayoutInstruction, error) {
	row, err := loadPayoutBatch(ctx, tx, reference, true)
	if err != nil {
		return storedPayoutBatch{}, nil, err
	}
	if err := payoutBatchReleaseStateError(row); err != nil {
		return storedPayoutBatch{}, nil, err
	}
	if err := payoutBatchReleaseForbidden(actor, row.PreparedBy); err != nil {
		return storedPayoutBatch{}, nil, err
	}
	instructions, err := listPayoutInstructions(ctx, tx, reference)
	if err != nil {
		return storedPayoutBatch{}, nil, err
	}
	return row, instructions, nil
}

type releaseGuardInput struct {
	row          storedPayoutBatch
	instructions []storedPayoutInstruction
	actor        auth.Principal
}

func (s *PayoutBatchService) guardReleaseClaims(ctx context.Context, tx pgx.Tx,
	in releaseGuardInput,
) error {
	refs := payoutInstructionClaims(in.instructions)
	decided, err := actorDecidedRefundClaim(ctx, tx, in.actor.ID, refs)
	if err != nil {
		return err
	}
	if decided {
		return payoutBatchApproverReleased()
	}
	if err := guardPayoutBatchClaims(ctx, tx, refs); err != nil {
		return err
	}
	return guardTouristSend(ctx, tx, s.pack, in.instructions)
}

func (s *PayoutBatchService) signReleaseFile(ctx context.Context,
	row storedPayoutBatch,
) (SignedPayoutFile, error) {
	if !payoutBatchDigestMatches(row) {
		return SignedPayoutFile{}, payoutBatchDigestMismatch()
	}
	signed, err := s.signer.SignPayoutFile(ctx, append([]byte(nil), row.FileBytes...))
	if err != nil {
		return SignedPayoutFile{}, fmt.Errorf("%w: %w", domain.ErrUnavailable, err)
	}
	if !signedPayoutValid(signed) {
		return SignedPayoutFile{}, domain.ErrUnavailable
	}
	return signed, nil
}

func payoutInstructionClaims(instructions []storedPayoutInstruction) []string {
	refs := make([]string, 0, len(instructions))
	for _, instruction := range instructions {
		if instruction.ClaimReference != "" {
			refs = append(refs, instruction.ClaimReference)
		}
	}
	return refs
}

func releasedPayoutBatchRow(row storedPayoutBatch, actor auth.Principal,
	signed SignedPayoutFile, at time.Time,
) storedPayoutBatch {
	releasedAt := at
	row.State = PayoutBatchStateReleased
	row.ReleasedBy = string(actor.ID)
	row.ReleasedAt = &releasedAt
	row.Signature = hex.EncodeToString(signed.Signature)
	row.SigningKeyID = strings.TrimSpace(signed.KeyID)
	row.Revision++
	return row
}

func sentPayoutInstructions(ctx context.Context, tx pgx.Tx, reference string, want int) error {
	affected, err := markPayoutInstructionsSent(ctx, tx, reference)
	if err != nil {
		return err
	}
	if int(affected) != want {
		return domain.ErrConflict
	}
	return nil
}

func payoutInstructionsInState(instructions []storedPayoutInstruction,
	state string,
) []storedPayoutInstruction {
	out := make([]storedPayoutInstruction, len(instructions))
	for i, instruction := range instructions {
		out[i] = instruction
		out[i].State = state
	}
	return out
}

type payoutTransitionHistory struct {
	before      PayoutBatch
	after       PayoutBatch
	batch       payoutHistoryInput
	instruction payoutHistoryInput
}

func (s *PayoutBatchService) writeTransitionHistory(ctx context.Context, tx pgx.Tx,
	in payoutTransitionHistory,
) error {
	if err := WriteHistory(ctx, tx, s.writer,
		payoutBatchRecord(in.batch, s.pack, &in.before, in.after)); err != nil {
		return err
	}
	for i, instruction := range in.after.Instructions {
		previous := in.before.Instructions[i]
		change := payoutInstructionRecord(in.instruction, s.pack,
			in.after.Reference, &previous, instruction)
		if err := WriteHistory(ctx, tx, s.writer, change); err != nil {
			return err
		}
	}
	return nil
}

func (s *PayoutBatchService) writeReleasedHistory(ctx context.Context, tx pgx.Tx,
	actor auth.Principal, requestID string, before, after PayoutBatch,
) error {
	released := payoutHistoryInput{
		action: payoutBatchReleasedAction, actor: actor, requestID: requestID,
		previousState: PayoutBatchStatePrepared,
		fields: []string{payoutBatchStateField, payoutBatchReleasedByField,
			payoutBatchReleasedAtField, payoutBatchSignatureField,
			payoutBatchSigningKeyIDField, payoutBatchRevisionField},
	}
	sent := payoutHistoryInput{
		action: payoutInstructionSentAction, actor: actor, requestID: requestID,
		previousState: PayoutInstructionStateQueued,
		fields:        []string{payoutBatchStateField},
	}
	return s.writeTransitionHistory(ctx, tx, payoutTransitionHistory{
		before: before, after: after, batch: released, instruction: sent,
	})
}

// Cancel cancels a prepared batch and withdraws its instructions so its
// claims can be queued again.
func (s *PayoutBatchService) Cancel(ctx context.Context, actor auth.Principal,
	requestID, reference string,
) (PayoutBatch, error) {
	if err := s.available(); err != nil {
		return PayoutBatch{}, err
	}
	if err := s.authorize(actor); err != nil {
		return PayoutBatch{}, err
	}
	reference = strings.TrimSpace(reference)
	if reference == "" {
		return PayoutBatch{}, domain.ErrNotFound
	}
	var out PayoutBatch
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		view, err := s.cancelTx(ctx, tx, actor, requestID, reference)
		if err != nil {
			return err
		}
		out = view
		return nil
	})
	if err != nil {
		return PayoutBatch{}, err
	}
	return out, nil
}

func (s *PayoutBatchService) cancelTx(ctx context.Context, tx pgx.Tx,
	actor auth.Principal, requestID, reference string,
) (PayoutBatch, error) {
	row, err := loadPayoutBatch(ctx, tx, reference, true)
	if err != nil {
		return PayoutBatch{}, err
	}
	if err := payoutBatchCancelStateError(row.State); err != nil {
		return PayoutBatch{}, err
	}
	instructions, err := listPayoutInstructions(ctx, tx, reference)
	if err != nil {
		return PayoutBatch{}, err
	}
	before, err := payoutBatchView(row, instructions)
	if err != nil {
		return PayoutBatch{}, err
	}
	now := s.clock.Now().UTC().Truncate(time.Microsecond)
	updated := cancelledPayoutBatchRow(row, actor, now)
	if err := updatePayoutBatchCancelled(ctx, tx, updated, row.Revision); err != nil {
		return PayoutBatch{}, err
	}
	if err := s.cancelReimbursements(ctx, tx, actor, requestID, instructions); err != nil {
		return PayoutBatch{}, err
	}
	affected, err := withdrawPayoutInstructions(ctx, tx, row.Reference)
	if err != nil {
		return PayoutBatch{}, err
	}
	if int(affected) != len(instructions) {
		return PayoutBatch{}, domain.ErrConflict
	}
	after, err := payoutBatchView(updated,
		payoutInstructionsInState(instructions, PayoutInstructionStateWithdrawn))
	if err != nil {
		return PayoutBatch{}, err
	}
	if err := s.writeCancelledHistory(ctx, tx, actor, requestID, before, after); err != nil {
		return PayoutBatch{}, err
	}
	return after, nil
}

func cancelledPayoutBatchRow(row storedPayoutBatch, actor auth.Principal,
	at time.Time,
) storedPayoutBatch {
	cancelledAt := at
	row.State = PayoutBatchStateCancelled
	row.CancelledBy = string(actor.ID)
	row.CancelledAt = &cancelledAt
	row.Revision++
	return row
}

func (s *PayoutBatchService) writeCancelledHistory(ctx context.Context, tx pgx.Tx,
	actor auth.Principal, requestID string, before, after PayoutBatch,
) error {
	cancelled := payoutHistoryInput{
		action: payoutBatchCancelledAction, actor: actor, requestID: requestID,
		previousState: PayoutBatchStatePrepared,
		fields: []string{payoutBatchStateField, payoutBatchCancelledByField,
			payoutBatchCancelledAtField, payoutBatchRevisionField},
	}
	withdrawn := payoutHistoryInput{
		action: payoutInstructionGoneAction, actor: actor, requestID: requestID,
		previousState: PayoutInstructionStateQueued, fields: []string{payoutBatchStateField},
	}
	return s.writeTransitionHistory(ctx, tx, payoutTransitionHistory{
		before: before, after: after, batch: cancelled, instruction: withdrawn,
	})
}

// RetryHandoffs retries pending sends and completes interrupted operator
// reimbursements. A recorded bank outcome never causes a channel call.
func (s *PayoutBatchService) RetryHandoffs(ctx context.Context) error {
	if s == nil || s.store == nil || s.clock == nil {
		return domain.ErrUnavailable
	}
	rows, err := listPendingPayoutHandoffs(ctx, s.store)
	if err != nil {
		return err
	}
	var held []error
	for _, reference := range rows {
		if err := s.handOff(ctx, reference); err != nil {
			if !errors.Is(err, domain.ErrConflict) {
				return err
			}
			// A held batch must not prevent unrelated handoffs.
			held = append(held, fmt.Errorf("payout batch %s: %w", reference, err))
		}
	}
	return errors.Join(held...)
}

func (s *PayoutBatchService) handOff(ctx context.Context, reference string) error {
	if s == nil || s.store == nil || s.clock == nil {
		return domain.ErrUnavailable
	}
	// The pending list is a hint. Serialize the final check and channel call
	// with status imports and repeat signatures on the same batch row. Keep
	// the commit independent of request cancellation once the channel ran.
	var channelErr error
	err := s.store.WithTx(context.WithoutCancel(ctx), func(bookkeeping context.Context, tx pgx.Tx) error {
		row, handoff, err := lockReleasedPayout(ctx, tx, reference)
		if err != nil {
			return err
		}
		instructions, err := listPayoutInstructions(ctx, tx, reference)
		if err != nil {
			return err
		}
		now := s.clock.Now().UTC().Truncate(time.Microsecond)
		// Older releases can have a pending handoff and an already processed
		// instruction. A batch file cannot be retried one line at a time.
		if handoff.State == payoutHandoffStateConfirmed || row.State != PayoutBatchStateReleased ||
			slices.ContainsFunc(instructions, hasPayoutOutcome) {
			return s.reconcileHandoff(ctx, tx, row, handoff, instructions, now)
		}
		if err := s.guardHandoff(ctx, tx, row, instructions); err != nil {
			return err
		}
		payload := PayoutHandoff{
			MessageID: handoff.MessageID, BatchReference: row.Reference,
			File: append([]byte(nil), row.FileBytes...), FileSHA256: row.FileSHA256,
			KeyID: row.SigningKeyID, Signature: row.Signature,
		}
		channelErr = s.channel.HandOff(ctx, payload)
		if channelErr != nil {
			return recordPayoutHandoffFailure(bookkeeping, tx, reference, strings.TrimSpace(channelErr.Error()), now)
		}
		return s.confirmHandoff(bookkeeping, tx, reference, instructions, now)
	})
	return errors.Join(channelErr, err)
}

func (s *PayoutBatchService) guardHandoff(ctx context.Context, tx pgx.Tx, row storedPayoutBatch,
	instructions []storedPayoutInstruction,
) error {
	if s.channel == nil {
		return domain.ErrUnavailable
	}
	if err := payoutBatchFileValid(row); err != nil {
		return err
	}
	if err := guardRefundSettlements(ctx, tx, payoutInstructionClaims(instructions)); err != nil {
		return err
	}
	return guardTouristSend(ctx, tx, s.pack, instructions)
}

func hasPayoutOutcome(instruction storedPayoutInstruction) bool {
	return instruction.State == PayoutInstructionStateSettled || payoutInstructionTerminal(instruction.State)
}

func lockReleasedPayout(ctx context.Context, tx pgx.Tx, reference string) (storedPayoutBatch, storedPayoutHandoff, error) {
	row, err := loadPayoutBatch(ctx, tx, reference, true)
	if err != nil {
		return storedPayoutBatch{}, storedPayoutHandoff{}, err
	}
	handoff, err := releasedHandoff(ctx, tx, row)
	return row, handoff, err
}

func releasedHandoff(ctx context.Context, tx pgx.Tx, row storedPayoutBatch) (storedPayoutHandoff, error) {
	if payoutBatchStatusRank(row.State) < 0 {
		return storedPayoutHandoff{}, domain.ErrConflict
	}
	handoff, err := loadPayoutHandoff(ctx, tx, row.Reference)
	if err != nil {
		return storedPayoutHandoff{}, err
	}
	if handoff.MessageID != row.Reference {
		return storedPayoutHandoff{}, domain.ErrUnavailable
	}
	return handoff, nil
}

func (s *PayoutBatchService) confirmHandoff(ctx context.Context, tx pgx.Tx, reference string,
	instructions []storedPayoutInstruction, at time.Time,
) error {
	if err := confirmPayoutHandoff(ctx, tx, reference, at); err != nil {
		return err
	}
	return s.confirmOperatorPayouts(ctx, tx, instructions, true, at)
}

func (s *PayoutBatchService) reconcileHandoff(ctx context.Context, tx pgx.Tx,
	batch storedPayoutBatch, handoff storedPayoutHandoff, instructions []storedPayoutInstruction, at time.Time,
) error {
	if handoff.State == payoutHandoffStatePending {
		if err := reconcilePayoutHandoff(ctx, tx, batch.Reference, at); err != nil {
			return err
		}
	}
	return s.confirmOperatorPayouts(ctx, tx, instructions, batch.State == PayoutBatchStateAccepted, at)
}

func (s *PayoutBatchService) confirmOperatorPayouts(ctx context.Context, tx pgx.Tx,
	instructions []storedPayoutInstruction, accepted bool, at time.Time,
) error {
	for _, instruction := range instructions {
		if instruction.OperatorReimbursementReference == "" {
			continue
		}
		acceptedSend := accepted && instruction.State == PayoutInstructionStateSent
		if !acceptedSend && instruction.State != PayoutInstructionStateSettled {
			continue
		}
		if _, err := confirmOperatorReimbursement(ctx, tx, s.pack, s.writer,
			instruction.OperatorReimbursementReference, at); err != nil {
			return err
		}
	}
	return nil
}
