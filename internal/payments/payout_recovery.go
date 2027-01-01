package payments

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/paymentcontract"
)

func (in payoutInstructionTransition) recoverPayout(ctx context.Context) error {
	switch {
	case in.before.ClaimReference != "":
		return sendPayoutRefundDecision(ctx, in.tx, in.decision, in.before.ClaimReference, in.at)
	case in.before.TouristClaimReference != "":
		return in.returnDirect(ctx)
	case in.before.VerificationDepositReference != "":
		return in.returnDeposit(ctx)
	case in.before.OperatorReimbursementReference != "":
		return in.returnReimbursement(ctx)
	default:
		return domain.ErrUnavailable
	}
}

// Channel confirmation and a bank return can arrive before Accounting has
// answered the payment. In that case release the reversal only on success.
func (in payoutInstructionTransition) reverseCredit(ctx context.Context, ref string, minor int64) error {
	paid, message, schema := touristRefundPaidMessage, paymentcontract.TouristReversalAction, paymentcontract.TouristReversalSchema
	if in.before.VerificationDepositReference != "" {
		paid, message, schema = paymentcontract.VerificationDepositAction, paymentcontract.DepositReversalAction, paymentcontract.DepositReversalSchema
	}
	if err := lockInstructionKey(ctx, in.tx, Source, paid, ref); err != nil {
		return err
	}
	parent, found, err := lockInstruction(ctx, in.tx, Source, paid, ref)
	if err != nil {
		return err
	}
	if !found || parent.State == InstructionStateRefused {
		return domain.NewConflict(domain.ReasonInvalidState, payoutOutcomeStatePointer, "Reconcile the original payment with Accounting before reversing it.")
	}
	money, err := domain.NewMoney(in.batch.Currency, in.batch.FractionalDigits, minor)
	if err != nil {
		return err
	}
	payload := &paymentcontract.PayoutReversal{PaymentReference: ref, Amount: money.String()}
	*payload.Marker() = domain.VersionOne(schema)
	if parent.State == InstructionStateSent {
		return ParkInstruction(ctx, in.tx, in.at, InstructionKey{Message: paid, Reference: ref}, ParkedInstruction{Message: message, Reference: ref, Payload: payload})
	}
	_, err = AppendInstruction(ctx, in.tx, in.at, InstructionRequest{Message: message, Reference: ref, Payload: payload})
	return err
}

func (in payoutInstructionTransition) returnDirect(ctx context.Context) error {
	i := in.before
	row, err := lockTouristClaim(ctx, in.tx, i.TouristClaimReference)
	if err != nil {
		return err
	}
	payout, err := lockTouristPayout(ctx, in.tx, row.Reference)
	if err != nil {
		return err
	}
	if !matchesTouristAttempt(row, payout, i) || payout.AmountMinor != i.AmountMinor ||
		payout.PayoutAccountReference != i.PayoutAccountReference {
		return touristPayoutConflict()
	}
	otherPaid, err := in.checkDirectReturn(ctx, row, payout)
	if err != nil {
		return err
	}
	var reversal *string
	if i.State == PayoutInstructionStateSettled {
		ref := paymentcontract.TouristPaymentReference(row.Reference, row.PayoutAttempt)
		reversal = &ref
	}
	tag, err := in.tx.Exec(ctx, `UPDATE payments.tourist_payout SET returned_at=$3,reversal_reference=$4,revision=revision+1
		WHERE claim=$1 AND revision=$2 AND returned_at IS NULL`, row.Reference, payout.Revision, in.at, reversal)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return touristPayoutConflict()
	}
	if otherPaid {
		return nil
	}
	return in.returnClaim(ctx, row, i.AmountMinor)
}

// A legacy sent instruction may overlap a confirmed operator payment.
// Rejecting the unpaid direct route must leave the other credit intact.
func (in payoutInstructionTransition) checkDirectReturn(ctx context.Context, row storedTouristClaim, payout storedTouristPayout) (bool, error) {
	if in.before.State == PayoutInstructionStateSettled {
		if row.State != TouristClaimStatePaid || payout.State != touristPayoutStatePaid {
			return false, touristPayoutConflict()
		}
		return false, nil
	}
	if payout.State != touristPayoutStateQueued {
		return false, touristPayoutConflict()
	}
	if row.State == TouristClaimStatePayoutQueued {
		return false, nil
	}
	var confirmed bool
	err := in.tx.QueryRow(ctx, `SELECT EXISTS(SELECT FROM payments.operator_reimbursement_claim c
		JOIN payments.operator_reimbursement r ON c.reimbursement=r.reference
		WHERE c.claim=$1 AND r.state='confirmed')`, row.Reference).Scan(&confirmed)
	if err != nil {
		return false, err
	}
	if !confirmed || row.State != TouristClaimStatePaid {
		return false, touristPayoutConflict()
	}
	return true, nil
}

func (in payoutInstructionTransition) returnClaim(ctx context.Context, claim storedTouristClaim, minor int64) error {
	if claim.State == TouristClaimStatePaid {
		ref := paymentcontract.TouristPaymentReference(claim.Reference, claim.PayoutAttempt)
		if err := in.reverseCredit(ctx, ref, minor); err != nil {
			return err
		}
	}
	after, err := updateTouristClaim(ctx, in.tx, claim, TouristClaimStateExitValidated, "")
	if err != nil {
		return err
	}
	return in.recordRecovery(ctx, claim, after, audit.HistoryRecord{
		Target: claim.Reference, TargetKind: touristClaimKind, PreviousRevision: claim.Revision, TargetRevision: after.Revision,
		PreviousState: claim.State, NextState: after.State, Action: touristPayoutReturnedAction, Purpose: touristPayoutAuditPurpose,
		ChangedFields: []string{fieldState, "payout_attempt"},
	})
}

func (in payoutInstructionTransition) returnDeposit(ctx context.Context) error {
	ref := in.before.VerificationDepositReference
	if in.before.State == PayoutInstructionStateSettled {
		if err := in.reverseCredit(ctx, ref, in.before.AmountMinor); err != nil {
			return err
		}
	}
	row, err := lockPayoutAccount(ctx, in.tx, in.before.PayoutAccountReference)
	if err != nil {
		return err
	}
	check, found, err := lockPendingMicroDepositCheck(ctx, in.tx, row.Reference)
	if err != nil || !found || check.Reference != ref {
		// Never invalidate a later challenge or an independent verification.
		return err
	}
	cmd := payoutVerification{payoutMutation: payoutMutation{actor: in.actor, requestID: in.requestID, at: in.at, jobRun: in.jobRun}}
	if err := decideMicroDepositCheck(ctx, in.tx, check, cmd, payoutCheckStateRejected); err != nil {
		return err
	}
	svc := PayoutAccountService{pack: in.pack, writer: in.writer}
	_, err = svc.changePayoutState(ctx, in.tx, row, cmd.payoutMutation, payoutTransition{state: PayoutAccountStateRejected},
		"verification_deposit_returned", []string{payoutAccountStateField, payoutDecisionField})
	return err
}

func (in payoutInstructionTransition) returnReimbursement(ctx context.Context) error {
	row, err := loadOperatorReimbursement(ctx, in.tx, in.before.OperatorReimbursementReference, true)
	if err != nil {
		return err
	}
	if row.State == OperatorReimbursementStatePending && in.before.State == PayoutInstructionStateSent {
		return nil
	}
	if row.State != OperatorReimbursementStateConfirmed || row.TotalMinor != in.before.AmountMinor ||
		row.PayoutAccountReference != in.before.PayoutAccountReference {
		return touristPayoutConflict()
	}
	lines, err := lockReimbursementLines(ctx, in.tx, row)
	if err != nil {
		return err
	}
	for _, line := range lines {
		if err := in.returnClaim(ctx, line.claim, line.amountMinor); err != nil {
			return err
		}
	}
	return in.resetReimbursement(ctx, row, OperatorReimbursementStatePending, "operator_reimbursement_returned")
}

func (s *PayoutBatchService) cancelReimbursements(ctx context.Context, tx pgx.Tx, actor auth.Principal, requestID string, instructions []storedPayoutInstruction) error {
	for _, i := range instructions {
		if i.OperatorReimbursementReference == "" {
			continue
		}
		in := payoutInstructionTransition{tx: tx, actor: actor, requestID: requestID, writer: s.writer, pack: s.pack}
		if err := in.cancelReimbursement(ctx, i); err != nil {
			return err
		}
	}
	return nil
}

func (in payoutInstructionTransition) cancelReimbursement(ctx context.Context, i storedPayoutInstruction) error {
	row, err := loadOperatorReimbursement(ctx, in.tx, i.OperatorReimbursementReference, true)
	if err != nil {
		return err
	}
	if row.State != OperatorReimbursementStatePending || i.State != PayoutInstructionStateQueued ||
		row.TotalMinor != i.AmountMinor || row.PayoutAccountReference != i.PayoutAccountReference {
		return touristPayoutConflict()
	}
	lines, err := lockReimbursementMembers(ctx, in.tx, row)
	if err != nil {
		return err
	}
	tag, err := in.tx.Exec(ctx, `UPDATE payments.operator_reimbursement_claim SET released=true
		WHERE reimbursement=$1 AND NOT released`, row.Reference)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != int64(len(lines)) {
		return touristPayoutConflict()
	}
	return in.resetReimbursement(ctx, row, OperatorReimbursementStateCancelled, "operator_reimbursement_cancelled")
}

func (in payoutInstructionTransition) resetReimbursement(ctx context.Context, before storedOperatorReimbursement, next, action string) error {
	after, err := scanOperatorReimbursement(in.tx.QueryRow(ctx, `UPDATE payments.operator_reimbursement
		SET state=$3,confirmed_at=NULL,revision=revision+1 WHERE reference=$1 AND revision=$2 AND state=$4
		RETURNING `+operatorReimbursementColumns, before.Reference, before.Revision, next, before.State))
	if err != nil {
		return err
	}
	return in.recordRecovery(ctx, before, after, audit.HistoryRecord{
		Target: before.Reference, TargetKind: operatorReimbursementTargetKind, PreviousRevision: before.Revision, TargetRevision: after.Revision,
		PreviousState: before.State, NextState: after.State, Action: action, Purpose: operatorReimbursementPurpose,
		ChangedFields: []string{fieldState, operatorReimbursementConfirmField},
	})
}

func (in payoutInstructionTransition) recordRecovery(ctx context.Context, before, after any, record audit.HistoryRecord) error {
	record.Actor, record.Office = in.actor.ID, string(in.actor.Office)
	record.Channel, record.Outcome = channelForPaymentActor(in.actor), audit.OutcomeSuccess
	record.Reason, record.BasisReference, record.CorrelationReference = in.reason, in.pack.Edition, in.requestID
	return WriteHistory(ctx, in.tx, in.writer, HistoryChange{Record: record, Before: before, After: after, JobRun: in.jobRun})
}
