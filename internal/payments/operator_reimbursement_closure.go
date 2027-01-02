package payments

import (
	"context"
	"errors"
	"strings"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/paymentcontract"
)

// Operator reimbursement closure path, audit action and limits.
const (
	// OperatorReimbursementClosurePath closes one operator reimbursement
	// whose payout the bank rejected or returned.
	OperatorReimbursementClosurePath = OperatorReimbursementPath + "/closure"

	operatorReimbursementClosedAction   = "operator_reimbursement_closed"
	operatorReimbursementReasonPointer  = "/reason"
	operatorReimbursementReasonMax      = 500
	operatorReimbursementClosureAccess  = "A treasury officer with release_payout closes an operator reimbursement whose payout the bank rejected or returned."
	operatorReimbursementReasonRequired = "Give the reason the reimbursement is closed."
	operatorReimbursementReasonTooLong  = "The reason is too long."
	operatorReimbursementClosureState   = "Only a pending reimbursement whose payout the bank rejected or returned can be closed."
	operatorReimbursementClosureReverse = "Accounting has not answered the reversal of the credit for a claim of this reimbursement."
)

// CloseOperatorReimbursementRequest records why an officer closes a
// reimbursement the bank rejected or returned.
type CloseOperatorReimbursementRequest struct {
	Reason string `json:"reason"`
}

func normalizeOperatorReimbursementClosure(req CloseOperatorReimbursementRequest,
) (CloseOperatorReimbursementRequest, error) {
	req.Reason = strings.TrimSpace(req.Reason)
	switch {
	case req.Reason == "":
		return req, newFieldValidationError(api.FieldError{
			Pointer: operatorReimbursementReasonPointer, Reason: paymentReasonRequired,
			Detail: operatorReimbursementReasonRequired,
		})
	case utf8.RuneCountInString(req.Reason) > operatorReimbursementReasonMax:
		return req, newFieldValidationError(api.FieldError{
			Pointer: operatorReimbursementReasonPointer, Reason: "too_long",
			Detail: operatorReimbursementReasonTooLong,
		})
	}
	return req, nil
}

func operatorReimbursementClosureConflict(detail string) error {
	return domain.NewConflict(domain.ReasonInvalidState, payoutBatchStatePointer, detail)
}

// Close ends a pending reimbursement whose payout instruction the bank
// rejected or returned. The claims are released so the operator can request
// them again, and the bank outcome and any reversed credit stay untouched.
// Closing a reimbursement that is already cancelled repeats the answer.
func (s *OperatorReimbursementService) Close(ctx context.Context, actor auth.Principal,
	requestID, reference string, req CloseOperatorReimbursementRequest,
) (OperatorReimbursement, error) {
	if err := s.available(); err != nil {
		return OperatorReimbursement{}, err
	}
	if err := s.batches.authorize(actor); err != nil {
		return OperatorReimbursement{}, err
	}
	input, err := normalizeOperatorReimbursementClosure(req)
	if err != nil {
		return OperatorReimbursement{}, err
	}
	reference = strings.TrimSpace(reference)
	if reference == "" {
		return OperatorReimbursement{}, domain.ErrNotFound
	}
	var out OperatorReimbursement
	err = s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if err := s.closeTx(ctx, tx, actor, requestID, reference, input.Reason); err != nil {
			return err
		}
		view, err := readOperatorReimbursement(ctx, tx, reference)
		out = view
		return err
	})
	if err != nil {
		return OperatorReimbursement{}, err
	}
	return out, nil
}

// Lock the batch before the reimbursement, as bank status imports and batch
// cancellation do, so the three routes cannot deadlock.
func (s *OperatorReimbursementService) closeTx(ctx context.Context, tx pgx.Tx,
	actor auth.Principal, requestID, reference, reason string,
) error {
	current, err := loadOperatorReimbursement(ctx, tx, reference, false)
	if err != nil {
		return err
	}
	if current.State == OperatorReimbursementStateCancelled {
		return nil
	}
	batchReference, err := liveReimbursementBatch(ctx, tx, reference)
	if err != nil {
		return err
	}
	if _, err := loadPayoutBatch(ctx, tx, batchReference, true); err != nil {
		return err
	}
	row, err := loadOperatorReimbursement(ctx, tx, reference, true)
	if err != nil {
		return err
	}
	if row.State == OperatorReimbursementStateCancelled {
		return nil
	}
	if row.State != OperatorReimbursementStatePending {
		return operatorReimbursementClosureConflict(operatorReimbursementClosureState)
	}
	instruction, err := lockReimbursementInstruction(ctx, tx, batchReference, reference)
	if err != nil {
		return err
	}
	if !payoutInstructionTerminal(instruction.State) ||
		row.TotalMinor != instruction.AmountMinor || row.PayoutAccountReference != instruction.PayoutAccountReference {
		return operatorReimbursementClosureConflict(operatorReimbursementClosureState)
	}
	lines, err := lockReimbursementLines(ctx, tx, row)
	if err != nil {
		return err
	}
	if err := requireReimbursementReversalsAnswered(ctx, tx, lines); err != nil {
		return err
	}
	in := payoutInstructionTransition{
		tx: tx, actor: actor, requestID: requestID, reason: reason,
		at: s.clock.Now().UTC(), writer: s.writer, pack: s.pack,
	}
	return in.closeReimbursement(ctx, row, len(lines), operatorReimbursementClosedAction)
}

func liveReimbursementBatch(ctx context.Context, tx pgx.Tx, reference string) (string, error) {
	var batch string
	err := tx.QueryRow(ctx, `SELECT batch_reference FROM `+payoutInstructionTable+`
		WHERE operator_reimbursement_reference=$1 AND state <> $2`,
		reference, PayoutInstructionStateWithdrawn).Scan(&batch)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", operatorReimbursementClosureConflict(operatorReimbursementClosureState)
	}
	return batch, err
}

func lockReimbursementInstruction(ctx context.Context, tx pgx.Tx, batch, reference string,
) (storedPayoutInstruction, error) {
	items, err := readPayoutInstructions(ctx, tx, batch, true)
	if err != nil {
		return storedPayoutInstruction{}, err
	}
	for _, item := range items {
		if item.OperatorReimbursementReference == reference {
			return item, nil
		}
	}
	return storedPayoutInstruction{}, operatorReimbursementClosureConflict(operatorReimbursementClosureState)
}

// A credit posted for an earlier attempt must be reversed in Accounting
// before the claim is paid again, exactly as for a direct payout retry.
func requireReimbursementReversalsAnswered(ctx context.Context, tx pgx.Tx,
	lines []lockedReimbursementLine,
) error {
	var refs []string
	for _, line := range lines {
		if line.claim.PayoutAttempt > 1 {
			refs = append(refs, paymentcontract.TouristPaymentReference(
				line.claim.Reference, line.claim.PayoutAttempt-1))
		}
	}
	if len(refs) == 0 {
		return nil
	}
	var open bool
	err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM payments.instruction p
		WHERE p.source=$1 AND p.message=$2 AND p.reference=ANY($4)
		  AND NOT EXISTS (SELECT 1 FROM payments.instruction r
		      WHERE r.source=$1 AND r.message=$3 AND r.reference=p.reference AND r.state='answered'))`,
		Source, touristRefundPaidMessage, paymentcontract.TouristReversalAction, refs).Scan(&open)
	if err != nil {
		return err
	}
	if open {
		return operatorReimbursementClosureConflict(operatorReimbursementClosureReverse)
	}
	return nil
}

// Release every reserved line of the reimbursement and mark it cancelled,
// preserving the lines for the record.
func (in payoutInstructionTransition) closeReimbursement(ctx context.Context,
	row storedOperatorReimbursement, lines int, action string,
) error {
	tag, err := in.tx.Exec(ctx, `UPDATE payments.operator_reimbursement_claim SET released=true
		WHERE reimbursement=$1 AND NOT released`, row.Reference)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != int64(lines) {
		return touristPayoutConflict()
	}
	return in.resetReimbursement(ctx, row, OperatorReimbursementStateCancelled, action)
}
