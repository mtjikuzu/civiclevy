package payments

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

type payoutVerification struct {
	actor     auth.Principal
	requestID string
	letter    PayoutAccountVerificationRequest
	at        time.Time
}

// Verify records a bank letter or decides the pending check for the same letter.
func (s *PayoutAccountService) Verify(ctx context.Context, actor auth.Principal,
	requestID, reference string, req PayoutAccountVerificationRequest,
) (PayoutAccount, error) {
	if err := s.available(); err != nil {
		return PayoutAccount{}, err
	}
	cmd := payoutVerification{actor: actor, requestID: requestID, letter: req.normalized()}
	var result PayoutAccount
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if !s.canManagePayments(actor) {
			return domain.NewForbidden(domain.ReasonRoleMissing, "/roles", paymentRoleRequiredDetail)
		}
		// Serialize the attempt count and decision with all other checks for this account.
		account, err := lockPayoutAccount(ctx, tx, strings.TrimSpace(reference))
		if err != nil {
			return err
		}
		cmd.at = s.clock.Now().UTC()
		result, err = s.applyVerification(ctx, tx, account, cmd)
		return err
	})
	if err != nil {
		return PayoutAccount{}, s.refuseVerification(ctx, cmd, err)
	}
	return result, nil
}

func (s *PayoutAccountService) applyVerification(ctx context.Context, tx pgx.Tx,
	row storedPayoutAccount, cmd payoutVerification,
) (PayoutAccount, error) {
	next, err := cmd.letter.transition(row.State)
	if err != nil {
		return PayoutAccount{}, err
	}
	if row.ThirdParty && row.ThirdPartyApprovalState != ThirdPartyApprovalApproved {
		return PayoutAccount{}, domain.NewConflict(domain.ReasonThirdPartyNotAllowed,
			thirdPartyApprovalPointer, "The third-party account needs two officer approvals before verification.")
	}
	action := payoutCheckConfirmed
	changed := []string{payoutAccountStateField, "decision"}
	if next == PayoutAccountStateVerifying {
		action = payoutCheckRecorded
		changed = []string{payoutAccountStateField, "method", "evidence_sha256"}
		err = s.recordPayoutCheck(ctx, tx, row.Reference, cmd)
	} else {
		err = confirmPayoutAccountCheck(ctx, tx, row.Reference, cmd)
	}
	if err != nil {
		return PayoutAccount{}, err
	}
	after, err := updatePayoutAccountState(ctx, tx, row, next, cmd.at)
	if err != nil {
		return PayoutAccount{}, err
	}
	err = WriteHistory(ctx, tx, s.writer, HistoryChange{
		Record: audit.HistoryRecord{
			Target: row.Reference, TargetKind: payoutAccountTargetKind,
			TargetRevision: after.Revision, PreviousRevision: row.Revision,
			Action: action, Actor: cmd.actor.ID, Office: string(cmd.actor.Office),
			Outcome: audit.OutcomeSuccess, PreviousState: row.State, NextState: next,
			ChangedFields: changed, Purpose: payoutAccountPurpose, BasisReference: s.pack.Edition,
			Channel: audit.ChannelStaff, CorrelationReference: cmd.requestID,
			TaxpayerReference: row.Taxpayer,
		},
		Before: row, After: after,
	})
	return payoutAccountView(after), err
}

func (s *PayoutAccountService) recordPayoutCheck(ctx context.Context, tx pgx.Tx,
	account string, cmd payoutVerification,
) error {
	count, err := countPayoutAccountChecks(ctx, tx, account)
	if err != nil {
		return err
	}
	if count >= s.pack.Payments.PayoutAccounts.VerificationAttemptLimit() {
		return domain.NewConflict(domain.ReasonVerificationAttemptsExhausted, "/attempts",
			"The account has used every verification attempt allowed by the pack.")
	}
	return insertPayoutAccountCheck(ctx, tx, account, count+1, cmd)
}

func confirmPayoutAccountCheck(ctx context.Context, tx pgx.Tx, account string, cmd payoutVerification) error {
	check, err := lockPendingPayoutCheck(ctx, tx, account)
	if err != nil {
		return err
	}
	if check.maker == cmd.actor.ID {
		return domain.NewForbidden(domain.ReasonMakerIsApprover, "/verification",
			"A different payments officer must confirm the recorded letter.")
	}
	if check.digest != cmd.letter.EvidenceSHA256 {
		return domain.NewConflict(domain.ReasonEvidenceConflict, payoutVerificationEvidencePointer,
			"The digest must match the recorded bank letter.")
	}
	return decidePayoutCheck(ctx, tx, check, cmd)
}

func (s *PayoutAccountService) refuseVerification(ctx context.Context, cmd payoutVerification, cause error) error {
	var reason string
	if validation, ok := errors.AsType[*payoutValidationError](cause); ok {
		reason = validation.Issues[0].Reason
	} else if refusal, ok := errors.AsType[*domain.Error](cause); ok {
		reason = string(refusal.Reason())
	} else {
		return cause
	}
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		return s.writer.RecordActionFailed(ctx, tx, audit.Event{
			Actor: cmd.actor.ID, Office: string(cmd.actor.Office), Channel: channelForPaymentActor(cmd.actor),
			Correlation: cmd.requestID, Purpose: PermissionManagePayments, Reason: reason,
			Target: payoutAccountTargetKind, TargetKind: payoutAccountTargetKind,
		})
	})
	if err != nil {
		return err
	}
	return cause
}
