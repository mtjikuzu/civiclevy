package payments

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

func (s *PayoutAccountService) applyProviderCheck(ctx context.Context, tx pgx.Tx,
	row storedPayoutAccount, cmd payoutVerification,
) (PayoutAccount, error) {
	next, err := cmd.letter.providerTransition(row.State)
	if err != nil {
		return PayoutAccount{}, err
	}
	if row.ThirdParty && row.ThirdPartyApprovalState != ThirdPartyApprovalApproved {
		return PayoutAccount{}, domain.NewConflict(domain.ReasonThirdPartyNotAllowed,
			thirdPartyApprovalPointer, "The third-party account needs two officer approvals before verification.")
	}
	if next != "" {
		return s.confirmProviderPayoutCheck(ctx, tx, row, cmd, next)
	}
	return s.startProviderPayoutCheck(ctx, tx, row, cmd)
}

func (s *PayoutAccountService) startProviderPayoutCheck(ctx context.Context, tx pgx.Tx,
	row storedPayoutAccount, cmd payoutVerification,
) (PayoutAccount, error) {
	count, err := countPayoutAccountChecks(ctx, tx, row.Reference)
	if err != nil {
		return PayoutAccount{}, err
	}
	if count >= s.pack.Payments.PayoutAccounts.VerificationAttemptLimit() {
		return PayoutAccount{}, domain.NewConflict(domain.ReasonVerificationAttemptsExhausted, "/attempts",
			"The account has used every verification attempt allowed by the pack.")
	}
	match, verifyErr := s.verifyPayee(ctx, tx, row)
	decision, err := DecidePayeeCheck(match, verifyErr)
	if err != nil {
		return PayoutAccount{}, err
	}
	accountState, checkState, err := providerCheckStates(row.State, decision.Action)
	if err != nil {
		return PayoutAccount{}, err
	}
	checker := ""
	var confirmed *time.Time
	if checkState != payoutCheckStatePending {
		checker = string(cmd.actor.ID)
		at := cmd.at
		confirmed = &at
	}
	err = insertProviderPayoutCheck(ctx, tx, providerCheckRow{
		Account: row.Reference, Attempt: count + 1, Match: match, State: checkState,
		Maker: payoutProviderIdentity, Checker: checker,
		RecordedAt: cmd.at, ConfirmedAt: confirmed,
	})
	if err != nil {
		return PayoutAccount{}, err
	}
	action := payoutCheckConfirmed
	changed := []string{payoutAccountStateField, "method", "outcome"}
	if accountState == PayoutAccountStateVerifying {
		action = payoutCheckRecorded
	}
	move := payoutTransition{state: accountState, providerCheck: true}
	if accountState == PayoutAccountStateVerified {
		move, err = s.startReplacement(ctx, tx, row, cmd.at)
		if err != nil {
			return PayoutAccount{}, err
		}
		move.providerCheck = true
		if move.state == PayoutAccountStateCoolingOff {
			changed = append(changed, coolingField, "replaces")
		}
	}
	return s.changePayoutState(ctx, tx, row, cmd.payoutMutation, move, action, changed)
}

func (s *PayoutAccountService) verifyPayee(ctx context.Context, tx pgx.Tx,
	row storedPayoutAccount,
) (PayeeMatch, error) {
	if s.payeeVerifier == nil {
		return "", ErrPayeeVerifierUnavailable
	}
	identifier, err := store.ProfileKey(tx).Open(row.AccountIdentifierCipher)
	if err != nil {
		return "", err
	}
	return s.payeeVerifier.VerifyPayee(ctx, PayeeCheck{
		HolderName: row.HolderName, TaxpayerNumber: row.Taxpayer,
		AccountIdentifier: string(identifier),
	})
}

func (s *PayoutAccountService) confirmProviderPayoutCheck(ctx context.Context, tx pgx.Tx,
	row storedPayoutAccount, cmd payoutVerification, next string,
) (PayoutAccount, error) {
	check, err := lockPendingPayoutCheck(ctx, tx, row.Reference)
	if err != nil {
		return PayoutAccount{}, err
	}
	if check.method != payoutVerificationMethodProvider || check.outcome != string(PayeeMatchClose) {
		return PayoutAccount{}, payoutAccountStateConflict()
	}
	if err := decidePayoutCheck(ctx, tx, check, cmd); err != nil {
		return PayoutAccount{}, err
	}
	changed := []string{payoutAccountStateField, "decision"}
	move := payoutTransition{state: next, providerCheck: true}
	if next == PayoutAccountStateVerified {
		move, err = s.startReplacement(ctx, tx, row, cmd.at)
		if err != nil {
			return PayoutAccount{}, err
		}
		move.providerCheck = true
		if move.state == PayoutAccountStateCoolingOff {
			changed = append(changed, coolingField, "replaces")
		}
	}
	return s.changePayoutState(ctx, tx, row, cmd.payoutMutation, move, payoutCheckConfirmed, changed)
}
