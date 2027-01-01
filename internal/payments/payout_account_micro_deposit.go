package payments

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"fmt"
	"io"
	"math/big"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/protected"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

const (
	payoutMicroDepositCodeLength       = 6
	payoutMicroDepositCodeLetters      = "ABCDEFGHIJKLMNOPQRSTUVWXYZ"
	payoutMicroDepositCodePointer      = "/code"
	payoutMicroDepositMethodField      = "method"
	payoutMicroDepositRemittancePrefix = "Verification deposit "
	payoutDecisionField                = "decision"
)

// payoutCommittedRefusal carries a refusal whose state changes must commit
// before the problem is returned to the caller.
type payoutCommittedRefusal struct {
	cause error
}

func (e *payoutCommittedRefusal) Error() string { return e.cause.Error() }
func (e *payoutCommittedRefusal) Unwrap() error { return e.cause }

func normalizePayoutCode(raw string) string {
	return strings.ToUpper(strings.TrimSpace(raw))
}

func payoutMicroDepositExpired(day, expiresOn string) bool {
	return strings.TrimSpace(expiresOn) == "" || day > expiresOn
}

func payoutMicroDepositRemittance(code string) string {
	return payoutMicroDepositRemittancePrefix + normalizePayoutCode(code)
}

func payoutCodeHash(key protected.Key, reference, code string) string {
	return key.BlindIndex(payoutCodeHashKind, reference+"\x00"+normalizePayoutCode(code))
}

func payoutCodeMatches(expected, stored string) bool {
	return subtle.ConstantTimeCompare([]byte(expected), []byte(strings.TrimSpace(stored))) == 1
}

func newVerificationDepositReference() string {
	return payoutVerificationDepositPrefix + strings.ToUpper(rand.Text())
}

func drawPayoutMicroDeposit(maxMinor int64, r io.Reader) (int64, string, error) {
	if maxMinor <= 0 {
		return 0, "", domain.ErrUnavailable
	}
	if r == nil {
		r = rand.Reader
	}
	amount, err := randomPayoutValue(maxMinor, r)
	if err != nil {
		return 0, "", err
	}
	var code strings.Builder
	code.Grow(payoutMicroDepositCodeLength)
	for range payoutMicroDepositCodeLength {
		index, err := randomPayoutValue(int64(len(payoutMicroDepositCodeLetters)), r)
		if err != nil {
			return 0, "", err
		}
		code.WriteByte(payoutMicroDepositCodeLetters[index])
	}
	return amount + 1, code.String(), nil
}

func randomPayoutValue(limit int64, r io.Reader) (int64, error) {
	value, err := rand.Int(r, big.NewInt(limit))
	if err != nil {
		return 0, fmt.Errorf("draw verification deposit value: %w", err)
	}
	return value.Int64(), nil
}

func payoutVerificationAttemptsExhausted() error {
	return domain.NewConflict(domain.ReasonVerificationAttemptsExhausted, "/attempts",
		"The account has used every verification attempt allowed by the pack.")
}

func payoutCodeInvalid() error {
	return newPayoutValidationError(api.FieldError{
		Pointer: payoutMicroDepositCodePointer, Reason: string(domain.ReasonCodeInvalid),
		Detail: "The code does not match the active verification deposit.",
	})
}

func payoutVerificationExpired() error {
	return domain.NewConflict(domain.ReasonVerificationExpired, payoutMicroDepositCodePointer,
		"The verification deposit code has expired. Start a new challenge.")
}

func requireThirdPartyApproved(row storedPayoutAccount) error {
	if !row.ThirdParty || row.ThirdPartyApprovalState == ThirdPartyApprovalApproved {
		return nil
	}
	return domain.NewConflict(domain.ReasonThirdPartyNotAllowed,
		thirdPartyApprovalPointer, "The third-party account needs two officer approvals before verification.")
}

func (s *PayoutAccountService) authorizeMicroDeposit(ctx context.Context,
	actor auth.Principal, taxpayer string,
) error {
	if s.canManagePayments(actor) {
		return nil
	}
	if actor.ID == "" {
		return domain.ErrForbidden
	}
	scope, err := s.registry.AccountScope(ctx, taxpayer, actor.ID)
	if err != nil {
		return err
	}
	if scope.Owner == "" || scope.Owner != actor.ID {
		return ownerOnlyError()
	}
	return nil
}

func (s *PayoutAccountService) applyMicroDeposit(ctx context.Context, tx pgx.Tx,
	row storedPayoutAccount, cmd payoutVerification,
) (PayoutAccount, error) {
	if cmd.letter.Code == "" {
		return s.startMicroDeposit(ctx, tx, row, cmd)
	}
	return s.checkMicroDepositCode(ctx, tx, row, cmd)
}

func (s *PayoutAccountService) startMicroDeposit(ctx context.Context, tx pgx.Tx,
	row storedPayoutAccount, cmd payoutVerification,
) (PayoutAccount, error) {
	if err := requireThirdPartyApproved(row); err != nil {
		return PayoutAccount{}, err
	}
	prepared, err := s.prepareMicroDepositStart(ctx, tx, row, cmd)
	if err != nil {
		return PayoutAccount{}, err
	}
	if err := s.ensureMicroDepositAttemptAvailable(ctx, tx, prepared.Reference); err != nil {
		return PayoutAccount{}, err
	}
	return s.issueMicroDepositChallenge(ctx, tx, prepared, cmd)
}

func (s *PayoutAccountService) ensureMicroDepositAttemptAvailable(ctx context.Context,
	tx pgx.Tx, account string,
) error {
	used, err := usedPayoutVerificationAttempts(ctx, tx, account)
	if err != nil {
		return err
	}
	if used >= s.pack.Payments.PayoutAccounts.VerificationAttemptLimit() {
		return payoutVerificationAttemptsExhausted()
	}
	return nil
}

func (s *PayoutAccountService) prepareMicroDepositStart(ctx context.Context, tx pgx.Tx,
	row storedPayoutAccount, cmd payoutVerification,
) (storedPayoutAccount, error) {
	switch row.State {
	case PayoutAccountStateUnverified, PayoutAccountStateRejected:
		return row, nil
	case PayoutAccountStateVerifying:
		return s.expireOldMicroDepositForRestart(ctx, tx, row, cmd)
	default:
		return storedPayoutAccount{}, payoutAccountStateConflict()
	}
}

func (s *PayoutAccountService) expireOldMicroDepositForRestart(ctx context.Context,
	tx pgx.Tx, row storedPayoutAccount, cmd payoutVerification,
) (storedPayoutAccount, error) {
	check, found, err := lockPendingMicroDepositCheck(ctx, tx, row.Reference)
	if err != nil {
		return storedPayoutAccount{}, err
	}
	if !found {
		return storedPayoutAccount{}, payoutAccountStateConflict()
	}
	day := countrypack.StatutoryDay(s.pack, cmd.at)
	if !payoutMicroDepositExpired(day, check.ExpiresOn) {
		return storedPayoutAccount{}, payoutAccountStateConflict()
	}
	if err := decideMicroDepositCheck(ctx, tx, check, cmd, payoutCheckStateRejected); err != nil {
		return storedPayoutAccount{}, err
	}
	next := payoutTransition{state: PayoutAccountStateRejected}
	if _, err := s.changePayoutState(ctx, tx, row, cmd.payoutMutation, next,
		payoutCheckConfirmed, []string{payoutAccountStateField, payoutDecisionField}); err != nil {
		return storedPayoutAccount{}, err
	}
	row.State = PayoutAccountStateRejected
	row.Revision++
	return row, nil
}

func (s *PayoutAccountService) issueMicroDepositChallenge(ctx context.Context, tx pgx.Tx,
	row storedPayoutAccount, cmd payoutVerification,
) (PayoutAccount, error) {
	maxMinor, err := s.pack.VerificationDepositMaxMinor()
	if err != nil {
		return PayoutAccount{}, domain.ErrUnavailable
	}
	amount, code, err := drawPayoutMicroDeposit(maxMinor, nil)
	if err != nil {
		return PayoutAccount{}, domain.ErrUnavailable
	}
	reference := newVerificationDepositReference()
	attempt, err := nextPayoutCheckAttempt(ctx, tx, row.Reference)
	if err != nil {
		return PayoutAccount{}, err
	}
	expiresOn := countrypack.StatutoryDayPlus(s.pack, cmd.at,
		s.pack.Payments.VerificationDeposit.VerificationDepositExpiryDays())
	check := microDepositCheckRow{
		Reference: reference, Account: row.Reference, Attempt: attempt,
		CodeHash:    payoutCodeHash(store.ProfileKey(tx), reference, code),
		AmountMinor: amount, ExpiresOn: expiresOn, RecordedAt: cmd.at,
	}
	if err := insertMicroDepositCheck(ctx, tx, check); err != nil {
		return PayoutAccount{}, err
	}
	if err := insertPendingVerificationDeposit(ctx, tx, pendingVerificationDeposit{
		Reference: reference, Account: row.Reference, AmountMinor: amount,
		RemittanceText: payoutMicroDepositRemittance(code), CreatedAt: cmd.at,
	}); err != nil {
		return PayoutAccount{}, err
	}
	if row.State == PayoutAccountStateVerifying {
		return payoutAccountView(row), nil
	}
	move := payoutTransition{state: PayoutAccountStateVerifying}
	return s.changePayoutState(ctx, tx, row, cmd.payoutMutation, move, payoutCheckRecorded,
		[]string{payoutAccountStateField, payoutMicroDepositMethodField})
}

func (s *PayoutAccountService) checkMicroDepositCode(ctx context.Context, tx pgx.Tx,
	row storedPayoutAccount, cmd payoutVerification,
) (PayoutAccount, error) {
	if err := requireThirdPartyApproved(row); err != nil {
		return PayoutAccount{}, err
	}
	check, found, err := lockPendingMicroDepositCheck(ctx, tx, row.Reference)
	if err != nil {
		return PayoutAccount{}, err
	}
	if !found {
		return s.missingMicroDepositCheck(ctx, tx, row)
	}
	if row.State != PayoutAccountStateVerifying {
		return PayoutAccount{}, payoutAccountStateConflict()
	}
	day := countrypack.StatutoryDay(s.pack, cmd.at)
	if payoutMicroDepositExpired(day, check.ExpiresOn) {
		return s.expireMicroDepositCheck(ctx, tx, row, check, cmd)
	}
	expected := payoutCodeHash(store.ProfileKey(tx), check.Reference, cmd.letter.Code)
	if !payoutCodeMatches(expected, check.CodeHash) {
		return s.recordWrongMicroDepositCode(ctx, tx, row, check, cmd)
	}
	return s.verifyMicroDepositCode(ctx, tx, row, check, cmd)
}

func (s *PayoutAccountService) missingMicroDepositCheck(ctx context.Context, tx pgx.Tx,
	row storedPayoutAccount,
) (PayoutAccount, error) {
	used, err := usedPayoutVerificationAttempts(ctx, tx, row.Reference)
	if err != nil {
		return PayoutAccount{}, err
	}
	if used >= s.pack.Payments.PayoutAccounts.VerificationAttemptLimit() {
		return PayoutAccount{}, payoutVerificationAttemptsExhausted()
	}
	return PayoutAccount{}, payoutAccountStateConflict()
}

func (s *PayoutAccountService) expireMicroDepositCheck(ctx context.Context, tx pgx.Tx,
	row storedPayoutAccount, check pendingMicroDepositCheck, cmd payoutVerification,
) (PayoutAccount, error) {
	if err := decideMicroDepositCheck(ctx, tx, check, cmd, payoutCheckStateRejected); err != nil {
		return PayoutAccount{}, err
	}
	next := payoutTransition{state: PayoutAccountStateRejected}
	if _, err := s.changePayoutState(ctx, tx, row, cmd.payoutMutation, next,
		payoutCheckConfirmed, []string{payoutAccountStateField, payoutDecisionField}); err != nil {
		return PayoutAccount{}, err
	}
	return PayoutAccount{}, &payoutCommittedRefusal{cause: payoutVerificationExpired()}
}

func (s *PayoutAccountService) recordWrongMicroDepositCode(ctx context.Context, tx pgx.Tx,
	row storedPayoutAccount, check pendingMicroDepositCheck, cmd payoutVerification,
) (PayoutAccount, error) {
	updated, err := incrementMicroDepositCodeAttempts(ctx, tx, check)
	if err != nil {
		return PayoutAccount{}, err
	}
	used, err := usedPayoutVerificationAttempts(ctx, tx, row.Reference)
	if err != nil {
		return PayoutAccount{}, err
	}
	if used >= s.pack.Payments.PayoutAccounts.VerificationAttemptLimit() {
		if err := decideMicroDepositCheck(ctx, tx, updated, cmd, payoutCheckStateRejected); err != nil {
			return PayoutAccount{}, err
		}
		next := payoutTransition{state: PayoutAccountStateRejected}
		if _, err := s.changePayoutState(ctx, tx, row, cmd.payoutMutation, next,
			payoutCheckConfirmed, []string{payoutAccountStateField, payoutDecisionField}); err != nil {
			return PayoutAccount{}, err
		}
	}
	return PayoutAccount{}, &payoutCommittedRefusal{cause: payoutCodeInvalid()}
}

func (s *PayoutAccountService) verifyMicroDepositCode(ctx context.Context, tx pgx.Tx,
	row storedPayoutAccount, check pendingMicroDepositCheck, cmd payoutVerification,
) (PayoutAccount, error) {
	if err := markMicroDepositCodeVerified(ctx, tx, check, cmd); err != nil {
		return PayoutAccount{}, err
	}
	move, err := s.startReplacement(ctx, tx, row, cmd.at)
	if err != nil {
		return PayoutAccount{}, err
	}
	changed := []string{payoutAccountStateField, payoutMicroDepositMethodField}
	if move.state == PayoutAccountStateCoolingOff {
		changed = append(changed, coolingField, "replaces")
	}
	return s.changePayoutState(ctx, tx, row, cmd.payoutMutation, move,
		payoutCheckConfirmed, changed)
}
