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

type payoutMutation struct {
	actor     auth.Principal
	requestID string
	at        time.Time
	jobRun    string
}

type payoutVerification struct {
	payoutMutation
	letter PayoutAccountVerificationRequest
}

// Verify records a bank letter or decides the pending check for the same letter.
func (s *PayoutAccountService) Verify(ctx context.Context, actor auth.Principal,
	requestID, reference string, req PayoutAccountVerificationRequest,
) (PayoutAccount, error) {
	if err := s.available(); err != nil {
		return PayoutAccount{}, err
	}
	cmd := payoutVerification{payoutMutation: payoutMutation{actor: actor, requestID: requestID}, letter: req.normalized()}
	var result PayoutAccount
	refusal, err := s.verifyTx(ctx, cmd, reference, &result)
	if err != nil {
		return PayoutAccount{}, s.refusePayoutMutation(ctx, cmd.payoutMutation, err)
	}
	if refusal != nil {
		return PayoutAccount{}, s.refusePayoutMutation(ctx, cmd.payoutMutation, refusal)
	}
	return result, nil
}

func (s *PayoutAccountService) verifyTx(ctx context.Context, cmd payoutVerification,
	reference string, result *PayoutAccount,
) (error, error) {
	var refusal error
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		account, err := s.lockedVerificationAccount(ctx, tx, cmd, reference)
		if err != nil {
			return err
		}
		cmd.at = s.clock.Now().UTC()
		view, cause := s.applyVerification(ctx, tx, account, cmd)
		return captureVerificationOutcome(view, cause, result, &refusal)
	})
	return refusal, err
}

func (s *PayoutAccountService) lockedVerificationAccount(ctx context.Context, tx pgx.Tx,
	cmd payoutVerification, reference string,
) (storedPayoutAccount, error) {
	// Serialize the attempt count and decision with all other checks for this account.
	account, err := lockPayoutAccount(ctx, tx, strings.TrimSpace(reference))
	if err != nil {
		return storedPayoutAccount{}, err
	}
	if err := s.authorizeVerification(ctx, cmd, account); err != nil {
		return storedPayoutAccount{}, err
	}
	return account, nil
}

func (s *PayoutAccountService) authorizeVerification(ctx context.Context,
	cmd payoutVerification, account storedPayoutAccount,
) error {
	if cmd.letter.Method == payoutVerificationMethodMicroDeposit {
		return s.authorizeMicroDeposit(ctx, cmd.actor, account.Taxpayer)
	}
	if !s.canManagePayments(cmd.actor) {
		return domain.NewForbidden(domain.ReasonRoleMissing, "/roles", paymentRoleRequiredDetail)
	}
	return nil
}

func captureVerificationOutcome(view PayoutAccount, cause error, result *PayoutAccount,
	refusal *error,
) error {
	if cause == nil {
		*result = view
		return nil
	}
	var committed *payoutCommittedRefusal
	if errors.As(cause, &committed) {
		*refusal = committed.cause
		return nil
	}
	return cause
}

func (s *PayoutAccountService) applyVerification(ctx context.Context, tx pgx.Tx,
	row storedPayoutAccount, cmd payoutVerification,
) (PayoutAccount, error) {
	if cmd.letter.Method == payoutVerificationMethodMicroDeposit {
		return s.applyMicroDeposit(ctx, tx, row, cmd)
	}
	if cmd.letter.Method == payoutVerificationMethodProvider {
		return s.applyProviderCheck(ctx, tx, row, cmd)
	}
	next, err := cmd.letter.transition(row.State)
	if err != nil {
		return PayoutAccount{}, err
	}
	if err := requireThirdPartyApproved(row); err != nil {
		return PayoutAccount{}, err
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
	move := payoutTransition{state: next}
	if next == PayoutAccountStateVerified {
		move, err = s.startReplacement(ctx, tx, row, cmd.at)
		if err != nil {
			return PayoutAccount{}, err
		}
		if move.state == PayoutAccountStateCoolingOff {
			changed = append(changed, coolingField, "replaces")
		}
	}
	return s.changePayoutState(ctx, tx, row, cmd.payoutMutation, move, action, changed)
}

func (s *PayoutAccountService) recordPayoutCheck(ctx context.Context, tx pgx.Tx,
	account string, cmd payoutVerification,
) error {
	used, err := usedPayoutVerificationAttempts(ctx, tx, account)
	if err != nil {
		return err
	}
	if used >= s.pack.Payments.PayoutAccounts.VerificationAttemptLimit() {
		return payoutVerificationAttemptsExhausted()
	}
	attempt, err := nextPayoutCheckAttempt(ctx, tx, account)
	if err != nil {
		return err
	}
	return insertPayoutAccountCheck(ctx, tx, account, attempt, cmd)
}

func confirmPayoutAccountCheck(ctx context.Context, tx pgx.Tx, account string, cmd payoutVerification) error {
	check, err := lockPendingPayoutCheck(ctx, tx, account)
	if err != nil {
		return err
	}
	if check.method != payoutVerificationMethodBankLetter {
		return payoutAccountStateConflict()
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

func (s *PayoutAccountService) refusePayoutMutation(ctx context.Context, cmd payoutMutation, cause error) error {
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
