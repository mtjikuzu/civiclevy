package payments

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"

	"github.com/mtjikuzu/civiclevy/internal/domain"
)

// PayeeMatch is the outcome of a confirmation-of-payee check.
type PayeeMatch string

// Payee match outcomes returned by a payee verifier.
const (
	PayeeMatchExact PayeeMatch = "exact"
	PayeeMatchClose PayeeMatch = "close"
	PayeeMatchNone  PayeeMatch = "none"
)

// PayeeCheck carries the holder name, taxpayer number and account identifier
// sent to a payee verification provider.
type PayeeCheck struct {
	HolderName        string
	TaxpayerNumber    string
	AccountIdentifier string
}

// PayeeVerifier is the Payments port for confirming a payee with a provider.
type PayeeVerifier interface {
	VerifyPayee(ctx context.Context, check PayeeCheck) (PayeeMatch, error)
}

// Payee verifier errors.
var (
	ErrPayeeVerifierUnavailable = errors.New("payee verifier unavailable")
	ErrPayeeVerifierMalformed   = errors.New("payee verifier returned an unknown match")
)

// PayeeCheckAction names what a provider outcome does to a payout account.
type PayeeCheckAction string

// Payee check actions derived from a provider outcome.
const (
	PayeeActionVerify PayeeCheckAction = "verify"
	PayeeActionReview PayeeCheckAction = "review"
	PayeeActionReject PayeeCheckAction = "reject"
)

// PayeeCheckDecision is the result of one provider check. CountAttempt is
// false when the provider failed, so the check counts no attempt.
type PayeeCheckDecision struct {
	Action       PayeeCheckAction
	CountAttempt bool
}

// DecidePayeeCheck maps a provider outcome or failure to the account action.
// An exact match verifies, a close match goes to officer review, and no match
// rejects. A provider failure leaves the attempt uncounted and answers 503.
func DecidePayeeCheck(match PayeeMatch, verifierErr error) (PayeeCheckDecision, error) {
	if verifierErr != nil {
		return PayeeCheckDecision{}, domain.ErrUnavailable
	}
	switch match {
	case PayeeMatchExact:
		return PayeeCheckDecision{Action: PayeeActionVerify, CountAttempt: true}, nil
	case PayeeMatchClose:
		return PayeeCheckDecision{Action: PayeeActionReview, CountAttempt: true}, nil
	case PayeeMatchNone:
		return PayeeCheckDecision{Action: PayeeActionReject, CountAttempt: true}, nil
	default:
		return PayeeCheckDecision{}, fmt.Errorf("%w: %w",
			domain.ErrUnavailable, payeeVerifierMalformed(match))
	}
}

func payeeVerifierMalformed(value any) error {
	return fmt.Errorf("%w: %q", ErrPayeeVerifierMalformed, value)
}

// LocalPayeeVerifier is the in-process deterministic test double for the
// PayeeVerifier port. An unseeded check answers none, so it never verifies an
// account by accident.
type LocalPayeeVerifier struct {
	mu       sync.RWMutex
	outcomes map[string]PayeeMatch
	failure  error
}

// NewLocalPayeeVerifier constructs an empty local payee verifier.
func NewLocalPayeeVerifier() *LocalPayeeVerifier {
	return &LocalPayeeVerifier{outcomes: make(map[string]PayeeMatch)}
}

// Seed installs one deterministic provider outcome for a check.
func (v *LocalPayeeVerifier) Seed(check PayeeCheck, match PayeeMatch) {
	if v == nil {
		return
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.outcomes == nil {
		v.outcomes = make(map[string]PayeeMatch)
	}
	v.outcomes[payeeCheckKey(check)] = match
}

// SetFailure makes every later lookup fail with err. A nil err restores the
// seeded outcomes.
func (v *LocalPayeeVerifier) SetFailure(err error) {
	if v == nil {
		return
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	v.failure = err
}

// VerifyPayee answers the check from seeded outcomes or the configured
// failure.
func (v *LocalPayeeVerifier) VerifyPayee(ctx context.Context, check PayeeCheck) (PayeeMatch, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if v == nil {
		return "", ErrPayeeVerifierUnavailable
	}
	v.mu.RLock()
	defer v.mu.RUnlock()
	if v.failure != nil {
		return "", v.failure
	}
	if match, ok := v.outcomes[payeeCheckKey(check)]; ok {
		return match, nil
	}
	return PayeeMatchNone, nil
}

func payeeCheckKey(check PayeeCheck) string {
	return strings.Join([]string{
		strings.TrimSpace(check.HolderName),
		strings.TrimSpace(check.TaxpayerNumber),
		strings.TrimSpace(check.AccountIdentifier),
	}, "\x00")
}
